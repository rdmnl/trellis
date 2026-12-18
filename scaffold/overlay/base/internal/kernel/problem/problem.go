// Package problem describes the errors a client can act on: what kind of
// refusal each is, which every transport answers the same way (over HTTP, a
// status), and a stable code, which clients switch on and word for people.
//
// A module declares its refusals in its contract, as sentinels made by a
// kind's constructor, and the codes of its input's fields as constants,
// each with a comment saying what it means:
//
//	// ErrNotFound is returned when the order does not exist.
//	var ErrNotFound = problem.NotFound("order_not_found", "the order does not exist")
//
//	const CodeTooManyLines problem.Code = "too_many_lines" // an order has more lines than it may
//
// The app returns them (wrapped or not, errors.Is finds them), and refuses
// invalid input field by field with Fields. An HTTP adapter answers any of
// them with httpjson.Fail. scaffold sync lists every code the service
// declares in api/errors.yaml, for its clients: go tool scaffold docs errors.
package problem

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Code is a stable code a client acts on, in snake_case: the code of a
// refusal, or of one of its input's fields. A code keeps its meaning, and
// its kind, for as long as clients may see it.
type Code string

// Kind is what kind of refusal an error is. Each transport answers a kind
// in one way: over HTTP, the status beside each.
type Kind string

// The kinds of refusal.
const (
	KindInvalid         Kind = "invalid"          // 422: the input breaks a rule
	KindNotFound        Kind = "not_found"        // 404: what was named does not exist, or the caller may not know it does
	KindConflict        Kind = "conflict"         // 409: the state does not allow it now
	KindForbidden       Kind = "forbidden"        // 403: the caller may not do it
	KindUnauthenticated Kind = "unauthenticated"  // 401: who is asking is unknown
	KindPaymentRequired Kind = "payment_required" // 402: the caller's plan does not allow it
	KindRateLimited     Kind = "rate_limited"     // 429: too many requests; retry later
	KindUnavailable     Kind = "unavailable"      // 503: cannot be done now; retry later
)

// Error is a refusal: its kind, its code, and a detail in English for
// people reading logs and developers. Clients act on the code, never on the
// detail. It is a value, compared with ==, so errors.Is finds a sentinel
// however deeply it is wrapped.
type Error struct {
	Kind   Kind
	Code   Code
	Detail string
}

func (e Error) Error() string { return string(e.Code) + ": " + e.Detail }

// Invalid is a refusal of input that breaks a rule as a whole ("the end is
// before the start"). Name the fields at fault with Fields instead.
func Invalid(code Code, detail string) Error { return Error{KindInvalid, code, detail} }

// NotFound is a refusal because what the request names does not exist, or
// the caller may not know it does.
func NotFound(code Code, detail string) Error { return Error{KindNotFound, code, detail} }

// Conflict is a refusal because of the state something is in.
func Conflict(code Code, detail string) Error { return Error{KindConflict, code, detail} }

// Forbidden is a refusal because the caller may not do it.
func Forbidden(code Code, detail string) Error { return Error{KindForbidden, code, detail} }

// Unauthenticated is a refusal because who is asking is unknown.
func Unauthenticated(code Code, detail string) Error {
	return Error{KindUnauthenticated, code, detail}
}

// PaymentRequired is a refusal because the caller's plan does not allow it.
func PaymentRequired(code Code, detail string) Error {
	return Error{KindPaymentRequired, code, detail}
}

// Reason is a stable value saying why something ended as it did, kept in a
// row, returned in a field or sent in an event (failure_reason), which a
// client acts on as it does on a code, in snake_case. A contract declares
// each as a constant, with a comment saying what it means, and scaffold sync
// lists them by module under reasons in api/errors.yaml:
//
//	const ReasonNoStock problem.Reason = "no_stock" // the product ran out before the order was packed
//
// The empty Reason is none. Reason(row.Reason) turns a stored one back.
type Reason string

// RateLimited is a refusal because the caller asked too often.
func RateLimited(code Code, detail string) Error { return Error{KindRateLimited, code, detail} }

// Unavailable is a refusal because it cannot be done now.
func Unavailable(code Code, detail string) Error { return Error{KindUnavailable, code, detail} }

// Field is one field of the input at fault.
type Field struct {
	// Pointer is where the field is: a JSON Pointer (RFC 6901) into the
	// input as the client sent it ("/lines/0/quantity").
	Pointer string
	// Code is what is wrong with it: a constant the contract declares, or
	// one of this package's (CodeRequired, CodeTooLong, …).
	Code Code
	// Detail says what is wrong, in English, for developers.
	Detail string
}

// InvalidInput is input refused field by field. errors.Is(err,
// ErrInvalidInput) reports it.
type InvalidInput struct {
	Fields []Field
}

func (e *InvalidInput) Error() string {
	parts := make([]string, len(e.Fields))
	for i, f := range e.Fields {
		parts[i] = f.Pointer + ": " + string(f.Code)
		if f.Detail != "" {
			parts[i] += " (" + f.Detail + ")"
		}
	}
	return ErrInvalidInput.Error() + ": " + strings.Join(parts, "; ")
}

func (e *InvalidInput) Unwrap() error { return ErrInvalidInput }

// Fields refuses the input for the fields given, or returns nil when there
// are none: a use case collects what is wrong, then returns Fields(found...).
func Fields(fields ...Field) error {
	if len(fields) == 0 {
		return nil
	}
	return &InvalidInput{Fields: fields}
}

