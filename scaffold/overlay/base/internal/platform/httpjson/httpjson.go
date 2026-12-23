// Package httpjson holds the JSON request and response helpers HTTP adapters
// share, and the service's error answers: RFC 9457 problem details, each
// with a stable code (go tool scaffold docs errors).
package httpjson

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/problem"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/drain"
)

// maxBody caps the size of a decoded request body.
const maxBody = 1 << 20

// Decode reads one JSON value from r's body into v, rejecting unknown fields
// and trailing data. With the service's API specs (Options.Schemas), the
// body is first checked against the schema of the operation of the route
// r matched. Its error is one Fail answers: 415 unsupported_media_type for
// a body whose Content-Type is not application/json (nor a +json type), 413
// body_too_large for one over 1 MiB, 400 malformed_body for one that is not
// one JSON value (an object naming a field twice is none), and 422
// invalid_input naming every field at fault: what the schema does not take,
// an unknown field, a value of the wrong JSON type, a text its field cannot
// read (a date, a UUID), a text holding U+0000, which PostgreSQL does not
// store. A field's name is matched exactly, as the schema
// matches it: "Name" is not "name", so v's fields say theirs in json tags.
//
// Refusing other media types also keeps a page of another site from
// sending JSON with a user's cookie: a browser sends application/json
// across sites only after asking the service (a CORS preflight), while a
// form's text/plain needs no asking.
func Decode(w http.ResponseWriter, r *http.Request, v any) error {
	if r.Header.Get("Content-Type") == "" && r.ContentLength == 0 {
		return malformed("the request has no body")
	}
	body, err := ReadBody(w, r, maxBody, "application/json", "application/*+json")
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return malformed("the request has no body")
	}
	// The schema and v must read the same body: one that is not JSON, or
	// says a field twice, is refused before either does.
	if err := jsonv2.Unmarshal(body, new(jsontext.Value)); err != nil {
		return decodeError(err)
	}
	if err := nulFields(body); err != nil {
		return err
	}
	if s := schemas(r.Context()); s != nil && r.Pattern != "" {
		if err := s.CheckBody(r.Pattern, body); err != nil {
			return err
		}
	}
	if err := jsonv2.Unmarshal(body, v, decoding()); err != nil {
		return decodeError(err)
	}
	return nil
}

// decoding are Decode's options: encoding/json's semantics, with no
// unknown field, no field named twice, and names matched exactly.
func decoding() jsonv2.Options {
	return jsonv2.JoinOptions(json.DefaultOptionsV1(), json.ReportErrorsWithLegacySemantics(false),
		jsonv2.RejectUnknownMembers(true), jsonv2.MatchCaseInsensitiveNames(false), jsontext.AllowDuplicateNames(false))
}

// DecodeOptional is Decode for a route whose body is optional (its spec's
// requestBody not required): a request with no body, no Content-Type and
// no length, leaves v as it is and returns false; any other is decoded and
// checked as Decode does, and returns true.
//
//	var in grantInput
//	if _, err := httpjson.DecodeOptional(w, r, &in); err != nil {
//		httpjson.Fail(w, r, h.logger, err)
//		return
//	}
func DecodeOptional(w http.ResponseWriter, r *http.Request, v any) (bool, error) {
	if r.Header.Get("Content-Type") == "" && r.ContentLength == 0 {
		return false, nil
	}
	return true, Decode(w, r, v)
}

// ReadBody reads r's body, of at most limit bytes, for a route that takes
// a body other than JSON (an image, a CSV file). Its error is one Fail
// answers: 413 body_too_large for a body over limit, read or declared in
// Content-Length, and, when mediaTypes are given, 415
// unsupported_media_type for one whose Content-Type is none of them, with
// the types it takes in Accept. A type may be a pattern: "image/*",
// "application/*+json". A text type's charset, when given, must be utf-8.
//
//	photo, err := httpjson.ReadBody(w, r, accounts.MaxPhotoBytes, "image/jpeg")
//	if err != nil {
//		httpjson.Fail(w, r, h.logger, err)
//		return
//	}
//
// An empty body is no error: the route says whether it takes one. A larger
// file goes to storage through an upload link, or, for a client that
// cannot use one, through BodyReader, never held whole.
func ReadBody(w http.ResponseWriter, r *http.Request, limit int64, mediaTypes ...string) ([]byte, error) {
	if len(mediaTypes) > 0 {
		if err := mediaType(w, r, mediaTypes); err != nil {
			return nil, err
		}
	}
	if r.ContentLength > limit {
		return nil, tooLarge(limit)
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		return nil, decodeError(err)
	}
	return body, nil
}

