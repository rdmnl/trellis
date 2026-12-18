// Package buildinfo says which build the binary is. Go records the version
// (the git tag, or a pseudo-version between tags) and the commit when it
// builds from a git checkout; a build without the .git folder (a Docker
// build that copies only the source, say) sets the version at link time:
//
//	go build -ldflags "-X <module>/internal/platform/buildinfo.version=v1.4.2" ./cmd/<service>
package buildinfo

import (
	"fmt"
	"runtime/debug"
	"strings"
	"time"
)

// version is the version set at link time; when set, it is the build's.
var version string

// Unknown is the version of a build that recorded none: Go's own word for it.
const Unknown = "(devel)"

// Info is a build.
type Info struct {
	// Version is a tag (v1.4.2), a pseudo-version between tags
	// (v1.4.3-0.20261201100000-abc123def456), with +dirty when the checkout
	// had uncommitted changes; or Unknown.
	Version string
	// Revision is the commit, when Go recorded it.
	Revision string
	// Time is the commit's time, when Go recorded it.
	Time time.Time
	// Modified says the checkout had uncommitted changes.
	Modified bool
}

// Read returns the binary's build.
func Read() Info { return read(debug.ReadBuildInfo, version) }

func read(readBuild func() (*debug.BuildInfo, bool), linked string) Info {
	info := Info{Version: Unknown}
	if b, ok := readBuild(); ok {
		if v := b.Main.Version; v != "" {
			info.Version = v
		}
		for _, s := range b.Settings {
			switch s.Key {
			case "vcs.revision":
				info.Revision = s.Value
			case "vcs.time":
				info.Time, _ = time.Parse(time.RFC3339, s.Value) //nolint:errcheck // a malformed time is no time
			case "vcs.modified":
				info.Modified = s.Value == "true"
			}
		}
	}
	if linked != "" {
		info.Version = linked
	}
	return info
}

// Release is the version, or empty when it is Unknown: what names the build
// to a tool that has a default of its own (Sentry's release).
func (i Info) Release() string {
	if i.Version == Unknown {
		return ""
	}
	return i.Version
}

// String is the build as -version prints it: v1.4.2 (commit abc123def456,
// 2026-12-01T10:00:00Z, modified).
func (i Info) String() string {
	var details []string
	if i.Revision != "" {
		details = append(details, "commit "+i.Revision[:min(12, len(i.Revision))])
	}
	if !i.Time.IsZero() {
		details = append(details, i.Time.UTC().Format(time.RFC3339))
	}
	if i.Modified {
		details = append(details, "modified")
	}
	if len(details) == 0 {
		return i.Version
	}
	return fmt.Sprintf("%s (%s)", i.Version, strings.Join(details, ", "))
}
