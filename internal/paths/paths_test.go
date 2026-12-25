//go:build unix

package paths

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// otherUID is a user that is not the test user, for the tests as root.
const otherUID = 30033

func wantUnsafe(t *testing.T, err error, reason string) {
	t.Helper()
	var ue *UnsafeDirError
	if !errors.As(err, &ue) || !strings.Contains(ue.Reason, reason) {
		t.Fatalf("error %v, want an UnsafeDirError that %s", err, reason)
	}
	if ue.Hint() == "" {
		t.Error("no hint")
	}
}

func TestCheckRuntimeDir(t *testing.T) {
	base := t.TempDir()
	// A folder that does not exist passes: no daemon listens in it.
	if err := CheckRuntimeDir(filepath.Join(base, "none")); err != nil {
		t.Errorf("missing folder: %v", err)
	}
	mine := filepath.Join(base, "mine")
	if err := os.Mkdir(mine, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CheckRuntimeDir(mine); err != nil {
		t.Errorf("own folder: %v", err)
	}
	if err := CheckRuntimeDir(mine + "/"); err != nil {
		t.Errorf("own folder with a slash: %v", err)
	}
	// Read access for others is no risk; write access is.
	if err := os.Chmod(mine, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := CheckRuntimeDir(mine); err != nil {
		t.Errorf("mode 0755: %v", err)
	}
	if err := os.Chmod(mine, 0o777); err != nil {
		t.Fatal(err)
	}
	wantUnsafe(t, CheckRuntimeDir(mine), "can be changed by other users")
	if err := os.Chmod(mine, 0o700); err != nil {
		t.Fatal(err)
	}
	// A link, also a link to an own folder, can change later.
	link := filepath.Join(base, "link")
	if err := os.Symlink(mine, link); err != nil {
		t.Fatal(err)
	}
	wantUnsafe(t, CheckRuntimeDir(link), "symbolic link")
	wantUnsafe(t, CheckRuntimeDir(link+"/"), "symbolic link")
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	wantUnsafe(t, CheckRuntimeDir(file), "not a folder")
}

// A runtime folder that another user made first, for example
// /tmp/sandpit-<uid>, is refused by the SDK check and by the daemon.
func TestRuntimeDirOfAnotherUser(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("needs root to make a folder of another user")
	}
	dir := filepath.Join(t.TempDir(), "sandpit-1000")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(dir, otherUID, otherUID); err != nil {
		t.Fatal(err)
	}
	wantUnsafe(t, CheckRuntimeDir(dir), "belongs to another user (uid "+strconv.Itoa(otherUID)+")")
	// The daemon of that user can use the folder.
	var ue *UnsafeDirError
	if !errors.As(CheckRuntimeDir(dir), &ue) || strings.Contains(ue.Hint(), "Remove") || !strings.Contains(ue.Hint(), "no sudo") {
		t.Errorf("hint for root: %v", ue)
	}
	// Another user made the folder of root in the temporary folder.
	squat := filepath.Join(t.TempDir(), "sandpit-0")
	if err := errors.Join(os.Mkdir(squat, 0o755), os.Chown(squat, otherUID, otherUID)); err != nil {
		t.Fatal(err)
	}
	if !errors.As(CheckRuntimeDir(squat), &ue) || !strings.Contains(ue.Hint(), "Remove "+squat) || strings.Contains(ue.Hint(), "owner") {
		t.Errorf("hint for the folder of root: %q", ue.Hint())
	}
	p := testPaths(t, dir)
	err := p.Ensure()
	wantUnsafe(t, err, "belongs to another user")
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o755 || fi.Sys().(*syscall.Stat_t).Uid != otherUID {
		t.Errorf("Ensure changed the folder of the other user: %v %v", fi, err)
	}
}

func testPaths(t *testing.T, runtime string) Paths {
	base := t.TempDir()
	return Paths{
		ConfigDir:  filepath.Join(base, "config"),
		DataDir:    filepath.Join(base, "data"),
		StateDir:   filepath.Join(base, "state"),
		RuntimeDir: runtime,
	}
}

func TestEnsureRuntimeDir(t *testing.T) {
	base := t.TempDir()
	// A new folder gets mode 0700, also in a new parent folder.
	p := testPaths(t, filepath.Join(base, "a", "run"))
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(p.RuntimeDir); err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("runtime folder %v, %v", fi, err)
	}
	// An own folder that others can read gets mode 0700.
	if err := os.Chmod(p.RuntimeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Lstat(p.RuntimeDir); fi.Mode().Perm() != 0o700 {
		t.Errorf("mode %v", fi.Mode())
	}
	// A symbolic link to an own folder is refused: in /tmp, its owner can
	// point it to another folder later.
	target := filepath.Join(base, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	wantUnsafe(t, testPaths(t, link).Ensure(), "symbolic link")
	// A link to nowhere is refused, and Ensure makes no folder through it.
	dangling := filepath.Join(base, "dangling")
	if err := os.Symlink(filepath.Join(base, "nowhere"), dangling); err != nil {
		t.Fatal(err)
	}
	wantUnsafe(t, testPaths(t, dangling).Ensure(), "symbolic link")
	if _, err := os.Lstat(filepath.Join(base, "nowhere")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Ensure made the target of the link: %v", err)
	}
	// A folder that others can write to is refused.
	open := filepath.Join(base, "open")
	if err := os.Mkdir(open, 0o777); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o777); err != nil {
		t.Fatal(err)
	}
	wantUnsafe(t, testPaths(t, open).Ensure(), "can be changed by other users")
}

func TestMacRuntimeDir(t *testing.T) {
	// The longest home folder: the socket paths of a sandbox have 103
	// bytes.
	longest := "/Users/" + strings.Repeat("a", 42)
	for home, want := range map[string]string{
		"/Users/me":   "/Users/me/.sandpit/run",
		longest:       longest + "/.sandpit/run",
		longest + "a": "",
	} {
		if got := macRuntimeDir(home); got != want {
			t.Errorf("macRuntimeDir(%q) = %q, want %q", home, got, want)
		}
	}
}

// On macOS, an earlier version had the runtime folder in the temporary
// folder. A daemon or a sandbox of that version can still run after an
// update.
func TestEarlierRuntimeDirs(t *testing.T) {
	t.Setenv("SANDPIT_RUNTIME_DIR", "")
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("HOME", "/Users/me")
	oldBase, oldMac := userRuntimeBase, isMac
	userRuntimeBase, isMac = t.TempDir(), true
	defer func() { userRuntimeBase, isMac = oldBase, oldMac }()
	name := "sandpit-" + strconv.Itoa(os.Getuid())

	t.Setenv("TMPDIR", "/var/folders/ab/T")
	p, err := Default()
	if err != nil || p.RuntimeDir != "/Users/me/.sandpit/run" {
		t.Fatalf("runtime folder %q, %v", p.RuntimeDir, err)
	}
	if want := []string{"/var/folders/ab/T/" + name, "/tmp/" + name}; !slices.Equal(p.Earlier, want) {
		t.Errorf("earlier folders %q, want %q", p.Earlier, want)
	}
	if got, want := p.EarlierSandboxRuntimeDirs("ab12"), []string{"/var/folders/ab/T/" + name + "/sb/ab12", "/tmp/" + name + "/sb/ab12"}; !slices.Equal(got, want) {
		t.Errorf("earlier folders of a sandbox %q, want %q", got, want)
	}
	// A login with SSH can have no TMPDIR.
	t.Setenv("TMPDIR", "")
	if p, _ := Default(); !slices.Equal(p.Earlier, []string{"/tmp/" + name}) {
		t.Errorf("no TMPDIR: earlier folders %q", p.Earlier)
	}
	// The user chose the folder, or the default did not change.
	t.Setenv("SANDPIT_RUNTIME_DIR", "/r")
	if p, _ := Default(); p.Earlier != nil {
		t.Errorf("SANDPIT_RUNTIME_DIR: earlier folders %q", p.Earlier)
	}
	t.Setenv("SANDPIT_RUNTIME_DIR", "")
	isMac = false
	if p, _ := Default(); p.Earlier != nil || p.RuntimeDir != "/tmp/"+name {
		t.Errorf("Linux: runtime folder %q, earlier folders %q", p.RuntimeDir, p.Earlier)
	}
}

// With no XDG_RUNTIME_DIR, the runtime folder is in /run/user/<uid> when
// that folder is safe, else in the home folder on macOS, else in the temp
// folder.
func TestDefaultRuntimeFallback(t *testing.T) {
	t.Setenv("SANDPIT_RUNTIME_DIR", "")
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("HOME", t.TempDir())
	old := userRuntimeBase
	userRuntimeBase = t.TempDir()
	defer func() { userRuntimeBase = old }()
	tmp := filepath.Join(os.TempDir(), "sandpit-"+strconv.Itoa(os.Getuid()))
	if d := macRuntimeDir(os.Getenv("HOME")); runtime.GOOS == "darwin" && d != "" {
		tmp = d
	}

	p, err := Default()
	if err != nil || p.RuntimeDir != tmp {
		t.Fatalf("no /run/user folder: %q, %v; want %q", p.RuntimeDir, err, tmp)
	}
	login := filepath.Join(userRuntimeBase, strconv.Itoa(os.Getuid()))
	if err := os.Mkdir(login, 0o700); err != nil {
		t.Fatal(err)
	}
	if p, _ := Default(); p.RuntimeDir != filepath.Join(login, "sandpit") {
		t.Errorf("runtime folder %q, want %q", p.RuntimeDir, filepath.Join(login, "sandpit"))
	}
	if err := os.Chmod(login, 0o777); err != nil {
		t.Fatal(err)
	}
	if p, _ := Default(); p.RuntimeDir != tmp {
		t.Errorf("open /run/user folder: %q, want %q", p.RuntimeDir, tmp)
	}
	// XDG_RUNTIME_DIR and SANDPIT_RUNTIME_DIR win.
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/x")
	if p, _ := Default(); p.RuntimeDir != "/run/user/x/sandpit" {
		t.Errorf("XDG_RUNTIME_DIR: %q", p.RuntimeDir)
	}
	t.Setenv("SANDPIT_RUNTIME_DIR", "/r")
	if p, _ := Default(); p.RuntimeDir != "/r" {
		t.Errorf("SANDPIT_RUNTIME_DIR: %q", p.RuntimeDir)
	}
}

func TestLockFiles(t *testing.T) {
	p := Paths{ConfigDir: "/c", DataDir: "/d/", StateDir: "/c", RuntimeDir: "/r"}
	got := p.LockFiles()
	if len(got) != 2 || got[0] != "/d/sandpitd.lock" || got[1] != "/c/sandpitd.lock" {
		t.Errorf("lock files %q", got)
	}
}

func TestCustomSecretsAndDisksPaths(t *testing.T) {
	p := Paths{ConfigDir: "/c", DataDir: "/d/", StateDir: "/s", RuntimeDir: "/r"}
	for _, tc := range []struct{ name, got, want string }{
		{"CustomSecretsFile", p.CustomSecretsFile(), "/c/custom-secrets.json"},
		{"TemplateDisksDir", p.TemplateDisksDir(), "/d/templates/disks"},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %q, want %q", tc.name, tc.got, tc.want)
		}
	}
}