// mediaType refuses r's body unless its Content-Type is one of types.
func mediaType(w http.ResponseWriter, r *http.Request, types []string) error {
	refuse := func(detail string) error {
		w.Header().Set("Accept", strings.Join(types, ", "))
		return &bodyError{status: http.StatusUnsupportedMediaType, code: problem.CodeUnsupportedMediaType, detail: detail}
	}
	header := r.Header.Get("Content-Type")
	if header == "" {
		return refuse("the request has no Content-Type; the route takes " + strings.Join(types, ", "))
	}
	mt, params, err := mime.ParseMediaType(header)
	if err != nil {
		return refuse("the Content-Type " + strconv.Quote(header) + " is not a media type")
	}
	if cs, ok := params["charset"]; ok && !strings.EqualFold(cs, "utf-8") {
		return refuse("the charset " + strconv.Quote(cs) + " is not utf-8")
	}
	for _, t := range types {
		if matchType(t, mt) {
			return nil
		}
	}
	return refuse(mt + " is not one of " + strings.Join(types, ", "))
}

// matchType reports whether the media type mt (lower case, as
// mime.ParseMediaType gives it) is pattern: a type, "image/*", or
// "application/*+json".
func matchType(pattern, mt string) bool {
	pattern = strings.ToLower(pattern)
	typ, sub, _ := strings.Cut(mt, "/")
	ptyp, psub, _ := strings.Cut(pattern, "/")
	switch {
	case ptyp != typ:
		return false
	case psub == "*":
		return true
	case strings.HasPrefix(psub, "*+"):
		return strings.HasSuffix(sub, psub[1:]) && len(sub) > len(psub)-1
	}
	return psub == sub
}

// BodyReader returns r's body for a route that passes a large one on (a
// part of an upload, to storage) without holding it, and its size, the
// Content-Length the request declares. Before anything is read it refuses,
// as ReadBody does, a Content-Type not among mediaTypes and a declared
// length over limit (413 body_too_large). A body that ends before its
// declared length fails the read with 400 malformed_body, so what it was
// copied to fails too and keeps nothing. A body sent with no declared
// length (chunked) is read whole first, at most limit bytes, since what
// stores it needs its size: the reader is then that copy. Its errors, and
// the read's, wrapped by what read it, are ones Fail answers; a body over
// limit is ErrBodyTooLarge, for a route that answers it its own way.
//
// The body may take longer than the server gives a request, as long as it
// keeps coming: at most an hour in all, or until the deadline of r's context
// when it has one (r.WithContext). The route then has HTTP_WRITE_TIMEOUT,
// from the body's end, to answer, or the write deadline it set itself
// (http.ResponseController) before reading.
//
//	body, size, err := httpjson.BodyReader(w, r, files.MaxPartBytes, "application/octet-stream")
//	if err != nil {
//		httpjson.Fail(w, r, h.logger, err)
//		return
//	}
//	err = h.svc.PutPart(r.Context(), upload, n, body, size)
func BodyReader(w http.ResponseWriter, r *http.Request, limit int64, mediaTypes ...string) (body io.Reader, size int64, err error) {
	if len(mediaTypes) > 0 {
		if err := mediaType(w, r, mediaTypes); err != nil {
			return nil, 0, err
		}
	}
	switch {
	case r.ContentLength < 0:
		whole, err := io.ReadAll(newBodyReader(w, r, limit))
		if err != nil {
			return nil, 0, err
		}
		return bytes.NewReader(whole), int64(len(whole)), nil
	case r.ContentLength > limit:
		return nil, 0, tooLarge(limit)
	}
	return newBodyReader(w, r, r.ContentLength), r.ContentLength, nil
}

// bodyStall is how long BodyReader waits for a client that sends nothing:
// a large body may take longer than the server gives a request
// (HTTP_READ_TIMEOUT), as long as it keeps coming.
const bodyStall = 30 * time.Second

// bodyTime is how long a body BodyReader reads may take in all, unless its
// request's context says: a client sending a byte now and then does not keep
// its connection for ever.
const bodyTime = time.Hour

// bodyReader turns the failures of reading a request body into refusals
// Fail answers, and moves the connection's deadlines as the body comes.
type bodyReader struct {
	r    io.Reader
	conn deadlines
	// until is when the whole body must have come.
	until time.Time
	// answer is how long the server gives a request to be answered
	// (HTTP_WRITE_TIMEOUT); 0 is no limit.
	answer time.Duration
}

func newBodyReader(w http.ResponseWriter, r *http.Request, limit int64) bodyReader {
	b := bodyReader{r: http.MaxBytesReader(w, r.Body, limit), conn: deadlinesOf(w), until: time.Now().Add(bodyTime)}
	if t, ok := r.Context().Deadline(); ok {
		b.until = t
	}
	if srv, ok := r.Context().Value(http.ServerContextKey).(*http.Server); ok {
		b.answer = srv.WriteTimeout
	}
	return b
}

