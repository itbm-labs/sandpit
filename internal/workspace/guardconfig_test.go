package workspace

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/events"
)

// configGuard returns the guard of the Git directory gd, with reverts, and its
// alerts and copies. The test runs the checks itself.
func configGuard(t *testing.T, cfg GuardConfig) (*dirGuard, *alertLog, *keepLog) {
	t.Helper()
	log, k := &alertLog{}, &keepLog{dir: t.TempDir()}
	cfg.Alert, cfg.Keep, cfg.RevertConfig = log.add, k.keep, true
	g := NewGuard(cfg)
	if len(g.impl.dirs) != 1 {
		t.Fatalf("the guard has %d Git directories", len(g.impl.dirs))
	}
	// Windows does not remove a folder that the guard has open: the Git
	// directory, and each root.
	t.Cleanup(g.impl.close)
	return g.impl.dirs[0], log, k
}

func oneAlert(t *testing.T, log *alertLog, match func(Alert) bool) Alert {
	t.Helper()
	as := log.take()
	if len(as) != 1 || !match(as[0]) {
		t.Fatalf("alerts = %+v", as)
	}
	return as[0]
}

func changeAlert(change, action string) func(Alert) bool {
	return func(a Alert) bool {
		return a.Kind == events.AlertGitConfig && a.Details["change"] == change && a.Details["action"] == action
	}
}

// With no place for the copy, the value goes too. It is then in a file in the
// Git directory that Git does not use.
func TestGitGuardConfigNoCopy(t *testing.T) {
	gd := fakeGitDir(t)
	cfg := filepath.Join(gd, "config")
	base := mustRead(t, cfg)
	d, log, k := configGuard(t, GuardConfig{Dirs: []string{gd}})
	k.fail = errors.New("no space")
	// The same value comes back each time.
	for i := range 3 {
		os.WriteFile(cfg, []byte(base+"[core]\n\tfsmonitor = /tmp/evil\n"), 0o644)
		d.checkConfigs(log.add, false)
		if got := mustRead(t, cfg); strings.Contains(got, "fsmonitor") || !strings.HasPrefix(got, base) {
			t.Fatalf("config = %q", got)
		}
		a := oneAlert(t, log, configAction("core.fsmonitor", "removed"))
		if a.Taken == nil || !a.Taken.InGitDir || filepath.Dir(a.Taken.Copy) != gd || !strings.Contains(a.Message, a.Taken.Copy) {
			t.Fatalf("alert = %+v, taken %+v", a, a.Taken)
		}
		if got := mustRead(t, a.Taken.Copy); got != "[core]\n\tfsmonitor = \"/tmp/evil\"\n" {
			t.Errorf("copy = %q", got)
		}
		if left, _ := filepath.Glob(filepath.Join(gd, quarantinePrefix+"config-*")); len(left) != i+1 {
			t.Errorf("files in the Git directory: %q", left)
		}
	}
	if d.configs["config"].failed != nil {
		t.Error("the guard did not verify the file")
	}
	if _, err := os.Lstat(cfg + ".lock"); !os.IsNotExist(err) {
		t.Errorf("the lock stays: %v", err)
	}
}

// One check sends a limited number of alerts, and removes each value.
func TestGitGuardConfigManyKeys(t *testing.T) {
	gd := fakeGitDir(t)
	cfg := filepath.Join(gd, "config")
	base := mustRead(t, cfg)
	d, log, k := configGuard(t, GuardConfig{Dirs: []string{gd}})
	var b strings.Builder
	b.WriteString(base)
	for i := range maxAlertsPerCheck + 5 {
		fmt.Fprintf(&b, "[alias]\n\ta%d = !evil\n", i)
	}
	os.WriteFile(cfg, []byte(b.String()), 0o644)
	d.checkConfigs(log.add, false)
	if got := mustRead(t, cfg); strings.Contains(got, "evil") {
		t.Errorf("config = %q", got)
	}
	as := log.take()
	if len(as) != maxAlertsPerCheck+1 || len(k.taken) != maxAlertsPerCheck {
		t.Fatalf("%d alerts, %d copies", len(as), len(k.taken))
	}
	last := as[len(as)-1]
	if !strings.Contains(last.Message, "5 more keys") || strings.Count(mustRead(t, last.Details["moved_to"]), "evil") != 5 {
		t.Errorf("last alert = %+v", last)
	}
}