// The new files follow the folders of Default: the XDG variables, then
// the SANDPIT_*_DIR overrides.
func TestCustomSecretsAndDisksPathsDefault(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, k := range []string{"SANDPIT_CONFIG_DIR", "SANDPIT_DATA_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME"} {
		t.Setenv(k, "")
	}
	for _, tc := range []struct {
		env          map[string]string
		custom, disk string
	}{
		{nil, filepath.Join(home, ".config/sandpit/custom-secrets.json"), filepath.Join(home, ".local/share/sandpit/templates/disks")},
		{map[string]string{"XDG_CONFIG_HOME": "/xc", "XDG_DATA_HOME": "/xd"}, "/xc/sandpit/custom-secrets.json", "/xd/sandpit/templates/disks"},
		{map[string]string{"XDG_CONFIG_HOME": "/xc", "SANDPIT_CONFIG_DIR": "/sc", "SANDPIT_DATA_DIR": "/sd"}, "/sc/custom-secrets.json", "/sd/templates/disks"},
	} {
		for k, v := range tc.env {
			t.Setenv(k, v)
		}
		p, err := Default()
		if err != nil {
			t.Fatal(err)
		}
		if got := p.CustomSecretsFile(); got != tc.custom {
			t.Errorf("%v: CustomSecretsFile = %q, want %q", tc.env, got, tc.custom)
		}
		if got := p.TemplateDisksDir(); got != tc.disk {
			t.Errorf("%v: TemplateDisksDir = %q, want %q", tc.env, got, tc.disk)
		}
		for k := range tc.env {
			t.Setenv(k, "")
		}
	}
}

