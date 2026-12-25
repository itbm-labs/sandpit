package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// fakeAgent is the agent session of a fake guest. As the guest agent, it
// keeps the last output, and gives it to each new client.
type fakeAgent struct {
	mu   sync.Mutex
	cond *sync.Cond
	ring []byte
	// total is the number of bytes of the session.
	total int
	exit  *int
	drop  int
}

func newFakeAgent() *fakeAgent {
	a := &fakeAgent{}
	a.cond = sync.NewCond(&a.mu)
	return a
}

func (a *fakeAgent) write(s string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ring = append(a.ring, s...)
	a.ring = a.ring[max(0, len(a.ring)-agentRing):]
	a.total += len(s)
	a.cond.Broadcast()
}

func (a *fakeAgent) end(code int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.exit = &code
	a.cond.Broadcast()
}

// disconnect closes the connections of the clients.
func (a *fakeAgent) disconnect() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.drop++
	a.cond.Broadcast()
}

func (a *fakeAgent) serve(_ guestproto.Request, st net.Conn) {
	a.mu.Lock()
	defer a.mu.Unlock()
	drop, sent := a.drop, a.total-len(a.ring)
	for a.drop == drop {
		if n := a.total - sent; n > 0 {
			p := bytes.Clone(a.ring[max(0, len(a.ring)-n):])
			sent = a.total
			a.mu.Unlock()
			for c := range slices.Chunk(p, 1000) {
				if guestproto.WriteTyped(st, guestproto.FrameStdout, c) != nil {
					a.mu.Lock()
					return
				}
			}
			a.mu.Lock()
			continue
		}
		if a.exit != nil {
			b, _ := json.Marshal(guestproto.Exit{ExitCode: *a.exit})
			_ = guestproto.WriteTyped(st, guestproto.FrameExit, b)
			return
		}
		a.cond.Wait()
	}
}

// startAgent starts the agent session of sb with a.
func (te *testEnv) startAgent(sb *Sandbox, a *fakeAgent) {
	te.t.Helper()
	g := te.drv.guest(sb.ID)
	g.mu.Lock()
	g.attach = a.serve
	g.agentPID++
	g.mu.Unlock()
	if _, err := te.m.Exec(context.Background(), sb.ID, ExecRequest{Agent: true, Cols: 60, Rows: 10}); err != nil {
		te.t.Fatal(err)
	}
}

// logText returns the messages of the logs of sb.
func (te *testEnv) logText(sb *Sandbox, req LogRequest) []string {
	te.t.Helper()
	out := []string{}
	err := te.m.Logs(context.Background(), sb.ID, req, func(list []LogEntry) error {
		for _, e := range list {
			out = append(out, e.Message)
		}
		return nil
	})
	if err != nil {
		te.t.Fatal(err)
	}
	return out
}

func (te *testEnv) wantLogs(what string, sb *Sandbox, want ...string) {
	te.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		got := te.logText(sb, LogRequest{Source: LogAgent, Tail: -1})
		if slices.Equal(got, want) {
			return
		}
		if time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		i := 0
		for i < min(len(got), len(want)) && got[i] == want[i] {
			i++
		}
		te.t.Fatalf("%s: %d lines, want %d; from line %d on: %q, want %q", what, len(got), len(want), i, got[i:min(len(got), i+5)], want[i:min(len(want), i+5)])
	}
}

