package sentry

import (
	"fmt"
	"log/slog"
	"reflect"
	"regexp"
	"strings"

	sentrygo "github.com/getsentry/sentry-go"
)

// Sentry is outside the region the service's data stays in, so an event
// carries no customer content or personal data: before it is captured, its
// message, the value of every exception in its chain and every text in its
// log context are scrubbed. The record the service logs itself is not.
//
//   - A URL (any scheme://, quoted or not) keeps its scheme and host, with
//     its port; its user info is dropped, and a path, query or fragment
//     becomes /[redacted]: "https://zoom.us/[redacted]".
//   - A request's path (the attribute httpjson.PathAttr) becomes
//     /[redacted]: the route beside it says which request failed.
//   - An email address becomes [email].
//   - A bearer token ("Bearer <token>") and a JWT (three or more base64url
//     parts joined by dots, the first a JSON header, so starting with ey)
//     become [token]. Other dotted names, such as hosts, stay readable.
var (
	urlPattern    = regexp.MustCompile("\\b[A-Za-z][A-Za-z0-9+.-]*://[^\\s\"'`<>]*")
	emailPattern  = regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}`)
	bearerPattern = regexp.MustCompile(`\b([Bb]earer|BEARER)(\s+)([A-Za-z0-9._~+/-]+=*)`)
	jwtPattern    = regexp.MustCompile(`\bey[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{2,}(?:\.[A-Za-z0-9_-]*)+`)
)

// redactedPath replaces a path.
const redactedPath = "/[redacted]"

// urlTrailer is what may close the text around a URL rather than be part of
// it: kept after the scrubbed URL.
const urlTrailer = `.,;:!?)]}\`

// scrub returns s without the URLs' paths, queries and user info, emails
// and tokens.
func scrub(s string) string {
	if s == "" {
		return s
	}
	s = urlPattern.ReplaceAllStringFunc(s, scrubURL)
	s = emailPattern.ReplaceAllLiteralString(s, "[email]")
	s = bearerPattern.ReplaceAllStringFunc(s, scrubBearer)
	return jwtPattern.ReplaceAllLiteralString(s, "[token]")
}

// scrubURL keeps the scheme and host (and port) of the URL u.
func scrubURL(u string) string {
	trimmed := strings.TrimRight(u, urlTrailer)
	trailer := u[len(trimmed):]
	scheme, rest, _ := strings.Cut(trimmed, "://")
	host, path := rest, ""
	if i := strings.IndexAny(rest, "/?#"); i >= 0 {
		host, path = rest[:i], rest[i:]
	}
	if i := strings.LastIndexByte(host, '@'); i >= 0 {
		host = host[i+1:]
	}
	if path != "" && path != "/" {
		path = redactedPath
	}
	return scheme + "://" + host + path + trailer
}

// scrubBearer replaces the token after Bearer; a plain word ("bearer token
// missing") is no token, and stays.
func scrubBearer(m string) string {
	sub := bearerPattern.FindStringSubmatch(m)
	if strings.Trim(sub[3], "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ") == "" {
		return m
	}
	return sub[1] + sub[2] + "[token]"
}

// scrubEvent scrubs the message of e and the value of each of its
// exceptions (a wrapped error is a chain of them, each with its own text).
func scrubEvent(e *sentrygo.Event) {
	e.Message = scrub(e.Message)
	for i := range e.Exception {
		e.Exception[i].Value = scrub(e.Exception[i].Value)
	}
}

// logValue is what an event's log context carries for the attribute value
// v, a leaf of flatten. Numbers, booleans, durations and times are kept as
// they are; a string, scrubbed; a []string, each of its elements scrubbed.
// Any other value is turned into text first and sent scrubbed, as a string:
// an error its Error(), a fmt.Stringer (a *url.URL, say) its String(), a
// []byte its bytes, and anything else (a struct, a map, another slice) as
// fmt's %+v writes it, since the SDK would otherwise send its fields as
// they are.
func logValue(v slog.Value) any {
	if v.Kind() == slog.KindString {
		return scrub(v.String())
	}
	if v.Kind() != slog.KindAny {
		return v.Any()
	}
	switch x := v.Any().(type) {
	case nil:
		return nil
	case error:
		return scrub(fmt.Sprint(x)) // Error(), and "<nil>" when it panics on a nil pointer
	case []string:
		out := make([]string, len(x))
		for i, s := range x {
			out[i] = scrub(s)
		}
		return out
	case []byte:
		return scrub(string(x))
	case fmt.Stringer:
		return scrub(fmt.Sprint(x))
	default:
		switch reflect.ValueOf(x).Kind() {
		case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
			reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
			reflect.Float32, reflect.Float64:
			return x
		default:
			return scrub(fmt.Sprintf("%+v", x))
		}
	}
}