func TestOAuthMirrorEnvDesktopPaths(t *testing.T) {
	p := Paths{ConfigDir: "/c", DataDir: "/d/", StateDir: "/s/", RuntimeDir: "/r"}
	for _, tc := range []struct{ name, got, want string }{
		{"OAuthStateFile", p.OAuthStateFile(), "/s/oauth-placeholders.json"},
		{"NotificationsFile", p.NotificationsFile(), "/s/notifications.json"},
		{"MirrorDir", p.MirrorDir(), "/d/mirror"},
		{"EnvTrustFile", p.EnvTrustFile(), "/c/env-trust.json"},
		{"DesktopSettingsFile", p.DesktopSettingsFile(), "/c/desktop.yaml"},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %q, want %q", tc.name, tc.got, tc.want)
		}
	}
}

// The new files follow the folders of Default: the XDG variables, then
// the SANDPIT_*_DIR overrides.
func TestOAuthMirrorEnvDesktopPathsDefault(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, k := range []string{"SANDPIT_CONFIG_DIR", "SANDPIT_DATA_DIR", "SANDPIT_STATE_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"} {
		t.Setenv(k, "")
	}
	for _, tc := range []struct {
		env                          map[string]string
		oauth, mirror, env2, desktop string
	}{
		{nil, filepath.Join(home, ".local/state/sandpit/oauth-placeholders.json"), filepath.Join(home, ".local/share/sandpit/mirror"),
			filepath.Join(home, ".config/sandpit/env-trust.json"), filepath.Join(home, ".config/sandpit/desktop.yaml")},
		{map[string]string{"XDG_CONFIG_HOME": "/xc", "XDG_DATA_HOME": "/xd", "XDG_STATE_HOME": "/xs"},
			"/xs/sandpit/oauth-placeholders.json", "/xd/sandpit/mirror", "/xc/sandpit/env-trust.json", "/xc/sandpit/desktop.yaml"},
		{map[string]string{"XDG_STATE_HOME": "/xs", "SANDPIT_CONFIG_DIR": "/sc", "SANDPIT_DATA_DIR": "/sd", "SANDPIT_STATE_DIR": "/ss"},
			"/ss/oauth-placeholders.json", "/sd/mirror", "/sc/env-trust.json", "/sc/desktop.yaml"},
	} {
		for k, v := range tc.env {
			t.Setenv(k, v)
		}
		p, err := Default()
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range []struct{ name, got, want string }{
			{"OAuthStateFile", p.OAuthStateFile(), tc.oauth},
			{"MirrorDir", p.MirrorDir(), tc.mirror},
			{"EnvTrustFile", p.EnvTrustFile(), tc.env2},
			{"DesktopSettingsFile", p.DesktopSettingsFile(), tc.desktop},
		} {
			if f.got != f.want {
				t.Errorf("%v: %s = %q, want %q", tc.env, f.name, f.got, f.want)
			}
		}
		for k := range tc.env {
			t.Setenv(k, "")
		}
	}
}

