package sandbox

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/workspace"
)

// TestShadowPattern checks that a create makes a shadow for each path that a
// pattern matches.
func TestShadowPattern(t *testing.T) {
	te := newTestEnv(t)
	for i, c := range []struct {
		in, paths, files []string
		warn             string
	}{
		{in: []string{".env*"}, paths: []string{".env", ".envs", "config/.env.prod"}, files: []string{".env", "config/.env.prod"}},
		{in: []string{"./.env*"}, paths: []string{".env", ".envs"}, files: []string{".env"}},
		// A path and a pattern for the same file give one shadow.
		{in: []string{".env", "node_modules", ".env*", "*.pem"}, paths: []string{".env", ".envs", "config/.env.prod", "config/key.pem", "node_modules"},
			files: []string{".env", "config/.env.prod", "config/key.pem"}},
		{in: []string{"config/*.pem", "config/.env*"}, paths: []string{"config/.env.prod", "config/key.pem"}, files: []string{"config/.env.prod", "config/key.pem"}},
		// The host has a folder with the name of a pattern.
		{in: []string{"app/[id]"}, paths: []string{"app/[id]"}},
		{in: []string{"*.key"}, warn: "No file of the workspace matches the shadow pattern *.key."},
		// link.env names .env, and linkdir names a folder with no shadow.
		{in: []string{"link*"}, warn: "The symbolic link link.env matches a shadow pattern, but Sandpit does not hide the file .env, which it names."},
		{in: []string{"link.*", ".env"}, paths: []string{".env"}, files: []string{".env"}},
	} {
		ws := shadowWorkspace(t)
		for _, f := range []string{"config/.env.prod", ".env.example", ".envs/key", "app/[id]/page.tsx", "node_modules/pkg/.env"} {
			p := filepath.Join(ws, f)
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		sb := te.create(CreateRequest{Agent: "shell", Name: fmt.Sprintf("p%d", i), Workspace: ws, Shadows: c.in})
		for _, l := range []struct{ got, want []string }{{sb.Shadows, c.paths}, {sb.ShadowFiles, c.files}} {
			var want []string
			for _, p := range l.want {
				want = append(want, guestPath(ws)+"/"+p)
			}
			if !slices.Equal(l.got, want) {
				t.Errorf("%q: %q, want %q", c.in, l.got, want)
			}
		}
		warned := slices.ContainsFunc(sb.Warnings, func(w string) bool { return strings.Contains(w, "shadow pattern") })
		if warned != (c.warn != "") || !strings.Contains(strings.Join(sb.Warnings, "\n"), c.warn) {
			t.Errorf("%q: warnings %q, want %q", c.in, sb.Warnings, c.warn)
		}
	}
}

func TestShadowPatternErrors(t *testing.T) {
	ws := shadowWorkspace(t)
	info := workspace.Info{Path: ws, RealPath: ws}
	for s, want := range map[string]string{
		".env*:file": "is a pattern, so it cannot have :file",
		"!.env*":     "a pattern cannot start with",
		"../*.pem":   "is not in the workspace",
		"/*.pem":     "is not in the workspace",
	} {
		if _, _, xerr := splitShadows([]string{s}, info); xerr == nil || xerr.Code != CodeInvalid || !strings.Contains(xerr.Message, want) {
			t.Errorf("%q: %+v, want an error with %q", s, xerr, want)
		}
	}
	add := func(literal []string, pattern string) *Error {
		t.Helper()
		_, patterns, xerr := splitShadows([]string{pattern}, info)
		if xerr != nil {
			t.Fatal(xerr)
		}
		set, xerr := resolveShadows(literal, info)
		if xerr != nil {
			t.Fatal(xerr)
		}
		_, xerr = set.addMatches(bg, patterns, info)
		return xerr
	}
	if xerr := add([]string{"config/key.pem"}, "conf*"); xerr == nil || !strings.Contains(xerr.Message, "which hides it") {
		t.Errorf("a pattern for the folder of a shadow file: %+v", xerr)
	}
	for i := range maxShadows + 1 {
		if err := os.WriteFile(filepath.Join(ws, fmt.Sprintf("%d.pem", i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if xerr := add(nil, "*.pem"); xerr == nil || xerr.Code != CodeInvalid || !strings.Contains(xerr.Message, "too many shadow paths: 34 (the limit is 32)") {
		t.Errorf("too many files: %+v", xerr)
	}
}

// TestShadowPatternWorktree checks that a pattern looks for the files of the
// new worktree, and that a refused create leaves no worktree.
func TestShadowPatternWorktree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	te := newTestEnv(t)
	repo := shadowWorkspace(t)
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"add", "config"},
		{"-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", "first"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	sb := te.create(CreateRequest{Agent: "claude", Workspace: repo, Worktree: "feature-x", Shadows: []string{"*.pem", ".env*"}})
	wt := guestPath(repo) + ".worktrees/feature-x"
	if want := []string{wt + "/config/key.pem"}; !slices.Equal(sb.Shadows, want) || !slices.Equal(sb.ShadowFiles, want) {
		t.Errorf("shadows %v, files %v", sb.Shadows, sb.ShadowFiles)
	}
	if !strings.Contains(strings.Join(sb.Warnings, "\n"), "matches the shadow pattern .env*.") {
		t.Errorf("warnings %q", sb.Warnings)
	}
	_, err := te.m.Create(bg, CreateRequest{Agent: "claude", Workspace: repo, Worktree: "feature-y", Shadows: []string{"config/key.pem", "con*"}})
	if err == nil || !strings.Contains(err.Error(), "which hides it") {
		t.Errorf("error %v", err)
	}
	if _, err := os.Lstat(repo + ".worktrees/feature-y"); err == nil {
		t.Error("the refused create left its worktree")
	}
}
