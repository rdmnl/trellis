package sentry

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	sentrygo "github.com/getsentry/sentry-go"
	"go.opentelemetry.io/otel/trace"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/httpjson"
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
	} else if f := e.Exception[len(e.Exception)-1].Stacktrace.Frames; f[len(f)-1].Function != "(*Reporter).report" {
		t.Errorf("the innermost frame is %s: events of one error, grouped by their frames, would become new issues", f[len(f)-1].Function)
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

// TestScrub: what leaves for Sentry keeps no URL path, query or user info,
// no email and no token, and the rest as it is.
func TestScrub(t *testing.T) {
	const jwt = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U"
	for in, want := range map[string]string{
		// URLs: scheme, host and port, whatever the scheme, quoted or not.
		`Get "https://zoom.us/j/123?pwd=secret": EOF`:            `Get "https://zoom.us/[redacted]": EOF`,
		`Get \"https://zoom.us/j/123?pwd=secret\": EOF`:          `Get \"https://zoom.us/[redacted]\": EOF`,
		"dial wss://media.example.com:8443/rooms/42#frag failed": "dial wss://media.example.com:8443/[redacted] failed",
		"ws://10.0.0.7:9000/socket":                              "ws://10.0.0.7:9000/[redacted]",
		"postgres://app:hunter2@db.internal:5432/shop?sslmode=x": "postgres://db.internal:5432/[redacted]",
		"https://user@example.com":                               "https://example.com",
		"see https://example.com/a/b).":                          "see https://example.com/[redacted]).",
		"POST 'http://[::1]:8080/v1/x?token=abc'":                "POST 'http://[::1]:8080/[redacted]'",
		"https://api.example.com/ is down":                       "https://api.example.com/ is down",
		"https://api.example.com: connection refused":            "https://api.example.com: connection refused",
		// Emails.
		"no account for Jane.Doe+x@mail.example.co.uk, retried": "no account for [email], retried",
		"mailto:bob@example.com":                                "mailto:[email]",
		// Tokens.
		"Authorization: Bearer abc123.def-456_ghi": "Authorization: Bearer [token]",
		"invalid token " + jwt:                     "invalid token [token]",
		"cookie=" + jwt + "; Path=/":               "cookie=[token]; Path=/",
		// Kept.
		"load order: not found": "load order: not found",
		"dial tcp: lookup db.shop.svc.cluster.local: no such host": "dial tcp: lookup db.shop.svc.cluster.local: no such host",
		"listen tcp 256.0.0.1:1: bind":                             "listen tcp 256.0.0.1:1: bind",
		"bearer token missing":                                     "bearer token missing",
		"4bf92f3577b34da6a3ce929d0e0e4736":                         "4bf92f3577b34da6a3ce929d0e0e4736",
		"0193e0b1-6e2c-7c4a-9f3e-2d1c0b9a8f7e":                     "0193e0b1-6e2c-7c4a-9f3e-2d1c0b9a8f7e",
		"":                                                         "",
	} {
		if got := scrub(in); got != want {
			t.Errorf("scrub(%q)\n= %q\nwant %q", in, got, want)
		}
	}
}

type meeting struct {
	Link  string
	Count int
}

type status int

// TestReportsAreScrubbed: the message, every exception of a wrapped error's
// chain and every text in the log context reach Sentry scrubbed; keys,
// numbers, booleans, durations, the request_id, tags and the trace as they
// are; and the service logs the record as it was.
func TestReportsAreScrubbed(t *testing.T) {
	r, tr := newTest(t)
	var out bytes.Buffer
	logger := slog.New(r.Handler(slog.NewTextHandler(&out, nil))).With("owner", "jane@example.com")

	traceID := trace.TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	spanID := trace.SpanID{1, 2, 3, 4, 5, 6, 7, 8}
	ctx := trace.ContextWithSpanContext(t.Context(), trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID}))
	link, err := url.Parse("https://zoom.us/j/123?pwd=secret")
	if err != nil {
		t.Fatal(err)
	}
	cause := fmt.Errorf("join meeting: %w", &url.Error{Op: "Get", URL: link.String(), Err: errors.New("EOF")})

	logger.ErrorContext(ctx, "bot failed for jane@example.com at https://zoom.us/j/123",
		"error", cause,
		"request_id", "0193e0b1-6e2c-7c4a-9f3e-2d1c0b9a8f7e",
		"links", []string{"https://meet.google.com/abc-defg-hij", "plain"},
		"link", link,
		"meeting", meeting{Link: "https://zoom.us/j/9", Count: 2},
		"payload", []byte(`{"email":"bob@example.com"}`),
		"status", status(3),
		"attempt", 3,
		"retry", true,
		"wait", 2*time.Second,
		"nothing", nil,
	)

	e := tr.only(t)
	if e.Message != "bot failed for [email] at https://zoom.us/[redacted]" {
		t.Errorf("message = %q", e.Message)
	}
	if len(e.Exception) < 2 {
		t.Fatalf("exceptions = %+v, want the chain of the wrapped error", e.Exception)
	}
	// The chain: EOF, the *url.Error, the outer error; both of the last two
	// carry the URL.
	scrubbed := 0
	for _, x := range e.Exception {
		if strings.Contains(x.Value, "pwd") || strings.Contains(x.Value, "/j/") {
			t.Errorf("exception %s = %q", x.Type, x.Value)
		}
		if strings.Contains(x.Value, "https://zoom.us/[redacted]") {
			scrubbed++
		}
	}
	if scrubbed != 2 {
		t.Errorf("%d exceptions carry the scrubbed URL, want 2: %+v", scrubbed, e.Exception)
	}
	if got := e.Exception[len(e.Exception)-1].Value; got != `join meeting: Get "https://zoom.us/[redacted]": EOF` {
		t.Errorf("outer exception = %q", got)
	}
	want := sentrygo.Context{
		"owner":      "[email]",
		"error":      `join meeting: Get "https://zoom.us/[redacted]": EOF`,
		"request_id": "0193e0b1-6e2c-7c4a-9f3e-2d1c0b9a8f7e",
		"links":      []string{"https://meet.google.com/[redacted]", "plain"},
		"link":       "https://zoom.us/[redacted]",
		"meeting":    "{Link:https://zoom.us/[redacted] Count:2}",
		"payload":    `{"email":"[email]"}`,
		"status":     status(3),
		"attempt":    int64(3),
		"retry":      true,
		"wait":       2 * time.Second,
		"nothing":    nil,
	}
	if got := e.Contexts["log"]; !reflect.DeepEqual(got, want) {
		t.Errorf("log context\n= %#v\nwant %#v", got, want)
	}
	if e.Tags[ServiceTag] != "shop" || e.Tags[ProcessTag] != "api" {
		t.Errorf("tags = %v", e.Tags)
	}
	if tc := e.Contexts["trace"]; tc["trace_id"] != traceID.String() || tc["span_id"] != spanID.String() {
		t.Errorf("trace context = %v", tc)
	}
	// What the service logs itself is not scrubbed.
	if s := out.String(); !strings.Contains(s, "pwd=secret") || !strings.Contains(s, "owner=jane@example.com") {
		t.Errorf("logged:\n%s", s)
	}
}