func (b bodyReader) Read(p []byte) (int, error) {
	stall := time.Now().Add(bodyStall)
	if stall.After(b.until) {
		stall = b.until
	}
	if err := b.conn.bodyRead(stall); err != nil {
		return 0, decodeError(err)
	}
	if err := b.answerBy(stall); err != nil {
		return 0, decodeError(err)
	}
	n, err := b.r.Read(p)
	if err != nil {
		// The body is over, whole or not: the route's time to answer starts.
		// A connection that is gone by then leaves a whole body whole.
		if gone := b.answerBy(time.Now()); gone != nil && !errors.Is(err, io.EOF) {
			err = errors.Join(err, gone)
		}
	}
	switch {
	case err == nil, errors.Is(err, io.EOF):
		return n, err
	case errors.Is(err, io.ErrUnexpectedEOF):
		return n, malformed("the body was cut off before its end")
	default:
		return n, decodeError(err)
	}
}

// answerBy gives the request its time to be answered, counted from t.
func (b bodyReader) answerBy(t time.Time) error {
	if b.answer <= 0 {
		return nil
	}
	return b.conn.bodyAnswer(t.Add(b.answer))
}

// deadlines moves a connection's deadlines for the body read from it.
type deadlines interface {
	bodyRead(t time.Time) error
	bodyAnswer(t time.Time) error
}

// deadlinesOf returns the deadlines of the connection w answers: through
// the sentWriter Handler serves with, which knows whether the route set its
// own, or else w's.
func deadlinesOf(w http.ResponseWriter) deadlines {
	for next := w; ; {
		switch t := next.(type) {
		case *sentWriter:
			return t
		case interface{ Unwrap() http.ResponseWriter }:
			next = t.Unwrap()
		default:
			return plainDeadlines{http.NewResponseController(w)}
		}
	}
}

// plainDeadlines are those of a writer Handler does not serve with (a
// test's); one that keeps no deadlines has none to move.
type plainDeadlines struct{ rc *http.ResponseController }

func (d plainDeadlines) bodyRead(t time.Time) error { return supported(d.rc.SetReadDeadline(t)) }

func (d plainDeadlines) bodyAnswer(t time.Time) error { return supported(d.rc.SetWriteDeadline(t)) }

// supported is err, or nil for a writer that keeps no deadlines.
func supported(err error) error {
	if errors.Is(err, http.ErrNotSupported) {
		return nil
	}
	return err
}

func tooLarge(limit int64) error {
	return &bodyError{status: http.StatusRequestEntityTooLarge, code: problem.CodeBodyTooLarge,
		detail: fmt.Sprintf("the body is larger than %d bytes", limit)}
}

// decodeError turns what encoding/json reports into a refusal Fail answers.
func decodeError(err error) error {
	if big, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return tooLarge(big.Limit)
	}
	if late, ok := errors.AsType[interface {
		error
		Timeout() bool
	}](err); ok && late.Timeout() {
		return malformed("the body did not arrive in time")
	}
	if in, ok := errors.AsType[*jsonv2.SemanticError](err); ok {
		f := problem.Field{Pointer: string(in.JSONPointer), Code: problem.CodeInvalidType}
		switch {
		case errors.Is(in, jsonv2.ErrUnknownName):
			f.Code = problem.CodeUnknownField
		case in.JSONKind == jsontext.KindString && in.Err != nil:
			f.Code, f.Detail = problem.CodeInvalidFormat, in.Err.Error()
		case in.GoType != nil:
			f.Detail = "a JSON " + in.JSONKind.String() + " where the field takes a " + in.GoType.String()
		}
		return problem.Fields(f)
	}
	return malformed(err.Error())
}

func malformed(detail string) error {
	return &bodyError{status: http.StatusBadRequest, code: problem.CodeMalformedBody, detail: detail}
}

// bodyError is a request body the route cannot read at all: a refusal of
// the transport's, which no contract declares.
type bodyError struct {
	status int
	code   problem.Code
	detail string
}

func (e *bodyError) Error() string { return "decode request body: " + e.detail }

// HTTPStatus and ProblemCode are what an error report may say of the
// refusal, without its text (redact.Explain).
func (e *bodyError) HTTPStatus() int { return e.status }

func (e *bodyError) ProblemCode() problem.Code { return e.code }

// Is makes a body over its route's limit ErrBodyTooLarge.
func (e *bodyError) Is(target error) bool {
	return target == ErrBodyTooLarge && e.code == problem.CodeBodyTooLarge
}

// ErrBodyTooLarge is, by errors.Is, the refusal of a request body over
// its route's limit (413 body_too_large) by Decode, ReadBody or BodyReader,
// declared or found while reading: for a route that answers it its own
// way.
var ErrBodyTooLarge = errors.New("httpjson: the request body is larger than the route takes")

