package paths

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// Base is one of the four base folders of Sandpit.
type Base struct {
	// Name is the name of the folder in the documentation: config, data,
	// state or runtime.
	Name string
	Dir  string
	// Env is the variable that replaces the folder.
	Env string
	// own is the names of the files and the folders that Sandpit makes in
	// the folder, as patterns of filepath.Match.
	own []string
}

// Bases returns the base folders of p.
//
// Keep the names of the files and the folders up to date: "sandpit
// uninstall" removes only these from a folder that the user chose, and a
// test compares them with the table in docs/configuration.md.
func (p Paths) Bases() []Base {
	return []Base{
		{Name: "config", Dir: p.ConfigDir, Env: "SANDPIT_CONFIG_DIR", own: []string{
			"settings.yaml", ".settings.yaml.lock", "policy.yaml", "ca.pem", "secrets.json", "secrets.json.lock", "secrets-index.json",
			"custom-secrets.json", "secret-helpers.json", "env-trust.json", "desktop.yaml", "hooks", "tokens.json",
			"hosts.yaml", "host-secrets.json", "host-secrets.json.lock", "host-secrets-index.json",
			"mcp.yaml", "kit-grants.json", "helpers", "ssh", "agents",
		}},
		{Name: "data", Dir: p.DataDir, Env: "SANDPIT_DATA_DIR", own: []string{
			"templates", "sandboxes", "mirror", "remote-tls", "import", "daemon-id", "kit-builds.json",
			"volumes", "host-mounts", "plugins", "skills", "builds", "layout.json", "agent-versions.json",
			"history", "usage", "checkpoints", "package-caches", "tasks",
		}},
		{Name: "state", Dir: p.StateDir, Env: "SANDPIT_STATE_DIR", own: []string{
			"audit.jsonl", "audit.jsonl.*", "sandpitd.log", "sandpitd.log.*", "sandboxes", "plugins",
			"version-check.json", "oauth-placeholders.json", "org-policy.json", "daemon-start.lock",
			"desktop-update.json", "desktop-folders.json", "update-check.json", ".update-check-*", "updates", "cli-shown.json", "setup",
			"agent-builds", "guard", "notifications.json",
		}},
		{Name: "runtime", Dir: p.RuntimeDir, Env: "SANDPIT_RUNTIME_DIR", own: []string{
			"sandpitd.sock", "sandpitd-remote.sock", "sandpitd.pid", "sb", "build", "kit-tmpfs",
			"kit-build-*.lock", "template-build-*.lock", "env-*.lock",
		}},
	}
}

// Owns tells if Sandpit makes the file or the folder name in b. It also
// knows the locks and the temporary files of a write that stopped.
func (b Base) Owns(name string) bool {
	if name == "sandpitd.lock" {
		return true
	}
	if rest, ok := strings.CutPrefix(name, "."); ok {
		if i := strings.LastIndex(rest, ".tmp"); i > 0 {
			name = rest[:i]
		}
	}
	return slices.ContainsFunc(b.own, func(pattern string) bool {
		ok, err := filepath.Match(pattern, name)
		return err == nil && ok
	})
}

// Whole tells if Sandpit made the folder itself, so that nothing else is in
// it: no variable names it (getenv reads the variables), and its name is one
// that Default gives.
func (b Base) Whole(getenv func(string) string) bool {
	if getenv(b.Env) != "" || !filepath.IsAbs(b.Dir) {
		return false
	}
	dir := filepath.Clean(b.Dir)
	name := strings.ToLower(filepath.Base(dir))
	if runtime.GOOS == "windows" {
		return name == "sp" || strings.EqualFold(filepath.Base(filepath.Dir(dir)), "sandpit")
	}
	return name == "sandpit" || strings.HasPrefix(name, "sandpit-") && b.Name == "runtime"
}

// Standard returns the folders of the user when no SANDPIT_*_DIR variable is
// set. The daemon that starts at login uses them.
func Standard() (Paths, error) {
	return defaultPaths(func(name string) string {
		if strings.HasPrefix(name, "SANDPIT_") {
			return ""
		}
		return os.Getenv(name)
	})
}
