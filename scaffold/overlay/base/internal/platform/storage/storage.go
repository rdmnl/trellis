// Package storage keeps modules' objects (files, uploads, exports) in an
// S3-compatible object store: AWS S3, Garage, MinIO and the like. The root
// opens one Client for the process from STORAGE_URL, and gives each module
// a Bucket: its handle, whose every key it builds itself, under the
// module's own prefix. A module's code names objects, never keys, so it
// cannot reach another module's objects, nor, with tenancy, another
// tenant's.
//
// Only this package talks to the object store: the scaffold's archtest
// check refuses an object-storage SDK anywhere else. The isolation is the
// code's: the store's credentials reach every key.
package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/telemetry"
)

// MaxPresignExpiry is the longest a presigned link may stay valid.
const MaxPresignExpiry = time.Hour

// The store's limits (S3's).
const (
	// MaxObjectSize is the most one request stores: Put, Create, a part, a
	// PUT link. A larger file is an upload in parts.
	MaxObjectSize = 5 << 30
	// MinPartSize is the least every part of an upload but the last holds.
	MinPartSize = 5 << 20
	// MaxParts is the most parts an upload has.
	MaxParts = 10000
)

// GlobalSegment is the key segment of a module's global objects, those of
// no tenant, which the module declares (its objects adapter's Global).
const GlobalSegment = "_global"

var (
	// ErrNotFound is returned for an object that does not exist.
	ErrNotFound = errors.New("storage: no such object")
	// ErrNoTenant is returned for an object of no tenant (ctx carries
	// none) that the module has not declared global.
	ErrNoTenant = errors.New("storage: an object of no tenant: the context carries none, and the module declares no such global object")
	// ErrName is returned, wrapped, for a name that is not an object's, and
	// by PresignGet for a download name no link can carry.
	ErrName = errors.New("storage: not an object name")
	// ErrExists is returned, wrapped, when an object is already stored at a
	// name written only once (Create, CompleteUpload, a PUT link), by a
	// store that checks it: one that ignores If-None-Match (Garage)
	// overwrites instead.
	ErrExists = errors.New("storage: an object is already stored at this name")
	// ErrRange is returned, wrapped, for a byte range that starts past the
	// object's end.
	ErrRange = errors.New("storage: the range starts past the object's end")
	// ErrInvalidParts is returned, wrapped, when the store refuses the parts
	// an upload is completed with: one missing or of another ETag, out of
	// order, or one but the last under MinPartSize.
	ErrInvalidParts = errors.New("storage: the store refuses these parts")
	// ErrLimit is returned, wrapped, for a request outside the store's
	// limits: a size, a part number, a link's life.
	ErrLimit = errors.New("storage: outside the store's limits")
)

// Client is the process's connection to the object store.
type Client struct {
	s3      *s3.Client
	presign *s3.PresignClient
	bucket  string
	prefix  string // "" or "a/b/": the URL's path after the bucket
}

