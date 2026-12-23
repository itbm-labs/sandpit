//go:build linux

package agent

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

func TestGitIdentityAppend(t *testing.T) {
	tests := []struct {
		name, data, want string
	}{
		{"empty", "", "[user]\n\tname = \"Ann Example\"\n\temail = \"ann@example.com\"\n"},
		{"has both", "[user]\n\tname = A\n\temail = a@b\n", ""},
		{"has name", "[User]\n  Name = A\n[core]\n\teditor = vi", "\n[user]\n\temail = \"ann@example.com\"\n"},
		{"other section", "[core]\n\tname = x\n", "[user]\n\tname = \"Ann Example\"\n\temail = \"ann@example.com\"\n"},
		{"inline", "[user] email = a@b\n", "[user]\n\tname = \"Ann Example\"\n"},
		{"subsection", "[user \"x\"]\n\tname = A\n", "[user]\n\tname = \"Ann Example\"\n\temail = \"ann@example.com\"\n"},
	}
	for _, tt := range tests {
		if got := gitIdentityAppend(tt.data, "Ann Example", "ann@example.com"); got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}
	if got := gitQuote("a\"b\\c\nd"); got != `"a\"b\\cd"` {
		t.Fatalf("quote %q", got)
	}
}

func TestEnsureGitIdentity(t *testing.T) {
	root := t.TempDir()
	s := sysRoot(root)
	if err := os.MkdirAll(s.path("/home/agent"), 0o755); err != nil {
		t.Fatal(err)
	}
	uid, gid := os.Getuid(), os.Getgid()
	if os.Geteuid() == 0 {
		uid, gid = 30033, 30033
	}
	changed, err := s.ensureGitIdentity("/home/agent", uid, gid, "Ann", "ann@example.com")
	if err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	p := s.path("/home/agent/.gitconfig")
	if got := readTestFile(t, p); got != "[user]\n\tname = \"Ann\"\n\temail = \"ann@example.com\"\n" {
		t.Fatalf("got %q", got)
	}
	fi, _ := os.Stat(p)
	if st := fi.Sys().(*syscall.Stat_t); int(st.Uid) != uid {
		t.Fatalf("owner %d", st.Uid)
	}
	if changed, err := s.ensureGitIdentity("/home/agent", uid, gid, "Ann", "ann@example.com"); err != nil || changed {
		t.Fatalf("second run: %v %v", changed, err)
	}
	// A link at ~/.gitconfig is refused.
	_ = os.Remove(p)
	if err := os.Symlink("/etc/passwd", p); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ensureGitIdentity("/home/agent", uid, gid, "Ann", ""); err == nil {
		t.Fatal("no error for a link")
	}
}

// tckName is the name of the kit TCK: a value that needs quotes and that a
// shell would run.
const tckName = `Kit TCK "Author"; $(false)`

// tckBlock is the [user] section that setGitIdentity adds for tckName.
const tckBlock = "[user]\n\tname = \"Kit TCK \\\"Author\\\"; $(false)\"\n\temail = \"kit-tck@example.invalid\"\n"

