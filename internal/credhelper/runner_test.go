package credhelper

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/hosttest"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

func skipNoUnix(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake helper tests use Unix modes")
	}
}

// getEcho runs the key "echo" of the fake helper and returns what it saw.
func getEcho(t *testing.T, r *Runner) echoed {
	t.Helper()
	v, err := r.Get(context.Background(), "fake", "echo")
	if err != nil {
		t.Fatal(err)
	}
	var e echoed
	if err := json.Unmarshal(v.Data, &e); err != nil {
		t.Fatal(err)
	}
	return e
}

func TestGetKeyNotInArgv(t *testing.T) {
	skipNoUnix(t)
	dir := helperDir(t, "fake")
	r := newTestRunner(Config{Dirs: []string{dir}, Timeout: 20 * time.Second})
	e := getEcho(t, r)
	want := []string{filepath.Join(dir, ProgramName("fake")), VerbGet}
	if !slices.Equal(e.Args, want) {
		t.Errorf("argv = %q, want %q", e.Args, want)
	}
	for _, a := range e.Args {
		if strings.Contains(a, "echo") {
			t.Errorf("argv %q has the key", e.Args)
		}
	}
	if e.Stdin != `{"version":1,"key":"echo"}` {
		t.Errorf("stdin = %q", e.Stdin)
	}
	if e.Dir != dir {
		t.Errorf("working folder = %q, want %q", e.Dir, dir)
	}
}

func TestGetEnvironmentAllowList(t *testing.T) {
	skipNoUnix(t)
	dir := helperDir(t, "fake")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/test")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/tmp/bus")
	t.Setenv("VAULT_ADDR", "https://vault.example.test")
	t.Setenv("SANDPIT_SECRET_TOKEN", "do-not-pass")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "do-not-pass")
	t.Setenv("ANTHROPIC_API_KEY", "do-not-pass")
	r := newTestRunner(Config{
		Dirs:    []string{dir},
		Timeout: 20 * time.Second,
		// A bad name, a duplicate and the marker are ignored.
		PassEnv: []string{"VAULT_ADDR", "NOT_SET_ANYWHERE", "bad-name", "PATH", EnvMarker},
	})
	e := getEcho(t, r)
	got := map[string]string{}
	for _, kv := range e.Env {
		k, v, _ := strings.Cut(kv, "=")
		if _, dup := got[k]; dup {
			t.Errorf("variable %s is twice in the environment", k)
		}
		got[k] = v
	}
	allowed := map[string]bool{"PATH": true, "HOME": true, "XDG_RUNTIME_DIR": true, "DBUS_SESSION_BUS_ADDRESS": true, EnvMarker: true, "VAULT_ADDR": true}
	for k := range got {
		if !allowed[k] {
			t.Errorf("the helper got the variable %s", k)
		}
	}
	for k, want := range map[string]string{
		"HOME":                     home,
		"XDG_RUNTIME_DIR":          "/run/user/test",
		"DBUS_SESSION_BUS_ADDRESS": "unix:path=/tmp/bus",
		"VAULT_ADDR":               "https://vault.example.test",
		EnvMarker:                  "1",
		"PATH":                     os.Getenv("PATH"),
	} {
		if got[k] != want {
			t.Errorf("%s = %q, want %q", k, got[k], want)
		}
	}
}

func TestGetValue(t *testing.T) {
	skipNoUnix(t)
	dir := helperDir(t, "fake")
	r := newTestRunner(Config{Dirs: []string{dir}, Timeout: 20 * time.Second})
	v, err := r.Get(context.Background(), "fake", "op://vault/item/field")
	if err != nil {
		t.Fatal(err)
	}
	if string(v.Data) != "value-of-op://vault/item/field" || !v.ExpiresAt.IsZero() {
		t.Errorf("Get = %q, %v", v.Data, v.ExpiresAt)
	}
	v, err = r.Get(context.Background(), "fake", "expires")
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC); string(v.Data) != "v-expires" || !v.ExpiresAt.Equal(want) {
		t.Errorf("Get = %q, %v", v.Data, v.ExpiresAt)
	}
}