func TestAgentLog(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Name: "box", Start: true})
	a := newFakeAgent()
	a.write("before\r\n")
	te.startAgent(sb, a)
	te.wantLogs("the output before", sb, "before")
	a.write("\x1b[31mred\x1b[0m\r\n10%\r100%\r\n$ ")
	te.wantLogs("the output", sb, "before", "red", "100%", "$")
	if got := te.logText(sb, LogRequest{Tail: 2}); !slices.Equal(got, []string{"100%", "$"}) {
		t.Errorf("the last lines = %q", got)
	}
	if got := te.logText(sb, LogRequest{Tail: 0}); len(got) != 0 {
		t.Errorf("no lines = %q", got)
	}

	// A connection that closes gives no line two times.
	for i := range 3 {
		a.disconnect()
		a.write(fmt.Sprintf("line %d\r\n$ ", i))
		want := []string{"before", "red", "100%", "$ line 0", "$ line 1", "$ line 2"}[:4+i]
		te.wantLogs("after a lost connection", sb, append(want, "$")...)
	}

	// The daemon restarts, and the agent writes more in the meantime.
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	a.write("while the daemon is away\r\n$ ")
	te.reopen()
	before := []string{"before", "red", "100%", "$ line 0", "$ line 1", "$ line 2", "$ while the daemon is away"}
	te.wantLogs("after a restart of the daemon", sb, append(slices.Clone(before), "$")...)

	// The end of the session, and a new session.
	a.write("exit\r\n")
	a.end(0)
	te.wantLogs("after the end", sb, append(slices.Clone(before), "$ exit")...)
	b := newFakeAgent()
	te.startAgent(sb, b)
	b.write("again\r\n$ ")
	want := append(slices.Clone(before), "$ exit", "again", "$")
	te.wantLogs("a second session", sb, want...)

	// A stop keeps the logs, with the lines on the screen.
	te.mustOp(te.m.Stop(context.Background(), sb.ID, 0))
	te.wantLogs("after a stop", sb, want...)
	dir := te.paths.SandboxLogDir(sb.ID)
	if fi, err := os.Stat(filepath.Join(dir, agentLogFile)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the log file: %v, %v", fi, err)
	}

	// The next run adds to the log.
	te.mustOp(te.m.Start(context.Background(), sb.ID))
	c := newFakeAgent()
	te.startAgent(sb, c)
	c.write("new run\r\n")
	want = append(want, "new run")
	te.wantLogs("a second run", sb, want...)

	// A crash also keeps the lines on the screen.
	c.write("last words")
	want = append(want, "last words")
	te.wantLogs("before the crash", sb, want...)
	te.drv.crash(sb.ID)
	eventually(t, "the sandbox stops", func() bool { return te.get(sb.ID).State == StateStopped })
	te.wantLogs("after the crash", sb, want...)

	te.mustOp(te.m.Remove(context.Background(), sb.ID, true))
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the logs stay after the remove: %v", err)
	}
	err := te.m.Logs(context.Background(), sb.ID, LogRequest{Tail: -1}, func([]LogEntry) error { return nil })
	wantCode(t, err, CodeNotFound)
}

// TestAgentLogLong checks a restart of the daemon with more output than the
// guest agent keeps.
func TestAgentLogLong(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Name: "box", Start: true})
	a := newFakeAgent()
	te.startAgent(sb, a)
	var want []string
	add := func(n int) {
		var b strings.Builder
		for range n {
			l := fmt.Sprintf("line %06d %s", len(want), strings.Repeat("x", 40))
			want = append(want, l)
			b.WriteString(l + "\r\n")
		}
		a.write(b.String())
	}
	for range 4 {
		// Not more than the guest agent keeps.
		add(2000)
		te.wantLogs("the first lines", sb, want...)
	}
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	add(2000)
	te.reopen()
	te.wantLogs("all lines", sb, want...)
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	// Now the guest agent lost a part of the output.
	add(9000)
	te.reopen()
	eventually(t, "the last lines", func() bool {
		got := te.logText(sb, LogRequest{Tail: 1})
		return len(got) == 1 && got[0] == want[len(want)-1]
	})
	if got := te.logText(sb, LogRequest{Tail: -1}); len(got) <= 10000 || len(got) >= len(want) || !slices.Equal(got[:10000], want[:10000]) {
		t.Errorf("%d lines of %d", len(got), len(want))
	}
}

