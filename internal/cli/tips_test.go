package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// writeTree makes the files of the map, with their folders, in dir.
func writeTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, data := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestCreateDepsTip checks the tip of a new sandbox in review mode about the
// dependency folders.
func TestCreateDepsTip(t *testing.T) {
	const after = " keeps the dependencies out of the review. It is an option for a new sandbox.\n"
	for _, tc := range []struct {
		name  string
		files map[string]string
		sub   string
		args  []string
		want  string
	}{
		{"node", map[string]string{"package.json": "{}", ".gitignore": "node_modules/\n", ".git/HEAD": ""}, "", nil, "--shadow node_modules"},
		{"two kinds", map[string]string{"package.json": "{}", "pyproject.toml": "", ".gitignore": "node_modules\n.venv\n"}, "", nil, "--shadow node_modules --shadow .venv"},
		{"ignore file of a parent folder", map[string]string{"web/package.json": "{}", ".gitignore": "/web/node_modules\n", ".git/HEAD": ""}, "web", nil, "--shadow node_modules"},
		{"ignore file above the repository", map[string]string{"web/package.json": "{}", ".gitignore": "node_modules\n", "web/.git/HEAD": ""}, "web", nil, ""},
		{"not ignored", map[string]string{"composer.json": "{}", ".gitignore": "*.log\n"}, "", nil, ""},
		{"included again", map[string]string{"package.json": "{}", ".gitignore": "node_modules\n!node_modules\n"}, "", nil, ""},
		{"no project file", map[string]string{".gitignore": "node_modules\n"}, "", nil, ""},
		{"has the shadow", map[string]string{"package.json": "{}", ".gitignore": "node_modules\n"}, "", []string{"--shadow", "node_modules"}, ""},
		{"direct mode", map[string]string{"package.json": "{}", ".gitignore": "node_modules\n"}, "", []string{"--mode", "direct"}, ""},
		{"quiet", map[string]string{"package.json": "{}", ".gitignore": "node_modules\n"}, "", []string{"-q"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.srv.OnCreate = guestShadows(t)
			dir := t.TempDir()
			writeTree(t, dir, tc.files)
			h.mustRun(0, append([]string{"create", "shell", filepath.Join(dir, tc.sub), "--mode", "review"}, tc.args...)...)
			if tc.want == "" {
				if strings.Contains(h.errs(), "Tip:") {
					t.Errorf("stderr %q, want no tip", h.errs())
				}
			} else if !strings.Contains(h.errs(), "Tip: "+tc.want+after) {
				t.Errorf("stderr %q, want the tip for %s", h.errs(), tc.want)
			}
		})
	}
}

// guestShadows gives the sandboxes of the fake daemon guest paths as shadows,
// as the daemon does.
func guestShadows(t *testing.T) func(api.SandboxCreate, *api.Sandbox) {
	return func(req api.SandboxCreate, sb *api.Sandbox) {
		if req.Shadows == nil {
			return
		}
		guest, err := guestPath(*req.Workspace)
		if err != nil {
			t.Error(err)
		}
		list := []string{}
		for _, s := range *req.Shadows {
			list = append(list, guest+"/"+s)
		}
		sb.Shadows = &list
	}
}
