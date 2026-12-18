package root

import (
	"bufio"
	"context"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/sse"
)

// TestStopEndsStreams: when the service stops, an open stream ends at once
// with a retry hint, while an ordinary request in flight is let finish.
func TestStopEndsStreams(t *testing.T) {
	slow := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /stream", func(w http.ResponseWriter, r *http.Request) {
		err := sse.Serve(w, r, time.Time{}, func(ctx context.Context, s *sse.Stream) error {
			if err := s.Send(sse.Event{Data: "up"}); err != nil {
				return err
			}
			<-ctx.Done()
			return ctx.Err()
		})
		if err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	mux.HandleFunc("GET /slow", func(w http.ResponseWriter, r *http.Request) {
		close(slow)
		select {
		case <-r.Context().Done():
			t.Error("a stop cancelled an ordinary request")
		case <-time.After(300 * time.Millisecond):
		}
		w.WriteHeader(http.StatusOK)
	})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, &http.Server{Handler: mux}, ln, slog.New(slog.DiscardHandler), Stopping{}, func() {})
	}()
	base := "http://" + ln.Addr().String()

	// The client gives up after 5s: a stream the stop did not end fails
	// the test rather than hanging it.
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get(base + "/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	r := bufio.NewReader(resp.Body)
	if line, err := r.ReadString('\n'); err != nil || line != "data: up\n" {
		t.Fatalf("first line %q, %v", line, err)
	}
	slowDone := make(chan int, 1)
	go func() {
		resp, err := http.Get(base + "/slow")
		if err != nil {
			slowDone <- 0
			return
		}
		resp.Body.Close()
		slowDone <- resp.StatusCode
	}()
	<-slow
	start := time.Now()
	cancel()
	var rest strings.Builder
	for {
		line, err := r.ReadString('\n')
		rest.WriteString(line)
		if err != nil {
			break
		}
	}
	if !strings.Contains(rest.String(), "retry: 1000") {
		t.Errorf("the stream ended with %q, want a retry hint", rest.String())
	}
	if code := <-slowDone; code != http.StatusOK {
		t.Errorf("the ordinary request in flight got %d, want 200", code)
	}
	if err := <-done; err != nil {
		t.Errorf("serve: %v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("stopping took %s with a stream open", d)
	}
}