// Open returns the Client STORAGE_URL describes:
//
//	s3://[key:secret@]host[:port]/bucket[/prefix][?region=…&public=…]
//
// s3:// is https; s3+http:// plain http, for a local store. A host under
// amazonaws.com is AWS S3, addressed by bucket host name; any other is an
// S3-compatible store's endpoint (Garage, MinIO), addressed by path.
// Without key:secret, the provider's default credentials are used: the
// AWS_* variables, an IAM role, a workload identity; static keys are for
// local stores, MinIO and tests. region is the store's (Garage: its
// s3_region), or AWS_REGION's. A prefix keeps every key under it. public,
// when set, is the endpoint presigned links are made for, when clients
// reach the store at another address than the service does.
func Open(ctx context.Context, storageURL string) (*Client, error) {
	u, err := url.Parse(storageURL)
	if err != nil {
		return nil, errors.New("storage: STORAGE_URL is not a URL")
	}
	scheme := map[string]string{"s3": "https", "s3+http": "http"}[u.Scheme]
	if scheme == "" || u.Host == "" {
		return nil, errors.New("storage: STORAGE_URL: not s3://host/bucket or s3+http://host/bucket")
	}
	bucket, prefix, _ := strings.Cut(strings.Trim(u.Path, "/"), "/")
	if bucket == "" {
		return nil, errors.New("storage: STORAGE_URL names no bucket: s3://host/bucket")
	}
	if prefix != "" {
		prefix += "/"
	}
	q := u.Query()
	for k := range q {
		if k != "region" && k != "public" {
			return nil, fmt.Errorf("storage: STORAGE_URL: unknown parameter %q (region, public)", k)
		}
	}
	opts := []func(*config.LoadOptions) error{
		config.WithHTTPClient(telemetry.HTTPClient(0)),
	}
	if r := q.Get("region"); r != "" {
		opts = append(opts, config.WithRegion(r))
	}
	if u.User != nil {
		secret, ok := u.User.Password()
		if !ok || u.User.Username() == "" || secret == "" {
			return nil, errors.New("storage: STORAGE_URL: give both key and secret (key:secret@), or neither for the provider's credentials")
		}
		opts = append(opts, config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(u.User.Username(), secret, "")))
	}
	cfg, err := config.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("storage: load the store's configuration: %w", err)
	}
	if cfg.Region == "" {
		return nil, errors.New("storage: no region: add ?region= to STORAGE_URL (Garage: its s3_region), or set AWS_REGION")
	}
	// Checksums only where S3 requires them: S3-compatible stores do not
	// all know the newer ones the SDK would add to every request.
	cfg.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
	cfg.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired

	endpoint := func(host string) func(*s3.Options) {
		return func(o *s3.Options) {
			if host == "" {
				return
			}
			o.BaseEndpoint = aws.String(host)
			o.UsePathStyle = true
		}
	}
	host := scheme + "://" + u.Host
	if h := u.Hostname(); h == "amazonaws.com" || strings.HasSuffix(h, ".amazonaws.com") {
		host = ""
	}
	c := &Client{s3: s3.NewFromConfig(cfg, endpoint(host)), bucket: bucket, prefix: prefix}
	presignHost := host
	if p := q.Get("public"); p != "" {
		pu, err := url.Parse(p)
		if err != nil || (pu.Scheme != "https" && pu.Scheme != "http") || pu.Host == "" || pu.Path != "" && pu.Path != "/" {
			return nil, errors.New("storage: STORAGE_URL: public is not an http(s) endpoint with no path")
		}
		presignHost = pu.Scheme + "://" + pu.Host
	}
	c.presign = s3.NewPresignClient(s3.NewFromConfig(cfg, endpoint(presignHost)))
	return c, nil
}

// Check reaches the bucket with the Client's credentials: the root calls
// it at start, so a wrong URL, key or bucket stops the service there, and
// for readiness.
func (c *Client) Check(ctx context.Context) error {
	if _, err := c.s3.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: &c.bucket}); err != nil {
		return fmt.Errorf("storage: reach bucket %s: %w", c.bucket, err)
	}
	return nil
}

// Module returns module m's handle on the store. global are the names of
// its objects of no tenant, each with why (a name ending in / covers every
// name under it); the module's objects adapter declares them.
func (c *Client) Module(m string, global map[string]string) *Bucket {
	return &Bucket{c: c, module: m, global: global}
}

// Bucket is one module's handle on the object store. Its methods take an
// object's name, and build its key from the module and, with tenancy, the
// context's tenant or the module's declared global objects.
type Bucket struct {
	c      *Client
	module string
	global map[string]string
}

// Info describes an object.
type Info struct {
	// Name is the object's name, as the module gave it.
	Name        string
	Size        int64
	ContentType string
	ETag        string
	Modified    time.Time
}

// Reader is an object being read: all of it, or the byte range asked for.
// The caller closes Body.
type Reader struct {
	Body io.ReadCloser
	// Info describes the whole object: Size is the whole object's.
	Info
	// Length is how many bytes Body holds.
	Length int64
	// ContentRange is a ranged read's Content-Range ("bytes 0-99/1000"), for
	// a 206 answer; empty when Body holds the whole object.
	ContentRange string
}

