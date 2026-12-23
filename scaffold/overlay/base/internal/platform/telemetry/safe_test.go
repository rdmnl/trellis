package telemetry_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	otellog "go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/log/noop"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/problem"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/httpjson"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/redact"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/telemetry"
)

// What a customer wrote, or what is theirs, in every place below.
const (
	customer = "Sara Al Harbi"
	phone    = "+971501234567"
	arabic   = "سارة الحربي"
	title    = `the "Q3 layoffs" plan`
	apiKey   = "sk-example-0123456789abcdef"
	token    = "s3cr3tpathtoken"
	phoneInt = 971501234567
)

var words = []string{customer, phone, arabic, title, apiKey}

// collector is an OTLP collector keeping what it is sent, by signal.
type collector struct {
	mu   sync.Mutex
	sent map[string][]byte
}

func (c *collector) ServeHTTP(_ http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		panic(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent[r.URL.Path] = append(c.sent[r.URL.Path], body...)
}

// exportAll sets exporting up with policy, runs f, and returns what the
// collector was sent and what the service logged itself.
func exportAll(t *testing.T, policy redact.Policy, f func(logger *slog.Logger)) (sent map[string][]byte, logged string) {
	t.Helper()
	c := &collector{sent: map[string][]byte{}}
	srv := httptest.NewServer(c)
	defer srv.Close()
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", srv.URL)
	prevT, prevM, prevH, prevP := otel.GetTracerProvider(), otel.GetMeterProvider(), otel.GetErrorHandler(), otel.GetTextMapPropagator()
	t.Cleanup(func() {
		otel.SetTracerProvider(prevT)
		otel.SetMeterProvider(prevM)
		otel.SetErrorHandler(prevH)
		otel.SetTextMapPropagator(prevP)
		otel.SetLoggerProvider(noop.NewLoggerProvider())
	})
	var buf bytes.Buffer
	logger := slog.New(telemetry.LogHandler(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}), policy))
	shutdown, err := telemetry.Setup(t.Context(), telemetry.Config{Export: true, ServiceName: "shop", Policy: policy}, logger)
	if err != nil {
		t.Fatal(err)
	}
	f(logger)
	if err := shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sent, buf.String()
}

type sqlError struct{ message string }

func (e *sqlError) Error() string  { return e.message }
func (*sqlError) SQLState() string { return "23505" }

// work logs, traces and measures each word everywhere one can be.
func work(logger *slog.Logger) {
	tracer := otel.Tracer("test")
	count, err := otel.Meter("test").Int64Counter("orders.saved")
	if err != nil {
		panic(err)
	}
	for _, w := range append(words, "") {
		if w == "" {
			w = customer // once more, in a panic below
		}
		wrapped := fmt.Errorf("save order of %s: %w", w, &sqlError{w})
		joined := errors.Join(errors.New(w), problem.Conflict("out_of_stock", w))
		ctx, span := tracer.Start(context.Background(), "save order", trace.WithAttributes(attribute.String("title", w), attribute.Int64("phone", phoneInt)))
		span.SetAttributes(attribute.StringSlice("names", []string{w}), attribute.String("reason", w+" "),
			attribute.String("module", "orders"), attribute.String("gen_ai.input.messages", w), attribute.String("gen_ai.output.messages", w),
			attribute.String("gen_ai.request.model", "model-1"), attribute.Int("gen_ai.usage.input_tokens", 5))
		span.AddEvent("retried", trace.WithAttributes(attribute.String("title", w), attribute.String("gen_ai.input.messages", w)))
		span.RecordError(wrapped)
		span.RecordError(joined, trace.WithStackTrace(true))
		span.SetStatus(codes.Error, wrapped.Error())
		for _, level := range []slog.Level{slog.LevelDebug, slog.LevelInfo, slog.LevelWarn, slog.LevelError} {
			logger.With("owner", w, "phone", phoneInt).WithGroup("job").Log(ctx, level, "order saved",
				"error", wrapped, "both", joined, "title", w, slog.Group("note", "title", w, "module", "orders"), "bytes", []byte(w), "struct", struct{ T string }{w}, "reason", w)
		}
		slog.New(redact.Library(logger.Handler(), "net/http")).Error("http: panic serving 10.1.2.3:4: " + w)
		count.Add(ctx, 1, metric.WithAttributes(attribute.String("title", w), attribute.String("module", "orders")))
		var r otellog.Record
		r.SetBody(attribute.StringValue(w))
		r.AddAttributes(attribute.String("title", w))
		otel.GetLoggerProvider().Logger("a module's own").Emit(ctx, r)
		span.End()
	}
	func() {
		defer func() {
			if recover() == nil {
				panic("the span's End took the panic")
			}
		}()
		_, span := tracer.Start(context.Background(), "panics")
		defer span.End()
		panic("boom for " + customer)
	}()
}

