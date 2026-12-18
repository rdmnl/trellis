package httpjson_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"math"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/problem"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/httpjson"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/telemetry/telemetrytest"
)

func TestServerErrorLogsAndHidesDetails(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/orders", nil)
	r.Header.Set("X-Request-ID", "req-7")

	httpjson.ServerError(w, r, logger, errors.New("billing unavailable"))

	if w.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", w.Code)
	}
	if body := w.Body.String(); strings.Contains(body, "billing unavailable") {
		t.Errorf("response body %q leaks the error", body)
	}
	if p := decodeProblem(t, w); p.Code != problem.CodeInternal || p.RequestID != "req-7" {
		t.Errorf("problem = %+v", p)
	}
	if got := logs.String(); !strings.Contains(got, "billing unavailable") || !strings.Contains(got, "path=/orders") || !strings.Contains(got, "request_id=req-7") {
		t.Errorf("log %q does not record the error and the request", got)
	}
}

func TestDecode(t *testing.T) {
	type line struct {
		Qty int `json:"qty"`
	}
	for _, c := range []struct {
		body    string
		status  int
		code    problem.Code
		pointer string
	}{
		{`{"name":"a","extra":1}`, 422, problem.CodeInvalidInput, "/extra"},
		{`{"name":"a","lines":[{"qty":"x"}]}`, 422, problem.CodeInvalidInput, "/lines/0/qty"},
		{`{"name":"a","lines":[{"x/y":1}]}`, 422, problem.CodeInvalidInput, "/lines/0/x~1y"},
		{`{"Name":"a"}`, 422, problem.CodeInvalidInput, "/Name"},
		{`{"due":"tomorrow"}`, 422, problem.CodeInvalidInput, "/due"},
		{`{"name":"a"} {}`, 400, problem.CodeMalformedBody, ""},
		{`{"name":"a"}}`, 400, problem.CodeMalformedBody, ""},
		{`{"name":"a"}]`, 400, problem.CodeMalformedBody, ""},
		{`{"name":"a","name":"b"}`, 400, problem.CodeMalformedBody, ""},
		{`{"name":`, 400, problem.CodeMalformedBody, ""},
		{`{"name":"` + strings.Repeat("a", 1<<20) + `"}`, 413, problem.CodeBodyTooLarge, ""},
	} {
		var v struct {
			Name  string    `json:"name"`
			Lines []line    `json:"lines"`
			Due   time.Time `json:"due"`
		}
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(c.body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		err := httpjson.Decode(w, r, &v)
		if err == nil {
			t.Errorf("Decode(%.40s) = nil, want an error", c.body)
			continue
		}
		httpjson.Fail(w, r, slog.New(slog.DiscardHandler), err)
		p := decodeProblem(t, w)
		if w.Code != c.status || p.Code != c.code {
			t.Errorf("Decode(%.40s): %d %s, want %d %s", c.body, w.Code, p.Code, c.status, c.code)
		}
		if c.pointer != "" && (len(p.Errors) != 1 || p.Errors[0].Pointer != c.pointer) {
			t.Errorf("Decode(%.40s): errors %+v, want one at %s", c.body, p.Errors, c.pointer)
		}
	}
}

// TestServerErrorWhenTheClientLeft: a request that failed because its
// client went away is no error of the service's, so none is reported; the
// same error with the client still there is one.
func TestServerErrorWhenTheClientLeft(t *testing.T) {
	for _, c := range []struct {
		gone   bool
		err    error
		status int
		level  string
	}{
		{true, fmt.Errorf("read the order: %w", context.Canceled), 499, "level=INFO"},
		{false, fmt.Errorf("read the order: %w", context.Canceled), 500, "level=ERROR"},
		{true, errors.New("disk full"), 500, "level=ERROR"},
	} {
		ctx, leave := context.WithCancel(t.Context())
		if c.gone {
			leave()
		}
		var logs bytes.Buffer
		w := httptest.NewRecorder()
		httpjson.Fail(w, httptest.NewRequest(http.MethodGet, "/orders/1", nil).WithContext(ctx), slog.New(slog.NewTextHandler(&logs, nil)), c.err)
		if w.Code != c.status || !strings.Contains(logs.String(), c.level) {
			t.Errorf("%v (client gone: %t): %d, log %q; want %d, %s", c.err, c.gone, w.Code, logs.String(), c.status, c.level)
		}
		leave()
	}
}

// TestProblemsAreCounted: each error answer is counted by its code and the
// route.
func TestProblemsAreCounted(t *testing.T) {
	rec := telemetrytest.Record(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /orders/{id}", func(w http.ResponseWriter, r *http.Request) {
		httpjson.Fail(w, r, slog.New(slog.DiscardHandler), problem.NotFound("order_not_found", "no such order"))
	})
	h := httpjson.Handler(httpjson.Routes(mux), httpjson.Options{})
	for _, path := range []string{"/orders/1", "/orders/2", "/nowhere"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}
	if n := rec.Value(t, "http.server.problems", "code", "order_not_found", "http.route", "/orders/{id}"); n != 2 {
		t.Errorf("%v problems order_not_found of the route, want 2", n)
	}
	if n := rec.Value(t, "http.server.problems", "code", "route_not_found"); n != 1 {
		t.Errorf("%v problems route_not_found, want 1", n)
	}
}