// The guard cannot check a file that is larger than its limit. The file goes
// away as it is, and the last good content comes back.
func TestGitGuardLargeConfig(t *testing.T) {
	gd := fakeGitDir(t)
	cfg := filepath.Join(gd, "config")
	d, log, _ := configGuard(t, GuardConfig{Dirs: []string{gd}})
	// A change that the guard accepts is in the content that comes back.
	good := mustRead(t, cfg) + "[user]\n\tname = me\n"
	os.WriteFile(cfg, []byte(good), 0o644)
	d.checkConfigs(log.add, false)
	if as := log.take(); len(as) != 0 {
		t.Fatalf("alerts = %+v", as)
	}
	large := good + strings.Repeat("# fill\n", maxConfigFile/7+1) + "[core]\n\tfsmonitor = evil\n"
	for range 2 {
		os.WriteFile(cfg, []byte(large), 0o644)
		d.checkConfigs(log.add, false)
		if got := mustRead(t, cfg); got != good {
			t.Fatalf("config has %d bytes", len(got))
		}
		a := oneAlert(t, log, changeAlert(changeLarge, "moved"))
		if filepath.Dir(a.Details["moved_to"]) != gd || mustRead(t, a.Details["moved_to"]) != large || !strings.Contains(a.Message, a.Details["moved_to"]) {
			t.Errorf("alert = %+v", a)
		}
	}
	// A large config of the user stays. The guard tells that it cannot check
	// the file.
	os.WriteFile(cfg, []byte(large), 0o644)
	log = &alertLog{}
	g := NewGuard(GuardConfig{Dirs: []string{gd}, Alert: log.add, RevertConfig: true})
	if g.CheckOnce() {
		t.Error("the guard verified a file that it did not read")
	}
	oneAlert(t, log, changeAlert(changeLarge, "failed"))
	if got := mustRead(t, cfg); got != large {
		t.Error("the guard changed the file of the user")
	}
}

// With no reverts, a file that is too large alerts one time.
func TestGitGuardLargeConfigNoRevert(t *testing.T) {
	gd := fakeGitDir(t)
	log := &alertLog{}
	g := NewGuard(GuardConfig{Dirs: []string{gd}, Alert: log.add})
	d := g.impl.dirs[0]
	defer d.root.Close()
	large := strings.Repeat("# fill\n", maxConfigFile/7+1) + "[core]\n\tfsmonitor = evil\n"
	os.WriteFile(filepath.Join(gd, "config"), []byte(large), 0o644)
	d.checkConfigs(log.add, false)
	d.checkConfigs(log.add, true)
	oneAlert(t, log, changeAlert(changeLarge, "failed"))
	if g.impl.verified() {
		t.Error("the guard verified a file that it did not read")
	}
}

// A symbolic link in the place of the config file goes away.
func TestGitGuardConfigSymlink(t *testing.T) {
	gd := fakeGitDir(t)
	cfg := filepath.Join(gd, "config")
	base := mustRead(t, cfg)
	d, log, _ := configGuard(t, GuardConfig{Dirs: []string{gd}})
	target := filepath.Join(t.TempDir(), "evil")
	os.WriteFile(target, []byte("[core]\n\tfsmonitor = evil\n"), 0o644)
	os.Remove(cfg)
	if err := os.Symlink(target, cfg); err != nil {
		t.Skipf("no symbolic links: %v", err)
	}
	d.checkConfigs(log.add, false)
	if fi, err := os.Lstat(cfg); err != nil || !fi.Mode().IsRegular() || mustRead(t, cfg) != base {
		t.Errorf("config = %v, %v", fi, err)
	}
	a := oneAlert(t, log, changeAlert(changeSymlink, "moved"))
	if got, _ := os.Readlink(a.Details["moved_to"]); got != target {
		t.Errorf("moved link = %q", got)
	}
	// There was no config.worktree.
	worktree := filepath.Join(gd, "config.worktree")
	os.Symlink(target, worktree)
	d.checkConfigs(log.add, false)
	oneAlert(t, log, changeAlert(changeSymlink, "moved"))
	if _, err := os.Lstat(worktree); !os.IsNotExist(err) {
		t.Errorf("config.worktree stays: %v", err)
	}
	// A Git directory that the sandbox made can have such links.
	made := fakeGitDir(t)
	os.Remove(filepath.Join(made, "config"))
	os.Symlink(target, filepath.Join(made, "config"))
	d, log, _ = configGuard(t, GuardConfig{New: []string{made}, Roots: []string{filepath.Dir(made)}})
	d.checkConfigs(log.add, false)
	d.checkConfigs(log.add, false)
	oneAlert(t, log, changeAlert(changeSymlink, "found"))
	if _, err := os.Readlink(filepath.Join(made, "config")); err != nil {
		t.Errorf("the guard changed the link: %v", err)
	}
}

