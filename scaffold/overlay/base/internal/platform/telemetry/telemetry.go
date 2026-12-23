// Package telemetry sets OpenTelemetry up for the service: traces, metrics
// and log records exported over OTLP/HTTP, the W3C trace context propagated,
// and the trace of each log record written into it.
//
// Instrumented code uses the OpenTelemetry API (otel.Tracer, otel.Meter);
// until Setup exports, the API records nothing and costs next to nothing.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/log/embedded"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/httpjson"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/redact"
)

// Config says whether and as what the service exports telemetry.
type Config struct {
	// Export turns exporting on. The exporters read the standard
	// OTEL_EXPORTER_OTLP_* variables: endpoint, headers, protocol options.
	Export bool
	// ServiceName names the service in the telemetry it exports.
	ServiceName string
	// ServiceVersion names its build (buildinfo), when known.
	ServiceVersion string
	// Process is what this process of the service runs (all, api or
	// worker), recorded as the resource attribute app.process. The
	// semantic conventions own service.* and process.* (the OS process), so
	// the attribute is in a namespace of the application's own.
	Process string
	// Policy is what the spans and metrics exported may carry: only what is
	// known to be safe, unless TELEMETRY_IN_REGION says the collector is in
	// the service's region. LogHandler takes it for the log records.
	Policy redact.Policy
}

// ProcessKey is the resource attribute naming what a process of the service
// runs.
const ProcessKey = attribute.Key("app.process")

// Resource is what the service's telemetry says about where it comes from:
// the SDK's defaults, the service's name and, when set, its version and the
// process.
func Resource(cfg Config) (*resource.Resource, error) {
	attrs := []attribute.KeyValue{semconv.ServiceName(cfg.ServiceName)}
	if cfg.ServiceVersion != "" {
		attrs = append(attrs, semconv.ServiceVersion(cfg.ServiceVersion))
	}
	if cfg.Process != "" {
		attrs = append(attrs, ProcessKey.String(cfg.Process))
	}
	res, err := resource.Merge(resource.Default(), resource.NewSchemaless(attrs...))
	if err != nil {
		return nil, fmt.Errorf("telemetry: resource: %w", err)
	}
	return res, nil
}

// Setup installs the W3C trace context propagator, the handler logging the
// SDK's own errors through logger and, when cfg.Export, tracer, meter and
// logger providers exporting over OTLP/HTTP: from then on, every record a
// LogHandler's logger writes is exported too. shutdown flushes and stops
// them.
func Setup(ctx context.Context, cfg Config, logger *slog.Logger) (shutdown func(context.Context) error, err error) {
	// The SDK reports what goes wrong in the background (an export that
	// fails) to this handler, which would print plain text otherwise. WARN:
	// a collector that is down is not an error of the service's own, and
	// is not reported to Sentry once per export.
	//
	// The record is not exported itself: it is about an export, often one
	// that cannot reach the collector.
	quiet := notExported(context.WithoutCancel(ctx))
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
		logger.WarnContext(quiet, "opentelemetry", "error", err)
	}))
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	if !cfg.Export {
		return func(context.Context) error { return nil }, nil
	}
	res, err := Resource(cfg)
	if err != nil {
		return nil, err
	}
	traces, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, fmt.Errorf("telemetry: trace exporter: %w", err)
	}
	metrics, err := otlpmetrichttp.New(ctx)
	if err != nil {
		return nil, fmt.Errorf("telemetry: metric exporter: %w", err)
	}
	logs, err := otlploghttp.New(ctx)
	if err != nil {
		return nil, fmt.Errorf("telemetry: log exporter: %w", err)
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(safeSpans{SpanExporter: traces, policy: cfg.Policy}), sdktrace.WithResource(res))
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metrics)), sdkmetric.WithResource(res), sdkmetric.WithView(safeMetrics(cfg.Policy)))
	lp := sdklog.NewLoggerProvider(sdklog.WithProcessor(otherLogs{cfg.Policy}), sdklog.WithProcessor(sdklog.NewBatchProcessor(logs)), sdklog.WithResource(res))
	otel.SetTracerProvider(explaining{next: tp})
	otel.SetMeterProvider(mp)
	otel.SetLoggerProvider(lp)
	return func(ctx context.Context) error {
		// Logs last: the other providers' shutdown may log.
		return errors.Join(tp.Shutdown(ctx), mp.Shutdown(ctx), lp.Shutdown(ctx))
	}, nil
}

