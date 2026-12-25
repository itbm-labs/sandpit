package opener

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/editor"
)

// statOf returns a Stat that finds only the given files, as executable
// regular files.
func statOf(files ...string) func(string) (fs.FileInfo, error) {
	return func(p string) (fs.FileInfo, error) {
		if slices.Contains(files, p) {
			return fakeInfo{mode: 0o755}, nil
		}
		return nil, fs.ErrNotExist
	}
}

func TestSSHEditor(t *testing.T) {
	noEnv := func(string) string { return "" }
	both := &Opener{LookPath: pathOf("code", "cursor", "zed"), Stat: statOf("/fake/bin/code", "/fake/bin/cursor", "/fake/bin/zed", "/opt/x/code"), Getenv: noEnv, GOOS: "linux"}
	onlyCursor := &Opener{LookPath: pathOf("cursor", "zed"), Stat: statOf("/fake/bin/cursor", "/fake/bin/zed"), Getenv: noEnv, GOOS: "linux"}
	none := &Opener{LookPath: pathOf("zed"), Stat: statOf("/fake/bin/zed"), Getenv: noEnv, GOOS: "linux"}

	tests := []struct {
		name     string
		o        *Opener
		setting  string
		wantName string
		wantProg string
		wantOK   bool
		wantErr  bool
	}{
		{"auto takes code first", both, "", "code", "/fake/bin/code", true, false},
		{"auto takes cursor", onlyCursor, "", "cursor", "/fake/bin/cursor", true, false},
		{"auto finds neither", none, "", "", "", false, false},
		{"named code", both, "code", "code", "/fake/bin/code", true, false},
		{"named cursor", onlyCursor, "cursor", "cursor", "/fake/bin/cursor", true, false},
		{"named code is missing", onlyCursor, "code", "", "", false, true},
		{"named windsurf with its new command", &Opener{LookPath: pathOf("devin-desktop"), Stat: statOf("/fake/bin/devin-desktop"), Getenv: noEnv, GOOS: "linux"}, "windsurf", "windsurf", "/fake/bin/devin-desktop", true, false},
		{"absolute path of the new command", &Opener{LookPath: pathOf(), Stat: statOf("/opt/x/devin-desktop"), Getenv: noEnv, GOOS: "linux"}, "/opt/x/devin-desktop", "windsurf", "/opt/x/devin-desktop", true, false},
		{"zed cannot use SSH", both, "zed", "", "", false, false},
		{"absolute path of code", both, "/opt/x/code", "code", "/opt/x/code", true, false},
		{"absolute path of zed", both, "/opt/x/zed", "", "", false, false},
		{"absolute path that does not exist", both, "/opt/y/code", "", "", false, true},
		{"refused setting", both, "code --wait", "", "", false, true},
		{"unknown editor", both, "vim", "", "", false, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			name, prog, ok, err := tc.o.SSHEditor(tc.setting)
			if (err != nil) != tc.wantErr {
				t.Fatalf("SSHEditor(%q) error = %v, want error %v", tc.setting, err, tc.wantErr)
			}
			if name != tc.wantName || prog != tc.wantProg || ok != tc.wantOK {
				t.Fatalf("SSHEditor(%q) = %q, %q, %v, want %q, %q, %v", tc.setting, name, prog, ok, tc.wantName, tc.wantProg, tc.wantOK)
			}
		})
	}
}

func TestSSHEditorNotExecutable(t *testing.T) {
	o := &Opener{
		LookPath: pathOf(),
		Stat: func(string) (fs.FileInfo, error) {
			return fakeInfo{mode: 0o644}, nil
		},
		GOOS: "linux",
	}
	if _, _, _, err := o.SSHEditor("/opt/x/code"); err == nil {
		t.Fatal("SSHEditor with a file that is not executable = nil, want an error")
	}
}

