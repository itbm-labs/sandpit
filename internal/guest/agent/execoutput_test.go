//go:build linux

package agent

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

// slowReader reads the frames of an attach stream. It waits for pause
// before the first read and after each step bytes of output.
type slowReader struct {
	st    net.Conn
	step  int
	pause time.Duration
}

// result is the output that a slowReader got.
type result struct {
	n    int
	sum  string
	tail []byte
	exit *int
	err  error
}

func (r slowReader) read() result {
	h := sha256.New()
	var res result
	next := 0
	for {
		if res.n >= next {
			time.Sleep(r.pause)
			next = res.n + r.step
		}
		typ, data, err := guestproto.ReadTyped(r.st)
		if err != nil {
			res.err = err
			break
		}
		if typ == guestproto.FrameExit {
			var e guestproto.Exit
			res.err = json.Unmarshal(data, &e)
			res.exit = &e.ExitCode
			break
		}
		h.Write(data)
		res.n += len(data)
		res.tail = append(res.tail, data...)
		if over := len(res.tail) - 64<<10; over > 0 {
			res.tail = append(res.tail[:0], res.tail[over:]...)
		}
	}
	res.sum = hex.EncodeToString(h.Sum(nil))
	return res
}

// numbersCommand prints the numbers 1 to n, one on each line.
func numbersCommand(n int) []string { return []string{"seq", "1", fmt.Sprint(n)} }

// numbers is the output of numbersCommand(n), as its size and checksum.
func numbers(t *testing.T, n int) (int, string) {
	t.Helper()
	h := sha256.New()
	cmd := exec.Command("seq", "1", fmt.Sprint(n))
	cw := &countWriter{w: h}
	cmd.Stdout = cw
	if err := cmd.Run(); err != nil {
		t.Skipf("seq does not work: %v", err)
	}
	return cw.n, hex.EncodeToString(h.Sum(nil))
}

type countWriter struct {
	w io.Writer
	n int
}

func (c *countWriter) Write(p []byte) (int, error) {
	c.n += len(p)
	if c.w == nil {
		return len(p), nil
	}
	return c.w.Write(p)
}

// fillPipeName is the program name with which the test binary runs as
// fillPipe. The dd program cannot do this on each host: the dd of uutils, as
// in Ubuntu 26.04, waits on a full pipe also with oflag=nonblock.
const fillPipeName = "sandpit-test-fill"

func init() {
	if len(os.Args) == 2 && filepath.Base(os.Args[0]) == fillPipeName {
		os.Exit(fillPipe(os.Args[1]))
	}
}

// fillPipe writes output until nobody takes more, and then ends with a full
// pipe. Its last step is to write the number of bytes to the file record.
func fillPipe(record string) int {
	const stdout = 1
	if err := unix.SetNonblock(stdout, true); err != nil {
		return 1
	}
	buf := make([]byte, 4096)
	total := 0
	for last := time.Now(); time.Since(last) < 500*time.Millisecond; {
		n, err := unix.Write(stdout, buf)
		switch err {
		case nil:
			total += n
			last = time.Now()
		case unix.EINTR:
		case unix.EAGAIN:
			time.Sleep(5 * time.Millisecond)
		default:
			return 1
		}
	}
	if err := os.WriteFile(record+".tmp", []byte(strconv.Itoa(total)), 0o644); err != nil {
		return 1
	}
	if err := os.Rename(record+".tmp", record); err != nil {
		return 1
	}
	return 0
}

// fillPipeCommand returns a shell command that runs fillPipe while a
// background process keeps the output open, and the record file. Run it as
// execUser: another user cannot open the test binary.
func fillPipeCommand(t *testing.T) (cmd, record string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := sharedTestDir(t)
	fill := filepath.Join(dir, fillPipeName)
	if err := os.Symlink(exe, fill); err != nil {
		t.Fatal(err)
	}
	record = filepath.Join(dir, "bytes")
	return fmt.Sprintf("sleep 60 & '%s' '%s'", fill, record), record
}