// Write sends v as a JSON response with the given status. v is encoded
// before anything is sent: a value that cannot be encoded (a NaN, a channel)
// is a bug, answered with a 500 problem and recorded on r's span, never sent
// as a half-written body.
func Write(w http.ResponseWriter, r *http.Request, status int, v any) {
	body, err := json.Marshal(v)
	if err != nil {
		record(r, fmt.Errorf("encode response: %w", err))
		Error(w, r, http.StatusInternalServerError, problem.CodeInternal, "")
		return
	}
	send(w, r, "application/json", status, body)
}

// send writes the status and body. A body the client no longer reads is
// recorded on r's span: the status is already sent, so there is no one left
// to tell.
func send(w http.ResponseWriter, r *http.Request, contentType string, status int, body []byte) {
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	if _, err := w.Write(append(body, '\n')); err != nil {
		record(r, fmt.Errorf("write response: %w", err))
	}
}

// record puts err on the span of the request being served.
func record(r *http.Request, err error) {
	trace.SpanFromContext(r.Context()).RecordError(err)
}

// Problem is the body of every error response: an RFC 9457 problem detail,
// sent as application/problem+json, with the members every problem of the
// service has (code, request_id), the fields at fault of invalid input
// (errors), and a refusal's own members (problem.With).
type Problem struct {
	// Type is a URI naming the kind of problem: the service's problem
	// types' address followed by the code (PROBLEM_TYPES_URL), else
	// "about:blank".
	Type string `json:"type"`
	// Title is the status's text ("Not Found").
	Title string `json:"title"`
	// Status is the HTTP status code.
	Status int `json:"status"`
	// Detail explains this occurrence, in English, for developers; clients
	// act on Code.
	Detail string `json:"detail,omitempty"`
	// Code is the stable code clients act on: every one is in
	// api/errors.yaml.
	Code problem.Code `json:"code"`
	// RequestID names the request in the service's logs (X-Request-ID).
	RequestID string `json:"request_id,omitempty"`
	// Errors are the fields at fault, for invalid input.
	Errors []FieldError `json:"errors,omitempty"`
	// Members are the refusal's own members, sent beside the others.
	Members map[string]json.RawMessage `json:"-"`
}

// FieldError is one field at fault in a Problem.
type FieldError struct {
	Pointer string       `json:"pointer"`
	Code    problem.Code `json:"code"`
	Detail  string       `json:"detail,omitempty"`
}

// MarshalJSON writes p's members, its own ones (Members) among them.
func (p Problem) MarshalJSON() ([]byte, error) {
	type plain Problem
	body, err := json.Marshal(plain(p))
	if err != nil || len(p.Members) == 0 {
		return body, err
	}
	all := make(map[string]json.RawMessage, len(p.Members)+8)
	maps.Copy(all, p.Members)
	var own map[string]json.RawMessage
	if err := json.Unmarshal(body, &own); err != nil {
		return nil, err
	}
	maps.Copy(all, own) // a member every problem has wins
	return json.Marshal(all)
}

