package telemetrytest_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/telemetry"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/telemetry/telemetrytest"
)

// TestRecordsSpans: spans are seen with their kind, attributes, status and
// parent, including a client span of telemetry.HTTPClient, in the same
// trace as its caller's.
func TestRecordsSpans(t *testing.T) {
	rec := telemetrytest.Record(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Traceparent") == "" {
			t.Error("the call carries no trace context")
		}
	}))
	defer srv.Close()

	ctx, parent := otel.Tracer("test").Start(context.Background(), "import orders")
	parent.SetAttributes(attribute.String("source", "csv"), attribute.Int("attempt", 2))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := telemetry.HTTPClient(5 * time.Second).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	parent.SetStatus(codes.Error, "bad row")
	parent.RecordError(errors.New("bad row"))
	parent.End()

	imp := rec.Span(t, "import orders")
	if imp.Kind != "internal" || imp.Attributes["source"] != "csv" || imp.Attributes["attempt"] != "2" ||
		!imp.Error || imp.Status != "bad row" || imp.ParentID != "" || len(imp.Events) != 1 {
		t.Errorf("import orders = %+v", imp)
	}
	var client telemetrytest.Span
	for _, s := range rec.Spans() {
		if s.Kind == "client" {
			client = s
		}
	}
	if client.ParentID != imp.SpanID || client.TraceID != imp.TraceID {
		t.Errorf("the client span %+v is not import orders's child", client)
	}
}

// TestRecordsLinks: a span started with a link to a span of another trace
// (a job's run, linked to the request that queued it) shows the link.
func TestRecordsLinks(t *testing.T) {
	rec := telemetrytest.Record(t)
	tracer := otel.Tracer("test")
	_, queued := tracer.Start(context.Background(), "queue import")
	queued.End()
	from := queued.SpanContext()
	_, run := tracer.Start(context.Background(), "run import",
		trace.WithLinks(trace.Link{SpanContext: from, Attributes: []attribute.KeyValue{attribute.String("reason", "queued by")}}))
	run.End()

	got := rec.Span(t, "run import")
	want := telemetrytest.Link{TraceID: from.TraceID().String(), SpanID: from.SpanID().String(), Attributes: map[string]string{"reason": "queued by"}}
	if len(got.Links) != 1 || got.Links[0].TraceID != want.TraceID || got.Links[0].SpanID != want.SpanID ||
		got.Links[0].Attributes["reason"] != "queued by" || got.TraceID == want.TraceID {
		t.Errorf("run import's links = %+v, want one link %+v in another trace", got.Links, want)
	}
	if q := rec.Span(t, "queue import"); len(q.Links) != 0 {
		t.Errorf("queue import has links %+v", q.Links)
	}
}

// TestValues: a counter's sum, a gauge's last value and a histogram's count,
// over the points whose attributes match.
func TestValues(t *testing.T) {
	rec := telemetrytest.Record(t)
	meter := otel.Meter("test")
	imports, err := meter.Int64Counter("imports")
	if err != nil {
		t.Fatal(err)
	}
	running, err := meter.Int64Gauge("imports.running")
	if err != nil {
		t.Fatal(err)
	}
	took, err := meter.Float64Histogram("import.duration")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	csv := metric.WithAttributes(attribute.String("source", "csv"))
	api := metric.WithAttributes(attribute.String("source", "api"))
	imports.Add(ctx, 2, csv)
	imports.Add(ctx, 1, api)
	running.Record(ctx, 3)
	took.Record(ctx, 1.5, csv)
	took.Record(ctx, 2.5, csv)

	for _, c := range []struct {
		name  string
		attrs []string
		want  float64
	}{
		{"imports", nil, 3},
		{"imports", []string{"source", "csv"}, 2},
		{"imports", []string{"source", "ftp"}, 0},
		{"imports.running", nil, 3},
		{"import.duration", []string{"source", "csv"}, 2},
	} {
		if got := rec.Value(t, c.name, c.attrs...); got != c.want {
			t.Errorf("Value(%q, %q) = %v, want %v", c.name, c.attrs, got, c.want)
		}
	}
}
