package payments

import (
	"errors"
	"fmt"
	"os"
)

var ErrMissing = errors.New("missing")

func Save(name string) error {
	f, err := os.Create(name)
	if err == ErrMissing {
		return err
	}
	if err != nil {
		return fmt.Errorf("create %s: %v", name, err)
	}
	defer f.Close()
	f.Write([]byte("x"))
	_ = f.Sync()
	os.Remove(name + ".bak")
	if _, ok := err.(*os.PathError); ok {
		return nil
	}
	return fmt.Errorf("opaque: %v", err) //nolint:errorlint // callers must not match os errors
}
