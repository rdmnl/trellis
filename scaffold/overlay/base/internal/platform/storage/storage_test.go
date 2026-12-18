package storage_test

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/httpjson"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/storage"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/storage/storagetest"
)

func put(t *testing.T, b *storage.Bucket, ctx contextT, name, content string) {
	t.Helper()
	if err := b.Put(ctx, name, strings.NewReader(content), int64(len(content)), "text/plain"); err != nil {
		t.Fatal(err)
	}
}

func get(t *testing.T, b *storage.Bucket, ctx contextT, name string) string {
	t.Helper()
	r, err := b.Get(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	data, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	if r.Size != int64(len(data)) || r.Length != r.Size || r.ContentRange != "" || r.ContentType != "text/plain" || r.Name != name {
		t.Errorf("Get %s: %+v", name, r)
	}
	return string(data)
}

func TestObjects(t *testing.T) {
	b := storagetest.New(t, "docs", nil)
	ctx := inTenant(t)
	put(t, b, ctx, "a/one.txt", "first")
	put(t, b, ctx, "a/two.txt", "second")
	put(t, b, ctx, "b.txt", "third")
	if got := get(t, b, ctx, "a/one.txt"); got != "first" {
		t.Errorf("Get = %q", got)
	}
	if info, err := b.Stat(ctx, "b.txt"); err != nil || info.Size != 5 {
		t.Errorf("Stat = %+v, %v", info, err)
	}
	var names []string
	for info, err := range b.List(ctx, "a/") {
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, info.Name)
	}
	if !slices.Equal(names, []string{"a/one.txt", "a/two.txt"}) {
		t.Errorf("List(a/) = %q", names)
	}
	if err := b.Delete(ctx, "b.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Stat(ctx, "b.txt"); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("Stat of a deleted object = %v, want ErrNotFound", err)
	}
	if _, err := b.Get(ctx, "never.txt"); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("Get of no object = %v, want ErrNotFound", err)
	}
	if err := b.Delete(ctx, "never.txt"); err != nil {
		t.Errorf("Delete of no object = %v", err)
	}
	for _, name := range []string{"", "/abs", "a//b", "../x", "a/./b", "a/..", "dir/", "tab\tname"} {
		if err := b.Put(ctx, name, strings.NewReader(""), 0, ""); !errors.Is(err, storage.ErrName) {
			t.Errorf("Put(%q) = %v, want ErrName", name, err)
		}
	}
}

// TestCreateAndRanges: Create streams a body of its size, only where
// nothing is stored; reads find it whole or by one range, and say so when
// they find nothing or start past the end.
func TestCreateAndRanges(t *testing.T) {
	b := storagetest.New(t, "files", nil)
	ctx := inTenant(t)
	if err := b.Create(ctx, "a.txt", onlyReader{strings.NewReader("hello")}, 5, "text/plain"); err != nil {
		t.Fatal(err)
	}
	r, err := b.GetRange(ctx, "a.txt", "bytes=1-2")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r.Body)
	_ = r.Body.Close()
	if err != nil || string(got) != "el" || r.Size != 5 || r.Length != 2 || r.ContentRange != "bytes 1-2/5" || r.ContentType != "text/plain" || r.ETag == "" {
		t.Errorf("a ranged read: %q size %d, length %d, range %q, %+v (%v)", got, r.Size, r.Length, r.ContentRange, r.Info, err)
	}
	// Several ranges read the whole object, as AWS answers them, on any store.
	r, err = b.GetRange(ctx, "a.txt", "bytes=0-1,3-4")
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Body.Close()
	if r.Length != 5 || r.ContentRange != "" {
		t.Errorf("several ranges: length %d, range %q; want the whole object", r.Length, r.ContentRange)
	}
	if _, err := b.GetRange(ctx, "a.txt", "bytes=5-"); !errors.Is(err, storage.ErrRange) {
		t.Errorf("a range from the end: %v, want ErrRange", err)
	}
	if _, err := b.GetRange(ctx, "none.txt", ""); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("a read of nothing: %v, want ErrNotFound", err)
	}
	// A streamed body is not retried, so its failure is the store's own.
	err = b.Put(ctx, "short.txt", strings.NewReader("abc"), 10, "")
	if err == nil || strings.Contains(err.Error(), "rewind") {
		t.Errorf("a body shorter than its size: %v", err)
	}
	if err := b.Put(ctx, "big", strings.NewReader(""), storage.MaxObjectSize+1, ""); !errors.Is(err, storage.ErrLimit) {
		t.Errorf("more than one request holds: %v, want ErrLimit", err)
	}
	// Last, as a store that ignores If-None-Match (Garage) overwrites.
	if err := b.Create(ctx, "a.txt", strings.NewReader("bye"), 3, ""); err != nil && !errors.Is(err, storage.ErrExists) {
		t.Errorf("a second Create: %v, want ErrExists (or nil, from a store that does not check)", err)
	}
}

