package redact

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"syscall"
	"testing"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/problem"
)

type sqlErr struct{ state, message string }

func (e *sqlErr) Error() string    { return e.message }
func (e *sqlErr) SQLState() string { return e.state }

type apiErr struct{ status int }

func (e apiErr) Error() string       { return "Sara Al Harbi" }
func (e apiErr) HTTPStatusCode() int { return e.status }

// pretender says it is an error of Go's runtime, and is not.
type pretender struct{}

func (pretender) Error() string { return "Sara Al Harbi" }
func (pretender) RuntimeError() {}

func runtimeError() (err error) {
	defer func() { err, _ = recover().(error) }()
	none, i := []error{}, 3
	return none[i]
}

// TestExplain: an error is told by its types and safe facts, never its text.
func TestExplain(t *testing.T) {
	var none *sqlErr
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"a text":            {errors.New("Sara Al Harbi"), "*errors.errorString"},
		"wrapped":           {fmt.Errorf("save Sara Al Harbi: %w", &sqlErr{"23505", "Sara Al Harbi"}), "*fmt.wrapError > *redact.sqlErr (SQLSTATE 23505)"},
		"joined":            {errors.Join(context.Canceled, io.EOF), "*errors.joinError > *errors.errorString (context canceled) > *errors.errorString (EOF)"},
		"a deadline":        {context.DeadlineExceeded, "context.deadlineExceededError (context deadline exceeded)"},
		"a refusal":         {problem.Conflict("out_of_stock", "Sara Al Harbi has none"), "problem.Error (code out_of_stock, HTTP 409)"},
		"a made-up code":    {problem.Conflict("Sara Al Harbi", ""), "problem.Error (HTTP 409)"},
		"an HTTP status":    {apiErr{http.StatusBadGateway}, "redact.apiErr (HTTP 502)"},
		"no SQLSTATE":       {&sqlErr{"Sara", ""}, "*redact.sqlErr"},
		"the system's":      {fmt.Errorf("dial: %w", syscall.ECONNREFUSED), "*fmt.wrapError > syscall.Errno (connection refused)"},
		"the runtime's":     {runtimeError(), ""},
		"not the runtime's": {pretender{}, "redact.pretender"},
		"a nil pointer":     {fmt.Errorf("charge: %w", none), "*fmt.wrapError > *redact.sqlErr"},
	} {
		got := Explain(c.err).String()
		if name == "the runtime's" {
			if !strings.Contains(got, "index out of range [3]") {
				t.Errorf("%s: %s", name, got)
			}
			continue
		}
		if got != c.want {
			t.Errorf("%s: %s, want %s", name, got, c.want)
		}
	}
	if Explain(nil) != nil {
		t.Error("no error has a fault")
	}
	err := errors.New("deepest")
	for range 1000 {
		err = fmt.Errorf("w: %w", err)
	}
	if n := len(Explain(err).All()); n != maxFaults {
		t.Errorf("a chain of 1001 errors is told by %d, want %d", n, maxFaults)
	}
}
