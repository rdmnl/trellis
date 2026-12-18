package storage_test

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/storage"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/storage/storagetest"
)

// TestUploads: an upload in parts is completed from the parts it lists,
// and completing again finds the object; parts that do not match are
// refused, and an aborted upload is gone for every call.
func TestUploads(t *testing.T) {
	b := storagetest.New(t, "files", nil)
	ctx := inTenant(t)
	first, last := pattern(storage.MinPartSize), pattern(1234)

	id, err := b.StartUpload(ctx, "m1/rec.mp4", "video/mp4")
	if err != nil {
		t.Fatal(err)
	}
	one, err := b.UploadPart(ctx, "m1/rec.mp4", id, 1, onlyReader{bytes.NewReader(first)}, int64(len(first)))
	if err != nil {
		t.Fatal(err)
	}
	two, err := b.UploadPart(ctx, "m1/rec.mp4", id, 2, bytes.NewReader(last), int64(len(last)))
	if err != nil {
		t.Fatal(err)
	}
	for name, parts := range map[string][]storage.Part{
		"out of order":   {two, one},
		"another ETag":   {{N: 1, ETag: `"nope"`}, two},
		"a missing part": {one, {N: 3, ETag: two.ETag}},
	} {
		if _, err := b.CompleteUpload(ctx, "m1/rec.mp4", id, parts); !errors.Is(err, storage.ErrInvalidParts) {
			t.Errorf("parts %s: %v, want ErrInvalidParts", name, err)
		}
	}
	listed, err := b.ListParts(ctx, "m1/rec.mp4", id)
	if err != nil || len(listed) != 2 || listed[0] != one || listed[1].N != 2 || listed[1].Size != int64(len(last)) || listed[1].ETag != two.ETag {
		t.Fatalf("ListParts = %+v, %v", listed, err)
	}
	info, err := b.CompleteUpload(ctx, "m1/rec.mp4", id, listed)
	if err != nil || info.Size != int64(len(first)+len(last)) || info.ContentType != "video/mp4" {
		t.Fatalf("CompleteUpload = %+v, %v", info, err)
	}
	if again, err := b.CompleteUpload(ctx, "m1/rec.mp4", id, listed); err != nil || again.Size != info.Size {
		t.Errorf("completing again: %+v, %v", again, err)
	}

	id, err = b.StartUpload(ctx, "m1/other.mp4", "")
	if err != nil {
		t.Fatal(err)
	}
	p, err := b.UploadPart(ctx, "m1/other.mp4", id, 1, bytes.NewReader(last), int64(len(last)))
	if err != nil {
		t.Fatal(err)
	}
	if err := b.AbortUpload(ctx, "m1/other.mp4", id); err != nil {
		t.Fatal(err)
	}
	if err := b.AbortUpload(ctx, "m1/other.mp4", id); err != nil {
		t.Errorf("aborting again: %v", err)
	}
	if _, err := b.ListParts(ctx, "m1/other.mp4", id); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("ListParts after the abort: %v, want ErrNotFound", err)
	}
	if _, err := b.UploadPart(ctx, "m1/other.mp4", id, 2, bytes.NewReader(last), int64(len(last))); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("a part after the abort: %v, want ErrNotFound", err)
	}
	if _, err := b.CompleteUpload(ctx, "m1/other.mp4", id, []storage.Part{p}); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("completing an aborted upload: %v, want ErrNotFound", err)
	}
	if _, err := b.UploadPart(ctx, "m1/other.mp4", id, 0, bytes.NewReader(last), int64(len(last))); !errors.Is(err, storage.ErrLimit) {
		t.Errorf("part 0: %v, want ErrLimit", err)
	}
}

// TestUploadThroughLinks: a client sends the parts through links, with no
// credentials but theirs; the service lists and completes them.
func TestUploadThroughLinks(t *testing.T) {
	b := storagetest.New(t, "files", nil)
	ctx := inTenant(t)
	id, err := b.StartUpload(ctx, "rec.mp4", "video/mp4")
	if err != nil {
		t.Fatal(err)
	}
	parts := [][]byte{pattern(storage.MinPartSize), []byte("the end")}
	for i, data := range parts {
		link, err := b.PresignPart(ctx, "rec.mp4", id, int32(i+1), int64(len(data)), time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		resp, _ := send(t, link, data, "")
		if resp.StatusCode != http.StatusOK || resp.Header.Get("ETag") == "" {
			t.Fatalf("PUT part %d through its link: %d, ETag %q", i+1, resp.StatusCode, resp.Header.Get("ETag"))
		}
	}
	listed, err := b.ListParts(ctx, "rec.mp4", id)
	if err != nil || len(listed) != 2 {
		t.Fatalf("ListParts = %+v, %v", listed, err)
	}
	if _, err := b.CompleteUpload(ctx, "rec.mp4", id, listed); err != nil {
		t.Fatal(err)
	}
	r, err := b.GetRange(ctx, "rec.mp4", "bytes=-7")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	got, err := io.ReadAll(r.Body)
	if err != nil || string(got) != "the end" || r.Size != int64(storage.MinPartSize+7) {
		t.Errorf("the object's last 7 bytes: %q, size %d (%v)", got, r.Size, err)
	}
}

// pattern returns n bytes of a repeating pattern.
func pattern(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i % 251)
	}
	return b
}