// checkName refuses a name that is not one object's: empty, absolute, with
// an empty, "." or ".." segment, or with control characters.
func checkName(name string, dir bool) error {
	n := name
	if dir {
		if n == "" {
			return nil
		}
		n = strings.TrimSuffix(n, "/")
	}
	if n == "" || len(name) > 900 {
		return fmt.Errorf("%w: %q", ErrName, name)
	}
	for seg := range strings.SplitSeq(n, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("%w: %q", ErrName, name)
		}
	}
	if strings.ContainsFunc(name, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return fmt.Errorf("%w: %q", ErrName, name)
	}
	return nil
}

// key returns the key of name in ctx.
func (b *Bucket) key(ctx context.Context, name string) (string, error) {
	if err := checkName(name, false); err != nil {
		return "", err
	}
	scope, err := b.scope(ctx, name)
	if err != nil {
		return "", err
	}
	return scope + name, nil
}

// Put stores size bytes (up to MaxObjectSize) streamed from body as name,
// replacing what is there. The body is read once, as it arrives, and never
// buffered or retried: a retry could not send it again.
func (b *Bucket) Put(ctx context.Context, name string, body io.Reader, size int64, contentType string) error {
	return b.put(ctx, "put", name, body, size, contentType, false)
}

// Create stores name as Put does, but only where nothing is stored:
// ErrExists otherwise, from a store that checks it (If-None-Match).
func (b *Bucket) Create(ctx context.Context, name string, body io.Reader, size int64, contentType string) error {
	return b.put(ctx, "create", name, body, size, contentType, true)
}

func (b *Bucket) put(ctx context.Context, op, name string, body io.Reader, size int64, contentType string, once bool) error {
	key, err := b.key(ctx, name)
	if err != nil {
		return err
	}
	if size < 0 || size > MaxObjectSize {
		return fmt.Errorf("%w: %d bytes in one request; use an upload in parts", ErrLimit, size)
	}
	in := &s3.PutObjectInput{Bucket: &b.c.bucket, Key: &key, Body: body, ContentLength: aws.Int64(size), ContentType: optional(contentType)}
	if once {
		in.IfNoneMatch = aws.String("*")
	}
	if _, err := b.c.s3.PutObject(ctx, in, streamed); err != nil {
		return classify(op+" "+name, err)
	}
	return nil
}

// Get reads all of name.
func (b *Bucket) Get(ctx context.Context, name string) (*Reader, error) {
	return b.GetRange(ctx, name, "")
}

// GetRange reads the byte range of name that rng, an HTTP Range header
// ("bytes=0-99", "bytes=500-", "bytes=-100"), asks for, as a media player
// asks; empty reads all of it, and so does a request for several ranges,
// which HTTP lets a server ignore: ContentRange is then empty. A range
// starting past the end is ErrRange.
func (b *Bucket) GetRange(ctx context.Context, name, rng string) (*Reader, error) {
	key, err := b.key(ctx, name)
	if err != nil {
		return nil, err
	}
	in := &s3.GetObjectInput{Bucket: &b.c.bucket, Key: &key}
	if rng != "" && !strings.Contains(rng, ",") {
		in.Range = &rng
	}
	out, err := b.c.s3.GetObject(ctx, in)
	if err != nil {
		return nil, classify("get "+name, err)
	}
	r := &Reader{
		Body: out.Body, Length: aws.ToInt64(out.ContentLength), ContentRange: aws.ToString(out.ContentRange),
		Info: Info{Name: name, Size: aws.ToInt64(out.ContentLength), ContentType: aws.ToString(out.ContentType),
			ETag: aws.ToString(out.ETag), Modified: aws.ToTime(out.LastModified)},
	}
	if r.ContentRange != "" {
		if r.Size, err = rangeTotal(r.ContentRange); err != nil {
			return nil, errors.Join(fmt.Errorf("storage: get %s: %w", name, err), out.Body.Close())
		}
	}
	return r, nil
}

// rangeTotal reads the object's size from a Content-Range, "bytes a-b/size".
func rangeTotal(cr string) (int64, error) {
	_, total, _ := strings.Cut(cr, "/")
	n, err := strconv.ParseInt(total, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("content range %q names no size", cr)
	}
	return n, nil
}

