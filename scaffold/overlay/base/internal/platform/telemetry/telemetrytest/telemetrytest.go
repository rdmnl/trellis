// Package telemetrytest records, in memory, the spans and metrics the code
// under test makes, so a test can check them. Its types are plain Go: a
// test needs no OpenTelemetry package of its own.
package telemetrytest

import (
	"context"
	"errors"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// Recorder holds what the code under test recorded since Record.
type Recorder struct {
	spans   *tracetest.SpanRecorder
	metrics *sdkmetric.ManualReader
}

// Record makes the process's tracer and meter providers record in memory,
// with the W3C trace context propagator, until the test ends, when the
// previous ones are restored.
//
// Call it before building what the test runs: an instrument stays bound to
// the provider it was created with. A test that calls Record changes
// process-wide state, so it does not run in parallel (no t.Parallel).
func Record(t testing.TB) *Recorder {
	t.Helper()
	r := &Recorder{spans: tracetest.NewSpanRecorder(), metrics: sdkmetric.NewManualReader()}
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(r.spans))
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(r.metrics))
	prevT, prevM, prevP := otel.GetTracerProvider(), otel.GetMeterProvider(), otel.GetTextMapPropagator()
	otel.SetTracerProvider(tp)
	otel.SetMeterProvider(mp)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() {
		otel.SetTracerProvider(prevT)
		otel.SetMeterProvider(prevM)
		otel.SetTextMapPropagator(prevP)
		if err := errors.Join(tp.Shutdown(context.Background()), mp.Shutdown(context.Background())); err != nil {
			t.Errorf("stop recording telemetry: %v", err)
		}
	})
	return r
}

// Span is a finished span, as a test checks it.
type Span struct {
	Name       string
	Kind       string            // server, client, producer, consumer or internal
	Attributes map[string]string // each value as text (true, 42, POST)
	Error      bool              // its status is Error
	Status     string            // its status description, for an error
	TraceID    string
	SpanID     string
	ParentID   string // "" for a span that starts its trace
	Events     []string
	Links      []Link // the spans it links to, often in other traces
}

// Link is a span's link to another span: a job's run to the request that
// queued it, say.
type Link struct {
	TraceID    string
	SpanID     string
	Attributes map[string]string
}

// Spans are the spans that finished, in the order they finished.
func (r *Recorder) Spans() []Span {
	var out []Span
	for _, s := range r.spans.Ended() {
		sp := Span{
			Name:       s.Name(),
			Kind:       s.SpanKind().String(),
			Attributes: attributes(s.Attributes()),
			Error:      s.Status().Code == codes.Error,
			Status:     s.Status().Description,
			TraceID:    s.SpanContext().TraceID().String(),
			SpanID:     s.SpanContext().SpanID().String(),
		}
		if s.Parent().IsValid() {
			sp.ParentID = s.Parent().SpanID().String()
		}
		for _, e := range s.Events() {
			sp.Events = append(sp.Events, e.Name)
		}
		for _, l := range s.Links() {
			sp.Links = append(sp.Links, Link{
				TraceID:    l.SpanContext.TraceID().String(),
				SpanID:     l.SpanContext.SpanID().String(),
				Attributes: attributes(l.Attributes),
			})
		}
		out = append(out, sp)
	}
	return out
}

// Span is the last finished span named name; the test fails when there is
// none.
func (r *Recorder) Span(t testing.TB, name string) Span {
	t.Helper()
	spans := r.Spans()
	for i := len(spans) - 1; i >= 0; i-- {
		if spans[i].Name == name {
			return spans[i]
		}
	}
	var names []string
	for _, s := range spans {
		names = append(names, s.Name)
	}
	t.Fatalf("no finished span %q; the finished spans: %q", name, names)
	return Span{}
}

// Value is metric name's value now, over its data points whose attributes
// include attrs, given as key and value pairs ("module", "orders"): a
// counter's or up-down counter's sum, a gauge's last value, a histogram's
// count of recordings. The test fails when no instrument named name has
// recorded anything.
func (r *Recorder) Value(t testing.TB, name string, attrs ...string) float64 {
	t.Helper()
	if len(attrs)%2 != 0 {
		t.Fatalf("Value(%q): attrs are key and value pairs, got %q", name, attrs)
	}
	var rm metricdata.ResourceMetrics
	if err := r.metrics.Collect(context.Background(), &rm); err != nil {
		t.Fatalf("collect metrics: %v", err)
	}
	var seen []string
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			seen = append(seen, m.Name)
			if m.Name == name {
				return value(m.Data, attrs)
			}
		}
	}
	t.Fatalf("no metric %q; the metrics recorded: %q", name, seen)
	return 0
}

// value sums data's points whose attributes include attrs.
func value(data metricdata.Aggregation, attrs []string) float64 {
	var v float64
	switch d := data.(type) {
	case metricdata.Sum[int64]:
		for _, p := range d.DataPoints {
			if match(p.Attributes, attrs) {
				v += float64(p.Value)
			}
		}
	case metricdata.Sum[float64]:
		for _, p := range d.DataPoints {
			if match(p.Attributes, attrs) {
				v += p.Value
			}
		}
	case metricdata.Gauge[int64]:
		for _, p := range d.DataPoints {
			if match(p.Attributes, attrs) {
				v += float64(p.Value)
			}
		}
	case metricdata.Gauge[float64]:
		for _, p := range d.DataPoints {
			if match(p.Attributes, attrs) {
				v += p.Value
			}
		}
	case metricdata.Histogram[int64]:
		for _, p := range d.DataPoints {
			if match(p.Attributes, attrs) {
				v += float64(p.Count)
			}
		}
	case metricdata.Histogram[float64]:
		for _, p := range d.DataPoints {
			if match(p.Attributes, attrs) {
				v += float64(p.Count)
			}
		}
	}
	return v
}

// match reports whether set holds every key and value pair of attrs.
func match(set attribute.Set, attrs []string) bool {
	have := attributes(set.ToSlice())
	for i := 0; i < len(attrs); i += 2 {
		if v, ok := have[attrs[i]]; !ok || v != attrs[i+1] {
			return false
		}
	}
	return true
}

// attributes are kvs as text, by key.
func attributes(kvs []attribute.KeyValue) map[string]string {
	out := make(map[string]string, len(kvs))
	for _, kv := range kvs {
		out[string(kv.Key)] = kv.Value.String()
	}
	return out
}