func TestGetExitCodes(t *testing.T) {
	skipNoUnix(t)
	dir := helperDir(t, "fake")
	r := newTestRunner(Config{Dirs: []string{dir}, Timeout: 20 * time.Second})
	tests := []struct {
		key   string
		class error
		code  int
	}{
		{"exit:2", ErrNotFound, 2},
		{"exit:3", ErrNeedsLogin, 3},
		{"exit:4", ErrBadRequest, 4},
		{"exit:1", ErrFailed, 1},
		{"exit:7", ErrFailed, 7},
	}
	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			_, err := r.Get(context.Background(), "fake", tt.key)
			var e *Error
			if !errors.As(err, &e) {
				t.Fatalf("err = %v, want *Error", err)
			}
			if !errors.Is(err, tt.class) || e.Code != tt.code || e.Helper != "fake" || e.Verb != VerbGet {
				t.Fatalf("err = %#v", e)
			}
			if e.Hint == "" {
				t.Error("no hint")
			}
			// The key and stderr never go in the error text.
			msg := err.Error()
			if strings.Contains(msg, tt.key) || strings.Contains(msg, "no luck") {
				t.Errorf("error text %q has the key or stderr", msg)
			}
			if want := "(exit code " + strconv.Itoa(tt.code) + ")"; !strings.Contains(msg, want) {
				t.Errorf("error text %q does not have %q", msg, want)
			}
			// The stderr text for the log has no key and no control
			// characters.
			if !strings.Contains(e.Stderr, "no luck for key [hidden]") || strings.Contains(e.Stderr, tt.key) {
				t.Errorf("Stderr = %q", e.Stderr)
			}
			if strings.ContainsAny(e.Stderr, "\x1b\n") {
				t.Errorf("Stderr %q has control characters", e.Stderr)
			}
		})
	}
}

func TestGetBadOutput(t *testing.T) {
	skipNoUnix(t)
	dir := helperDir(t, "fake")
	r := newTestRunner(Config{Dirs: []string{dir}, Timeout: 20 * time.Second})
	tests := []struct {
		key    string
		reason string
	}{
		{"garbage", "not a JSON object"},
		{"big", "larger than"},
		{"empty", "the value is empty"},
		{"v2", "protocol version 2"},
		{"badvalue", "does not have"},
	}
	for _, tt := range tests {
		t.Run(tt.key, func(t *testing.T) {
			_, err := r.Get(context.Background(), "fake", tt.key)
			var e *Error
			if !errors.As(err, &e) || !errors.Is(err, ErrBadOutput) {
				t.Fatalf("err = %v, want ErrBadOutput", err)
			}
			if !strings.Contains(e.Reason, tt.reason) {
				t.Errorf("reason = %q, want %q", e.Reason, tt.reason)
			}
			for _, s := range []string{err.Error(), e.Stderr, e.Detail} {
				if strings.Contains(s, "ZQXJ") || strings.Contains(s, "s3cr3t-value-xyz") || strings.Contains(s, "xxxx") {
					t.Errorf("error part %q has output of the helper", s)
				}
			}
		})
	}
	// The value of an output that the parser refuses is removed from
	// stderr.
	_, err := r.Get(context.Background(), "fake", "badvalue")
	var e *Error
	if errors.As(err, &e) && e.Stderr != "the value is [hidden]" {
		t.Errorf("Stderr = %q", e.Stderr)
	}
}

func TestGetTimeout(t *testing.T) {
	skipNoUnix(t)
	dir := helperDir(t, "fake")
	r := newTestRunner(Config{Dirs: []string{dir}, Timeout: time.Second})
	start := time.Now()
	_, err := r.Get(context.Background(), "fake", "sleep")
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v, want ErrTimeout", err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("the call took %s", d)
	}
	var e *Error
	if errors.As(err, &e) && !strings.Contains(e.Hint, "credential_helpers.timeout") {
		t.Errorf("hint = %q", e.Hint)
	}
}