func has(sent []byte, word string) bool {
	quoted := strings.Trim(fmt.Sprintf("%q", word), `"`)
	return bytes.Contains(sent, []byte(word)) || bytes.Contains(sent, []byte(quoted))
}

// TestNothingOfACustomersLeaves: with the collector outside the region, no
// request it is sent holds a word of a customer's, as text or number, in an
// error, an attribute, a wrapped error, a span, a metric or a log record,
// while the service's own log has them all.
func TestNothingOfACustomersLeaves(t *testing.T) {
	sent, logged := exportAll(t, redact.Policy{}, work)
	for path, body := range sent {
		for _, w := range append(words, "layoffs", "Sara", "10.1.2.3", "gen_ai.input", "gen_ai.output") {
			if has(body, w) {
				t.Errorf("%s was sent %q", path, w)
			}
		}
		if bytes.Contains(body, binary.AppendUvarint(nil, phoneInt)) {
			t.Errorf("%s was sent the phone number, as a number", path)
		}
	}
	for path, wants := range map[string][]string{
		"/v1/traces":  {"save order", "*fmt.wrapError > *telemetry_test.sqlError (SQLSTATE 23505)", "code out_of_stock, HTTP 409", "gen_ai.request.model", "model-1", "retried", "[text]", "[number]", "telemetry_test.work"},
		"/v1/logs":    {"order saved", "SQLSTATE 23505", "net/http log", "[text]", "[number]"},
		"/v1/metrics": {"orders.saved", "orders"},
	} {
		for _, want := range wants {
			if !bytes.Contains(sent[path], []byte(want)) {
				t.Errorf("%s was not sent %q", path, want)
			}
		}
	}
	for _, w := range append(words, "971501234567") {
		if !has([]byte(logged), w) {
			t.Errorf("the service's own log lacks %q", w)
		}
	}
}

// TestInTheRegionTextsAreScrubbed: with the collector in the region, words
// are sent, and credentials are not.
func TestInTheRegionTextsAreScrubbed(t *testing.T) {
	sent, _ := exportAll(t, redact.Policy{InRegion: true}, func(logger *slog.Logger) {
		work(logger)
		ctx, span := otel.Tracer("test").Start(context.Background(), "call")
		err := errors.New(`Get "https://api.example.com/hooks/` + token + `?a=b" for sara@example.com: EOF; GET /reports/opened/` + token)
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		span.SetAttributes(attribute.String("url.path", "/reports/opened/"+token))
		logger.ErrorContext(ctx, "call failed", "error", err, "path", "/reports/opened/"+token)
		span.End()
	})
	for path, body := range sent {
		for _, w := range []string{apiKey, token, "sara@example.com"} {
			if has(body, w) {
				t.Errorf("%s was sent %q", path, w)
			}
		}
	}
	for _, path := range []string{"/v1/traces", "/v1/logs"} {
		for _, want := range []string{customer, arabic, "layoffs", "https://api.example.com/[redacted]", "[email]", "[token]"} {
			if !bytes.Contains(sent[path], []byte(want)) {
				t.Errorf("%s was not sent %q", path, want)
			}
		}
	}
	if !bytes.Contains(sent["/v1/traces"], []byte("gen_ai.input.messages")) {
		t.Error("what a model was told, which the service opted into, was not sent")
	}
}

