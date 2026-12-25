//go:build linux

package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// shimSocketEnv makes the test binary with the name of the shim run the
// shim against the socket of its value.
const shimSocketEnv = "SANDPIT_TEST_SHIM_SOCKET"

func init() {
	if len(os.Args) > 0 && filepath.Base(os.Args[0]) == shimName && os.Getenv(shimSocketEnv) != "" {
		os.Exit(runShim(shimOptions{socket: os.Getenv(shimSocketEnv), stdout: os.Stdout, stderr: os.Stderr, wait: 20 * time.Second}, os.Args[1:]))
	}
}

// setNoticeTimes changes the times of the notices for the test.
func setNoticeTimes(t *testing.T, delay, cover time.Duration) {
	t.Helper()
	oldDelay, oldCover := noticeDelay, noticeCover
	noticeDelay, noticeCover = delay, cover
	t.Cleanup(func() { noticeDelay, noticeCover = oldDelay, oldCover })
}

// sessionOutput reads the output of the exec id until it has the text end.
func sessionOutput(t *testing.T, g *testGuest, id, end string) string {
	t.Helper()
	st, _, err := g.client.Stream(guestproto.Request{Op: guestproto.OpExecAttach, ExecID: id})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	_ = st.SetDeadline(time.Now().Add(30 * time.Second))
	var out strings.Builder
	for !strings.Contains(out.String(), end) {
		typ, data, err := guestproto.ReadTyped(st)
		if err != nil {
			t.Fatalf("read the output: %v; it is %q, want %q", err, out.String(), end)
		}
		if typ == guestproto.FrameStdout {
			out.Write(data)
		}
	}
	return out.String()
}

// startTTY starts a shell script in a TTY session of 24 lines and 80
// columns.
func startTTY(t *testing.T, g *testGuest, id, script string, env map[string]string) {
	t.Helper()
	resp, err := g.client.Call(guestproto.Request{Op: guestproto.OpExecStart, ExecID: id, TTY: true, Rows: 24, Cols: 80,
		Argv: []string{"/bin/sh", "-c", script}, Env: env, User: execUser()})
	if err != nil || !resp.OK {
		t.Fatalf("start: %+v, %v", resp, err)
	}
}

// When an agent keeps the output of the shim, the reason of a URL that did
// not open comes to the terminal of the agent.
func TestBrowserNotice(t *testing.T) {
	setNoticeTimes(t, 50*time.Millisecond, time.Minute)
	g, s := startBrowserGuest(t, nil)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(t.TempDir(), shimName)
	if err := os.Symlink(exe, shim); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{shimSocketEnv: s.path(guestproto.BrowserSocket), "SHIM": shim, "URL": testShimURL}
	const msg = "The rule denies the URL. Command for the host: sandpit secret login anthropic"
	tests := []struct {
		name, id, script string
		res              guestproto.BrowserResult
		notice, stderr   bool
	}{
		{"hidden output", "00000000000a", `"$SHIM" "$URL" 2>/dev/null; echo "rc=$?."; sleep 0.5; echo end.; sleep 60`, guestproto.BrowserResult{Message: msg}, true, false},
		{"no terminal of its own", "00000000000b", `setsid -w "$SHIM" "$URL" 2>/dev/null; echo "rc=$?."; sleep 0.5; echo end.; sleep 60`, guestproto.BrowserResult{Message: msg}, true, false},
		{"output on the terminal", "00000000000c", `"$SHIM" "$URL"; echo "rc=$?."; sleep 0.5; echo end.; sleep 60`, guestproto.BrowserResult{Message: msg}, false, true},
		{"opened", "00000000000d", `"$SHIM" "$URL" 2>/dev/null; echo "rc=$?."; sleep 0.5; echo end.; sleep 60`, guestproto.BrowserResult{Opened: true, Message: "ok"}, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := browserAcceptStream(t, g)
			startTTY(t, g, tt.id, tt.script, env)
			readOpen(t, st)
			if err := guestproto.WriteBrowserResult(st, tt.res); err != nil {
				t.Fatal(err)
			}
			out := sessionOutput(t, g, tt.id, "end.")
			// The notice has two lines of at most 79 characters.
			notice := strings.Contains(out, "Sandpit: The rule denies the URL. Command for the host: sandpit secret login") && strings.Contains(out, "anthropic\r")
			if notice != tt.notice || strings.Contains(out, "Sandpit: ") != tt.notice {
				t.Errorf("notice %v, want %v: %q", notice, tt.notice, out)
			}
			if got := strings.Contains(out, "sandpit-browser: "+msg); got != tt.stderr {
				t.Errorf("message of the shim %v, want %v: %q", got, tt.stderr, out)
			}
			if strings.Contains(g.log.String(), "state=abc") {
				t.Errorf("the log has the URL:\n%s", g.log.String())
			}
		})
	}
}

