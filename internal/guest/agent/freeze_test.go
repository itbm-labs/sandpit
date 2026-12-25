//go:build linux

package agent

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// freeze starts a pause and returns its stream.
func (g *testGuest) freeze(timeout time.Duration) (net.Conn, guestproto.Response, error) {
	g.t.Helper()
	st, resp, err := g.client.Stream(guestproto.Request{Op: guestproto.OpDiskFreeze, TimeoutMS: int(timeout.Milliseconds())})
	if err == nil {
		g.t.Cleanup(func() { st.Close() })
	}
	return st, resp, err
}

// endFreeze ends the pause as the daemon does, and returns the last answer.
func endFreeze(t *testing.T, st net.Conn) guestproto.Response {
	t.Helper()
	if _, err := st.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	var resp guestproto.Response
	_ = st.SetReadDeadline(time.Now().Add(10 * time.Second))
	if err := guestproto.ReadJSON(st, &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

func fileSize(t *testing.T, p string) int64 {
	t.Helper()
	fi, err := os.Stat(p)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return fi.Size()
}

// waitGrow waits until the file p has more than n bytes.
func waitGrow(t *testing.T, p string, n int64) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); fileSize(t, p) <= n; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%s does not grow", p)
		}
	}
}

// writeLoop returns a shell loop that runs the command write until the folder
// dir or the process of the test is gone. So no loop stays when the test ends
// early, also when a time limit or a signal ends it with no clean-up.
func writeLoop(dir, write string) string {
	return fmt.Sprintf("while [ -d %s ] && [ -d /proc/%d ]; do %s; done", dir, os.Getpid(), write)
}

func TestDiskFreeze(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("this test needs bash")
	}
	g := startGuest(t, guestproto.Config{}, nil)
	if !strings.Contains(strings.Join(g.agent.featureList(), " "), guestproto.FeatureDiskFreeze) {
		t.Error("the feature is not in the list")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "log")
	// An interactive shell with a job in the foreground, which starts
	// processes all the time.
	resp := g.call(guestproto.Request{Op: guestproto.OpExecStart, ExecID: "shell", User: execUser(), TTY: true, Stdin: true, Rows: 24, Cols: 80,
		Argv: []string{bash, "--norc", "-i"}, Env: map[string]string{"PS1": "ready> "}})
	if !resp.OK {
		t.Fatal(resp.Error)
	}
	shell := g.attach("shell")
	shell.waitFor("ready> ")
	shell.send(guestproto.FrameStdin, []byte("sh -c '"+writeLoop(dir, "/bin/echo line >> "+file)+"'\n"))
	waitGrow(t, file, 100)

	st, resp, err := g.freeze(time.Minute)
	if err != nil || !resp.OK {
		t.Fatalf("freeze: %+v, %v", resp, err)
	}
	size := fileSize(t, file)
	// The agent still answers, but it starts no process.
	if resp := g.call(guestproto.Request{Op: guestproto.OpHealth}); !resp.OK {
		t.Errorf("health in the pause: %+v", resp)
	}
	started := make(chan guestproto.Response, 1)
	go func() {
		resp, err := g.client.Call(guestproto.Request{Op: guestproto.OpExecStart, ExecID: "late", User: execUser(),
			Argv: []string{"/bin/sh", "-c", "echo late > " + filepath.Join(dir, "late")}})
		if err != nil {
			resp.Error = err.Error()
		}
		started <- resp
	}()
	if _, resp, err := g.freeze(time.Minute); err == nil {
		t.Errorf("a second pause works: %+v", resp)
	}
	select {
	case resp := <-started:
		t.Errorf("a process started in the pause: %+v", resp)
	case <-time.After(200 * time.Millisecond):
	}
	if now := fileSize(t, file); now != size {
		t.Errorf("the file grew from %d to %d bytes in the pause", size, now)
	}
	if resp := endFreeze(t, st); !resp.OK {
		t.Errorf("the end of the pause: %+v", resp)
	}
	waitGrow(t, file, size)
	if resp := <-started; !resp.OK {
		t.Errorf("the late process: %+v", resp)
	}
	waitGrow(t, filepath.Join(dir, "late"), 1)

	// The shell still waits for its job, so Ctrl-C ends it.
	shell.out.Reset()
	shell.send(guestproto.FrameStdin, []byte{3})
	shell.waitFor("ready> ")
	shell.send(guestproto.FrameStdin, []byte("exit 7\n"))
	if code := shell.wait(); code != 7 {
		t.Errorf("exit code %d", code)
	}
	if out := shell.out.String(); strings.Contains(out, "Stopped") {
		t.Errorf("the shell saw the pause: %q", out)
	}
}

