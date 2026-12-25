package main

import (
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/cli"
)

// pictures is the folder with the output of make demo.
var pictures = filepath.Join("..", "..", "docs", "images", "demo")

func loadScenario(t *testing.T) *scenario {
	t.Helper()
	sc, err := load("scenario.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return sc
}

// TestScenarioCommands parses each sandpit command of the scenario as the
// CLI does. The CI cannot record the demo, so this test finds a renamed
// command or option.
func TestScenarioCommands(t *testing.T) {
	sc := loadScenario(t)
	lines := sc.Prepare
	for _, s := range sc.Steps {
		lines = append(lines, s.Run)
	}
	n := 0
	for _, line := range lines {
		if strings.ContainsAny(line, "'\"\\|&;<>$") {
			t.Errorf("%s: this test does not know the shell characters of the command", line)
		}
		words := strings.Fields(line)
		if words[0] != "sandpit" {
			continue
		}
		n++
		if err := parse(words[1:]); err != nil {
			t.Errorf("%s: %v", line, err)
		}
	}
	if n < 5 {
		t.Errorf("only %d commands of sandpit", n)
	}
	if parse([]string{"run", "shell", "--no-such-option"}) == nil {
		t.Error("parse finds no error in a wrong command")
	}
}

func parse(args []string) error {
	cmd, rest, err := cli.NewRootCommand(cli.Deps{}).Find(args)
	if err != nil {
		return err
	}
	if err := cmd.ParseFlags(rest); err != nil {
		return err
	}
	if cmd.HasSubCommands() {
		return cobra.NoArgs(cmd, cmd.Flags().Args())
	}
	return cmd.ValidateArgs(cmd.Flags().Args())
}

// TestPicturesAreCurrent finds a scenario that changed after the last run of
// make demo, and a picture that is broken or too large for the README.
func TestPicturesAreCurrent(t *testing.T) {
	sc := loadScenario(t)
	b, err := os.ReadFile(filepath.Join(pictures, "session.txt"))
	if err != nil {
		t.Fatal(err)
	}
	rest := string(b)
	for _, s := range sc.Steps {
		want := "$ " + s.Run + "\n"
		if s.Say != "" {
			want = "# " + s.Say + "\n" + want
		}
		_, after, ok := strings.Cut(rest, want)
		if !ok {
			t.Fatalf("session.txt does not have the step %q in its place: run make demo", s.Run)
		}
		rest = after
	}
	for _, name := range []string{"demo-light.svg", "demo-dark.svg", "still-light.svg", "still-dark.svg"} {
		b, err := os.ReadFile(filepath.Join(pictures, name))
		if err != nil {
			t.Error(err)
			continue
		}
		if len(b) > 1<<20 {
			t.Errorf("%s has %d bytes, more than 1 MiB", name, len(b))
		}
		checkXML(t, name, string(b))
	}
}

func checkXML(t *testing.T, name, text string) {
	t.Helper()
	dec := xml.NewDecoder(strings.NewReader(text))
	for {
		_, err := dec.Token()
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			return
		}
	}
}

func TestScreen(t *testing.T) {
	for _, tt := range []struct{ name, in, want string }{
		{"lines", "one\r\ntwo\r\n", "one\ntwo\n"},
		{"wrap", "0123456789ab\r\nc", "0123456789ab\nc\n"},
		{"full row", "0123456789\r\nab", "0123456789\nab\n"},
		{"progress", "10 %\r100 %\r\n", "100 %\n"},
		{"clear line", "waiting\r\x1b[Kdone", "done\n"},
		{"cursor up", "a\r\nb\r\n\x1b[2A\x1b[Jc", "c\n"},
		{"tab", "a\tb", "a       b\n"},
		{"modes and titles", "\x1b[?25l\x1b]0;title\x07a\x1b]8;;x\x1b\\b\x1b[?25h\x1b[>1u", "ab\n"},
		{"colours", "\x1b[1mdiff\x1b[m \x1b[31m-a\x1b[0m", "diff -a\n"},
	} {
		s := newScreen(10)
		if err := s.write([]byte(tt.in), time.Millisecond); err != nil {
			t.Errorf("%s: %v", tt.name, err)
		} else if got := s.text(); got != tt.want {
			t.Errorf("%s: text %q, want %q", tt.name, got, tt.want)
		}
	}
	for _, in := range []string{"\x1b[5X", "\x1b[48;5;1mx", "\x1bZ", "\x1b[3", "\x1b", "\x1b]0;x", "\x00", "漢", "\xff"} {
		if newScreen(10).write([]byte(in), 0) == nil {
			t.Errorf("%q: no error", in)
		}
	}
}

