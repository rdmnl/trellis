package billing

import (
	"context"
	"io"
	"time"
)

type Receipt struct {
	ID     string
	notify func()
}

type Handler func(id string)

type Stamp struct {
	time.Time
	Note string
}

type Index map[[2]float64]string

type Watcher interface {
	Watch(ctx context.Context, ch chan string) (any, error)
}

type Upload struct {
	Name string
	Body io.Reader
}

type Documents interface {
	Inside(ctx context.Context, up Upload) error
	Many(ctx context.Context, parts []io.Reader) error
	Rest(ctx context.Context, parts ...io.Reader) error
	Two(ctx context.Context, a, b io.Reader) error
	Closing(ctx context.Context, body io.ReadCloser) error
	Writing(ctx context.Context, w io.Writer) error
	Open(ctx context.Context) (io.Reader, error)
	Pair(ctx context.Context) (io.ReadCloser, io.ReadCloser, error)
	Seeking(ctx context.Context) (io.ReadSeekCloser, error)
}
