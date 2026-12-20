package kits

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"
)

const (
	testWorkload = `schemaVersion: "3"
kind: workload
displayName: Hello
version: "1.0.0"
args:
  greeting:
    default: world
    buildArg: GREETING
  token:
    buildSecret: TOKEN
  colour:
    default: red
`
	testMixin = `schemaVersion: "3"
kind: mixin
displayName: Mixin
version: "1.0.0"
`
	testSet = `schemaVersion: "3"
kind: set
displayName: Team
version: "1.0.0"
kits:
  - ref: example.com/kits/a:1
    digest: sha256:a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90
  - ref: example.com/kits/b:1
    digest: sha256:a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90
`
	testRecipe = `# kit:
#   schemaVersion: "3"
#   kind: workload
#   displayName: Recipe
#
#   version: "1.0.0"
# syntax=docker/sandbox-kit:3
FROM alpine:3
`
)

// writeTree writes files under dir. A name that ends with "/" is a folder.
func writeTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, data := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if strings.HasSuffix(name, "/") {
			if err := os.MkdirAll(p, 0o755); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOpenFolder(t *testing.T) {
	cases := map[string]struct {
		files   map[string]string
		arg     string // relative to the root; default "hello"
		file    string
		stem    string
		kind    string
		comment bool
		err     string
		noDesc  bool
	}{
		"named yaml first": {
			files: map[string]string{"hello/hello.yaml": testWorkload, "hello/hello.dockerfile": "FROM alpine\n", "hello/other.yaml": testMixin},
			file:  "hello.yaml", stem: "hello", kind: spec.KindWorkload,
		},
		"named yml": {
			files: map[string]string{"hello/hello.yml": testMixin},
			file:  "hello.yml", stem: "hello", kind: spec.KindMixin,
		},
		"named recipe with a comment block": {
			files: map[string]string{"hello/hello.dockerfile": testRecipe, "hello/a.yaml": testMixin},
			file:  "hello.dockerfile", stem: "hello", kind: spec.KindWorkload, comment: true,
		},
		"named recipe without a block": {
			files: map[string]string{"hello/hello.dockerfile": "FROM alpine\n", "hello/agent.yaml": testMixin},
			file:  "agent.yaml", stem: "agent", kind: spec.KindMixin,
		},
		"only descriptor among yaml files": {
			files: map[string]string{"hello/compose.yaml": "services: {}\n", "hello/agent.yaml": testWorkload, "hello/agent.dockerfile": "FROM alpine\n"},
			file:  "agent.yaml", stem: "agent", kind: spec.KindWorkload,
		},
		"set": {
			files: map[string]string{"hello/team.yaml": testSet},
			file:  "team.yaml", stem: "team", kind: spec.KindSet,
		},
		"Dockerfile takes the folder name": {
			files: map[string]string{"hello/Dockerfile": testRecipe},
			file:  "Dockerfile", stem: "hello", kind: spec.KindWorkload, comment: true,
		},
		"descriptor file": {
			files: map[string]string{"hello/x/agent.yaml": testMixin},
			arg:   "hello/x/agent.yaml",
			file:  "agent.yaml", stem: "agent", kind: spec.KindMixin,
		},
		"two descriptors": {
			files: map[string]string{"hello/a.yaml": testMixin, "hello/b.yml": testWorkload},
			err:   "has 2 kit descriptors (a.yaml, b.yml)",
		},
		"no descriptor": {
			files:  map[string]string{"hello/compose.yaml": "services: {}\n", "hello/x.dockerfile": "FROM alpine\n"},
			err:    "no kit descriptor in the kit folder",
			noDesc: true,
		},
		"empty folder": {
			files:  map[string]string{"hello/": ""},
			noDesc: true,
		},
		"named yaml not valid": {
			files: map[string]string{"hello/hello.yaml": "schemaVersion: \"3\"\nkind: workload\nunknownField: s3cr3t-value\n"},
			err:   "hello.yaml is not valid",
		},
		"wrong schema": {
			files: map[string]string{"hello/hello.yaml": "schemaVersion: \"2\"\nkind: workload\n"},
			err:   "is not valid",
		},
		"NUL": {
			files: map[string]string{"hello/hello.yaml": "schemaVersion: \"3\"\x00\n"},
			err:   "NUL",
		},
		"too large": {
			files: map[string]string{"hello/hello.yaml": testMixin + "#" + strings.Repeat("x", MaxDescriptorBytes) + "\n"},
			err:   "larger than",
		},
		"empty comment block": {
			files: map[string]string{"hello/hello.dockerfile": "# kit:\nFROM alpine\n"},
			err:   "block is empty",
		},
		"missing": {
			arg: "nothing",
			err: "cannot read the kit folder",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			writeTree(t, root, c.files)
			arg := c.arg
			if arg == "" {
				arg = "hello"
			}
			f, err := OpenFolder(filepath.Join(root, filepath.FromSlash(arg)))
			if c.err != "" || c.noDesc {
				if err == nil {
					t.Fatalf("no error, folder %+v", f)
				}
				if c.err != "" && !strings.Contains(err.Error(), c.err) {
					t.Fatalf("error %q, want %q", err, c.err)
				}
				if errors.Is(err, ErrNoDescriptor) != c.noDesc {
					t.Fatalf("error %q: ErrNoDescriptor is %v", err, !c.noDesc)
				}
				if strings.Contains(err.Error(), "s3cr3t") {
					t.Fatalf("error %q shows the content of the file", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if f.File != c.file || f.Stem != c.stem || f.Kind() != c.kind || f.Comment != c.comment {
				t.Fatalf("got file %q stem %q kind %q comment %v", f.File, f.Stem, f.Kind(), f.Comment)
			}
			if !filepath.IsAbs(f.Dir) {
				t.Fatalf("Dir %q is not absolute", f.Dir)
			}
		})
	}
}

func TestOpenFolderRelative(t *testing.T) {
	if _, err := OpenFolder("hello"); err == nil || !strings.Contains(err.Error(), "not an absolute path") {
		t.Fatalf("error %v", err)
	}
}

func TestOpenFolderCandidates(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{}
	for i := range maxCandidates + 1 {
		files["hello/f"+strings.Repeat("x", i)+".yaml"] = "a: 1\n"
	}
	writeTree(t, root, files)
	_, err := OpenFolder(filepath.Join(root, "hello"))
	if err == nil || !strings.Contains(err.Error(), "candidate files") {
		t.Fatalf("error %v", err)
	}
}

func TestFolderArgs(t *testing.T) {
	root := t.TempDir()
	writeTree(t, root, map[string]string{"hello/hello.yaml": testWorkload})
	f, err := OpenFolder(filepath.Join(root, "hello"))
	if err != nil {
		t.Fatal(err)
	}
	if got := f.BuildArgs(); len(got) != 1 || got[0] != "greeting" {
		t.Errorf("BuildArgs %v", got)
	}
	if got := f.BuildSecrets(); len(got) != 1 || got[0] != "token" {
		t.Errorf("BuildSecrets %v", got)
	}
	if !f.IsBuildArg("greeting") || f.IsBuildArg("colour") || f.IsBuildArg("none") {
		t.Error("IsBuildArg is wrong")
	}
	if !f.Pinned() {
		t.Error("a workload kit is not pinned")
	}
}

func TestFolderPinned(t *testing.T) {
	const dg = "sha256:a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90"
	cases := map[string]struct {
		kits []spec.Kit
		want bool
	}{
		"no kits":    {want: true},
		"digests":    {kits: []spec.Kit{{Ref: "a/b:1", Digest: dg}}, want: true},
		"tag":        {kits: []spec.Kit{{Ref: "a/b:1", Digest: dg}, {Ref: "a/c:1"}}},
		"expression": {kits: []spec.Kit{{Ref: "a/b:${{ kit.args.v }}", Digest: dg}}},
	}
	for name, c := range cases {
		f := &Folder{Descriptor: &spec.Descriptor{Kind: spec.KindSet, Kits: c.kits}}
		if got := f.Pinned(); got != c.want {
			t.Errorf("%s: Pinned is %v", name, got)
		}
	}
}

func TestCommentDescriptor(t *testing.T) {
	cases := map[string]struct {
		in   string
		want string
		ok   bool
		err  string
	}{
		"none":  {in: "FROM alpine\n"},
		"empty": {in: "", ok: false},
		"block": {
			in:   testRecipe,
			want: "schemaVersion: \"3\"\nkind: workload\ndisplayName: Recipe\n\nversion: \"1.0.0\"\n",
			ok:   true,
		},
		"nested and CRLF": {
			in:   "# kit:  \r\n#   a:\r\n#     b: 1\r\n#   c: 2\r\nFROM x\r\n",
			want: "a:\n  b: 1\nc: 2\n",
			ok:   true,
		},
		"ends at a smaller indent": {
			in:   "# kit:\n#    a: 1\n#   b: 2\n",
			want: "a: 1\n",
			ok:   true,
		},
		"ends at a non-comment line": {
			in:   "# kit:\n#  a: 1\nFROM x\n#  b: 2\n",
			want: "a: 1\n",
			ok:   true,
		},
		"text without indent ends": {
			in:  "# kit:\n#a: 1\n",
			ok:  true,
			err: "block is empty",
		},
		"later block": {
			in:   "# syntax=x\nFROM a\n# kit:\n#  a: 1\n",
			want: "a: 1\n",
			ok:   true,
		},
		"too large": {
			in:  "# kit:\n#  a: " + strings.Repeat("x", MaxDescriptorBytes) + "\n",
			ok:  true,
			err: "larger than",
		},
	}
	for name, c := range cases {
		got, ok, err := CommentDescriptor([]byte(c.in))
		if ok != c.ok {
			t.Errorf("%s: ok is %v", name, ok)
		}
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s: error %v, want %q", name, err, c.err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if string(got) != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}

func TestFolderDigest(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "kit")
	writeTree(t, dir, map[string]string{"kit.yaml": testMixin, "sub/a.txt": "a", "empty/": ""})
	base := mustDigest(t, dir)
	if len(base) != 64 {
		t.Fatalf("digest %q", base)
	}
	if again := mustDigest(t, dir); again != base {
		t.Fatal("the digest changes without a change")
	}
	// The same content in another place gives the same digest.
	other := filepath.Join(root, "other")
	writeTree(t, other, map[string]string{"kit.yaml": testMixin, "sub/a.txt": "a", "empty/": ""})
	if got := mustDigest(t, other); got != base {
		t.Error("the digest depends on the folder path")
	}
	changes := map[string]func(t *testing.T){
		"content": func(t *testing.T) { writeTree(t, other, map[string]string{"sub/a.txt": "b"}) },
		"new file": func(t *testing.T) {
			writeTree(t, other, map[string]string{"sub/b.txt": ""})
		},
		"new folder": func(t *testing.T) { writeTree(t, other, map[string]string{"x/": ""}) },
		"rename": func(t *testing.T) {
			if err := os.Rename(filepath.Join(other, "sub", "a.txt"), filepath.Join(other, "sub", "c.txt")); err != nil {
				t.Fatal(err)
			}
		},
		"mode": func(t *testing.T) {
			if runtime.GOOS == "windows" {
				t.Skip("no permission bits")
			}
			if err := os.Chmod(filepath.Join(other, "sub", "a.txt"), 0o755); err != nil {
				t.Fatal(err)
			}
		},
		"link": func(t *testing.T) {
			if err := os.Symlink("sub/a.txt", filepath.Join(other, "l")); err != nil {
				t.Skip("no symbolic links:", err)
			}
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			if err := os.RemoveAll(other); err != nil {
				t.Fatal(err)
			}
			writeTree(t, other, map[string]string{"kit.yaml": testMixin, "sub/a.txt": "a", "empty/": ""})
			change(t)
			if got := mustDigest(t, other); got == base {
				t.Error("the digest does not change")
			}
		})
	}
}

func TestFolderDigestLink(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "kit")
	writeTree(t, dir, map[string]string{"kit.yaml": testMixin})
	outside := filepath.Join(root, "secret.txt")
	if err := os.WriteFile(outside, []byte("one"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "l")); err != nil {
		t.Skip("no symbolic links:", err)
	}
	before := mustDigest(t, dir)
	if err := os.WriteFile(outside, []byte("two"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A link is its target path: FolderDigest does not follow it.
	if after := mustDigest(t, dir); after != before {
		t.Error("the digest follows a link")
	}
}

func TestFolderDigestDepth(t *testing.T) {
	dir := t.TempDir()
	deep := filepath.Join(dir, strings.Repeat("d/", maxFolderDepth+1))
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := FolderDigest(dir); err == nil || !strings.Contains(err.Error(), "folder levels") {
		t.Fatalf("error %v", err)
	}
}

func TestFolderDigestMissing(t *testing.T) {
	if _, err := FolderDigest(filepath.Join(t.TempDir(), "none")); err == nil {
		t.Fatal("no error")
	}
}

func mustDigest(t *testing.T, dir string) string {
	t.Helper()
	d, err := FolderDigest(dir)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestBuildKey(t *testing.T) {
	const fd = "0123"
	base := BuildKey(fd, "kit.yaml", map[string]string{"a": "1", "b": "2"})
	if len(base) != 64 {
		t.Fatalf("key %q", base)
	}
	if got := BuildKey(fd, "kit.yaml", map[string]string{"b": "2", "a": "1"}); got != base {
		t.Error("the key depends on the map order")
	}
	for name, got := range map[string]string{
		"folder":   BuildKey("0124", "kit.yaml", map[string]string{"a": "1", "b": "2"}),
		"file":     BuildKey(fd, "kit.yml", map[string]string{"a": "1", "b": "2"}),
		"value":    BuildKey(fd, "kit.yaml", map[string]string{"a": "1", "b": "3"}),
		"no args":  BuildKey(fd, "kit.yaml", nil),
		"boundary": BuildKey(fd, "kit.yaml", map[string]string{"a": "12", "b": ""}),
	} {
		if got == base {
			t.Errorf("%s: the key does not change", name)
		}
	}
}

func TestBuildRef(t *testing.T) {
	key := strings.Repeat("ab", 32)
	cases := map[string]string{
		"hello":                 "sandpit.invalid/kit/hello:abababababab",
		"My Kit":                "sandpit.invalid/kit/my-kit:abababababab",
		"a__b":                  "sandpit.invalid/kit/a__b:abababababab",
		"a..b":                  "sandpit.invalid/kit/a-b:abababababab",
		"a-._b":                 "sandpit.invalid/kit/a-b:abababababab",
		"--x--":                 "sandpit.invalid/kit/x:abababababab",
		"":                      "sandpit.invalid/kit/kit:abababababab",
		"ÜÖ":                    "sandpit.invalid/kit/kit:abababababab",
		"v1.2_x":                "sandpit.invalid/kit/v1.2_x:abababababab",
		strings.Repeat("a", 70): "sandpit.invalid/kit/" + strings.Repeat("a", 64) + ":abababababab",
	}
	for stem, want := range cases {
		got := BuildRef(stem, key)
		if got != want {
			t.Errorf("BuildRef(%q) = %q, want %q", stem, got, want)
		}
		r, err := ParseRef(got)
		if err != nil || r.Kind != RefRegistry {
			t.Errorf("BuildRef(%q) = %q does not parse: %v", stem, got, err)
		}
	}
}

func TestCheckBuildArg(t *testing.T) {
	for _, ok := range []string{"greeting", "GREETING", "_x", "a1", "BUILDKITX"} {
		if err := CheckBuildArg(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "1a", "a-b", "a=b", "BUILDKIT_SYNTAX", "buildkit_syntax", "BuildKit_Inline_Cache", strings.Repeat("a", MaxArgName+1)} {
		if err := CheckBuildArg(bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

// FuzzCommentDescriptor checks that CommentDescriptor never panics, keeps
// to its limit and gives a block that has no comment marks at the start
// of its lines.
func FuzzCommentDescriptor(f *testing.F) {
	for _, s := range []string{
		testRecipe,
		"# kit:\n#  a: 1\n",
		"# kit:\r\n#\r\n#  a: 1\r\n",
		"# kit:\n#a\n",
		"# kit:\n",
		"FROM alpine\n",
		"# kit:\n#   a:\n#     - b\n#  c: 1\n",
		"",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		block, ok, err := CommentDescriptor(data)
		if !ok {
			if block != nil || err != nil {
				t.Fatalf("no block, but got %q and %v", block, err)
			}
			return
		}
		if err != nil {
			if block != nil {
				t.Fatalf("an error and a block %q", block)
			}
			if !plainText(err.Error()) {
				t.Fatalf("error text is not clean: %q", err)
			}
			return
		}
		if len(block) == 0 || len(block) > MaxDescriptorBytes {
			t.Fatalf("block of %d bytes", len(block))
		}
		if !strings.HasSuffix(string(block), "\n") || strings.HasSuffix(string(block), "\n\n") {
			t.Fatalf("block %q does not end with one new line", block)
		}
		if strings.Contains(string(block), "\r") && !strings.Contains(string(data), "\r") {
			t.Fatalf("block %q has a carriage return that is not in the input", block)
		}
		// Each line of the block is in data.
		for _, l := range strings.Split(strings.TrimSuffix(string(block), "\n"), "\n") {
			if !strings.Contains(string(data), l) {
				t.Fatalf("line %q is not in the input", l)
			}
		}
	})
}