func TestLogState(t *testing.T) {
	ring := bytes.Repeat([]byte("0123456789abcdef\n"), agentRing/17+1)[:agentRing]
	for _, tc := range []struct {
		name   string
		st     logState
		replay []byte
		want   int
	}{
		{"new", logState{}, []byte("abc"), 0},
		{"all", logState{Total: 3}, []byte("abc"), 3},
		{"more", logState{Total: 3}, []byte("abcdef"), 3},
		{"another session", logState{Total: 9}, []byte("abc"), -1},
		{"part of a full ring", logState{Total: 5, Tail: []byte("cde")}, []byte("bcdefg"), 4},
		{"full ring", logState{Total: 1 << 20, Tail: ring[agentRing-100 : agentRing-20]}, ring, 0},
		{"lost output", logState{Total: 1 << 20, Tail: []byte("gone")}, ring, 0},
		{"no tail", logState{Total: 0}, ring, 0},
	} {
		got := tc.st.have(tc.replay)
		if tc.name == "full ring" {
			// The last place with these bytes.
			if got < agentRing-20 || !bytes.HasSuffix(ring[:got], tc.st.Tail) {
				t.Errorf("%s: %d", tc.name, got)
			}
			continue
		}
		if got != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestHelperLog(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Name: "box"})
	log := filepath.Join(te.paths.SandboxRuntimeDir(sb.ID), vmmLogFile)
	write := func(s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(log), 0o700); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(log, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if _, err := f.WriteString(s); err != nil {
			t.Fatal(err)
		}
	}
	read := func() []string { return te.logText(sb, LogRequest{Source: LogHelper, Tail: -1}) }

	setStart := func(err error, log string) {
		te.drv.mu.Lock()
		defer te.drv.mu.Unlock()
		te.drv.startErr, te.drv.onStart = err, func(string) { write(log) }
	}

	// A start that fails keeps its log.
	setStart(errors.New("no kernel"), "time=2026-01-02T03:04:05.678Z level=ERROR msg=\"cannot start\"\nguest: \x1b[31mpanic\x1b[0m\x07\n\npart")
	op, err := te.m.Start(context.Background(), sb.ID)
	if err != nil {
		t.Fatal(err)
	}
	op = te.wait(op)
	if op.Err == nil || !strings.Contains(op.Err.Hint, "sandpit logs box") {
		t.Errorf("the error of the start: %+v", op.Err)
	}
	want := []string{`level=ERROR msg="cannot start"`, "guest: panic"}
	if got := read(); !slices.Equal(got, want) {
		t.Errorf("logs = %q", got)
	}
	var first LogEntry
	_ = te.m.Logs(context.Background(), sb.ID, LogRequest{Tail: -1}, func(l []LogEntry) error { first = l[0]; return nil })
	if !first.Time.Equal(time.Date(2026, 1, 2, 3, 4, 5, 678e6, time.UTC)) || first.Source != LogHelper {
		t.Errorf("first entry = %+v", first)
	}

	// The rest of the line, and a new log at the next start.
	write(" two\n")
	want = append(want, "part two")
	if got := read(); !slices.Equal(got, want) {
		t.Errorf("logs = %q", got)
	}
	setStart(nil, "second start\n")
	te.mustOp(te.m.Start(context.Background(), sb.ID))
	te.mustOp(te.m.Stop(context.Background(), sb.ID, 0))
	want = append(want, "second start")
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	if got := read(); !slices.Equal(got, want) {
		t.Errorf("logs = %q", got)
	}

	// The daemon does not follow a link of the helper.
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, log); err != nil {
		t.Skip(err)
	}
	if got := read(); !slices.Equal(got, want) {
		t.Errorf("logs = %q", got)
	}
}