// HTTPHandler traces and measures every request h serves. A span and the
// metrics name the route h's ServeMux matched (a span "GET /orders/{id}"),
// never the raw path. The mux says which on the request it serves, so a
// handler between that passes on a copy of its request carries the route
// back (httpjson.CarryBack). A request whose handler panics has its span's
// status say so.
//
// The span records the query with the value of each credential in it
// replaced by REDACTED, from the span's start, so no sampler, processor or
// exporter sees it; h still gets the request as sent. The credentials are
// the parameters token, access_token, refresh_token, id_token, code (an
// OAuth redirect's), key, api_key, apikey, client_secret, secret, password
// and signature, compared without case and with "-" read as "_".
// OpenTelemetry redacts presigned URLs' signatures (X-Amz-Signature, sig)
// itself.
//
// Each request is a trace of its own, linked to the one its traceparent
// names, if any: a caller the service does not know chooses neither its
// trace ID nor whether it is sampled, and its baggage is dropped.
// HTTPHandlerJoining continues the trace of those it does.
func HTTPHandler(h http.Handler) http.Handler {
	return HTTPHandlerJoining(h, func(*http.Request) bool { return false })
}

// HTTPHandlerJoining is HTTPHandler continuing the trace of a request joins
// reports true for: one of the deployment's own services
// (HTTP_TRUSTED_TRACES).
func HTTPHandlerJoining(h http.Handler, joins func(r *http.Request) bool) http.Handler {
	named := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// served may be a copy of r, the request otelhttp holds, which keeps
		// the redacted query.
		served := r
		if !joins(r) {
			served = r.WithContext(baggage.ContextWithoutBaggage(r.Context()))
		}
		if sent, ok := r.Context().Value(sentURL{}).(sentRequest); ok {
			served = served.WithContext(served.Context())
			served.URL, served.RequestURI = sent.url, sent.requestURI
		}
		span, panicked := trace.SpanFromContext(r.Context()), true
		defer func() {
			httpjson.CarryBack(r, served)
			if panicked {
				span.SetStatus(codes.Error, "the handler panicked")
				span.SetAttributes(panickedKey.Bool(true))
			}
			if r.Pattern != "" {
				// otelhttp names the span so too, but after a panic.
				route := httpjson.Route(r)
				span.SetName(redact.Method(r.Method) + " " + route)
				span.SetAttributes(semconv.HTTPRoute(route))
			}
		}()
		h.ServeHTTP(w, served)
		panicked = false
	})
	traced := otelhttp.NewHandler(named, "http", otelhttp.WithPublicEndpointFn(func(r *http.Request) bool { return !joins(r) }))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := redactQuery(r.URL.RawQuery)
		if query == r.URL.RawQuery {
			traced.ServeHTTP(w, r)
			return
		}
		sent := sentRequest{url: r.URL, requestURI: r.RequestURI}
		redacted := r.WithContext(context.WithValue(r.Context(), sentURL{}, sent))
		u := *r.URL
		u.RawQuery = query
		redacted.URL = &u
		redacted.RequestURI = u.RequestURI()
		defer httpjson.CarryBack(r, redacted)
		traced.ServeHTTP(w, redacted)
	})
}

// sentURL is the context key of the request's URL as sent, which
// HTTPHandler and Transport hand past otelhttp, whose spans get the query
// redacted.
type sentURL struct{}

// sentRequest is the request's URL and RequestURI as sent.
type sentRequest struct {
	url        *url.URL
	requestURI string
}

// redactQuery returns raw with the value of each credential parameter
// replaced by REDACTED, up to the next "&" (so text after a ";" goes
// too); raw itself when it has none.
func redactQuery(raw string) string {
	if raw == "" {
		return raw
	}
	params := strings.Split(raw, "&")
	redacted := false
	for i, p := range params {
		key, _, ok := strings.Cut(p, "=")
		if ok && redact.Credential(key) {
			params[i] = key + "=REDACTED"
			redacted = true
		}
	}
	if !redacted {
		return raw
	}
	return strings.Join(params, "&")
}

