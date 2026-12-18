package root

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestCommandInput(t *testing.T) {
	long := strings.Repeat("a line\n", 20_000)
	if b, err := io.ReadAll(commandInput(t.Context(), strings.NewReader(long))); err != nil || string(b) != long {
		t.Errorf("read %d bytes, %v; want %d", len(b), err, len(long))
	}

	// Nobody writes: the read ends with the command's context.
	never, w := io.Pipe()
	defer w.Close()
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := io.ReadAll(commandInput(ctx, never))
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	stop()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("an interrupted read ends with %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a read waiting for input outlives an interrupt")
	}

	// What a command does not read, it leaves.
	left := strings.NewReader("x")
	_ = commandInput(t.Context(), left)
	if left.Len() != 1 {
		t.Error("input is read before the command reads it")
	}
}
