package httpjson_test

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/problem"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/httpjson"
)

// TestDecodeRefusesNUL: every text of a body that holds U+0000, however deep,
// and a field so named, is named; one that only writes about it is not.
func TestDecodeRefusesNUL(t *testing.T) {
	for body, want := range map[string]string{
		`{"title":"a\u0000b"}`: "/title invalid_characters",
		`{"title":"\u0000","lines":[{"n":"x"},{"n":"\u0000"}]}`: "/title invalid_characters /lines/1/n invalid_characters",
		`{"a\u0000":1}`:       "/a\x00 invalid_characters",
		`"\u0000"`:            " invalid_characters",
		`{"title":"\\u0000"}`: "",
		`{"title":"tab\t, bell \u0007, é, 😀"}`: "",
	} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		var v any
		err := httpjson.Decode(httptest.NewRecorder(), r, &v)
		var got []string
		if in, ok := errors.AsType[*problem.InvalidInput](err); ok {
			for _, f := range in.Fields {
				got = append(got, f.Pointer+" "+string(f.Code))
			}
		} else if err != nil {
			t.Errorf("%s: %v", body, err)
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s: %q, want %q", body, got, want)
		}
	}
}

// TestHandlerTakesText: no route sees an address or a header PostgreSQL
// could not store.
func TestHandlerTakesText(t *testing.T) {
	var seen *http.Request
	mux := http.NewServeMux()
	mux.HandleFunc("GET /things/{id}", func(_ http.ResponseWriter, r *http.Request) { seen = r })
	h := httpjson.Handler(mux, httpjson.Options{Logger: slog.New(slog.DiscardHandler)})
	for target, want := range map[string]int{
		"/things/a%00b":               400,
		"/things/%ff":                 400,
		"/things/a?q=%00":             400,
		"/things/a?q=ok&q=%ff":        400,
		"/things/a?%00=1":             400,
		"/things/%C3%A9?q=%C3%A9+%0A": 200,
		"/things/a?q=%zz&r=%2500":     200, // not an escape; a percent sign and two zeros
	} {
		seen = nil
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, target, nil))
		if w.Code != want || (seen != nil) != (want == 200) {
			t.Errorf("GET %s: %d, route reached: %v; want %d", target, w.Code, seen != nil, want)
		}
		if want == 400 && (!strings.Contains(w.Body.String(), `"code":"malformed_request"`) || w.Header().Get("X-Request-ID") == "") {
			t.Errorf("GET %s: %s %v", target, w.Body, w.Header())
		}
	}

	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/things/a", nil)
	r.Header = http.Header{"User-Agent": {"caf\xe9"}, "X-Two": {"ok", "\xff"}, "Accept": {"é"}}
	h.ServeHTTP(httptest.NewRecorder(), r)
	if seen.UserAgent() != "caf"+string(utf8.RuneError) || seen.Header["X-Two"][1] != string(utf8.RuneError) || seen.Header["X-Two"][0] != "ok" || seen.Header.Get("Accept") != "é" {
		t.Errorf("headers %q", seen.Header)
	}
	if utf8.ValidString(r.UserAgent()) {
		t.Error("the caller's request was changed")
	}
}

type sqlError string

func (e sqlError) Error() string    { return "ERROR: " + string(e) }
func (e sqlError) SQLState() string { return string(e) }

// TestServerErrorForARefusedText: a text PostgreSQL refuses is the client's
// mistake, and raises no error of the service's; any other failure does.
func TestServerErrorForARefusedText(t *testing.T) {
	for state, want := range map[sqlError]string{
		"22021": "400 malformed_request WARN",
		"22P05": "400 malformed_request WARN",
		"23505": "500 internal ERROR",
	} {
		var log bytes.Buffer
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
		httpjson.Fail(w, r, slog.New(slog.NewTextHandler(&log, nil)), fmt.Errorf("add: %w", state))
		p := strings.Fields(want)
		if fmt.Sprint(w.Code) != p[0] || !strings.Contains(w.Body.String(), `"code":"`+p[1]+`"`) || !strings.Contains(log.String(), "level="+p[2]) ||
			strings.Contains(w.Body.String(), string(state)) || !strings.Contains(log.String(), string(state)) {
			t.Errorf("%s: %d %s, log %s; want %s", string(state), w.Code, w.Body, log.String(), want)
		}
	}
}