func TestSSHEditorWindows(t *testing.T) {
	install := `C:\Users\u\AppData\Local\Programs\Microsoft VS Code`
	o := &Opener{
		GOOS: "windows",
		LookPath: func(n string) (string, error) {
			if n == "code" {
				return install + `\bin\code.cmd`, nil
			}
			return "", errors.New("not found")
		},
		Stat:   statOf(install+`\Code.exe`, `C:\Tools\Cursor.exe`),
		Getenv: func(string) string { return "" },
	}
	name, prog, ok, err := o.SSHEditor("code")
	if err != nil || !ok || name != "code" || prog != install+`\Code.exe` {
		t.Fatalf("SSHEditor(code) = %q, %q, %v, %v, want the Code.exe file", name, prog, ok, err)
	}
	if _, prog, ok, err := o.SSHEditor(`C:\Tools\Cursor.exe`); err != nil || !ok || prog != `C:\Tools\Cursor.exe` {
		t.Fatalf("SSHEditor(Cursor.exe) = %q, %v, %v", prog, ok, err)
	}
	if _, _, _, err := o.SSHEditor(`C:\Tools\code.cmd`); !errors.Is(err, ErrEditor) {
		t.Fatalf("SSHEditor(code.cmd) = %v, want ErrEditor", err)
	}
}

func TestEditorURI(t *testing.T) {
	ctx := context.Background()
	uri, err := editor.FolderURI("claude-my-app.sandpit", "/home/agent/my project")
	if err != nil {
		t.Fatal(err)
	}
	r := &fakeRunner{}
	o := &Opener{Runner: r, LookPath: pathOf("code", "cursor"), Stat: statOf("/fake/bin/code", "/fake/bin/cursor"), Getenv: func(string) string { return "" }, GOOS: "linux"}
	if err := o.EditorURI(ctx, "", uri); err != nil {
		t.Fatal(err)
	}
	if err := o.EditorURI(ctx, "cursor", uri); err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"/fake/bin/code", "--folder-uri", uri}, {"/fake/bin/cursor", "--folder-uri", uri}}
	if !slices.EqualFunc(r.calls, want, slices.Equal) {
		t.Fatalf("calls = %q, want %q", r.calls, want)
	}

	// Refused URIs and settings start nothing, and the error does not
	// quote the URI.
	r.calls = nil
	bad := []string{
		"",
		"https://example.com/",
		"vscode-remote://ssh-remote+evil.example.com/a",
		"vscode-remote://ssh-remote+box.sandpit/a/../b",
		"vscode-remote://ssh-remote+box.sandpit/a b",
		"vscode-remote://ssh-remote+box.sandpit",
		"vscode-remote://ssh-remote+Box.sandpit/a",
		"vscode-remote://ssh-remote+box.sandpit/a\n--disable-extensions",
		"--folder-uri=vscode-remote://ssh-remote+box.sandpit/a",
		"vscode-remote://dev-container+box.sandpit/a",
		uri + "/" + strings.Repeat("a", MaxURL),
	}
	for _, u := range bad {
		err := o.EditorURI(ctx, "code", u)
		if !errors.Is(err, ErrEditorURI) {
			t.Errorf("EditorURI(%q) = %v, want ErrEditorURI", u, err)
		}
		if err != nil && len(u) > 30 && strings.Contains(err.Error(), u[len(editor.URIPrefix):]) {
			t.Errorf("the error of EditorURI(%q) contains the URI", u)
		}
	}
	if err := o.EditorURI(ctx, "zed", uri); !errors.Is(err, ErrNoSSHEditor) {
		t.Errorf("EditorURI(zed) = %v, want ErrNoSSHEditor", err)
	}
	if err := o.EditorURI(ctx, "vim", uri); !errors.Is(err, ErrEditor) {
		t.Errorf("EditorURI(vim) = %v, want ErrEditor", err)
	}
	none := &Opener{Runner: r, LookPath: pathOf(), Stat: statOf(), Getenv: func(string) string { return "" }, GOOS: "linux"}
	if err := none.EditorURI(ctx, "", uri); !errors.Is(err, ErrNoSSHEditor) {
		t.Errorf("EditorURI with no editor = %v, want ErrNoSSHEditor", err)
	}
	if len(r.calls) != 0 {
		t.Fatalf("refused calls started %q", r.calls)
	}

	// A failed start gives the name of the editor, not the URI.
	r.fail = map[string]error{"code": errors.New("exec format error")}
	err = o.EditorURI(ctx, "code", uri)
	if err == nil || !strings.Contains(err.Error(), "start the editor code") || strings.Contains(err.Error(), "my%20project") {
		t.Fatalf("EditorURI with a failed start = %v", err)
	}
}

