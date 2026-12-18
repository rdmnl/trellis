package drain_test

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/drain"
)

// waits reports whether c still waits for a connection.
func waits(t *testing.T, c *drain.Connections) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	return c.Wait(ctx) != nil
}

// TestWait: the service waits for a connection until it is closed and its
// handler has returned, in either order, and counts each once.
func TestWait(t *testing.T) {
	c := drain.New()
	ctx := c.With(t.Context())
	if waits(t, c) {
		t.Error("it waits for nothing")
	}
	for _, closeFirst := range []bool{true, false} {
		mine, theirs := net.Pipe()
		defer theirs.Close()
		conn, returned := drain.Tracker(ctx)(mine)
		steps := []func(){func() { conn.Close() }, returned}
		if !closeFirst {
			steps[0], steps[1] = steps[1], steps[0]
		}
		if !waits(t, c) {
			t.Error("it does not wait for an open connection")
		}
		steps[0]()
		steps[0]()
		if !waits(t, c) {
			t.Errorf("close first %v: half an end ends the wait", closeFirst)
		}
		steps[1]()
		steps[1]()
		if waits(t, c) {
			t.Errorf("close first %v: it waits for a connection that ended", closeFirst)
		}
	}

	// One left open is closed, and its handler still waited for.
	mine, theirs := net.Pipe()
	_, returned := drain.Tracker(ctx)(mine)
	if n, err := c.Close(); n != 1 || err != nil {
		t.Errorf("Close = %d, %v; want 1", n, err)
	}
	if _, err := theirs.Read(make([]byte, 1)); err == nil {
		t.Error("the connection is open after Close")
	}
	if !waits(t, c) {
		t.Error("it does not wait for the handler of a connection it closed")
	}
	returned()
	if waits(t, c) {
		t.Error("it waits for a handler that returned")
	}
}

func TestOnStop(t *testing.T) {
	c := drain.New()
	ctx := c.With(t.Context())
	called := make(chan string, 3)
	drain.OnStop(ctx, func() { called <- "told" })
	if cancel := drain.OnStop(ctx, func() { called <- "unwanted" }); !cancel() {
		t.Error("a function not called yet cannot be taken back")
	}
	select {
	case who := <-called:
		t.Fatalf("%s before the stop", who)
	case <-time.After(30 * time.Millisecond):
	}
	c.Stop()
	c.Stop()
	drain.OnStop(ctx, func() { called <- "told" }) // a connection taken over meanwhile
	for range 2 {
		select {
		case who := <-called:
			if who != "told" {
				t.Errorf("%s was called", who)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("a handler is not told of the stop")
		}
	}

	// Outside a server, all of it does nothing.
	drain.OnStop(t.Context(), func() { t.Error("called with no server") })()
	mine, theirs := net.Pipe()
	defer theirs.Close()
	conn, returned := drain.Tracker(t.Context())(mine)
	returned()
	if conn != mine || errors.Is(conn.Close(), net.ErrClosed) {
		t.Error("a connection of no server is not its own")
	}
}