// TestDeletePrefix: DeletePrefix removes what is under the prefix, and
// nothing beside it; an empty prefix, which would take everything, or one
// without its slash, is refused.
func TestDeletePrefix(t *testing.T) {
	b := storagetest.New(t, "files", nil)
	ctx := inTenant(t)
	for _, p := range []string{"m1/a", "m1/b", "m1/sub/c", "m10/a", "other"} {
		put(t, b, ctx, p, p)
	}
	if n, err := b.DeletePrefix(ctx, "m1/"); err != nil || n != 3 {
		t.Errorf("DeletePrefix = %d, %v; want 3", n, err)
	}
	if n, err := b.DeletePrefix(ctx, "m1/"); err != nil || n != 0 {
		t.Errorf("again = %d, %v; want 0", n, err)
	}
	if _, err := b.Stat(ctx, "m10/a"); err != nil {
		t.Errorf("m10/a went with m1/: %v", err)
	}
	for _, bad := range []string{"m1", "", "/", "a/../"} {
		if _, err := b.DeletePrefix(ctx, bad); !errors.Is(err, storage.ErrName) {
			t.Errorf("prefix %q: %v, want ErrName", bad, err)
		}
	}
}

// TestDeletePrefixAbortsUploads: a prefix's delete aborts the uploads in
// parts open under it, and only those.
func TestDeletePrefixAbortsUploads(t *testing.T) {
	b := storagetest.New(t, "files", nil)
	ctx := inTenant(t)
	start := func(name string) string {
		id, err := b.StartUpload(ctx, name, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := b.UploadPart(ctx, name, id, 1, strings.NewReader("part"), 4); err != nil {
			t.Fatal(err)
		}
		return id
	}
	one, two := start("m1/rec.mp4"), start("m10/rec.mp4")
	if n, err := b.OpenUploads(ctx, ""); err != nil || n != 2 {
		t.Errorf("OpenUploads = %d, %v; want 2", n, err)
	}
	if n, err := b.DeletePrefix(ctx, "m1/"); err != nil || n != 0 {
		t.Errorf("DeletePrefix = %d, %v; want 0 objects", n, err)
	}
	if _, err := b.ListParts(ctx, "m1/rec.mp4", one); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("the upload under m1/ after its delete: %v, want ErrNotFound", err)
	}
	if _, err := b.ListParts(ctx, "m10/rec.mp4", two); err != nil {
		t.Errorf("the upload under m10/ went with m1/: %v", err)
	}
	if n, err := b.OpenUploads(ctx, "m10/"); err != nil || n != 1 {
		t.Errorf("OpenUploads(m10/) = %d, %v; want 1", n, err)
	}
}