// TestARequestsPathStays: a request that fails, or panics, reaches Sentry
// with its route and not the path the client sent, which the service logs.
func TestARequestsPathStays(t *testing.T) {
	for name, fail := range map[string]func(http.ResponseWriter, *http.Request, *slog.Logger){
		"an error": func(w http.ResponseWriter, r *http.Request, l *slog.Logger) {
			httpjson.ServerError(w, r, l, errors.New("boom"))
		},
		"an error, logged in a group": func(w http.ResponseWriter, r *http.Request, l *slog.Logger) {
			httpjson.ServerError(w, r, l.WithGroup("invites"), errors.New("boom"))
		},
		"a panic": func(http.ResponseWriter, *http.Request, *slog.Logger) { panic("boom") },
	} {
		t.Run(name, func(t *testing.T) {
			r, tr := newTest(t)
			var out bytes.Buffer
			logger := slog.New(r.Handler(slog.NewTextHandler(&out, nil)))
			mux := http.NewServeMux()
			mux.HandleFunc("GET /invites/{token}", func(w http.ResponseWriter, r *http.Request) { fail(w, r, logger) })
			httpjson.Handler(mux, httpjson.Options{Logger: logger}).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/invites/s3cret", nil))

			log := fmt.Sprint(tr.only(t).Contexts["log"])
			if strings.Contains(log, "s3cret") {
				t.Errorf("the event carries the request's path: %s", log)
			}
			if !strings.Contains(log, "route:/invites/{token}") || !strings.Contains(log, "path:/[redacted]") {
				t.Errorf("the event does not say which route failed: %s", log)
			}
			if !strings.Contains(out.String(), "path=/invites/s3cret") {
				t.Errorf("the service's own log lacks the path: %s", out.String())
			}
		})
	}
}

// refused is an error whose method needs a value: called on a nil pointer,
// it panics.
type refused struct{ reason string }

func (r *refused) Error() string { return "refused: " + r.reason }

// TestANilErrorIsReported: an error that is a nil pointer, alone or in a
// chain, is reported as slog logs it, and does not panic what logged it.
func TestANilErrorIsReported(t *testing.T) {
	var none *refused
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"alone":   {none, "<nil>"},
		"wrapped": {fmt.Errorf("charge: %w", none), fmt.Sprintf("charge: %v", none)},
	} {
		t.Run(name, func(t *testing.T) {
			r, tr := newTest(t)
			slog.New(r.Handler(slog.DiscardHandler)).Error("charge failed", "error", c.err, "order", 7)
			e := tr.only(t)
			if e.Message != "charge failed" || len(e.Exception) == 0 || e.Exception[len(e.Exception)-1].Value != c.want {
				t.Errorf("reported %q with %+v, want the exception %q", e.Message, e.Exception, c.want)
			}
			if log := e.Contexts["log"]; log["error"] != c.want || log["order"] != int64(7) {
				t.Errorf("log context = %v, want the error %q and the other attributes", log, c.want)
			}
		})
	}
}