// TestGetTimeoutStopsChildren checks that a timeout stops the programs
// that the helper started too, and that the call does not wait for them.
func TestGetTimeoutStopsChildren(t *testing.T) {
	skipNoUnix(t)
	if runtime.GOOS != "linux" {
		t.Skip("the test reads /proc")
	}
	dir := helperDir(t, "fake")
	home := t.TempDir()
	t.Setenv("HOME", home)
	var b []byte
	// On a busy computer the helper can need more than the first timeout to
	// start its child. Then the test needs a longer one.
	for timeout := 2 * time.Second; len(b) == 0; timeout *= 2 {
		r := newTestRunner(Config{Dirs: []string{dir}, Timeout: timeout})
		start := time.Now()
		_, err := r.Get(context.Background(), "fake", "sleep-child")
		if !errors.Is(err, ErrTimeout) {
			t.Fatalf("err = %v, want ErrTimeout", err)
		}
		if d := time.Since(start); d > timeout+8*time.Second {
			t.Errorf("the call took %s with a timeout of %s", d, timeout)
		}
		b, err = os.ReadFile(filepath.Join(home, "child.pid"))
		if err != nil && timeout > 10*time.Second {
			t.Fatalf("the child did not start: %v", err)
		}
	}
	pid := strings.TrimSpace(string(b))
	deadline := time.Now().Add(5 * time.Second)
	for {
		st, err := os.ReadFile("/proc/" + pid + "/stat")
		// A zombie ("Z") or a dead process is stopped.
		if err != nil || strings.Contains(string(st), ") Z ") || strings.Contains(string(st), ") X ") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the child %s of the helper still runs", pid)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// TestGetExitWithChild checks a helper that exits while its child keeps
// stdout open: the call ends after WaitDelay with the output.
func TestGetExitWithChild(t *testing.T) {
	skipNoUnix(t)
	dir := helperDir(t, "fake")
	t.Setenv("HOME", t.TempDir())
	r := newTestRunner(Config{Dirs: []string{dir}, Timeout: 20 * time.Second})
	start := time.Now()
	v, err := r.Get(context.Background(), "fake", "exit-child")
	if err != nil {
		t.Fatal(err)
	}
	if string(v.Data) != "from-exit-child" {
		t.Errorf("value = %q", v.Data)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("the call took %s", d)
	}
}

func TestGetCancel(t *testing.T) {
	skipNoUnix(t)
	dir := helperDir(t, "fake")
	r := newTestRunner(Config{Dirs: []string{dir}, Timeout: 30 * time.Second})
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	_, err := r.Get(ctx, "fake", "sleep")
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrTimeout) {
		t.Fatalf("err = %v, want the context error", err)
	}
}

func TestGetInvalid(t *testing.T) {
	r := newTestRunner(Config{})
	for _, tt := range []struct{ name, key string }{
		{"Fake", "k"},
		{"-fake", "k"},
		{"../fake", "k"},
		{"fake", ""},
		{"fake", "a\nb"},
		{"fake", strings.Repeat("k", MaxKeyLen+1)},
	} {
		_, err := r.Get(context.Background(), tt.name, tt.key)
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("Get(%q, %q) err = %v, want ErrInvalid", tt.name, tt.key, err)
		}
		if err != nil && tt.key != "" && tt.key != "k" && strings.Contains(err.Error(), tt.key) {
			t.Errorf("error text %q has the key", err)
		}
	}
}

func TestNoHelper(t *testing.T) {
	dir := t.TempDir()
	r := newTestRunner(Config{Dirs: []string{dir, "relative/dir"}})
	_, err := r.Get(context.Background(), "missing", "k")
	var e *Error
	if !errors.As(err, &e) || !errors.Is(err, ErrNoHelper) {
		t.Fatalf("err = %v, want ErrNoHelper", err)
	}
	if !strings.Contains(e.Hint, ProgramName("missing")) || !strings.Contains(e.Detail, dir) {
		t.Errorf("hint = %q, detail = %q", e.Hint, e.Detail)
	}
	if strings.Contains(err.Error(), dir) {
		t.Errorf("error text %q has a host path", err)
	}
	if _, err := r.Find("missing"); !errors.Is(err, ErrNoHelper) {
		t.Errorf("Find err = %v", err)
	}
}

