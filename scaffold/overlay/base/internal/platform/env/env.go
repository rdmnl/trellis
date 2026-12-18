// Package env reads the service's settings from environment variables, for
// the composition root and the modules' generated settings loaders. A
// Reader collects every problem, so the service reports all of them at once.
// Error messages name the variable but never repeat its value, which may be
// a secret.
package env

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Reader reads variables through getenv and collects the problems it finds.
type Reader struct {
	getenv func(string) string
	errs   []error
	seen   *seen // shared with the Readers nested in it
}

// seen is what a Reader and those nested in it have read.
type seen struct {
	secret map[string]bool
	values map[string]Setting
}

// NewReader returns a Reader reading through getenv (os.Getenv in
// production).
func NewReader(getenv func(string) string) *Reader {
	return &Reader{getenv: getenv, seen: &seen{secret: map[string]bool{}, values: map[string]Setting{}}}
}

// Nested returns a Reader of the same environment that collects problems of
// its own; what it reads is among r's Settings.
func (r *Reader) Nested() *Reader { return &Reader{getenv: r.getenv, seen: r.seen} }

// Secret says that the variables names hold secrets, before they are read:
// Settings never gives their values.
func (r *Reader) Secret(names ...string) {
	for _, name := range names {
		r.seen.secret[name] = true
	}
}

// Required returns variable name parsed by parse. When it is unset or empty,
// or does not parse, r records the problem and Required returns T's zero
// value.
func Required[T any](r *Reader, name string, parse func(string) (T, error)) T {
	v := r.getenv(name)
	if v == "" {
		r.errs = append(r.errs, fmt.Errorf("%s is not set", name))
		var zero T
		return zero
	}
	r.saw(name, v, false)
	return parseVar(r, name, v, parse)
}

// Default returns variable name parsed by parse, or def parsed by parse when
// the variable is unset or empty.
func Default[T any](r *Reader, name, def string, parse func(string) (T, error)) T {
	v := r.getenv(name)
	unset := v == ""
	if unset {
		v = def
	}
	r.saw(name, v, unset)
	return parseVar(r, name, v, parse)
}

func parseVar[T any](r *Reader, name, v string, parse func(string) (T, error)) T {
	t, err := parse(v)
	if err != nil {
		r.errs = append(r.errs, fmt.Errorf("%s: %w", name, err))
	}
	return t
}

// Add records a problem found beyond a single variable, such as settings
// that do not fit together. A nil err is ignored.
func (r *Reader) Add(err error) {
	if err != nil {
		r.errs = append(r.errs, err)
	}
}

// Err returns the problems r found, or nil.
func (r *Reader) Err() error {
	return Join(r.errs...)
}

// Join returns an error listing the non-nil errs on one line, separated by
// semicolons, or nil when there are none; an error saying what an earlier
// one says (a shared variable that is not set, read by several settings)
// is listed once. errors.Is and errors.As see each listed.
func Join(errs ...error) error {
	var list []error
	said := map[string]bool{}
	for _, err := range errs {
		if err == nil {
			continue
		}
		// A Reader's list, or another Join's, unwrapped: its items count one
		// by one. A list wrapped with words of their own stays whole.
		if p, ok := errors.AsType[problems](err); ok && p.Error() == err.Error() {
			for _, e := range p {
				if !said[e.Error()] {
					said[e.Error()] = true
					list = append(list, e)
				}
			}
			continue
		}
		if !said[err.Error()] {
			said[err.Error()] = true
			list = append(list, err)
		}
	}
	if len(list) == 0 {
		return nil
	}
	return problems(list)
}

type problems []error

func (p problems) Error() string {
	msgs := make([]string, len(p))
	for i, err := range p {
		msgs[i] = err.Error()
	}
	return strings.Join(msgs, "; ")
}

func (p problems) Unwrap() []error { return p }

// OneOf parses a string that is one of values. Empty passes: it is an
// optional setting's default, since a variable set to nothing is unset.
func OneOf(values ...string) func(string) (string, error) {
	return func(s string) (string, error) {
		if s != "" && !slices.Contains(values, s) {
			return "", errors.New("not one of " + strings.Join(values, ", "))
		}
		return s, nil
	}
}

// EachOneOf parses a comma-separated list, as Strings does, whose items are
// each one of values.
func EachOneOf(values ...string) func(string) ([]string, error) {
	return func(s string) ([]string, error) {
		items, err := Strings(s)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			if !slices.Contains(values, item) {
				return nil, errors.New("has an item that is not one of " + strings.Join(values, ", "))
			}
		}
		return items, nil
	}
}

// String parses nothing: any value is a string.
func String(s string) (string, error) { return s, nil }

// Bool parses true or false (also 1 and 0, t and f, in any case).
func Bool(s string) (bool, error) {
	v, err := strconv.ParseBool(s)
	if err != nil {
		return false, errors.New("not true or false")
	}
	return v, nil
}

// Int parses a decimal integer.
func Int(s string) (int, error) {
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, errors.New("not an integer")
	}
	return v, nil
}

// Int64 parses a decimal 64-bit integer.
func Int64(s string) (int64, error) {
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, errors.New("not a 64-bit integer")
	}
	return v, nil
}

// Float64 parses a decimal number.
func Float64(s string) (float64, error) {
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, errors.New("not a number")
	}
	return v, nil
}

// Duration parses a Go duration, such as 30s, 5m or 1h30m.
func Duration(s string) (time.Duration, error) {
	v, err := time.ParseDuration(s)
	if err != nil {
		return 0, errors.New("not a duration (such as 30s, 5m or 1h30m)")
	}
	return v, nil
}

// PositiveDuration parses a Go duration over 0, such as an interval.
func PositiveDuration(s string) (time.Duration, error) {
	v, err := Duration(s)
	if err == nil && v <= 0 {
		return 0, errors.New("not a duration over 0 (such as 30s, 5m or 1h30m)")
	}
	return v, err
}

// Strings parses a comma-separated list, trimming spaces around each item
// and dropping empty ones.
func Strings(s string) ([]string, error) {
	var out []string
	for item := range strings.SplitSeq(s, ",") {
		if item = strings.TrimSpace(item); item != "" {
			out = append(out, item)
		}
	}
	return out, nil
}