// UnmarshalJSON reads a problem, its own members into Members.
func (p *Problem) UnmarshalJSON(data []byte) error {
	type plain Problem
	var known plain
	if err := json.Unmarshal(data, &known); err != nil {
		return err
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(data, &all); err != nil {
		return err
	}
	for _, name := range []string{"type", "title", "status", "detail", "instance", "code", "request_id", "errors"} {
		delete(all, name)
	}
	if len(all) > 0 {
		known.Members = all
	}
	*p = Problem(known)
	return nil
}

// Error sends a problem with the given status and code, and detail, which
// tells a developer what went wrong. detail never carries internal errors:
// ServerError handles those. A handler answers its contract's errors with
// Fail instead; Error is for answers of the transport's own (a missing
// header, an unsupported media type).
func Error(w http.ResponseWriter, r *http.Request, status int, code problem.Code, detail string) {
	write(w, r, Problem{Status: status, Code: code, Detail: detail})
}

// ErrorWith is Error with members of the problem's own, each encoded as
// JSON (auth's 403 lists the missing scopes). A member that cannot be
// encoded is left out, and recorded on the request's span.
func ErrorWith(w http.ResponseWriter, r *http.Request, status int, code problem.Code, detail string, members map[string]any) {
	p := Problem{Status: status, Code: code, Detail: detail, Members: make(map[string]json.RawMessage, len(members))}
	for name, v := range members {
		raw, err := json.Marshal(v)
		if err != nil {
			record(r, fmt.Errorf("problem member %q of %s: %w", name, code, err))
			continue
		}
		p.Members[name] = raw
	}
	write(w, r, p)
}

// write completes p from r and sends it. A problem is never stored by a
// cache (Cache-Control: no-store): it says what this request met, and a
// cached 404 would hide what is created next, a cached 401 or 403 answer
// a caller with another's refusal.
func write(w http.ResponseWriter, r *http.Request, p Problem) {
	w.Header().Set("Cache-Control", "no-store")
	p.Type = "about:blank"
	if base := typesURL(r.Context()); base != "" {
		p.Type = base + string(p.Code)
	}
	p.Title = http.StatusText(p.Status)
	p.RequestID = RequestID(r)
	count(r, p)
	body, err := json.Marshal(p)
	if err != nil { // a member With accepted is already JSON
		record(r, fmt.Errorf("encode problem: %w", err))
		w.WriteHeader(p.Status)
		return
	}
	send(w, r, "application/problem+json", p.Status, body)
}

// count records the problem p answers r with: http.server.problems, by
// code, status and route.
func count(r *http.Request, p Problem) {
	problems, err := otel.Meter("platform/httpjson").Int64Counter("http.server.problems", metric.WithUnit("{problem}"),
		metric.WithDescription("Error answers, by the problem's code, its status and the route."))
	if err != nil {
		otel.Handle(err)
		return
	}
	attrs := []attribute.KeyValue{attribute.String("code", string(p.Code)), attribute.Int("http.response.status_code", p.Status)}
	if route := Route(r); route != "" {
		attrs = append(attrs, attribute.String("http.route", route))
	}
	problems.Add(r.Context(), 1, metric.WithAttributes(attrs...))
}

// Route is the path of the route that matched r ("/orders/{id}"), "" when
// none did.
func Route(r *http.Request) string {
	if _, path, ok := strings.Cut(r.Pattern, " "); ok {
		return strings.TrimSpace(path)
	}
	return r.Pattern
}

// Fail answers err. A refusal (problem.Error, wrapped or not) gets its
// kind's status and its code; invalid input (problem.Fields) gets 422
// invalid_input with the fields at fault in errors; a refusal problem.With
// extends also gets its members. Anything else is a failure the client
// cannot act on: ServerError logs it and answers 500.
//
//	order, err := h.svc.Get(r.Context(), id)
//	if err != nil {
//		httpjson.Fail(w, r, h.logger, err)
//		return
//	}
func Fail(w http.ResponseWriter, r *http.Request, logger *slog.Logger, err error) {
	if body, ok := errors.AsType[*bodyError](err); ok {
		write(w, r, Problem{Status: body.status, Code: body.code, Detail: body.detail})
		return
	}
	refusal, ok := errors.AsType[problem.Error](err)
	if !ok {
		ServerError(w, r, logger, err)
		return
	}
	if later, ok := errors.AsType[*problem.Later](err); ok {
		w.Header().Set("Retry-After", strconv.FormatInt(int64(max(1, math.Ceil(later.After.Seconds()))), 10))
	}
	p := Problem{Status: Status(refusal.Kind), Code: refusal.Code, Detail: refusal.Detail}
	if in, ok := errors.AsType[*problem.InvalidInput](err); ok {
		for _, f := range in.Fields {
			p.Errors = append(p.Errors, FieldError(f))
		}
	}
	if ext, ok := errors.AsType[*problem.Extended](err); ok {
		p.Members = ext.Members
	}
	write(w, r, p)
}

// Status is the HTTP status of a kind of refusal; 500 for a kind it does not
// know.
func Status(k problem.Kind) int {
	switch k {
	case problem.KindInvalid:
		return http.StatusUnprocessableEntity
	case problem.KindNotFound:
		return http.StatusNotFound
	case problem.KindConflict:
		return http.StatusConflict
	case problem.KindForbidden:
		return http.StatusForbidden
	case problem.KindUnauthenticated:
		return http.StatusUnauthorized
	case problem.KindPaymentRequired:
		return http.StatusPaymentRequired
	case problem.KindRateLimited:
		return http.StatusTooManyRequests
	case problem.KindUnavailable:
		return http.StatusServiceUnavailable
	}
	return http.StatusInternalServerError
}

// statusClientGone is the status a request its client gave up on is
// recorded with; no one reads it. Proxies (nginx) use the same.
const statusClientGone = 499

// PathAttr is the log attribute holding a request's path as the client sent
// it: with its IDs, and whatever else a client puts in one (an email, an
// invitation's token), so it stays in the service's own logs.
const PathAttr = "path"

// ServerError handles an error the client cannot act on: it logs err once,
// here where it is handled, with the request it failed and its route, and sends a 500
// internal problem without the error's details. A request cut short
// because its client went away is no failure of the service: it is logged
// at INFO, and its span and metrics say 499. One whose text PostgreSQL
// refuses (a NUL in a form's field) is the client's mistake: it is logged at
// WARN, and answered 400 malformed_request.
func ServerError(w http.ResponseWriter, r *http.Request, logger *slog.Logger, err error) {
	// A request's context cancelled with no cause of its own is its
	// client's leaving: a service that stops before it is done says so.
	if errors.Is(context.Cause(r.Context()), context.Canceled) && errors.Is(err, context.Canceled) {
		logger.InfoContext(r.Context(), "request abandoned by its client", "method", r.Method, PathAttr, r.URL.Path,
			"request_id", RequestID(r), "error", err)
		w.WriteHeader(statusClientGone)
		return
	}
	if notText(err) {
		logger.WarnContext(r.Context(), "request refused: the database does not store a text of it", "method", r.Method, PathAttr, r.URL.Path,
			"request_id", RequestID(r), "error", err)
		Error(w, r, http.StatusBadRequest, problem.CodeMalformedRequest, "a text of the request holds U+0000, or bytes that are not UTF-8")
		return
	}
	logger.ErrorContext(r.Context(), "request failed", "method", r.Method, "route", Route(r), PathAttr, r.URL.Path,
		"request_id", RequestID(r), "error", err)
	Error(w, r, http.StatusInternalServerError, problem.CodeInternal, "")
}

// Routes returns mux as a handler that answers a request no route of mux
// matches with a problem (NoRoute), instead of the standard library's
// plain text.
func Routes(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pattern := mux.Handler(r); pattern == "" {
			NoRoute(w, r, mux)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// NoRoute answers r, which no route of mux matches, with a problem: 405
// method_not_allowed, with the methods the path takes in Allow, when it has
// routes for other methods, else 404 route_not_found.
func NoRoute(w http.ResponseWriter, r *http.Request, mux *http.ServeMux) {
	probe := &statusOnly{header: http.Header{}}
	mux.ServeHTTP(probe, r) // only the mux's own answer runs: no route matched
	if probe.status == http.StatusMethodNotAllowed {
		w.Header().Set("Allow", probe.header.Get("Allow"))
		Error(w, r, http.StatusMethodNotAllowed, problem.CodeMethodNotAllowed, r.Method+" is not one of "+probe.header.Get("Allow"))
		return
	}
	Error(w, r, http.StatusNotFound, problem.CodeRouteNotFound, "no route serves "+r.Method+" "+r.URL.Path)
}

// statusOnly records the status and header a handler answers with, and
// drops its body.
type statusOnly struct {
	header http.Header
	status int
}

func (s *statusOnly) Header() http.Header         { return s.header }
func (s *statusOnly) Write(b []byte) (int, error) { return len(b), nil }
func (s *statusOnly) WriteHeader(status int)      { s.status = status }

// RequestIDHeader carries a request's ID, from a client that names its
// requests and back in every response.
const RequestIDHeader = "X-Request-ID"

// safeRequestID is what a client's request ID may look like; anything else
// is not used, so logs never carry a client's arbitrary text as an ID.
var safeRequestID = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

type requestKey struct{}

type requestInfo struct {
	id      string
	options Options
}

// Options are what Handler gives the requests it serves.
type Options struct {
	// TypesURL, when not empty, is the address problem types are
	// documented under: a problem's type is TypesURL followed by its code
	// (PROBLEM_TYPES_URL).
	TypesURL string
	// Logger is where a handler's panic is logged (Handler). Without one, a
	// panic goes on to net/http, which closes the connection.
	Logger *slog.Logger
	// Schemas, when not nil, checks the bodies Decode reads: the service's
	// API specs (scaffold enable openapi).
	Schemas Schemas
	// TrustedProxies are the proxies in front of the service
	// (HTTP_TRUSTED_PROXIES), whose X-Forwarded-For ClientAddr believes.
	TrustedProxies []netip.Prefix
}

// ClientAddr returns the address of the client r came from: its peer's,
// unless the peer is one of the trusted proxies (Options.TrustedProxies);
// then the nearest address in X-Forwarded-For, read from the right, that is
// not a trusted proxy's. A client cannot so pass for another by sending an
// X-Forwarded-For of its own: every hop it adds stands left of the ones the
// trusted proxies append. An address that does not parse stops the walk at
// the proxy before it. The zero Addr when the peer's own does not parse.
func ClientAddr(r *http.Request) netip.Addr {
	info, _ := r.Context().Value(requestKey{}).(requestInfo)
	return ClientAddrBehind(r, info.options.TrustedProxies)
}

// ClientAddrBehind is ClientAddr for a request Handler has not served yet,
// behind the proxies trusted.
func ClientAddrBehind(r *http.Request, trusted []netip.Prefix) netip.Addr {
	addr := peerAddr(r)
	if !addr.IsValid() || !InNetworks(addr, trusted) {
		return addr
	}
	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(v, ",")...)
	}
	for i := len(hops) - 1; i >= 0; i-- {
		hop, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			return addr
		}
		addr = hop.Unmap()
		if !InNetworks(addr, trusted) {
			return addr
		}
	}
	return addr
}

