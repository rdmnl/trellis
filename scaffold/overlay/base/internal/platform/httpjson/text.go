package httpjson

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/problem"
)

// No text of the service's holds a NUL (U+0000) or bytes that are not UTF-8:
// PostgreSQL stores neither, and would fail the query. What a request says is
// checked as it comes, so no module does it field by field: its address and
// headers by Handler, a JSON body by Decode. What a module reads itself (a
// form, a file's name, base64) PostgreSQL refuses, and ServerError answers
// as the request's fault.

// isText reports whether PostgreSQL could store s.
func isText(s string) bool { return utf8.ValidString(s) && strings.IndexByte(s, 0) < 0 }

// textAddress reports whether u's path and query are text, once unescaped.
func textAddress(u *url.URL) bool {
	if !isText(u.Path) {
		return false
	}
	if u.RawQuery == "" {
		return true
	}
	for name, values := range u.Query() {
		if !isText(name) {
			return false
		}
		for _, v := range values {
			if !isText(v) {
				return false
			}
		}
	}
	return true
}

// textHeaders returns h with U+FFFD for what is not UTF-8 in it: h itself
// when all is. A header may hold any byte but a control character, and a
// client that sends one of another encoding (a browser's name) is served.
func textHeaders(h http.Header) http.Header {
	copied := false
	for name, values := range h {
		for i, v := range values {
			if utf8.ValidString(v) {
				continue
			}
			if !copied {
				h, copied = h.Clone(), true // the loop goes on over the first
			}
			h[name][i] = strings.ToValidUTF8(v, string(utf8.RuneError))
		}
	}
	return h
}

// nulFields refuses the JSON body for each text, or name of a field, in it
// that holds a NUL. body is JSON, and so UTF-8.
func nulFields(body []byte) error {
	if !bytes.Contains(body, []byte(`\u0000`)) {
		return nil // JSON has no other way to say it
	}
	var bad []problem.Field
	for dec := jsontext.NewDecoder(bytes.NewReader(body)); ; {
		t, err := dec.ReadToken()
		if err != nil {
			return problem.Fields(bad...) // the body's end
		}
		if t.Kind() == '"' && strings.IndexByte(t.String(), 0) >= 0 {
			bad = append(bad, problem.Field{Pointer: string(dec.StackPointer()), Code: problem.CodeInvalidCharacters,
				Detail: "holds U+0000, which no text may"})
		}
	}
}

// notText reports whether err is PostgreSQL's refusal of a text: one with a
// NUL or bytes that are not UTF-8 (22021), or jsonb with a NUL (22P05).
func notText(err error) bool {
	pg, ok := errors.AsType[interface {
		error
		SQLState() string
	}](err)
	return ok && (pg.SQLState() == "22021" || pg.SQLState() == "22P05")
}
