package root

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/lifecycle"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/redact"
)

// Process is what one process of the service runs, read from PROCESS. A
// service that keeps heavy background work away from its requests, and
// scales the two apart, runs some processes as api and others as worker,
// from the same binary.
//
// Background work is every module's Run: with postgres, the outbox relay
// (which delivers the module's events), the inbox (deliveries of other
// modules' events), its jobs, periodic ones included; and its worker adapter.
// An api process still queues jobs and writes events to the outbox: only a
// worker or all process works them. Without postgres, events are delivered
// where they are published, so in an api process.
type Process string

const (
	// ProcessAll serves the modules' routes and runs their background work:
	// one process runs everything. It is the default, and the zero Process
	// means it too.
	ProcessAll Process = "all"
	// ProcessAPI serves the modules' routes and runs no background work.
	ProcessAPI Process = "api"
	// ProcessWorker runs the modules' background work and serves only
	// GET /healthz, on the same address, for liveness checks.
	ProcessWorker Process = "worker"
)

func parseProcess(s string) (Process, error) {
	switch p := Process(s); p {
	case ProcessAll, ProcessAPI, ProcessWorker:
		return p, nil
	}
	return "", errors.New("want all, api or worker")
}

// serves reports whether p serves the modules' routes.
func (p Process) serves() bool { return p != ProcessWorker }

// works reports whether p runs the modules' background work.
func (p Process) works() bool { return p != ProcessAPI }

// logErrors has srv log what goes wrong in it to logger, at ERROR: net/http's
// messages hold its clients' addresses, and what a handler panicked with.
func logErrors(srv *http.Server, logger *slog.Logger) {
	srv.ErrorLog = slog.NewLogLogger(redact.Library(logger.Handler(), "net/http"), slog.LevelError)
}

// start serves on ln, and runs the modules' background work, as p asks,
// until ctx is done or one of them fails; then it shuts the server down
// gracefully.
func (svc *service) start(ctx context.Context, p Process, ln net.Listener, logger *slog.Logger) error {
	handler := svc.handler
	if !p.serves() {
		handler = svc.health
	}
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       svc.timeouts.Read,
		WriteTimeout:      svc.timeouts.Write,
		IdleTimeout:       svc.timeouts.Idle,
	}
	logErrors(srv, logger)
	fns := []func(context.Context) error{
		func(ctx context.Context) error { return serve(ctx, srv, ln, logger, svc.stopping, svc.unready) },
	}
	if p.serves() {
		fns = append(fns, svc.serving)
	}
	if p.works() {
		fns = append(fns, svc.run)
	}
	logger.Info("listening", "addr", ln.Addr().String(), "routes", p.serves(), "background_work", p.works())
	return lifecycle.Group(ctx, fns...)
}
