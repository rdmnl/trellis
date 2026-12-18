package archtest

import (
	"slices"
	"testing"
)

func TestMerge(t *testing.T) {
	a := Tables{Modules: []Module{{Dir: "internal/modules/a", Why: "a"}}, Libraries: []Library{{Path: "x", Why: "x"}}}
	b := Tables{Modules: []Module{{Dir: "internal/modules/b", Why: "b"}}, TestFiles: []TestFile{{Path: "y_test.go", Why: "y"}}}
	m := Merge(a, b)
	if len(m.Modules) != 2 || m.Modules[1].Dir != "internal/modules/b" || len(m.Libraries) != 1 || len(m.TestFiles) != 1 {
		t.Errorf("Merge = %+v", m)
	}
	if len(a.Modules) != 1 {
		t.Errorf("Merge changed its argument: %+v", a)
	}
}

func TestMergeLibraries(t *testing.T) {
	gen := Tables{Libraries: []Library{
		{Path: "os", In: []string{"internal/root"}, IO: true, Why: "the root reads the environment"},
		{Path: "go.opentelemetry.io/otel/...", In: []string{"internal/platform/..."}, Why: "tracing"},
		{Path: "net", In: []string{"internal/root"}, IO: true, Why: "the root listens"},
	}}
	own := Tables{Libraries: []Library{
		{Path: "os", In: []string{"internal/modules/*/internal/adapter/gateway/files", "internal/root"}, Tests: []string{"test/..."}, IO: true, Why: "uploads go through temp files"},
		{Path: "go.opentelemetry.io/otel/...", In: []string{"internal/platform/..."}, Why: "tracing"},
		{Path: "net", In: []string{"internal/platform/x"}, IO: false, Why: "disagrees on IO"},
		{Path: "example.com/sdk", In: []string{"internal/platform/x"}, IO: true, Why: "a"},
		{Path: "example.com/sdk", In: []string{"internal/platform/y"}, IO: true, Why: "b"},
	}}
	m := Merge(gen, own)
	var paths []string
	for _, l := range m.Libraries {
		paths = append(paths, l.Path)
	}
	want := []string{"os", "go.opentelemetry.io/otel/...", "net", "net", "example.com/sdk", "example.com/sdk"}
	if !slices.Equal(paths, want) {
		t.Fatalf("paths = %q, want %q", paths, want)
	}
	os := m.Libraries[0]
	if !slices.Equal(os.In, []string{"internal/root", "internal/modules/*/internal/adapter/gateway/files"}) ||
		!slices.Equal(os.Tests, []string{"test/..."}) ||
		os.Why != "the root reads the environment; uploads go through temp files" {
		t.Errorf("merged os = %+v", os)
	}
	if otel := m.Libraries[1]; len(otel.In) != 1 || otel.Why != "tracing" {
		t.Errorf("merged otel = %+v", otel)
	}
	if len(gen.Libraries[0].In) != 1 || len(own.Libraries[0].In) != 2 {
		t.Errorf("Merge changed its arguments: %+v %+v", gen.Libraries[0], own.Libraries[0])
	}
	m.Libraries[0].In[0] = "changed"
	if gen.Libraries[0].In[0] != "internal/root" {
		t.Error("the merged entry shares its In with an argument")
	}
}
