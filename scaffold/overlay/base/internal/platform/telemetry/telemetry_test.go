package telemetry_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/log/noop"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/httpjson"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/redact"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/telemetry"
)

func record(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	rec := tracetest.NewSpanRecorder()
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })
	return rec
}

func TestHTTPHandlerNamesSpansByRoute(t *testing.T) {
	rec := record(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /orders/{id}", func(http.ResponseWriter, *http.Request) {})
	srv := httptest.NewServer(telemetry.HTTPHandler(mux))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/orders/42")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	spans := rec.Ended()
	if len(spans) != 1 || spans[0].Name() != "GET /orders/{id}" {
		var names []string
		for _, s := range spans {
			names = append(names, s.Name())
		}
		t.Errorf("spans %q, want one named after the route", names)
	}
}

func TestHTTPHandlerRedactsCredentialsInTheQuery(t *testing.T) {
	for _, tc := range []struct{ query, recorded string }{
		{"token=s3cret&size=2", "token=REDACTED&size=2"},
		{"page=2&Access-Token=s3cret", "page=2&Access-Token=REDACTED"},
		{"%74oken=s3cret", "%74oken=REDACTED"},
		{"token=s3cret;x=1&size=2", "token=REDACTED&size=2"},
		{"X-Amz-Signature=s3cret", "X-Amz-Signature=REDACTED"},
		{"size=2&tokens=3", "size=2&tokens=3"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			rec := record(t)
			var seen, seenURI string
			mux := http.NewServeMux()
			mux.HandleFunc("GET /files/{id}", func(_ http.ResponseWriter, r *http.Request) {
				seen, seenURI = r.URL.RawQuery, r.RequestURI
			})
			srv := httptest.NewServer(telemetry.HTTPHandler(mux))
			defer srv.Close()
			resp, err := http.Get(srv.URL + "/files/7?" + tc.query)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if seen != tc.query || seenURI != "/files/7?"+tc.query {
				t.Errorf("the route got %q (%q), want the query as sent", seen, seenURI)
			}
			spans := rec.Ended()
			if len(spans) != 1 {
				t.Fatalf("%d spans, want 1", len(spans))
			}
			var got string
			for _, a := range spans[0].Attributes() {
				if a.Key == "url.query" {
					got = a.Value.AsString()
				}
			}
			if got != tc.recorded || spans[0].Name() != "GET /files/{id}" {
				t.Errorf("span %q recorded url.query %q, want %q", spans[0].Name(), got, tc.recorded)
			}
		})
	}
}

func TestHTTPHandlerRedactsBeforeTheSpanStarts(t *testing.T) {
	var atStart string
	starts := startHook(func(s sdktrace.ReadWriteSpan) {
		for _, a := range s.Attributes() {
			if a.Key == "url.query" {
				atStart = a.Value.AsString()
			}
		}
	})
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(starts)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })
	srv := httptest.NewServer(telemetry.HTTPHandler(http.NewServeMux()))
	defer srv.Close()
	resp, err := http.Get(srv.URL + "/?access_token=s3cret")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if atStart != "access_token=REDACTED" {
		t.Errorf("a processor saw url.query %q at the span's start", atStart)
	}
}

// startHook is a span processor that calls its function on each span's
// start.
type startHook func(sdktrace.ReadWriteSpan)

func (h startHook) OnStart(_ context.Context, s sdktrace.ReadWriteSpan) { h(s) }
func (startHook) OnEnd(sdktrace.ReadOnlySpan)                           {}
func (startHook) Shutdown(context.Context) error                        { return nil }
func (startHook) ForceFlush(context.Context) error                      { return nil }

func TestLogHandlerAddsTheTrace(t *testing.T) {
	record(t)
	var buf bytes.Buffer
	logger := slog.New(telemetry.LogHandler(slog.NewTextHandler(&buf, nil), redact.Policy{})).With("k", "v")
	ctx, span := otel.Tracer("test").Start(context.Background(), "op")
	defer span.End()
	logger.InfoContext(ctx, "hello")
	want := "trace_id=" + trace.SpanContextFromContext(ctx).TraceID().String()
	if !strings.Contains(buf.String(), want) || !strings.Contains(buf.String(), "k=v") {
		t.Errorf("log %q lacks %s or the logger's attributes", buf.String(), want)
	}
	buf.Reset()
	logger.Info("no context")
	if strings.Contains(buf.String(), "trace_id") {
		t.Errorf("log %q has a trace without a context", buf.String())
	}
}

