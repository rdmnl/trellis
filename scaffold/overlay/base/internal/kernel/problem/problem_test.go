package problem

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

var errGone = NotFound("order_not_found", "the order does not exist")

func TestSentinels(t *testing.T) {
	wrapped := fmt.Errorf("get order 7: %w", errGone)
	if !errors.Is(wrapped, errGone) {
		t.Error("errors.Is does not find a wrapped sentinel")
	}
	if errors.Is(wrapped, NotFound("order_not_found", "another detail")) {
		t.Error("errors.Is matched a refusal with another detail")
	}
	if e, ok := errors.AsType[Error](wrapped); !ok || e.Kind != KindNotFound || e.Code != "order_not_found" {
		t.Errorf("errors.AsType: %+v", e)
	}
	if !Is(wrapped, KindNotFound) || Is(wrapped, KindConflict) || Is(errors.New("x"), KindNotFound) {
		t.Error("Is reports the wrong kind")
	}
	if got := errGone.Error(); got != "order_not_found: the order does not exist" {
		t.Errorf("Error() = %q", got)
	}
	for c, k := range map[Error]Kind{
		Invalid("c", ""): KindInvalid, NotFound("c", ""): KindNotFound, Conflict("c", ""): KindConflict,
		Forbidden("c", ""): KindForbidden, Unauthenticated("c", ""): KindUnauthenticated,
		PaymentRequired("c", ""): KindPaymentRequired, RateLimited("c", ""): KindRateLimited, Unavailable("c", ""): KindUnavailable,
	} {
		if c.Kind != k {
			t.Errorf("%v has kind %s, want %s", c, c.Kind, k)
		}
	}
}

func TestFields(t *testing.T) {
	if Fields() != nil {
		t.Error("Fields() with no field is not nil")
	}
	err := fmt.Errorf("place order: %w", Fields(
		Field{Pointer: "/name", Code: CodeTooLong, Detail: "at most 80 characters"},
		Field{Pointer: "/lines", Code: CodeRequired},
	))
	if !errors.Is(err, ErrInvalidInput) || !Is(err, KindInvalid) {
		t.Error("errors.Is does not find ErrInvalidInput")
	}
	in, ok := errors.AsType[*InvalidInput](err)
	if !ok || len(in.Fields) != 2 || in.Fields[1].Code != CodeRequired {
		t.Fatalf("errors.As: %+v", in)
	}
	want := "invalid_input: the input has invalid fields: /name: too_long (at most 80 characters); /lines: required"
	if got := in.Error(); got != want {
		t.Errorf("Error() = %q, want %q", got, want)
	}
}

func TestWith(t *testing.T) {
	limit := RateLimited("tests_rate_limited", "too many tests this hour")
	at := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	err := With(limit, map[string]any{"retry_at": at, "limit": 10})
	if !errors.Is(err, limit) {
		t.Error("errors.Is does not find the refusal With extends")
	}
	ext, ok := errors.AsType[*Extended](err)
	if !ok {
		t.Fatalf("errors.As *Extended: %v", err)
	}
	if string(ext.Members["retry_at"]) != `"2026-12-13T10:00:00Z"` || string(ext.Members["limit"]) != "10" {
		t.Errorf("members %s", ext.Members)
	}
	for _, name := range []string{"code", "errors", "status", "request_id", ""} {
		err := With(limit, map[string]any{name: 1})
		if errors.Is(err, limit) || !strings.Contains(err.Error(), "every problem has it") {
			t.Errorf("With(%q): %v", name, err)
		}
	}
	if err := With(limit, map[string]any{"ratio": math.NaN()}); errors.Is(err, limit) || err == nil {
		t.Errorf("With a value JSON cannot hold: %v", err)
	}
}
