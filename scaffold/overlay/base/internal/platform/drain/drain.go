// Package drain ends the connections a handler took over (a WebSocket) as
// the service stops. http.Server.Shutdown does not know them: without it,
// the process would cut each in the middle of a message, with no word to
// its client, and close what the handler works with under it.
//
// A handler needs do nothing to be waited for: the service stops once its
// connection is closed and it has returned, or the time to finish
// (SHUTDOWN_TIMEOUT) is over; then its request's context is cancelled, and
// its connection closed. To end sooner, and say why, it asks to be told:
//
//	ws, err := websocket.Accept(w, r, nil)
//	…
//	defer drain.OnStop(r.Context(), func() {
//		ws.Close(websocket.StatusGoingAway, "the service is restarting")
//	})()
package drain

import (
	"context"
	"errors"
	"net"
	"sync"
)

// Connections are those the handlers of one server took over.
type Connections struct {
	stopping context.Context //nolint:containedctx // not a call's: it is done when the service stops, for context.AfterFunc
	stop     context.CancelFunc

	mu   sync.Mutex
	open map[*session]bool
	idle chan struct{} // closed while open is empty
}

// session is one connection taken over, until it is closed and its handler
// has returned.
type session struct {
	conn             net.Conn
	closed, returned bool
}

// New returns the Connections of a server about to serve.
func New() *Connections {
	c := &Connections{open: map[*session]bool{}, idle: make(chan struct{})}
	c.stopping, c.stop = context.WithCancel(context.Background())
	close(c.idle)
	return c
}

type key struct{}

// With returns ctx for c's server to give every request (its BaseContext).
func (c *Connections) With(ctx context.Context) context.Context {
	return context.WithValue(ctx, key{}, c)
}

// OnStop has f called, once, when the service begins to stop, in a goroutine
// of its own; at once when it is stopping already. ctx is the request's, or
// one derived from it. The function it returns says f is no longer wanted: a
// handler defers it. Outside a server (a handler's own test), f is never
// called.
func OnStop(ctx context.Context, f func()) (cancel func() bool) {
	c, ok := ctx.Value(key{}).(*Connections)
	if !ok {
		return func() bool { return true }
	}
	return context.AfterFunc(c.stopping, f) //nolint:contextcheck // the service's stop, not the request's end, calls f
}

// Tracker returns what has the service wait, as it stops, for a connection
// the handler of the request of ctx takes over: the platform calls it from
// the response writer's Hijack. It returns the connection for the handler to
// use, and what to call when the handler returns.
func Tracker(ctx context.Context) func(conn net.Conn) (tracked net.Conn, returned func()) {
	c, ok := ctx.Value(key{}).(*Connections)
	if !ok {
		return func(conn net.Conn) (net.Conn, func()) { return conn, func() {} }
	}
	return c.track
}

func (c *Connections) track(conn net.Conn) (tracked net.Conn, returned func()) {
	s := &session{conn: conn}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.open) == 0 {
		c.idle = make(chan struct{})
	}
	c.open[s] = true
	return &trackedConn{Conn: conn, closed: func() { c.end(s, true) }}, func() { c.end(s, false) }
}

// end notes that s's connection is closed, or its handler has returned.
func (c *Connections) end(s *session, closed bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if closed {
		s.closed = true
	} else {
		s.returned = true
	}
	if !s.closed || !s.returned || !c.open[s] {
		return
	}
	delete(c.open, s)
	if len(c.open) == 0 {
		close(c.idle)
	}
}

type trackedConn struct {
	net.Conn
	closed func()
}

// Close implements net.Conn.
func (t *trackedConn) Close() error {
	defer t.closed()
	return t.Conn.Close()
}

// Stop calls what OnStop was given: the service is stopping.
func (c *Connections) Stop() { c.stop() }

// Wait waits until every connection taken over has ended, or ctx is done;
// then it returns ctx's error.
func (c *Connections) Wait(ctx context.Context) error {
	c.mu.Lock()
	idle := c.idle
	c.mu.Unlock()
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Close closes the connections that have not ended: a handler still reading
// or writing one then fails. It returns how many there were.
func (c *Connections) Close() (int, error) {
	c.mu.Lock()
	left := make([]*session, 0, len(c.open))
	for s := range c.open {
		left = append(left, s)
	}
	c.mu.Unlock()
	var errs []error
	for _, s := range left {
		if err := s.conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			errs = append(errs, err)
		}
		c.end(s, true)
	}
	return len(left), errors.Join(errs...)
}
