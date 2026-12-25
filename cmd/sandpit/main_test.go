package main

import (
	"runtime/debug"
	"slices"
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

// slowModules are modules that need some milliseconds at the start of each
// program that has them, also when the program does not use them. The CLI
// must not import them: each sandpit command would pay for it.
var slowModules = []string{
	"github.com/getkin/kin-openapi",            // imports jsonschema; see pkg/api/spec
	"github.com/santhosh-tekuri/jsonschema/v6", // compiles its own schemas at the start
}

// TestNoSlowModules checks the modules of this test program: they are the
// modules of the CLI.
func TestNoSlowModules(t *testing.T) {
	info, ok := debug.ReadBuildInfo()
	if !ok || !slices.ContainsFunc(info.Deps, func(m *debug.Module) bool { return m.Path == "github.com/spf13/cobra" }) {
		t.Fatalf("the test program has no list of its modules: %v", info)
	}
	for _, m := range info.Deps {
		if slices.Contains(slowModules, m.Path) {
			t.Errorf("the CLI imports the module %s, which makes the start of each command slower", m.Path)
		}
	}
}
