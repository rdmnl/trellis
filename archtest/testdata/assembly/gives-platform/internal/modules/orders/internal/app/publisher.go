package app

import "context"

type Pub struct{}

func (Pub) Publish(ctx context.Context, event string) error { return nil }