func TestPlay(t *testing.T) {
	sc := loadScenario(t)
	sc.Rows = 5
	sc.Steps = []step{
		{Say: "Show <a> & b.", Run: "show"},
		{Run: "ask", After: "[y/N] ", Type: "y", Pause: 2 * time.Second},
	}
	rec := recording{
		{before: []byte("\x1b[32m+<a>\x1b[m\r\n")},
		{before: []byte("Sure? [y/N] "), after: []byte("y\r\nDone.\r\n")},
	}
	s, end, err := play(sc, rec)
	if err != nil {
		t.Fatal(err)
	}
	const want = "# Show <a> & b.\n$ show\n+<a>\n$ ask\nSure? [y/N] y\nDone.\n$\n"
	if got := s.text(); got != want {
		t.Errorf("text %q, want %q", got, want)
	}
	// The answer comes after its question.
	ask := s.lines[4].cells
	if q, a := ask[0].at, ask[len(ask)-1].at; a-q != 2*sc.Wait {
		t.Errorf("the answer comes %v after the question", a-q)
	}
	files := render(sc, s, end)
	again, end2, _ := play(sc, rec)
	for name, text := range render(sc, again, end2) {
		if text != files[name] {
			t.Errorf("%s: a second run is not the same", name)
		}
		if strings.HasSuffix(name, ".svg") {
			checkXML(t, name, text)
		}
	}
	motion, still := files["demo-dark.svg"], files["still-dark.svg"]
	if !strings.Contains(motion, "prefers-reduced-motion:reduce") || !strings.Contains(motion, "@keyframes") {
		t.Error("the animated picture has no animation, or no rule that stops it")
	}
	if strings.Contains(still, "@keyframes") || strings.Contains(still, "&lt;a&gt; &amp;") || !strings.Contains(still, "+&lt;a&gt;") {
		t.Errorf("the still picture is not the last screen:\n%s", still)
	}
}

func TestStep(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the recorder does not run on Windows")
	}
	r := &recorder{sc: &scenario{Columns: 80, Rows: 24, Folder: t.TempDir()}, env: []string{"PATH=" + os.Getenv("PATH")}}
	s := step{Run: `printf 'Sure? [y/N] '; read a; echo "got $a"; exit 3`, After: "[y/N] ", Type: "y", Exit: 3, Expect: "got y"}
	out, err := r.step(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	if b, a := string(out.before), string(out.after); b != "Sure? [y/N] " || a != "y\r\ngot y\r\n" {
		t.Errorf("output %q and %q", b, a)
	}
	for _, change := range []func(*step){
		func(s *step) { s.Exit = 0 },
		func(s *step) { s.Expect = "something else" },
		func(s *step) { s.Run, s.Exit = "true", 0 },
	} {
		bad := s
		change(&bad)
		if _, err := r.step(t.Context(), bad); err == nil {
			t.Errorf("%+v: no error", bad)
		}
	}
}

// TestEnvironment checks that the commands get no daemon, no token and no
// folder of the user.
func TestEnvironment(t *testing.T) {
	t.Setenv("SANDPIT_HOST", "ssh://server")
	t.Setenv("SANDPIT_TOKEN", "secret")
	t.Setenv("HTTPS_PROXY", "http://proxy.example:3128")
	home := t.TempDir()
	env := environment("bin", home)
	for _, want := range []string{"HOME=" + home, "SANDPIT_AUTOSTART=0", "HTTPS_PROXY=http://proxy.example:3128"} {
		if !slices.Contains(env, want) {
			t.Errorf("the environment does not have %s", want)
		}
	}
	for _, v := range env {
		name, value, _ := strings.Cut(v, "=")
		if name == "SANDPIT_HOST" || name == "SANDPIT_TOKEN" || strings.HasSuffix(name, "_DIR") && !strings.HasPrefix(value, home) {
			t.Errorf("the environment has %s", v)
		}
	}
}

func TestPrivateAndLeaveOut(t *testing.T) {
	rec := recording{{before: []byte("Apply to /tmp/hello-web?"), after: []byte("y")}}
	if err := checkPrivate(rec, "/tmp/hello-web", "/tmp/sandpit-demo-1"); err != nil {
		t.Error(err)
	}
	rec[0].after = []byte("see /tmp/sandpit-demo-1/state")
	if checkPrivate(rec, "/tmp/hello-web", "/tmp/sandpit-demo-1") == nil {
		t.Error("a private folder gives no error")
	}
	if got := string(leaveOut([]byte("a\r\ncreate: x\r\nb"), "create: ")); got != "a\r\nb" {
		t.Errorf("leaveOut gives %q", got)
	}
}
