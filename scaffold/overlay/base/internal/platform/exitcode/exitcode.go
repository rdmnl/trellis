// Package exitcode lets a module's command (its cli adapter) choose the code
// the service's binary exits with, when 1 for every failure does not tell
// its caller enough: a check that found a problem, and one that could not
// run.
package exitcode

import (
	"errors"
	"strconv"
)

// With returns err, with which the command a binary runs ends it with code,
// from 1 to 125 (a shell gives the others a meaning of their own; they are
// 1 here). A nil err is for a result rather than a failure, which the command
// has written to its output: the binary exits with code and logs nothing.
//
//	return exitcode.With(2, fmt.Errorf("cannot reach %s: %w", url, err))
//	return exitcode.With(1, nil) // checked, and refused: out says why
//
// The binary also exits with 2 when it is called with no command it knows.
func With(code int, err error) error {
	if code < 1 || code > 125 {
		code = 1
	}
	return &exit{code: code, err: err}
}

// Of returns the code err, a command's, ends the binary with, and the error
// to log, nil when there is none.
func Of(err error) (code int, report error) {
	if err == nil {
		return 0, nil
	}
	e, ok := errors.AsType[*exit](err)
	switch {
	case !ok:
		return 1, err
	case e.err == nil && err == error(e): //nolint:errorlint // only With(code, nil) itself is silent: wrapped, it has been given words
		return e.code, nil
	}
	return e.code, err
}

type exit struct {
	code int
	err  error
}

func (e *exit) Error() string {
	if e.err == nil {
		return "exit code " + strconv.Itoa(e.code)
	}
	return e.err.Error()
}

func (e *exit) Unwrap() error { return e.err }