// ErrInvalidInput is what every InvalidInput is.
var ErrInvalidInput = Invalid(CodeInvalidInput, "the input has invalid fields")

// ErrTenantReadOnly is the tenant gate's refusal for a tenant that may not
// be changed (scaffold tenant-gate): a registry with no code of its own
// for why returns it from ReadOnly.
var ErrTenantReadOnly = Forbidden(CodeTenantReadOnly, "the tenant is read-only")

// Extended is a refusal with members of its own, which a client reads beside
// its code (when a limit renews; how many are allowed). errors.Is(e, e.Err)
// holds.
type Extended struct {
	Err     Error
	Members map[string]json.RawMessage
}

func (e *Extended) Error() string { return e.Err.Error() }

func (e *Extended) Unwrap() error { return e.Err }

// reserved reports whether name is a member every problem has, which With
// cannot set.
func reserved(name string) bool {
	switch name {
	case "", "type", "title", "status", "detail", "instance", "code", "request_id", "errors":
		return true
	}
	return false
}

// With returns err with members, each encoded as JSON:
//
//	return problem.With(orders.ErrLimitReached, map[string]any{"limit": 10, "renews_at": renews})
//
// A member that cannot be encoded, or that is one of the members every
// problem has (type, title, status, detail, instance, code, request_id,
// errors), is a mistake of the caller's: the error returned then says so,
// and is not a refusal, so the client gets a server error.
func With(err Error, members map[string]any) error {
	out := &Extended{Err: err, Members: make(map[string]json.RawMessage, len(members))}
	for name, v := range members {
		if reserved(name) {
			return fmt.Errorf("problem member %q of %s: every problem has it", name, err.Code)
		}
		raw, jerr := json.Marshal(v)
		if jerr != nil {
			return fmt.Errorf("problem member %q of %s: %w", name, err.Code, jerr)
		}
		out.Members[name] = raw
	}
	return out
}

// Later is a refusal saying when to try again: RetryAfter makes one.
type Later struct {
	Err   error
	After time.Duration
}

func (e *Later) Error() string { return e.Err.Error() }

func (e *Later) Unwrap() error { return e.Err }

// RetryAfter returns err saying the request may be tried again after d,
// for a refusal of kind RateLimited or Unavailable; over HTTP, the answer's
// Retry-After header, in whole seconds, at least one:
//
//	return problem.RetryAfter(orders.ErrTooManyExports, time.Until(window.End))
//
// err may be a refusal problem.With extends.
func RetryAfter(err error, d time.Duration) error {
	return &Later{Err: err, After: d}
}

// Codes every service has. The platform answers with the first ones itself;
// the codes of fields are for any module's input.
const (
	CodeInvalidInput         Code = "invalid_input"          // some fields of the input are invalid: see errors
	CodeInternal             Code = "internal"               // the service failed; the request may be retried
	CodeMalformedRequest     Code = "malformed_request"      // the request's address, or a text in it, holds U+0000 or bytes that are not UTF-8
	CodeMalformedBody        Code = "malformed_body"         // the request's body is not the JSON the route takes
	CodeBodyTooLarge         Code = "body_too_large"         // the request's body is larger than the route takes
	CodeUnsupportedMediaType Code = "unsupported_media_type" // the request's body is not of a media type the route takes: see Content-Type
	CodeRouteNotFound        Code = "route_not_found"        // no route of the service has this address
	CodeMethodNotAllowed     Code = "method_not_allowed"     // the address takes other methods: see Allow
	CodeNotReady             Code = "not_ready"              // the service cannot serve requests yet
	CodeTokenRequired        Code = "token_required"         // the route needs a token and the request has none
	CodeInvalidToken         Code = "invalid_token"          // the request's token is not valid: expired, or not the issuer's
	CodeMissingScope         Code = "missing_scope"          // the token lacks a scope the route needs
	CodeAuthUnavailable      Code = "auth_unavailable"       // the token cannot be checked yet; retry
	CodeWrongTenant          Code = "wrong_tenant"           // the token is not for a tenant, or not for the one the request names
	CodeTenantReadOnly       Code = "tenant_read_only"       // the tenant is read-only: the request would change it

	CodeRequired          Code = "required"           // the field is missing or empty
	CodeTooShort          Code = "too_short"          // the text, list or object has fewer characters, items or fields than allowed
	CodeTooLong           Code = "too_long"           // the text, list or object has more characters, items or fields than allowed
	CodeTooSmall          Code = "too_small"          // the number is below the least allowed
	CodeTooLarge          Code = "too_large"          // the number is above the most allowed
	CodeInvalidFormat     Code = "invalid_format"     // the text is not in the form the field takes (an email, a date)
	CodeInvalidValue      Code = "invalid_value"      // the value is not one the field takes
	CodeInvalidCharacters Code = "invalid_characters" // the text holds U+0000, which no text may
	CodeInvalidType       Code = "invalid_type"       // the value is of another JSON type than the field's
	CodeUnknownField      Code = "unknown_field"      // the field is not one the input has
	CodeInvalidCursor     Code = "invalid_cursor"     // the cursor is not one of this list in this order: begin again at the first page
)

// Is reports whether err is, or wraps, a refusal of kind k.
func Is(err error, k Kind) bool {
	e, ok := errors.AsType[Error](err)
	return ok && e.Kind == k
}
