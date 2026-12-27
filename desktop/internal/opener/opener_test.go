package opener

import (
	"context"
	"errors"
	"io/fs"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// fakeRunner records the programs that the opener starts.
type fakeRunner struct {
	calls [][]string
	fail  map[string]error
}

func (f *fakeRunner) Start(_ context.Context, name string, args ...string) error {
	f.calls = append(f.calls, append([]string{name}, args...))
	return f.fail[filepath.Base(name)]
}

// pathOf returns a LookPath that finds only the given names, in /fake/bin.
func pathOf(names ...string) func(string) (string, error) {
	return func(n string) (string, error) {
		if slices.Contains(names, n) {
			return "/fake/bin/" + n, nil
		}
		return "", errors.New("not found")
	}
}

func TestCheckEditor(t *testing.T) {
	good := []string{"", "code", "cursor", "zed", "subl", "idea", "goland", "/usr/bin/code", "/opt/My Apps/zed", "/home/u/.local/bin/idea"}
	for _, e := range good {
		if err := checkEditor(e, "linux"); err != nil {
			t.Errorf("checkEditor(%q) = %v, want nil", e, err)
		}
	}
	bad := []string{
		"vim", "/usr/bin/vim", "code --wait", "code;rm -rf ~", "/usr/bin/code --new-window",
		"bin/code", "./code", "/usr/bin/../bin/code", "/usr/bin//code", "/usr/bin/code/",
		"/usr/bin/co\nde", "/usr/bin/code\x00", "\u202ecode", "Code", "sh -c code", "$(code)",
		"/" + strings.Repeat("a", MaxPath) + "/code",
	}
	for _, e := range bad {
		if err := checkEditor(e, "linux"); !errors.Is(err, ErrEditor) {
			t.Errorf("checkEditor(%q) = %v, want ErrEditor", e, err)
		}
	}
	win := map[string]bool{
		`C:\Program Files\Microsoft VS Code\Code.exe`: true,
		`C:\Tools\zed.exe`:             true,
		`\\server\share\subl.exe`:      true,
		`C:\Tools\Code - Insiders.exe`: true,
		`C:\Tools\VSCodium.exe`:        true,
		`C:\Tools\Devin.exe`:           true,
		`C:\Tools\code.cmd`:            false,
		`C:\Tools\code.bat`:            false,
		`code.exe`:                     false,
		`C:\Tools\..\code.exe`:         false,
		`C:\Tools\notepad.exe`:         false,
	}
	for e, ok := range win {
		err := checkEditor(e, "windows")
		if ok != (err == nil) {
			t.Errorf("checkEditor(%q, windows) = %v, want ok=%v", e, err, ok)
		}
	}
}

func TestFolder(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "f")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &fakeRunner{}
	o := &Opener{Runner: r, LookPath: pathOf("xdg-open"), GOOS: "linux"}
	want := [][]string{{"/fake/bin/xdg-open", dir}}
	if runtime.GOOS == "windows" {
		// The folder is real, so its path has the form of this computer.
		o = &Opener{Runner: r, GOOS: "windows", Getenv: func(string) string { return `C:\Windows` }}
		want = [][]string{{`C:\Windows\explorer.exe`, dir}}
	}
	if err := o.Folder(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	if !slices.EqualFunc(r.calls, want, slices.Equal) {
		t.Fatalf("calls = %q, want %q", r.calls, want)
	}
	for _, p := range []string{"", "relative/dir", dir + "/../" + filepath.Base(dir), dir + "/missing", file, dir + "/\x1b[31m"} {
		r.calls = nil
		if err := o.Folder(context.Background(), p); err == nil {
			t.Errorf("Folder(%q) = nil, want an error", p)
		}
		if len(r.calls) != 0 {
			t.Errorf("Folder(%q) started %q", p, r.calls)
		}
	}
}

// The error of a Stat need not wrap another error.
func TestCheckFolderStatError(t *testing.T) {
	for _, stat := range []error{errors.New("no answer"), &fs.PathError{Op: "stat", Path: "/work", Err: errors.New("no answer")}} {
		o := &Opener{GOOS: "linux", Stat: func(string) (fs.FileInfo, error) { return nil, stat }}
		err := o.CheckFolder("/work")
		if want := `cannot read the folder "/work": no answer`; err == nil || err.Error() != want {
			t.Errorf("%T: %v, want %s", stat, err, want)
		}
	}
}

// statDir is a Stat for which each path is a folder. With it, a test of the
// Linux and macOS programs also runs on Windows.
func statDir(string) (fs.FileInfo, error) { return fakeInfo{mode: fs.ModeDir | 0o755}, nil }

func TestFolderFallback(t *testing.T) {
	const dir = "/work"
	r := &fakeRunner{}
	o := &Opener{Runner: r, LookPath: pathOf("gio"), GOOS: "linux", Stat: statDir}
	if err := o.Folder(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	if want := [][]string{{"/fake/bin/gio", "open", dir}}; !slices.EqualFunc(r.calls, want, slices.Equal) {
		t.Fatalf("calls = %q, want %q", r.calls, want)
	}
	o = &Opener{Runner: r, LookPath: pathOf(), GOOS: "linux", Stat: statDir}
	if err := o.Folder(context.Background(), dir); !errors.Is(err, ErrNoProgram) {
		t.Fatalf("Folder with no program = %v, want ErrNoProgram", err)
	}
	r.calls = nil
	o = &Opener{Runner: r, LookPath: pathOf(), GOOS: "darwin", Stat: statDir}
	if err := o.Folder(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	if want := [][]string{{"/usr/bin/open", dir}}; !slices.EqualFunc(r.calls, want, slices.Equal) {
		t.Fatalf("darwin calls = %q, want %q", r.calls, want)
	}
}

func TestEditor(t *testing.T) {
	const dir = "/work"
	ctx := context.Background()

	// The automatic choice takes the first editor of the list in PATH.
	r := &fakeRunner{}
	o := &Opener{Runner: r, LookPath: pathOf("zed", "subl"), GOOS: "linux", Stat: statDir}
	if err := o.Editor(ctx, "", dir); err != nil {
		t.Fatal(err)
	}
	if want := [][]string{{"/fake/bin/zed", dir}}; !slices.EqualFunc(r.calls, want, slices.Equal) {
		t.Fatalf("calls = %q, want %q", r.calls, want)
	}

	// With no editor in PATH, the file manager opens the folder.
	r.calls = nil
	o = &Opener{Runner: r, LookPath: pathOf("xdg-open", "idea"), GOOS: "linux", Stat: statDir}
	if err := o.Editor(ctx, "", dir); err != nil {
		t.Fatal(err)
	}
	if want := [][]string{{"/fake/bin/xdg-open", dir}}; !slices.EqualFunc(r.calls, want, slices.Equal) {
		t.Fatalf("calls = %q, want %q", r.calls, want)
	}

	// A named editor must be on the computer.
	r.calls = nil
	if err := o.Editor(ctx, "code", dir); err == nil {
		t.Fatal("Editor(code) with no code in PATH = nil, want an error")
	}
	if err := o.Editor(ctx, "idea", dir); err != nil {
		t.Fatal(err)
	}
	if want := [][]string{{"/fake/bin/idea", dir}}; !slices.EqualFunc(r.calls, want, slices.Equal) {
		t.Fatalf("calls = %q, want %q", r.calls, want)
	}

	// Refused settings start nothing.
	r.calls = nil
	for _, e := range []string{"vim", "code --wait", "/bin/sh", "sh"} {
		if err := o.Editor(ctx, e, dir); !errors.Is(err, ErrEditor) {
			t.Errorf("Editor(%q) = %v, want ErrEditor", e, err)
		}
	}
	if err := o.Editor(ctx, "idea", "relative"); err == nil {
		t.Error("Editor with a relative folder = nil, want an error")
	}
	if len(r.calls) != 0 {
		t.Errorf("refused settings started %q", r.calls)
	}
}

// An app that the user opens from the Finder has a PATH with no editor. The
// app then uses the usual install folders of the editors.
func TestEditorNotInPath(t *testing.T) {
	const (
		dir    = "/work"
		code   = "/Applications/Visual Studio Code.app/Contents/Resources/app/bin/code"
		zed    = "/Applications/Zed.app/Contents/MacOS/cli"
		subl   = "/Applications/Sublime Text.app/Contents/SharedSupport/bin/subl"
		goland = "/opt/homebrew/bin/goland"
	)
	r := &fakeRunner{}
	mac := func(files ...string) *Opener {
		return &Opener{
			Runner: r, LookPath: pathOf(), GOOS: "darwin", Getenv: func(string) string { return "" },
			Stat: func(p string) (fs.FileInfo, error) {
				if p == dir {
					return statDir(p)
				}
				return statOf(files...)(p)
			},
		}
	}
	for _, tt := range []struct {
		o             *Opener
		setting, want string
	}{
		{mac(code, zed), "", code},
		{mac(zed, subl), "", zed},
		{mac(zed, subl), "zed", zed},
		{mac(code, subl), "subl", subl},
		{mac(goland), "goland", goland},
		{mac(goland), "", "/usr/bin/open"},
	} {
		r.calls = nil
		if err := tt.o.Editor(context.Background(), tt.setting, dir); err != nil {
			t.Errorf("Editor(%q): %v", tt.setting, err)
			continue
		}
		if want := [][]string{{tt.want, dir}}; !slices.EqualFunc(r.calls, want, slices.Equal) {
			t.Errorf("Editor(%q) started %q, want %q", tt.setting, r.calls, want)
		}
		if tt.setting != "" && !tt.o.Available(tt.setting) {
			t.Errorf("Available(%q) = false", tt.setting)
		}
	}
	o := mac(code)
	for _, name := range []string{"cursor", "subl", "idea", "open"} {
		if o.Available(name) {
			t.Errorf("Available(%q) = true", name)
		}
	}
	// The folders of macOS are not for another system.
	o = mac(goland)
	o.GOOS = "linux"
	if o.Available("goland") {
		t.Error("Linux uses a folder of macOS")
	}
}

func TestEditorAbsolutePath(t *testing.T) {
	dir := t.TempDir()
	goos, name := "linux", "code"
	if runtime.GOOS == "windows" {
		goos, name = "windows", "code.exe"
	}
	bin := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := &fakeRunner{}
	o := &Opener{Runner: r, LookPath: pathOf(), GOOS: goos}
	if err := o.Editor(context.Background(), bin, dir); err != nil {
		t.Fatal(err)
	}
	if want := [][]string{{bin, dir}}; !slices.EqualFunc(r.calls, want, slices.Equal) {
		t.Fatalf("calls = %q, want %q", r.calls, want)
	}
	// Windows has no execute bit.
	if goos != "windows" {
		if err := os.Chmod(bin, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := o.Editor(context.Background(), bin, dir); err == nil {
			t.Fatal("Editor with a file that is not executable = nil, want an error")
		}
	}
	if err := o.Editor(context.Background(), filepath.Join(filepath.Dir(bin), strings.Replace(name, "code", "zed", 1)), dir); err == nil {
		t.Fatal("Editor with a missing file = nil, want an error")
	}
}

type fakeInfo struct {
	fs.FileInfo
	mode fs.FileMode
}

func (f fakeInfo) Mode() fs.FileMode { return f.mode }
func (f fakeInfo) IsDir() bool       { return f.mode.IsDir() }

func TestWindowsRefusesBatchFiles(t *testing.T) {
	r := &fakeRunner{}
	o := &Opener{
		Runner: r, GOOS: "windows",
		LookPath: func(n string) (string, error) {
			return `C:\Users\u\AppData\Local\Programs\VS Code\bin\` + n + ".cmd", nil
		},
		Stat: func(p string) (fs.FileInfo, error) {
			if strings.HasSuffix(p, ".exe") {
				return fakeInfo{mode: 0o755}, nil
			}
			return fakeInfo{mode: fs.ModeDir | 0o755}, nil
		},
		Getenv: func(string) string { return `C:\Windows` },
	}
	if err := o.Editor(context.Background(), "code", `C:\work`); err == nil {
		t.Fatal("Editor with code.cmd = nil, want an error")
	}
	if err := o.Editor(context.Background(), `C:\Tools\Code.exe`, `C:\work`); err != nil {
		t.Fatal(err)
	}
	if err := o.Folder(context.Background(), `C:\work`); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{`C:\Tools\Code.exe`, `C:\work`}, {`C:\Windows\explorer.exe`, `C:\work`}}
	if !slices.EqualFunc(r.calls, want, slices.Equal) {
		t.Fatalf("calls = %q, want %q", r.calls, want)
	}
}

func TestURL(t *testing.T) {
	var got []string
	o := &Opener{OpenURL: func(_ context.Context, u *url.URL) error {
		got = append(got, u.String())
		return nil
	}}
	good := []string{"https://example.com", "https://example.com/a/b?c=d&e=f#top", "https://login.example.com:443/oauth/authorize?state=x", "HTTPS://example.com/"}
	for _, u := range good {
		if err := o.URL(context.Background(), u); err != nil {
			t.Errorf("URL(%q) = %v, want nil", u, err)
		}
	}
	if len(got) != len(good) {
		t.Fatalf("opened %d URLs, want %d", len(got), len(good))
	}
	got = nil
	bad := []string{
		"", "http://example.com", "file:///etc/passwd", "javascript:alert(1)", "data:text/html,<b>x</b>",
		"https://", "https:///path", "https://user:pass@example.com/", "https://user@example.com/",
		"https://example.com/a b", "https://exa\nmple.com", "https://ex\u00e4mple.com/", "https:example.com",
		"https://example.com\\@evil.com", "ftp://example.com", "  https://example.com", "https://example.com:0/",
		"https://example.com:99999/", "https://example.com:-1/", "https://" + strings.Repeat("a", MaxURL),
		"vbscript:msgbox", "sandpit://open",
	}
	for _, u := range bad {
		err := o.URL(context.Background(), u)
		if !errors.Is(err, ErrURL) {
			t.Errorf("URL(%q) = %v, want ErrURL", u, err)
		}
		if err != nil && len(u) > 12 && strings.Contains(err.Error(), u[8:]) {
			t.Errorf("the error of URL(%q) contains the URL", u)
		}
	}
	if len(got) != 0 {
		t.Fatalf("refused URLs were opened: %q", got)
	}
}

func TestExecRunner(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	out := filepath.Join(t.TempDir(), "out")
	if err := (ExecRunner{}).Start(context.Background(), "/bin/sh", "-c", `printf '%s' "$1" > "$2"`, "sh", "a b;c", out); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, err := os.ReadFile(out)
		if err == nil && string(b) == "a b;c" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the program did not write its argument: %q, %v", b, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestPortURL(t *testing.T) {
	for in, want := range map[string]string{
		"127.0.0.1:8080":      "http://127.0.0.1:8080/",
		"0.0.0.0:1":           "http://127.0.0.1:1/",
		"[::]:65535":          "http://[::1]:65535/",
		"[::1]:3000":          "http://[::1]:3000/",
		"[::ffff:0.0.0.0]:80": "http://127.0.0.1:80/",
		"192.168.1.5:8080":    "http://192.168.1.5:8080/",
	} {
		u, err := PortURL(netip.MustParseAddrPort(in))
		if err != nil || u.String() != want {
			t.Errorf("PortURL(%s) = %v, %v; want %s", in, u, err, want)
		}
	}
	for _, bad := range []netip.AddrPort{
		{},
		netip.MustParseAddrPort("127.0.0.1:0"),
		netip.MustParseAddrPort("[fe80::1%eth0]:80"),
		netip.MustParseAddrPort("224.0.0.1:80"),
	} {
		if u, err := PortURL(bad); !errors.Is(err, ErrPort) {
			t.Errorf("PortURL(%s) = %v, %v; want ErrPort", bad, u, err)
		}
	}
}

// Port gives the URL to the browser, and nothing for a bad address.
func TestPort(t *testing.T) {
	var got []string
	o := &Opener{OpenURL: func(_ context.Context, u *url.URL) error {
		got = append(got, u.String())
		return nil
	}}
	if err := o.Port(context.Background(), netip.MustParseAddrPort("0.0.0.0:8080")); err != nil {
		t.Fatal(err)
	}
	if err := o.Port(context.Background(), netip.AddrPort{}); !errors.Is(err, ErrPort) {
		t.Errorf("Port with no address = %v", err)
	}
	if len(got) != 1 || got[0] != "http://127.0.0.1:8080/" {
		t.Errorf("opened %q", got)
	}
}
