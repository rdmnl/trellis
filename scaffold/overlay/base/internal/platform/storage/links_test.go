package storage

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
)

// TestLinkOptionsAreChecked: a link's life and size are checked before it
// is signed, and a link printed hides its signature. Nothing here reaches a
// store.
func TestLinkOptionsAreChecked(t *testing.T) {
	c, err := Open(t.Context(), "s3+http://k:s@127.0.0.1:1/b?region=garage")
	if err != nil {
		t.Fatal(err)
	}
	b := c.Module("files", map[string]string{"a": "a global object, so the test needs no tenant"})
	ctx := t.Context()
	for _, life := range []time.Duration{0, -time.Second, MaxPresignExpiry + time.Second} {
		if _, err := b.PresignGet(ctx, "a", life, GetOptions{}); !errors.Is(err, ErrLimit) {
			t.Errorf("a link for %s: %v, want ErrLimit", life, err)
		}
	}
	for _, size := range []int64{0, -1, MaxObjectSize + 1} {
		if _, err := b.PresignPut(ctx, "a", size, time.Minute, PutOptions{}); !errors.Is(err, ErrLimit) {
			t.Errorf("a PUT link for %d bytes: %v, want ErrLimit", size, err)
		}
	}
	if _, err := b.PresignPart(ctx, "a", "u", 1, 0, time.Minute); !errors.Is(err, ErrLimit) {
		t.Errorf("a part link for 0 bytes, which signs no size: %v, want ErrLimit", err)
	}
	if _, err := b.PresignPart(ctx, "a", "u", 0, 1, time.Minute); !errors.Is(err, ErrLimit) {
		t.Errorf("part 0: %v, want ErrLimit", err)
	}
	l, err := b.PresignGet(ctx, "a", time.Minute, GetOptions{DownloadName: "résumé.pdf"})
	if err != nil || !strings.Contains(l.URL, "filename%2A%3Dutf-8") {
		t.Errorf("a download name outside ASCII is not written as RFC 2231 says: %s (%v)", l.URL, err)
	}
	for _, name := range []string{"a\x00b.txt", "a\nb.txt", "a\x7fb.txt", "\xff.pdf", "a\u0085b.txt"} {
		if l, err := b.PresignGet(ctx, "a", time.Minute, GetOptions{DownloadName: name}); !errors.Is(err, ErrName) {
			t.Errorf("download name %q: %v (%s), want ErrName", name, err, l)
		}
	}
	l, err = b.PresignGet(ctx, "a", time.Minute, GetOptions{DownloadName: "a b.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(l.URL, "X-Amz-Signature=") || strings.Contains(l.String(), "X-Amz") || l.Method != "GET" {
		t.Errorf("a link's String must hide its signature: %s", l)
	}
	if d := time.Until(l.ExpiresAt); d > time.Minute || d < 55*time.Second {
		t.Errorf("a link for a minute expires in %s", d)
	}
	put, err := b.PresignPut(ctx, "a", 5, time.Minute, PutOptions{ContentType: "text/plain"})
	if err != nil || put.Header.Get("If-None-Match") != "*" || put.Header.Get("Content-Length") != "5" || put.Header.Get("Content-Type") != "text/plain" || put.Header.Get("Host") != "" {
		t.Errorf("a PUT link signs its size and type, and stores only where nothing is: %v, %v", put.Header, err)
	}
}

// expiring hands out credentials that expire after each of lives in turn,
// the last one for ever after.
type expiring struct{ lives []time.Duration }

func (e *expiring) Retrieve(context.Context) (aws.Credentials, error) {
	life := e.lives[0]
	if len(e.lives) > 1 {
		e.lives = e.lives[1:]
	}
	return aws.Credentials{AccessKeyID: "k", SecretAccessKey: "s", CanExpire: true, Expires: time.Now().Add(life)}, nil
}

// TestLinksDieWithTheirCredentials: a link never outlives the credentials
// it is signed with: credentials past half the link's life are renewed,
// and a link is cut to what is left of them.
func TestLinksDieWithTheirCredentials(t *testing.T) {
	const want = 15 * time.Minute
	for _, c := range []struct {
		name  string
		lives []time.Duration
		want  time.Duration // 0: refused
	}{
		{"credentials with long to live", []time.Duration{time.Hour}, want},
		{"credentials renewed when near their end", []time.Duration{2 * time.Minute, time.Hour}, want},
		{"renewed credentials that are short", []time.Duration{2 * time.Minute, 10 * time.Minute}, 10 * time.Minute},
		{"credentials about to expire", []time.Duration{30 * time.Second}, 0},
	} {
		got, err := credentialsLife(t.Context(), aws.NewCredentialsCache(&expiring{lives: c.lives}), want)
		if c.want == 0 {
			if err == nil {
				t.Errorf("%s: a link for %s, want refused", c.name, got)
			}
			continue
		}
		if err != nil || got > c.want || got < c.want-5*time.Second {
			t.Errorf("%s: a link for %s (%v), want %s", c.name, got, err, c.want)
		}
	}
}
