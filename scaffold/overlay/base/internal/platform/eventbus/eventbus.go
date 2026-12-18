// Package eventbus is an in-process, synchronous publish/subscribe bus that
// adapters use to deliver one module's contract events to another module.
//
// Events are routed by their Go type: a handler subscribed for T receives
// every event published as T. There are no topic strings to keep in step,
// and a handler receives its event already typed.
package eventbus

import (
	"context"
	"errors"
	"reflect"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/delivery"
)

// ErrorFunc receives the error of a handler that failed, with the event's
// type name. Handler failures are reported here, never to the publisher: an
// event is a fact that already happened, and a publisher does not depend on
// its subscribers.
type ErrorFunc func(ctx context.Context, event string, err error)

// Bus routes published events to their subscribers.
type Bus struct {
	mu       sync.RWMutex
	handlers map[reflect.Type][]func(context.Context, any) error
	onError  ErrorFunc
}

// New returns an empty bus. onError may be nil, in which case handler errors
// are dropped.
func New(onError ErrorFunc) *Bus {
	return &Bus{
		handlers: make(map[reflect.Type][]func(context.Context, any) error),
		onError:  onError,
	}
}

// Subscribe registers h for every event of type T published on b.
func Subscribe[T any](b *Bus, h func(ctx context.Context, event T) error) {
	t := reflect.TypeFor[T]()
	b.mu.Lock()
	defer b.mu.Unlock()
	b.handlers[t] = append(b.handlers[t], func(ctx context.Context, e any) error {
		return h(ctx, e.(T))
	})
}

// Publish delivers event to every subscriber of T, synchronously and in
// subscription order, before it returns, each handler in its own span. A
// failing handler does not stop the others, nor fail the publisher: its error
// goes to the bus's ErrorFunc. Publish returns an error only when ctx is done
// before delivery starts.
func Publish[T any](ctx context.Context, b *Bus, event T) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	b.deliver(ctx, reflect.TypeFor[T](), event, nil)
	return nil
}

// Deliver is Publish for a sender that retries: it returns the errors of the
// handlers that failed, too, after they went to the ErrorFunc. An outbox
// relay delivers with it, and keeps the event until every handler accepts it.
func Deliver[T any](ctx context.Context, b *Bus, event T) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var errs []error
	b.deliver(ctx, reflect.TypeFor[T](), event, func(err error) { errs = append(errs, err) })
	return errors.Join(errs...)
}

// deliver calls every handler of t. A handler's error is recorded on its
// span and goes to the bus's ErrorFunc, then to failed when it is not nil.
func (b *Bus) deliver(ctx context.Context, t reflect.Type, event any, failed func(error)) {
	b.mu.RLock()
	hs := append([]func(context.Context, any) error(nil), b.handlers[t]...)
	b.mu.RUnlock()
	for _, h := range hs {
		hctx, span := otel.Tracer("platform/eventbus").Start(ctx, "handle "+t.String(),
			trace.WithSpanKind(trace.SpanKindConsumer))
		err := h(hctx, event)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			if b.onError != nil {
				b.onError(hctx, t.String(), err)
			}
			if failed != nil {
				failed(err)
			}
		}
		span.End()
	}
}

// WithID returns ctx carrying the ID of the event being delivered: an ID
// that is the same each time the same event is delivered again, which
// handlers use to handle it only once. An app reads it with delivery.ID.
func WithID(ctx context.Context, id string) context.Context {
	return delivery.With(ctx, id)
}

// ID returns the ID of the event being delivered, if its sender gave one.
func ID(ctx context.Context) (string, bool) {
	return delivery.ID(ctx)
}