// TestDiskFreezeEnds ends the pause in each way but the normal one.
func TestDiskFreezeEnds(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "log")
	// With a terminal, the kernel ends the loop with the test, also when the
	// test ends in a pause: a process that is stopped cannot end itself.
	if resp := g.call(guestproto.Request{Op: guestproto.OpExecStart, ExecID: "loop", User: execUser(), TTY: true, Rows: 24, Cols: 80,
		Argv: []string{"/bin/sh", "-c", writeLoop(dir, "echo line >> "+file)}}); !resp.OK {
		t.Fatal(resp.Error)
	}
	waitGrow(t, file, 100)

	// The daemon stops.
	st, resp, err := g.freeze(time.Minute)
	if err != nil || !resp.OK {
		t.Fatalf("freeze: %+v, %v", resp, err)
	}
	size := fileSize(t, file)
	st.Close()
	waitGrow(t, file, size)

	// The copy takes too long.
	if st, resp, err = g.freeze(50 * time.Millisecond); err != nil || !resp.OK {
		t.Fatalf("freeze: %+v, %v", resp, err)
	}
	if err := guestproto.ReadJSON(st, &resp); err != nil || resp.OK || !strings.Contains(resp.Error, "50ms") {
		t.Errorf("the answer after the time limit: %+v, %v", resp, err)
	}
	waitGrow(t, file, fileSize(t, file))

	// The sandbox stops in the pause.
	if st, resp, err = g.freeze(time.Minute); err != nil || !resp.OK {
		t.Fatalf("freeze: %+v, %v", resp, err)
	}
	g.agent.shutdown(5 * time.Second)
	if resp := endFreeze(t, st); resp.OK {
		t.Error("the pause that a shutdown ended is OK")
	}
	if _, _, err := g.freeze(time.Minute); err == nil {
		t.Error("a pause during the shutdown works")
	}
}

// TestFreezeDisk freezes a real file system when SANDPIT_TEST_FREEZE_DIR
// names a folder on one that only this test uses. It needs root.
func TestFreezeDisk(t *testing.T) {
	a := newTestAgent(t.TempDir())
	if _, err := a.freezeDisk(); err == nil {
		t.Error("a freeze with no disk works")
	}
	dir := os.Getenv("SANDPIT_TEST_FREEZE_DIR")
	if dir == "" {
		// The proc file system cannot freeze.
		f, err := os.Open("/proc")
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		a.opts.rwDisk = f
		if _, err := a.freezeDisk(); err == nil {
			t.Error("a freeze of /proc works")
		}
		return
	}
	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	a.opts.rwDisk = f
	thaw, err := a.freezeDisk()
	if err != nil {
		t.Fatal(err)
	}
	wrote := make(chan error, 1)
	go func() { wrote <- os.WriteFile(filepath.Join(dir, "in-the-pause"), []byte("x"), 0o600) }()
	select {
	case err := <-wrote:
		t.Errorf("a write in the pause ended: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	thaw()
	thaw() // The second call does nothing.
	if err := <-wrote; err != nil {
		t.Error(err)
	}
}

func TestParseTaskStat(t *testing.T) {
	for _, c := range []struct {
		in    string
		state byte
		ppid  int
		ok    bool
	}{
		{"12 (sh) S 7 12 12 0", 'S', 7, true},
		{"12 (a) T 9 (b) T 3 1", 'T', 3, true},
		{"12 (sh", 0, 0, false},
		{"12 (sh) S", 0, 0, false},
		{"12 (sh) SS 1", 0, 0, false},
		{"12 (sh) S x", 0, 0, false},
		{"12 (sh) S -1", 0, 0, false},
		{"", 0, 0, false},
	} {
		state, ppid, ok := parseTaskStat([]byte(c.in))
		if state != c.state || ppid != c.ppid || ok != c.ok {
			t.Errorf("%q: %c %d %v", c.in, state, ppid, ok)
		}
	}
}

func FuzzParseTaskStat(f *testing.F) {
	f.Add([]byte("12 (sh) S 7 12 12 0"))
	f.Add([]byte("1 ()) T 0"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if _, ppid, ok := parseTaskStat(data); ok && ppid < 0 {
			t.Errorf("%q: parent %d", data, ppid)
		}
	})
}

// TestByGeneration checks the sequence of the stops, also for a list with a
// loop, which can come from two moments.
func TestByGeneration(t *testing.T) {
	procs := map[int]task{1: {pid: 1}, 9: {pid: 9, ppid: 1}, 3: {pid: 3, ppid: 9}, 4: {pid: 4, ppid: 3}, 5: {pid: 5, ppid: 1}}
	var got []string
	for _, p := range byGeneration(procs) {
		got = append(got, fmt.Sprint(p.pid))
	}
	if s := strings.Join(got, " "); s != "1 5 9 3 4" {
		t.Errorf("the sequence is %s", s)
	}
	loop := map[int]task{7: {pid: 7, ppid: 8}, 8: {pid: 8, ppid: 7}}
	if n := len(byGeneration(loop)); n != 2 {
		t.Errorf("%d processes", n)
	}
	if childOf(loop, 7, 1) || !childOf(procs, 4, 9) || childOf(procs, 9, 3) {
		t.Error("childOf is wrong")
	}
}
