package skills

import (
	"archive/tar"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

const manifest = "---\nname: pdf\ndescription: Works with\n  PDF files\nlicense: Apache-2.0\nallowed-tools: [Read]\n---\n# PDF\n"

type file struct {
	name, text string
	mode       int64
}

func tarOf(t *testing.T, files ...file) []byte {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, f := range files {
		h := &tar.Header{Typeflag: tar.TypeReg, Name: f.name, Size: int64(len(f.text)), Mode: f.mode}
		if strings.HasPrefix(f.text, "->") {
			h.Typeflag, h.Linkname, h.Size = tar.TypeSymlink, f.text[2:], 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			if _, err := tw.Write([]byte(f.text)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestParseHead(t *testing.T) {
	for _, tc := range []struct {
		name, in string
		want     Head
		bad      bool
	}{
		{"all", manifest, Head{"pdf", "Works with PDF files", "Apache-2.0"}, false},
		{"windows", strings.ReplaceAll(manifest, "\n", "\r\n"), Head{"pdf", "Works with PDF files", "Apache-2.0"}, false},
		{"no head", "# PDF\n", Head{}, false},
		{"empty", "---\n---\n", Head{}, false},
		{"control characters", "---\nname: \"a\\e[31mb\"\n---\n", Head{Name: "a [31mb"}, false},
		{"other types", "---\nname: [a]\ndescription: {a: b}\n---\n", Head{}, false},
		{"no end", "---\nname: pdf\n", Head{}, true},
		{"no YAML", "---\n\t{\n---\n", Head{}, true},
		{"a list", "---\n- a\n---\n", Head{}, true},
	} {
		got, err := ParseHead([]byte(tc.in))
		if tc.bad != (err != nil) || !tc.bad && got != tc.want {
			t.Errorf("%s: %+v, %v", tc.name, got, err)
		}
	}
}

func TestStore(t *testing.T) {
	st := NewStore(filepath.Join(t.TempDir(), "skills"))
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	st.now = func() time.Time { return now }
	if list, err := st.List(); err != nil || len(list) != 0 {
		t.Fatalf("empty store: %v, %v", list, err)
	}
	src := Skill{Source: "/home/me/pdf", Scope: ScopeUser}
	files := []file{{Manifest, manifest, 0o644}, {"scripts/run.sh", "#!/bin/sh\n", 0o755}, {"LICENSE.txt", "\n  Apache License\n", 0o644}}
	first, err := st.Put(src, bytes.NewReader(tarOf(t, files...)), false)
	if err != nil {
		t.Fatal(err)
	}
	if first.Name != "pdf" || first.License != "Apache-2.0" || first.Files != 3 || !first.Added.Equal(now) || !strings.HasPrefix(first.Digest, "sha256:") {
		t.Errorf("skill %+v", first)
	}
	if _, err := st.Put(src, bytes.NewReader(tarOf(t, files...)), false); !errors.Is(err, ErrExists) {
		t.Errorf("the second add: %v", err)
	}
	// The order of the stream does not change the digest, and the content does.
	now = now.Add(time.Hour)
	slices.Reverse(files)
	again, err := st.Put(src, bytes.NewReader(tarOf(t, files...)), true)
	if err != nil || again.Digest != first.Digest || !again.Added.Equal(first.Added) || !again.Updated.Equal(now) {
		t.Errorf("replace %+v, %v", again, err)
	}
	files[0].text = "\nMIT\n"
	files[2].text = "# No head\n"
	project := Skill{Name: "pdf", Source: "https://git.example.com/a", Commit: strings.Repeat("ab", 20), Scope: ScopeProject, Workspace: "/src/app", Agents: []string{"claude"}}
	other, err := st.Put(project, bytes.NewReader(tarOf(t, files...)), false)
	if err != nil || other.Digest == first.Digest || other.License != "LICENSE.txt: MIT" {
		t.Fatalf("project skill %+v, %v", other, err)
	}

	for _, tc := range []struct{ agent, workspace, want string }{
		{"claude", "/src/app", ScopeProject}, {"claude", "/src/app/sub", ScopeProject}, {"claude", "/src/apple", ScopeUser},
		{"codex", "/src/app", ScopeUser}, {"claude", "", ScopeUser},
	} {
		var got []string
		if err := st.Read(tc.agent, tc.workspace, func(sk Skill, dir string) {
			got = append(got, sk.Scope)
			fi, err := os.Stat(filepath.Join(dir, "scripts", "run.sh"))
			if err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700 {
				t.Errorf("the script: %v, %v", fi, err)
			}
		}); err != nil || !slices.Equal(got, []string{tc.want}) {
			t.Errorf("%+v: %v, %v", tc, got, err)
		}
	}

	if _, err := st.Remove("pdf", ScopeProject, "/src/other"); !errors.Is(err, ErrNotFound) {
		t.Errorf("remove of another project: %v", err)
	}
	if _, err := st.Remove("pdf", ScopeUser, ""); err != nil {
		t.Error(err)
	}
	if err := os.Mkdir(filepath.Join(st.dir, ".new-1"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := st.Clean(); err != nil {
		t.Error(err)
	}
	list, err := st.List()
	if err != nil || len(list) != 1 || list[0].Scope != ScopeProject {
		t.Errorf("list %+v, %v", list, err)
	}
	if des, _ := os.ReadDir(st.dir); len(des) != 1 {
		t.Errorf("the store has other folders: %v", des)
	}
}

func TestPutRefused(t *testing.T) {
	st := NewStore(t.TempDir())
	good := file{Manifest, manifest, 0o644}
	src := Skill{Source: "/x", Scope: ScopeUser}
	for _, tc := range []struct {
		name string
		sk   Skill
		data []byte
	}{
		{"no manifest", src, tarOf(t, file{"a/" + Manifest, manifest, 0o644})},
		{"parent", src, tarOf(t, good, file{"../x", "x", 0o644})},
		{"absolute", src, tarOf(t, good, file{"/etc/x", "x", 0o644})},
		{"link", src, tarOf(t, good, file{"x", "->/etc/passwd", 0o644})},
		{"two times", src, tarOf(t, good, file{"skill.md", "x", 0o644})},
		{"file and folder", src, tarOf(t, good, file{"a", "x", 0o644}, file{"a/b", "x", 0o644})},
		{"stream name", src, tarOf(t, good, file{"a:b", "x", 0o644})},
		{"no tar", src, []byte(strings.Repeat("x", 2000))},
		{"bad name", Skill{Name: "../x", Source: "/x", Scope: ScopeUser}, tarOf(t, good)},
		{"no name", src, tarOf(t, file{Manifest, "# x", 0o644})},
		{"password", Skill{Source: "https://u:pw@h/x", Scope: ScopeUser}, tarOf(t, good)},
		{"short commit", Skill{Source: "/x", Commit: "abc", Scope: ScopeUser}, tarOf(t, good)},
		{"project with no workspace", Skill{Source: "/x", Scope: ScopeProject}, tarOf(t, good)},
		{"no scope", Skill{Source: "/x"}, tarOf(t, good)},
	} {
		if _, err := st.Put(tc.sk, bytes.NewReader(tc.data), true); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", tc.name, err)
		}
	}
	if des, _ := os.ReadDir(st.dir); len(des) != 0 {
		t.Errorf("a refused skill left %v", des)
	}
}

func TestPack(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"a/" + Manifest: manifest, "a/ref/x.md": "x", "a/.git/config": "x", "a/.env": "KEY=1", "b/deep/" + Manifest: "# b", "node_modules/c/" + Manifest: "# c",
	} {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	files := 2
	if err := os.Symlink("ref/x.md", filepath.Join(dir, "a", "in.md")); err == nil {
		files++
		if err := os.Symlink("../b", filepath.Join(dir, "a", "out")); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := Find(dir); err != nil || !slices.Equal(got, []string{"a", "b/deep"}) {
		t.Errorf("Find = %v, %v", got, err)
	}
	var b bytes.Buffer
	notes, err := Pack(filepath.Join(dir, "a"), &b)
	if err != nil {
		t.Fatal(err)
	}
	if s := strings.Join(notes, "\n"); !strings.Contains(s, ".env") || files == 3 && !strings.Contains(s, "out") {
		t.Errorf("notes %q", s)
	}
	sk, err := Inspect(Skill{Source: "/x"}, &b)
	if err != nil || sk.Name != "pdf" || sk.Files != files {
		t.Errorf("Inspect = %+v, %v, want %d files", sk, err, files)
	}
	if _, err := Pack(dir, &b); !errors.Is(err, ErrInvalid) {
		t.Errorf("a folder with no skill: %v", err)
	}
}

func FuzzParseHead(f *testing.F) {
	f.Add([]byte(manifest))
	f.Add([]byte("---\nname: &a [*a]\n---\n"))
	f.Fuzz(func(t *testing.T, in []byte) {
		h, err := ParseHead(in)
		if err != nil {
			return
		}
		for _, s := range []string{h.Name, h.Description, h.License} {
			if len([]rune(s)) > maxDescription+3 || strings.ContainsAny(s, "\x00\x1b\n\r\x7f") {
				t.Fatalf("unsafe text %q", s)
			}
		}
	})
}

// FuzzPut sends a stream of a client to the store. No file comes outside of the
// store.
func FuzzPut(f *testing.F) {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: Manifest, Size: int64(len(manifest)), Mode: 0o644})
	_, _ = tw.Write([]byte(manifest))
	_ = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "../x", Mode: 0o644})
	_ = tw.Close()
	f.Add(b.Bytes())
	f.Fuzz(func(t *testing.T, in []byte) {
		top := t.TempDir()
		st := NewStore(filepath.Join(top, "skills"))
		_, err := st.Put(Skill{Source: "/x", Scope: ScopeUser}, bytes.NewReader(in), true)
		if err != nil && !errors.Is(err, ErrInvalid) {
			// A name that the file system does not take, and no more.
			var pe *os.PathError
			if !errors.As(err, &pe) {
				t.Fatal(err)
			}
		}
		if des, _ := os.ReadDir(top); len(des) > 1 {
			t.Fatalf("a file outside of the store: %v", des)
		}
	})
}