// TestHandlerAnswersAPanic: a handler that panics is answered with a 500
// problem when it sent nothing, cut off when it had begun; either way the
// panic is logged once, with its stack and the request.
func TestHandlerAnswersAPanic(t *testing.T) {
	var logs syncBuffer
	mux := http.NewServeMux()
	mux.HandleFunc("GET /early", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "5")
		panic("no such plan")
	})
	mux.HandleFunc("GET /late", func(w http.ResponseWriter, _ *http.Request) {
		if _, err := io.WriteString(w, "half"); err != nil {
			t.Error(err)
		}
		w.(http.Flusher).Flush()
		panic("half way")
	})
	mux.HandleFunc("GET /abort", func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	srv := httptest.NewUnstartedServer(httpjson.Handler(httpjson.Routes(mux), httpjson.Options{Logger: slog.New(slog.NewTextHandler(&logs, nil))}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.Start()
	get := func(path string) (*http.Response, []byte, error) {
		logs.Reset()
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			return nil, nil, err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		return resp, body, err
	}
	resp, body, err := get("/early")
	if err != nil {
		t.Fatal(err)
	}
	var p httpjson.Problem
	if err := json.Unmarshal(body, &p); err != nil || resp.StatusCode != 500 || p.Code != problem.CodeInternal || p.RequestID != resp.Header.Get("X-Request-ID") {
		t.Errorf("a panic before anything was sent: %d %s, %v", resp.StatusCode, body, err)
	}
	if strings.Contains(string(body), "no such plan") {
		t.Errorf("the problem tells the client of the panic: %s", body)
	}
	for _, want := range []string{"level=ERROR", `error="panic: no such plan"`, "path=/early", "request_id=" + p.RequestID, "TestHandlerAnswersAPanic"} {
		if strings.Count(logs.String(), "level=") != 1 || !strings.Contains(logs.String(), want) {
			t.Errorf("the log lacks %s, or has more than one record:\n%s", want, logs.String())
		}
	}
	if _, body, err := get("/late"); err == nil || string(body) != "half" || !strings.Contains(logs.String(), "half way") {
		t.Errorf("a panic half-way: body %q, %v, log %q; want the answer cut off, and the panic logged", body, err, logs.String())
	}
	if _, _, err := get("/abort"); err == nil || logs.String() != "" {
		t.Errorf("http.ErrAbortHandler: %v, log %q; want the connection closed, and no record", err, logs.String())
	}
	srv.Close()
}

// syncBuffer is a buffer a server's goroutines write and a test reads.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func (s *syncBuffer) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.b.Reset()
}

// TestBodyReaderOutlastsTheReadTimeout: a body that keeps coming may take
// longer than the server gives a request; one another route reads may not.
func TestBodyReaderOutlastsTheReadTimeout(t *testing.T) {
	mux := http.NewServeMux()
	answer := func(w http.ResponseWriter, r *http.Request, err error) {
		if err != nil {
			httpjson.Fail(w, r, slog.New(slog.DiscardHandler), err)
		}
	}
	mux.HandleFunc("PUT /part", func(w http.ResponseWriter, r *http.Request) {
		body, _, err := httpjson.BodyReader(w, r, 100)
		if err == nil {
			_, err = io.ReadAll(body)
		}
		answer(w, r, err)
	})
	mux.HandleFunc("PUT /photo", func(w http.ResponseWriter, r *http.Request) {
		_, err := httpjson.ReadBody(w, r, 100)
		answer(w, r, err)
	})
	srv := httptest.NewUnstartedServer(httpjson.Handler(mux, httpjson.Options{Logger: slog.New(slog.DiscardHandler)}))
	srv.Config.ReadTimeout = 300 * time.Millisecond
	srv.Start()
	defer srv.Close()
	for path, want := range map[string]string{"/part": "200", "/photo": "400 the body did not arrive in time"} {
		pr, pw := io.Pipe()
		go func() {
			for range 10 {
				if _, err := pw.Write([]byte("x")); err != nil {
					return
				}
				time.Sleep(60 * time.Millisecond)
			}
			pw.Close()
		}()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, srv.URL+path, pr)
		if err != nil {
			t.Fatal(err)
		}
		req.ContentLength = 10
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Errorf("PUT %s: %v", path, err)
			continue
		}
		got := strconv.Itoa(resp.StatusCode)
		if resp.StatusCode != 200 {
			var p httpjson.Problem
			if err := json.NewDecoder(resp.Body).Decode(&p); err != nil {
				t.Error(err)
			}
			got += " " + p.Detail
		}
		resp.Body.Close()
		if got != want {
			t.Errorf("PUT %s: %s, want %s", path, got, want)
		}
	}
}

