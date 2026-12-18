package sse_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/sse"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/telemetry"
)

// server serves fn as a stream at GET /s, behind the telemetry handler as
// the root serves routes, with stop as the service's stop signal.
func server(t *testing.T, stop <-chan struct{}, until func() time.Time, fn func(ctx context.Context, s *sse.Stream) error) (*httptest.Server, <-chan error) {
	t.Helper()
	errc := make(chan error, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /s", func(w http.ResponseWriter, r *http.Request) {
		errc <- sse.Serve(w, r, until(), fn)
	})
	srv := httptest.NewUnstartedServer(telemetry.HTTPHandler(mux))
	if stop != nil {
		srv.Config.BaseContext = func(net.Listener) context.Context { return sse.WithStop(context.Background(), stop) }
	}
	srv.Start()
	t.Cleanup(srv.Close)
	return srv, errc
}

func never() time.Time { return time.Time{} }

func get(t *testing.T, url string, header ...string) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// readUntil reads lines until one equals want, or fails after a while.
func readUntil(t *testing.T, r *bufio.Reader, want string) {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				done <- err
				return
			}
			if strings.TrimRight(line, "\n") == want {
				done <- nil
				return
			}
		}
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("reading for %q: %v", want, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("no %q within 5s", want)
	}
}

// TestEventsArriveAsSent: each event reaches the client when it is sent,
// through the telemetry handler's writer, before the stream ends.
func TestEventsArriveAsSent(t *testing.T) {
	next := make(chan struct{})
	srv, errc := server(t, nil, never, func(ctx context.Context, s *sse.Stream) error {
		if err := s.Send(sse.Event{ID: "1", Name: "greeting", Data: "hello\nworld"}); err != nil {
			return err
		}
		<-next
		return s.Send(sse.Event{Data: "second"})
	})
	resp := get(t, srv.URL+"/s")
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("Content-Type %q", ct)
	}
	r := bufio.NewReader(resp.Body)
	readUntil(t, r, "data: world") // while the handler still waits
	close(next)
	readUntil(t, r, "data: second")
	if err := <-errc; err != nil {
		t.Errorf("Serve: %v", err)
	}
	rest, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rest), "retry:") {
		t.Errorf("a stream that ended by itself told the client to reconnect: %q", rest)
	}
}

func TestEventFormat(t *testing.T) {
	srv, errc := server(t, nil, never, func(ctx context.Context, s *sse.Stream) error {
		if err := s.Send(sse.Event{ID: "a\nb"}); err == nil {
			t.Error("an ID of two lines was sent")
		}
		return s.Send(sse.Event{ID: "7", Name: "n", Data: "x\r\ny"})
	})
	body, err := io.ReadAll(get(t, srv.URL+"/s").Body)
	if err != nil {
		t.Fatal(err)
	}
	if want := "id: 7\nevent: n\ndata: x\ndata: y\n\n"; string(body) != want {
		t.Errorf("body %q, want %q", body, want)
	}
	if err := <-errc; err != nil {
		t.Error(err)
	}
}

// TestStreamEndsAtExpiry: at the token's expiry the stream ends, telling
// the client to reconnect (with a fresh token) in a second.
func TestStreamEndsAtExpiry(t *testing.T) {
	srv, errc := server(t, nil, func() time.Time { return time.Now().Add(200 * time.Millisecond) },
		func(ctx context.Context, s *sse.Stream) error {
			<-ctx.Done()
			return ctx.Err()
		})
	start := time.Now()
	body, err := io.ReadAll(get(t, srv.URL+"/s", "Authorization", "Bearer x").Body)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("the stream ended %s after it began, its token 200ms", d)
	}
	if !strings.HasSuffix(string(body), "retry: 1000\n\n") {
		t.Errorf("body %q, want it to end with a retry hint", body)
	}
	if err := <-errc; err != nil {
		t.Errorf("Serve: %v", err)
	}
}

// TestStreamEndsAtStop: when the service stops, the stream ends at once,
// telling the client to reconnect (to another instance) in a second.
func TestStreamEndsAtStop(t *testing.T) {
	stop := make(chan struct{})
	srv, errc := server(t, stop, never, func(ctx context.Context, s *sse.Stream) error {
		if err := s.Send(sse.Event{Data: "up"}); err != nil {
			return err
		}
		<-ctx.Done()
		return ctx.Err()
	})
	r := bufio.NewReader(get(t, srv.URL+"/s").Body)
	readUntil(t, r, "data: up")
	close(stop)
	readUntil(t, r, "retry: 1000")
	if err := <-errc; err != nil {
		t.Errorf("Serve: %v", err)
	}
}

// TestTokenNeedsExpiry: a request served for a token, wherever it came
// from, streams only until the token's expiry, which the handler must give;
// an Authorization header the service did not read (an Anonymous route's)
// is no token.
func TestTokenNeedsExpiry(t *testing.T) {
	streamed := false
	fn := func(context.Context, *sse.Stream) error { streamed = true; return nil }
	r := httptest.NewRequest(http.MethodGet, "/s", nil)
	w := httptest.NewRecorder()
	if err := sse.Serve(w, r.WithContext(sse.ForToken(r.Context())), time.Time{}, fn); !errors.Is(err, sse.ErrNoExpiry) {
		t.Errorf("Serve = %v, want ErrNoExpiry", err)
	}
	if w.Code != http.StatusInternalServerError || streamed {
		t.Errorf("status %d, streamed %t; want 500 and no stream", w.Code, streamed)
	}
	r.Header.Set("Authorization", "Signature of-the-route's-own")
	if err := sse.Serve(httptest.NewRecorder(), r, time.Time{}, fn); err != nil || !streamed {
		t.Errorf("a route checking a credential of its own: Serve = %v, streamed %t", err, streamed)
	}
}

func TestHeartbeat(t *testing.T) {
	defer sse.SetHeartbeat(20 * time.Millisecond)()
	srv, _ := server(t, nil, never, func(ctx context.Context, s *sse.Stream) error {
		<-ctx.Done()
		return nil
	})
	readUntil(t, bufio.NewReader(get(t, srv.URL+"/s").Body), ": ping")
}