// filledBytes waits until fillPipe ends and returns the number of bytes that
// it wrote.
func filledBytes(t *testing.T, record string) int {
	t.Helper()
	n, err := strconv.Atoi(waitTestFile(t, record))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (g *testGuest) stream(id string) net.Conn {
	g.t.Helper()
	st, _, err := g.client.Stream(guestproto.Request{Op: guestproto.OpExecAttach, ExecID: id})
	if err != nil {
		g.t.Fatalf("attach %s: %v", id, err)
	}
	g.t.Cleanup(func() { st.Close() })
	return st
}

// The client of a foreground exec gets all the output, also when the
// command is much faster than the client and when the client attaches
// late. The output is larger than all the queues between them.
func TestExecForegroundOutputWaitsForTheClient(t *testing.T) {
	const lines = 6_000_000 // 46 MB
	size, sum := numbers(t, lines)
	g := startGuest(t, guestproto.Config{}, nil)
	g.start(guestproto.Request{ExecID: "big", Argv: numbersCommand(lines), Foreground: true, User: execUser()})
	time.Sleep(300 * time.Millisecond) // the command fills the ring
	res := slowReader{st: g.stream("big"), step: 8 << 20, pause: 100 * time.Millisecond}.read()
	if res.err != nil || res.exit == nil || *res.exit != 0 {
		t.Fatalf("after %d of %d bytes: exit %v, %v", res.n, size, res.exit, res.err)
	}
	if res.n != size || res.sum != sum {
		t.Fatalf("got %d bytes with the checksum %s, want %d bytes with %s", res.n, res.sum, size, sum)
	}
}

// The command of a foreground exec exits while its last output waits in
// the pipe for a slow client, and a background process keeps the pipe
// open. The client gets the output before the exit frame.
func TestExecForegroundOutputAfterTheExit(t *testing.T) {
	const drain = 50 * time.Millisecond
	g := startGuest(t, guestproto.Config{}, func(o *options) { o.drainTimeout = drain })
	cmd, record := fillPipeCommand(t)
	g.start(guestproto.Request{ExecID: "last", Argv: []string{"/bin/sh", "-c", cmd}, Foreground: true, User: execUser()})
	st := g.stream("last")
	want := filledBytes(t, record)
	deadline := time.Now().Add(20 * time.Second)
	for g.call(guestproto.Request{Op: guestproto.OpExecStatus, ExecID: "last"}).Running {
		if time.Now().After(deadline) {
			t.Fatal("the command did not exit")
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(10 * drain)
	res := slowReader{st: st, step: 1 << 20, pause: 10 * time.Millisecond}.read()
	if res.err != nil || res.exit == nil || *res.exit != 0 {
		t.Fatalf("exit %v, %v", res.exit, res.err)
	}
	if res.n != want {
		t.Fatalf("got %d bytes, want %d", res.n, want)
	}
}

// A background process keeps the output open and writes without an end.
// The exec still ends after its command, and the client has the output of
// the command.
func TestExecForegroundEndsWithABackgroundWriter(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, func(o *options) { o.drainTimeout = 200 * time.Millisecond })
	g.start(guestproto.Request{ExecID: "bg", Foreground: true, User: execUser(),
		Argv: []string{"/bin/sh", "-c", `echo first; (while :; do echo more; done) & exit 4`}})
	done := make(chan result, 1)
	st := g.stream("bg")
	go func() { done <- slowReader{st: st, step: 64 << 10, pause: 20 * time.Millisecond}.read() }()
	select {
	case res := <-done:
		if res.err != nil || res.exit == nil || *res.exit != 4 {
			t.Fatalf("exit %v, %v", res.exit, res.err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the exec did not end")
	}
}

// A client of a foreground exec that goes away does not hold the command.
// The next client gets the output again, from the ring.
func TestExecForegroundClientGoesAway(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	g.start(guestproto.Request{ExecID: "gone", Foreground: true, User: execUser(),
		Argv: []string{"/bin/sh", "-c", `seq 1 2000000; echo end; exec sleep 60`}})
	st := g.stream("gone")
	if _, _, err := guestproto.ReadTyped(st); err != nil {
		t.Fatal(err)
	}
	waitGoroutines(t, "(*session).waitRoom", 1) // the client is slow, so the command waits
	st.Close()
	waitGoroutines(t, "(*session).waitRoom", 0)
	waitGoroutines(t, "writeOutput", 0)
	// The command writes the rest of its output with no client, or waits
	// for the new client.
	st = g.stream("gone")
	var tail []byte
	for !bytes.HasSuffix(tail, []byte("\n2000000\nend\n")) {
		typ, data, err := guestproto.ReadTyped(st)
		if err != nil || typ != guestproto.FrameStdout {
			t.Fatalf("frame %d, %v; the output ends with %q", typ, err, tail)
		}
		tail = append(tail, data...)
		tail = tail[max(0, len(tail)-32):]
	}
	b, _ := json.Marshal(guestproto.Signal{Signal: "SIGTERM"})
	if err := guestproto.WriteTyped(st, guestproto.FrameSignal, b); err != nil {
		t.Fatal(err)
	}
	if res := (slowReader{st: st, step: 1 << 20}).read(); res.exit == nil || *res.exit != 143 {
		t.Fatalf("exit %v, %v", res.exit, res.err)
	}
}

// A foreground exec whose client never attaches does not wait for it
// without an end.
func TestExecForegroundWithNoClient(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, func(o *options) { o.attachWait = 300 * time.Millisecond })
	g.start(guestproto.Request{ExecID: "none", Argv: numbersCommand(500_000), Foreground: true, User: execUser()})
	deadline := time.Now().Add(20 * time.Second)
	for {
		st := g.call(guestproto.Request{Op: guestproto.OpExecStatus, ExecID: "none"})
		if !st.Running {
			if st.ExitCode == nil || *st.ExitCode != 0 {
				t.Fatalf("status %+v", st)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the command waits for a client that does not come")
		}
		time.Sleep(20 * time.Millisecond)
	}
	res := slowReader{st: g.stream("none"), step: 1 << 20}.read()
	if res.exit == nil || *res.exit != 0 || !bytes.HasSuffix(res.tail, []byte("\n500000\n")) {
		t.Fatalf("exit %v, %v; the output ends with %q", res.exit, res.err, res.tail[max(0, len(res.tail)-40):])
	}
}

// A signal acts while the output of a foreground exec waits for the client.
func TestExecForegroundSignalWhileOutputWaits(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	g.start(guestproto.Request{ExecID: "sig", Argv: []string{"yes"}, Foreground: true, User: execUser()})
	st := g.stream("sig")
	waitGoroutines(t, "(*session).waitRoom", 1)
	b, _ := json.Marshal(guestproto.Signal{Signal: "SIGINT"})
	if err := guestproto.WriteTyped(st, guestproto.FrameSignal, b); err != nil {
		t.Fatal(err)
	}
	res := slowReader{st: st, step: 1 << 20}.read()
	if res.err != nil || res.exit == nil || *res.exit != 130 {
		t.Fatalf("exit %v, %v", res.exit, res.err)
	}
}

// Only one client holds the command. Another client of the same exec that
// reads nothing is disconnected, and the first client gets all the output.
func TestExecForegroundExtraClientDoesNotHold(t *testing.T) {
	const lines = 4_000_000
	size, sum := numbers(t, lines)
	g := startGuest(t, guestproto.Config{}, nil)
	g.start(guestproto.Request{ExecID: "two", Argv: numbersCommand(lines), Foreground: true, User: execUser()})
	first := g.stream("two")
	// The guest agent answers an attach before it adds the client.
	x := g.agent.execs.get("two")
	waittest.Until(t, "the first client holds the command", func() bool {
		x.mu.Lock()
		defer x.mu.Unlock()
		return x.owner != nil
	})
	second := g.stream("two")
	res := slowReader{st: first, step: 1 << 30}.read()
	if res.err != nil || res.exit == nil || res.n != size || res.sum != sum {
		t.Fatalf("got %d bytes, want %d; exit %v, %v", res.n, size, res.exit, res.err)
	}
	other := slowReader{st: second, step: 1 << 30}.read()
	if other.exit != nil {
		t.Fatalf("the client that reads nothing got the exit frame after %d bytes", other.n)
	}
}

// A slow client of a TTY session stays connected: it misses old output, and
// gets the last output and the exit frame.
func TestExecTTYSlowClientSkips(t *testing.T) {
	const lines = 4_000_000 // 31 MB, more than maxPending
	g := startGuest(t, guestproto.Config{}, nil)
	g.start(guestproto.Request{ExecID: "tty", TTY: true, Stdin: true, User: execUser(),
		Argv: []string{"/bin/sh", "-c", fmt.Sprintf(`sleep 0.5; seq 1 %d; echo the end; exit 7`, lines)}})
	st := g.stream("tty")
	// The client reads nothing until the command exited.
	deadline := time.Now().Add(60 * time.Second)
	for g.call(guestproto.Request{Op: guestproto.OpExecStatus, ExecID: "tty"}).Running {
		if time.Now().After(deadline) {
			t.Fatal("the command waits for the client")
		}
		time.Sleep(50 * time.Millisecond)
	}
	res := slowReader{st: st, step: 1 << 30}.read()
	if res.err != nil || res.exit == nil || *res.exit != 7 {
		t.Fatalf("exit %v, %v after %d bytes", res.exit, res.err, res.n)
	}
	want := []byte(fmt.Sprintf("\r\n%d\r\nthe end\r\n", lines))
	if !bytes.HasSuffix(res.tail, want) {
		t.Fatalf("the output ends with %q", res.tail[max(0, len(res.tail)-60):])
	}
	if res.n > maxPending+4<<20 {
		t.Fatalf("the client got %d bytes, so nothing was skipped", res.n)
	}
}

// Small chunks that wait go out as one frame. The two streams keep their
// order, and no frame is larger than maxChunk.
func TestSubscriberJoinsSmallChunks(t *testing.T) {
	ring := newOutputRing(ringSize)
	u := newSubscriber(clientHolds)
	push := func(typ byte, s string) { u.push(outChunk{typ: typ, data: []byte(s)}, ring) }
	big := string(bytes.Repeat([]byte("x"), maxChunk-1))
	push(guestproto.FrameStdout, "a")
	push(guestproto.FrameStdout, "b")
	push(guestproto.FrameStderr, "c")
	push(guestproto.FrameStdout, "d")
	push(guestproto.FrameStdout, big)
	push(guestproto.FrameStdout, "e")
	u.pushExit(3)
	for _, want := range []outChunk{
		{guestproto.FrameStdout, []byte("ab")},
		{guestproto.FrameStderr, []byte("c")},
		{guestproto.FrameStdout, []byte("d" + big)},
		{guestproto.FrameStdout, []byte("e")},
	} {
		c, exit, ok := u.next()
		if !ok || exit != nil || c.typ != want.typ || !bytes.Equal(c.data, want.data) {
			t.Fatalf("next = type %d, %d bytes, exit %v, %v; want type %d, %d bytes", c.typ, len(c.data), exit, ok, want.typ, len(want.data))
		}
	}
	if n := u.waiting(); n != 0 {
		t.Errorf("%d bytes wait after the last chunk", n)
	}
	if _, exit, ok := u.next(); !ok || exit == nil || *exit != 3 {
		t.Errorf("next after the output = exit %v, %v", exit, ok)
	}
}
