package postgrestest

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestASlowDownloadIsReported: a test that waits for Docker to download the
// image gives up in time, and says what it waited for.
func TestASlowDownloadIsReported(t *testing.T) {
	bin := t.TempDir()
	fake := "#!/bin/sh\n[ \"$1\" = pull ] && exec sleep 30\necho no such image >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	start := time.Now()
	err := haveImage(200 * time.Millisecond)
	if !errors.Is(err, errNoAnswer) || !strings.Contains(err.Error(), "docker pull "+Image) {
		t.Errorf("haveImage = %v, want it to say how to download the image", err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("it took %s to give up", took)
	}
}
