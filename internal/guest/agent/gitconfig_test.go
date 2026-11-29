//go:build linux

package agent

import (
	"os"
	"syscall"
	"testing"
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
