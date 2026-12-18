package lifecycle_test

import (
	"context"
	"errors"
	"testing"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/lifecycle"
)

func TestGroupStopsEveryoneOnTheFirstError(t *testing.T) {
	boom := errors.New("boom")
	stopped := make(chan struct{})
	err := lifecycle.Group(t.Context(),
		func(ctx context.Context) error { <-ctx.Done(); close(stopped); return nil },
		func(context.Context) error { return boom },
	)
	if !errors.Is(err, boom) {
		t.Fatalf("Group = %v, want boom", err)
	}
	select {
	case <-stopped:
	default:
		t.Error("Group returned before the other function stopped")
	}
}

func TestGroupKeepsRunningWhenOneHasNothingToDo(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	ran := false
	err := lifecycle.Group(ctx,
		func(context.Context) error { return nil },
		func(ctx context.Context) error { ran = true; cancel(); <-ctx.Done(); return nil },
	)
	if err != nil || !ran {
		t.Fatalf("Group = %v, ran = %v", err, ran)
	}
	if lifecycle.Group(t.Context()) != nil {
		t.Error("an empty Group failed")
	}
}
