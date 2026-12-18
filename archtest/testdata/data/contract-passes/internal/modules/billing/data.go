package billing

import (
	"context"
	"io"
	"time"
)

type Failure struct {
	Code string
	Err  error
}

func (f Failure) Error() string { return f.Code }

type Statement struct {
	At     time.Time
	Lines  map[string]int64
	Parent *Statement
	Tags   []string
}

type Reports interface {
	Latest(ctx context.Context, ids []string) (map[int]Statement, error)
}

// A stream crosses as a parameter or a result of its own, one each way.
type Documents interface {
	Put(ctx context.Context, name string, body io.Reader, size int64) error
	Get(ctx context.Context, name string) (io.ReadCloser, Statement, error)
	Convert(ctx context.Context, body io.Reader) (io.ReadCloser, error)
}