func TestReadHelperLog(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, vmmLogFile)
	if _, _, err := readHelperLog(dir, 0); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("no log: %v", err)
	}
	line := strings.Repeat("a", 99) + "\n"
	if err := os.WriteFile(log, []byte("start\n"+strings.Repeat(line, 2*maxHelperLog/100)), 0o600); err != nil {
		t.Fatal(err)
	}
	data, at, err := readHelperLog(dir, 0)
	if err != nil || len(data) > maxHelperLog || len(data)%100 != 0 || at == 0 {
		t.Errorf("a large log: %d bytes at %d, %v", len(data), at, err)
	}
	// The log is shorter than before: it is a new log.
	if err := os.WriteFile(log, []byte("new\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if data, at, err := readHelperLog(dir, 1000); err != nil || string(data) != "new\n" || at != 0 {
		t.Errorf("a new log: %q at %d, %v", data, at, err)
	}
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(log, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readHelperLog(dir, 0); err == nil {
		t.Error("a folder gives no error")
	}
}

func TestFollowLogs(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Name: "box", Start: true})
	a := newFakeAgent()
	te.startAgent(sb, a)
	a.write("one\r\n$ ")
	te.wantLogs("the start", sb, "one", "$")

	var mu sync.Mutex
	var got []string
	done := make(chan error, 1)
	follow := func(ctx context.Context) {
		done <- te.m.Logs(ctx, "box", LogRequest{Tail: -1, Follow: true}, func(l []LogEntry) error {
			mu.Lock()
			defer mu.Unlock()
			for _, e := range l {
				got = append(got, e.Message)
			}
			return nil
		})
	}
	lines := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got)
	}
	want := func(what string, want ...string) {
		t.Helper()
		eventually(t, what, func() bool { return slices.Equal(lines(), want) })
	}
	go follow(context.Background())
	want("the first lines", "one", "$")
	a.write("two\r\nthree\r\n$ ")
	// The client has the prompt already, but not the command after it.
	want("new lines", "one", "$", "$ two", "three")
	te.mustOp(te.m.Stop(context.Background(), sb.ID, 0))
	if err := <-done; err != nil {
		t.Error(err)
	}
	want("the lines on the screen at the stop", "one", "$", "$ two", "three", "$")

	// A sandbox that is stopped gives its logs, and ends.
	got = nil
	go follow(context.Background())
	if err := <-done; err != nil || len(lines()) != 4 {
		t.Errorf("stopped: %q, %v", lines(), err)
	}

	// The end of the client.
	te.mustOp(te.m.Start(context.Background(), sb.ID))
	ctx, cancel := context.WithCancel(context.Background())
	go follow(ctx)
	cancel()
	if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
	err := te.m.Logs(context.Background(), sb.ID, LogRequest{Source: "x\x1b"}, func([]LogEntry) error { return nil })
	wantCode(t, err, CodeInvalid)
}