// TestLogHandlerAddsTheRequest: a line logged with a request's context, or
// one derived from it, says which request, once.
func TestLogHandlerAddsTheRequest(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(telemetry.LogHandler(slog.NewTextHandler(&buf, nil), redact.Policy{}))
	h := httpjson.Handler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		ctx := context.WithoutCancel(r.Context())
		logger.InfoContext(ctx, "plain")
		logger.With("k", "v").InfoContext(ctx, "with")
		logger.InfoContext(ctx, "own", "request_id", "req-1")
		logger.With("request_id", "req-1").With("k", "v").InfoContext(ctx, "own logger")
		logger.Info("no context")
	}), httpjson.Options{})
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("X-Request-ID", "req-1")
	h.ServeHTTP(httptest.NewRecorder(), r)
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	for i, want := range []int{1, 1, 1, 1, 0} {
		if n := strings.Count(lines[i], "request_id=req-1"); n != want {
			t.Errorf("%q names the request %d times, want %d", lines[i], n, want)
		}
	}
}

// TestHTTPClientWith: a client with connections of its own is traced, tuned,
// leaves the default transport alone, and closes its idle connections.
func TestHTTPClientWith(t *testing.T) {
	rec := record(t)
	closed := make(chan struct{}, 4)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateClosed {
			closed <- struct{}{}
		}
	}
	srv.Start()
	defer srv.Close()
	client := telemetry.HTTPClientWith(time.Second, func(t *http.Transport) { t.MaxIdleConnsPerHost = 64 })
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if n := len(rec.Ended()); n != 1 {
		t.Errorf("%d spans ended, want the call's", n)
	}
	if d, ok := http.DefaultTransport.(*http.Transport); !ok || d.MaxIdleConnsPerHost != 0 {
		t.Error("the default transport was tuned")
	}
	client.CloseIdleConnections()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Error("CloseIdleConnections leaves the client's connection open")
	}
}

func TestHTTPClientTracesCalls(t *testing.T) {
	rec := record(t)
	prev := otel.GetTextMapPropagator()
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { otel.SetTextMapPropagator(prev) })

	var traceparent string
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		traceparent = r.Header.Get("traceparent")
	}))
	defer srv.Close()

	ctx, parent := otel.Tracer("test").Start(t.Context(), "handle")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/charges", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := telemetry.HTTPClient(5 * time.Second).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	parent.End()

	host := strings.TrimPrefix(srv.URL, "http://")
	for _, s := range rec.Ended() {
		if s.Name() == "POST "+host {
			if s.Parent().SpanID() != parent.SpanContext().SpanID() || s.SpanKind() != trace.SpanKindClient {
				t.Error("the call's span is not a client span of the caller's")
			}
			if !strings.Contains(traceparent, s.SpanContext().TraceID().String()) {
				t.Errorf("the request carried traceparent %q, not the call's trace", traceparent)
			}
			return
		}
	}
	t.Errorf("no span named %q", "POST "+host)
}

// TestHTTPClientRedactsCredentialsInTheQuery: a call's span never has the
// key its URL carries; the service called gets it. Also from a request whose
// own query holds a credential.
func TestHTTPClientRedactsCredentialsInTheQuery(t *testing.T) {
	rec := record(t)
	var got string
	api := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.URL.RawQuery }))
	defer api.Close()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /rates", func(_ http.ResponseWriter, r *http.Request) {
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, api.URL+"/v1?key=s3cret&q=eur", nil)
		if err != nil {
			t.Error(err)
			return
		}
		resp, err := telemetry.HTTPClient(5 * time.Second).Do(req)
		if err != nil {
			t.Error(err)
			return
		}
		resp.Body.Close()
		if resp.Request.URL.RawQuery != "key=s3cret&q=eur" {
			t.Errorf("the response's request has query %q", resp.Request.URL.RawQuery)
		}
	})
	telemetry.HTTPHandler(mux).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/rates?token=s3cret", nil))
	if got != "key=s3cret&q=eur" {
		t.Errorf("the service called got query %q", got)
	}
	if n := len(rec.Ended()); n != 2 {
		t.Fatalf("%d spans, want the request's and the call's", n)
	}
	for _, s := range rec.Ended() {
		if attrs := fmt.Sprint(s.Attributes()); strings.Contains(attrs, "s3cret") || !strings.Contains(attrs, "REDACTED") {
			t.Errorf("span %q: %s", s.Name(), attrs)
		}
	}
}