// On the alternate screen, the notice covers the first lines, and the
// program then draws its screen again.
func TestNoticeAlternateScreen(t *testing.T) {
	setNoticeTimes(t, 20*time.Millisecond, 100*time.Millisecond)
	g := startGuest(t, guestproto.Config{}, nil)
	const id = "00000000000a"
	startTTY(t, g, id, `trap 'printf "drawn %s." "$(stty size)"' WINCH; printf '\033[?1049hready.'; while :; do sleep 0.02; done`, nil)
	sessionOutput(t, g, id, "ready.")
	term := terminalOf("/proc", g.agent.execs.get(id).pid)
	g.agent.notices.send(term, "The first message.")
	g.agent.notices.send(term, "Sandpit has the last message.")
	out := sessionOutput(t, g, id, "drawn 24 80.")
	if !strings.Contains(out, "\x1b7\x1b[0;7m\x1b[1;1HSandpit has the last message.\x1b[K\x1b8") {
		t.Errorf("no notice in %q", out)
	}
	if n := strings.Count(out, "Sandpit"); n != 1 {
		t.Errorf("%d notices, want 1: %q", n, out)
	}
}

// A notice does not go to a terminal whose session ended, because another
// session can have the same terminal number.
func TestNoticeSessionEnded(t *testing.T) {
	setNoticeTimes(t, 0, 0)
	g := startGuest(t, guestproto.Config{}, nil)
	const id = "00000000000a"
	startTTY(t, g, id, `printf 'ready.'; sleep 0.5; printf 'end.'; sleep 60`, nil)
	sessionOutput(t, g, id, "ready.")
	term := terminalOf("/proc", g.agent.execs.get(id).pid)
	if term.tty == 0 || term.leader != g.agent.execs.get(id).pid {
		t.Fatalf("terminal %+v, want the terminal of the session %d", term, g.agent.execs.get(id).pid)
	}
	g.agent.notices.write(processTerminal{tty: term.tty, leader: os.Getpid()}, "wrong session")
	g.agent.notices.write(processTerminal{tty: 5 << 8, leader: term.leader}, "wrong device")
	g.agent.notices.write(processTerminal{}, "no terminal")
	if out := sessionOutput(t, g, id, "end."); strings.Contains(out, "Sandpit: ") {
		t.Errorf("notice in %q", out)
	}
}

