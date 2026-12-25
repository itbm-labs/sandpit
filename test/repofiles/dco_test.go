package repofiles

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// dcoRepo is a Git repository with commits for scripts/dco-check.sh.
type dcoRepo struct {
	t   *testing.T
	dir string
	env []string
}

// newDCORepo returns a repository with one commit and the tag base on it.
func newDCORepo(t *testing.T) *dcoRepo {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("scripts/dco-check.sh needs a POSIX shell")
	}
	r := &dcoRepo{t: t, dir: t.TempDir()}
	r.env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	r.git("init", "-q", "-b", "main")
	r.commit("Ann", "ann@example.com", "first")
	r.git("tag", "base")
	return r
}

func (r *dcoRepo) git(args ...string) {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir, cmd.Env = r.dir, r.env
	if out, err := cmd.CombinedOutput(); err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// commit makes an empty commit with the message. The committer is always
// Com.
func (r *dcoRepo) commit(name, email, msg string) {
	r.t.Helper()
	r.git("-c", "user.name=Com", "-c", "user.email=com@example.com", "-c", "commit.gpgSign=false",
		"commit", "-q", "--allow-empty", "--author", name+" <"+email+">", "-m", msg)
}

// check runs the script and returns its exit code and its output.
func (r *dcoRepo) check(args ...string) (int, string) {
	r.t.Helper()
	script, err := filepath.Abs(filepath.Join(root, "scripts", "dco-check.sh"))
	if err != nil {
		r.t.Fatal(err)
	}
	cmd := exec.Command("sh", append([]string{script}, args...)...)
	cmd.Dir, cmd.Env = r.dir, r.env
	out, err := cmd.CombinedOutput()
	if err != nil && cmd.ProcessState == nil {
		r.t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), string(out)
}

func TestDCOCheck(t *testing.T) {
	for _, tc := range []struct {
		name, author, email, msg string
		ok                       bool
	}{
		{"author", "Ann", "ann@example.com", "x\n\nSigned-off-by: Ann <ann@example.com>", true},
		{"upper case", "Ann", "Ann@Example.com", "x\n\nsigned-off-by: Ann <ann@example.COM>", true},
		{"committer", "Ann", "ann@example.com", "x\n\nSigned-off-by: Com <com@example.com>", true},
		{"second line", "Ann", "ann@example.com", "x\n\nSigned-off-by: Bob <bob@example.com>\nSigned-off-by: Ann <ann@example.com>\nCo-Authored-By: Bob <bob@example.com>", true},
		{"Dependabot", "dependabot[bot]", "1+dependabot[bot]@users.noreply.example.com", "x\n\nSigned-off-by: dependabot[bot] <support@example.com>", true},
		{"no line", "Ann", "ann@example.com", "x", false},
		{"another person", "Ann", "ann@example.com", "x\n\nSigned-off-by: Bob <bob@example.com>", false},
		{"co-author", "Ann", "ann@example.com", "x\n\nCo-Authored-By: Ann <ann@example.com>", false},
		{"quoted line", "Ann", "ann@example.com", "x\n\nAdd \"Signed-off-by: Ann <ann@example.com>\"", false},
		{"no address", "Ann", "ann@example.com", "x\n\nSigned-off-by: Ann", false},
		{"pattern", "Ann", "a.n@example.com", "x\n\nSigned-off-by: Ann <ann@example.com>", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newDCORepo(t)
			r.commit(tc.author, tc.email, tc.msg)
			code, out := r.check("base", "HEAD")
			if tc.ok && code != 0 {
				t.Errorf("exit code %d, want 0:\n%s", code, out)
			}
			if !tc.ok && (code != 1 || !strings.Contains(out, "git rebase --signoff")) {
				t.Errorf("exit code %d, want 1 and the command that adds the line:\n%s", code, out)
			}
		})
	}
}

// The script names each commit with no sign-off, and only these. It does
// not look at merge commits and at the commits of the base.
func TestDCOCheckList(t *testing.T) {
	r := newDCORepo(t)
	r.git("switch", "-q", "-c", "topic")
	r.commit("Ann", "ann@example.com", "good one\n\nSigned-off-by: Ann <ann@example.com>")
	r.commit("Ann", "ann@example.com", "bad \x1b[31mone")
	r.commit("Bob", "bob@example.com", "bad two")
	r.git("switch", "-q", "main")
	r.commit("Ann", "ann@example.com", "on main")
	r.git("tag", "-f", "base")
	r.git("switch", "-q", "topic")
	r.git("-c", "user.name=Com", "-c", "user.email=com@example.com", "-c", "commit.gpgSign=false",
		"merge", "-q", "--no-ff", "-m", "merge main", "main")
	code, out := r.check("base")
	if code != 1 {
		t.Errorf("exit code %d, want 1", code)
	}
	for _, want := range []string{"bad [31mone\n", "bad two\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("the output does not name the commit %q", want)
		}
	}
	for _, bad := range []string{"good one", "on main", "merge main", "\x1b"} {
		if strings.Contains(out, bad) {
			t.Errorf("the output has %q", bad)
		}
	}
	if t.Failed() {
		t.Logf("%q", out)
	}
}

// A range that Git does not know gives the exit code 2, so that CI does not
// take it for a branch where all commits are good.
func TestDCOCheckErrors(t *testing.T) {
	r := newDCORepo(t)
	for _, args := range [][]string{{"unknown"}, {"base", "unknown"}, {"--all"}, {"a", "b", "c"}} {
		if code, out := r.check(args...); code != 2 {
			t.Errorf("%q: exit code %d, want 2:\n%s", args, code, out)
		}
	}
	if code, out := r.check("base", "HEAD"); code != 0 {
		t.Errorf("no commits: exit code %d, want 0:\n%s", code, out)
	}
}