// Inject writes ctx's trace context into a message's headers, carrier, as
// the service's propagator writes it (W3C traceparent, tracestate and
// baggage): the message's consumer continues the trace with Extract. A
// broker client's headers kept as map[string][]string are a carrier as
// propagation.HeaderCarrier(headers); a propagation.MapCarrier is one for
// map[string]string.
func Inject(ctx context.Context, carrier propagation.TextMapCarrier) {
	otel.GetTextMapPropagator().Inject(ctx, carrier)
}

// Extract returns ctx continuing the trace whose context carrier, a
// message's headers, holds (what Inject wrote): the consumer's span is
// then a child of the producer's.
func Extract(ctx context.Context, carrier propagation.TextMapCarrier) context.Context {
	return otel.GetTextMapPropagator().Extract(ctx, carrier)
}

// HTTPClient returns an HTTP client for calling a service outside this one,
// from a gateway adapter: each request is a client span named after its
// method and host ("POST api.example.com"), and carries the trace context. A
// request gives up after timeout. Its span records the query with each
// credential's value redacted, as HTTPHandler's does, but the error of a
// request that fails holds its URL whole: send a credential in a header.
func HTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: Transport(http.DefaultTransport)}
}

// HTTPClientWith is HTTPClient with connections of its own, which tune sets
// up from the default transport's settings: for a service called many times a
// second, or one that needs other limits than the default's.
//
//	client := telemetry.HTTPClientWith(30*time.Second, func(t *http.Transport) {
//		t.MaxIdleConnsPerHost = 64 // 2 by default: the rest connect again
//		t.ResponseHeaderTimeout = 5 * time.Second
//	})
//
// A gateway makes one client, in its New; its Close calls
// client.CloseIdleConnections. tune gives t other dial timeouts with a
// DialContext of its own.
func HTTPClientWith(timeout time.Duration, tune func(t *http.Transport)) *http.Client {
	t, ok := http.DefaultTransport.(*http.Transport)
	if ok {
		t = t.Clone()
	} else { // replaced, process-wide: what Go's has that matters
		t = &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true, MaxIdleConns: 100,
			IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 10 * time.Second, ExpectContinueTimeout: time.Second}
	}
	tune(t)
	return &http.Client{Timeout: timeout, Transport: Transport(t)}
}

// Transport returns base recording each request as a client span, as
// HTTPClient's does, with otelhttp's opts.
func Transport(base http.RoundTripper, opts ...otelhttp.Option) http.RoundTripper {
	opts = append([]otelhttp.Option{otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
		return r.Method + " " + r.URL.Host
	})}, opts...)
	traced := otelhttp.NewTransport(roundTripper(func(r *http.Request) (*http.Response, error) {
		if sent, ok := r.Context().Value(sentURL{}).(sentRequest); ok {
			r = r.WithContext(context.WithValue(r.Context(), sentURL{}, nil))
			r.URL = sent.url
		}
		return base.RoundTrip(r)
	}), opts...)
	return closingTripper{base: base, roundTripper: func(r *http.Request) (*http.Response, error) {
		// Set on every request: its ctx may be a served request's, which
		// holds that one's URL.
		redacted := r.WithContext(context.WithValue(r.Context(), sentURL{}, sentRequest{url: r.URL}))
		u := *r.URL
		u.RawQuery = redactQuery(u.RawQuery)
		redacted.URL = &u
		resp, err := traced.RoundTrip(redacted)
		if resp != nil {
			resp.Request = r
		}
		return resp, err
	}}
}

// closingTripper is a round tripper over base whose idle connections
// http.Client.CloseIdleConnections closes.
type closingTripper struct {
	roundTripper
	base http.RoundTripper
}