// slowPart sends PUT path to a server serving h, with a body of ten bytes
// that takes 600 ms to come, or stops coming after the first when it is to
// stall. The server gives a request 250 ms to be answered.
func slowPart(t *testing.T, h http.HandlerFunc, stall bool) (string, error) {
	t.Helper()
	srv := httptest.NewUnstartedServer(httpjson.Handler(h, httpjson.Options{Logger: slog.New(slog.DiscardHandler)}))
	srv.Config.WriteTimeout = 250 * time.Millisecond
	srv.Start()
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	pr, pw := io.Pipe()
	// A client gives up only once its body ends.
	defer context.AfterFunc(ctx, func() { pr.CloseWithError(ctx.Err()) })()
	go func() {
		for range 10 {
			if _, err := pw.Write([]byte("x")); err != nil || stall {
				return
			}
			time.Sleep(60 * time.Millisecond)
		}
		pw.Close()
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, srv.URL, pr)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = 10
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return strconv.Itoa(resp.StatusCode) + " " + string(b), err
}

// TestASlowBodyIsAnswered: a route has the server's time to answer from the
// end of the body BodyReader gave it, not from the request's arrival, and
// no more than that, unless it set a deadline of its own.
func TestASlowBodyIsAnswered(t *testing.T) {
	route := func(own, work time.Duration) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if own > 0 {
				if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(own)); err != nil {
					t.Error(err)
				}
			}
			body, size, err := httpjson.BodyReader(w, r, 100)
			if err == nil {
				// As a store's client does, which stops at the size.
				_, err = io.CopyN(io.Discard, body, size)
			}
			if err != nil {
				httpjson.Fail(w, r, slog.New(slog.DiscardHandler), err)
				return
			}
			time.Sleep(work)
			httpjson.Write(w, r, http.StatusOK, size)
		}
	}
	for name, c := range map[string]struct {
		own, work time.Duration
		want      string
	}{
		"answered at once":               {0, 0, "200 10"},
		"works too long after the body":  {0, 500 * time.Millisecond, ""},
		"its own deadline is longer":     {5 * time.Second, 500 * time.Millisecond, "200 10"},
		"its own deadline is in the way": {300 * time.Millisecond, 0, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := slowPart(t, route(c.own, c.work), false)
			if strings.TrimSpace(got) != c.want || (err != nil) != (c.want == "") {
				t.Errorf("answer %q, %v; want %q", got, err, c.want)
			}
		})
	}
}

// TestBodyReaderEndsWithTheRequestsContext: a body that does not come whole
// before the deadline of the request's context is refused, and the client
// told.
func TestBodyReaderEndsWithTheRequestsContext(t *testing.T) {
	for name, stall := range map[string]bool{"slow": false, "stalled": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := slowPart(t, func(w http.ResponseWriter, r *http.Request) {
				ctx, cancel := context.WithTimeout(r.Context(), 300*time.Millisecond)
				defer cancel()
				body, _, err := httpjson.BodyReader(w, r.WithContext(ctx), 100)
				if err == nil {
					_, err = io.ReadAll(body)
				}
				httpjson.Fail(w, r, slog.New(slog.DiscardHandler), err)
			}, stall)
			if err != nil || !strings.HasPrefix(got, "400 ") || !strings.Contains(got, "the body did not arrive in time") {
				t.Errorf("answer %q, %v", got, err)
			}
		})
	}
}

// TestALateReadLeavesTheConnection: what still reads a body once its route
// has returned does not touch the deadlines of the connection, which is
// another request's by then.
func TestALateReadLeavesTheConnection(t *testing.T) {
	w := &deadlineWriter{ResponseWriter: httptest.NewRecorder()}
	var body io.Reader
	h := httpjson.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var err error
		if body, _, err = httpjson.BodyReader(w, r, 100); err != nil {
			t.Error(err)
		}
		if _, err := body.Read(make([]byte, 1)); err != nil {
			t.Error(err)
		}
	}), httpjson.Options{})
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/", strings.NewReader("0123456789"))
	r = r.WithContext(context.WithValue(r.Context(), http.ServerContextKey, &http.Server{WriteTimeout: time.Minute}))
	h.ServeHTTP(w, r)
	if w.read != 1 || w.write != 1 {
		t.Fatalf("a read while the route runs moved the deadlines %d and %d times, want once each", w.read, w.write)
	}
	if _, err := body.Read(make([]byte, 1)); err == nil {
		t.Error("a read after the route returned gave no error")
	}
	if w.read != 1 || w.write != 1 {
		t.Errorf("a read after the route returned moved the deadlines: %d, %d", w.read, w.write)
	}
}

// deadlineWriter counts the deadlines set on it.
type deadlineWriter struct {
	http.ResponseWriter
	read, write int
}

func (w *deadlineWriter) SetReadDeadline(time.Time) error  { w.read++; return nil }
func (w *deadlineWriter) SetWriteDeadline(time.Time) error { w.write++; return nil }

