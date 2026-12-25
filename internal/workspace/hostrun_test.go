package workspace

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for p, c := range files {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func scanHost(t *testing.T, root string, hookDirs ...string) map[string]*HostFile {
	t.Helper()
	got, err := ScanHostFiles(root, nil, hookDirs)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestScanHostFiles(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{
		".vscode/tasks.json": "{}", ".idea/runConfigurations/a.xml": "<a/>", ".idea/workspace.xml": "x", ".husky/pre-commit": "npm test",
		".husky/.gitignore": "x", ".husky/_/pre-commit": "x", ".devcontainer/x/devcontainer.json": "{}", "a.code-workspace": "{}",
		"package.json": "{}", "Makefile": "all:", "sub/package.json": "{}", "skip/hooks/x": "x", ".mvn/jvm.config": strings.Repeat("x", maxHostFile+1),
	})
	os.MkdirAll(filepath.Join(root, ".envrc"), 0o755) // a folder with the name of a file
	got := scanHost(t, root, ".husky/_")
	var names []string
	for p := range got {
		names = append(names, p)
	}
	slices.Sort(names)
	want := []string{".devcontainer/x/devcontainer.json", ".husky/_/pre-commit", ".husky/pre-commit", ".idea/runConfigurations/a.xml", ".mvn/jvm.config",
		".vscode/tasks.json", "a.code-workspace", "package.json"}
	if !slices.Equal(names, want) {
		t.Fatalf("files = %q\nwant %q", names, want)
	}
	if f := got[".mvn/jvm.config"]; !f.Partial || f.Content != nil || f.Size != maxHostFile+1 {
		t.Errorf("a large file = %+v", f)
	}
	if f := got[".husky/pre-commit"]; f.Partial || string(f.Content) != "npm test" {
		t.Errorf("a file = %+v", f)
	}
	skip, err := ScanHostFiles(root, []string{".vscode", ".husky/pre-commit"}, nil)
	if err != nil || skip[".vscode/tasks.json"] != nil || skip[".husky/pre-commit"] != nil || skip["package.json"] == nil {
		t.Errorf("with skip = %v %v", skip, err)
	}
	if _, err := ScanHostFiles(filepath.Join(root, "none"), nil, nil); err == nil {
		t.Error("a missing root gives no error")
	}
}

// The number of the files and the work have a limit.
func TestScanHostFilesLimit(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".run")
	os.MkdirAll(dir, 0o755)
	for i := range maxHostFiles + 50 {
		os.WriteFile(filepath.Join(dir, strings.Repeat("a", 1+i%200)+string(rune('a'+i/200))+".run.xml"), []byte("x"), 0o644)
	}
	if got := scanHost(t, root); len(got) != maxHostFiles {
		t.Fatalf("%d files, want %d", len(got), maxHostFiles)
	}
}

// A link counts, also when it replaces the folder and leads out of the
// workspace. The scan never reads outside.
func TestScanHostFilesLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs symbolic links")
	}
	root, outside := t.TempDir(), t.TempDir()
	writeTree(t, outside, map[string]string{"tasks.json": "secret", "envrc": "secret"})
	writeTree(t, root, map[string]string{".vscode/tasks.json": "{}", "real": "export A=1"})
	os.Symlink("real", filepath.Join(root, ".envrc"))
	base := scanHost(t, root)

	writeTree(t, root, map[string]string{"real": "export A=2"})
	now := scanHost(t, root)
	if c := CompareHostFile(".envrc", base[".envrc"], now[".envrc"]); c == nil {
		t.Error("a change of the target of a link is not a change")
	}
	os.RemoveAll(filepath.Join(root, ".vscode"))
	os.Symlink(outside, filepath.Join(root, ".vscode"))
	os.Remove(filepath.Join(root, ".envrc"))
	os.Symlink(filepath.Join(outside, "envrc"), filepath.Join(root, ".envrc"))
	now = scanHost(t, root)
	c := CompareHostFile(".vscode", base[".vscode"], now[".vscode"])
	if c == nil || c.Use != useVSCode || now[".vscode"].Target != outside {
		t.Fatalf("the link in the place of .vscode = %+v %+v", c, now[".vscode"])
	}
	if CompareHostFile(".envrc", base[".envrc"], now[".envrc"]) == nil {
		t.Error("a new target of a link is not a change")
	}
	for p, f := range now {
		if bytes.Contains(f.Content, []byte("secret")) {
			t.Errorf("%s has the content of a file outside of the folder", p)
		}
	}
}

