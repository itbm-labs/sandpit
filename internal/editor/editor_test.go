package editor

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"flag"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/pkg/api"
)

var update = flag.Bool("update", false, "write the golden files in testdata again")

// testKey returns a public host key in the authorized_keys form, made from
// a fixed seed.
func testKey(t testing.TB, seed string) string {
	t.Helper()
	s := sha256.Sum256([]byte(seed))
	signer, err := ssh.NewSignerFromKey(ed25519.NewKeyFromSeed(s[:]))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
}

// golden compares got with the file testdata/name, or writes the file with
// -update.
func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	p := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("%v (run go test ./internal/editor -update)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs (run go test ./internal/editor -update):\ngot:\n%s\nwant:\n%s", name, got, want)
	}
}

// fakeFS is a set of files for the Finder.
type fakeFS map[string]fs.FileMode

type fakeInfo struct {
	fs.FileInfo
	mode fs.FileMode
}

func (i fakeInfo) Mode() fs.FileMode { return i.mode }

func (f fakeFS) finder(goos string, path map[string]string, env map[string]string) Finder {
	return Finder{
		GOOS: goos,
		LookPath: func(name string) (string, error) {
			if p, ok := path[name]; ok {
				return p, nil
			}
			return "", errors.New("not in PATH")
		},
		Stat: func(p string) (fs.FileInfo, error) {
			if m, ok := f[p]; ok {
				return fakeInfo{mode: m}, nil
			}
			return nil, fs.ErrNotExist
		},
		Getenv: func(k string) string { return env[k] },
	}
}

func TestFind(t *testing.T) {
	files := fakeFS{
		"/usr/bin/code":       0o755,
		"/usr/local/bin/code": 0o644, // not executable
		"/snap/bin/code":      0o755,
		"/Users/me/Applications/Cursor.app/Contents/Resources/app/bin/cursor": 0o755,
		`C:\Users\me\AppData\Local\Programs\Microsoft VS Code\Code.exe`:       0o666,
		`C:\Tools\cursor.cmd`: 0o666,
		"/opt/codium":         0o755,
		"/opt/windsurf":       0o755,
		"/Users/me/.codeium/windsurf/bin/devin-desktop":                                     0o755,
		`C:\Users\me\AppData\Local\Programs\Microsoft VS Code Insiders\Code - Insiders.exe`: 0o666,
	}
	tests := []struct {
		name, goos, editor string
		path               map[string]string
		env                map[string]string
		wantName, wantProg string
		wantErr            string
	}{
		{name: "PATH", goos: "linux", editor: "code", path: map[string]string{"code": "/usr/bin/code"}, wantName: "code", wantProg: "/usr/bin/code"},
		{name: "not executable in PATH", goos: "linux", editor: "code", path: map[string]string{"code": "/usr/local/bin/code"}, wantName: "code", wantProg: "/snap/bin/code"},
		{name: "usual path", goos: "linux", editor: "code", wantName: "code", wantProg: "/snap/bin/code"},
		{name: "automatic", goos: "linux", wantName: "code", wantProg: "/snap/bin/code"},
		{name: "automatic cursor", goos: "darwin", env: map[string]string{"HOME": "/Users/me"}, wantName: "cursor", wantProg: "/Users/me/Applications/Cursor.app/Contents/Resources/app/bin/cursor"},
		{name: "relative HOME", goos: "darwin", env: map[string]string{"HOME": "me"}, wantErr: "cannot find VS Code"},
		{name: "not found", goos: "linux", editor: "cursor", wantErr: "cannot find Cursor"},
		{name: "unknown", goos: "linux", editor: "vim", wantErr: `unknown editor "vim"`},
		{name: "codium", goos: "linux", editor: "codium", path: map[string]string{"codium": "/opt/codium"}, wantName: "codium", wantProg: "/opt/codium"},
		{name: "windsurf with the old name", goos: "linux", editor: "windsurf", path: map[string]string{"windsurf": "/opt/windsurf"}, wantName: "windsurf", wantProg: "/opt/windsurf"},
		{name: "windsurf with the new name", goos: "darwin", editor: "windsurf", env: map[string]string{"HOME": "/Users/me"}, wantName: "windsurf", wantProg: "/Users/me/.codeium/windsurf/bin/devin-desktop"},
		{name: "windows insiders", goos: "windows", editor: "code-insiders",
			path:     map[string]string{"code-insiders": `C:\Users\me\AppData\Local\Programs\Microsoft VS Code Insiders\bin\code-insiders.cmd`},
			wantName: "code-insiders", wantProg: `C:\Users\me\AppData\Local\Programs\Microsoft VS Code Insiders\Code - Insiders.exe`},
		{name: "windows batch", goos: "windows", editor: "code",
			path:     map[string]string{"code": `C:\Users\me\AppData\Local\Programs\Microsoft VS Code\bin\code.cmd`},
			wantName: "code", wantProg: `C:\Users\me\AppData\Local\Programs\Microsoft VS Code\Code.exe`},
		{name: "windows usual path", goos: "windows", editor: "code",
			env:      map[string]string{"LOCALAPPDATA": `C:\Users\me\AppData\Local`},
			wantName: "code", wantProg: `C:\Users\me\AppData\Local\Programs\Microsoft VS Code\Code.exe`},
		{name: "windows batch with no exe", goos: "windows", editor: "cursor",
			path: map[string]string{"cursor": `C:\Tools\cursor.cmd`}, wantErr: "cannot find Cursor"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, prog, err := files.finder(tt.goos, tt.path, tt.env).Find(tt.editor)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if e.Name != tt.wantName || prog != tt.wantProg {
				t.Errorf("Find = %s %s, want %s %s", e.Name, prog, tt.wantName, tt.wantProg)
			}
		})
	}
}