// TestWhoseTraceIsJoined: a request the service does not know begins a
// trace of its own, linked to the one it names, with none of its baggage;
// one of the deployment's own continues its trace.
func TestWhoseTraceIsJoined(t *testing.T) {
	rec := record(t)
	prev := otel.GetTextMapPropagator()
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	t.Cleanup(func() { otel.SetTextMapPropagator(prev) })
	const theirs = "0af7651916cd43dd8448eb211c80319c"
	var bag string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /orders", func(_ http.ResponseWriter, r *http.Request) { bag = baggage.FromContext(r.Context()).String() })
	for _, own := range []bool{false, true} {
		r := httptest.NewRequest(http.MethodGet, "/orders", nil)
		r.Header.Set("traceparent", "00-"+theirs+"-b7ad6b7169203331-01")
		r.Header.Set("baggage", "who=them")
		telemetry.HTTPHandlerJoining(mux, func(*http.Request) bool { return own }).ServeHTTP(httptest.NewRecorder(), r)
		spans := rec.Ended()
		s := spans[len(spans)-1]
		if s.Name() != "GET /orders" {
			t.Errorf("own service %t: span %q, want GET /orders", own, s.Name())
		}
		if joined := s.SpanContext().TraceID().String() == theirs; joined != own {
			t.Errorf("own service %t: the trace is joined: %t", own, joined)
		}
		if linked := len(s.Links()) == 1 && s.Links()[0].SpanContext.TraceID().String() == theirs; linked == own {
			t.Errorf("own service %t: linked to the trace it names: %t", own, linked)
		}
		if (bag != "") != own {
			t.Errorf("own service %t: its baggage is %q", own, bag)
		}
	}
}

// TestHTTPHandlerAfterAPanic: the span of a request whose handler panics is
// named after its route, and failed.
func TestHTTPHandlerAfterAPanic(t *testing.T) {
	rec := record(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /orders/{id}", func(http.ResponseWriter, *http.Request) { panic("boom") })
	func() {
		defer func() {
			if p := recover(); p != "boom" {
				t.Errorf("recovered %v, want the handler's panic", p)
			}
		}()
		telemetry.HTTPHandler(mux).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/orders/1", nil))
	}()
	if s := rec.Ended(); len(s) != 1 || s[0].Name() != "GET /orders/{id}" || s[0].Status().Code != codes.Error {
		t.Errorf("spans %v, want one failed GET /orders/{id}", s)
	}
}

// TestMessageHeadersCarryTheTrace: a message's headers Inject writes let
// its consumer continue the producer's trace with Extract.
func TestMessageHeadersCarryTheTrace(t *testing.T) {
	rec := record(t)
	prev := otel.GetTextMapPropagator()
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { otel.SetTextMapPropagator(prev) })

	ctx, produce := otel.Tracer("test").Start(t.Context(), "publish")
	headers := map[string][]string{"Msg-Id": {"m-1"}} // a broker client's headers
	telemetry.Inject(ctx, propagation.HeaderCarrier(headers))
	produce.End()

	_, consume := otel.Tracer("test").Start(telemetry.Extract(t.Context(), propagation.HeaderCarrier(headers)), "consume")
	consume.End()
	for _, s := range rec.Ended() {
		if s.Name() == "consume" && (s.Parent().SpanID() != produce.SpanContext().SpanID() || s.SpanContext().TraceID() != produce.SpanContext().TraceID()) {
			t.Errorf("the consumer's span is not the producer's child; headers %v", headers)
		}
	}
}

