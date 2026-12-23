// Package redact decides what the service's errors, logs, traces and metrics
// may carry when they leave the region its data stays in: for an error
// tracker or an OpenTelemetry collector hosted elsewhere. It is an
// allow-list: what is not known to be safe is withheld, so a customer's name
// or words never leave because nobody thought of them. platform/sentry and
// platform/telemetry both apply it; the service's own log, on stderr, is
// never touched.
package redact

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/problem"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/httpjson"
)

// What a withheld value becomes, so that a reader sees there was one.
const (
	maskText   = "[text]"
	maskNumber = "[number]"
	maskUUID   = "[uuid]"
	maskTime   = "[time]"
	maskSecret = "[redacted]"
)

// Keys are the attribute keys whose values may leave the region: the
// scaffold's own, and those a service adds. The zero Keys has the
// scaffold's.
type Keys struct{ extra map[string]bool }

// NewKeys returns the scaffold's keys and extra, a service's own: keys of
// attributes that never hold personal data or a customer's words, such as
// the ID of a thing ("order_id"). It refuses a key that is never sent: a
// request's address, its client, what a model was told or said, a
// credential.
func NewKeys(extra ...string) (Keys, error) {
	k := Keys{extra: make(map[string]bool, len(extra))}
	var errs []error
	for _, key := range extra {
		switch {
		case key == "" || strings.ContainsAny(key, " \t\n"):
			errs = append(errs, fmt.Errorf("safe key %q: not an attribute's key", key))
		case blocked(key) || secretKey(key):
			errs = append(errs, fmt.Errorf("safe key %q: this attribute never leaves the region", key))
		default:
			k.extra[key] = true
		}
	}
	return k, errors.Join(errs...)
}

// Policy is what may be sent to one destination. The zero Policy is that of
// a destination outside the region, with the scaffold's keys.
type Policy struct {
	// Keys are the attributes sent as they are.
	Keys Keys
	// InRegion says the destination is in the region the service's data
	// stays in: texts are then sent whole, but scrubbed (Scrub).
	InRegion bool
}

// form is what the value of an allowed key must look like.
type form int

const (
	anyScalar  form = iota + 1 // a text, a number or a UUID
	identifier                 // see Identifier
	number                     // a number
	status                     // a number or an identifier
	method                     // an HTTP method
	request                    // a UUID or a trace ID
	host                       // a host's name or address, of a call the service makes
	typeName                   // a Go type's name, or an HTTP status
	state                      // an SQLSTATE
)

// scaffoldKey is the form of key when it is one of the scaffold's.
func scaffoldKey(key string) form {
	switch key {
	case "module", "job", "kind", "event", "check", "code", "reason", "process", "outcome", "state", "pool.part",
		"app.process", "messaging.destination.name", "messaging.system", "messaging.operation.name", "messaging.operation.type",
		"db.system.name", "db.namespace", "db.operation.name", "network.protocol.name", "network.transport", "url.scheme",
		"gen_ai.operation.name", "gen_ai.provider.name", "gen_ai.system":
		return identifier
	case "attempt", "max_attempts", "http.response.status_code", "http.request.body.size", "http.response.body.size",
		"http.request.resend_count", "gen_ai.usage.input_tokens", "gen_ai.usage.output_tokens",
		"gen_ai.usage.cache_creation.input_tokens", "gen_ai.usage.cache_read.input_tokens", "gen_ai.request.max_tokens":
		return number
	case "status":
		return status
	case "method", "http.request.method":
		return method
	case "request_id":
		return request
	case "server.address", "server.port":
		return host
	case "error.type", "exception.type", "panic_type":
		return typeName
	case "db.response.status_code":
		return state
	case "route", "pattern", "http.route", "stack", "exception.stacktrace", ChainKey, "version", "commit",
		"network.protocol.version", "gen_ai.request.model", "gen_ai.response.model":
		return anyScalar
	}
	return 0
}

// ChainKey is the attribute of a span's exception event that tells the
// error's chain as Fault.String does.
const ChainKey = "exception.chain"

func (k Keys) form(key string) form {
	if f := scaffoldKey(key); f != 0 {
		return f
	}
	if k.extra[key] {
		if key == "host" {
			return host
		}
		return anyScalar
	}
	return 0
}

// blocked reports whether the attribute key is removed outside the region,
// and may not be allowed: a request's address and its client, and what a
// model was told or said.
func blocked(key string) bool {
	switch key {
	case httpjson.PathAttr, "url.path", "url.query", "url.full", "http.url", "http.target",
		"client.address", "client.port", "network.peer.address", "network.peer.port", "http.client_ip",
		"user_agent.original", "http.user_agent", "http.request.method_original",
		"gen_ai.input.messages", "gen_ai.output.messages", "gen_ai.system_instructions",
		"gen_ai.tool.definitions", "gen_ai.tool.call.arguments", "gen_ai.tool.call.result",
		"gen_ai.prompt", "gen_ai.completion":
		return true
	}
	return false
}

