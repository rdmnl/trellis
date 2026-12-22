// Package sentry reports the service's errors to Sentry (scaffold enable
// sentry): every record logged at ERROR or above is also sent as a Sentry
// event, with the error it carries, its attributes and its trace, scrubbed
// of URLs' paths and queries, emails and tokens (see scrub). Modules never
// call it: they return errors, and what fails is logged once, by the
// platform or the root, at ERROR.
//
// Only this package imports the Sentry SDK, and it keeps no process-wide
// state: the root builds one Reporter and wraps its logger with it.
package sentry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	sentrygo "github.com/getsentry/sentry-go"
	"go.opentelemetry.io/otel/trace"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/httpjson"
)

// Config says where the service reports its errors, read by the root.
type Config struct {
	// DSN is the Sentry project's DSN (SENTRY_DSN). Empty, nothing is
	// reported.
	DSN string
	// Environment names where the service runs: production, staging
	// (SENTRY_ENVIRONMENT).
	Environment string
	// Release names the build (SENTRY_RELEASE, or the binary's version);
	// empty, the SDK takes the VCS revision Go stamped into the binary.
	Release string
}

// ParseDSN is the env parser of SENTRY_DSN: empty, or a DSN the SDK
// accepts, so that a bad one is reported with every other configuration
// problem.
func ParseDSN(s string) (string, error) {
	if s == "" {
		return "", nil
	}
	if _, err := sentrygo.NewDsn(s); err != nil {
		return "", errors.New("not a Sentry DSN (https://<key>@<host>/<project>)")
	}
	return s, nil
}

// ServiceTag and ProcessTag are the tags every event carries: the service's
// name (OTEL_SERVICE_NAME) and what its process runs (all, api, worker).
const (
	ServiceTag = "service"
	ProcessTag = "process"
)

// Reporter sends the service's errors to Sentry.
type Reporter struct {
	client *sentrygo.Client
	tags   map[string]string
}

// New returns the Reporter of cfg, for the service named service whose
// process runs process; nil, with no error, when cfg.DSN is empty.
func New(cfg Config, service, process string) (*Reporter, error) {
	if cfg.DSN == "" {
		return nil, nil
	}
	return newReporter(sentrygo.ClientOptions{Dsn: cfg.DSN, Environment: cfg.Environment, Release: cfg.Release}, service, process)
}

func newReporter(opts sentrygo.ClientOptions, service, process string) (*Reporter, error) {
	opts.AttachStacktrace = true
	client, err := sentrygo.NewClient(opts)
	if err != nil {
		return nil, fmt.Errorf("sentry: %w", err)
	}
	tags := map[string]string{ServiceTag: service}
	if process != "" {
		tags[ProcessTag] = process
	}
	return &Reporter{client: client, tags: tags}, nil
}

// Close sends the events not sent yet, waiting at most timeout, and stops
// the Reporter. A nil Reporter has nothing to close.
func (r *Reporter) Close(timeout time.Duration) {
	if r == nil {
		return
	}
	r.client.Flush(timeout)
	r.client.Close()
}

// Handler returns h, also reporting every record at ERROR or above. A nil
// Reporter returns h itself.
func (r *Reporter) Handler(h slog.Handler) slog.Handler {
	if r == nil {
		return h
	}
	return handler{next: h, r: r}
}

type handler struct {
	next   slog.Handler
	r      *Reporter
	attrs  []slog.Attr // of WithAttrs, their keys qualified by the groups open then
	groups string      // the open groups, "a.b.", prefixed to the record's own keys
}

func (h handler) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= slog.LevelError || h.next.Enabled(ctx, l)
}

func (h handler) Handle(ctx context.Context, rec slog.Record) error {
	if rec.Level >= slog.LevelError {
		h.r.report(ctx, rec, h.attrs, h.groups)
	}
	if !h.next.Enabled(ctx, rec.Level) {
		return nil
	}
	return h.next.Handle(ctx, rec)
}

func (h handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	h.attrs = append(h.attrs[:len(h.attrs):len(h.attrs)], qualify(h.groups, attrs)...)
	h.next = h.next.WithAttrs(attrs)
	return h
}

func (h handler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	h.groups += name + "."
	h.next = h.next.WithGroup(name)
	return h
}

// qualify prefixes the keys of attrs with groups.
func qualify(groups string, attrs []slog.Attr) []slog.Attr {
	out := make([]slog.Attr, 0, len(attrs))
	for _, a := range attrs {
		out = append(out, slog.Attr{Key: groups + a.Key, Value: a.Value})
	}
	return out
}

// report sends rec as an event: the first error among its attributes as the
// exception, with the stack it was logged from; every attribute in its log
// context, with the request_id of ctx; the trace and span of ctx as its trace
// context. Its message, exceptions and log context are scrubbed first.
func (r *Reporter) report(ctx context.Context, rec slog.Record, withAttrs []slog.Attr, groups string) {
	attrs := slices.Clip(withAttrs) // the logger's, which other records share
	rec.Attrs(func(a slog.Attr) bool {
		attrs = append(attrs, slog.Attr{Key: groups + a.Key, Value: a.Value})
		return true
	})
	extra := sentrygo.Context{}
	var cause error
	for _, a := range attrs {
		flatten(a.Key, a.Value, func(key string, v slog.Value) {
			if err, ok := v.Any().(error); ok && v.Kind() == slog.KindAny && cause == nil {
				cause = err
			}
			extra[key] = logValue(v)
			if key == httpjson.PathAttr || strings.HasSuffix(key, "."+httpjson.PathAttr) {
				extra[key] = redactedPath
			}
		})
	}
	if id := httpjson.RequestIDOf(ctx); id != "" && extra["request_id"] == nil {
		extra["request_id"] = id
	}
	var event *sentrygo.Event
	if cause != nil {
		if event = r.exception(cause); event == nil {
			event = r.exception(errors.New(fmt.Sprint(cause)))
		}
		event.Message = rec.Message
	} else {
		event = r.client.EventFromMessage(rec.Message, sentrygo.LevelError)
	}
	scrubEvent(event)
	event.Logger = "slog"
	if !rec.Time.IsZero() {
		event.Timestamp = rec.Time
	}
	if len(extra) > 0 {
		event.Contexts["log"] = extra
	}
	for k, v := range r.tags {
		event.Tags[k] = v
	}
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		event.Contexts["trace"] = sentrygo.Context{"trace_id": sc.TraceID().String(), "span_id": sc.SpanID().String()}
	}
	r.client.CaptureEvent(event, nil, nil)
}

// exception is the event of err and its chain; nil when a method of an error
// in it panics, as one called on a nil pointer may: logging an error never
// takes down what logged it.
func (r *Reporter) exception(err error) (event *sentrygo.Event) {
	defer func() {
		if recover() != nil {
			event = nil
		}
	}()
	event = r.client.EventFromException(err, sentrygo.LevelError)
	// This function's own frame would only change how Sentry groups events.
	for _, ex := range event.Exception {
		if st := ex.Stacktrace; st != nil {
			st.Frames = slices.DeleteFunc(st.Frames, func(f sentrygo.Frame) bool { return f.Function == "(*Reporter).exception" })
		}
	}
	return event
}

// flatten calls f with every leaf of v, under key, groups' keys joined with
// dots.
func flatten(key string, v slog.Value, f func(string, slog.Value)) {
	v = v.Resolve()
	if v.Kind() != slog.KindGroup {
		f(key, v)
		return
	}
	for _, a := range v.Group() {
		k := a.Key
		if key != "" {
			k = key + "." + k
		}
		flatten(k, a.Value, f)
	}
}