// TestEditorsTable checks that each editor has what the CLI and the desktop
// app need.
func TestEditorsTable(t *testing.T) {
	seen := map[string]bool{}
	for _, e := range Editors {
		if e.Name == "" || e.Title == "" || e.Command == "" || e.windowsExe == "" || len(e.ServerHosts) == 0 {
			t.Errorf("%+v is not complete", e)
		}
		for _, goos := range []string{"linux", "darwin", "windows"} {
			if len(e.appPaths[goos]) == 0 {
				t.Errorf("%s has no usual path on %s", e.Name, goos)
			}
		}
		for _, f := range append(e.Commands(), e.windowsExe) {
			if got, ok := ByProgram(f); !ok || got.Name != e.Name {
				t.Errorf("ByProgram(%q) = %s, %v; want %s", f, got.Name, ok, e.Name)
			}
		}
		if seen[e.Name] {
			t.Errorf("two editors have the name %s", e.Name)
		}
		seen[e.Name] = true
	}
	if e, ok := ByProgram("vim"); ok {
		t.Errorf("ByProgram(vim) = %s", e.Name)
	}
	if got, want := NameList(), "code, cursor, code-insiders, codium, windsurf or zed"; got != want {
		t.Errorf("NameList = %q, want %q", got, want)
	}
}

func TestAlias(t *testing.T) {
	tests := []struct {
		host, sandbox, want, wantErr string
	}{
		{"", "claude-my-app", "claude-my-app.sandpit", ""},
		{"local", "claude-my-app", "claude-my-app.sandpit", ""},
		{"", "a.b-2", "a.b-2.sandpit", ""},
		{"", "Box", "box-" + shortHash("sandbox", "Box") + ".sandpit", ""},
		{"prod", "box", "box.prod-" + shortHash("host", "prod") + ".sandpit", ""},
		{"ssh://me@build.example.com:2222/run/s.sock", "box", "box.build-example-com-" + shortHash("host", "ssh://me@build.example.com:2222/run/s.sock") + ".sandpit", ""},
		{"tcp://10.0.0.5:7443", "box", "box.10-0-0-5-" + shortHash("host", "tcp://10.0.0.5:7443") + ".sandpit", ""},
		{"tcp://[fd00::1]:7443", "box", "box.fd00-1-" + shortHash("host", "tcp://[fd00::1]:7443") + ".sandpit", ""},
		{"unix:///run/user/1000/sandpit/sandpitd.sock", "box", "box.unix-" + shortHash("host", "unix:///run/user/1000/sandpit/sandpitd.sock") + ".sandpit", ""},
		{"ssh://a-very-long-host-name-of-a-build-server.example.com", "box", "box.a-very-long-host-name-of-" + shortHash("host", "ssh://a-very-long-host-name-of-a-build-server.example.com") + ".sandpit", ""},
		{"", "x", "", "not valid"},
		{"", "-box", "", "not valid"},
		{"", "box_1", "", "not valid"},
		{"", "a..b", "", "not valid"},
		{"", strings.Repeat("a", 64), "", "not valid"},
		{"ssh://host/$(rm)", "box", "", "cannot hold"},
		{"-oProxyCommand=x", "box", "", "must not start"},
		{`prod"`, "box", "", "cannot hold"},
		{"prod host", "box", "", "cannot hold"},
	}
	for _, tt := range tests {
		got, err := Alias(tt.host, tt.sandbox)
		if tt.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Alias(%q, %q) = %q, %v; want error %q", tt.host, tt.sandbox, got, err, tt.wantErr)
			}
			continue
		}
		if err != nil || got != tt.want {
			t.Errorf("Alias(%q, %q) = %q, %v; want %q", tt.host, tt.sandbox, got, err, tt.want)
		}
		if !ValidAlias(got) {
			t.Errorf("ValidAlias(%q) = false", got)
		}
	}
	// Box and box of one daemon get different aliases.
	a1, _ := Alias("", "Box")
	a2, _ := Alias("", "box")
	if a1 == a2 {
		t.Errorf("Box and box have the same alias %s", a1)
	}
}

