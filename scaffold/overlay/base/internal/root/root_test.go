package root_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/telemetry/telemetrytest"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/root"
)

func TestHealthz(t *testing.T) {
	h, closeAll, err := root.NewHandler(t.Context(), root.ConfigForTest(t), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeAll)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	resp, err := http.Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("GET /healthz: status %d, want 200", resp.StatusCode)
	}
}

// TestRequestSpansNameTheRoute: through every handler the service wraps its
// routes in, a request's span and metrics name its route, also when its
// query holds a credential.
func TestRequestSpansNameTheRoute(t *testing.T) {
	for _, path := range []string{"/healthz", "/healthz?token=s3cret"} {
		rec := telemetrytest.Record(t)
		h, closeAll, err := root.NewHandler(t.Context(), root.ConfigForTest(t), slog.New(slog.DiscardHandler))
		if err != nil {
			t.Fatal(err)
		}
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
		closeAll()
		if got := rec.Span(t, "GET /healthz").Attributes["http.route"]; got != "/healthz" {
			t.Errorf("GET %s: the span's http.route is %v, want /healthz", path, got)
		}
		if n := rec.Value(t, "http.server.request.duration", "http.route", "/healthz"); n != 1 {
			t.Errorf("GET %s: %v requests measured for the route, want 1", path, n)
		}
	}
}

func TestRunStopsWhenContextDone(t *testing.T) {
	cfg := root.ConfigForTest(t)
	cfg.Addr = "127.0.0.1:0"
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- root.Run(ctx, cfg, slog.New(slog.DiscardHandler)) }()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
}
