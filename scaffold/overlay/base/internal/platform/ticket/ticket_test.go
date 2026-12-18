package ticket

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/tenant"
	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/kernel/tenant/tenanttest"
)

const (
	keyA = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=" // "0123456789abcdef0123456789abcdef"
	keyB = "ZmVkY2JhOTg3NjU0MzIxMGZlZGNiYTk4NzY1NDMyMTA"  // unpadded
)

func keys(t *testing.T, s string) *Keys {
	t.Helper()
	k, err := ParseKeys(s)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestSealOpen(t *testing.T) {
	ws := uuid.NewV7()
	inWS := tenanttest.With(t.Context(), ws)
	files := keys(t, keyA).For("files")

	tk, err := files.Seal(inWS, "download", []byte("reports/q3.pdf"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(tk, ws.String()) || len(tk) != (53+len("reports/q3.pdf"))*4/3+1 {
		t.Errorf("ticket %q (%d characters)", tk, len(tk))
	}
	// Opened in no tenant, or in another: the ticket's.
	for _, ctx := range []context.Context{t.Context(), tenanttest.With(t.Context(), uuid.NewV7())} {
		got, data, err := files.Open(ctx, "download", tk)
		if err != nil {
			t.Fatal(err)
		}
		if id, _ := tenant.From(got); id != ws || string(data) != "reports/q3.pdf" {
			t.Errorf("Open = %v, %q", id, data)
		}
	}
	again, err := files.Seal(inWS, "download", []byte("reports/q3.pdf"), time.Hour)
	if err != nil || again == tk {
		t.Errorf("a second Seal = %q, %v: want another ticket", again, err)
	}

	lasting, err := files.SealLasting(inWS, "metadata", nil)
	if err != nil {
		t.Fatal(err)
	}
	files.now = func() time.Time { return time.Now().AddDate(30, 0, 0) }
	if got, data, err := files.Open(t.Context(), "metadata", lasting); err != nil || len(data) != 0 {
		t.Errorf("a lasting ticket in 30 years: %v, %q", err, data)
	} else if id, _ := tenant.From(got); id != ws {
		t.Errorf("a lasting ticket's tenant %v", id)
	}
	if _, _, err := files.Open(t.Context(), "download", tk); !errors.Is(err, ErrExpired) {
		t.Errorf("an expired ticket: %v", err)
	}
}

func TestOpenRefuses(t *testing.T) {
	inWS := tenanttest.With(t.Context(), uuid.NewV7())
	k := keys(t, keyA)
	files := k.For("files")
	tk, err := files.Seal(inWS, "download", []byte("x"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(tk)
	flipped := append([]byte(nil), raw...)
	flipped[len(flipped)/2] ^= 1
	for name, c := range map[string]struct {
		tickets         *Tickets
		purpose, ticket string
	}{
		"another purpose":          {files, "upload", tk},
		"another module":           {k.For("billing"), "download", tk},
		"another key":              {keys(t, keyB).For("files"), "download", tk},
		"a changed character":      {files, "download", string(flipped)},
		"cut short":                {files, "download", tk[:len(tk)-4]},
		"empty":                    {files, "download", ""},
		"not base64":               {files, "download", "not a ticket!"},
		"too long":                 {files, "download", tk + strings.Repeat("A", MaxLen)},
		"no purpose":               {files, "", tk},
		"padded":                   {files, "download", tk + "="},
		"a token of another shape": {files, "download", "eyJhbGciOiJIUzI1NiJ9.e30.x"},
	} {
		ctx, data, err := c.tickets.Open(t.Context(), c.purpose, c.ticket)
		if !errors.Is(err, ErrInvalid) || data != nil {
			t.Errorf("%s: %q, %v; want ErrInvalid", name, data, err)
		}
		if _, ok := tenant.From(ctx); ok {
			t.Errorf("%s: a tenant set on a refused ticket", name)
		}
	}
}

func TestSealRefuses(t *testing.T) {
	files := keys(t, keyA).For("files")
	if _, err := files.Seal(t.Context(), "download", nil, time.Hour); !errors.Is(err, ErrNoTenant) {
		t.Errorf("Seal in no tenant: %v", err)
	}
	if _, err := files.SealLasting(t.Context(), "download", nil); !errors.Is(err, ErrNoTenant) {
		t.Errorf("SealLasting in no tenant: %v", err)
	}
	inWS := tenanttest.With(t.Context(), uuid.NewV7())
	for name, ttl := range map[string]time.Duration{"no ttl": 0, "a negative ttl": -time.Second} {
		if _, err := files.Seal(inWS, "download", nil, ttl); err == nil {
			t.Errorf("Seal with %s", name)
		}
	}
	if _, err := files.Seal(inWS, "", nil, time.Hour); err == nil {
		t.Error("Seal with no purpose")
	}
	if _, err := files.Seal(inWS, "download", bytes.Repeat([]byte("x"), MaxLen), time.Hour); err == nil {
		t.Error("Seal of data too long for a ticket")
	}
}

// TestRotation: a ticket sealed with the old key opens once a new one is
// put first; one sealed with the new key does not open with the old alone.
func TestRotation(t *testing.T) {
	inWS := tenanttest.With(t.Context(), uuid.NewV7())
	old := keys(t, keyA).For("files")
	rotated := keys(t, keyB+","+keyA).For("files")
	fromOld, err := old.Seal(inWS, "p", []byte("o"), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, data, err := rotated.Open(t.Context(), "p", fromOld); err != nil || string(data) != "o" {
		t.Errorf("an old key's ticket after rotation: %q, %v", data, err)
	}
	fromNew, err := rotated.Seal(inWS, "p", nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := old.Open(t.Context(), "p", fromNew); !errors.Is(err, ErrInvalid) {
		t.Errorf("the new key's ticket with the old key: %v", err)
	}
}

func TestParseKeys(t *testing.T) {
	if k := keys(t, " "+keyA+" , "+keyB); len(k.secrets) != 2 {
		t.Errorf("%d keys", len(k.secrets))
	}
	url := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{0xfb, 0xff}, 16)) // has - and _
	if _, err := ParseKeys(url); err != nil || !strings.ContainsAny(url, "-_") {
		t.Errorf("a key in the URL alphabet: %v", err)
	}
	for name, s := range map[string]string{
		"nothing":      "",
		"an empty key": keyA + ",",
		"too short":    "c2hvcnQ=",
		"not base64":   "this is not a key at all, not even close!!",
		"a key twice":  keyA + "," + keyA,
	} {
		if _, err := ParseKeys(s); err == nil {
			t.Errorf("ParseKeys accepted %s", name)
		}
	}
}
