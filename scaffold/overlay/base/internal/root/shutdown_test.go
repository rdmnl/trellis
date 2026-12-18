package root

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/httpjson"
)

// TestStopSaysSoFirst: told to stop, the service goes on serving for the
// delay, with GET /readyz failing, then takes no more requests.
func TestStopSaysSoFirst(t *testing.T) {
	cfg := ConfigForTest(t, Set("SHUTDOWN_DELAY", "700ms"))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runOn(ctx, cfg, slog.New(slog.DiscardHandler), ln) }()
	get := func(path string) int {
		resp, err := http.Get("http://" + ln.Addr().String() + path)
		if err != nil {
			return 0
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := get("/readyz"); code != http.StatusOK {
		t.Fatalf("GET /readyz: %d before the stop", code)
	}
	stop()
	time.Sleep(200 * time.Millisecond)
	if ready, alive := get("/readyz"), get("/healthz"); ready != http.StatusServiceUnavailable || alive != http.StatusOK {
		t.Errorf("stopping: GET /readyz %d, GET /healthz %d; want 503, 200", ready, alive)
	}
	if err := <-done; err != nil {
		t.Errorf("stopping: %v", err)
	}
	if code := get("/healthz"); code != 0 {
		t.Errorf("stopped, the service still answers: %d", code)
	}
}

// TestAStalledClientIsLetGo: a client that stops half-way through its
// request does not keep its connection, nor the service from stopping.
func TestAStalledClientIsLetGo(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	svc := fakeService(make(chan struct{}), make(chan struct{}))
	svc.timeouts = Timeouts{Read: 300 * time.Millisecond, Write: time.Second, Idle: 300 * time.Millisecond}
	svc.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := httpjson.ReadBody(w, r, 1<<10); err != nil {
			httpjson.Fail(w, r, slog.New(slog.DiscardHandler), err)
		}
	})
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	done := make(chan error, 1)
	go func() { done <- svc.start(ctx, ProcessAPI, ln, slog.New(slog.DiscardHandler)) }()
	for what, sent := range map[string]string{
		"in its body":          "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 10\r\n\r\nhalf",
		"between two requests": "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 4\r\n\r\nhalf",
	} {
		conn, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(conn, sent); err != nil {
			t.Fatal(err)
		}
		if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, conn); err != nil {
			t.Errorf("a client stalled %s still has its connection: %v", what, err)
		}
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	}
	stop()
	if err := <-done; err != nil {
		t.Errorf("stopping: %v", err)
	}
}

// TestStopCutsShortASlowRequest: a request still running when the time to
// finish is over has its context cancelled, so it gives back what it holds
// and the process ends; its failure is the service's, not its client's.
func TestStopCutsShortASlowRequest(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	running, ended := make(chan struct{}), make(chan struct{})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(ended)
		close(running)
		<-r.Context().Done() // a query waiting for a lock
		httpjson.Fail(w, r, logger, r.Context().Err())
	})}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, srv, ln, logger, Stopping{Timeout: time.Second}, func() {}) }()
	status := make(chan int, 1)
	go func() {
		resp, err := http.Get("http://" + ln.Addr().String())
		if err != nil {
			status <- 0
			return
		}
		resp.Body.Close()
		status <- resp.StatusCode
	}()
	<-running
	start := time.Now()
	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serve: %v", err)
		}
	case <-time.After(time.Second + cutShortTimeout + 5*time.Second):
		t.Fatal("the service did not stop")
	}
	<-ended
	if took := time.Since(start); took < time.Second {
		t.Errorf("the request got %s to finish, want %s", took, time.Second)
	}
	if got := <-status; got != http.StatusInternalServerError {
		t.Errorf("the request got %d, want 500", got)
	}
	for _, want := range []string{"cut short", "level=ERROR"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the log lacks %q:\n%s", want, logs.String())
		}
	}
}
