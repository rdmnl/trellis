package eventbus_test

import (
	"context"
	"errors"
	"testing"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/eventbus"
)

type paid struct{ ID string }

type refunded struct{ ID string }

func TestPublishDeliversToSubscribersOfType(t *testing.T) {
	var reported []string
	bus := eventbus.New(func(_ context.Context, event string, err error) {
		reported = append(reported, event+": "+err.Error())
	})
	var got []paid
	eventbus.Subscribe(bus, func(_ context.Context, e paid) error { return errors.New("boom") })
	eventbus.Subscribe(bus, func(_ context.Context, e paid) error { got = append(got, e); return nil })
	eventbus.Subscribe(bus, func(context.Context, refunded) error {
		t.Error("handler of another event type called")
		return nil
	})

	if err := eventbus.Publish(context.Background(), bus, paid{ID: "ord_1"}); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if len(got) != 1 || got[0].ID != "ord_1" {
		t.Errorf("delivered %v, want [{ord_1}]: a failing handler must not stop the next", got)
	}
	if want := "eventbus_test.paid: boom"; len(reported) != 1 || reported[0] != want {
		t.Errorf("reported %q, want [%q]", reported, want)
	}
}

func TestPublishWithoutSubscribers(t *testing.T) {
	bus := eventbus.New(nil)
	if err := eventbus.Publish(context.Background(), bus, paid{}); err != nil {
		t.Errorf("Publish: %v", err)
	}
}

func TestPublishOnDoneContext(t *testing.T) {
	bus := eventbus.New(nil)
	eventbus.Subscribe(bus, func(context.Context, paid) error { t.Error("handler called"); return nil })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := eventbus.Publish(ctx, bus, paid{}); !errors.Is(err, context.Canceled) {
		t.Errorf("Publish error = %v, want context.Canceled", err)
	}
}

func TestDeliverReturnsWhatFailedAfterDeliveringToAll(t *testing.T) {
	bus := eventbus.New(nil)
	boom := errors.New("boom")
	var calls int
	eventbus.Subscribe(bus, func(context.Context, paid) error { calls++; return boom })
	eventbus.Subscribe(bus, func(ctx context.Context, _ paid) error {
		calls++
		if id, ok := eventbus.ID(ctx); !ok || id != "orders/7" {
			t.Errorf("ID = %q, %v", id, ok)
		}
		return nil
	})
	ctx := eventbus.WithID(t.Context(), "orders/7")
	if err := eventbus.Deliver(ctx, bus, paid{}); !errors.Is(err, boom) {
		t.Errorf("Deliver = %v, want boom", err)
	}
	if err := eventbus.Publish(ctx, bus, paid{}); err != nil {
		t.Errorf("Publish = %v, want nil: a failing subscriber does not fail the publisher", err)
	}
	if calls != 4 {
		t.Errorf("%d handler calls, want 4", calls)
	}
}