// TestAgentLogLateReplay checks a guest that sends the output that it kept late
// or in parts, or whose connection closes in the meantime. The log has each
// line one time.
func TestAgentLogLateReplay(t *testing.T) {
	const pid = 7
	errLost := errors.New("the connection closed")
	type part struct {
		after time.Duration
		data  string
	}
	for _, tc := range []struct {
		name  string
		parts []part
		end   error
		// again is the output of one more connection.
		again string
		want  []string
	}{
		{"late", []part{{3 * logReplayWait, "one\r\ntwo\r\nthree\r\n"}}, errAgentEnded, "", []string{"one", "two", "three"}},
		{"in parts", []part{{0, "one\r\n"}, {3 * logReplayWait, "two\r\nthree\r\n"}}, errAgentEnded, "", []string{"one", "two", "three"}},
		{"slow", []part{{0, "one\r\n"}, {logReplayMax * 2 / 3, "two"}, {logReplayMax * 2 / 3, "\r\nthree\r\n"}}, errAgentEnded, "", []string{"one", "two", "three"}},
		{"a long pause", []part{{0, "one\r\nt"}, {time.Hour, "wo\r\nthree\r\n"}}, errAgentEnded, "", []string{"one", "two", "three"}},
		{"closed after a long pause", []part{{0, "one\r\n"}, {3 * logReplayMax, ""}}, errLost, "one\r\ntwo\r\nthree\r\n", []string{"one", "two", "three"}},
		{"not at all", []part{{2 * logReplayMax, "one\r\n"}}, errLost, "one\r\ntwo\r\nthree\r\n", []string{"one", "two", "three"}},
		{"closed", []part{{0, "one\r\n"}}, errLost, "one\r\ntwo\r\nthree\r\n", []string{"one", "two", "three"}},
		{"closed at once", nil, errLost, "one\r\ntwo\r\nthree\r\n", []string{"one", "two", "three"}},
		{"another session", []part{{0, "new\r\n"}}, errAgentEnded, "", []string{"one", "two", "new"}},
		{"another session that runs", []part{{0, "new\r\n"}, {2 * logReplayMax, "more\r\n"}}, errAgentEnded, "", []string{"one", "two", "new", "more"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rt := &runtime{ctx: t.Context(), run: time.Now()}
				b := &logBook{dir: t.TempDir(), helperDir: t.TempDir(), warn: func(msg string, err error) { t.Error(msg, err) }}
				defer func() { _ = b.remove() }()
				connect := func(end error, parts ...part) {
					t.Helper()
					frames, readErr, done := make(chan []byte), make(chan error, 1), make(chan struct{})
					defer close(done)
					go func() {
						defer close(frames)
						for _, p := range parts {
							select {
							case <-time.After(p.after):
							case <-done:
								return
							}
							select {
							case frames <- []byte(p.data):
							case <-done:
								return
							}
						}
						readErr <- end
					}()
					if err := rt.recordFrames(b, pid, frames, readErr); (err == nil) != (end == errAgentEnded) {
						t.Fatal(err)
					}
				}
				connect(errLost, part{0, "one\r\ntwo\r\n"})
				connect(tc.end, tc.parts...)
				if tc.again != "" {
					connect(errAgentEnded, part{0, tc.again})
				}
				list, _, stop, err := b.open(LogRequest{Source: LogAgent, Tail: -1})
				if err != nil {
					t.Fatal(err)
				}
				stop()
				var got []string
				for _, e := range list {
					got = append(got, e.Message)
				}
				if !slices.Equal(got, tc.want) {
					t.Errorf("log %q, want %q", got, tc.want)
				}
			})
		})
	}
}

// TestAgentLogPause checks a guest that stops for a minute while it sends the
// output that it kept. The log has each line one time, and the helper log goes
// on in the pause.
func TestAgentLogPause(t *testing.T) {
	for _, tc := range []struct {
		name string
		// lines are the lines that the log has, and more the lines that the
		// session wrote while the daemon did not run.
		lines, more int
	}{
		{"all the output", 400, 5},
		{"the last output", 9000, 5},
		{"the last output with much new output", 4000, 3000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				rt := &runtime{ctx: t.Context(), run: time.Now()}
				dir, helperDir := t.TempDir(), t.TempDir()
				open := func() *logBook {
					return &logBook{dir: dir, helperDir: helperDir, warn: func(msg string, err error) { t.Error(msg, err) }}
				}
				var want []string
				var out strings.Builder
				for i := range tc.lines + tc.more {
					want = append(want, fmt.Sprintf("line %06d %s", i, strings.Repeat("x", 40)))
					out.WriteString(want[i] + "\r\n")
				}
				size := len(want[0]) + 2
				b := open()
				b.session(rt.run, 7, []byte(out.String()[:tc.lines*size]))
				b.pause()

				// The next daemon.
				b = open()
				defer func() { _ = b.remove() }()
				ring := out.String()[max(0, out.Len()-agentRing):]
				frames, readErr, done := make(chan []byte), make(chan error, 1), make(chan error, 1)
				go func() { done <- rt.recordFrames(b, 7, frames, readErr) }()
				half := min(len(ring), tc.lines*size) / 2
				frames <- []byte(ring[:half])
				time.Sleep(30 * time.Second)
				if err := os.WriteFile(filepath.Join(helperDir, vmmLogFile), []byte("msg=hello\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				time.Sleep(30 * time.Second)
				if list, err := readLogFiles(filepath.Join(dir, helperLogFile), LogHelper, -1); err != nil || len(list) != 1 {
					t.Errorf("the helper log in the pause: %v, %v", list, err)
				}
				frames <- []byte(ring[half:])
				time.Sleep(time.Second)
				readErr <- errAgentEnded
				close(frames)
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				list, err := readLogFiles(filepath.Join(dir, agentLogFile), LogAgent, -1)
				if err != nil {
					t.Fatal(err)
				}
				var got []string
				for _, e := range list {
					got = append(got, e.Message)
				}
				if !slices.Equal(got, want) {
					t.Errorf("%d lines, want %d", len(got), len(want))
				}
			})
		})
	}
}