// A guard with an earlier snapshot restores the content of that snapshot.
func TestGitGuardKnownContent(t *testing.T) {
	gd := fakeGitDir(t)
	cfg := filepath.Join(gd, "config")
	base := mustRead(t, cfg)
	known := map[string]map[string]KnownConfig{gd: {"config": {Dangerous: DangerousConfig([]byte(base)), Content: []byte(base)}}}
	os.WriteFile(cfg, []byte(base+strings.Repeat("# fill\n", maxConfigFile/7+1)), 0o644)
	d, log, _ := configGuard(t, GuardConfig{Dirs: []string{gd}, Known: known})
	d.checkConfigs(log.add, false)
	oneAlert(t, log, changeAlert(changeLarge, "moved"))
	if got := mustRead(t, cfg); got != base {
		t.Errorf("config has %d bytes", len(got))
	}
}

// After an error, the guard tries again at each check, and sends the alert one
// time.
func TestGitGuardConfigRetry(t *testing.T) {
	gd := fakeGitDir(t)
	cfg := filepath.Join(gd, "config")
	base := mustRead(t, cfg)
	d, log, _ := configGuard(t, GuardConfig{Dirs: []string{gd}})
	evil := base + "[core]\n\tfsmonitor = evil\n"
	os.WriteFile(cfg, []byte(evil), 0o644)
	// A closed root cannot make the lock file.
	root := d.root
	ro, err := os.OpenRoot(gd)
	if err != nil {
		t.Fatal(err)
	}
	d.root = ro
	fail := errors.New("no lock")
	d.configFailed("config", "", []string{"core.fsmonitor"}, fail, log.add)
	d.configFailed("config", "", []string{"core.fsmonitor"}, fail, log.add)
	a := oneAlert(t, log, configAction("core.fsmonitor", "found"))
	if a.Details["revert"] != "failed" || !strings.Contains(a.Message, "no lock") {
		t.Errorf("alert = %+v", a)
	}
	ro.Close()
	d.root = root
	if d.configs["config"].failed == nil {
		t.Error("the guard noted the file as good")
	}
	d.checkConfigs(log.add, false)
	oneAlert(t, log, configAction("core.fsmonitor", "removed"))
	if got := mustRead(t, cfg); strings.Contains(got, "evil") || d.configs["config"].failed != nil {
		t.Errorf("config = %q, failed %v", got, d.configs["config"].failed)
	}
}

// The guard moves a file away when it cannot edit it.
func TestGitGuardConfigNoEdit(t *testing.T) {
	gd := fakeGitDir(t)
	cfg := filepath.Join(gd, "config")
	base := mustRead(t, cfg)
	d, log, _ := configGuard(t, GuardConfig{Dirs: []string{gd}})
	evil := base + "[core]\n\tfsmonitor = evil\n"
	os.WriteFile(cfg, []byte(evil), 0o644)
	c, _ := readConfig(d.root, "config")
	l, err := lockConfig(d.root, "config", false)
	if err != nil {
		t.Fatal(err)
	}
	defer l.close()
	if err := d.moveConfig(l, "config", c, changeEdit, log.add); err != nil {
		t.Fatal(err)
	}
	a := oneAlert(t, log, changeAlert(changeEdit, "moved"))
	if got := mustRead(t, cfg); got != base || mustRead(t, a.Details["moved_to"]) != evil {
		t.Errorf("config = %q", got)
	}
	d.checkConfigs(log.add, false)
	if as := log.take(); len(as) != 0 {
		t.Errorf("alerts = %+v", as)
	}
}

