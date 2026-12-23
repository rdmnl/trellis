// Package sentry reports the service's errors to Sentry (scaffold enable
// sentry): every record logged at ERROR or above is also sent as a Sentry
// event, with the types and safe facts of the error it carries, its
// attributes and its trace, as platform/redact lets them leave the region.
// Modules never call it: they return errors, and what fails is logged once, by the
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
	"maps"
	"slices"
	"strings"
	"time"

	sentrygo "github.com/getsentry/sentry-go"
	"go.opentelemetry.io/otel/trace"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/httpjson"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/redact"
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
	// Policy is what an event may carry: only what is known to be safe,
	// unless SENTRY_IN_REGION says the tracker is in the service's region.
	Policy redact.Policy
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
	policy redact.Policy
}

// New returns the Reporter of cfg, for the service named service whose
// process runs process; nil, with no error, when cfg.DSN is empty.
func New(cfg Config, service, process string) (*Reporter, error) {
	if cfg.DSN == "" {
		return nil, nil
	}
	return newReporter(sentrygo.ClientOptions{Dsn: cfg.DSN, Environment: cfg.Environment, Release: cfg.Release}, cfg.Policy, service, process)
}

func newReporter(opts sentrygo.ClientOptions, policy redact.Policy, service, process string) (*Reporter, error) {
	opts.AttachStacktrace = true
	client, err := sentrygo.NewClient(opts)
	if err != nil {
		return nil, fmt.Errorf("sentry: %w", err)
	}
	tags := map[string]string{ServiceTag: service}
	if process != "" {
		tags[ProcessTag] = process
	}
	return &Reporter{client: client, tags: tags, policy: policy}, nil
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
// context. Each is sent as the Reporter's policy lets it.
func (r *Reporter) report(ctx context.Context, rec slog.Record, withAttrs []slog.Attr, groups string) {
	message, beside := r.policy.Message(ctx, rec.Message)
	attrs := slices.Clip(withAttrs) // the logger's, which other records share
	rec.Attrs(func(a slog.Attr) bool {
		attrs = append(attrs, slog.Attr{Key: groups + a.Key, Value: a.Value})
		return true
	})
	if id := httpjson.RequestIDOf(ctx); id != "" && !slices.ContainsFunc(attrs, func(a slog.Attr) bool { return a.Key == "request_id" }) {
		attrs = append(attrs, slog.String("request_id", id))
	}
	extra := sentrygo.Context{}
	var cause error
	for _, a := range append(attrs, beside...) {
		flatten(a.Key, a.Value, func(key string, v slog.Value) {
			if err, ok := v.Any().(error); ok && v.Kind() == slog.KindAny && cause == nil {
				cause = err
			}
			if sent, ok := r.policy.Log(key, v); ok {
				extra[key] = sent
			}
		})
	}
	var event *sentrygo.Event
	fault := redact.Explain(cause)
	if fault != nil {
		event = r.exception(fault)
		event.Message = message
	} else {
		event = r.client.EventFromMessage(message, sentrygo.LevelError)
	}
	event.Fingerprint = fingerprint(message, extra, fault)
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

// fingerprint is what Sentry groups events by: the message, what failed (the
// route, the job or the event) and the errors' types and facts. Their texts
// are not sent, and the stack is that of the code that logged the error, one
// for many failures.
func fingerprint(message string, extra sentrygo.Context, fault *redact.Fault) []string {
	print := []string{message}
	for _, name := range []string{"route", "job", "kind", "event"} {
		for _, key := range slices.Sorted(maps.Keys(extra)) {
			if text, ok := extra[key].(string); ok && (key == name || strings.HasSuffix(key, "."+name)) {
				print = append(print, name+" "+text)
				break
			}
		}
	}
	if kind, ok := extra["panic_type"].(string); ok {
		print = append(print, "panic "+kind)
	}
	if fault != nil {
		for _, f := range fault.All() {
			print = append(print, f.Type)
			print = append(print, f.Facts...)
		}
	}
	return print
}

// told is an error as an event tells it, in place of the error itself: the
// SDK makes an exception of each error of a chain, with its Error() for a
// value.
type told struct {
	fault  *redact.Fault
	value  string
	causes []error
}

func (t *told) Error() string { return t.value }

// toldOne wraps one error, toldMany several: the SDK shows the two apart.
type (
	toldOne  struct{ *told }
	toldMany struct{ *told }
)

func (t toldOne) Unwrap() error {
	if len(t.causes) == 0 {
		return nil
	}
	return t.causes[0]
}

func (t toldMany) Unwrap() []error { return t.causes }

// tell returns f and its causes as errors, adding each to all, in the order
// the SDK goes through them.
func (r *Reporter) tell(f *redact.Fault, all *[]*told) error {
	t := &told{fault: f, value: f.Value()}
	if r.policy.InRegion {
		t.value = r.policy.Error(f.Err)
	}
	*all = append(*all, t)
	for _, c := range f.Causes {
		t.causes = append(t.causes, r.tell(c, all))
	}
	if f.Joined {
		return &toldMany{t}
	}
	return &toldOne{t}
}

// exception is the event of an error and its chain.
func (r *Reporter) exception(f *redact.Fault) *sentrygo.Event {
	var all []*told
	event := r.client.EventFromException(r.tell(f, &all), sentrygo.LevelError)
	slices.Reverse(all) // the SDK's order: the outermost error last
	for i := range event.Exception {
		ex := &event.Exception[i]
		if i < len(all) {
			ex.Type = all[i].fault.Type
			if st := stackOf(all[i].fault.Err); st != nil {
				ex.Stacktrace = st
			}
		}
		// This function's own frame would only change how Sentry groups events.
		if st := ex.Stacktrace; st != nil {
			st.Frames = slices.DeleteFunc(st.Frames, func(f sentrygo.Frame) bool { return f.Function == "(*Reporter).exception" })
		}
	}
	return event
}

// stackOf is the stack err carries, if any; none when its method panics, as
// one called on a nil pointer may: logging an error never takes down what
// logged it.
func stackOf(err error) (st *sentrygo.Stacktrace) {
	defer func() {
		if recover() != nil {
			st = nil
		}
	}()
	return sentrygo.ExtractStacktrace(err)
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