func peerAddr(r *http.Request) netip.Addr {
	if ap, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
		return ap.Addr().Unmap()
	}
	addr, err := netip.ParseAddr(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}
	}
	return addr.Unmap()
}

// InNetworks reports whether addr is in one of prefixes.
func InNetworks(addr netip.Addr, prefixes []netip.Prefix) bool {
	for _, p := range prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// ParseTrustedProxies reads HTTP_TRUSTED_PROXIES and HTTP_TRUSTED_TRACES:
// networks, comma-separated, each an address (10.0.0.7) or a network
// (10.0.0.0/8, fd00::/8).
func ParseTrustedProxies(s string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for part := range strings.SplitSeq(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if p, err := netip.ParsePrefix(part); err == nil {
			out = append(out, p.Masked())
			continue
		}
		addr, err := netip.ParseAddr(part)
		if err != nil {
			return nil, fmt.Errorf("%q is not an address or a network (10.0.0.0/8)", part)
		}
		out = append(out, netip.PrefixFrom(addr.Unmap(), addr.Unmap().BitLen()))
	}
	return out, nil
}

// Schemas checks a request body against the schema of its route's
// operation.
type Schemas interface {
	// CheckBody returns a problem.Fields naming what is wrong with body, a
	// request body sent to the route ServeMux pattern matched; nil when it
	// passes or the route has no schema.
	CheckBody(pattern string, body []byte) error
}

// Handler returns h, giving every request an ID: the client's X-Request-ID
// when it is safe to log, else the request's trace ID, else a random one.
// The ID is sent back in X-Request-ID and is every problem's request_id.
// o is what the requests' problems and Decode use.
//
// A request whose path or query is not text, once unescaped (a NUL, bytes
// that are not UTF-8), is answered 400 malformed_request before any route
// sees it, and bytes that are not UTF-8 in a header reach it as U+FFFD.
//
// A handler that panics has its request answered with a 500 problem, when
// it has sent nothing yet, else cut off, and the panic is logged once, with
// its stack, as any failure is. http.ErrAbortHandler, which asks for the
// connection to be closed, passes through.
func Handler(h http.Handler, o Options) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := clientOrTraceID(r)
		if id == "" {
			id = randomID()
		}
		w.Header().Set(RequestIDHeader, id)
		served := r.WithContext(context.WithValue(r.Context(), requestKey{}, requestInfo{id: id, options: o}))
		defer CarryBack(r, served)
		sent := &sentWriter{ResponseWriter: w, track: drain.Tracker(r.Context())}
		defer func() {
			sent.over()
			if sent.returned != nil {
				sent.returned()
			}
		}()
		if o.Logger != nil {
			defer answerPanic(sent, served, id, o.Logger)
		}
		if !textAddress(r.URL) {
			Error(sent, served, http.StatusBadRequest, problem.CodeMalformedRequest, "the address holds U+0000, or bytes that are not UTF-8")
			return
		}
		served.Header = textHeaders(r.Header)
		h.ServeHTTP(sent, served)
	})
}