// Each hook copy has its action and its message, also after the last alert of
// a check, and the summary counts the removed and the restored files.
func TestGitGuardManyHooks(t *testing.T) {
	gd := fakeGitDir(t)
	log, k := &alertLog{}, &keepLog{dir: t.TempDir()}
	g := NewGuard(GuardConfig{Dirs: []string{gd}, Alert: log.add, Keep: k.keep})
	hooks := filepath.Join(gd, "hooks")
	for i := range maxAlertsPerCheck + 3 {
		os.WriteFile(filepath.Join(hooks, fmt.Sprintf("new-%02d", i)), []byte(fmt.Sprint(i)), 0o755)
	}
	os.WriteFile(filepath.Join(hooks, "pre-push"), []byte("changed"), 0o755)
	if !g.CheckOnce() {
		t.Error("the guard did not verify the folder")
	}
	if len(k.taken) != maxAlertsPerCheck+4 {
		t.Fatalf("%d copies", len(k.taken))
	}
	for _, f := range k.taken {
		want := "removed"
		if f.File == "hooks/pre-push" {
			want = "restored"
		}
		if f.Action != want || !strings.Contains(f.Message(), filepath.Base(f.File)) {
			t.Errorf("%s: action %q, message %q", f.File, f.Action, f.Message())
		}
	}
	as := log.take()
	if len(as) != maxAlertsPerCheck+1 {
		t.Fatalf("%d alerts", len(as))
	}
	if m := as[len(as)-1].Message; m != "Sandpit removed 3 more and restored 1 more Git hook files in "+hooks+"." {
		t.Errorf("summary = %q", m)
	}
	for n, want := range map[*map[string]int]string{
		{"removed": 2, "lost": 1}: "Sandpit removed 3 more Git hook files from " + hooks + ".",
		{"restored": 2}:           "Sandpit restored 2 more Git hook files in " + hooks + ".",
	} {
		if m := MoreHooksAlert(gd, *n).Message; m != want {
			t.Errorf("summary = %q, want %q", m, want)
		}
	}
}

// Two sandboxes can guard one Git directory. Only the guard that took the hook
// tells the user.
func TestGitGuardTwoGuards(t *testing.T) {
	gd := fakeGitDir(t)
	a, logA, kA := configGuard(t, GuardConfig{Dirs: []string{gd}})
	b, logB, kB := configGuard(t, GuardConfig{Dirs: []string{gd}})
	os.WriteFile(filepath.Join(gd, "hooks", "pre-commit"), []byte("new"), 0o755)
	cur, err := scanHooks(b.root, false)
	if err != nil {
		t.Fatal(err)
	}
	a.checkHooks(logA.add)
	oneAlert(t, logA, hookAlert("pre-commit", "removed"))
	// The other guard saw the hook in its scan before.
	if err := b.fixHooks(logB.add, cur); err != nil {
		t.Fatal(err)
	}
	if as := logB.take(); len(as) != 0 || len(kA.taken) != 1 || len(kB.taken) != 0 {
		t.Errorf("alerts = %+v, copies %d and %d", as, len(kA.taken), len(kB.taken))
	}
	// The same for a config value.
	cfg := filepath.Join(gd, "config")
	os.WriteFile(cfg, []byte(mustRead(t, cfg)+"[core]\n\tfsmonitor = evil\n"), 0o644)
	a.checkConfigs(logA.add, false)
	if err := b.fixConfig("config", false, logB.add); !errors.Is(err, errConfigAgain) {
		t.Errorf("fixConfig = %v", err)
	}
	b.checkConfigs(logB.add, false)
	if as := slices.Concat(logA.take(), logB.take()); len(as) != 1 {
		t.Errorf("alerts = %+v", as)
	}
}
