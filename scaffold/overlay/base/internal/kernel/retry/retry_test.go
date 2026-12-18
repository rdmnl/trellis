package retry_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/retry"
)

func TestAfter(t *testing.T) {
	cause := errors.New("429 Too Many Requests")
	err := fmt.Errorf("send: %w", retry.After(30*time.Second, cause))
	var later *retry.Later
	if !errors.As(err, &later) || later.After != 30*time.Second {
		t.Fatalf("errors.As(%v) = %+v", err, later)
	}
	if !errors.Is(err, cause) {
		t.Error("the cause is not reachable through Later")
	}
	if got := err.Error(); got != "send: retry after 30s: 429 Too Many Requests" {
		t.Errorf("Error() = %q", got)
	}
}
