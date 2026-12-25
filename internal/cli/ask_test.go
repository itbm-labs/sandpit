package cli

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/realpath"
)

func askApp(input string) (*app, *lockedBuffer) {
	out := &lockedBuffer{}
	return newApp(Deps{Stdin: strings.NewReader(input), Stdout: io.Discard, Stderr: out, Terminal: &fakeTerm{isTerm: true}}), out
}

func TestAskDefault(t *testing.T) {
	for _, c := range []struct {
		in        string
		def, want bool
		err       bool
	}{
		{"\n", true, true, false},
		{"\n", false, false, false},
		{"Y\n", false, true, false},
		{"no\n", true, false, false},
		{"what\nyes\n", false, true, false},
		{"", true, false, true},
		{"a\nb\nc\nd\ne\nf\ny\n", true, false, true},
	} {
		a, out := askApp(c.in)
		got, err := a.askDefault(t.Context(), "Go on?", c.def)
		if got != c.want || (err != nil) != c.err {
			t.Errorf("%q with default %v: %v, %v (%q)", c.in, c.def, got, err, out)
		}
	}
	a, out := askApp("\n")
	_, _ = a.askDefault(t.Context(), "Go on?", true)
	if out.String() != "Go on? [Y/n] " {
		t.Errorf("question: %q", out)
	}
}

func TestAskOption(t *testing.T) {
	opts := []option{{"alpha", "the first"}, {"beta", ""}, {"gamma", "the third"}}
	for in, want := range map[string]int{"\n": 1, "1\n": 0, "GAMMA\n": 2, "9\nx\n3\n": 2} {
		a, out := askApp(in)
		got, err := a.askOption(t.Context(), "Select one:", opts, 1)
		if err != nil || got != want {
			t.Errorf("%q: %d, %v", in, got, err)
		}
		if !strings.HasPrefix(out.String(), "Select one:\n   1) alpha  the first\n   2) beta\n   3) gamma  the third\nNumber [2]: ") {
			t.Errorf("list: %q", out)
		}
	}
}

// TestAskCancel checks that Ctrl-C stops the wait for an answer.
func TestAskCancel(t *testing.T) {
	r, w := io.Pipe()
	defer w.Close()
	a := newApp(Deps{Stdin: r, Stdout: io.Discard, Stderr: io.Discard, Terminal: &fakeTerm{isTerm: true}})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := a.askDefault(ctx, "Go on?", true); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

func TestShellQuote(t *testing.T) {
	argv := []string{"echo", "a b", "", "it's", "$HOME `id` \"x\"", "k=v,/x:y@z", "é", "~"}
	line := shellQuote(argv)
	if want := `echo 'a b' '' 'it'\''s' '$HOME ` + "`id`" + ` "x"' k=v,/x:y@z 'é' '~'`; line != want {
		t.Errorf("line = %s", line)
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	out, err := exec.Command(sh, "-c", "printf '%s\\n' "+strings.TrimPrefix(line, "echo ")).Output()
	if err != nil || string(out) != strings.Join(argv[1:], "\n")+"\n" {
		t.Errorf("sh gives %q, %v", out, err)
	}
}

// testDaemon makes a folder with a program sandpitd, and returns the path
// of a sandpit next to it.
func testDaemon(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, daemonExe()), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "sandpit")
}

// osStatFirst returns a stat that finds the files of this computer in the
// temporary folder, and the files of stat.
func osStatFirst(stat func(string) (os.FileInfo, error)) func(string) (os.FileInfo, error) {
	// On Windows, the temporary folder can have a short name (RUNNER~1), and
	// its real path has the long one.
	tmp := os.TempDir()
	// On macOS, the temporary folder is a link.
	real, err := realpath.Eval(tmp)
	if err != nil {
		real = tmp
	}
	return func(p string) (os.FileInfo, error) {
		if strings.HasPrefix(p, tmp) || strings.HasPrefix(p, real) {
			return os.Stat(p)
		}
		return stat(p)
	}
}
