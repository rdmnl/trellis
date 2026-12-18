package sentry

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	sentrygo "github.com/getsentry/sentry-go"
	"go.opentelemetry.io/otel/trace"
)

// transport keeps the events the client sends, in place of Sentry.
type transport struct {
	mu     sync.Mutex
	events []*sentrygo.Event
}

func (t *transport) Configure(sentrygo.ClientOptions)      {}
func (t *transport) Flush(time.Duration) bool              { return true }
func (t *transport) FlushWithContext(context.Context) bool { return true }
func (t *transport) Close()                                {}
func (t *transport) SendEvent(e *sentrygo.Event) {
	t.mu.Lock()
	t.events = append(t.events, e)
	t.mu.Unlock()
}
func (t *transport) sent() []*sentrygo.Event { t.mu.Lock(); defer t.mu.Unlock(); return t.events }
func (t *transport) only(tb testing.TB) *sentrygo.Event {
	tb.Helper()
	if es := t.sent(); len(es) != 1 {
		tb.Fatalf("sent %d events, want 1", len(es))
	}
	return t.sent()[0]
}

// TestConcurrentRecordsKeepTheirAttributes: records logged at once by one
// logger with attributes of its own each report theirs (the race detector
// sees them share an array, when they do).
func TestConcurrentRecordsKeepTheirAttributes(t *testing.T) {
	r, tr := newTest(t)
	// Three Withs leave the logger's attributes room for one more.
	logger := slog.New(r.Handler(slog.DiscardHandler)).With("a", 1).With("b", 2).With("c", 3)
	const n = 200
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { logger.Error("failed", "i", i) })
	}
	wg.Wait()
	seen := map[any]bool{}
	for _, e := range tr.sent() {
		seen[e.Contexts["log"]["i"]] = true
	}
	if len(seen) != n {
		t.Errorf("%d records reported %d different attributes", n, len(seen))
	}
}

func newTest(t *testing.T) (*Reporter, *transport) {
	t.Helper()
	tr := &transport{}
	r, err := newReporter(sentrygo.ClientOptions{Dsn: "https://key@sentry.example.com/1", Transport: tr}, "shop", "api")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(time.Second) })
	return r, tr
}

func TestNoDSNReportsNothing(t *testing.T) {
	r, err := New(Config{}, "shop", "all")
	if err != nil || r != nil {
		t.Fatalf("New without a DSN = %v, %v", r, err)
	}
	h := slog.NewTextHandler(&bytes.Buffer{}, nil)
	if got := r.Handler(h); got != slog.Handler(h) {
		t.Error("a nil Reporter wrapped the handler")
	}
	r.Close(time.Second)
}

func TestParseDSN(t *testing.T) {
	for _, s := range []string{"", "https://key@o1.ingest.sentry.io/42"} {
		if got, err := ParseDSN(s); err != nil || got != s {
			t.Errorf("ParseDSN(%q) = %q, %v", s, got, err)
		}
	}
	if _, err := ParseDSN("not a dsn"); err == nil {
		t.Error("ParseDSN accepted a bad DSN")
	}
}

var errNotFound = errors.New("not found")

func TestErrorsAreReported(t *testing.T) {
	r, tr := newTest(t)
	var out bytes.Buffer
	logger := slog.New(r.Handler(slog.NewTextHandler(&out, nil))).With("module", "orders")

	traceID := trace.TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	spanID := trace.SpanID{1, 2, 3, 4, 5, 6, 7, 8}
	ctx := trace.ContextWithSpanContext(t.Context(), trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID}))

	logger.InfoContext(ctx, "fine")
	logger.WithGroup("job").ErrorContext(ctx, "job failed", "error", fmt.Errorf("load order: %w", errNotFound), "attempt", 3)

	e := tr.only(t)
	if e.Message != "job failed" || e.Level != sentrygo.LevelError || e.Logger != "slog" {
		t.Errorf("event = %q at %q from %q", e.Message, e.Level, e.Logger)
	}
	if len(e.Exception) == 0 || e.Exception[len(e.Exception)-1].Value != "load order: not found" {
		t.Errorf("exceptions = %+v", e.Exception)
	} else if e.Exception[len(e.Exception)-1].Stacktrace == nil {
		t.Error("the exception has no stack trace")
	}
	if e.Tags[ServiceTag] != "shop" || e.Tags[ProcessTag] != "api" {
		t.Errorf("tags = %v", e.Tags)
	}
	log := e.Contexts["log"]
	if log["module"] != "orders" || log["job.attempt"] != int64(3) || log["job.error"] != "load order: not found" {
		t.Errorf("log context = %v", log)
	}
	if tc := e.Contexts["trace"]; tc["trace_id"] != traceID.String() || tc["span_id"] != spanID.String() {
		t.Errorf("trace context = %v", tc)
	}
	// The record is still logged, the INFO one too.
	if s := out.String(); !strings.Contains(s, "msg=fine") || !strings.Contains(s, `msg="job failed"`) {
		t.Errorf("logged:\n%s", s)
	}
}

func TestMessageWithoutError(t *testing.T) {
	r, tr := newTest(t)
	// The next handler logs nothing at ERROR; ERROR still reaches Sentry.
	logger := slog.New(r.Handler(slog.NewTextHandler(&bytes.Buffer{}, &slog.HandlerOptions{Level: slog.LevelError + 4})))
	logger.Error("stopped", "reason", "disk full")
	e := tr.only(t)
	if e.Message != "stopped" || len(e.Exception) != 0 || e.Contexts["log"]["reason"] != "disk full" {
		t.Errorf("event = %q, exceptions %+v, log %v", e.Message, e.Exception, e.Contexts["log"])
	}
	if len(e.Threads) == 0 || e.Threads[0].Stacktrace == nil {
		t.Error("the event has no stack trace")
	}
	if _, ok := e.Contexts["trace"]; ok {
		t.Error("an event logged outside a span has a trace context")
	}
}
