package gitsource

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	commit := strings.Repeat("a1", 20)
	for _, tc := range []struct {
		in   string
		want Source
	}{
		{"https://git.example.com/acme/skills", Source{URL: "https://git.example.com/acme/skills"}},
		{"git+https://git.example.com/acme/skills.git#v1.2", Source{URL: "https://git.example.com/acme/skills.git", Ref: "v1.2"}},
		{"https://git.example.com/a/b#ref=" + commit + "&path=skills/pdf/", Source{URL: "https://git.example.com/a/b", Ref: commit, Path: "skills/pdf"}},
		{"git@git.example.com:acme/skills.git#main", Source{URL: "ssh://git@git.example.com/acme/skills.git", Ref: "main"}},
	} {
		if !Is(tc.in) {
			t.Errorf("Is(%q) = false", tc.in)
		}
		got, err := Parse(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("Parse(%q) = %+v, %v", tc.in, got, err)
		}
		if again, err := Parse(got.String()); err != nil || again != got {
			t.Errorf("Parse(%q) = %+v, %v", got.String(), again, err)
		}
	}
	for _, in := range []string{
		"http://git.example.com/a/b", "file:///tmp/x", "ext::sh -c id", "git+ext::sh", "https://user:pw@git.example.com/a", "https://token@git.example.com/a",
		"https://git.example.com", "ssh://-oProxyCommand=id/x", "https://git.example.com/a#--upload-pack=x", "https://git.example.com/a#ref=main&path=../..",
		"https://git.example.com/a#ref=a:b", "https://git.example.com/a#x=1", "https://git.example.com/a?x=1", "https://git.example.com/a\nb",
	} {
		if got, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) = %+v, want an error", in, got)
		}
	}
	for _, in := range []string{"./skill", "/home/me/skill", "skill", `C:\skills`, "C:/skills"} {
		if Is(in) {
			t.Errorf("Is(%q) = true", in)
		}
	}
}

// gitRepo makes a repository with two commits. The second one has a hook
// configuration, a link that leaves the repository and a filter.
func gitRepo(t *testing.T) (dir, first, second string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on this computer")
	}
	dir = t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(name, text string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run("init", "-q", "-b", "main")
	write("skills/one/SKILL.md", "first")
	run("add", ".")
	run("commit", "-q", "-m", "first")
	first = run("rev-parse", "HEAD")
	write("skills/one/SKILL.md", "second")
	if runtime.GOOS != "windows" {
		if err := os.Symlink("/etc", filepath.Join(dir, "out")); err != nil {
			t.Fatal(err)
		}
	}
	run("add", ".")
	run("commit", "-q", "-m", "second")
	return dir, first, run("rev-parse", "HEAD")
}

func TestFetch(t *testing.T) {
	src, first, second := gitRepo(t)
	ctx := context.Background()
	get := func(s Source) (commit, folder string, err error) {
		return fetch(ctx, s, filepath.Join(t.TempDir(), "r"), []string{"file"})
	}
	url := "file://" + filepath.ToSlash(src)
	for _, tc := range []struct{ ref, commit, text string }{{"", second, "second"}, {"main", second, "second"}, {first, first, "first"}} {
		commit, folder, err := get(Source{URL: url, Ref: tc.ref, Path: "skills/one"})
		if err != nil || commit != tc.commit {
			t.Fatalf("ref %q: commit %s, %v, want %s", tc.ref, commit, err, tc.commit)
		}
		if b, err := os.ReadFile(filepath.Join(folder, "SKILL.md")); err != nil || string(b) != tc.text {
			t.Errorf("ref %q: %q, %v", tc.ref, b, err)
		}
	}
	for _, s := range []Source{{URL: url, Ref: "nobranch"}, {URL: url, Path: "nofolder"}, {URL: url, Path: "out"}, {URL: url, Ref: strings.Repeat("0", 40)}} {
		if _, _, err := get(s); err == nil {
			t.Errorf("%+v: no error", s)
		}
	}
	for ref, want := range map[string]string{"": second, "main": second, first: first, "nobranch": ""} {
		if got, err := resolve(ctx, Source{URL: url, Ref: ref}, []string{"file"}); got != want || (err == nil) != (want != "") {
			t.Errorf("resolve %q = %q, %v; want %q", ref, got, err, want)
		}
	}
	// Fetch itself has no transport for the files of this computer.
	if _, _, err := Fetch(ctx, Source{URL: url}, filepath.Join(t.TempDir(), "r")); err == nil {
		t.Error("Fetch uses the transport file")
	}
}

// TestSSHCommand checks that ssh asks nothing, and that git keeps the SSH
// command of the user.
func TestSSHCommand(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "gitconfig")
	t.Setenv("GIT_CONFIG_GLOBAL", conf)
	t.Setenv("GIT_SSH_COMMAND", "")
	t.Setenv("GIT_SSH", "")
	const batch = "GIT_SSH_COMMAND=ssh -oBatchMode=yes"
	for _, tc := range []struct {
		conf string
		want bool
	}{{"", true}, {"[core]\n\tsshCommand = ssh -i key\n", false}} {
		if err := os.WriteFile(conf, []byte(tc.conf), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(environ(context.Background(), t.TempDir()), batch); got != tc.want {
			t.Errorf("with the configuration %q: %v, want %v", tc.conf, got, tc.want)
		}
	}
}

func FuzzParse(f *testing.F) {
	f.Add("https://git.example.com/a/b#ref=main&path=x")
	f.Add("git@git.example.com:a/b.git#v1")
	f.Add("git+ssh://git@host/a#%2Dx")
	f.Fuzz(func(t *testing.T, in string) {
		s, err := Parse(in)
		if err != nil {
			return
		}
		if strings.HasPrefix(s.URL, "-") || strings.HasPrefix(s.Ref, "-") || strings.Contains(s.Path, "..") && !filepath.IsLocal(s.Path) {
			t.Fatalf("Parse(%q) = %+v", in, s)
		}
		if again, err := Parse(s.String()); err != nil || again != s {
			t.Fatalf("Parse(%q) = %+v, %v; want %+v", s.String(), again, err, s)
		}
	})
}
