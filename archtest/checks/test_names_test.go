package checks

import "testing"

func TestStripBuildSuffix(t *testing.T) {
	cases := map[string]string{
		"x":             "x",
		"linux":         "linux",
		"x_linux":       "x",
		"x_amd64":       "x",
		"x_linux_amd64": "x",
		"x_y":           "x_y",
		"linux_amd64":   "linux",
		"a_b_windows":   "a_b",
	}
	for in, want := range cases {
		if got := stripBuildSuffix(in); got != want {
			t.Errorf("stripBuildSuffix(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLastElemOfRoot(t *testing.T) {
	r := &Repo{ModPath: "example.com/shared/v2"}
	if got := lastElem(r, &Package{Rel: ".", Path: r.ModPath}); got != "shared" {
		t.Errorf("lastElem(root of %s) = %q, want shared", r.ModPath, got)
	}
}

func TestTestPackagesEntryInArchtestModule(t *testing.T) {
	tables := Tables{Libraries: []Library{{Path: "testing", In: []string{"."}, Why: "Run takes a *testing.T"}}}
	if vs := validateTestCode(archtestModule+"/v3", tables); len(vs) != 0 {
		t.Errorf("the archtest module may allow testing by an entry, got %v", vs)
	}
	if vs := validateTestCode("example.com/other", tables); len(vs) != 1 {
		t.Errorf("another module may not, got %v", vs)
	}
}
