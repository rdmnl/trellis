package root

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/drain"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/httpjson"
)

// say sends the client its last words, and closes the connection.
func say(t *testing.T, conn net.Conn, words string) {
	if _, err := io.WriteString(conn, words); err != nil {
		t.Error(err)
	}
	if err := conn.Close(); err != nil {
		t.Error(err)
	}
}

// untilClosed reads conn until it ends.
func untilClosed(conn net.Conn) {
	for b := make([]byte, 1); ; {
		if _, err := conn.Read(b); err != nil {
			return
		}
	}
}

// TestStopDrainsConnectionsTakenOver: a connection a handler took over (a
// WebSocket) is told of the stop and gets to say goodbye; one that does not
// listen gets the time to finish, then its context is cancelled; one that
// heeds neither is closed. The service ends once each handler has returned.
func TestStopDrainsConnectionsTakenOver(t *testing.T) {
	for _, c := range []struct {
		name    string
		session func(ctx context.Context, conn net.Conn)
		least   time.Duration // how long the stop takes, at least
		most    time.Duration
		said    string // what the client reads before the connection ends
		logged  string
	}{
		{"told", func(ctx context.Context, conn net.Conn) {
			defer drain.OnStop(ctx, func() {
				say(t, conn, "goodbye")
			})()
			untilClosed(conn)
		}, 0, 900 * time.Millisecond, "goodbye", ""},
		{"not listening", func(ctx context.Context, conn net.Conn) {
			<-ctx.Done()
			say(t, conn, "cut short")
		}, time.Second, time.Second + cutShortTimeout, "cut short", "cut short"},
		{"heeding nothing", func(_ context.Context, conn net.Conn) {
			untilClosed(conn)
		}, time.Second + cutShortTimeout, time.Second + 2*cutShortTimeout, "", "connections still open at shutdown are closed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			returned := make(chan struct{})
			h := httpjson.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer close(returned)
				conn, rw, err := http.NewResponseController(w).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				if _, err := rw.WriteString("HTTP/1.1 101 Switching Protocols\r\n\r\n"); err != nil {
					t.Error(err)
				}
				if err := rw.Flush(); err != nil {
					t.Error(err)
				}
				c.session(r.Context(), conn)
				time.Sleep(50 * time.Millisecond) // it records how the session went
			}), httpjson.Options{Logger: slog.New(slog.DiscardHandler)})
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			var logs bytes.Buffer
			ctx, stop := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() {
				done <- serve(ctx, &http.Server{Handler: h}, ln, slog.New(slog.NewTextHandler(&logs, nil)), Stopping{Timeout: time.Second}, func() {})
			}()
			client, err := net.Dial("tcp", ln.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			if _, err := io.WriteString(client, "GET / HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			br := bufio.NewReader(client)
			for line := "x"; strings.TrimSpace(line) != ""; {
				if line, err = br.ReadString('\n'); err != nil {
					t.Fatal(err)
				}
			}
			start := time.Now()
			stop()
			said, err := io.ReadAll(br)
			if err != nil && !errors.Is(err, syscall.ECONNRESET) {
				t.Errorf("the connection ended with %v", err)
			}
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("serve: %v", err)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("the service did not stop")
			}
			select {
			case <-returned:
			default:
				t.Error("the service stopped before the connection's handler returned")
			}
			if took := time.Since(start); took < c.least || took > c.most+time.Second {
				t.Errorf("the stop took %s, want %s to %s", took, c.least, c.most)
			}
			if string(said) != c.said {
				t.Errorf("the client read %q, want %q", said, c.said)
			}
			if !strings.Contains(logs.String(), c.logged) || (c.logged == "" && strings.Contains(logs.String(), "WARN")) {
				t.Errorf("the log lacks %q:\n%s", c.logged, logs.String())
			}
		})
	}
}