func TestSetGitIdentity(t *testing.T) {
	tests := []struct {
		name, data, want string
	}{
		{"empty", "", ""},
		{"image identity", "[user]\n\tname = Image Author\n\temail = image@example.invalid\n[alias]\n\tkit-tck-guest = status\n",
			"[alias]\n\tkit-tck-guest = status\n"},
		{"other user keys", "[user]\n\tname = A\n\tsigningkey = K\n", "[user]\n\tsigningkey = K\n"},
		{"comment in the section", "[user]\n# mine\n\tname = A\n", "[user]\n# mine\n"},
		{"inline entry", "[user] name = A\n[core]\n\teditor = vi\n", "[core]\n\teditor = vi\n"},
		{"inline entry and key", "[user] name = A\n\tsigningkey = K\n", "[user] \n\tsigningkey = K\n"},
		{"two entries on a line", "[user]\n\tname = A\n\temail = a@b ; old\n", ""},
		{"subsection", "[user \"x\"]\n\tname = A\n", "[user \"x\"]\n\tname = A\n"},
		{"dotted subsection", "[user.x]\n\tname = A\n", "[user.x]\n\tname = A\n"},
		{"other section", "[core]\n\tname = x\n", "[core]\n\tname = x\n"},
		{"case", "[User]\n\tNAME = A\n\tEmail=b\n", ""},
		{"no value", "[user]\n\tname\n[core]\n\tbare\n", "[core]\n\tbare\n"},
		{"CRLF", "[user]\r\n\tname = A\r\n[core]\r\n\teditor = vi\r\n", "[core]\r\n\teditor = vi\r\n"},
		{"continued value", "[user]\n\tname = A \\\n  B\n\temail = x\n[core]\n\tx = 1\n", "[core]\n\tx = 1\n"},
		{"quoted comment sign", "[user]\n\tname = \"A # B\"\n", ""},
		{"no new line at the end", "[core]\n\teditor = vi", "[core]\n\teditor = vi\n"},
		{"byte order mark", "\xef\xbb\xbf[user]\n\tname = A\n", "\xef\xbb\xbf[user]\n"},
		{"two sections", "[user]\n\tname = A\n[core]\n\tx = 1\n[user]\n\temail = b\n\tsigningkey = K\n",
			"[core]\n\tx = 1\n[user]\n\tsigningkey = K\n"},
		{"include", "[include]\n\tpath = other\n[user]\n\tname = A\n", "[include]\n\tpath = other\n"},
		// A value that continues to the end must end before the new
		// section, else Git reads the section line as a part of it.
		{"continued value at the end", "[core]\n\tx = a\\\n", "[core]\n\tx = a\\\n\n"},
		{"backslash at the end", "[core]\n\tx = a\\", "[core]\n\tx = a\\\n\n"},
		{"backslash in a comment at the end", "[core]\n\tx = a # c\\", "[core]\n\tx = a # c\\\n"},
		{"entry with no section", "a=\\\n", "a=\\\n\n"},
		{"cut before a continued value", "[user]\n\tname = A\n[core]\n\tx = \\\n", "[core]\n\tx = \\\n\n"},
	}
	for _, tt := range tests {
		got, ok := setGitIdentity(tt.data, tckName, "kit-tck@example.invalid")
		if !ok || got != tt.want+tckBlock {
			t.Errorf("%s: got %q, %v; want %q", tt.name, got, ok, tt.want+tckBlock)
			continue
		}
		// A second run changes nothing.
		if again, ok := setGitIdentity(got, tckName, "kit-tck@example.invalid"); !ok || again != got {
			t.Errorf("%s: the second run gives %q", tt.name, again)
		}
	}
	for _, bad := range []string{"[user\n", "[user]\n\tname = \"open\n", "[user]\n\t1name = x\n", "[user]\n\tname x\n",
		"[user]\n\tname = a\\q\n", "[user \"x]\n", "[user]\n=x\n"} {
		if got, ok := setGitIdentity(bad, "A", "a@b"); ok {
			t.Errorf("%q: got %q, want a syntax error", bad, got)
		}
	}
}

