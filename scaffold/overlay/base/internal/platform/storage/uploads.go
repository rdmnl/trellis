package storage

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// Part is a stored part of an upload in parts.
type Part struct {
	N    int32
	ETag string
	// Size is the part's bytes.
	Size int64
}

// StartUpload starts an upload in parts to name, for a file larger than one
// request holds (MaxObjectSize), or one that must survive a broken
// connection: its parts are sent apart, by the service (UploadPart) or by a
// client through links (PresignPart), and CompleteUpload joins them.
// Nothing is at name until then. An upload never completed keeps its parts,
// and costs their storage, until AbortUpload, a delete of its prefix, or
// the bucket's rule dropping abandoned uploads (Audit).
func (b *Bucket) StartUpload(ctx context.Context, name, contentType string) (string, error) {
	key, err := b.key(ctx, name)
	if err != nil {
		return "", err
	}
	out, err := b.c.s3.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: &b.c.bucket, Key: &key, ContentType: optional(contentType)})
	if err != nil {
		return "", classify("start upload "+name, err)
	}
	return aws.ToString(out.UploadId), nil
}

// UploadPart stores part n (1 to MaxParts) of the upload, size bytes
// streamed from body, and returns it. Every part but the last holds at
// least MinPartSize. Sending a part again replaces it. ErrNotFound: the
// upload is completed or aborted. The body is read once and not retried.
func (b *Bucket) UploadPart(ctx context.Context, name, uploadID string, n int32, body io.Reader, size int64) (Part, error) {
	key, err := b.key(ctx, name)
	if err != nil {
		return Part{}, err
	}
	if err := checkPart(n, size); err != nil {
		return Part{}, err
	}
	out, err := b.c.s3.UploadPart(ctx, &s3.UploadPartInput{
		Bucket: &b.c.bucket, Key: &key, UploadId: &uploadID, PartNumber: &n, Body: body, ContentLength: &size,
	}, streamed)
	if err != nil {
		return Part{}, classify("upload part of "+name, err)
	}
	return Part{N: n, ETag: aws.ToString(out.ETag), Size: size}, nil
}

// ListParts returns the parts of the upload stored so far, in part order:
// those a client sent through links, to complete it with. ErrNotFound: the
// upload is completed or aborted.
func (b *Bucket) ListParts(ctx context.Context, name, uploadID string) ([]Part, error) {
	key, err := b.key(ctx, name)
	if err != nil {
		return nil, err
	}
	var parts []Part
	pages := s3.NewListPartsPaginator(b.c.s3, &s3.ListPartsInput{Bucket: &b.c.bucket, Key: &key, UploadId: &uploadID})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, classify("list parts of "+name, err)
		}
		for _, p := range page.Parts {
			parts = append(parts, Part{N: aws.ToInt32(p.PartNumber), ETag: aws.ToString(p.ETag), Size: aws.ToInt64(p.Size)})
		}
	}
	return parts, nil
}

// CompleteUpload joins parts, in part order, into the object name, and
// describes it. Nothing is overwritten: an object already at name is
// ErrExists, from a store that checks it. Completing again (a retried job)
// finds the object. Parts the store refuses are ErrInvalidParts; some
// stores (Garage) take parts under MinPartSize that S3 refuses, so check
// the sizes of parts a client sent (ListParts) before completing.
func (b *Bucket) CompleteUpload(ctx context.Context, name, uploadID string, parts []Part) (Info, error) {
	key, err := b.key(ctx, name)
	if err != nil {
		return Info{}, err
	}
	listed := make([]types.CompletedPart, len(parts))
	for i, p := range parts {
		listed[i] = types.CompletedPart{PartNumber: aws.Int32(p.N), ETag: aws.String(p.ETag)}
	}
	_, err = b.c.s3.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket: &b.c.bucket, Key: &key, UploadId: &uploadID, MultipartUpload: &types.CompletedMultipartUpload{Parts: listed},
		IfNoneMatch: aws.String("*"),
	})
	if err != nil {
		err = classify("complete upload of "+name, err)
		switch {
		case errors.Is(err, ErrNotFound):
			// The upload is gone: completed by an earlier try, or aborted.
			// Only the first leaves an object, which Stat finds.
		case errors.Is(err, ErrExists):
			// An object is at the key: this upload's, completed by an earlier
			// try, only if the upload is gone; otherwise another one, which is
			// never replaced.
			if _, lerr := b.ListParts(ctx, name, uploadID); !errors.Is(lerr, ErrNotFound) {
				return Info{}, err
			}
		default:
			return Info{}, err
		}
	}
	return b.Stat(ctx, name)
}

// AbortUpload drops an upload and its parts; dropping one that is gone is
// fine.
func (b *Bucket) AbortUpload(ctx context.Context, name, uploadID string) error {
	key, err := b.key(ctx, name)
	if err != nil {
		return err
	}
	_, err = b.c.s3.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: &b.c.bucket, Key: &key, UploadId: &uploadID})
	if err != nil && !hasCode(err, "NoSuchUpload") {
		return classify("abort upload of "+name, err)
	}
	return nil
}

// OpenUploads counts the uploads in parts open under prefix (empty for all
// the module's, or with tenancy the tenant's), without touching them.
func (b *Bucket) OpenUploads(ctx context.Context, prefix string) (int, error) {
	if err := checkName(prefix, true); err != nil {
		return 0, err
	}
	scope, err := b.scope(ctx, prefix)
	if err != nil {
		return 0, err
	}
	start := scope + prefix
	n := 0
	pages := s3.NewListMultipartUploadsPaginator(b.c.s3, &s3.ListMultipartUploadsInput{Bucket: &b.c.bucket, Prefix: &start})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return n, classify("list uploads", err)
		}
		n += len(page.Uploads)
	}
	return n, nil
}

// checkPart refuses a part number or size the store does not take.
func checkPart(n int32, size int64) error {
	if n < 1 || n > MaxParts {
		return fmt.Errorf("%w: part %d is not between 1 and %d", ErrLimit, n, MaxParts)
	}
	if size < 0 || size > MaxObjectSize {
		return fmt.Errorf("%w: a part of %d bytes", ErrLimit, size)
	}
	return nil
}