// answerPanic, deferred, answers r, served with w, when its handler
// panicked (Handler).
func answerPanic(w *sentWriter, r *http.Request, id string, logger *slog.Logger) {
	p := recover()
	if p == nil {
		return
	}
	if err, ok := p.(error); ok && errors.Is(err, http.ErrAbortHandler) {
		panic(p)
	}
	failure, ok := p.(error)
	if ok {
		failure = fmt.Errorf("panic: %w", failure)
	} else {
		failure = fmt.Errorf("panic: %v", p)
	}
	logger.ErrorContext(r.Context(), "request panicked", "method", r.Method, "route", Route(r), PathAttr, r.URL.Path,
		"request_id", id, "error", failure, "panic_type", fmt.Sprintf("%T", p), "stack", string(debug.Stack()))
	if w.sent {
		panic(http.ErrAbortHandler) // half an answer is no answer: the client sees it cut off
	}
	for _, name := range []string{"Content-Length", "Content-Encoding", "Content-Disposition", "ETag", "Last-Modified"} {
		w.Header().Del(name) // of the answer it did not get to send
	}
	Error(w, r, http.StatusInternalServerError, problem.CodeInternal, "")
}

// sentWriter records whether an answer has begun. What the writer under it
// can do besides, http.ResponseController finds through Unwrap; Flush and
// Hijack are there for code that asks for the interfaces.
type sentWriter struct {
	http.ResponseWriter
	sent bool
	// track has the service wait for a connection the handler takes over;
	// returned, then, is to be called when the handler returns.
	track    func(net.Conn) (net.Conn, func())
	returned func()

	// mu guards the two below: what a route hands its body to may read it in
	// a goroutine of its own, and after the route has returned.
	mu sync.Mutex
	// ownAnswer is set once the route has set its write deadline itself.
	ownAnswer bool
	// done is set once the handler has returned: the connection is then
	// another request's.
	done bool
}