// TestDeleteManyObjects: a delete goes past S3's 1,000 keys a page and a
// batch.
func TestDeleteManyObjects(t *testing.T) {
	b := storagetest.New(t, "files", nil)
	ctx := inTenant(t)
	const n = 1005
	var wg sync.WaitGroup
	errs := make(chan error, n)
	sem := make(chan struct{}, 16)
	for i := range n {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			errs <- b.Put(ctx, fmt.Sprintf("m/%04d", i), strings.NewReader("x"), 1, "")
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got, err := b.DeletePrefix(ctx, "m/"); err != nil || got != n {
		t.Errorf("DeletePrefix = %d, %v; want %d", got, err, n)
	}
}

// TestPurgeAbortsUploads: storagetest's clean-up, Purge, leaves no upload
// in parts behind.
func TestPurgeAbortsUploads(t *testing.T) {
	c, err := storage.Open(t.Context(), storagetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	b := c.Module("files", nil)
	ctx := inTenant(t)
	if _, err := b.StartUpload(ctx, "a.bin", ""); err != nil {
		t.Fatal(err)
	}
	put(t, b, ctx, "b.txt", "x")
	if n, err := c.Purge(t.Context()); err != nil || n != 1 {
		t.Errorf("Purge = %d, %v; want 1 object", n, err)
	}
	if n, err := b.OpenUploads(ctx, ""); err != nil || n != 0 {
		t.Errorf("uploads open after Purge: %d, %v", n, err)
	}
}

// TestAWrongBucketFails: a missing bucket is never taken for a missing
// object: a delete in the wrong bucket fails rather than report one it
// never made.
func TestAWrongBucketFails(t *testing.T) {
	u, err := url.Parse(storagetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/no-such-bucket-storagetest"
	c, err := storage.Open(t.Context(), u.String())
	if err != nil {
		t.Fatal(err)
	}
	b := c.Module("files", nil)
	ctx := inTenant(t)
	if _, err := b.Get(ctx, "a"); err == nil || errors.Is(err, storage.ErrNotFound) {
		t.Errorf("Get in a missing bucket: %v, want an error that is not ErrNotFound", err)
	}
	if err := b.AbortUpload(ctx, "a", "u"); err == nil {
		t.Error("AbortUpload in a missing bucket succeeded")
	}
	if _, err := b.DeletePrefix(ctx, "a/"); err == nil {
		t.Error("DeletePrefix in a missing bucket succeeded")
	}
}

// onlyReader hides a reader's other methods, so the SDK cannot seek it: the
// body is streamed as one from a browser would be.
type onlyReader struct{ r io.Reader }

func (o onlyReader) Read(p []byte) (int, error) { return o.r.Read(p) }

// TestPresign: a link presigned for an object reads it, whole or by a
// range, under a download name when asked; a PUT link stores exactly its
// size, only where nothing is unless it may replace; each with no
// credentials but the link's.
func TestPresign(t *testing.T) {
	b := storagetest.New(t, "docs", nil)
	ctx := inTenant(t)
	put(t, b, ctx, "report.txt", "numbers")
	link, err := b.PresignGet(ctx, "report.txt", time.Minute, storage.GetOptions{DownloadName: "Q4 report.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(link.String(), "Signature") || link.Method != http.MethodGet {
		t.Errorf("a link printed shows its signature: %s", link)
	}
	resp, body := send(t, link, nil, "")
	if resp.StatusCode != http.StatusOK || body != "numbers" || !strings.Contains(resp.Header.Get("Content-Disposition"), `filename="Q4 report.txt"`) {
		t.Errorf("GET a presigned link: %d %q, Content-Disposition %q", resp.StatusCode, body, resp.Header.Get("Content-Disposition"))
	}
	link, err = b.PresignGet(ctx, "report.txt", time.Minute, storage.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	resp, body = send(t, link, nil, "bytes=2-4")
	if resp.StatusCode != http.StatusPartialContent || body != "mbe" || resp.Header.Get("Content-Range") != "bytes 2-4/7" {
		t.Errorf("a ranged GET of a link: %d %q, Content-Range %q", resp.StatusCode, body, resp.Header.Get("Content-Range"))
	}

	upload, err := b.PresignPut(ctx, "upload.txt", 8, time.Minute, storage.PutOptions{ContentType: "text/plain"})
	if err != nil {
		t.Fatal(err)
	}
	if upload.Header.Get("Content-Length") != "8" || upload.Header.Get("If-None-Match") != "*" {
		t.Errorf("a PUT link must sign its size, and store only where nothing is: %v", upload.Header)
	}
	if resp, _ := send(t, upload, []byte("uploaded and more"), ""); resp.StatusCode < 400 {
		t.Errorf("PUT of more than the link's size: %d", resp.StatusCode)
	}
	if resp, _ := send(t, upload, []byte("uploaded"), ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT to a presigned link: %d", resp.StatusCode)
	}
	if got := get(t, b, ctx, "upload.txt"); got != "uploaded" {
		t.Errorf("the upload stored %q", got)
	}
	replace, err := b.PresignPut(ctx, "upload.txt", 3, time.Minute, storage.PutOptions{ContentType: "text/plain", Replace: true})
	if err != nil {
		t.Fatal(err)
	}
	if replace.Header.Get("If-None-Match") != "" {
		t.Errorf("a link that may replace is conditional: %v", replace.Header)
	}
	if resp, _ := send(t, replace, []byte("new"), ""); resp.StatusCode != http.StatusOK {
		t.Fatalf("PUT to a replacing link: %d", resp.StatusCode)
	}
	if got := get(t, b, ctx, "upload.txt"); got != "new" {
		t.Errorf("the replacing upload stored %q", got)
	}
}

// send makes link's request with body (none for nil) and, when set, a
// Range header, and returns the answer and its body.
func send(t *testing.T, link storage.Link, body []byte, rng string) (*http.Response, string) {
	t.Helper()
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(t.Context(), link.Method, link.URL, r)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range link.Header {
		req.Header[k] = v
	}
	if body != nil {
		req.ContentLength = int64(len(body))
		req.Header.Del("Content-Length")
	}
	if rng != "" {
		req.Header.Set("Range", rng)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(resp.Body)
	if cerr := resp.Body.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(got)
}

// TestAudit: the test bucket is as a deployment's should be: not
// versioned, and with the rule dropping abandoned uploads, which
// storagetest's own store sets.
func TestAudit(t *testing.T) {
	c, err := storage.Open(t.Context(), storagetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	a, err := c.Audit(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if a.Versioned {
		t.Error("the test bucket is versioned")
	}
	if !a.DropsAbandonedUploads && os.Getenv("TEST_STORAGE_URL") == "" {
		t.Error("storagetest's store has no rule dropping abandoned uploads")
	}
	if b, err := c.Module("files", nil).Audit(t.Context()); err != nil || b != a {
		t.Errorf("a module's handle reads %+v (%v), the client %+v", b, err, a)
	}
}

func TestOpen(t *testing.T) {
	base := os.Getenv("TEST_STORAGE_URL")
	if base == "" {
		storagetest.URL(t) // fails, or skips, as storagetest does
		return
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	secret, _ := u.User.Password()
	t.Setenv("AWS_CONFIG_FILE", os.DevNull)
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", os.DevNull)
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_DEFAULT_REGION", "")
	with := func(change func(u *url.URL)) string {
		c := *u
		change(&c)
		return c.String()
	}
	for name, c := range map[string]string{
		"another scheme":       with(func(u *url.URL) { u.Scheme = "https" }),
		"no bucket":            with(func(u *url.URL) { u.Path = "/" }),
		"a key with no secret": with(func(u *url.URL) { u.User = url.User("key") }),
		"an unknown parameter": with(func(u *url.URL) { u.RawQuery += "&style=path" }),
		"no region":            with(func(u *url.URL) { u.RawQuery = "" }),
		"a public with a path": with(func(u *url.URL) { u.RawQuery += "&public=https%3A%2F%2Ffiles.example.com%2Fx" }),
	} {
		_, err := storage.Open(t.Context(), c)
		if err == nil {
			t.Errorf("%s: opened", name)
			continue
		}
		if secret != "" && strings.Contains(err.Error(), secret) {
			t.Errorf("%s: the error repeats the secret", name)
		}
	}

	// No key:secret: the provider's default credentials, here AWS_*.
	t.Setenv("AWS_ACCESS_KEY_ID", u.User.Username())
	t.Setenv("AWS_SECRET_ACCESS_KEY", secret)
	c, err := storage.Open(t.Context(), with(func(u *url.URL) { u.User = nil }))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Check(t.Context()); err != nil {
		t.Errorf("with the default credentials: %v", err)
	}
	t.Setenv("AWS_SECRET_ACCESS_KEY", "wrong")
	c, err = storage.Open(t.Context(), with(func(u *url.URL) { u.User = nil }))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Check(t.Context()); err == nil {
		t.Error("Check passed with a wrong secret")
	}
}

// TestABodyBrokenOffStoresNothing: a request body streamed to the store
// (httpjson.BodyReader) that ends before its declared length fails the
// store's call with a refusal Fail answers 400, through the store client's
// own wrapping, and nothing is stored.
func TestABodyBrokenOffStoresNothing(t *testing.T) {
	b := storagetest.New(t, "files", nil)
	ctx := inTenant(t)
	part := strings.Repeat("p", 100)
	r := httptest.NewRequest(http.MethodPut, "/parts/1", io.MultiReader(strings.NewReader(part[:40]), iotest.ErrReader(io.ErrUnexpectedEOF)))
	r.ContentLength = 100
	r.Header.Set("Content-Type", "application/octet-stream")
	w := httptest.NewRecorder()
	body, size, err := httpjson.BodyReader(w, r, 100, "application/octet-stream")
	if err != nil {
		t.Fatal(err)
	}
	err = b.Put(ctx, "part-1", body, size, "application/octet-stream")
	if err == nil {
		t.Fatal("Put of a body broken off succeeded")
	}
	httpjson.Fail(w, r, slog.New(slog.DiscardHandler), fmt.Errorf("store part 1: %w", err))
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "malformed_body") {
		t.Errorf("answered %d %s, want 400 malformed_body (the error: %v)", w.Code, w.Body, err)
	}
	if _, err := b.Stat(ctx, "part-1"); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("Stat after a broken-off Put: %v, want ErrNotFound", err)
	}
}
