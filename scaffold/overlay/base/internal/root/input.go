package root

import (
	"context"
	"io"
	"sync"
)

// input is a command's standard input.
type input func([]byte) (int, error)

// Read implements io.Reader.
func (f input) Read(p []byte) (int, error) { return f(p) }

// commandInput returns in for a command to read. Nothing is read from in
// until the command does, and a read that waits for it (a terminal nobody
// types in) ends when ctx is done: an interrupt stops the command there too.
func commandInput(ctx context.Context, in io.Reader) io.Reader {
	pr, pw := io.Pipe()
	var start sync.Once
	return input(func(p []byte) (int, error) {
		start.Do(func() {
			context.AfterFunc(ctx, func() { pw.CloseWithError(context.Cause(ctx)) })
			go func() {
				_, err := io.Copy(pw, in)
				pw.CloseWithError(err)
			}()
		})
		return pr.Read(p)
	})
}