// TestSetGitIdentityGit checks the result of setGitIdentity with Git: Git
// reads the new identity and the other settings, and finds one value of
// each key.
func TestSetGitIdentityGit(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git is not installed")
	}
	dir := t.TempDir()
	for i, data := range []string{
		"",
		"[user]\n\tname = Image Author\n\temail = image@example.invalid\n[alias]\n\tkit-tck-guest = status\n",
		"[user] name = A\n[alias]\n\tkit-tck-guest = status\n",
		"[user]\r\n\tname = A \\\r\n B\r\n\temail = a@b # c\r\n[alias]\r\n\tkit-tck-guest = status\r\n",
		"[User]\n\tNAME = A\n\tsigningkey = K\n[user \"x\"]\n\tname = sub\n[alias]\n\tkit-tck-guest = status\n",
		"[alias]\n\tkit-tck-guest = status",
		"[alias]\n\tkit-tck-guest = status\\\n",
		"[alias]\n\tkit-tck-guest = status\\",
		"[alias]\n\tkit-tck-guest = status # c \\",
	} {
		out, ok := setGitIdentity(data, tckName, "kit-tck@example.invalid")
		if !ok {
			t.Fatalf("case %d: syntax error", i)
		}
		p := filepath.Join(dir, "gitconfig")
		writeTestFile(t, p, out, 0o644)
		get := func(args ...string) string {
			t.Helper()
			cmd := exec.Command(git, append([]string{"config", "--file", p}, args...)...)
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1"}
			b, err := cmd.Output()
			if err != nil {
				t.Fatalf("case %d: git config %q: %v", i, args, err)
			}
			return string(b)
		}
		if got := get("--get-all", "user.name"); got != tckName+"\n" {
			t.Errorf("case %d: user.name %q", i, got)
		}
		if got := get("--get-all", "user.email"); got != "kit-tck@example.invalid\n" {
			t.Errorf("case %d: user.email %q", i, got)
		}
		if i > 0 {
			if got := get("--get", "alias.kit-tck-guest"); got != "status\n" {
				t.Errorf("case %d: alias %q", i, got)
			}
		}
	}
}