// SetWriteDeadline is what http.ResponseController calls: a deadline the
// route sets is kept, whatever body it reads after.
func (s *sentWriter) SetWriteDeadline(t time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ownAnswer = true
	return http.NewResponseController(s.ResponseWriter).SetWriteDeadline(t)
}

// bodyRead moves the connection's read deadline for a BodyReader.
func (s *sentWriter) bodyRead(t time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return http.ErrBodyReadAfterClose
	}
	return plainDeadlines{http.NewResponseController(s.ResponseWriter)}.bodyRead(t)
}

// bodyAnswer moves the connection's write deadline for a BodyReader, unless
// the route set its own.
func (s *sentWriter) bodyAnswer(t time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done || s.ownAnswer {
		return nil
	}
	return plainDeadlines{http.NewResponseController(s.ResponseWriter)}.bodyAnswer(t)
}

// over records that the handler has returned.
func (s *sentWriter) over() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.done = true
}

func (s *sentWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *sentWriter) WriteHeader(status int) {
	s.sent = s.sent || status >= 200 || status == http.StatusSwitchingProtocols
	s.ResponseWriter.WriteHeader(status)
}

func (s *sentWriter) Write(b []byte) (int, error) {
	s.sent = true
	return s.ResponseWriter.Write(b)
}

// ReadFrom keeps a file's copy to the client the kernel's (sendfile).
func (s *sentWriter) ReadFrom(r io.Reader) (int64, error) {
	s.sent = true
	return io.Copy(s.ResponseWriter, r)
}

// Flush implements http.Flusher.
func (s *sentWriter) Flush() {
	s.sent = true
	_ = http.NewResponseController(s.ResponseWriter).Flush() // a Flusher has no error to give
}

// FlushError is what http.ResponseController calls.
func (s *sentWriter) FlushError() error {
	s.sent = true
	return http.NewResponseController(s.ResponseWriter).Flush()
}

// Hijack implements http.Hijacker, for a WebSocket.
func (s *sentWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(s.ResponseWriter).Hijack()
	if err == nil {
		s.sent = true
		conn, s.returned = s.track(conn)
	}
	return conn, rw, err
}

// CarryBack gives r what serving served, a copy of it (r.WithContext),
// found out: the route that matched, after which telemetry names the
// request's span and metrics, and the form it parsed, whose temporary files
// net/http removes by the request it made. A middleware that passes on a
// copy of its request defers it:
//
//	served := r.WithContext(ctx)
//	defer httpjson.CarryBack(r, served)
//	next.ServeHTTP(w, served)
func CarryBack(r, served *http.Request) {
	if served.Pattern != "" {
		r.Pattern = served.Pattern
	}
	if served.MultipartForm != nil {
		r.MultipartForm = served.MultipartForm
	}
}

// RequestID is the ID Handler gave r; outside Handler (a handler's own
// test), the client's or the trace's, or "".
func RequestID(r *http.Request) string {
	if info, ok := r.Context().Value(requestKey{}).(requestInfo); ok {
		return info.id
	}
	return clientOrTraceID(r)
}

// RequestIDOf is the ID of the request ctx is of, which Handler gave it; ""
// for work no request began, or one it left to a job.
func RequestIDOf(ctx context.Context) string {
	info, _ := ctx.Value(requestKey{}).(requestInfo)
	return info.id
}

func clientOrTraceID(r *http.Request) string {
	if id := r.Header.Get(RequestIDHeader); safeRequestID.MatchString(id) {
		return id
	}
	if sc := trace.SpanContextFromContext(r.Context()); sc.HasTraceID() {
		return sc.TraceID().String()
	}
	return ""
}

func typesURL(ctx context.Context) string {
	info, _ := ctx.Value(requestKey{}).(requestInfo)
	return info.options.TypesURL
}

func schemas(ctx context.Context) Schemas {
	info, _ := ctx.Value(requestKey{}).(requestInfo)
	return info.options.Schemas
}

// randomID is 16 random bytes, in hex.
func randomID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails
	return hex.EncodeToString(b[:])
}

// ParseTypesURL checks PROBLEM_TYPES_URL: an absolute http or https URL,
// which problem types extend with their code, so it ends in / or #.
func ParseTypesURL(s string) (string, error) {
	if s == "" {
		return "", nil
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", fmt.Errorf("%q is not an absolute http or https URL", s)
	}
	if !strings.HasSuffix(s, "/") && !strings.HasSuffix(s, "#") {
		return "", fmt.Errorf("%q does not end in / or #: a problem's type is it followed by the code", s)
	}
	return s, nil
}