func (c closingTripper) CloseIdleConnections() {
	if b, ok := c.base.(interface{ CloseIdleConnections() }); ok {
		b.CloseIdleConnections()
	}
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// LogHandler wraps h so that every record logged with a context inside a
// span carries the span's trace_id and span_id, and every one logged with a
// request's context its request_id, unless the record has one.
//
// Each record h writes is also exported over OTLP once Setup has turned
// exporting on (before, or without, it costs a check): the same message,
// level and attributes, as policy lets them leave the service, a
// time.Duration written as people read it ("11s") as in the service's own
// format. Its trace and span are the record's own fields there, which link
// it to its trace, not attributes. What h writes is complete.
func LogHandler(h slog.Handler, policy redact.Policy) slog.Handler {
	return logHandler{Handler: h, policy: policy, export: otelslog.NewHandler(logScope, otelslog.WithLoggerProvider(currentProvider{}))}
}

// logScope names the service's log records' instrumentation scope.
const logScope = "log/slog"

// currentProvider is the process's logger provider at the time a record is
// logged, not when the logger was made: the root makes its logger before
// Setup sets the provider up.
type currentProvider struct{ embedded.LoggerProvider }

func (currentProvider) Logger(name string, opts ...log.LoggerOption) log.Logger {
	return &currentLogger{name: name, opts: opts}
}

// currentLogger is the current provider's logger of its name.
type currentLogger struct {
	embedded.Logger
	name   string
	opts   []log.LoggerOption
	cached atomic.Pointer[providersLogger]
}

// providersLogger is a provider's logger.
type providersLogger struct {
	provider log.LoggerProvider
	logger   log.Logger
}

func (c *currentLogger) logger() log.Logger {
	p := otel.GetLoggerProvider()
	if pl := c.cached.Load(); pl != nil && pl.provider == p {
		return pl.logger
	}
	l := p.Logger(c.name, c.opts...)
	c.cached.Store(&providersLogger{provider: p, logger: l})
	return l
}

func (c *currentLogger) Emit(ctx context.Context, r log.Record) { c.logger().Emit(ctx, r) }

func (c *currentLogger) Enabled(ctx context.Context, p log.EnabledParameters) bool {
	return c.logger().Enabled(ctx, p)
}

type logHandler struct {
	slog.Handler
	export slog.Handler // the same records, over OTLP
	policy redact.Policy
	groups string // the open groups, "a.b."
	named  bool   // the logger has a request_id of its own
}

func (l logHandler) Handle(ctx context.Context, r slog.Record) error {
	if id := httpjson.RequestIDOf(ctx); id != "" && !l.named {
		named := false
		r.Attrs(func(a slog.Attr) bool {
			named = a.Key == requestID
			return !named
		})
		if !named {
			r.AddAttrs(slog.String(requestID, id))
		}
	}
	var exportErr error // none in practice: the SDK reports a failed export itself
	if ctx.Value(noExport{}) == nil && l.export.Enabled(ctx, r.Level) {
		message, attrs := l.policy.Message(ctx, r.Message)
		exported := slog.NewRecord(r.Time, r.Level, message, r.PC)
		r.Attrs(func(a slog.Attr) bool {
			attrs = append(attrs, a)
			return true
		})
		for _, a := range l.policy.LogAttrs(l.groups, attrs) {
			exported.AddAttrs(readable(a))
		}
		exportErr = l.export.Handle(ctx, exported)
	}
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		r.AddAttrs(slog.String("trace_id", sc.TraceID().String()), slog.String("span_id", sc.SpanID().String()))
	}
	return errors.Join(l.Handler.Handle(ctx, r), exportErr)
}

// noExport is the context key of a record logged without being exported.
type noExport struct{}

// notExported returns ctx whose records LogHandler writes but does not
// export.
func notExported(ctx context.Context) context.Context {
	return context.WithValue(ctx, noExport{}, true)
}

// readable is a, a time.Duration in it written as people read it, as the
// service's own format writes it.
func readable(a slog.Attr) slog.Attr {
	switch a.Value.Kind() {
	case slog.KindDuration:
		a.Value = slog.StringValue(a.Value.Duration().String())
	case slog.KindGroup:
		group := a.Value.Group()
		attrs := make([]slog.Attr, len(group))
		for i, g := range group {
			attrs[i] = readable(g)
		}
		a.Value = slog.GroupValue(attrs...)
	}
	return a
}

// requestID is the attribute naming the request a record is about.
const requestID = "request_id"

func (l logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	named := l.named || slices.ContainsFunc(attrs, func(a slog.Attr) bool { return a.Key == requestID })
	exported := l.policy.LogAttrs(l.groups, attrs)
	for i, a := range exported {
		exported[i] = readable(a)
	}
	l.Handler, l.export, l.named = l.Handler.WithAttrs(attrs), l.export.WithAttrs(exported), named
	return l
}

func (l logHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return l
	}
	l.Handler, l.export, l.groups = l.Handler.WithGroup(name), l.export.WithGroup(name), l.groups+name+"."
	return l
}
