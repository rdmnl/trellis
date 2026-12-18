package bus

import "context"

type Publisher interface {
	Publish(ctx context.Context, event string) error
}

type Bus struct{}

func (b *Bus) Publish(ctx context.Context, event string) error { return nil }

type Func func(ctx context.Context) error

func Group(fns ...Func) {}

func GroupPlain(fns ...func(ctx context.Context) error) {}