func TestTerminalOf(t *testing.T) {
	root := t.TempDir()
	stat := func(pid int, rest string) {
		t.Helper()
		dir := filepath.Join(root, strconv.Itoa(pid))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(fmt.Sprintf("%d (a ) b) %s", pid, rest)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pts := func(major, minor uint32) string { return strconv.FormatUint(unix.Mkdev(major, minor), 10) }
	stat(1, "S 0 1 1 0 -1 0")
	stat(10, "S 1 10 10 "+pts(136, 3)+" 10 0")
	stat(11, "S 10 11 10 "+pts(136, 3)+" 10 0")
	stat(12, "S 11 12 12 0 -1 0")        // after setsid
	stat(20, "S 1 20 20 "+pts(4, 1)+" ") // a console, not a PTY
	stat(21, "S 20 21 21 "+pts(137, 2)+" 10 0")
	stat(30, "S 31 30 30 0 -1 0") // a loop of parents
	stat(31, "S 30 30 30 0 -1 0")
	stat(40, "S")
	stat(41, "S 10 x y z")
	want3 := processTerminal{tty: int(unix.Mkdev(136, 3)), leader: 10}
	for pid, want := range map[int]processTerminal{
		10: want3, 11: want3, 12: want3, 41: want3,
		21: {tty: int(unix.Mkdev(137, 2)), leader: 21},
		1:  {}, 0: {}, -1: {}, 20: {}, 30: {}, 40: {}, 99: {},
	} {
		if got := terminalOf(root, pid); got != want {
			t.Errorf("terminalOf(%d) = %+v, want %+v", pid, got, want)
		}
	}
	if n, ok := ptsNumber(int(unix.Mkdev(137, 2))); !ok || n != 258 {
		t.Errorf("ptsNumber(137, 2) = %d, %v", n, ok)
	}
}

// fakeScreen is a terminal that knows the control sequences of a notice.
type fakeScreen struct {
	t          *testing.T
	rows       [][]rune
	row, col   int
	srow, scol int
}

func newFakeScreen(t *testing.T, rows, cols int, content string) *fakeScreen {
	s := &fakeScreen{t: t}
	for i := range rows {
		s.rows = append(s.rows, []rune(strings.Repeat(" ", cols)))
		if ls := strings.Split(content, "\n"); i < len(ls) {
			copy(s.rows[i], []rune(ls[i]))
		}
	}
	return s
}

func (s *fakeScreen) write(p string) {
	last := len(s.rows) - 1
	for len(p) > 0 {
		var seq string
		if p[0] == 0x1b {
			n := 2
			if p[1] == '[' {
				n += strings.IndexFunc(p[2:], func(r rune) bool { return r >= '@' && r <= '~' }) + 1
			}
			seq, p = p[1:n], p[n:]
		}
		num := func(def int) int {
			if n, err := strconv.Atoi(strings.Trim(seq, "[ABHJK")); err == nil {
				return n
			}
			return def
		}
		switch {
		case seq == "D":
			if s.row == last {
				s.rows = append(s.rows[1:], []rune(strings.Repeat(" ", len(s.rows[0]))))
			} else {
				s.row++
			}
		case seq == "7":
			s.srow, s.scol = s.row, s.col
		case seq == "8":
			s.row, s.col = s.srow, s.scol
		case strings.HasSuffix(seq, "m"):
		case strings.HasSuffix(seq, "A"):
			s.row = max(s.row-num(1), 0)
		case strings.HasSuffix(seq, "B"):
			s.row = min(s.row+num(1), last)
		case strings.HasSuffix(seq, ";1H"):
			n, _ := strconv.Atoi(strings.TrimSuffix(seq[1:], ";1H"))
			s.row, s.col = n-1, 0
		case seq == "[2K":
			s.rows[s.row] = []rune(strings.Repeat(" ", len(s.rows[0])))
		case seq == "[K":
			for i := s.col; i < len(s.rows[0]); i++ {
				s.rows[s.row][i] = ' '
			}
		case seq != "":
			s.t.Fatalf("unknown sequence ESC %q", seq)
		case p[0] == '\r':
			s.col, p = 0, p[1:]
		default:
			r := []rune(p)[0]
			s.rows[s.row][s.col] = r
			s.col, p = s.col+1, p[len(string(r)):]
		}
	}
}

func (s *fakeScreen) String() string {
	var out []string
	for _, r := range s.rows {
		out = append(out, strings.TrimRight(string(r), " "))
	}
	return strings.Join(out, "\n")
}

func TestNoticeBytes(t *testing.T) {
	const msg = "Sandpit: one two three four five"
	// With room below the cursor, nothing scrolls.
	s := newFakeScreen(t, 10, 20, "frame 1\nframe 2")
	s.row, s.col = 1, 7
	s.write(string(noticeBytes(msg, 10, 20, false)))
	if want := "frame 1\nframe 2\n\nSandpit: one two\nthree four five\n\n\n\n\n"; s.String() != want || s.row != 1 || s.col != 7 {
		t.Errorf("screen:\n%s\ncursor %d,%d", s, s.row, s.col)
	}
	// On the last line, the terminal scrolls, and the cursor stays in its
	// text.
	s = newFakeScreen(t, 10, 20, "1\n2\n3\n4\n5\n6\n7\n8\n9\n10")
	s.row, s.col = 9, 2
	s.write(string(noticeBytes(msg, 10, 20, false)))
	if want := "4\n5\n6\n7\n8\n9\n10\n\nSandpit: one two\nthree four five"; s.String() != want || s.row != 6 || s.col != 2 {
		t.Errorf("screen:\n%s\ncursor %d,%d", s, s.row, s.col)
	}
	// On the alternate screen, nothing scrolls.
	s = newFakeScreen(t, 10, 20, "1111111111111111111\n2222222222222222222\n3\n4\n5\n6\n7\n8\n9\n10")
	s.row, s.col = 9, 2
	s.write(string(noticeBytes(msg, 10, 20, true)))
	if want := "Sandpit: one two\nthree four five\n3\n4\n5\n6\n7\n8\n9\n10"; s.String() != want || s.row != 9 || s.col != 2 {
		t.Errorf("screen:\n%s\ncursor %d,%d", s, s.row, s.col)
	}
	// A long message leaves half of the screen to the program.
	if b := noticeBytes(strings.Repeat("word ", 100), 10, 20, false); strings.Count(string(b), "word") != 5*4 {
		t.Errorf("long message: %q", b)
	}
	for _, size := range [][2]int{{0, 0}, {7, 80}, {24, 19}, {-1, -1}} {
		if b := noticeBytes(msg, size[0], size[1], false); b != nil {
			t.Errorf("notice in a terminal of %v: %q", size, b)
		}
	}
}

func TestWrapText(t *testing.T) {
	for _, tt := range []struct {
		in    string
		width int
		want  []string
	}{
		{"", 10, nil},
		{"  a  b ", 10, []string{"a b"}},
		{"one two three", 7, []string{"one two", "three"}},
		{"abcdefghij", 4, []string{"abcd", "efgh", "ij"}},
		{"a bcdefg h", 4, []string{"a", "bcde", "fg h"}},
		{"éé éé", 2, []string{"éé", "éé"}},
	} {
		got := wrapText(tt.in, tt.width)
		if strings.Join(got, "|") != strings.Join(tt.want, "|") || len(got) != len(tt.want) {
			t.Errorf("wrapText(%q, %d) = %q, want %q", tt.in, tt.width, got, tt.want)
		}
	}
}