// The files and folders of the remote host, MCP, kits, organisation
// policy, credential helpers, plug-ins and the editor integration.
func TestRemoteKitOrgPaths(t *testing.T) {
	p := Paths{ConfigDir: "/c", DataDir: "/d/", StateDir: "/s/", RuntimeDir: "/r"}
	for _, tc := range []struct{ name, got, want string }{
		{"TokensFile", p.TokensFile(), "/c/tokens.json"},
		{"RemoteSocket", p.RemoteSocket(), "/r/sandpitd-remote.sock"},
		{"RemoteTLSDir", p.RemoteTLSDir(), "/d/remote-tls"},
		{"HostsFile", p.HostsFile(), "/c/hosts.yaml"},
		{"ImportDir", p.ImportDir(), "/d/import"},
		{"CheckpointsDir", p.CheckpointsDir(), "/d/checkpoints"},
		{"SandboxCheckpointsDir", p.SandboxCheckpointsDir("sb-1"), "/d/checkpoints/sb-1"},
		{"DaemonIDFile", p.DaemonIDFile(), "/d/daemon-id"},
		{"MCPFile", p.MCPFile(), "/c/mcp.yaml"},
		{"KitGrantsFile", p.KitGrantsFile(), "/c/kit-grants.json"},
		{"SkillsDir", p.SkillsDir(), "/d/skills"},
		{"KitBuildsFile", p.KitBuildsFile(), "/d/kit-builds.json"},
		{"AgentVersionsFile", p.AgentVersionsFile(), "/d/agent-versions.json"},
		{"BuildsDir", p.BuildsDir(), "/d/builds"},
		{"VolumesDir", p.VolumesDir(), "/d/volumes"},
		{"HostMountsDir", p.HostMountsDir(), "/d/host-mounts"},
		{"OrgPolicyStateFile", p.OrgPolicyStateFile(), "/s/org-policy.json"},
		{"SecretHelpersFile", p.SecretHelpersFile(), "/c/secret-helpers.json"},
		{"CredentialHelpersDir", p.CredentialHelpersDir(), "/c/helpers"},
		{"PluginsDir", p.PluginsDir(), "/d/plugins"},
		{"EditorSSHDir", p.EditorSSHDir(), "/c/ssh"},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %q, want %q", tc.name, tc.got, tc.want)
		}
	}
	// The kit grants and the helper references are trust data and secret
	// indexes, like env-trust.json and secrets-index.json: they are in the
	// config folder, not in the data folder.
	for _, f := range []string{p.KitGrantsFile(), p.SecretHelpersFile(), p.EnvTrustFile(), p.SecretsIndexFile()} {
		if filepath.Dir(f) != filepath.Clean(p.ConfigDir) {
			t.Errorf("%s is not in the config folder", f)
		}
	}
	// The remote socket is next to the API socket, and is another file.
	if filepath.Dir(p.RemoteSocket()) != filepath.Dir(p.Socket()) || p.RemoteSocket() == p.Socket() {
		t.Errorf("remote socket %s, API socket %s", p.RemoteSocket(), p.Socket())
	}
}

