package redact

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/problem"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/httpjson"
)

// maxFaults bounds how many errors of one chain are told.
const maxFaults = 30

// Fault is what may be told of one error outside the region: its Go type and
// safe facts, never its text, which may quote what a customer wrote.
type Fault struct {
	// Err is the error itself, for a caller that may tell more.
	Err error
	// Type is its Go type: "*pgconn.PgError".
	Type string
	// Facts are what is known to be safe of it: a refusal's code, an
	// SQLSTATE, an HTTP status, that a context ended, the text of an error
	// of Go's runtime or of the operating system.
	Facts []string
	// Causes are the errors it wraps; Joined says it wraps several.
	Causes []*Fault
	Joined bool
}

// Explain returns the Fault of err, with those of the errors it wraps; nil
// for no error. It never panics, whatever a method of an error in it does.
func Explain(err error) *Fault {
	if err == nil {
		return nil
	}
	left := maxFaults
	return explain(err, &left)
}

func explain(err error, left *int) *Fault {
	*left--
	f := &Fault{Err: err, Type: reflect.TypeOf(err).String()}
	f.Facts = factsOf(err)
	var causes []error
	guard(func() {
		switch w := err.(type) { //nolint:errorlint // this error's own method, not a wrapped one's
		case interface{ Unwrap() error }:
			causes = []error{w.Unwrap()}
		case interface{ Unwrap() []error }:
			causes, f.Joined = w.Unwrap(), true
		}
	})
	for _, c := range causes {
		if c != nil && *left > 0 {
			f.Causes = append(f.Causes, explain(c, left))
		}
	}
	return f
}

// Value is f's facts as one text; "[text]" when there is none.
func (f *Fault) Value() string {
	if len(f.Facts) == 0 {
		return maskText
	}
	return strings.Join(f.Facts, ", ")
}

// All are f and every fault under it, each before its causes.
func (f *Fault) All() []*Fault {
	all := []*Fault{f}
	for _, c := range f.Causes {
		all = append(all, c.All()...)
	}
	return all
}

// String is the whole chain in one line:
// "*fmt.wrapError > *pgconn.PgError (SQLSTATE 23505)".
func (f *Fault) String() string {
	parts := make([]string, 0, 4)
	for _, x := range f.All() {
		s := x.Type
		if len(x.Facts) > 0 {
			s += " (" + x.Value() + ")"
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, " > ")
}

var sqlState = regexp.MustCompile(`^[0-9A-Z]{5}$`)

// factsOf are the safe facts of err alone. A method that panics (one called
// on a nil pointer) tells nothing.
func factsOf(err error) []string {
	var facts []string
	add := func(s string) { facts = append(facts, s) }
	status := func(n int) {
		if n >= 100 && n <= 599 {
			add("HTTP " + strconv.Itoa(n))
		}
	}
	code := func(c problem.Code) {
		if Identifier(string(c)) {
			add("code " + string(c))
		}
	}
	switch err { //nolint:errorlint // this error itself: a wrapped one has a Fault of its own
	case context.Canceled:
		add("context canceled")
	case context.DeadlineExceeded:
		add("context deadline exceeded")
	case io.EOF, io.ErrUnexpectedEOF, http.ErrHandlerTimeout, http.ErrServerClosed:
		add(err.Error())
	}
	guard(func() {
		if refusal, ok := err.(problem.Error); ok { //nolint:errorlint // as above
			code(refusal.Code)
			status(httpjson.Status(refusal.Kind))
		}
	})
	guard(func() {
		if in, ok := err.(*problem.InvalidInput); ok { //nolint:errorlint // as above
			for _, field := range in.Fields[:min(len(in.Fields), 5)] {
				if Identifier(string(field.Code)) {
					add("field " + string(field.Code))
				}
			}
		}
	})
	guard(func() {
		if c, ok := err.(interface{ ProblemCode() problem.Code }); ok {
			code(c.ProblemCode())
		}
	})
	guard(func() {
		if r, ok := err.(interface{ ProblemReason() problem.Reason }); ok && Identifier(string(r.ProblemReason())) {
			add("reason " + string(r.ProblemReason()))
		}
	})
	guard(func() {
		if s, ok := err.(interface{ SQLState() string }); ok && sqlState.MatchString(s.SQLState()) {
			add("SQLSTATE " + s.SQLState())
		}
	})
	guard(func() {
		switch s := err.(type) { //nolint:errorlint // as above
		case interface{ HTTPStatus() int }:
			status(s.HTTPStatus())
		case interface{ HTTPStatusCode() int }:
			status(s.HTTPStatusCode())
		}
	})
	guard(func() {
		// Any type may have the method RuntimeError: only Go's own are
		// known to hold types, sizes and addresses alone.
		t := reflect.TypeOf(err)
		if t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		_, ofRuntime := err.(runtime.Error) //nolint:errorlint // as above
		if ofRuntime && (t.PkgPath() == "runtime" || t.PkgPath() == "internal/runtime/maps") ||
			t.PkgPath() == "syscall" && t.Name() == "Errno" {
			add(err.Error())
		}
	})
	guard(func() {
		if late, ok := err.(interface{ Timeout() bool }); ok && late.Timeout() && !errors.Is(err, context.DeadlineExceeded) {
			add("timeout")
		}
	})
	return facts
}

// guard calls f, and goes on when it panics.
func guard(f func()) {
	defer func() {
		if recover() != nil {
			return // what f found out before it panicked stays
		}
	}()
	f()
}
