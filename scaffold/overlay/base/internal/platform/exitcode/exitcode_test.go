package exitcode_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/exitcode"
)

func TestExitCode(t *testing.T) {
	boom := errors.New("boom")
	for _, c := range []struct {
		name   string
		err    error
		code   int
		report string
	}{
		{"no error", nil, 0, ""},
		{"an error", boom, 1, "boom"},
		{"a code", exitcode.With(2, boom), 2, "boom"},
		{"a code, wrapped", fmt.Errorf("check: %w", exitcode.With(2, boom)), 2, "check: boom"},
		{"a result", exitcode.With(3, nil), 3, ""},
		{"a result, given words", fmt.Errorf("check: %w", exitcode.With(3, nil)), 3, "check: exit code 3"},
		{"success is no failure's code", exitcode.With(0, boom), 1, "boom"},
		{"a signal's code", exitcode.With(130, nil), 1, ""},
	} {
		code, report := exitcode.Of(c.err)
		if said := fmt.Sprint(report); code != c.code || (c.report == "") != (report == nil) || (report != nil && said != c.report) {
			t.Errorf("%s: exit code %d, reporting %v; want %d, %q", c.name, code, report, c.code, c.report)
		}
	}
	if !errors.Is(exitcode.With(2, boom), boom) {
		t.Error("the error is lost under its code")
	}
}