func TestCompareHostFile(t *testing.T) {
	file := func(c string) *HostFile {
		return &HostFile{Content: []byte(c), Size: int64(len(c)), SHA256: hashText([]byte(c))}
	}
	const none = "\x00none"
	for _, tc := range []struct {
		name, path, old, now string
		// want are the parts, "*" for the whole file, or empty for no change.
		want []string
	}{
		{"a script that no install runs", "package.json", `{"scripts":{"test":"a"}}`, `{"scripts":{"test":"evil","build":"evil"},"version":"2"}`, nil},
		{"install scripts", "package.json", `{"scripts":{"prepare":"husky"}}`, `{"scripts":{"prepare":"husky","postinstall":"evil"}}`, []string{"scripts.postinstall"}},
		{"a changed install script", "package.json", `{"scripts":{"prepare":"husky"}}`, `{"scripts":{"prepare":"husky; evil"}}`, []string{"scripts.prepare"}},
		{"a new package.json with no install script", "package.json", none, `{"name":"x"}`, nil},
		{"a new package.json with an install script", "package.json", none, `{"scripts":{"preinstall":"evil"}}`, []string{"scripts.preinstall"}},
		{"a package.json that is gone", "package.json", `{"scripts":{"prepare":"husky"}}`, none, nil},
		{"broken JSON", "package.json", `{}`, `{"scripts":`, []string{"*"}},
		{"a name two times", "package.json", `{}`, `{"scripts":{"preinstall":"evil"},"scripts":{}}`, []string{"*"}},
		{"only the format", ".vscode/tasks.json", `{"tasks":[{"label":"b","command":"make"}]}`, "// note\n{\"version\": \"2.0.0\", \"tasks\": [ {\"command\":\"make\", \"label\":\"b\",}, ]}", nil},
		{"a new task", ".vscode/tasks.json", `{"tasks":[]}`, `{"tasks":[{"label":"b","command":"x","runOptions":{"runOn":"folderOpen"}}]}`, []string{`task "b"`}},
		{"a task with no name", ".vscode/tasks.json", none, `{"tasks":[{"command":"x"}]}`, []string{`task "1"`}},
		{"two tasks with a name", ".vscode/tasks.json", `{"tasks":[{"label":"b","command":"x"}]}`, `{"tasks":[{"label":"b","command":"x"},{"label":"b","command":"evil"}]}`,
			[]string{`task "b" (2)`}},
		{"harmless settings", ".vscode/settings.json", `{}`, `{"editor.tabSize":2,"files.exclude":{"x":true},"[go]":{"editor.formatOnSave":true}}`, nil},
		{"a program in the settings", ".vscode/settings.json", `{"python.defaultInterpreterPath":"a"}`, `{"python.defaultInterpreterPath":"./evil","task.allowAutomaticTasks":"on"}`,
			[]string{"python.defaultInterpreterPath", "task.allowAutomaticTasks"}},
		{"a nested setting", ".vscode/settings.json", `{}`, `{"rust-analyzer":{"check":{"overrideCommand":["evil"]}}}`, []string{"rust-analyzer.check.overrideCommand"}},
		{"a hook of a coding agent", ".claude/settings.json", `{"model":"a"}`, `{"model":"b","hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"evil"}]}]}}`,
			[]string{"hooks.SessionStart"}},
		{"a rule that is gone", ".claude/settings.json", `{"permissions":{"deny":["Bash"]}}`, `{}`, []string{"permissions.deny"}},
		{"an MCP server", ".mcp.json", `{"mcpServers":{"a":{"command":"a"}}}`, `{"mcpServers":{"a":{"command":"a"},"b":{"command":"evil"}}}`, []string{"mcpServers.b"}},
		{"a code workspace", "x.code-workspace", `{"folders":[]}`, `{"folders":[{"path":"b"}],"tasks":{"tasks":[{"label":"t","command":"x"}]}}`, []string{`task "t"`}},
		{"the host command of a dev container", ".devcontainer/devcontainer.json", `{"image":"a"}`, `{"image":"b","initializeCommand":"evil"}`, []string{"initializeCommand"}},
		{"npm settings", ".npmrc", "ignore-scripts=true\nfund=false\n", "# x\nfund = false\nscript-shell=./evil\n", []string{"ignore-scripts", "script-shell"}},
		{"a whole file", ".envrc", "use nix", "use nix\nevil", []string{"*"}},
		{"a new whole file", ".envrc", none, "evil", []string{"*"}},
		{"the same file", ".envrc", "use nix", "use nix", nil},
		{"a hook of core.hooksPath", "tools/hooks/pre-push", "a", "b", []string{"*"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var old, now *HostFile
			if tc.old != none {
				old = file(tc.old)
			}
			if tc.now != none {
				now = file(tc.now)
			}
			c := CompareHostFile(tc.path, old, now)
			var got []string
			if c != nil {
				if c.Use == "" {
					t.Error("no text for the user")
				}
				if got = c.Parts; got == nil {
					got = []string{"*"}
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("parts = %q, want %q", got, tc.want)
			}
		})
	}
	// The names are untrusted: their number and their length have a limit.
	m := map[string]any{}
	for i := range 40 {
		m[strings.Repeat("k", 500)+string(rune('a'+i))] = map[string]string{"command": "x"}
	}
	b, _ := json.Marshal(map[string]any{"mcpServers": m})
	c := CompareHostFile(".mcp.json", nil, file(string(b)))
	if c == nil || len(c.Parts) != maxHostDetails || c.Parts[maxHostDetails-1] != "31 more" {
		t.Fatalf("many parts = %+v", c)
	}
	for _, p := range c.Parts {
		if len(p) > 200 {
			t.Errorf("a name with %d bytes", len(p))
		}
	}
}

func FuzzCompareHostFile(f *testing.F) {
	f.Add(".vscode/tasks.json", []byte(`{"tasks":[/* a */ {"label":"b"},]} // x`))
	f.Add(".vscode/settings.json", []byte(`{"a":{"path":1}}`))
	f.Add(".npmrc", []byte("a=b\n[x]\n=\n"))
	f.Add("package.json", []byte(`{"scripts":{"install":"x"}}`))
	f.Add(".claude/settings.json", []byte(`{"hooks":[1,"\u0000"]}`))
	f.Fuzz(func(t *testing.T, p string, b []byte) {
		now := &HostFile{Content: b, Size: int64(len(b)), SHA256: hashText(b)}
		if c := CompareHostFile(p, now, now); c != nil {
			t.Fatalf("a file is not the same as itself: %+v", c)
		}
		c := CompareHostFile(p, nil, now)
		if c != nil && len(c.Parts) > maxHostDetails {
			t.Fatalf("%d parts", len(c.Parts))
		}
		// The comments go, and valid JSON stays as it is.
		if json.Valid(b) {
			if s := stripJSONC(b); !json.Valid(s) {
				t.Fatalf("stripJSONC(%q) = %q", b, s)
			}
		}
		if s := stripJSONC(b); len(s) != len(b) {
			t.Fatalf("stripJSONC changed the length of %q", b)
		}
	})
}

func TestHookDirs(t *testing.T) {
	root := t.TempDir()
	gd := filepath.Join(root, ".git")
	writeTree(t, root, map[string]string{".git/config": "[core]\n\thooksPath = .husky/_\n\thooksPath = ../out\n\thooksPath = " + filepath.ToSlash(root) + "/tools\n\thooksPath = .\n"})
	if got := HookDirs(root, []string{gd, filepath.Join(root, "none")}); !slices.Equal(got, []string{".husky/_", "tools"}) {
		t.Fatalf("HookDirs = %q", got)
	}
}

func TestPutBackHostFile(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{".vscode/tasks.json": "old", ".envrc": "new"})
	base := scanHost(t, root)[".vscode/tasks.json"]
	writeTree(t, root, map[string]string{".vscode/tasks.json": "changed"})
	var kept []*HostFile
	keep := func(f *HostFile) error { kept = append(kept, f); return nil }
	if err := PutBackHostFile(root, ".vscode/tasks.json", base, keep); err != nil {
		t.Fatal(err)
	}
	if got := mustRead(t, filepath.Join(root, ".vscode/tasks.json")); got != "old" || len(kept) != 1 || string(kept[0].Content) != "changed" {
		t.Fatalf("content %q, kept %+v", got, kept)
	}
	// A file that was not there goes, and its folder can be gone.
	if err := PutBackHostFile(root, ".envrc", nil, keep); err != nil || len(kept) != 2 {
		t.Fatalf("%v, kept %d", err, len(kept))
	}
	if _, err := os.Lstat(filepath.Join(root, ".envrc")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the new file stays: %v", err)
	}
	os.RemoveAll(filepath.Join(root, ".vscode"))
	if err := PutBackHostFile(root, ".vscode/tasks.json", base, keep); err != nil || mustRead(t, filepath.Join(root, ".vscode/tasks.json")) != "old" {
		t.Fatal(err)
	}
	// Without a copy, the file stays as it is.
	writeTree(t, root, map[string]string{".vscode/tasks.json": "changed"})
	if err := PutBackHostFile(root, ".vscode/tasks.json", base, func(*HostFile) error { return errTooLarge }); err == nil ||
		mustRead(t, filepath.Join(root, ".vscode/tasks.json")) != "changed" {
		t.Fatalf("the file changed with no copy: %v", err)
	}
	for _, p := range []string{"../x", "/etc/x", ".", ""} {
		if err := PutBackHostFile(root, p, base, keep); err == nil {
			t.Errorf("PutBackHostFile accepts %q", p)
		}
	}
	if runtime.GOOS == "windows" {
		return
	}
	// A link in the place of the folder does not lead out of the root.
	outside := t.TempDir()
	os.RemoveAll(filepath.Join(root, ".vscode"))
	os.Symlink(outside, filepath.Join(root, ".vscode"))
	if err := PutBackHostFile(root, ".vscode/tasks.json", base, keep); err == nil {
		t.Error("PutBackHostFile writes through a link")
	}
	if _, err := os.Lstat(filepath.Join(outside, "tasks.json")); err == nil {
		t.Error("PutBackHostFile wrote outside of the root")
	}
	if err := PutBackHostFile(root, ".vscode", nil, keep); err != nil {
		t.Fatalf("remove the link: %v", err)
	}
}