func TestResourceNamesTheProcess(t *testing.T) {
	res, err := telemetry.Resource(telemetry.Config{ServiceName: "shop", Process: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := res.Set().Value(telemetry.ProcessKey); !ok || v.AsString() != "worker" {
		t.Errorf("app.process = %v (%v), want worker", v.AsString(), ok)
	}
	res, err = telemetry.Resource(telemetry.Config{ServiceName: "shop"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := res.Set().Value(telemetry.ProcessKey); ok {
		t.Error("app.process is set without a process")
	}
}

func TestResourceNamesTheVersion(t *testing.T) {
	for version, want := range map[string]bool{"v1.4.2": true, "": false} {
		res, err := telemetry.Resource(telemetry.Config{ServiceName: "shop", ServiceVersion: version})
		if err != nil {
			t.Fatal(err)
		}
		v, ok := res.Set().Value("service.version")
		if ok != want || (ok && v.AsString() != version) {
			t.Errorf("ServiceVersion %q: service.version = %q (%v)", version, v.AsString(), ok)
		}
	}
}

// TestSetupLogsSDKErrors: an error the SDK reports in the background, such
// as a failed export, is a WARN record of the service's logger, not a line
// of plain text.
func TestSetupLogsSDKErrors(t *testing.T) {
	prevHandler, prevProp := otel.GetErrorHandler(), otel.GetTextMapPropagator()
	t.Cleanup(func() {
		otel.SetErrorHandler(prevHandler)
		otel.SetTextMapPropagator(prevProp)
	})
	var b bytes.Buffer
	shutdown, err := telemetry.Setup(t.Context(), telemetry.Config{ServiceName: "shop"}, slog.New(slog.NewJSONHandler(&b, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	otel.Handle(errors.New("traces export: no such host"))
	if got := b.String(); !strings.Contains(got, `"level":"WARN","msg":"opentelemetry","error":"traces export: no such host"`) {
		t.Errorf("the SDK's error was logged as %q", got)
	}
}

// exported records the log records exported through it.
type exported struct {
	mu      sync.Mutex
	records []sdklog.Record
}

func (e *exported) Export(_ context.Context, records []sdklog.Record) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, r := range records {
		e.records = append(e.records, r.Clone())
	}
	return nil
}
func (e *exported) Shutdown(context.Context) error   { return nil }
func (e *exported) ForceFlush(context.Context) error { return nil }

// exportLogs has the process export its log records into an exported, as
// Setup's provider would over OTLP, until the test ends.
func exportLogs(t *testing.T) *exported {
	t.Helper()
	e := &exported{}
	otel.SetLoggerProvider(sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewSimpleProcessor(e))))
	t.Cleanup(func() { otel.SetLoggerProvider(noop.NewLoggerProvider()) })
	return e
}

// attrsOf is a record's attributes, as text.
func attrsOf(r sdklog.Record) map[string]string {
	attrs := map[string]string{}
	r.WalkAttributes(func(kv attribute.KeyValue) bool {
		attrs[string(kv.Key)] = kv.Value.String()
		return true
	})
	return attrs
}

// TestLogHandlerExportsRecords: once exporting is on, a logger made before
// (as the root makes it) exports what it writes: the same message, level and
// attributes, its trace as the record's own, and a duration as the
// service's format writes it. Its own output is unchanged.
func TestLogHandlerExportsRecords(t *testing.T) {
	record(t)
	var buf bytes.Buffer
	logger := slog.New(telemetry.LogHandler(slog.NewJSONHandler(&buf, nil), redact.Policy{})).With("process", "worker")
	e := exportLogs(t)
	ctx, span := otel.Tracer("test").Start(context.Background(), "op")
	logger.WithGroup("job").WarnContext(ctx, "slow", "took", 11*time.Second)
	span.End()
	logger.Debug("below the level")

	if len(e.records) != 1 {
		t.Fatalf("%d records exported, want 1", len(e.records))
	}
	r := e.records[0]
	sc := trace.SpanContextFromContext(ctx)
	if r.Body().AsString() != "slow" || r.SeverityText() != "WARN" || r.TraceID() != sc.TraceID() || r.SpanID() != sc.SpanID() {
		t.Errorf("exported %q at %s in trace %s span %s; want slow at WARN in %s %s",
			r.Body().AsString(), r.SeverityText(), r.TraceID(), r.SpanID(), sc.TraceID(), sc.SpanID())
	}
	attrs := attrsOf(r)
	if attrs["process"] != "worker" || !strings.Contains(attrs["job"], "took") || !strings.Contains(attrs["job"], "11s") {
		t.Errorf("exported attributes %v; want process and the job's duration as 11s", attrs)
	}
	if _, ok := attrs["trace_id"]; ok {
		t.Errorf("the trace is exported as an attribute too: %v", attrs)
	}
	if !strings.Contains(buf.String(), `"trace_id":"`+sc.TraceID().String()+`"`) || !strings.Contains(buf.String(), `"took":11000000000`) {
		t.Errorf("the service's own output changed: %s", buf.String())
	}
}

// TestLogHandlerExportsNothingByDefault: without Setup's exporting (no
// endpoint), records are written as ever, and none is exported.
func TestLogHandlerExportsNothingByDefault(t *testing.T) {
	otel.SetLoggerProvider(noop.NewLoggerProvider())
	var buf bytes.Buffer
	slog.New(telemetry.LogHandler(slog.NewTextHandler(&buf, nil), redact.Policy{})).Info("hello")
	if !strings.Contains(buf.String(), "msg=hello") {
		t.Errorf("logged %q", buf.String())
	}
}

// TestSDKErrorsAreNotExported: the SDK's own errors, about an export that
// failed, are logged but not exported, or each failed export would queue
// another record to export.
func TestSDKErrorsAreNotExported(t *testing.T) {
	prevHandler, prevProp := otel.GetErrorHandler(), otel.GetTextMapPropagator()
	t.Cleanup(func() {
		otel.SetErrorHandler(prevHandler)
		otel.SetTextMapPropagator(prevProp)
	})
	e := exportLogs(t)
	var buf bytes.Buffer
	logger := slog.New(telemetry.LogHandler(slog.NewJSONHandler(&buf, nil), redact.Policy{}))
	if _, err := telemetry.Setup(t.Context(), telemetry.Config{ServiceName: "shop"}, logger); err != nil {
		t.Fatal(err)
	}
	otel.Handle(errors.New("logs export: connection refused"))
	if !strings.Contains(buf.String(), "logs export: connection refused") || len(e.records) != 0 {
		t.Errorf("logged %q, exported %d records; want it logged and not exported", buf.String(), len(e.records))
	}
}

// TestSetupExportsLogsOverOTLP: with exporting on, a record reaches the
// endpoint OTEL_EXPORTER_OTLP_ENDPOINT names, at /v1/logs, by the time
// shutdown returns, naming the service.
func TestSetupExportsLogsOverOTLP(t *testing.T) {
	var (
		mu    sync.Mutex
		paths []string
		logs  []byte
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		mu.Lock()
		defer mu.Unlock()
		paths = append(paths, r.URL.Path)
		if r.URL.Path == "/v1/logs" {
			logs = append(logs, body...)
		}
	}))
	defer srv.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", srv.URL)
	prevT, prevM, prevHandler := otel.GetTracerProvider(), otel.GetMeterProvider(), otel.GetErrorHandler()
	t.Cleanup(func() {
		otel.SetTracerProvider(prevT)
		otel.SetMeterProvider(prevM)
		otel.SetErrorHandler(prevHandler)
		otel.SetLoggerProvider(noop.NewLoggerProvider())
	})
	var buf bytes.Buffer
	logger := slog.New(telemetry.LogHandler(slog.NewJSONHandler(&buf, nil), redact.Policy{}))
	shutdown, err := telemetry.Setup(t.Context(), telemetry.Config{Export: true, ServiceName: "shop"}, logger)
	if err != nil {
		t.Fatal(err)
	}
	logger.Info("order placed", "order", "o-42", "module", "orders")
	if err := shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, want := range []string{"order placed", "orders", "shop"} {
		if !bytes.Contains(logs, []byte(want)) {
			t.Errorf("the logs exported (to %v) lack %q", paths, want)
		}
	} // The service's own log says what the exported record withholds.
	if bytes.Contains(logs, []byte("o-42")) || !strings.Contains(buf.String(), "o-42") {
		t.Errorf("order o-42 is to stay in the service's own log: %s", buf.String())
	}
}
