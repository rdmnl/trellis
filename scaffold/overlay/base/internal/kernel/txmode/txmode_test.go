package txmode_test

import (
	"testing"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/txmode"
)

func TestWith(t *testing.T) {
	if _, ok := txmode.From(t.Context()); ok {
		t.Error("a new context asks for a mode")
	}
	m, ok := txmode.From(txmode.ReadOnlySnapshot(t.Context()))
	if !ok || m != (txmode.Mode{Isolation: txmode.RepeatableRead, ReadOnly: true}) {
		t.Errorf("ReadOnlySnapshot: %+v, %v", m, ok)
	}
	if _, ok := txmode.From(txmode.With(txmode.ReadOnlySnapshot(t.Context()), txmode.Mode{})); ok {
		t.Error("the zero Mode does not clear the mode")
	}
}
