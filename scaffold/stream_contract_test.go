package main

import (
	"os"
	"strings"
	"testing"
)

// TestStreamBetweenModules: a route of one module hands a request's body to
// another through its contract as it comes, and answers with what the other
// returns, neither held whole; the architecture test passes.
func TestStreamBetweenModules(t *testing.T) {
	p := newProject(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, src string) {
		t.Helper()
		must(os.WriteFile(name, []byte(strings.ReplaceAll(src, "IMP", p.modPath)), 0o644))
	}
	must(p.newModule("files"))
	must(p.newModule("media"))
	must(p.addDep("media", "files"))
	must(p.addAdapter("media", "httpapi"))

	write(p.moduleFile("files", "files.go"), `// Package files is the files module's contract.
package files

import (
	"context"
	"io"
)

// Service is what the files module offers.
type Service interface {
	// Put keeps body, of size bytes, as name.
	Put(ctx context.Context, name string, body io.Reader, size int64) error
	// Open returns what name holds; the caller closes it.
	Open(ctx context.Context, name string) (io.ReadCloser, error)
}
`)
	write(p.moduleFile("files", "internal", "app", "files.go"), `package app

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
)

// Put reads body a little at a time.
func (s *Service) Put(_ context.Context, name string, body io.Reader, size int64) error {
	var n int64
	for buf := make([]byte, 4); ; {
		m, err := body.Read(buf)
		if n += int64(m); err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("keep %s: %w", name, err)
		}
	}
	if n != size {
		return fmt.Errorf("keep %s: %d bytes of %d", name, n, size)
	}
	return nil
}

// Open returns name's content.
func (s *Service) Open(_ context.Context, name string) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewBufferString(strings.Repeat(name, 3))), nil
}
`)
	write(p.moduleFile("media", "media.go"), `// Package media is the media module's contract.
package media

import (
	"context"
	"io"
)

// Service is what the media module offers.
type Service interface {
	// Upload keeps a recording, of size bytes, as it comes.
	Upload(ctx context.Context, id string, body io.Reader, size int64) error
	// Download returns a recording; the caller closes it.
	Download(ctx context.Context, id string) (io.ReadCloser, error)
}
`)
	ports := p.moduleFile("media", "internal", "app", "ports.go")
	src, err := os.ReadFile(ports)
	must(err)
	write(ports, strings.Replace(strings.Replace(string(src), "	// Add the methods the Service needs.\n", `	Put(ctx context.Context, name string, body io.Reader, size int64) error
	Open(ctx context.Context, name string) (io.ReadCloser, error)
`, 1), "package app\n", "package app\n\nimport (\n\t\"context\"\n\t\"io\"\n)\n", 1))
	write(p.moduleFile("media", "internal", "app", "media.go"), `package app

import (
	"context"
	"io"
)

// Upload hands the recording to the files module.
func (s *Service) Upload(ctx context.Context, id string, body io.Reader, size int64) error {
	return s.ports.Files.Put(ctx, "recordings/"+id, body, size)
}

// Download returns the recording the files module keeps.
func (s *Service) Download(ctx context.Context, id string) (io.ReadCloser, error) {
	return s.ports.Files.Open(ctx, id)
}
`)
	write(p.moduleFile("media", "internal", "adapter", "filesclient", "files.go"), `package filesclient

import (
	"context"
	"io"
)

// Put calls the files module.
func (c *Client) Put(ctx context.Context, name string, body io.Reader, size int64) error {
	return c.svc.Put(ctx, name, body, size)
}

// Open calls the files module.
func (c *Client) Open(ctx context.Context, name string) (io.ReadCloser, error) {
	return c.svc.Open(ctx, name)
}
`)
	api := p.moduleFile("media", "internal", "adapter", "httpapi", "httpapi.go")
	src, err = os.ReadFile(api)
	must(err)
	write(api, strings.Replace(string(src), `	// mux.HandleFunc("GET /media/{id}", h.get)`, `	mux.HandleFunc("PUT /media/{id}", h.put)
	mux.HandleFunc("GET /media/{id}", h.get)`, 1))
	write(p.moduleFile("media", "internal", "adapter", "httpapi", "media.go"), `package httpapi

import (
	"io"
	"net/http"

	"IMP/internal/platform/httpjson"
)

func (h *Handler) put(w http.ResponseWriter, r *http.Request) {
	body, size, err := httpjson.BodyReader(w, r, 1<<20)
	if err == nil {
		err = h.svc.Upload(r.Context(), r.PathValue("id"), body, size)
	}
	if err != nil {
		httpjson.Fail(w, r, h.logger, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	body, err := h.svc.Download(r.Context(), r.PathValue("id"))
	if err != nil {
		httpjson.Fail(w, r, h.logger, err)
		return
	}
	defer body.Close()
	if _, err := io.Copy(w, body); err != nil {
		h.logger.WarnContext(r.Context(), "send the recording", "error", err)
	}
}
`)
	write(p.file("internal", "root", "media_test.go"), `package root_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"IMP/internal/root"
)

func TestMedia(t *testing.T) {
	h, closeAll, err := root.NewHandler(t.Context(), root.ConfigForTest(t), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeAll)
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	for body, want := range map[string]int{"0123456789": http.StatusNoContent, strings.Repeat("x", 1<<20+1): http.StatusRequestEntityTooLarge} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, srv.URL+"/media/a", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("PUT of %d bytes: %d, want %d", len(body), resp.StatusCode, want)
		}
	}
	resp, err := http.Get(srv.URL + "/media/abc")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if b, err := io.ReadAll(resp.Body); err != nil || string(b) != "abcabcabc" {
		t.Errorf("GET = %q, %v", b, err)
	}
}
`)
	must(p.sync())
	goCmd(t, p.root, "vet", "./...")
	goCmd(t, p.root, "test", "-count=1", "./internal/root")
	checkRules(t, p.root)
}