// Stat returns name's Info.
func (b *Bucket) Stat(ctx context.Context, name string) (Info, error) {
	key, err := b.key(ctx, name)
	if err != nil {
		return Info{}, err
	}
	out, err := b.c.s3.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &b.c.bucket, Key: &key})
	if err != nil {
		return Info{}, classify("stat "+name, err)
	}
	return Info{Name: name, Size: aws.ToInt64(out.ContentLength), ContentType: aws.ToString(out.ContentType),
		ETag: aws.ToString(out.ETag), Modified: aws.ToTime(out.LastModified)}, nil
}

// Delete removes name; removing one that does not exist is no error.
func (b *Bucket) Delete(ctx context.Context, name string) error {
	key, err := b.key(ctx, name)
	if err != nil {
		return err
	}
	if _, err := b.c.s3.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &b.c.bucket, Key: &key}); err != nil {
		return classify("delete "+name, err)
	}
	return nil
}

// DeletePrefix removes every object whose name starts with prefix, and
// aborts every upload in parts open there; it returns how many objects it
// removed. prefix ends with "/", so "m1/" never takes "m10/"; an empty one
// is refused, so a prefix built wrong never empties the module (DeleteAll
// does, with tenancy). Running it again is fine.
func (b *Bucket) DeletePrefix(ctx context.Context, prefix string) (int, error) {
	if prefix == "" || !strings.HasSuffix(prefix, "/") {
		return 0, fmt.Errorf("%w: prefix %q is empty or does not end with /", ErrName, prefix)
	}
	if err := checkName(prefix, true); err != nil {
		return 0, err
	}
	scope, err := b.scope(ctx, prefix)
	if err != nil {
		return 0, err
	}
	return b.c.deleteUnder(ctx, scope+prefix)
}

// List lists the objects whose names start with prefix, in name order:
// those of ctx's tenant, or, under a declared global name, the module's
// global ones. It never lists past them.
func (b *Bucket) List(ctx context.Context, prefix string) iter.Seq2[Info, error] {
	return func(yield func(Info, error) bool) {
		if err := checkName(prefix, true); err != nil {
			yield(Info{}, err)
			return
		}
		scope, err := b.scope(ctx, prefix)
		if err != nil {
			yield(Info{}, err)
			return
		}
		for info, err := range b.c.list(ctx, scope, scope+prefix) {
			if !yield(info, err) || err != nil {
				return
			}
		}
	}
}

// list lists the keys under start, named without scope.
func (c *Client) list(ctx context.Context, scope, start string) iter.Seq2[Info, error] {
	return func(yield func(Info, error) bool) {
		p := s3.NewListObjectsV2Paginator(c.s3, &s3.ListObjectsV2Input{Bucket: &c.bucket, Prefix: &start})
		for p.HasMorePages() {
			page, err := p.NextPage(ctx)
			if err != nil {
				yield(Info{}, classify("list", err))
				return
			}
			for _, o := range page.Contents {
				info := Info{Name: strings.TrimPrefix(aws.ToString(o.Key), scope), Size: aws.ToInt64(o.Size),
					ETag: aws.ToString(o.ETag), Modified: aws.ToTime(o.LastModified)}
				if !yield(info, nil) {
					return
				}
			}
		}
	}
}

// deleteUnder removes every object under the key prefix start, and aborts
// every upload in parts open there, before and after; it returns how many
// objects it removed. An upload started while it ran fails it, so its
// caller tries again rather than leave parts behind.
func (c *Client) deleteUnder(ctx context.Context, start string) (int, error) {
	if _, err := c.abortUploads(ctx, start); err != nil {
		return 0, err
	}
	n := 0
	var batch []types.ObjectIdentifier
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		out, err := c.s3.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: &c.bucket, Delete: &types.Delete{Objects: batch, Quiet: aws.Bool(true)}})
		if err != nil {
			return classify("delete", err)
		}
		for _, e := range out.Errors {
			if aws.ToString(e.Code) != "NoSuchKey" {
				return fmt.Errorf("storage: delete: %s %s", aws.ToString(e.Code), aws.ToString(e.Message))
			}
		}
		n += len(batch) - len(out.Errors)
		batch = batch[:0]
		return nil
	}
	for info, err := range c.list(ctx, "", start) {
		if err != nil {
			return n, err
		}
		batch = append(batch, types.ObjectIdentifier{Key: aws.String(info.Name)})
		if len(batch) == 1000 { // the most one DeleteObjects takes
			if err := flush(); err != nil {
				return n, err
			}
		}
	}
	if err := flush(); err != nil {
		return n, err
	}
	open, err := c.abortUploads(ctx, start)
	if err != nil {
		return n, err
	}
	if open > 0 {
		return n, fmt.Errorf("storage: %d uploads in parts started during the delete; delete again", open)
	}
	return n, nil
}