// neverSent reports whether the attribute key is removed in the region too:
// a path may hold a token, and the route says which request it was.
func neverSent(key string) bool {
	switch key {
	case httpjson.PathAttr, "url.path", "url.query", "http.target":
		return true
	}
	return false
}

// Identifier reports whether s looks like a name the code gives something:
// a letter, then letters, digits, "_", "-" and ".", at most 64 in all.
func Identifier(s string) bool { return identifierForm.MatchString(s) }

var (
	identifierForm = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,63}$`)
	requestForm    = regexp.MustCompile(`^(?:[0-9a-fA-F]{32}|[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12})$`)
	uuidForm       = regexp.MustCompile(`^[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12}$`)
	hostForm       = regexp.MustCompile(`^(?:\[[0-9A-Fa-f:.]+\]|[0-9A-Fa-f:]*:[0-9A-Fa-f:.]*|[A-Za-z0-9](?:[A-Za-z0-9.-]{0,251}[A-Za-z0-9])?)(?::[0-9]{1,5})?$`)
	typeForm       = regexp.MustCompile(`^(?:[1-5][0-9]{2}|[A-Za-z_*\[][A-Za-z0-9_.*/\[\]{}-]{0,199})$`)
)

// Method is m when it is one of HTTP's own, else "_OTHER": a client may send
// any word as its method.
func Method(m string) string {
	switch m {
	case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "CONNECT", "OPTIONS", "TRACE", "QUERY":
		return m
	}
	return "_OTHER"
}

// fits returns v, a text or a number (else "", false), as a key of form f
// sends it. outgoing says it is of a call the service makes.
func (f form) fits(v any, outgoing bool) (any, bool) {
	s, isText := v.(string)
	switch f {
	case anyScalar:
		return v, true
	case identifier:
		return v, isText && Identifier(s)
	case number:
		return v, !isText
	case status:
		return v, !isText || Identifier(s)
	case method:
		return Method(s), isText
	case request:
		return v, isText && requestForm.MatchString(s)
	case host:
		return v, outgoing && (!isText || hostForm.MatchString(s))
	case typeName:
		return v, isText && typeForm.MatchString(s)
	case state:
		return v, isText && sqlState.MatchString(s)
	}
	return nil, false
}

// Outgoing says whose attribute one is.
type Outgoing bool

// Span is what an attribute of a span or of one of its events is sent as;
// ok is false for one that is removed. outgoing says the span is of a call
// the service makes: of a request it serves, the client chose the host.
func (p Policy) Span(key string, v any, outgoing Outgoing) (sent any, ok bool) {
	return p.value([]string{key}, v, bool(outgoing))
}

// Metric reports whether a metric keeps the attribute, whole: one withheld,
// or scrubbed, is dropped.
func (p Policy) Metric(key string, v any, outgoing Outgoing) bool {
	sent, ok := p.Span(key, v, outgoing)
	return ok && reflect.DeepEqual(sent, v)
}

// Log is what the attribute key of a log record is sent as; ok is false for
// one that is removed. key has the names of the groups it is in before it,
// joined with dots ("job.attempt"): it is allowed, or removed, with them or
// without.
func (p Policy) Log(key string, v slog.Value) (sent any, ok bool) {
	names := []string{key}
	for {
		_, rest, more := strings.Cut(key, ".")
		if !more {
			break
		}
		names = append(names, rest)
		key = rest
	}
	return p.value(names, v.Resolve().Any(), true)
}

// LogAttrs are attrs as they are sent, groups included; groups are the names
// of those open, each followed by a dot.
func (p Policy) LogAttrs(groups string, attrs []slog.Attr) []slog.Attr {
	out := make([]slog.Attr, 0, len(attrs))
	for _, a := range attrs {
		a.Value = a.Value.Resolve()
		if a.Value.Kind() == slog.KindGroup {
			in := groups
			if a.Key != "" {
				in += a.Key + "."
			}
			out = append(out, slog.Attr{Key: a.Key, Value: slog.GroupValue(p.LogAttrs(in, a.Value.Group())...)})
			continue
		}
		if v, ok := p.Log(groups+a.Key, a.Value); ok {
			out = append(out, slog.Any(a.Key, v))
		}
	}
	return out
}

// value is what v, under any of names, is sent as.
func (p Policy) value(names []string, v any, outgoing bool) (any, bool) {
	leaf := names[len(names)-1]
	if p.InRegion {
		for _, n := range names {
			if neverSent(n) {
				return nil, false
			}
			if secretKey(n) {
				return maskSecret, true
			}
		}
		return scrubValue(v, keepsPaths(leaf)), true
	}
	var f form
	for _, n := range names {
		if blocked(n) {
			return nil, false
		}
		if f == 0 {
			f = p.Keys.form(n)
		}
	}
	switch x := v.(type) {
	case nil:
		return nil, true
	case error:
		return Explain(x).String(), true
	case bool, time.Duration:
		return x, true
	case problem.Code:
		return identifierOr(string(x)), true
	case problem.Reason:
		return identifierOr(string(x)), true
	}
	scalar, mask := scalarOf(v)
	if scalar == nil || f == 0 {
		return mask, true
	}
	if _, isTime := scalar.(time.Time); isTime {
		if f != anyScalar {
			return mask, true
		}
		return scalar, true
	}
	sent, ok := f.fits(scalar, outgoing)
	if text, isText := sent.(string); ok && isText {
		// A credential may look like a name; a route or a stack never
		// holds one whole.
		return clean(text, keepsPaths(leaf)), true
	}
	if ok {
		return sent, true
	}
	return mask, true
}

// clean is text when there is nothing in it to scrub; else its scrubbed form
// when it is written in the code (known), and none of it when it is not.
func clean(text string, known bool) string {
	scrubbed := scrubKnown(text)
	if scrubbed != text && !known {
		return maskText
	}
	return scrubbed
}

func identifierOr(s string) string {
	if s == "" || Identifier(s) {
		return clean(s, false)
	}
	return maskText
}

// scalarOf is v as a plain text, number or time, nil when it is none, and
// what it becomes when it is withheld. A type that writes itself (a
// fmt.Stringer) is none: what it writes is anyone's guess.
func scalarOf(v any) (scalar any, mask string) {
	if t, ok := v.(time.Time); ok {
		return t, maskTime
	}
	r := reflect.ValueOf(v)
	if r.Kind() == reflect.Array && r.Len() == 16 && r.Type().Elem().Kind() == reflect.Uint8 && r.Type().Name() == "UUID" {
		var b [16]byte
		for i := range b {
			b[i] = byte(r.Index(i).Uint())
		}
		h := hex.EncodeToString(b[:])
		return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:], maskUUID
	}
	if _, writes := v.(fmt.Stringer); writes {
		return nil, maskText
	}
	switch r.Kind() {
	case reflect.String:
		if uuidForm.MatchString(r.String()) {
			return r.String(), maskUUID
		}
		return r.String(), maskText
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return r.Int(), maskNumber
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return r.Uint(), maskNumber
	case reflect.Float32, reflect.Float64:
		return r.Float(), maskNumber
	default:
		return nil, maskText
	}
}

// keepsPaths reports whether the attribute key holds paths that are written
// in the code: a route's, a stack's files.
func keepsPaths(key string) bool {
	switch key {
	case "route", "pattern", "http.route", "stack", "exception.stacktrace", ChainKey, "exception.type", "error.type":
		return true
	}
	return false
}

// scrubValue is what v is sent as in the region: numbers, booleans,
// durations and times as they are; a text, scrubbed, and so each of a
// []string's; anything else as text first, an error its Error(), a
// fmt.Stringer its String(), a []byte its bytes, a struct as %+v writes it.
func scrubValue(v any, paths bool) any {
	clean := Scrub
	if paths {
		clean = scrubKnown
	}
	switch x := v.(type) {
	case nil, bool, time.Duration, time.Time:
		return x
	case string:
		return clean(x)
	case []string:
		out := make([]string, len(x))
		for i, s := range x {
			out[i] = clean(s)
		}
		return out
	case []byte:
		return clean(string(x))
	case error:
		return clean(fmt.Sprint(x)) // Error(), and "<nil>" when it panics on a nil pointer
	case fmt.Stringer:
		return clean(fmt.Sprint(x))
	}
	switch r := reflect.ValueOf(v); r.Kind() {
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64:
		return v
	default:
		return clean(fmt.Sprintf("%+v", v))
	}
}

// Error is what the text of err is sent as in the region.
func (p Policy) Error(err error) string { return Scrub(fmt.Sprint(err)) }

type libraryKey struct{}

// Library returns h for the logger given to a library, or kept for one,
// whose messages are not the service's own: outside the region they are
// replaced by a fixed one naming it, "<name> log". What the service itself
// logs, on stderr, keeps them.
func Library(h slog.Handler, name string) slog.Handler { return library{Handler: h, name: name} }

type library struct {
	slog.Handler
	name string
}

func (l library) Handle(ctx context.Context, r slog.Record) error {
	return l.Handler.Handle(context.WithValue(ctx, libraryKey{}, l.name), r)
}

func (l library) WithAttrs(attrs []slog.Attr) slog.Handler {
	return library{l.Handler.WithAttrs(attrs), l.name}
}

func (l library) WithGroup(name string) slog.Handler {
	return library{l.Handler.WithGroup(name), l.name}
}

// Message is what the message of a record logged with ctx is sent as, and
// the attributes sent beside it. The service's own is a constant, which a
// check of archtest's sees to (constantNames).
func (p Policy) Message(ctx context.Context, msg string) (string, []slog.Attr) {
	name, ofLibrary := ctx.Value(libraryKey{}).(string)
	switch {
	case !ofLibrary:
		return scrubKnown(msg), nil
	case p.InRegion:
		return Scrub(msg), nil
	default:
		return name + " log", []slog.Attr{slog.String("text", maskText)}
	}
}