// TestAgentLogLateBusy checks a slow guest with a program that writes all the
// time: the log goes on soon after the output that the guest agent kept.
func TestAgentLogLateBusy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := &runtime{ctx: t.Context(), run: time.Now()}
		b := &logBook{dir: t.TempDir(), helperDir: t.TempDir(), warn: func(msg string, err error) { t.Error(msg, err) }}
		defer func() { _ = b.remove() }()
		b.session(rt.run, 7, []byte("one\r\n"))
		frames, readErr, done := make(chan []byte), make(chan error, 1), make(chan error, 1)
		go func() { done <- rt.recordFrames(b, 7, frames, readErr) }()
		for _, p := range []string{"o", "n", "e\r\n"} {
			time.Sleep(logReplayMax * 2 / 3)
			frames <- []byte(p)
		}
		for i := range 300 {
			frames <- fmt.Appendf(nil, "line %d\r\n", i)
			time.Sleep(logReplayWait / 3)
		}
		list, _, stop, err := b.open(LogRequest{Source: LogAgent, Tail: -1})
		if err != nil {
			t.Fatal(err)
		}
		stop()
		if len(list) < 200 || list[0].Message != "one" || list[1].Message != "line 0" {
			t.Errorf("the log has %d lines while the program writes", len(list))
		}
		readErr <- errAgentEnded
		close(frames)
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
}

// TestFollowSlow checks a client that does not read: the log goes on, and
// the client gets a note.
func TestFollowSlow(t *testing.T) {
	b := &logBook{dir: t.TempDir(), helperDir: t.TempDir(), warn: func(msg string, err error) { t.Error(msg, err) }}
	b.begin()
	_, ch, stop, err := b.open(LogRequest{Tail: -1, Follow: true})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	b.session(time.Now(), 1, nil)
	for i := range logQueue + 10 {
		b.write([]byte(fmt.Sprintf("line %d\r\n", i)))
	}
	for range logQueue {
		<-ch
	}
	b.write([]byte("more\r\n"))
	if e := <-ch; !strings.Contains(e.Message, "10 lines are missing") {
		t.Errorf("note = %q", e.Message)
	}
	if e := <-ch; e.Message != "more" {
		t.Errorf("entry = %q", e.Message)
	}
	b.endRun()
	if _, ok := <-ch; ok {
		t.Error("the client did not end")
	}
	if err := b.remove(); err != nil {
		t.Fatal(err)
	}
	b.session(time.Now(), 2, []byte("late\r\n"))
	if _, err := os.Stat(b.dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a write after the remove made the folder: %v", err)
	}
}

func TestRemoveOldLogs(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Name: "box"})
	old, now := te.paths.SandboxLogDir("0123456789ab"), te.paths.SandboxLogDir(sb.ID)
	for _, d := range []string{old, now} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := te.m.Close(); err != nil {
		t.Fatal(err)
	}
	te.reopen()
	eventually(t, "the old logs go", func() bool { _, err := os.Stat(old); return errors.Is(err, os.ErrNotExist) })
	if _, err := os.Stat(now); err != nil {
		t.Error(err)
	}
}