func TestWriteGitIdentity(t *testing.T) {
	root := t.TempDir()
	s := sysRoot(root)
	if err := os.MkdirAll(s.path("/home/agent"), 0o755); err != nil {
		t.Fatal(err)
	}
	uid, gid := os.Getuid(), os.Getgid()
	if os.Geteuid() == 0 {
		uid, gid = 30033, 30033
		if err := os.Chown(s.path("/home/agent"), uid, gid); err != nil {
			t.Fatal(err)
		}
	}
	p := s.path("/home/agent/.gitconfig")

	// A new file gets the mode 0644 and the owner uid.
	changed, err := writeGitIdentity(root, "/home/agent", uid, gid, "Ann", "ann@example.com")
	if err != nil || !changed {
		t.Fatalf("first write: %v %v", changed, err)
	}
	checkTestFile(t, p, "[user]\n\tname = \"Ann\"\n\temail = \"ann@example.com\"\n", 0o644, uid)
	if changed, err := writeGitIdentity(root, "/home/agent", uid, gid, "Ann", "ann@example.com"); err != nil || changed {
		t.Fatalf("second write: %v %v", changed, err)
	}

	// An existing file keeps its other settings and its mode.
	mustTest(t, os.Remove(p))
	writeTestFile(t, p, "[alias]\n\tst = status\n[user]\n\tname = Old\n", 0o600)
	if changed, err := writeGitIdentity(root, "/home/agent", uid, gid, "Ann", "ann@example.com"); err != nil || !changed {
		t.Fatalf("existing file: %v %v", changed, err)
	}
	checkTestFile(t, p, "[alias]\n\tst = status\n[user]\n\tname = \"Ann\"\n\temail = \"ann@example.com\"\n", 0o600, uid)

	// A file that Git cannot read stays as it is.
	writeTestFile(t, p, "[user\n", 0o644)
	if _, err := writeGitIdentity(root, "/home/agent", uid, gid, "Ann", "ann@example.com"); !errors.Is(err, errGitConfigSyntax) {
		t.Fatalf("syntax error: %v", err)
	}
	if got := readTestFile(t, p); got != "[user\n" {
		t.Fatalf("the file changed: %q", got)
	}

	// A file that is too large is refused.
	writeTestFile(t, p, strings.Repeat("#\n", maxGitConfigFile/2+1), 0o644)
	if _, err := writeGitIdentity(root, "/home/agent", uid, gid, "Ann", "ann@example.com"); err == nil {
		t.Fatal("no error for a large file")
	}

	// A link, a named pipe and a folder at ~/.gitconfig are refused, and
	// the target of the link does not change.
	target := filepath.Join(root, "target")
	writeTestFile(t, target, "target", 0o644)
	for name, prep := range map[string]func(){
		"link":   func() { mustTest(t, os.Symlink(target, p)) },
		"pipe":   func() { mustTest(t, syscall.Mkfifo(p, 0o644)) },
		"folder": func() { mustTest(t, os.Mkdir(p, 0o755)) },
	} {
		mustTest(t, os.RemoveAll(p))
		prep()
		if _, err := writeGitIdentity(root, "/home/agent", uid, gid, "Ann", "ann@example.com"); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if got := readTestFile(t, target); got != "target" {
		t.Fatalf("the target of the link changed: %q", got)
	}

	// A home folder that is a link is refused.
	mustTest(t, os.RemoveAll(p))
	mustTest(t, os.Symlink(s.path("/home/agent"), s.path("/home/link")))
	if _, err := writeGitIdentity(root, "/home/link", uid, gid, "Ann", "ann@example.com"); err == nil {
		t.Fatal("no error for a home folder that is a link")
	}
	if _, err := writeGitIdentity(root, "home/agent", uid, gid, "Ann", "ann@example.com"); err == nil {
		t.Fatal("no error for a relative home folder")
	}
}

// mustTest stops the test at an error.
func mustTest(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// TestKitGitIdentity checks that kit.install and kit.start write the Git
// identity before the hooks, and that the log has no value.
func TestKitGitIdentity(t *testing.T) {
	m := sharedTestDir(t)
	user := kitHookUserForTest()
	_, uid, _ := agentUserForTest()
	var gitconfig string
	cfg := guestproto.Config{Kit: &guestproto.KitConfig{
		GitIdentity: &guestproto.KitGitIdentity{Name: tckName, Email: "kit-tck@example.invalid"},
		Launch:      []string{"/bin/sh", "-c", "read x"},
	}}
	g := startGuest(t, cfg, func(o *options) {
		gitconfig = o.root.path("/home/agent/.gitconfig")
		mustTest(t, os.MkdirAll(o.root.path("/home/agent"), 0o755))
		if os.Geteuid() == 0 {
			mustTest(t, os.Chown(o.root.path("/home/agent"), uid, uid))
		}
		writeTestFile(t, gitconfig, "[user]\n\tname = Image Author\n[alias]\n\tkit-tck-guest = status\n", 0o644)
		// The hooks read the file below the guest root, so they need its
		// path: write the config again.
		var c guestproto.Config
		mustTest(t, json.Unmarshal([]byte(readTestFile(t, o.configPath)), &c))
		c.Kit.Install = []guestproto.KitHook{
			{Kit: "example.com/kit:1", Argv: []string{"/bin/sh", "-c", "cat " + gitconfig + " > " + m + "/at-install"}, User: user},
		}
		c.Kit.Startup = []guestproto.KitHook{
			{Kit: "example.com/kit:1", Argv: []string{"/bin/sh", "-c", "cat " + gitconfig + " > " + m + "/at-start"}, User: user},
		}
		data, err := json.Marshal(c)
		mustTest(t, err)
		writeTestFile(t, o.configPath, string(data), 0o600)
	})
	want := "[alias]\n\tkit-tck-guest = status\n" + tckBlock
	if resp := g.kitCall(guestproto.OpKitInstall); !resp.OK {
		t.Fatalf("kit.install = %+v", resp)
	}
	if got := readTestFile(t, filepath.Join(m, "at-install")); got != want {
		t.Errorf("the install hook read %q", got)
	}
	// The workload changes the file; the next kit.start writes the
	// identity again.
	writeTestFile(t, gitconfig, want+"[user]\n\tname = Workload\n", 0o644)
	if resp := g.kitCall(guestproto.OpKitStart); !resp.OK {
		t.Fatalf("kit.start = %+v", resp)
	}
	if got := readTestFile(t, filepath.Join(m, "at-start")); got != want {
		t.Errorf("the startup hook read %q", got)
	}
	checkTestFile(t, gitconfig, want, 0o644, uid)
	log := g.log.String()
	for _, s := range []string{"Kit TCK", "kit-tck@", "Image Author", "Workload"} {
		if strings.Contains(log, s) {
			t.Errorf("the guest log has %q:\n%s", s, log)
		}
	}
	if !strings.Contains(log, "git-identity@1: wrote the Git identity") {
		t.Errorf("the guest log has no line about the Git identity:\n%s", log)
	}
}

// TestKitGitIdentityLink checks that a ~/.gitconfig that is a symbolic
// link, for example from a dotfiles tool, does not stop the kits: the
// guest agent does not follow the link, and writes a log line.
func TestKitGitIdentityLink(t *testing.T) {
	m := sharedTestDir(t)
	target := filepath.Join(m, "dotfiles-gitconfig")
	writeTestFile(t, target, "[user]\n\tname = Dotfiles\n", 0o644)
	cfg := guestproto.Config{Kit: &guestproto.KitConfig{
		GitIdentity: &guestproto.KitGitIdentity{Name: tckName, Email: "kit-tck@example.invalid"},
		Launch:      []string{"/bin/sh", "-c", "read x"},
	}}
	g := startGuest(t, cfg, func(o *options) {
		mustTest(t, os.MkdirAll(o.root.path("/home/agent"), 0o755))
		mustTest(t, os.Symlink(target, o.root.path("/home/agent/.gitconfig")))
	})
	if resp := g.kitCall(guestproto.OpKitInstall); !resp.OK {
		t.Fatalf("kit.install with a symbolic link = %+v", resp)
	}
	if got := readTestFile(t, target); got != "[user]\n\tname = Dotfiles\n" {
		t.Errorf("the guest agent changed the target of the link: %q", got)
	}
	if log := g.log.String(); !strings.Contains(log, "~/.gitconfig is a symbolic link; the Git identity is not written") {
		t.Errorf("the guest log has no line about the link:\n%s", log)
	}
}

func FuzzSetGitIdentity(f *testing.F) {
	f.Add("", tckName)
	f.Add("[user]\n\tname = Image Author\n\temail = image@example.invalid\n[alias]\n\tkit-tck-guest = status\n", "Ann")
	f.Add("[user] name = A\n\tsigningkey = K\n", "Ann")
	f.Add("[user]\r\n\tname = A \\\r\n B\r\n\temail = a@b # c\r\n", "A \"B\" \\ C")
	f.Add("\xef\xbb\xbf[User]\n\tNAME\n[user \"x\"]\n\tname = sub\n", "Ann")
	f.Add("[user\n", "Ann")
	f.Add("A=\\", "0")
	f.Add("[core]\n\tx = a\\\n", "Ann")
	f.Fuzz(func(t *testing.T, data, name string) {
		email := "kit@example.invalid"
		if (&guestproto.KitConfig{GitIdentity: &guestproto.KitGitIdentity{Name: name, Email: email}}).Validate() != nil {
			return
		}
		out, ok := setGitIdentity(data, name, email)
		if !ok {
			return
		}
		block := "[user]\n\tname = " + gitQuote(name) + "\n\temail = " + gitQuote(email) + "\n"
		rest, found := strings.CutSuffix(out, block)
		if !found || rest != "" && !strings.HasSuffix(rest, "\n") {
			t.Fatalf("the result does not end with the identity: %q", out)
		}
		// The rest can get two new lines: one ends the last line, and
		// one ends a value that continues to the end.
		if len(rest) > len(data)+2 {
			t.Fatalf("the rest grew: %d bytes from %d", len(rest), len(data))
		}
		again, ok := setGitIdentity(out, name, email)
		if !ok || again != out {
			t.Fatalf("a second run changes the result:\n%q\n%q", out, again)
		}
	})
}
