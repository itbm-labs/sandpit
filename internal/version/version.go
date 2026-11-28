// Package version holds the build version of the Sandpit binaries.
package version

import "runtime/debug"

// These values are set at build time with -ldflags "-X".
var (
	// Version is the release version, for example "0.1.0".
	Version = "0.1.0-dev"
	// Commit is the Git commit of the build.
	Commit = ""
)

// APIVersion is the major version of the daemon API.
const APIVersion = "v1"

// String returns the version and, if known, the commit.
func String() string {
	c := Commit
	if c == "" {
		if info, ok := debug.ReadBuildInfo(); ok {
			for _, s := range info.Settings {
				if s.Key == "vcs.revision" && len(s.Value) >= 12 {
					c = s.Value[:12]
				}
			}
		}
	}
	if c == "" {
		return Version
	}
	return Version + " (" + c + ")"
}