// TestARequestLeavesOnlyItsRoute: neither a served request's address, client,
// host, request ID or baggage, nor the address of a call it makes, is
// exported, in the region or not for the paths; and its baggage is not
// copied onto the service's own calls.
func TestARequestLeavesOnlyItsRoute(t *testing.T) {
	for _, inRegion := range []bool{false, true} {
		t.Run(fmt.Sprintf("in the region %t", inRegion), func(t *testing.T) {
			const goodID = "0193e0b1-6e2c-7c4a-9f3e-2d1c0b9a8f7e"
			var got http.Header
			other := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.Header.Clone() }))
			defer other.Close()
			closed := httptest.NewServer(http.NotFoundHandler())
			closed.Close()
			sent, _ := exportAll(t, redact.Policy{InRegion: inRegion}, func(logger *slog.Logger) {
				client := telemetry.HTTPClient(5 * time.Second)
				call := func(ctx context.Context, url string) error {
					r, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"/hooks/"+token+"?q="+token, nil)
					if err != nil {
						return err
					}
					resp, err := client.Do(r)
					if err != nil {
						return err
					}
					return resp.Body.Close()
				}
				mux := http.NewServeMux()
				mux.HandleFunc("GET /reports/opened/{token}", func(w http.ResponseWriter, r *http.Request) {
					if err := call(r.Context(), other.URL); err != nil {
						t.Error(err)
					}
					httpjson.ServerError(w, r, logger, call(r.Context(), closed.URL))
				})
				mux.HandleFunc("GET /panics/{token}", func(http.ResponseWriter, *http.Request) { panic("boom") })
				h := telemetry.HTTPHandler(httpjson.Handler(httpjson.Routes(mux), httpjson.Options{Logger: logger}))
				for _, c := range []struct{ method, path, id string }{
					{"GET", "/reports/opened/" + token + "?q=" + token, "0501234567"},
					{"GET", "/reports/opened/" + token, goodID},
					{"GET", "/panics/" + token, goodID},
					{"SARAMETHOD", "/reports/opened/" + token, goodID},
				} {
					r := httptest.NewRequest(c.method, c.path, nil)
					r.Host = "sarahost.example"
					r.RemoteAddr = "203.0.113.9:4321"
					r.Header.Set("User-Agent", "SaraAgent")
					r.Header.Set("X-Request-ID", c.id)
					r.Header.Set("traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
					r.Header.Set("tracestate", "sara=sarastate")
					r.Header.Set("baggage", "who=sarabaggage")
					h.ServeHTTP(httptest.NewRecorder(), r)
				}
			})
			withheld := []string{token, "sarabaggage", "sarastate"}
			if !inRegion {
				withheld = append(withheld, "sarahost", "SaraAgent", "203.0.113.9", "0501234567", "SARAMETHOD")
			}
			for path, body := range sent {
				for _, w := range withheld {
					if has(body, w) {
						t.Errorf("%s was sent %q", path, w)
					}
				}
			}
			for path, wants := range map[string][]string{
				"/v1/traces":  {"GET /reports/opened/{token}", "127.0.0.1", "error.type"},
				"/v1/logs":    {"request failed", "request panicked", "connection refused", "/reports/opened/{token}", goodID},
				"/v1/metrics": {"http.server.request.duration", "http.client.request.duration", "/reports/opened/{token}", "127.0.0.1"},
			} {
				for _, want := range wants {
					if !bytes.Contains(sent[path], []byte(want)) {
						t.Errorf("%s was not sent %q", path, want)
					}
				}
			}
			if got.Get("Baggage") != "" || strings.Contains(got.Get("Tracestate"), "sara") {
				t.Errorf("the service's own call carries the caller's baggage: %v", got)
			}
			if got.Get("Traceparent") == "" {
				t.Error("the service's own call does not carry the trace")
			}
		})
	}
}
