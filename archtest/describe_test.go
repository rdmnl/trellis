package archtest

import (
	"strings"
	"testing"
)

func TestDescribe(t *testing.T) {
	var b strings.Builder
	if err := Describe(&b); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{"| 12 | globals |", "`os.Getenv`", "`net/http`", "`TestFiles`: Path", "`Libraries`: Path, In, File, Tests, IO, Config"} {
		if !strings.Contains(out, want) {
			t.Errorf("Describe does not print %q", want)
		}
	}
}