// testFiles returns Files with fixed paths for the goldens.
func testFiles() Files {
	return Files{Dir: "/home/me/.config/sandpit/ssh", Config: "/home/me/.config/sandpit/ssh/config", KnownHosts: "/home/me/.config/sandpit/ssh/known_hosts", GOOS: "linux"}
}

func testEntries(t testing.TB) []Entry {
	t.Helper()
	mk := func(host, sandbox, user, cli string) Entry {
		alias, err := Alias(host, sandbox)
		if err != nil {
			t.Fatal(err)
		}
		return Entry{Alias: alias, Sandbox: sandbox, Host: host, User: user, HostKey: testKey(t, sandbox+host), CLI: cli}
	}
	return []Entry{
		mk("", "claude-my-app", "agent", "/usr/local/bin/sandpit"),
		mk("prod", "codex-api", "root", "/usr/local/bin/sandpit"),
		mk("ssh://me@build.example.com/run/user/1000/sandpit%2Fremote.sock", "Box", "agent", "/opt/My Tools/100%/sandpit"),
	}
}

func TestRenderConfigGolden(t *testing.T) {
	entries := testEntries(t)
	cfg, err := RenderConfig(testFiles(), entries)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "config.golden", cfg)
	kh, err := RenderKnownHosts(entries)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "known_hosts.golden", kh)

	got, err := ParseConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := ParseKnownHosts(kh)
	if err != nil {
		t.Fatal(err)
	}
	for i := range got {
		got[i].HostKey = keys[got[i].Alias]
	}
	if !slices.Equal(got, entries) {
		t.Errorf("ParseConfig = %+v\nwant %+v", got, entries)
	}

	// The Windows form: "/" in the file paths, "\" in the program.
	wf := Files{Dir: `C:\Users\me\AppData\Roaming\sandpit\ssh`, Config: `C:\Users\me\AppData\Roaming\sandpit\ssh\config`, KnownHosts: `C:\Users\me\AppData\Roaming\sandpit\ssh\known_hosts`, GOOS: "windows"}
	we := []Entry{entries[0]}
	we[0].CLI = `C:\Program Files\Sandpit\sandpit.exe`
	wcfg, err := RenderBlocks(wf, we)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "config-windows.golden", wcfg)
}

func TestRenderWildcards(t *testing.T) {
	entries := testEntries(t)
	b, err := RenderWildcards(testFiles(), entries)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "wildcards.golden", b)
	// The blocks are not entries.
	if got, err := ParseConfig(b); err != nil || len(got) != 0 {
		t.Errorf("ParseConfig = %+v, %v", got, err)
	}

	f := testFiles()
	if b, err := RenderWildcards(f, nil); err != nil || b != nil {
		t.Errorf("no program: %q, %v", b, err)
	}
	f.CLI = "/opt/sandpit"
	if b, err := RenderWildcards(f, nil); err != nil || !strings.Contains(string(b), `ProxyCommand "/opt/sandpit" --host "local" editor proxy --alias -- '%h'`) {
		t.Errorf("no entry: %q, %v", b, err)
	}
	f.CLI = "/opt/$(x)/sandpit"
	if _, err := RenderWildcards(f, nil); err == nil {
		t.Error("a program path that a shell reads: no error")
	}
	f.GOOS = "windows"
	if b, err := RenderWildcards(f, entries); err != nil || b != nil {
		t.Errorf("Windows: %q, %v", b, err)
	}
}