func TestSearchOrder(t *testing.T) {
	skipNoUnix(t)
	first := helperDir(t, "fake")
	second := helperDir(t, "fake", "fake-second")
	r := newTestRunner(Config{Dirs: []string{first}, ExeDir: second, Timeout: 20 * time.Second})
	p, err := r.Find("fake")
	if err != nil || p != filepath.Join(first, ProgramName("fake")) {
		t.Errorf("Find(fake) = %q, %v", p, err)
	}
	// The folder of the daemon binary comes after the folders of the
	// setting.
	p, err = r.Find("fake-second")
	if err != nil || p != filepath.Join(second, ProgramName("fake-second")) {
		t.Errorf("Find(fake-second) = %q, %v", p, err)
	}
	// A symbolic link gives the real path.
	links := t.TempDir()
	if err := os.Symlink(filepath.Join(second, ProgramName("fake-second")), filepath.Join(links, ProgramName("linked"))); err != nil {
		t.Fatal(err)
	}
	r = newTestRunner(Config{Dirs: []string{links}, Timeout: 20 * time.Second})
	p, err = r.Find("linked")
	if err != nil || p != filepath.Join(second, ProgramName("fake-second")) {
		t.Errorf("Find(linked) = %q, %v", p, err)
	}
}

func TestBadOwnershipRefused(t *testing.T) {
	skipNoUnix(t)
	t.Run("file writable by others", func(t *testing.T) {
		dir := t.TempDir()
		p := ownHelper(t, dir, "fake")
		chmod(t, p, 0o757)
		checkUnsafe(t, Config{Dirs: []string{dir}}, "fake", "can write to the helper program")
	})
	t.Run("file writable by the group", func(t *testing.T) {
		dir := t.TempDir()
		p := ownHelper(t, dir, "fake")
		chmod(t, p, 0o775)
		checkUnsafe(t, Config{Dirs: []string{dir}}, "fake", "(mode 0775)")
	})
	t.Run("folder writable by others", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "helpers")
		mkdir(t, dir, 0o755)
		ownHelper(t, dir, "fake")
		chmod(t, dir, 0o777)
		checkUnsafe(t, Config{Dirs: []string{dir}}, "fake", "can write to the folder")
	})
	t.Run("folder with the sticky bit", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "helpers")
		mkdir(t, dir, 0o755)
		ownHelper(t, dir, "fake")
		chmod(t, dir, 0o1777)
		checkUnsafe(t, Config{Dirs: []string{dir}}, "fake", "can write to the folder")
	})
	t.Run("link to a file in an unsafe folder", func(t *testing.T) {
		bad := filepath.Join(t.TempDir(), "bad")
		mkdir(t, bad, 0o755)
		target := ownHelper(t, bad, "fake")
		chmod(t, bad, 0o777)
		dir := t.TempDir()
		if err := os.Symlink(target, filepath.Join(dir, ProgramName("fake"))); err != nil {
			t.Fatal(err)
		}
		checkUnsafe(t, Config{Dirs: []string{dir}}, "fake", "can write to the folder")
	})
	t.Run("not executable", func(t *testing.T) {
		dir := t.TempDir()
		p := ownHelper(t, dir, "fake")
		chmod(t, p, 0o644)
		checkUnsafe(t, Config{Dirs: []string{dir}}, "fake", "not executable")
	})
	t.Run("not a regular file", func(t *testing.T) {
		dir := t.TempDir()
		mkdir(t, filepath.Join(dir, ProgramName("fake")), 0o755)
		checkUnsafe(t, Config{Dirs: []string{dir}}, "fake", "not a regular file")
	})
	t.Run("no fall back to the next folder", func(t *testing.T) {
		dir := t.TempDir()
		p := ownHelper(t, dir, "fake")
		chmod(t, p, 0o777)
		good := helperDir(t, "fake")
		checkUnsafe(t, Config{Dirs: []string{dir, good}}, "fake", "can write to the helper program")
	})
	t.Run("other owner", func(t *testing.T) {
		if os.Getuid() != 0 {
			t.Skip("only root can change the owner of a file")
		}
		dir := t.TempDir()
		p := ownHelper(t, dir, "fake")
		if err := os.Chown(p, 65534, 65534); err != nil {
			t.Fatal(err)
		}
		checkUnsafe(t, Config{Dirs: []string{dir}}, "fake", "belongs to user 65534")
	})
	t.Run("folder of another owner", func(t *testing.T) {
		if os.Getuid() != 0 {
			t.Skip("only root can change the owner of a file")
		}
		dir := filepath.Join(t.TempDir(), "helpers")
		mkdir(t, dir, 0o755)
		ownHelper(t, dir, "fake")
		if err := os.Chown(dir, 65534, 65534); err != nil {
			t.Fatal(err)
		}
		checkUnsafe(t, Config{Dirs: []string{dir}}, "fake", "the folder")
	})
}

