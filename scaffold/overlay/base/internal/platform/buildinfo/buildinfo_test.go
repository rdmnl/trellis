package buildinfo

import (
	"runtime/debug"
	"testing"
)

func build(version string, settings ...string) func() (*debug.BuildInfo, bool) {
	return func() (*debug.BuildInfo, bool) {
		b := &debug.BuildInfo{Main: debug.Module{Version: version}}
		for i := 0; i < len(settings); i += 2 {
			b.Settings = append(b.Settings, debug.BuildSetting{Key: settings[i], Value: settings[i+1]})
		}
		return b, true
	}
}

func TestRead(t *testing.T) {
	vcs := []string{"vcs.revision", "abc123def4567890", "vcs.time", "2026-12-01T10:00:00Z", "vcs.modified", "false"}
	for _, tc := range []struct {
		name      string
		readBuild func() (*debug.BuildInfo, bool)
		linked    string
		want      string
		release   string
	}{
		{"a tag", build("v1.4.2", vcs...), "", "v1.4.2 (commit abc123def456, 2026-12-01T10:00:00Z)", "v1.4.2"},
		{"uncommitted changes", build("v1.4.3-0.20261201100000-abc123def456+dirty", "vcs.revision", "abc123def4567890", "vcs.modified", "true"), "",
			"v1.4.3-0.20261201100000-abc123def456+dirty (commit abc123def456, modified)", "v1.4.3-0.20261201100000-abc123def456+dirty"},
		{"no git", build(Unknown), "", "(devel)", ""},
		{"no build information", func() (*debug.BuildInfo, bool) { return nil, false }, "", "(devel)", ""},
		{"set at link time", build(Unknown), "v2.0.0", "v2.0.0", "v2.0.0"},
		{"link time wins", build("v1.4.2", vcs...), "v2.0.0", "v2.0.0 (commit abc123def456, 2026-12-01T10:00:00Z)", "v2.0.0"},
	} {
		info := read(tc.readBuild, tc.linked)
		if got := info.String(); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
		if got := info.Release(); got != tc.release {
			t.Errorf("%s: Release %q, want %q", tc.name, got, tc.release)
		}
	}
}