func TestRenderConfigRefuses(t *testing.T) {
	good := testEntries(t)[0]
	tests := []struct {
		name string
		edit func(*Entry)
		f    func(*Files)
		want string
	}{
		{name: "alias", edit: func(e *Entry) { e.Alias = "other.sandpit" }, want: "does not match"},
		{name: "local host", edit: func(e *Entry) { e.Host = "local" }, want: "not \"local\""},
		{name: "user", edit: func(e *Entry) { e.User = "-oProxyCommand" }, want: "SSH user"},
		{name: "user space", edit: func(e *Entry) { e.User = "a b" }, want: "SSH user"},
		{name: "key", edit: func(e *Entry) { e.HostKey = "ssh-ed25519 AAAA" }, want: "host key"},
		{name: "key comment", edit: func(e *Entry) { e.HostKey += " comment" }, want: "normal form"},
		{name: "quote", edit: func(e *Entry) { e.CLI = `/opt/a"b/sandpit` }, want: "cannot hold"},
		{name: "dollar", edit: func(e *Entry) { e.CLI = `/opt/$HOME/sandpit` }, want: "cannot hold"},
		{name: "backtick", edit: func(e *Entry) { e.CLI = "/opt/`id`/sandpit" }, want: "cannot hold"},
		{name: "backslash", edit: func(e *Entry) { e.CLI = `/opt/a\b/sandpit` }, want: "cannot hold"},
		{name: "new line", edit: func(e *Entry) { e.CLI = "/opt/a\nb/sandpit" }, want: "cannot hold"},
		{name: "relative", edit: func(e *Entry) { e.CLI = "sandpit" }, want: "absolute"},
		{name: "known hosts %", f: func(f *Files) { f.KnownHosts = "/home/100%/known_hosts" }, want: "cannot hold"},
		{name: "known hosts $", f: func(f *Files) { f.KnownHosts = "/home/${USER}/known_hosts" }, want: "cannot hold"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e, f := good, testFiles()
			if tt.edit != nil {
				tt.edit(&e)
			}
			if tt.f != nil {
				tt.f(&f)
			}
			_, err := RenderConfig(f, []Entry{e})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
			if strings.Contains(err.Error(), "AAAA") {
				t.Errorf("the error has the key: %v", err)
			}
		})
	}
	if _, err := RenderConfig(testFiles(), []Entry{good, good}); err == nil {
		t.Error("two entries with one alias: no error")
	}
	// Windows takes "\" in the program, but not a "\" at the end.
	e := good
	e.CLI = `C:\Sandpit\sandpit.exe`
	if _, err := RenderConfig(Files{KnownHosts: `C:\k`, GOOS: "windows"}, []Entry{e}); err != nil {
		t.Errorf("windows: %v", err)
	}
	e.CLI = `C:\Sandpit\`
	if _, err := RenderConfig(Files{KnownHosts: `C:\k`, GOOS: "windows"}, []Entry{e}); err == nil {
		t.Error("windows path with \\ at the end: no error")
	}
}

func TestNewEntry(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the path of the program is a Unix path")
	}
	key := testKey(t, "k")
	e, err := NewEntry("local", "box", "agent", "  "+key+" daemon comment\n", "/usr/bin/sandpit")
	if err != nil {
		t.Fatal(err)
	}
	want := Entry{Alias: "box.sandpit", Sandbox: "box", User: "agent", HostKey: key, CLI: "/usr/bin/sandpit"}
	if e != want {
		t.Errorf("NewEntry = %+v, want %+v", e, want)
	}
	if _, err := NewEntry("", "box", "agent", `command="x" `+key, "/usr/bin/sandpit"); err == nil {
		t.Error("a key with options: no error")
	}
	if _, err := NewEntry("", "box", "agent", key+"\n"+key, "/usr/bin/sandpit"); err == nil {
		t.Error("two keys: no error")
	}
}

func TestParseConfigSkipsBadBlocks(t *testing.T) {
	cfg, err := RenderConfig(testFiles(), testEntries(t))
	if err != nil {
		t.Fatal(err)
	}
	s := string(cfg)
	// A block whose alias does not match its ProxyCommand.
	s = strings.Replace(s, "Host claude-my-app.sandpit", "Host other.sandpit", 1)
	// A ProxyCommand with a bad %.
	s = strings.Replace(s, `editor proxy codex-api`, `editor proxy codex-api %h`, 1)
	got, err := ParseConfig([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Sandbox != "Box" {
		t.Errorf("ParseConfig = %+v, want only Box", got)
	}
	if _, err := ParseConfig(bytes.Repeat([]byte("Host a.sandpit\n"), MaxEntries+1)); err == nil {
		t.Error("too many blocks: no error")
	}
	if _, err := ParseConfig(make([]byte, MaxFile+1)); err == nil {
		t.Error("too large: no error")
	}
}

// tempFiles returns Files in a temporary folder.
func tempFiles(t *testing.T) Files {
	t.Helper()
	base := t.TempDir()
	return DefaultFiles(paths.Paths{ConfigDir: filepath.Join(base, "config")})
}

func entryFor(t *testing.T, host, sandbox string) Entry {
	t.Helper()
	cli := "/usr/local/bin/sandpit"
	if runtime.GOOS == "windows" {
		cli = `C:\sandpit\sandpit.exe`
	}
	e, err := NewEntry(host, sandbox, "agent", testKey(t, host+sandbox), cli)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestWriteEntryPruneRemove(t *testing.T) {
	f := tempFiles(t)
	box, other := entryFor(t, "", "box"), entryFor(t, "prod", "box")
	if err := WriteEntry(f, box); err != nil {
		t.Fatal(err)
	}
	if err := WriteEntry(f, other); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		for _, p := range []string{f.Config, f.KnownHosts} {
			fi, err := os.Stat(p)
			if err != nil || fi.Mode().Perm() != 0o600 {
				t.Errorf("%s: %v %v, want mode 0600", p, fi.Mode(), err)
			}
		}
		if fi, err := os.Stat(f.Dir); err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("folder: %v %v, want mode 0700", fi.Mode(), err)
		}
	}
	got, err := ReadEntries(f)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("ReadEntries = %+v, want 2 entries", got)
	}

	// A new host key replaces the old one.
	box2 := box
	box2.HostKey = testKey(t, "new key")
	if err := WriteEntry(f, box2); err != nil {
		t.Fatal(err)
	}
	got, _ = ReadEntries(f)
	if i := slices.IndexFunc(got, func(e Entry) bool { return e.Alias == box.Alias }); i < 0 || got[i].HostKey != box2.HostKey {
		t.Errorf("the host key did not change: %+v", got)
	}
	kh, _ := os.ReadFile(f.KnownHosts)
	if bytes.Contains(kh, []byte(box.HostKey)) {
		t.Error("known_hosts has the old key")
	}

	// Another sandbox with the same alias.
	clash := box
	clash.Host = "x"
	var ae *AliasInUseError
	if err := mergeErr(f, clash); !errors.As(err, &ae) || ae.Sandbox != "box" || ae.Host != "" {
		t.Errorf("err = %v, want *AliasInUseError of box", err)
	}

	if err := Prune(f, func(e Entry) bool { return e.Host != "prod" }); err != nil {
		t.Fatal(err)
	}
	got, _ = ReadEntries(f)
	if len(got) != 1 || got[0].Alias != box.Alias {
		t.Errorf("after Prune: %+v", got)
	}

	if err := RemoveFiles(f); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(f.Dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the folder stays: %v", err)
	}
	if err := RemoveFiles(f); err != nil {
		t.Errorf("RemoveFiles again: %v", err)
	}
	if got, err := ReadEntries(f); err != nil || len(got) != 0 {
		t.Errorf("ReadEntries with no files = %v, %v", got, err)
	}
}

// mergeErr writes an entry whose alias does not match its host, through
// the merge of WriteEntries.
func mergeErr(f Files, e Entry) error {
	return Update(f, func(entries []Entry) ([]Entry, error) {
		return mergeEntries(entries, []Entry{e})
	})
}

func TestUpdateFailureChangesNothing(t *testing.T) {
	f := tempFiles(t)
	if err := WriteEntry(f, entryFor(t, "", "box")); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(f.Config)
	err := Update(f, func([]Entry) ([]Entry, error) { return nil, errors.New("stop") })
	if err == nil || err.Error() != "stop" {
		t.Fatalf("err = %v", err)
	}
	bad := entryFor(t, "", "other")
	bad.User = "a b"
	if err := Update(f, func(e []Entry) ([]Entry, error) { return append(e, bad), nil }); err == nil {
		t.Fatal("bad entry: no error")
	}
	after, _ := os.ReadFile(f.Config)
	if !bytes.Equal(before, after) {
		t.Error("the config file changed")
	}
}

func TestIncludeEdits(t *testing.T) {
	const p = "/home/me/.config/sandpit/ssh/config"
	user := []byte("Host *\n  ServerAliveInterval 60\n\nHost work\n  HostName work.example.com\n")
	added := AddInclude(user, p)
	golden(t, "user-config-added.golden", added)
	if !HasInclude(added, p) {
		t.Error("HasInclude after AddInclude = false")
	}
	if again := AddInclude(added, p); !bytes.Equal(again, added) {
		t.Error("AddInclude added a second line")
	}
	if got := RemoveInclude(added, p); !bytes.Equal(got, user) {
		t.Errorf("RemoveInclude:\n%s\nwant:\n%s", got, user)
	}

	// CRLF lines.
	crlf := []byte("Host a\r\n  User b\r\n")
	addedCRLF := AddInclude(crlf, p)
	if !bytes.HasPrefix(addedCRLF, []byte(IncludeComment+"\r\n")) {
		t.Errorf("CRLF: %q", addedCRLF)
	}
	if got := RemoveInclude(addedCRLF, p); !bytes.Equal(got, crlf) {
		t.Errorf("CRLF RemoveInclude = %q", got)
	}

	// An empty file.
	if got := RemoveInclude(AddInclude(nil, p), p); len(got) != 0 {
		t.Errorf("empty file: %q", got)
	}

	tests := []struct {
		name string
		data string
		has  bool
	}{
		{"quoted", `Include "` + p + `"`, true},
		{"plain", "include " + p, true},
		{"equals", "Include=" + p, true},
		{"single quotes", "  Include '" + p + "' # comment", true},
		{"other files", "Include ~/.ssh/a " + p, true},
		{"in a Host block", "Host a\n  Include " + p, false},
		{"after Match", "Match all\nInclude " + p, false},
		{"comment", "# Include " + p, false},
		{"other path", "Include " + p + "2", false},
	}
	for _, tt := range tests {
		if got := HasInclude([]byte(tt.data), p); got != tt.has {
			t.Errorf("%s: HasInclude = %v, want %v", tt.name, got, tt.has)
		}
	}

	// RemoveInclude keeps a line that also names other files, and removes
	// a line of the user in a Host block.
	data := "Include ~/.ssh/a " + p + "\nHost x\n  Include \"" + p + "\"\n  User y\n"
	want := "Include ~/.ssh/a " + p + "\nHost x\n  User y\n"
	if got := string(RemoveInclude([]byte(data), p)); got != want {
		t.Errorf("RemoveInclude = %q, want %q", got, want)
	}
}

// yesNo is a Prompter with a fixed answer that counts the questions.
type yesNo struct {
	answer bool
	asked  int
}

func (p *yesNo) Confirm(string) (bool, error) {
	p.asked++
	return p.answer, nil
}

func TestEnsureAndDropInclude(t *testing.T) {
	f := tempFiles(t)
	home := t.TempDir()
	userCfg := filepath.Join(home, ".ssh", "config")

	// The user says no: nothing changes.
	no := &yesNo{}
	if st, err := EnsureInclude(userCfg, f, no); err != nil || st != IncludeDeclined || no.asked != 1 {
		t.Fatalf("EnsureInclude = %v, %v, asked %d", st, err, no.asked)
	}
	if _, err := os.Stat(userCfg); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the file exists after no: %v", err)
	}

	// Yes: the folder and the file are made.
	yes := &yesNo{answer: true}
	if st, err := EnsureInclude(userCfg, f, yes); err != nil || st != IncludeAdded {
		t.Fatalf("EnsureInclude = %v, %v", st, err)
	}
	if runtime.GOOS != "windows" {
		fi, _ := os.Stat(userCfg)
		di, _ := os.Stat(filepath.Dir(userCfg))
		if fi.Mode().Perm() != 0o600 || di.Mode().Perm() != 0o700 {
			t.Errorf("modes %v %v, want 0600 and 0700", fi.Mode(), di.Mode())
		}
	}
	if ok, err := Included(userCfg, f); !ok || err != nil {
		t.Errorf("Included = %v, %v", ok, err)
	}
	// Present: no question.
	again := &yesNo{}
	if st, err := EnsureInclude(userCfg, f, again); err != nil || st != IncludePresent || again.asked != 0 {
		t.Errorf("EnsureInclude again = %v, %v, asked %d", st, err, again.asked)
	}

	// The mode of a file that exists stays.
	if runtime.GOOS != "windows" {
		if err := os.WriteFile(userCfg, []byte("Host a\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(userCfg, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := EnsureInclude(userCfg, f, Always{}); err != nil {
			t.Fatal(err)
		}
		if fi, _ := os.Stat(userCfg); fi.Mode().Perm() != 0o644 {
			t.Errorf("mode %v, want 0644", fi.Mode())
		}
	}

	if ok, err := HasIncludeLine(userCfg, f); !ok || err != nil {
		t.Errorf("HasIncludeLine = %v, %v", ok, err)
	}
	if removed, err := DropInclude(userCfg, f); !removed || err != nil {
		t.Errorf("DropInclude = %v, %v", removed, err)
	}
	data, _ := os.ReadFile(userCfg)
	if runtime.GOOS != "windows" && string(data) != "Host a\n" {
		t.Errorf("after DropInclude: %q", data)
	}
	if removed, err := DropInclude(userCfg, f); removed || err != nil {
		t.Errorf("DropInclude again = %v, %v", removed, err)
	}
}

func TestIncludeSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symbolic links need a privilege on Windows")
	}
	f := tempFiles(t)
	home := t.TempDir()
	real := filepath.Join(home, "dotfiles-ssh-config")
	if err := os.WriteFile(real, []byte("Host a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	userCfg := filepath.Join(home, ".ssh", "config")
	if err := os.MkdirAll(filepath.Dir(userCfg), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, userCfg); err != nil {
		t.Fatal(err)
	}
	p := &yesNo{answer: true}
	st, err := EnsureInclude(userCfg, f, p)
	if err != nil || st != IncludeLinked || p.asked != 0 {
		t.Fatalf("EnsureInclude = %v, %v, asked %d", st, err, p.asked)
	}
	if data, _ := os.ReadFile(real); string(data) != "Host a\n" {
		t.Errorf("the linked file changed: %q", data)
	}
	// The user adds the line by hand.
	path, _ := f.IncludePath()
	if err := os.WriteFile(real, AddInclude([]byte("Host a\n"), path), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, err := EnsureInclude(userCfg, f, p); err != nil || st != IncludePresent {
		t.Errorf("EnsureInclude = %v, %v, want IncludePresent", st, err)
	}
	if _, err := DropInclude(userCfg, f); !errors.Is(err, ErrLinkedConfig) {
		t.Errorf("DropInclude = %v, want ErrLinkedConfig", err)
	}
	if fi, err := os.Lstat(userCfg); err != nil || fi.Mode()&fs.ModeSymlink == 0 {
		t.Error("the link is gone")
	}
}

func TestUserConfigPath(t *testing.T) {
	env := map[string]string{"HOME": "/home/me", "USERPROFILE": `C:\Users\me`}
	get := func(k string) string { return env[k] }
	if p, err := UserConfigPath(get, "linux"); err != nil || p != "/home/me/.ssh/config" {
		t.Errorf("linux: %q, %v", p, err)
	}
	if p, err := UserConfigPath(get, "windows"); err != nil || p != `C:\Users\me\.ssh\config` {
		t.Errorf("windows: %q, %v", p, err)
	}
	env["HOME"] = "relative"
	if _, err := UserConfigPath(get, "linux"); err == nil {
		t.Error("relative HOME: no error")
	}
}

func TestFolderURI(t *testing.T) {
	tests := []struct {
		alias, path, want string
	}{
		{"box.sandpit", "/home/agent/workspace", "vscode-remote://ssh-remote+box.sandpit/home/agent/workspace"},
		{"box.sandpit", "/", "vscode-remote://ssh-remote+box.sandpit/"},
		{"box.sandpit", "/a b/c#d?e%f/../g/", "vscode-remote://ssh-remote+box.sandpit/a%20b/g"},
		{"box.sandpit", "/projets/été", "vscode-remote://ssh-remote+box.sandpit/projets/%C3%A9t%C3%A9"},
		{"box.sandpit", "/a;b,c", "vscode-remote://ssh-remote+box.sandpit/a%3Bb%2Cc"},
	}
	for _, tt := range tests {
		got, err := FolderURI(tt.alias, tt.path)
		if err != nil || got != tt.want {
			t.Errorf("FolderURI(%q) = %q, %v; want %q", tt.path, got, err, tt.want)
			continue
		}
		alias, p, err := ParseFolderURI(got)
		if err != nil || alias != tt.alias {
			t.Errorf("ParseFolderURI(%q) = %q, %q, %v", got, alias, p, err)
		}
	}
	for _, bad := range [][2]string{
		{"box.sandpit", "relative"},
		{"box.sandpit", ""},
		{"box.sandpit", "/a\x1b[31m"},
		{"box.sandpit", "/a\u202eb"},
		{"box.sandpit", "/" + strings.Repeat("a", MaxGuestPath)},
		{"box.sandpit", "/a\xff"},
		{"Box.sandpit", "/a"},
		{"box", "/a"},
		{"box.sandpit -oProxyCommand", "/a"},
	} {
		if got, err := FolderURI(bad[0], bad[1]); err == nil {
			t.Errorf("FolderURI(%q, %q) = %q, want an error", bad[0], bad[1], got)
		}
	}
	for _, bad := range []string{
		"vscode-remote://ssh-remote+box.sandpit",
		"vscode-remote://ssh-remote+box.sandpit/a%2Fb",
		"vscode-remote://ssh-remote+box.sandpit/a b",
		"vscode-remote://ssh-remote+box.sandpit/a/../b",
		"vscode-remote://ssh-remote+evil.example.com/a",
		"https://example.com/",
		"vscode-remote://ssh-remote+box.sandpit/a%zz",
	} {
		if _, _, err := ParseFolderURI(bad); err == nil {
			t.Errorf("ParseFolderURI(%q): no error", bad)
		}
	}
}

// fakeRunner records the programs that it starts.
type fakeRunner struct {
	started [][]string
	output  []byte
	err     error
	wait    bool
}

func (r *fakeRunner) Start(_ context.Context, name string, args ...string) error {
	r.started = append(r.started, append([]string{name}, args...))
	return r.err
}

func (r *fakeRunner) Output(ctx context.Context, name string, args ...string) ([]byte, error) {
	r.started = append(r.started, append([]string{name}, args...))
	if r.wait {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return r.output, r.err
}

func TestLaunchAndExtensions(t *testing.T) {
	ctx := context.Background()
	r := &fakeRunner{}
	uri, _ := FolderURI("box.sandpit", "/home/agent/my project")
	if err := Launch(ctx, "/usr/bin/code", uri, r); err != nil {
		t.Fatal(err)
	}
	want := []string{"/usr/bin/code", "--folder-uri", "vscode-remote://ssh-remote+box.sandpit/home/agent/my%20project"}
	if len(r.started) != 1 || !slices.Equal(r.started[0], want) {
		t.Errorf("started %q, want %q", r.started, want)
	}
	if err := Launch(ctx, "/usr/bin/code", "vscode-remote://ssh-remote+x.example.com/", r); err == nil {
		t.Error("Launch with a URI that FolderURI does not make: no error")
	}
	zed, _ := Lookup("zed")
	uri, err := zed.URI("box.sandpit", "/home/agent/my project")
	if err != nil {
		t.Fatal(err)
	}
	if err := Launch(ctx, "/usr/bin/zed", uri, r); err != nil {
		t.Fatal(err)
	}
	if want := []string{"/usr/bin/zed", "ssh://box.sandpit/home/agent/my%20project"}; !slices.Equal(r.started[1], want) {
		t.Errorf("started %q, want %q", r.started[1], want)
	}
	if err := Launch(ctx, "/usr/bin/zed", "ssh://x.example.com/", r); err == nil {
		t.Error("Launch with a URL that Editor.URI does not make: no error")
	}
	r.err = errors.New("exec failed")
	if err := Launch(ctx, "/usr/bin/code", uri, r); err == nil || !strings.Contains(err.Error(), "start the editor code") {
		t.Errorf("err = %v", err)
	}

	code, _ := Lookup("code")
	cursor, _ := Lookup("cursor")
	for _, tt := range []struct {
		e         Editor
		out       string
		has, know bool
	}{
		{code, "ms-python.python\nMS-VSCODE-REMOTE.remote-ssh\n", true, true},
		{code, "ms-python.python@2024.1.0\n", false, true},
		{cursor, "ms-vscode-remote.remote-ssh@0.113.1\n", true, true},
		{cursor, "anysphere.remote-ssh\r\n", true, true},
		{cursor, "", false, true},
	} {
		r := &fakeRunner{output: []byte(tt.out)}
		has, known, err := HasExtension(ctx, r, "/usr/bin/"+tt.e.Command, tt.e)
		if err != nil || has != tt.has || known != tt.know {
			t.Errorf("%s %q: %v %v %v", tt.e.Name, tt.out, has, known, err)
		}
		if want := []string{"/usr/bin/" + tt.e.Command, "--list-extensions"}; !slices.Equal(r.started[0], want) {
			t.Errorf("ran %q", r.started[0])
		}
	}
	if _, known, err := HasExtension(ctx, &fakeRunner{}, `C:\VS Code\Code.exe`, code); known || err != nil {
		t.Errorf("Code.exe: known %v, %v", known, err)
	}
	if _, _, err := HasExtension(ctx, &fakeRunner{err: errors.New("x")}, "/usr/bin/code", code); err == nil {
		t.Error("a failed program: no error")
	}

	// The list stops after ExtensionTimeout.
	ctx2, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, _, err := HasExtension(ctx2, &fakeRunner{wait: true}, "/usr/bin/code", code); err == nil {
		t.Error("a program that does not end: no error")
	}
}

func TestExecRunner(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "fake-code")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \""+dir+"/args\"\necho ms-vscode-remote.remote-ssh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	out, err := ExecRunner{}.Output(context.Background(), script, "--list-extensions")
	if err != nil || string(out) != "ms-vscode-remote.remote-ssh\n" {
		t.Fatalf("Output = %q, %v", out, err)
	}
	// Output keeps at most maxOutput bytes, and the program can write all
	// its output.
	big := filepath.Join(dir, "big-output")
	if err := os.WriteFile(big, []byte("#!/bin/sh\nhead -c 3000000 /dev/zero\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := (ExecRunner{}).Output(context.Background(), big); err != nil || len(out) != maxOutput {
		t.Errorf("Output of 3000000 bytes: %d bytes, %v; want %d bytes", len(out), err, maxOutput)
	}
	uri := "vscode-remote://ssh-remote+box.sandpit/a%20b;$(id)"
	if err := (ExecRunner{}).Start(context.Background(), script, "--folder-uri", uri); err != nil {
		t.Fatal(err)
	}
	// The script writes its arguments: the URI is one argument, with no
	// change by a shell.
	deadline := time.Now().Add(10 * time.Second)
	for {
		data, _ := os.ReadFile(filepath.Join(dir, "args"))
		if string(data) == "--folder-uri\n"+uri+"\n" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("args = %q", data)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// fakeChecker answers policy checks: the hosts in allow are allowed.
type fakeChecker struct {
	allow map[string]api.PolicyCheckResultDecision
	reqs  []api.PolicyCheckRequest
}

func (c *fakeChecker) CheckPolicy(_ context.Context, req api.PolicyCheckRequest) (*api.PolicyCheckResult, error) {
	c.reqs = append(c.reqs, req)
	d, ok := c.allow[*req.Host]
	if !ok {
		d = api.PolicyCheckResultDecisionDeny
	}
	return &api.PolicyCheckResult{Decision: d, Host: *req.Host, Port: *req.Port}, nil
}

func TestBlockedServerHosts(t *testing.T) {
	code, _ := Lookup("code")
	c := &fakeChecker{allow: map[string]api.PolicyCheckResultDecision{
		"update.code.visualstudio.com":       api.PolicyCheckResultDecisionAllow,
		"vscode.download.prss.microsoft.com": api.PolicyCheckResultDecisionAsk,
	}}
	got, err := BlockedServerHosts(context.Background(), c, "box", code)
	if err != nil || !slices.Equal(got, []string{"vscode.download.prss.microsoft.com"}) {
		t.Errorf("BlockedServerHosts = %v, %v", got, err)
	}
	for _, r := range c.reqs {
		if *r.Port != 443 || *r.Sandbox != "box" {
			t.Errorf("request %+v", r)
		}
	}
	if got := AllowCommands("box", got); !slices.Equal(got, []string{"sandpit policy allow network vscode.download.prss.microsoft.com --sandbox box"}) {
		t.Errorf("AllowCommands = %q", got)
	}
}