// checkUnsafe checks that the helper name does not run, with a problem
// that has want.
func checkUnsafe(t *testing.T, c Config, name, want string) {
	t.Helper()
	c.Timeout = 20 * time.Second
	r := newTestRunner(c)
	_, err := r.Get(context.Background(), name, "echo")
	var e *Error
	if !errors.As(err, &e) || !errors.Is(err, ErrUnsafe) {
		t.Fatalf("err = %v, want ErrUnsafe", err)
	}
	if !strings.Contains(e.Detail, want) || !strings.Contains(strings.ToLower(e.Hint), want) {
		t.Errorf("detail = %q, hint = %q, want %q", e.Detail, e.Hint, want)
	}
	if strings.Contains(err.Error(), "/") {
		t.Errorf("error text %q has a host path", err)
	}
	if _, err := r.List(context.Background(), name); !errors.Is(err, ErrUnsafe) {
		t.Errorf("List err = %v", err)
	}
	if _, err := r.Version(context.Background(), name); !errors.Is(err, ErrUnsafe) {
		t.Errorf("Version err = %v", err)
	}
}

func chmod(t *testing.T, p string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	// os.Chmod does not set the sticky bit on all systems with mode bits
	// only.
	if mode&0o1000 != 0 {
		if err := os.Chmod(p, mode.Perm()|os.ModeSticky); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { os.Chmod(p, 0o700) })
}