// The new files follow the folders of Default: the XDG variables, then
// the SANDPIT_*_DIR overrides.
func TestRemoteKitOrgPathsDefault(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, k := range []string{"SANDPIT_CONFIG_DIR", "SANDPIT_DATA_DIR", "SANDPIT_STATE_DIR", "SANDPIT_RUNTIME_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR"} {
		t.Setenv(k, "")
	}
	for _, tc := range []struct {
		env                              map[string]string
		tokens, tls, org, remote, grants string
	}{
		{map[string]string{"XDG_RUNTIME_DIR": "/xr"}, filepath.Join(home, ".config/sandpit/tokens.json"), filepath.Join(home, ".local/share/sandpit/remote-tls"),
			filepath.Join(home, ".local/state/sandpit/org-policy.json"), "/xr/sandpit/sandpitd-remote.sock", filepath.Join(home, ".config/sandpit/kit-grants.json")},
		{map[string]string{"XDG_CONFIG_HOME": "/xc", "XDG_DATA_HOME": "/xd", "XDG_STATE_HOME": "/xs", "XDG_RUNTIME_DIR": "/xr"},
			"/xc/sandpit/tokens.json", "/xd/sandpit/remote-tls", "/xs/sandpit/org-policy.json", "/xr/sandpit/sandpitd-remote.sock", "/xc/sandpit/kit-grants.json"},
		{map[string]string{"XDG_CONFIG_HOME": "/xc", "SANDPIT_CONFIG_DIR": "/sc", "SANDPIT_DATA_DIR": "/sd", "SANDPIT_STATE_DIR": "/ss", "SANDPIT_RUNTIME_DIR": "/sr"},
			"/sc/tokens.json", "/sd/remote-tls", "/ss/org-policy.json", "/sr/sandpitd-remote.sock", "/sc/kit-grants.json"},
	} {
		for k, v := range tc.env {
			t.Setenv(k, v)
		}
		p, err := Default()
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range []struct{ name, got, want string }{
			{"TokensFile", p.TokensFile(), tc.tokens},
			{"RemoteTLSDir", p.RemoteTLSDir(), tc.tls},
			{"OrgPolicyStateFile", p.OrgPolicyStateFile(), tc.org},
			{"RemoteSocket", p.RemoteSocket(), tc.remote},
			{"KitGrantsFile", p.KitGrantsFile(), tc.grants},
		} {
			if f.got != f.want {
				t.Errorf("%v: %s = %q, want %q", tc.env, f.name, f.got, f.want)
			}
		}
		for k := range tc.env {
			t.Setenv(k, "")
		}
	}
}

