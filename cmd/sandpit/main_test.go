package main

import (
	"testing"

	"github.com/itbm-labs/sandpit/internal/cli"
)

func TestProgramName(t *testing.T) {
	for _, tc := range []struct {
		goos, argv0 string
		helper      bool
	}{
		{"linux", "/usr/bin/git-remote-sandpit", true},
		{"linux", "/usr/bin/GIT-REMOTE-SANDPIT", false},
		{"linux", "/usr/bin/sandpit", false},
		{"darwin", "git-remote-sandpit", true},
		{"windows", "git-remote-sandpit.exe", true},
		{"windows", "Git-Remote-Sandpit.EXE", true},
		{"windows", "GIT-REMOTE-SANDPIT", true},
		{"windows", "sandpit.exe", false},
	} {
		if got := cli.IsGitRemoteHelper(programName(tc.goos, tc.argv0)); got != tc.helper {
			t.Errorf("%s %q: helper %v, want %v", tc.goos, tc.argv0, got, tc.helper)
		}
	}
}