func mkdir(t *testing.T, p string, mode os.FileMode) {
	t.Helper()
	if err := os.Mkdir(p, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

func TestList(t *testing.T) {
	skipNoUnix(t)
	dir := helperDir(t, "fake", "fake-nolist")
	r := newTestRunner(Config{Dirs: []string{dir}, Timeout: 20 * time.Second})
	keys, err := r.List(context.Background(), "fake")
	if err != nil {
		t.Fatal(err)
	}
	want := []Key{{Key: "echo", Description: "Echo  the call"}, {Key: "exit:2"}}
	if !slices.Equal(keys, want) {
		t.Errorf("List = %#v, want %#v", keys, want)
	}
	_, err = r.List(context.Background(), "fake-nolist")
	var e *Error
	if !errors.As(err, &e) || !errors.Is(err, ErrBadRequest) || e.Verb != VerbList || e.Stderr != "this helper cannot list its keys" {
		t.Errorf("err = %#v", err)
	}
}

func TestVersionAndHelpers(t *testing.T) {
	skipNoUnix(t)
	dir := helperDir(t, "fake", "fake-badversion")
	exe := helperDir(t, "fake", "builtin")
	// Files that are not helpers.
	for _, n := range []string{"sandpit-credential-", "sandpit-credential-Bad", "other-program"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	unsafe := ownHelper(t, dir, "unsafe")
	chmod(t, unsafe, 0o777)
	r := newTestRunner(Config{Dirs: []string{dir}, ExeDir: exe, Timeout: 20 * time.Second})

	v, err := r.Version(context.Background(), "fake")
	if err != nil || v != (VersionInfo{Protocol: 1, Name: "fake", HelperVersion: "1.2.3"}) {
		t.Errorf("Version = %#v, %v", v, err)
	}
	if _, err := r.Version(context.Background(), "fake-badversion"); !errors.Is(err, ErrBadOutput) {
		t.Errorf("Version(fake-badversion) err = %v", err)
	}

	list := r.Helpers(context.Background())
	var names []string
	for _, h := range list {
		names = append(names, h.Name)
	}
	if want := []string{"builtin", "fake", "fake-badversion", "unsafe"}; !slices.Equal(names, want) {
		t.Fatalf("Helpers = %q, want %q", names, want)
	}
	byName := map[string]Helper{}
	for _, h := range list {
		byName[h.Name] = h
	}
	if h := byName["fake"]; h.Path != filepath.Join(dir, ProgramName("fake")) || h.Version != "1.2.3" || h.Protocol != 1 || h.Problem != "" {
		t.Errorf("fake = %#v", h)
	}
	if h := byName["builtin"]; h.Path != filepath.Join(exe, ProgramName("builtin")) || h.Version != "1.2.3" {
		t.Errorf("builtin = %#v", h)
	}
	if h := byName["fake-badversion"]; h.VersionError == "" || h.Version != "" || h.Problem != "" {
		t.Errorf("fake-badversion = %#v", h)
	}
	if h := byName["unsafe"]; !strings.Contains(h.Problem, "can write") || h.Version != "" ||
		!strings.Contains(h.Problem, unsafe) || h.Reason != "the group or other users can write to the helper program (mode 0777)" {
		t.Errorf("unsafe = %#v", h)
	}

	// The reason has no path, also for a link and for the folder.
	target := ownHelper(t, t.TempDir(), "target")
	if err := os.Symlink(target, filepath.Join(dir, ProgramName("linked"))); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("no-such-file", filepath.Join(dir, ProgramName("broken"))); err != nil {
		t.Fatal(err)
	}
	chmod(t, filepath.Dir(target), 0o777)
	reasons := map[string]string{}
	for _, h := range r.Helpers(context.Background()) {
		reasons[h.Name] = h.Reason
	}
	if got := reasons["linked"]; got != "the group or other users can write to the folder (mode 0777)" {
		t.Errorf("reason of the link: %q", got)
	}
	if got := reasons["broken"]; got != "cannot follow the links of the helper program" {
		t.Errorf("reason of the broken link: %q", got)
	}
}

func TestFromSettings(t *testing.T) {
	p := paths.Paths{ConfigDir: hosttest.Path("/home/me/.config/sandpit")}
	s := config.Defaults()
	c := FromSettings(p, s)
	if !slices.Equal(c.Dirs, []string{hosttest.Path("/home/me/.config/sandpit/helpers")}) {
		t.Errorf("Dirs = %q", c.Dirs)
	}
	if c.Timeout != config.DefaultHelperTimeout || len(c.PassEnv) != 0 {
		t.Errorf("config = %#v", c)
	}
	exe, _ := os.Executable()
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	if c.ExeDir != filepath.Dir(exe) {
		t.Errorf("ExeDir = %q", c.ExeDir)
	}
	s.CredentialHelpers.Dirs = []string{"/opt/helpers", "/usr/local/lib/helpers"}
	s.CredentialHelpers.Timeout = config.Duration(30 * time.Second)
	s.CredentialHelpers.PassEnv = []string{"VAULT_ADDR"}
	c = FromSettings(p, s)
	if !slices.Equal(c.Dirs, s.CredentialHelpers.Dirs) || c.Timeout != 30*time.Second || !slices.Equal(c.PassEnv, []string{"VAULT_ADDR"}) {
		t.Errorf("config = %#v", c)
	}
	a, b := hosttest.Path("/a"), hosttest.Path("/b")
	if got := (Config{Dirs: []string{a, a + "/", "rel", b}, ExeDir: b}).searchDirs(); !slices.Equal(got, []string{a, b}) {
		t.Errorf("searchDirs = %q", got)
	}
	if MinCacheTTL != 10*time.Second || MaxCacheTTL != 24*time.Hour || DefaultCacheTTL != 5*time.Minute {
		t.Error("the cache limits changed")
	}
}

func TestParallelLimit(t *testing.T) {
	skipNoUnix(t)
	dir := helperDir(t, "fake")
	r := newTestRunner(Config{Dirs: []string{dir}, Timeout: time.Minute})
	// MaxParallel calls that sleep take all the places. One more call
	// waits, and its context ends first.
	done := make(chan error, MaxParallel)
	sleep, stop := context.WithCancel(context.Background())
	defer stop()
	for range MaxParallel {
		go func() {
			_, err := r.Get(sleep, "fake", "sleep")
			done <- err
		}()
	}
	waittest.Until(t, "the calls take all the places", func() bool { return len(r.sem) == MaxParallel })
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, err := r.Get(ctx, "fake", "k"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err = %v, want the context error", err)
	}
	stop()
	for range MaxParallel {
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want the context error", err)
		}
	}
}