// abortUploads aborts every upload in parts open under the key prefix, and
// returns how many it found.
func (c *Client) abortUploads(ctx context.Context, prefix string) (int, error) {
	n := 0
	uploads := s3.NewListMultipartUploadsPaginator(c.s3, &s3.ListMultipartUploadsInput{Bucket: &c.bucket, Prefix: &prefix})
	for uploads.HasMorePages() {
		page, err := uploads.NextPage(ctx)
		if err != nil {
			return n, classify("list uploads", err)
		}
		for _, u := range page.Uploads {
			n++
			_, err := c.s3.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: &c.bucket, Key: u.Key, UploadId: u.UploadId})
			if err != nil && !hasCode(err, "NoSuchUpload") {
				return n, classify("abort upload", err)
			}
		}
	}
	return n, nil
}

// errNoPrefix refuses Keys and Purge on a Client with no prefix: they would
// span the whole bucket.
var errNoPrefix = errors.New("storage: only a Client with a prefix of its own (a storagetest one) lists or purges all its keys")

// Keys lists every key under the Client's prefix, without it: for tests
// (storagetest) to see where modules' objects went.
func (c *Client) Keys(ctx context.Context) ([]string, error) {
	if c.prefix == "" {
		return nil, errNoPrefix
	}
	var keys []string
	for info, err := range c.list(ctx, c.prefix, c.prefix) {
		if err != nil {
			return nil, err
		}
		keys = append(keys, info.Name)
	}
	return keys, nil
}

// Purge removes every object, and aborts every upload in parts, under the
// Client's prefix: storagetest's clean-up of a test's own prefix.
func (c *Client) Purge(ctx context.Context) (int, error) {
	if c.prefix == "" {
		return 0, errNoPrefix
	}
	return c.deleteUnder(ctx, c.prefix)
}

// streamed sends a body without hashing it first, so it is read once as it
// arrives: the signature covers the headers, not the payload. A body read
// once cannot be sent again, so it is not retried: a retry would only hide
// why the first try failed.
func streamed(o *s3.Options) {
	o.APIOptions = append(o.APIOptions, v4.SwapComputePayloadSHA256ForUnsignedPayloadMiddleware)
	o.RetryMaxAttempts = 1
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// hasCode reports whether err is the store's error code.
func hasCode(err error, code string) bool {
	var api smithy.APIError
	return errors.As(err, &api) && api.ErrorCode() == code
}

// classify maps the store's errors to the package's, naming what failed
// (an operation and an object's name, never a key or a link). A missing
// bucket is left as it is, never taken for a missing object, but for Stat:
// a HEAD answer carries no code, so its 404 is ErrNotFound either way
// (Check, at start, finds a wrong bucket).
// ConditionalRequestConflict (AWS: another conditional write to the key in
// flight) is left too: the caller tries again.
func classify(what string, err error) error {
	var api smithy.APIError
	if errors.As(err, &api) {
		switch api.ErrorCode() {
		case "NoSuchKey", "NotFound", "NoSuchUpload":
			return fmt.Errorf("%w: %s: %w", ErrNotFound, what, err)
		case "PreconditionFailed":
			return fmt.Errorf("%w: %s", ErrExists, what)
		case "InvalidPart", "InvalidPartOrder", "EntityTooSmall":
			return fmt.Errorf("%w: %s: %s", ErrInvalidParts, what, api.ErrorMessage())
		case "InvalidRange":
			return fmt.Errorf("%w: %s", ErrRange, what)
		case "EntityTooLarge":
			return fmt.Errorf("%w: %s: %s", ErrLimit, what, api.ErrorMessage())
		}
	}
	return fmt.Errorf("storage: %s: %w", what, err)
}