// TestHandlerRemovesTheFormsFiles: a form's temporary files are removed
// once its request is answered.
func TestHandlerRemovesTheFormsFiles(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	files := func() int {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		return len(entries)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /photos", func(_ http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1); err != nil || files() != 1 {
			t.Errorf("ParseMultipartForm: %v, with %d temporary files, want 1", err, files())
		}
	})
	srv := httptest.NewServer(httpjson.Handler(httpjson.Routes(mux), httpjson.Options{}))
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("photo", "a.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(make([]byte, 11<<20)); err != nil { // past the 10 MiB a form keeps in memory
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(srv.URL+"/photos", form.FormDataContentType(), &body)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	srv.Close() // waits for the request to end
	if n := files(); n != 0 {
		t.Errorf("%d temporary files left after the request", n)
	}
}

// TestDecodeTakesJSONAlone: a body of another media type than JSON gets
// 415, so a form of another site cannot send one with a user's cookie.
func TestDecodeTakesJSONAlone(t *testing.T) {
	for _, c := range []struct {
		contentType string
		status      int
	}{
		{"application/json", 204},
		{"Application/JSON; charset=UTF-8", 204},
		{"application/merge-patch+json", 204},
		{"application/problem+json", 204},
		{"", 415},
		{"text/plain", 415},
		{"application/x-www-form-urlencoded", 415},
		{"multipart/form-data; boundary=x", 415},
		{"application/json; charset=latin1", 415},
		{"application/+json", 415},
		{"application/jsonx", 415},
		{"not a type", 415},
	} {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"a"}`))
		if c.contentType != "" {
			r.Header.Set("Content-Type", c.contentType)
		}
		w := httptest.NewRecorder()
		var v map[string]any
		if err := httpjson.Decode(w, r, &v); err != nil {
			httpjson.Fail(w, r, slog.New(slog.DiscardHandler), err)
		} else {
			w.WriteHeader(http.StatusNoContent)
		}
		if w.Code != c.status {
			t.Errorf("Content-Type %q: %d, want %d: %s", c.contentType, w.Code, c.status, w.Body)
			continue
		}
		if c.status == 415 {
			if p := decodeProblem(t, w); p.Code != problem.CodeUnsupportedMediaType {
				t.Errorf("Content-Type %q: code %s, want unsupported_media_type", c.contentType, p.Code)
			}
			if got := w.Header().Get("Accept"); got != "application/json, application/*+json" {
				t.Errorf("Content-Type %q: Accept %q", c.contentType, got)
			}
		}
	}
}

func TestReadBody(t *testing.T) {
	jpeg := strings.Repeat("j", 100)
	for _, c := range []struct {
		name, contentType, body string
		declared                int64 // Content-Length when not the body's; -1 for none
		types                   []string
		status                  int
		code                    problem.Code
	}{
		{name: "a body of its type", contentType: "image/jpeg", body: jpeg, types: []string{"image/jpeg"}, status: 200},
		{name: "a pattern", contentType: "image/png", body: jpeg, types: []string{"image/*"}, status: 200},
		{name: "any type", contentType: "", body: jpeg, status: 200},
		{name: "an empty body", contentType: "image/jpeg", body: "", types: []string{"image/jpeg"}, status: 200},
		{name: "another type", contentType: "image/png", body: jpeg, types: []string{"image/jpeg"}, status: 415, code: problem.CodeUnsupportedMediaType},
		{name: "no type", body: jpeg, types: []string{"image/jpeg"}, status: 415, code: problem.CodeUnsupportedMediaType},
		{name: "over the limit", contentType: "image/jpeg", body: jpeg + "!", types: []string{"image/jpeg"}, status: 413, code: problem.CodeBodyTooLarge},
		{name: "over the limit, undeclared", contentType: "image/jpeg", body: jpeg + "!", declared: -1, status: 413, code: problem.CodeBodyTooLarge},
		{name: "declared over the limit", contentType: "image/jpeg", body: "", declared: 1 << 30, status: 413, code: problem.CodeBodyTooLarge},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPut, "/me/photo", strings.NewReader(c.body))
			if c.declared != 0 {
				r.ContentLength = c.declared
			}
			if c.contentType != "" {
				r.Header.Set("Content-Type", c.contentType)
			}
			w := httptest.NewRecorder()
			body, err := httpjson.ReadBody(w, r, int64(len(jpeg)), c.types...)
			if err != nil {
				httpjson.Fail(w, r, slog.New(slog.DiscardHandler), err)
			} else if string(body) != c.body {
				t.Errorf("body %q, want %q", body, c.body)
			}
			if w.Code != c.status {
				t.Fatalf("%d, want %d: %s", w.Code, c.status, w.Body)
			}
			if c.code != "" {
				if p := decodeProblem(t, w); p.Code != c.code {
					t.Errorf("code %s, want %s", p.Code, c.code)
				}
			}
		})
	}
}

// schemas is a Schemas that refuses a body without "ok", recording the
// patterns it was asked about.
type schemas struct{ asked []string }

func (s *schemas) CheckBody(pattern string, body []byte) error {
	s.asked = append(s.asked, pattern)
	if strings.Contains(string(body), "ok") {
		return nil
	}
	return problem.Fields(problem.Field{Pointer: "/name", Code: problem.CodeTooShort, Detail: "must be at least 2 characters"})
}

func TestDecodeChecksTheRoutesSchema(t *testing.T) {
	s := &schemas{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /orders/{id}", func(w http.ResponseWriter, r *http.Request) {
		var v map[string]any
		if err := httpjson.Decode(w, r, &v); err != nil {
			httpjson.Fail(w, r, slog.New(slog.DiscardHandler), err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	h := httpjson.Handler(mux, httpjson.Options{Schemas: s})
	for _, c := range []struct {
		body   string
		status int
		code   problem.Code
		asked  bool
	}{
		{`{"name":"ok"}`, 204, "", true},
		{`{"name":"x"}`, 422, problem.CodeInvalidInput, true},
		{`{"name":`, 400, problem.CodeMalformedBody, false}, // not JSON: Decode says so, not the schema
		{``, 400, problem.CodeMalformedBody, false},
	} {
		s.asked = nil
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/orders/7", strings.NewReader(c.body))
		if c.body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		h.ServeHTTP(w, r)
		if w.Code != c.status {
			t.Errorf("%q: %d, want %d: %s", c.body, w.Code, c.status, w.Body)
			continue
		}
		if c.code != "" {
			p := decodeProblem(t, w)
			if p.Code != c.code {
				t.Errorf("%q: code %s, want %s", c.body, p.Code, c.code)
			}
			if c.status == 422 && (len(p.Errors) != 1 || p.Errors[0].Pointer != "/name" || p.Errors[0].Code != problem.CodeTooShort) {
				t.Errorf("%q: errors %+v", c.body, p.Errors)
			}
		}
		if want := []string{"POST /orders/{id}"}; c.asked != slices.Equal(s.asked, want) {
			t.Errorf("%q: asked about %q", c.body, s.asked)
		}
	}
}

func TestErrorIsAProblemDetail(t *testing.T) {
	w := httptest.NewRecorder()
	httpjson.Error(w, httptest.NewRequest(http.MethodGet, "/orders/7", nil), http.StatusUnsupportedMediaType, "unsupported_media_type", "send JSON")
	if ct := w.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Errorf("Content-Type = %q", ct)
	}
	want := httpjson.Problem{Type: "about:blank", Title: "Unsupported Media Type", Status: 415, Detail: "send JSON", Code: "unsupported_media_type"}
	if p := decodeProblem(t, w); !reflect.DeepEqual(p, want) {
		t.Errorf("problem = %+v, want %+v", p, want)
	}
}

var (
	errGone  = problem.NotFound("order_not_found", "the order does not exist")
	errLimit = problem.RateLimited("too_many_orders", "too many orders this hour")
)

func TestFail(t *testing.T) {
	retry := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name       string
		err        error
		want       string // the problem's JSON, without request_id
		retryAfter string
	}{
		{"try again later", problem.RetryAfter(errLimit, 1500*time.Millisecond),
			`{"code":"too_many_orders","detail":"too many orders this hour","status":429,"title":"Too Many Requests","type":"about:blank"}`, "2"},
		{"later, with members", problem.RetryAfter(problem.With(errLimit, map[string]any{"limit": 3}), time.Millisecond),
			`{"code":"too_many_orders","detail":"too many orders this hour","limit":3,"status":429,"title":"Too Many Requests","type":"about:blank"}`, "1"},
		{"later, of no kind", problem.RetryAfter(errors.New("database down"), time.Minute),
			`{"code":"internal","status":500,"title":"Internal Server Error","type":"about:blank"}`, ""},
		{"a wrapped sentinel", fmt.Errorf("get 7: %w", errGone),
			`{"code":"order_not_found","detail":"the order does not exist","status":404,"title":"Not Found","type":"about:blank"}`, ""},
		{"invalid fields", problem.Fields(problem.Field{Pointer: "/name", Code: problem.CodeTooLong, Detail: "at most 80"}, problem.Field{Pointer: "/qty", Code: problem.CodeRequired}),
			`{"code":"invalid_input","detail":"the input has invalid fields","errors":[{"code":"too_long","detail":"at most 80","pointer":"/name"},{"code":"required","pointer":"/qty"}],"status":422,"title":"Unprocessable Entity","type":"about:blank"}`, ""},
		{"members", problem.With(errLimit, map[string]any{"retry_at": retry, "limit": 3}),
			`{"code":"too_many_orders","detail":"too many orders this hour","limit":3,"retry_at":"2026-12-13T10:00:00Z","status":429,"title":"Too Many Requests","type":"about:blank"}`, ""},
		{"a member With refused", problem.With(errLimit, map[string]any{"code": 1}),
			`{"code":"internal","status":500,"title":"Internal Server Error","type":"about:blank"}`, ""},
		{"an error of no kind", errors.New("database down"),
			`{"code":"internal","status":500,"title":"Internal Server Error","type":"about:blank"}`, ""},
	} {
		w := httptest.NewRecorder()
		httpjson.Fail(w, httptest.NewRequest(http.MethodGet, "/orders/7", nil), slog.New(slog.DiscardHandler), c.err)
		var got map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		delete(got, "request_id")
		norm, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		if string(norm) != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, norm, c.want)
		}
		if got := w.Header().Get("Retry-After"); got != c.retryAfter {
			t.Errorf("%s: Retry-After %q, want %q", c.name, got, c.retryAfter)
		}
		if got := w.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s: Cache-Control %q, want no-store", c.name, got)
		}
	}
}

func TestStatusOfEveryKind(t *testing.T) {
	for k, want := range map[problem.Kind]int{
		problem.KindInvalid: 422, problem.KindNotFound: 404, problem.KindConflict: 409, problem.KindForbidden: 403,
		problem.KindUnauthenticated: 401, problem.KindPaymentRequired: 402, problem.KindRateLimited: 429,
		problem.KindUnavailable: 503, "unheard_of": 500,
	} {
		if got := httpjson.Status(k); got != want {
			t.Errorf("Status(%s) = %d, want %d", k, got, want)
		}
	}
}

func TestHandlerGivesEveryRequestAnID(t *testing.T) {
	h := httpjson.Handler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpjson.Fail(w, r, slog.New(slog.DiscardHandler), errGone)
	}), httpjson.Options{TypesURL: "https://docs.example.com/problems/"})
	for _, c := range []struct {
		header string
		same   bool
	}{
		{"req-7", true},
		{"", false},
		{"not safe to log\n", false},
	} {
		r := httptest.NewRequest(http.MethodGet, "/orders/7", nil)
		if c.header != "" {
			r.Header.Set("X-Request-ID", c.header)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		id := w.Header().Get("X-Request-ID")
		p := decodeProblem(t, w)
		if id == "" || p.RequestID != id || (id == c.header) != c.same {
			t.Errorf("X-Request-ID %q: answered %q, problem's %q", c.header, id, p.RequestID)
		}
		if p.Type != "https://docs.example.com/problems/order_not_found" {
			t.Errorf("type = %q", p.Type)
		}
	}
}

func TestRoutes(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /orders/{id}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("DELETE /orders/{id}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	mux.HandleFunc("GET /dir/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	h := httpjson.Routes(mux)
	for _, c := range []struct {
		method, path string
		status       int
		code         problem.Code
		allow        string
	}{
		{http.MethodGet, "/orders/7", 204, "", ""},
		{http.MethodGet, "/nothing", 404, problem.CodeRouteNotFound, ""},
		{http.MethodPost, "/orders/7", 405, problem.CodeMethodNotAllowed, "DELETE, GET, HEAD"},
		{http.MethodGet, "/dir", 307, "", ""},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(c.method, c.path, nil))
		if w.Code != c.status {
			t.Errorf("%s %s = %d, want %d", c.method, c.path, w.Code, c.status)
			continue
		}
		if c.code == "" {
			continue
		}
		if p := decodeProblem(t, w); p.Code != c.code {
			t.Errorf("%s %s: code %s, want %s", c.method, c.path, p.Code, c.code)
		}
		if got := w.Header().Get("Allow"); got != c.allow {
			t.Errorf("%s %s: Allow %q, want %q", c.method, c.path, got, c.allow)
		}
	}
}

func TestParseTypesURL(t *testing.T) {
	for s, ok := range map[string]bool{
		"": true, "https://docs.example.com/problems/": true, "https://example.com/errors#": true,
		"https://docs.example.com/problems": false, "/problems/": false, "ftp://example.com/": false, "https:///x/": false,
	} {
		if _, err := httpjson.ParseTypesURL(s); (err == nil) != ok {
			t.Errorf("ParseTypesURL(%q): %v", s, err)
		}
	}
}

func TestProblemRoundTrip(t *testing.T) {
	in := httpjson.Problem{Type: "about:blank", Title: "Too Many Requests", Status: 429, Code: "too_many_orders",
		Members: map[string]json.RawMessage{"limit": json.RawMessage("3"), "code": json.RawMessage(`"overridden"`)}}
	body, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var out httpjson.Problem
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	if out.Code != "too_many_orders" || string(out.Members["limit"]) != "3" || len(out.Members) != 1 {
		t.Errorf("%s read back as %+v", body, out)
	}
}

func TestWriteAnswers500WhenTheValueDoesNotEncode(t *testing.T) {
	w := httptest.NewRecorder()
	httpjson.Write(w, httptest.NewRequest(http.MethodGet, "/", nil), http.StatusOK, map[string]float64{"x": math.NaN()})
	if w.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", w.Code)
	}
	if p := decodeProblem(t, w); p.Code != problem.CodeInternal {
		t.Errorf("problem = %+v", p)
	}
}

func TestWriteSendsJSON(t *testing.T) {
	w := httptest.NewRecorder()
	httpjson.Write(w, httptest.NewRequest(http.MethodGet, "/", nil), http.StatusCreated, map[string]int{"id": 7})
	if w.Code != http.StatusCreated || w.Header().Get("Content-Type") != "application/json" || w.Body.String() != "{\"id\":7}\n" {
		t.Errorf("got %d %q %q", w.Code, w.Header().Get("Content-Type"), w.Body.String())
	}
}

func decodeProblem(t *testing.T, w *httptest.ResponseRecorder) httpjson.Problem {
	t.Helper()
	if ct := w.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Errorf("Content-Type = %q, want a problem", ct)
	}
	var p httpjson.Problem
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
		t.Fatalf("%v: %s", err, w.Body.Bytes())
	}
	return p
}

// TestClientAddr: the peer's address, unless the peer is a trusted proxy:
// then the nearest X-Forwarded-For hop from the right that is not one, so
// a client's own X-Forwarded-For passes for no one.
func TestClientAddr(t *testing.T) {
	trusted, err := httpjson.ParseTrustedProxies("10.0.0.0/8, fd00::/8, 192.0.2.7")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, peer string
		forwarded  []string
		proxies    []netip.Prefix
		want       string
	}{
		{"no proxy trusted", "203.0.113.5:4000", []string{"6.6.6.6"}, nil, "203.0.113.5"},
		{"a peer that is no proxy", "203.0.113.5:4000", []string{"6.6.6.6"}, trusted, "203.0.113.5"},
		{"behind a proxy", "10.0.0.2:4000", []string{"198.51.100.9"}, trusted, "198.51.100.9"},
		{"a client's own hop, left of the proxy's", "10.0.0.2:4000", []string{"6.6.6.6, 198.51.100.9"}, trusted, "198.51.100.9"},
		{"two proxies", "10.0.0.2:4000", []string{"198.51.100.9, 192.0.2.7"}, trusted, "198.51.100.9"},
		{"headers in order", "10.0.0.2:4000", []string{"6.6.6.6", "198.51.100.9, 10.1.1.1"}, trusted, "198.51.100.9"},
		{"a hop that does not parse", "10.0.0.2:4000", []string{"198.51.100.9, garbage"}, trusted, "10.0.0.2"},
		{"every hop a proxy", "10.0.0.2:4000", []string{"10.3.3.3"}, trusted, "10.3.3.3"},
		{"no X-Forwarded-For", "10.0.0.2:4000", nil, trusted, "10.0.0.2"},
		{"IPv6 behind a proxy", "[fd00::1]:4000", []string{"2001:db8::5"}, trusted, "2001:db8::5"},
		{"IPv4 mapped in IPv6", "[::ffff:10.0.0.2]:4000", []string{"198.51.100.9"}, trusted, "198.51.100.9"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var got netip.Addr
			h := httpjson.Handler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = httpjson.ClientAddr(r) }),
				httpjson.Options{TrustedProxies: c.proxies})
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
			r.RemoteAddr = c.peer
			for _, v := range c.forwarded {
				r.Header.Add("X-Forwarded-For", v)
			}
			h.ServeHTTP(httptest.NewRecorder(), r)
			if got.String() != c.want {
				t.Errorf("ClientAddr = %s, want %s", got, c.want)
			}
		})
	}
	for _, bad := range []string{"10.0.0.0/33", "a proxy", "10.0.0.1:80"} {
		if _, err := httpjson.ParseTrustedProxies(bad); err == nil {
			t.Errorf("ParseTrustedProxies(%q) accepted", bad)
		}
	}
	if got, err := httpjson.ParseTrustedProxies(""); err != nil || len(got) != 0 {
		t.Errorf("ParseTrustedProxies(\"\") = %v, %v", got, err)
	}
}

func TestBodyReader(t *testing.T) {
	part := strings.Repeat("p", 100)
	for _, c := range []struct {
		name, contentType string
		body              io.Reader
		declared          int64 // Content-Length when not 100; -1 for none
		status            int
		code              problem.Code
	}{
		{name: "a part", contentType: "application/octet-stream", body: strings.NewReader(part), status: 200},
		{name: "a chunked part", contentType: "application/octet-stream", body: strings.NewReader(part), declared: -1, status: 200},
		{name: "another type", contentType: "image/png", body: strings.NewReader(part), status: 415, code: problem.CodeUnsupportedMediaType},
		{name: "declared over the limit", contentType: "application/octet-stream", body: strings.NewReader(part), declared: 101, status: 413, code: problem.CodeBodyTooLarge},
		{name: "chunked over the limit", contentType: "application/octet-stream", body: strings.NewReader(part + "!"), declared: -1, status: 413, code: problem.CodeBodyTooLarge},
		{name: "broken off", contentType: "application/octet-stream", body: io.MultiReader(strings.NewReader(part[:40]), iotest.ErrReader(io.ErrUnexpectedEOF)), status: 400, code: problem.CodeMalformedBody},
		{name: "chunked, broken off", contentType: "application/octet-stream", body: io.MultiReader(strings.NewReader(part[:40]), iotest.ErrReader(io.ErrUnexpectedEOF)), declared: -1, status: 400, code: problem.CodeMalformedBody},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPut, "/uploads/u/parts/1", c.body)
			r.ContentLength = 100
			if c.declared != 0 {
				r.ContentLength = c.declared
			}
			r.Header.Set("Content-Type", c.contentType)
			w := httptest.NewRecorder()
			body, size, err := httpjson.BodyReader(w, r, 100, "application/octet-stream")
			if err == nil {
				var got strings.Builder
				_, err = io.Copy(&got, body)
				if err != nil {
					err = fmt.Errorf("store the part: %w", err) // as the storage call that read it wraps it
				} else if got.String() != part || size != 100 {
					t.Errorf("read %d bytes of size %d, want the part's 100", got.Len(), size)
				}
			}
			if err != nil {
				httpjson.Fail(w, r, slog.New(slog.DiscardHandler), err)
			}
			if w.Code != c.status {
				t.Fatalf("%d, want %d: %s", w.Code, c.status, w.Body)
			}
			if c.code != "" {
				if p := decodeProblem(t, w); p.Code != c.code {
					t.Errorf("code %s, want %s", p.Code, c.code)
				}
			}
			if tooLarge := errors.Is(err, httpjson.ErrBodyTooLarge); tooLarge != (c.status == 413) {
				t.Errorf("errors.Is(%v, ErrBodyTooLarge) = %v", err, tooLarge)
			}
		})
	}
}

// TestBodyTooLarge: every refusal of a body over its route's limit is
// ErrBodyTooLarge, so a route can answer it its own way.
func TestBodyTooLarge(t *testing.T) {
	big := strings.Repeat("x", 2<<20)
	r := httptest.NewRequest(http.MethodPost, "/orders", strings.NewReader(`{"name":"`+big+`"}`))
	r.Header.Set("Content-Type", "application/json")
	var v struct {
		Name string `json:"name"`
	}
	if err := httpjson.Decode(httptest.NewRecorder(), r, &v); !errors.Is(err, httpjson.ErrBodyTooLarge) {
		t.Errorf("Decode of 2 MiB: %v, want ErrBodyTooLarge", err)
	}
	r = httptest.NewRequest(http.MethodPut, "/me/photo", strings.NewReader(big))
	r.ContentLength = -1
	if _, err := httpjson.ReadBody(httptest.NewRecorder(), r, 100); !errors.Is(err, httpjson.ErrBodyTooLarge) {
		t.Errorf("ReadBody over its limit: %v, want ErrBodyTooLarge", err)
	}
	r = httptest.NewRequest(http.MethodPut, "/me/photo", strings.NewReader("small"))
	if _, err := httpjson.ReadBody(httptest.NewRecorder(), r, 100); err != nil || errors.Is(err, httpjson.ErrBodyTooLarge) {
		t.Errorf("ReadBody within its limit: %v", err)
	}
	if errors.Is(errors.New("other"), httpjson.ErrBodyTooLarge) {
		t.Error("another error is ErrBodyTooLarge")
	}
}

// TestDecodeOptional: no body leaves the value as it is; a body is decoded
// and checked as Decode does.
func TestDecodeOptional(t *testing.T) {
	type input struct {
		Hours int `json:"hours"`
	}
	for _, c := range []struct {
		name, contentType, body string
		came                    bool
		hours, status           int
	}{
		{name: "no body", hours: 24, status: 200},
		{name: "a body", contentType: "application/json", body: `{"hours":2}`, came: true, hours: 2, status: 200},
		{name: "an empty body of JSON's type", contentType: "application/json", came: true, hours: 24, status: 400},
		{name: "a body of no type", body: `{"hours":2}`, came: true, hours: 24, status: 415},
		{name: "an unknown field", contentType: "application/json", body: `{"days":2}`, came: true, hours: 24, status: 422},
	} {
		t.Run(c.name, func(t *testing.T) {
			v := input{Hours: 24} // the default
			r := httptest.NewRequest(http.MethodPost, "/shares", strings.NewReader(c.body))
			if c.contentType != "" {
				r.Header.Set("Content-Type", c.contentType)
			}
			w := httptest.NewRecorder()
			came, err := httpjson.DecodeOptional(w, r, &v)
			if err != nil {
				httpjson.Fail(w, r, slog.New(slog.DiscardHandler), err)
			}
			if came != c.came || w.Code != c.status || (err == nil && v.Hours != c.hours) {
				t.Errorf("came %v, %d, hours %d; want %v, %d, %d: %s", came, w.Code, v.Hours, c.came, c.status, c.hours, w.Body)
			}
		})
	}
}