// The organisation policy folder of each system.
func TestOrgPolicyDirFor(t *testing.T) {
	for _, tc := range []struct{ goos, programData, want string }{
		{"linux", "", "/etc/sandpit/org-policy"},
		{"linux", `C:\ProgramData`, "/etc/sandpit/org-policy"},
		{"freebsd", "", "/etc/sandpit/org-policy"},
		{"openbsd", "", "/etc/sandpit/org-policy"},
		{"darwin", "", "/Library/Application Support/Sandpit/org-policy"},
		{"windows", `C:\ProgramData`, `C:\ProgramData\Sandpit\org-policy`},
		{"windows", `D:\Data\`, `D:\Data\Sandpit\org-policy`},
		{"windows", "", `C:\ProgramData\Sandpit\org-policy`},
	} {
		if got := orgPolicyDirFor(tc.goos, tc.programData); got != tc.want {
			t.Errorf("orgPolicyDirFor(%q, %q) = %q, want %q", tc.goos, tc.programData, got, tc.want)
		}
	}
}

// OrgPolicyDir reads SANDPIT_ORG_POLICY_DIR only in a test build (-tags
// e2e). A release build ignores it, so that the user cannot move the
// organisation policy away from the daemon.
func TestOrgPolicyDir(t *testing.T) {
	want := orgPolicyDirFor(runtime.GOOS, "")
	t.Setenv("SANDPIT_ORG_POLICY_DIR", "")
	if got := OrgPolicyDir(); got != want {
		t.Errorf("OrgPolicyDir = %q, want %q", got, want)
	}
	dir := t.TempDir()
	t.Setenv("SANDPIT_ORG_POLICY_DIR", dir)
	got := OrgPolicyDir()
	switch {
	case orgPolicyDirFromEnv && got != dir:
		t.Errorf("test build: OrgPolicyDir = %q, want %q", got, dir)
	case !orgPolicyDirFromEnv && got != want:
		t.Errorf("release build: OrgPolicyDir = %q, want %q; the variable must not change it", got, want)
	}
	// A relative path never counts.
	t.Setenv("SANDPIT_ORG_POLICY_DIR", "org-policy")
	if got := OrgPolicyDir(); got != want {
		t.Errorf("relative variable: OrgPolicyDir = %q, want %q", got, want)
	}
}

// The remote socket on Windows is a named pipe next to the pipe of the
// API, with the same hash of the runtime folder.
func TestRemotePipeName(t *testing.T) {
	const sid = "S-1-5-21-1-2-3-1001"
	api := PipeName(sid, `C:\Users\me\AppData\Local\sandpit\run`)
	remote := RemotePipeName(sid, `C:\Users\me\AppData\Local\sandpit\run`)
	if !strings.HasPrefix(remote, `\\.\pipe\sandpitd-remote-`+sid+"-") {
		t.Fatalf("remote pipe %q", remote)
	}
	if strings.TrimPrefix(remote, `\\.\pipe\sandpitd-remote-`) != strings.TrimPrefix(api, `\\.\pipe\sandpitd-`) {
		t.Errorf("remote pipe %q and API pipe %q have different hashes", remote, api)
	}
	if RemotePipeName(sid, `c:\users\me\appdata\local\sandpit\run`) != remote {
		t.Error("the case of the runtime folder changes the remote pipe")
	}
	if RemotePipeName(sid, `D:\run`) == remote {
		t.Error("another runtime folder gives the same remote pipe")
	}
}