// TestEditorURIFakeCode runs a fake code program with the real runner. The
// program writes its arguments into a file, one for each line. The URI
// must arrive as one argument after --folder-uri.
func TestEditorURIFakeCode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake code program is a shell script")
	}
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	dir := t.TempDir()
	out := filepath.Join(dir, "args")
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nfor a in \"$@\"; do printf '%s\\n' \"$a\"; done > " + out + ".tmp\nmv " + out + ".tmp " + out + "\n"
	if err := os.WriteFile(filepath.Join(bin, "code"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	uri, err := editor.FolderURI("claude-my-app.sandpit", "/home/agent/my project;$(touch pwned)")
	if err != nil {
		t.Fatal(err)
	}
	o := &Opener{
		LookPath: func(n string) (string, error) {
			if n == "code" {
				return filepath.Join(bin, "code"), nil
			}
			return "", errors.New("not found")
		},
		Getenv: func(string) string { return "" },
		GOOS:   runtime.GOOS,
	}
	if err := o.EditorURI(context.Background(), "code", uri); err != nil {
		t.Fatal(err)
	}
	want := "--folder-uri\n" + uri + "\n"
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, err := os.ReadFile(out)
		if err == nil {
			if string(b) != want {
				t.Fatalf("the fake code got %q, want %q", b, want)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the fake code did not write its arguments: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(dir, "pwned")); err == nil {
		t.Fatal("a part of the URI ran as a command")
	}
}

// FuzzEditorURI checks EditorURI with any URI: when it starts the editor,
// the URI is a folder URI of package editor with no space, control or
// non-ASCII character, and it is one argument after --folder-uri. When it
// refuses the URI, nothing starts and the error is ErrEditorURI, which
// quotes no part of the URI.
func FuzzEditorURI(f *testing.F) {
	good, _ := editor.FolderURI("claude-my-app.sandpit", "/home/agent/workspace")
	f.Add(good)
	f.Add("vscode-remote://ssh-remote+box.sandpit/")
	f.Add("vscode-remote://ssh-remote+box.prod-1a2b3c4d.sandpit/projets/%C3%A9t%C3%A9")
	f.Add("vscode-remote://ssh-remote+box.sandpit/a/../b")
	f.Add("vscode-remote://ssh-remote+evil.example.com/a")
	f.Add("vscode-remote://ssh-remote+box.sandpit/a b")
	f.Add("vscode-remote://ssh-remote+box.sandpit/a%00b")
	f.Add("--folder-uri=x")
	f.Add("vscode-remote://")
	f.Add("https://example.com/")
	f.Fuzz(func(t *testing.T, uri string) {
		r := &fakeRunner{}
		o := &Opener{Runner: r, LookPath: pathOf("code"), Stat: statOf("/fake/bin/code"), Getenv: func(string) string { return "" }, GOOS: "linux"}
		err := o.EditorURI(context.Background(), "code", uri)
		if err != nil {
			if len(r.calls) != 0 {
				t.Fatalf("EditorURI(%q) = %v, but it started %q", uri, err, r.calls)
			}
			// The editor is there, so the only error is the fixed error
			// of a bad URI, which quotes no part of the URI.
			if !errors.Is(err, ErrEditorURI) || err.Error() != ErrEditorURI.Error() {
				t.Fatalf("EditorURI(%q) = %v, want ErrEditorURI", uri, err)
			}
			return
		}
		if len(r.calls) != 1 || !slices.Equal(r.calls[0], []string{"/fake/bin/code", "--folder-uri", uri}) {
			t.Fatalf("EditorURI(%q) started %q", uri, r.calls)
		}
		if !strings.HasPrefix(uri, editor.URIPrefix) {
			t.Fatalf("EditorURI took %q, which does not start with %q", uri, editor.URIPrefix)
		}
		alias, p, err := editor.ParseFolderURI(uri)
		if err != nil || !editor.ValidAlias(alias) || !strings.HasPrefix(p, "/") {
			t.Fatalf("EditorURI took %q, but ParseFolderURI gives %q, %q, %v", uri, alias, p, err)
		}
		if strings.ContainsFunc(uri, func(r rune) bool { return r <= ' ' || r >= 0x7f }) {
			t.Fatalf("EditorURI took %q, which has a space, a control character or a character that is not ASCII", uri)
		}
	})
}
