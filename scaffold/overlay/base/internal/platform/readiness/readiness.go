// Package readiness answers GET /readyz: whether the service can do its
// work now, from checks of what it needs (its database, the services its
// gateways reach). GET /healthz says the process is alive; a failing
// readiness check says to send it nothing for now, not to restart it.
package readiness

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/problem"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/httpjson"
)

// Timeout bounds each check: one that has not answered by then fails.
const Timeout = 2 * time.Second

// Fresh is how long the checks' results answer the requests that follow:
// probes from several load balancers, or anyone, cost the database and the
// services checked one round each at most this often.
const Fresh = time.Second

// errTimedOut is a check that did not answer within Timeout.
var errTimedOut = errors.New("timed out")

// Handler serves GET /readyz from its checks.
type Handler struct {
	checks  map[string]func(context.Context) error
	names   []string
	timeout time.Duration
	fresh   time.Duration
	logger  *slog.Logger

	stopping atomic.Bool

	mu      sync.Mutex
	failing map[string]bool // the checks failing at the last request

	last struct {
		sync.Mutex
		at     time.Time
		failed []string
	}
}

// New returns a Handler running checks, by name, on every request, and
// logging a check's error when it starts failing and when it recovers.
func New(checks map[string]func(context.Context) error, logger *slog.Logger) *Handler {
	return &Handler{
		checks:  checks,
		names:   slices.Sorted(maps.Keys(checks)),
		timeout: Timeout,
		fresh:   Fresh,
		logger:  logger,
		failing: map[string]bool{},
	}
}

// Stop has every request answered not ready from now on: the service is
// stopping, and a load balancer sends it nothing more.
func (h *Handler) Stop() { h.stopping.Store(true) }

type result struct {
	name string
	err  error
}

// ServeHTTP runs every check at once, each for at most Timeout, and answers
// 200, or 503 with a problem naming the checks that failed. Their errors go
// to the log, never to the client.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.stopping.Load() {
		httpjson.Error(w, r, http.StatusServiceUnavailable, problem.CodeNotReady, "not ready: the service is stopping")
		return
	}
	failed := h.check(r.Context())
	if len(failed) > 0 {
		httpjson.Error(w, r, http.StatusServiceUnavailable, problem.CodeNotReady, "not ready: "+strings.Join(failed, ", "))
		return
	}
	httpjson.Write(w, r, http.StatusOK, map[string]string{"status": "ready"})
}

// check returns the checks failing: those of the last round, when it ran
// less than h.fresh ago, else those of a new one. Requests at the same time
// wait for one round.
func (h *Handler) check(ctx context.Context) []string {
	h.last.Lock()
	defer h.last.Unlock()
	if !h.last.at.IsZero() && time.Since(h.last.at) < h.fresh {
		return h.last.failed
	}
	h.last.failed = h.round(ctx)
	h.last.at = time.Now()
	return h.last.failed
}

// round runs every check at once, each for at most h.timeout, and returns
// those that failed.
func (h *Handler) round(ctx context.Context) []string {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), h.timeout)
	defer cancel()
	// Buffered: a check that ignores ctx finishes later without blocking.
	results := make(chan result, len(h.names))
	for _, name := range h.names {
		go func() { results <- result{name, h.checks[name](ctx)} }()
	}
	errs := map[string]error{}
	for _, name := range h.names {
		errs[name] = errTimedOut
	}
collect:
	for range h.names {
		select {
		case res := <-results:
			errs[res.name] = res.err
		case <-ctx.Done():
			break collect // the rest stay errTimedOut
		}
	}
	var failed []string
	for _, name := range h.names {
		if errs[name] != nil {
			failed = append(failed, name)
		}
	}
	h.note(ctx, errs)
	return failed
}

// note logs each check whose state changed since the last request: probes
// run every few seconds, and a lasting failure is logged once.
func (h *Handler) note(ctx context.Context, errs map[string]error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, name := range h.names {
		err := errs[name]
		switch {
		case err != nil && !h.failing[name]:
			h.logger.WarnContext(ctx, "not ready", "check", name, "error", err)
		case err == nil && h.failing[name]:
			h.logger.InfoContext(ctx, "ready again", "check", name)
		}
		h.failing[name] = err != nil
	}
}
