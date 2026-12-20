package readiness

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func get(t *testing.T, h http.Handler) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	return rec.Code, rec.Body.String()
}

// TestStop: a service that is stopping is not ready, whatever its checks say.
func TestStop(t *testing.T) {
	h := New(nil, slog.New(slog.DiscardHandler))
	if code, _ := get(t, h); code != http.StatusOK {
		t.Errorf("before: %d", code)
	}
	h.Stop()
	if code, body := get(t, h); code != http.StatusServiceUnavailable || !strings.Contains(body, "stopping") {
		t.Errorf("once stopping: %d %s", code, body)
	}
}

// TestReady: every check passing is 200; one failing is 503 naming it,
// without its error, which goes to the log once, until it recovers.
func TestReady(t *testing.T) {
	var logs bytes.Buffer
	var broken error
	h := New(map[string]func(context.Context) error{
		"database":      func(context.Context) error { return nil },
		"orders/mailer": func(context.Context) error { return broken },
	}, slog.New(slog.NewTextHandler(&logs, nil)))
	h.fresh = 0

	if code, body := get(t, h); code != http.StatusOK || !strings.Contains(body, `"ready"`) {
		t.Errorf("all passing: %d %s", code, body)
	}
	broken = errors.New("dial tcp 10.0.0.7:587: connection refused")
	for range 3 {
		code, body := get(t, h)
		if code != http.StatusServiceUnavailable || !strings.Contains(body, "not ready: orders/mailer") ||
			strings.Contains(body, "10.0.0.7") || strings.Contains(body, "database") {
			t.Errorf("mailer failing: %d %s", code, body)
		}
	}
	if n := strings.Count(logs.String(), "not ready"); n != 1 || !strings.Contains(logs.String(), "connection refused") {
		t.Errorf("a lasting failure logged %d times, want once with its error:\n%s", n, logs.String())
	}
	broken = nil
	if code, _ := get(t, h); code != http.StatusOK || !strings.Contains(logs.String(), "ready again") {
		t.Errorf("recovered: %d, logs:\n%s", code, logs.String())
	}
}

// TestSlowCheck: a check that does not answer in time fails as timed out,
// and the answer does not wait for it; the checks run at once.
func TestSlowCheck(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	h := New(map[string]func(context.Context) error{
		"stuck": func(context.Context) error { <-release; return nil }, // ignores ctx
		"slow1": func(ctx context.Context) error { time.Sleep(30 * time.Millisecond); return nil },
		"slow2": func(ctx context.Context) error { time.Sleep(30 * time.Millisecond); return nil },
	}, slog.New(slog.DiscardHandler))
	h.timeout = 100 * time.Millisecond
	start := time.Now()
	code, body := get(t, h)
	if took := time.Since(start); took > time.Second {
		t.Errorf("the answer took %v", took)
	}
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "not ready: stuck") || strings.Contains(body, "slow") {
		t.Errorf("stuck: %d %s", code, body)
	}
}

// TestNoChecks: a service with nothing to check is ready.
func TestNoChecks(t *testing.T) {
	if code, _ := get(t, New(nil, slog.New(slog.DiscardHandler))); code != http.StatusOK {
		t.Errorf("no checks: %d", code)
	}
}

// TestFreshResultsAnswer: requests within Fresh of a round are answered by
// it, without running the checks again.
func TestFreshResultsAnswer(t *testing.T) {
	runs := 0
	h := New(map[string]func(context.Context) error{
		"database": func(context.Context) error { runs++; return nil },
	}, slog.New(slog.DiscardHandler))
	for range 5 {
		if code, _ := get(t, h); code != http.StatusOK {
			t.Fatalf("status %d", code)
		}
	}
	if runs != 1 {
		t.Errorf("the check ran %d times in a row of requests, want once", runs)
	}
}
