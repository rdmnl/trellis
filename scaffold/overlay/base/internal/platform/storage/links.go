package storage

import (
	"cmp"
	"context"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// Link is a presigned request: a URL that does one thing to one object,
// without credentials, until it expires. Hand it to a client (a browser, a
// media player, another process) so large files go to and from the store
// without passing through the service. It is a credential: never log URL;
// String hides its signature.
type Link struct {
	URL    string
	Method string
	// Header holds the headers the request must send as they are, because
	// they are signed: a PUT's Content-Length and Content-Type among them.
	Header    http.Header
	ExpiresAt time.Time
}

// String names the link without its signature, so a link printed by
// mistake grants nothing.
func (l Link) String() string {
	u, err := url.Parse(l.URL)
	if err != nil {
		return l.Method + " (link)"
	}
	u.RawQuery = ""
	return l.Method + " " + u.String() + " (signed until " + l.ExpiresAt.UTC().Format(time.RFC3339) + ")"
}

// GetOptions shape a link that reads an object.
type GetOptions struct {
	// DownloadName makes the answer download the object under this file
	// name (Content-Disposition: attachment); empty lets the client show or
	// play it. Garage names it on a whole read only, not on a ranged one.
	DownloadName string
	// ContentType replaces the stored type in the answer; empty keeps it.
	ContentType string
}

// PutOptions shape a link that stores an object.
type PutOptions struct {
	// ContentType is the type stored with the object; the request sends it.
	// Unset, it is application/octet-stream: the uploader never chooses it,
	// so a file uploaded as text/html is never served as a page.
	ContentType string
	// Replace lets the link overwrite an object already at the name. Without
	// it, the link stores only where nothing is (412 from a store that
	// checks If-None-Match), so a link handed out cannot replace what is
	// stored.
	Replace bool
}

// minLinkLife is the shortest link worth handing out: credentials closer
// to their end than this sign none.
const minLinkLife = time.Minute

// PresignGet returns a GET link to name for expires (at most
// MaxPresignExpiry), shaped by opts. It may be used many times, as a media
// player does with ranges (206 with Content-Range). The object is not
// checked: a link to nothing answers 404.
func (b *Bucket) PresignGet(ctx context.Context, name string, expires time.Duration, opts GetOptions) (Link, error) {
	key, err := b.key(ctx, name)
	if err != nil {
		return Link{}, err
	}
	if expires, err = b.c.linkLife(ctx, expires); err != nil {
		return Link{}, err
	}
	in := &s3.GetObjectInput{Bucket: &b.c.bucket, Key: &key, ResponseContentType: optional(opts.ContentType)}
	if opts.DownloadName != "" {
		d, err := attachment(opts.DownloadName)
		if err != nil {
			return Link{}, err
		}
		in.ResponseContentDisposition = &d
	}
	return signed(name, expires)(b.c.presign.PresignGetObject(ctx, in, s3.WithPresignExpires(expires)))
}

// attachment returns the Content-Disposition that downloads a file as
// name. A name outside ASCII is written as RFC 2231 says (filename*=); one
// that is not UTF-8 text, or holds a control character, is ErrName: a link
// without the header would play the file rather than download it.
func attachment(name string) (string, error) {
	if !utf8.ValidString(name) || strings.ContainsFunc(name, unicode.IsControl) {
		return "", fmt.Errorf("%w: download name %q", ErrName, name)
	}
	d := mime.FormatMediaType("attachment", map[string]string{"filename": name})
	if d == "" {
		return "", fmt.Errorf("%w: download name %q", ErrName, name)
	}
	return d, nil
}

// PresignPut returns a PUT link that stores exactly size bytes (1 to
// MaxObjectSize) as name, for expires (at most MaxPresignExpiry), shaped by
// opts; the request sends Link.Header. The size is signed, so a link cannot
// store more than the service agreed to: a link for 0 bytes would sign no
// size, and is refused. A larger file is an upload in parts (PresignPart).
func (b *Bucket) PresignPut(ctx context.Context, name string, size int64, expires time.Duration, opts PutOptions) (Link, error) {
	key, err := b.key(ctx, name)
	if err != nil {
		return Link{}, err
	}
	if size < 1 || size > MaxObjectSize {
		return Link{}, fmt.Errorf("%w: a PUT link stores 1 byte to %d, not %d", ErrLimit, MaxObjectSize, size)
	}
	if expires, err = b.c.linkLife(ctx, expires); err != nil {
		return Link{}, err
	}
	contentType := cmp.Or(opts.ContentType, "application/octet-stream")
	in := &s3.PutObjectInput{Bucket: &b.c.bucket, Key: &key, ContentLength: &size, ContentType: &contentType}
	if !opts.Replace {
		in.IfNoneMatch = aws.String("*")
	}
	return signed(name, expires)(b.c.presign.PresignPutObject(ctx, in, s3.WithPresignExpires(expires)))
}

// PresignPart returns a PUT link that stores part n of the upload, exactly
// size bytes (at least 1), for expires; the request sends Link.Header. The
// answer's ETag names the part, and ListParts finds it. The link is signed
// without asking the store whether the upload is still open.
func (b *Bucket) PresignPart(ctx context.Context, name, uploadID string, n int32, size int64, expires time.Duration) (Link, error) {
	key, err := b.key(ctx, name)
	if err != nil {
		return Link{}, err
	}
	if err := checkPart(n, size); err != nil {
		return Link{}, err
	}
	if size < 1 {
		return Link{}, fmt.Errorf("%w: a part link stores at least 1 byte", ErrLimit)
	}
	if expires, err = b.c.linkLife(ctx, expires); err != nil {
		return Link{}, err
	}
	return signed(name, expires)(b.c.presign.PresignUploadPart(ctx, &s3.UploadPartInput{
		Bucket: &b.c.bucket, Key: &key, UploadId: &uploadID, PartNumber: &n, ContentLength: &size,
	}, s3.WithPresignExpires(expires)))
}

// signed turns a presigned request into a Link, its expiry counted from
// before the signing.
func signed(name string, expires time.Duration) func(*v4.PresignedHTTPRequest, error) (Link, error) {
	at := time.Now().Add(expires)
	return func(req *v4.PresignedHTTPRequest, err error) (Link, error) {
		if err != nil {
			return Link{}, fmt.Errorf("storage: sign a link to %s: %w", name, err)
		}
		h := req.SignedHeader.Clone()
		h.Del("Host")
		return Link{URL: req.URL, Method: req.Method, Header: h, ExpiresAt: at}, nil
	}
}

// linkLife checks a link's life (over 0, at most MaxPresignExpiry), and
// cuts it to what is left of the credentials it is signed with: a link
// dies with them. Credentials (an IAM role's) with less than half the
// link's life left are renewed first, so a link lasts at least half as long
// as asked.
func (c *Client) linkLife(ctx context.Context, d time.Duration) (time.Duration, error) {
	if d <= 0 || d > MaxPresignExpiry {
		return 0, fmt.Errorf("%w: a link valid for %s: give one over 0 and at most %s", ErrLimit, d, MaxPresignExpiry)
	}
	return credentialsLife(ctx, c.s3.Options().Credentials, d)
}

// credentialsLife is d, cut to what is left of creds.
func credentialsLife(ctx context.Context, creds aws.CredentialsProvider, d time.Duration) (time.Duration, error) {
	if creds == nil {
		return d, nil
	}
	cr, err := creds.Retrieve(ctx)
	if err != nil {
		return 0, fmt.Errorf("storage: credentials: %w", err)
	}
	if !cr.CanExpire {
		return d, nil
	}
	if cache, ok := creds.(*aws.CredentialsCache); ok && time.Until(cr.Expires) < d/2 {
		cache.Invalidate()
		if cr, err = creds.Retrieve(ctx); err != nil {
			return 0, fmt.Errorf("storage: credentials: %w", err)
		}
	}
	left := time.Until(cr.Expires)
	if left < minLinkLife {
		return 0, fmt.Errorf("storage: the credentials expire in %s, too soon to sign a link", left.Round(time.Second))
	}
	return min(d, left), nil
}
