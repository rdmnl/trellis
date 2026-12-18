// Package sse streams server-sent events to a client: a route's handler
// calls Serve, which writes the stream's headers and runs the handler's
// function until the stream ends.
//
// A stream ends when the client goes, when the function returns, when the
// service stops, or when the caller's token expires: a request's token is
// checked once, when it starts, so a stream must not outlive it. Ending for
// a stop or an expiry, Serve first tells the client to reconnect in a
// second (retry), so it comes back at once: to another instance, or with a
// fresh token. Ordinary requests are not cut short by a stop: they get the
// root's shutdown time to finish; streams, which never would, end at once.
package sse

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/problem"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/httpjson"
)

// Retry is the reconnection delay Serve gives a client when it ends a
// stream for a stop or an expiry.
const Retry = time.Second

// heartbeat is how often a stream sends a comment, so proxies and load
// balancers between the service and the client keep it open while idle.
var heartbeat = 15 * time.Second

// writeTimeout bounds each write to the client: one that does not read is
// dropped rather than held forever.
const writeTimeout = 10 * time.Second

// ErrNoExpiry is returned by Serve for a request with a token when it is
// given no expiry: the stream would outlive the token.
var ErrNoExpiry = errors.New("sse: a stream for a token needs the token's expiry (caller.Expires)")

type stopKey struct{}

// WithStop returns ctx carrying stop, which is closed when the service
// stops. Only the root calls it, for every request's base context; Serve
// ends a stream when stop closes.
func WithStop(ctx context.Context, stop <-chan struct{}) context.Context {
	return context.WithValue(ctx, stopKey{}, stop)
}

type tokenKey struct{}

// ForToken returns ctx for a request served for a token: Serve then needs
// the token's expiry, however the token came (a header or a cookie). Only
// the auth middleware calls it.
func ForToken(ctx context.Context) context.Context {
	return context.WithValue(ctx, tokenKey{}, true)
}

// Event is one event sent on a stream.
type Event struct {
	// ID is the event's id, which the client sends back as Last-Event-ID
	// when it reconnects (empty: none).
	ID string
	// Name is the event's type (empty: "message").
	Name string
	// Data is the event's data, one or more lines of text.
	Data string
}

// Stream sends events to one client. Its methods may be called from
// several goroutines.
type Stream struct {
	mu sync.Mutex
	w  http.ResponseWriter
	rc *http.ResponseController
}

// LastEventID returns the ID of the last event the client received, which
// it sends when it reconnects; empty on a first connection.
func LastEventID(r *http.Request) string {
	return r.Header.Get("Last-Event-ID")
}

// Serve answers r with a stream: it writes the stream's headers, then runs
// fn, which sends events on s until its ctx is done. ctx is done when the
// client goes, when the service stops, or at until, the caller's token's
// expiry (caller.Expires); until is zero only for a request with no token
// (an auth.Public or auth.Anonymous route). Serve returns fn's error, or ErrNoExpiry before
// writing anything; it cannot be answered to the client, the stream having
// begun, so the handler logs it.
//
//	c, ok := auth.RequireScopes(w, r, orders.ScopeRead)
//	if !ok {
//		return
//	}
//	err := sse.Serve(w, r, c.Expires, func(ctx context.Context, s *sse.Stream) error { ... })
func Serve(w http.ResponseWriter, r *http.Request, until time.Time, fn func(ctx context.Context, s *Stream) error) (err error) {
	if until.IsZero() && r.Context().Value(tokenKey{}) != nil {
		httpjson.Error(w, r, http.StatusInternalServerError, problem.CodeInternal, "")
		return ErrNoExpiry
	}
	ctx, cancel := context.WithCancelCause(r.Context())
	defer cancel(nil)
	if !until.IsZero() {
		var stopDeadline context.CancelFunc
		ctx, stopDeadline = context.WithDeadlineCause(ctx, until, errExpired)
		defer stopDeadline()
	}
	if stop, ok := r.Context().Value(stopKey{}).(<-chan struct{}); ok {
		go func() {
			select {
			case <-stop:
				cancel(errStopped)
			case <-ctx.Done():
			}
		}()
	}

	s := &Stream{w: w, rc: http.NewResponseController(w)}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no") // nginx: do not buffer the stream
	w.WriteHeader(http.StatusOK)
	if err := s.flush(); err != nil {
		return err
	}
	defer func() {
		// The connection may serve another request: drop the last write's
		// deadline.
		if derr := s.rc.SetWriteDeadline(time.Time{}); derr != nil && !errors.Is(derr, http.ErrNotSupported) {
			err = errors.Join(err, fmt.Errorf("sse: reset the write deadline: %w", derr))
		}
	}()

	beat := make(chan struct{})
	go func() {
		defer close(beat)
		t := time.NewTicker(heartbeat)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if s.write(": ping\n\n") != nil {
					cancel(nil)
					return
				}
			}
		}
	}()
	err = fn(ctx, s)
	cancel(nil)
	<-beat
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		err = nil // fn returned for its ctx: the stream's end, not a failure
	}
	if c := context.Cause(ctx); errors.Is(c, errStopped) || errors.Is(c, errExpired) {
		if werr := s.write(fmt.Sprintf("retry: %d\n\n", Retry.Milliseconds())); werr != nil {
			err = errors.Join(err, fmt.Errorf("sse: tell the client to reconnect: %w", werr))
		}
	}
	return err
}

var (
	errStopped = errors.New("sse: the service is stopping")
	errExpired = errors.New("sse: the caller's token expired")
)

// Send sends e to the client.
func (s *Stream) Send(e Event) error {
	if strings.ContainsAny(e.ID, "\r\n\x00") || strings.ContainsAny(e.Name, "\r\n") {
		return fmt.Errorf("sse: an event's ID and name are one line: %q, %q", e.ID, e.Name)
	}
	var b strings.Builder
	if e.ID != "" {
		b.WriteString("id: " + e.ID + "\n")
	}
	if e.Name != "" {
		b.WriteString("event: " + e.Name + "\n")
	}
	data := strings.ReplaceAll(strings.ReplaceAll(e.Data, "\r\n", "\n"), "\r", "\n")
	for line := range strings.SplitSeq(data, "\n") {
		b.WriteString("data: " + line + "\n")
	}
	b.WriteString("\n")
	return s.write(b.String())
}

func (s *Stream) write(text string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.rc.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	if _, err := s.w.Write([]byte(text)); err != nil {
		return err
	}
	return s.flushLocked()
}

func (s *Stream) flush() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.flushLocked()
}

func (s *Stream) flushLocked() error {
	if err := s.rc.Flush(); err != nil {
		return fmt.Errorf("sse: the response cannot be flushed (a middleware's writer without Flush or Unwrap): %w", err)
	}
	return nil
}
