package telemetry

import (
	"context"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/exemplar"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/embedded"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/redact"
)

// panickedKey is the attribute of the span of a request whose handler
// panicked.
const panickedKey = attribute.Key("app.panicked")

// chainKey is redact.ChainKey, as spans take it.
const chainKey = attribute.Key(redact.ChainKey)

// explaining is a tracer provider whose spans record, with each error, what
// may be told of it outside the region (redact.Explain): by the time a span
// is exported, only the error's text is left of it. Whoever records the
// error, the platform, a module's adapter or a library, it is told so.
type explaining struct {
	embedded.TracerProvider
	next trace.TracerProvider
}

func (p explaining) Tracer(name string, opts ...trace.TracerOption) trace.Tracer {
	return explainingTracer{next: p.next.Tracer(name, opts...), provider: p}
}

type explainingTracer struct {
	embedded.Tracer
	next     trace.Tracer
	provider explaining
}

func (t explainingTracer) Start(ctx context.Context, name string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	ctx, span := t.next.Start(ctx, name, opts...)
	if !span.IsRecording() {
		return ctx, span
	}
	told := explainingSpan{Span: span, provider: t.provider}
	return trace.ContextWithSpan(ctx, told), told
}

type explainingSpan struct {
	trace.Span
	provider explaining
}

func (s explainingSpan) TracerProvider() trace.TracerProvider { return s.provider }

func (s explainingSpan) RecordError(err error, opts ...trace.EventOption) {
	if err != nil {
		opts = append(opts[:len(opts):len(opts)], trace.WithAttributes(chainKey.String(redact.Explain(err).String())))
	}
	s.Span.RecordError(err, opts...)
}

// safeSpans exports spans as policy lets them leave the service, whoever
// made them.
type safeSpans struct {
	sdktrace.SpanExporter
	policy redact.Policy
}

func (e safeSpans) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	safe := make([]sdktrace.ReadOnlySpan, len(spans))
	for i, s := range spans {
		safe[i] = safeSpan{ReadOnlySpan: s, policy: e.policy}
	}
	return e.SpanExporter.ExportSpans(ctx, safe)
}

// safeSpan is a finished span as it is exported.
type safeSpan struct {
	sdktrace.ReadOnlySpan
	policy redact.Policy
}

func (s safeSpan) attributes(attrs []attribute.KeyValue) []attribute.KeyValue {
	return safeAttributes(s.policy, attrs, s.SpanKind() == trace.SpanKindClient)
}

// safeAttributes are attrs as policy lets them leave the service.
func safeAttributes(policy redact.Policy, attrs []attribute.KeyValue, outgoing redact.Outgoing) []attribute.KeyValue {
	out := make([]attribute.KeyValue, 0, len(attrs))
	for _, kv := range attrs {
		if v, ok := policy.Span(string(kv.Key), kv.Value.AsInterface(), outgoing); ok {
			out = append(out, attribute.KeyValue{Key: kv.Key, Value: valueOf(v, kv.Value)})
		}
	}
	return out
}

// valueOf is v, what was's value is sent as, as an attribute's value.
func valueOf(v any, was attribute.Value) attribute.Value {
	switch x := v.(type) {
	case string:
		return attribute.StringValue(x)
	case []string:
		return attribute.StringSliceValue(x)
	default:
		return was // a boolean or a number, which are sent as they are
	}
}

func (s safeSpan) Attributes() []attribute.KeyValue {
	return s.attributes(s.ReadOnlySpan.Attributes())
}

func (s safeSpan) Events() []sdktrace.Event {
	events := append([]sdktrace.Event(nil), s.ReadOnlySpan.Events()...)
	for i := range events {
		attrs := events[i].Attributes
		if !s.policy.InRegion {
			// An error's text, which chainKey tells what may be told of.
			attrs = withoutKey(attrs, "exception.message")
		}
		events[i].Attributes = s.attributes(attrs)
	}
	return events
}

func withoutKey(attrs []attribute.KeyValue, key attribute.Key) []attribute.KeyValue {
	out := make([]attribute.KeyValue, 0, len(attrs))
	for _, kv := range attrs {
		if kv.Key != key {
			out = append(out, kv)
		}
	}
	return out
}

func (s safeSpan) Links() []sdktrace.Link {
	links := append([]sdktrace.Link(nil), s.ReadOnlySpan.Links()...)
	for i := range links {
		// A request's caller writes what it likes in its tracestate.
		links[i].SpanContext = links[i].SpanContext.WithTraceState(trace.TraceState{})
		links[i].Attributes = s.attributes(links[i].Attributes)
	}
	return links
}

func (s safeSpan) SpanContext() trace.SpanContext {
	sc := s.ReadOnlySpan.SpanContext()
	if s.policy.InRegion {
		return sc
	}
	return sc.WithTraceState(trace.TraceState{})
}

func (s safeSpan) Status() sdktrace.Status {
	st := s.ReadOnlySpan.Status()
	if s.policy.InRegion {
		st.Description = redact.Scrub(st.Description)
	} else {
		st.Description = "" // most often an error's text
	}
	return st
}

// safeMetrics is the view of every metric that keeps the attributes policy
// lets leave the service. An exemplar would carry those it drops, so it is
// given none.
func safeMetrics(policy redact.Policy) sdkmetric.View {
	return func(i sdkmetric.Instrument) (sdkmetric.Stream, bool) {
		outgoing := redact.Outgoing(strings.HasPrefix(i.Name, "http.client."))
		return sdkmetric.Stream{
			Name: i.Name, Description: i.Description, Unit: i.Unit,
			AttributeFilter: func(kv attribute.KeyValue) bool {
				return policy.Metric(string(kv.Key), kv.Value.AsInterface(), outgoing)
			},
			ExemplarReservoirProviderSelector: func(agg sdkmetric.Aggregation) exemplar.ReservoirProvider {
				next := sdkmetric.DefaultExemplarReservoirProviderSelector(agg)
				return func(attrs attribute.Set) exemplar.Reservoir { return bareReservoir{next(attrs)} }
			},
		}, true
	}
}

// bareReservoir keeps exemplars without the attributes a view dropped.
type bareReservoir struct{ exemplar.Reservoir }

func (r bareReservoir) Offer(ctx context.Context, t time.Time, v exemplar.Value, _ []attribute.KeyValue) {
	r.Reservoir.Offer(ctx, t, v, nil)
}

// otherLogs applies policy to the records that did not come through
// LogHandler, which applies it to its own: those code makes with
// OpenTelemetry's own logger. Their bodies are no constants anyone checks.
type otherLogs struct{ policy redact.Policy }

func (p otherLogs) OnEmit(_ context.Context, r *sdklog.Record) error {
	if r.InstrumentationScope().Name == logScope {
		return nil
	}
	body := "[text]"
	if p.policy.InRegion {
		body = redact.Scrub(r.Body().String())
	}
	r.SetBody(attribute.StringValue(body))
	var attrs []attribute.KeyValue
	r.WalkAttributes(func(kv attribute.KeyValue) bool {
		attrs = append(attrs, kv)
		return true
	})
	r.SetAttributes(safeAttributes(p.policy, attrs, false)...)
	return nil
}

func (otherLogs) Enabled(context.Context, sdklog.EnabledParameters) bool { return false }
func (otherLogs) Shutdown(context.Context) error                         { return nil }
func (otherLogs) ForceFlush(context.Context) error                       { return nil }
