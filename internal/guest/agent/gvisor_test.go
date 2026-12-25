//go:build linux

package agent

import (
	"archive/tar"
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/backend/gvisor/runscpath"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/waittest"
)

// TestGVisor runs sandpit-init as PID 1 in gVisor. It needs root, runsc and
// a busybox root file system tarball:
//
//	SANDPIT_GUEST_RUNSC=/usr/local/bin/runsc \
//	SANDPIT_GUEST_ROOTFS=/path/to/busybox-rootfs.tar \
//	go test -run TestGVisor ./internal/guest/agent/
func TestGVisor(t *testing.T) {
	runsc := os.Getenv("SANDPIT_GUEST_RUNSC")
	rootfsTar := os.Getenv("SANDPIT_GUEST_ROOTFS")
	if runsc == "" || rootfsTar == "" {
		t.Skip("set SANDPIT_GUEST_RUNSC and SANDPIT_GUEST_ROOTFS to run sandpit-init in gVisor")
	}
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	dir, err := os.MkdirTemp("", "sg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })

	initBin := filepath.Join(dir, "sandpit-init")
	build := exec.Command("go", "build", "-o", initBin, "github.com/itbm-labs/sandpit/cmd/sandpit-init")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	rootfs := filepath.Join(dir, "bundle", "rootfs")
	files := filepath.Join(dir, "files")
	run := filepath.Join(dir, "run")
	varRun := filepath.Join(dir, "varrun") // /var/run in the guest, to reach the Docker socket
	for _, d := range []string{rootfs, filepath.Join(files, "bin"), run, varRun, filepath.Join(dir, "state")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("tar", "-xf", rootfsTar, "-C", rootfs).CombinedOutput(); err != nil {
		t.Fatalf("unpack: %v\n%s", err, out)
	}
	writeTestFile(t, filepath.Join(files, "bin", "sandpit-init"), "", 0o755)
	// A fake dockerd records the socket activation and waits for SIGTERM.
	writeTestFile(t, filepath.Join(rootfs, "usr/bin/dockerd"), `#!/bin/sh
trap 'echo stopped >> /var/run/fake-dockerd.out; exit 0' TERM
echo "pid=$$ listen_pid=$LISTEN_PID fds=$LISTEN_FDS fd3=$(readlink /proc/$$/fd/3) args=$*" > /var/run/fake-dockerd.tmp
mv /var/run/fake-dockerd.tmp /var/run/fake-dockerd.out
while :; do sleep 0.1; done
`, 0o755)
	writeTestFile(t, filepath.Join(files, "ca.pem"), string(testCAPEM(t, "Sandpit test CA")), 0o644)
	cfg := guestproto.Config{
		SandboxID: "abcabcabcabc", Name: "gv-test", Hostname: "gv-test",
		AgentUser: "agent", AgentUID: 1000, AgentGID: 1000, AgentHome: "/home/agent", Workdir: "/home/agent",
		AgentCommand: []string{"/bin/sh", "-c", "echo agent-started; exec sh"}, AgentAutostart: true,
		Env:     map[string]string{"SANDPIT": "1"},
		GitName: "Ann Example", GitEmail: "ann@example.com", Sudo: true,
		Docker: true, DockerArgs: []string{"--fake-arg"},
	}
	data, _ := json.Marshal(cfg)
	writeTestFile(t, filepath.Join(files, "config.json"), string(data), 0o644)

	caps := []string{"CAP_CHOWN", "CAP_DAC_OVERRIDE", "CAP_DAC_READ_SEARCH", "CAP_FOWNER", "CAP_FSETID",
		"CAP_KILL", "CAP_SETGID", "CAP_SETUID", "CAP_SETPCAP", "CAP_NET_BIND_SERVICE", "CAP_NET_RAW",
		"CAP_SYS_CHROOT", "CAP_SYS_PTRACE", "CAP_SYS_ADMIN", "CAP_MKNOD", "CAP_AUDIT_WRITE", "CAP_SETFCAP"}
	bind := func(src, dst, mode string) map[string]any {
		return map[string]any{"destination": dst, "type": "bind", "source": src, "options": []string{"rbind", mode}}
	}
	spec := map[string]any{
		"ociVersion": "1.0.2",
		"process": map[string]any{
			"user": map[string]any{"uid": 0, "gid": 0}, "args": []string{"/.sandpit/bin/sandpit-init"},
			"env": []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin"}, "cwd": "/",
			"capabilities": map[string]any{"bounding": caps, "effective": caps, "permitted": caps},
		},
		"root":     map[string]any{"path": "rootfs"},
		"hostname": "gv-test",
		"mounts": []any{
			map[string]any{"destination": "/proc", "type": "proc", "source": "proc"},
			map[string]any{"destination": "/dev", "type": "tmpfs", "source": "tmpfs", "options": []string{"nosuid", "mode=755"}},
			map[string]any{"destination": "/dev/pts", "type": "devpts", "source": "devpts", "options": []string{"nosuid", "noexec", "newinstance", "ptmxmode=0666", "mode=0620"}},
			map[string]any{"destination": "/sys", "type": "sysfs", "source": "sysfs", "options": []string{"nosuid", "noexec", "nodev", "ro"}},
			bind(files, "/.sandpit", "ro"),
			bind(initBin, "/.sandpit/bin/sandpit-init", "ro"),
			bind(run, "/run/sandpit", "rw"),
			bind(varRun, "/var/run", "rw"),
		},
		"linux": map[string]any{"namespaces": []any{
			map[string]any{"type": "pid"}, map[string]any{"type": "ipc"}, map[string]any{"type": "uts"},
			map[string]any{"type": "mount"}, map[string]any{"type": "network"},
		}},
	}
	data, _ = json.Marshal(spec)
	writeTestFile(t, filepath.Join(dir, "bundle", "config.json"), string(data), 0o644)

	logPath := filepath.Join(dir, "runsc.log")
	logf, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer logf.Close()
	state := filepath.Join(dir, "state")
	cmd := exec.Command(runsc, "--root="+state, "--network=none", "--host-uds=create", "--overlay2=none", "--ignore-cgroups",
		"run", "--bundle", filepath.Join(dir, "bundle"), "sgtest")
	cmd.Stdout, cmd.Stderr = logf, logf
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	t.Cleanup(func() {
		_ = exec.Command(runsc, "--root="+state, "delete", "-force", "sgtest").Run()
		// runsc leaves a bind mount of a network namespace in its state
		// folder. Remove it, so that the folder (and the namespace) go.
		_ = unix.Unmount(filepath.Join(state, "null-netns"), unix.MNT_DETACH)
		if t.Failed() || testing.Verbose() {
			b, _ := os.ReadFile(logPath)
			t.Logf("runsc log:\n%s", b)
		}
	})

	sock := filepath.Join(run, "agent.sock")
	var conn net.Conn
	for deadline := time.Now().Add(30 * time.Second); ; {
		if conn, err = net.Dial("unix", sock); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no agent socket: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	c, hello, err := guestproto.NewClient(conn)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	t.Logf("hello: %+v", hello)
	g := &testGuest{t: t, client: c}

	// The agent session starts at boot.
	g.waitAgentSession()
	ag := g.attach(guestproto.AgentExecID)
	ag.waitFor("agent-started")
	ag.send(guestproto.FrameStdin, []byte("id; hostname; echo $SSL_CERT_FILE; cat ~/.gitconfig; exit 5\n"))
	if code := ag.wait(); code != 5 {
		t.Fatalf("agent exit code %d: %q", code, ag.out.String())
	}
	for _, want := range []string{"uid=1000(agent) gid=1000(agent)", "gv-test", "/etc/ssl/certs/ca-certificates.crt", "Ann Example"} {
		if !strings.Contains(ag.out.String(), want) {
			t.Errorf("no %q in the agent output %q", want, ag.out.String())
		}
	}

	g.start(guestproto.Request{ExecID: "e1", Argv: []string{"/bin/sh", "-c", "echo hi; echo oops >&2; exit 3"}})
	a := g.attach("e1")
	if code := a.wait(); code != 3 || a.out.String() != "hi\n" || a.stderr.String() != "oops\n" {
		t.Fatalf("e1: %d %q %q", code, a.out.String(), a.stderr.String())
	}

	g.start(guestproto.Request{ExecID: "tty", TTY: true, Rows: 33, Cols: 101,
		Argv: []string{"/bin/sh", "-c", `stty size; read x; stty size; echo "got:$x"`}})
	tt := g.attach("tty")
	tt.waitFor("33 101")
	tt.sendJSON(guestproto.FrameResize, guestproto.Resize{Rows: 44, Cols: 120})
	tt.send(guestproto.FrameStdin, []byte("hello\n"))
	tt.waitFor("got:hello")
	if code := tt.wait(); code != 0 || !strings.Contains(tt.out.String(), "44 120") {
		t.Fatalf("tty: %d %q", code, tt.out.String())
	}

	g.start(guestproto.Request{ExecID: "sleep", Argv: []string{"sleep", "60"}})
	sl := g.attach("sleep")
	sl.sendJSON(guestproto.FrameSignal, guestproto.Signal{Signal: "TERM"})
	if code := sl.wait(); code != 143 {
		t.Fatalf("sleep exit code %d", code)
	}

	// Copy files in and out.
	st, _, err := c.Stream(guestproto.Request{Op: guestproto.OpFilesPut, Path: "/home/agent"})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = st.Write(makeTar(t, []tarEntry{{name: "proj/", typ: tar.TypeDir, mode: 0o755}, {name: "proj/f.txt", typ: tar.TypeReg, body: "data"}}))
	st.Close()
	var resp guestproto.Response
	if err := guestproto.ReadJSON(st, &resp); err != nil || !resp.OK {
		t.Fatalf("put: %+v %v", resp, err)
	}
	g.start(guestproto.Request{ExecID: "ls", Argv: []string{"ls", "-ln", "/home/agent/proj"}})
	if l := g.attach("ls"); l.wait() != 0 || !strings.Contains(l.out.String(), "1000     1000") {
		t.Fatalf("ls: %q", l.out.String())
	}
	st, _, err = c.Stream(guestproto.Request{Op: guestproto.OpFilesGet, Path: "/home/agent/proj"})
	if err != nil {
		t.Fatal(err)
	}
	tarData, _ := io.ReadAll(st)
	if h := readTar(t, tarData)["proj/f.txt"]; h == nil || h.PAXRecords["body"] != "data" || h.Uid != 1000 {
		t.Fatalf("get: %+v", h)
	}

	// Process lookup: the accepted socket of "nc -l" has local port 5555.
	g.start(guestproto.Request{ExecID: "srv", Argv: []string{"nc", "-l", "-p", "5555"}, Stdin: true})
	// 15B3 is port 5555, and 0A is the state "listen".
	g.start(guestproto.Request{ExecID: "srv-up", Argv: []string{"/bin/sh", "-c",
		"until grep -q ':15B3 [0-9A-F]*:0000 0A ' /proc/net/tcp /proc/net/tcp6; do sleep 0.1; done"}})
	if code := g.attach("srv-up").wait(); code != 0 {
		t.Fatalf("the wait for nc ended with exit code %d", code)
	}
	g.start(guestproto.Request{ExecID: "cli", Argv: []string{"/bin/sh", "-c", "sleep 5 | nc 127.0.0.1 5555"}})
	var lookup guestproto.Response
	for deadline := time.Now().Add(10 * time.Second); ; {
		lookup, err = c.Call(guestproto.Request{Op: guestproto.OpProcessLookup, SrcPort: 5555})
		if err == nil && lookup.Command == "nc -l -p 5555" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("lookup: %+v %v", lookup, err)
		}
		time.Sleep(200 * time.Millisecond)
	}
	if lookup.User != "agent" || lookup.PID <= 1 {
		t.Fatalf("lookup: %+v", lookup)
	}

	// PID 1 reaps orphans: the background sleep exits after its parent.
	g.start(guestproto.Request{ExecID: "orphan", Argv: []string{"/bin/sh", "-c", "(sleep 0.3 &); exit 0"}})
	if code := g.attach("orphan").wait(); code != 0 {
		t.Fatalf("orphan exit code %d", code)
	}
	// The sleep and a zombie of it are both gone in the end.
	for n, deadline := 0, time.Now().Add(waittest.Limit); ; n++ {
		id := fmt.Sprintf("zombies-%d", n)
		g.start(guestproto.Request{ExecID: id, User: "root",
			Argv: []string{"/bin/sh", "-c", "for f in /proc/[0-9]*/stat; do read -r line < $f && echo \"$line\"; done"}})
		z := g.attach(id)
		z.wait()
		if !strings.Contains(z.out.String(), "(sandpit-init)") {
			t.Fatalf("bad process list %q", z.out.String())
		}
		left := ""
		for line := range strings.SplitSeq(z.out.String(), "\n") {
			if f := strings.Fields(line); len(f) > 3 && (f[2] == "Z" || f[1] == "(sleep)" && f[3] == "1") {
				left = line
			}
		}
		if left == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a process that no one reaps: %s", left)
		}
		time.Sleep(200 * time.Millisecond)
	}

	// The first client of the Docker socket starts dockerd.
	dc, err := net.Dial("unix", filepath.Join(varRun, "docker.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer dc.Close()
	var fake string
	for deadline := time.Now().Add(10 * time.Second); ; {
		g.start(guestproto.Request{ExecID: "fake", Argv: []string{"cat", "/var/run/fake-dockerd.out"}, User: "root"})
		f := g.attach("fake")
		if f.wait() == 0 {
			fake = f.out.String()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("dockerd did not start")
		}
		time.Sleep(200 * time.Millisecond)
	}
	f := strings.Fields(fake)
	if len(f) < 4 || strings.TrimPrefix(f[0], "pid=") != strings.TrimPrefix(f[1], "listen_pid=") || f[2] != "fds=1" ||
		!strings.HasPrefix(f[3], "fd3=socket:[") || !strings.HasSuffix(strings.TrimSpace(fake), "args=-H fd:// --fake-arg") {
		t.Fatalf("bad socket activation: %q", fake)
	}

	// The SSH server (sshd_test.go).
	gvisorSSH(t, g)

	// Shutdown stops the guest.
	if _, err := c.Call(guestproto.Request{Op: guestproto.OpShutdown, TimeoutMS: 2000}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		if err != nil {
			t.Fatalf("runsc: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the guest did not stop")
	}
	if b, err := os.ReadFile(filepath.Join(varRun, "fake-dockerd.out")); err != nil || !strings.Contains(string(b), "stopped") {
		t.Fatalf("dockerd did not get SIGTERM: %q %v", b, err)
	}
	if b, _ := os.ReadFile(filepath.Join(rootfs, "etc/sudoers.d/sandpit-agent")); len(b) != 0 {
		t.Fatal("busybox has no /etc/sudoers.d, but the rule was written")
	}
}

// replayProbeEnv selects the guest side of TestGVisorReplayProbe.
const replayProbeEnv = "SANDPIT_REPLAY_PROBE"

// replayProbeRunsc finds the runsc binary for TestGVisorReplayProbe with the
// rules of the gVisor backend. SANDPIT_GUEST_RUNSC gives the binary. Else
// the candidates are runsc in PATH, then the fallbacks of runscpath.
func replayProbeRunsc() (string, error) {
	return runscpath.Find(runscpath.OS(), os.Getenv("SANDPIT_GUEST_RUNSC"), runscpath.Fallbacks)
}

// TestGVisorReplayProbe runs the file event replay in gVisor. It checks
// the inotify events that the guest gets for each replay operation, and
// that the host files keep their content and modification time. The test
// runs its own binary in the guest, on a bind mount of a host folder, as
// the gVisor backend does with the workspace. It also logs the guest
// events of a host write. It needs root and runsc (see replayProbeRunsc):
//
//	go test -run TestGVisorReplayProbe -v ./internal/guest/agent/
func TestGVisorReplayProbe(t *testing.T) {
	if os.Getenv(replayProbeEnv) == "guest" {
		guestReplayProbe(t)
		return
	}
	runsc, err := replayProbeRunsc()
	if err != nil {
		t.Skipf("no runsc: %v", err)
	}
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("", "sgr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	ws, ro := filepath.Join(dir, "ws"), filepath.Join(dir, "ro")
	makeReplayTree(t, ws, ro)
	// The host writes to the folder hostdir, so that its write changes no
	// file of the replay cases.
	if err := os.Mkdir(filepath.Join(ws, "hostdir"), 0o755); err != nil {
		t.Fatal(err)
	}
	before := replaySnapshot(t, []string{"hostdir"}, ws, ro)
	// A host watch finds the events that the replay gives on the host.
	hostWatch := newInotifyWatcher(t, map[string]string{"ws": ws, "sub": filepath.Join(ws, "sub")})

	// The root file system has only the test binary and the libraries
	// that it can need.
	bundle := filepath.Join(dir, "bundle")
	rootfs := filepath.Join(bundle, "rootfs")
	for _, d := range []string{"proc", "ws", "ro"} {
		if err := os.MkdirAll(filepath.Join(rootfs, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeTestFile(t, filepath.Join(rootfs, "probe"), "", 0o755)
	bind := func(src, dst, mode string) map[string]any {
		return map[string]any{"destination": dst, "type": "bind", "source": src, "options": []string{"rbind", mode}}
	}
	mounts := []any{
		map[string]any{"destination": "/proc", "type": "proc", "source": "proc"},
		bind(self, "/probe", "ro"),
		bind(ws, "/ws", "rw"),
		bind(ro, "/ro", "ro"),
	}
	for _, d := range []string{"/usr", "/lib", "/lib64", "/lib32", "/libx32"} {
		fi, err := os.Lstat(d)
		switch {
		case err != nil:
			continue
		case fi.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(d)
			if err == nil {
				err = os.Symlink(target, filepath.Join(rootfs, d))
			}
			if err != nil {
				t.Fatal(err)
			}
		case fi.IsDir():
			if err := os.Mkdir(filepath.Join(rootfs, d), 0o755); err != nil {
				t.Fatal(err)
			}
			mounts = append(mounts, bind(d, d, "ro"))
		}
	}
	caps := []string{"CAP_CHOWN", "CAP_DAC_OVERRIDE", "CAP_DAC_READ_SEARCH", "CAP_FOWNER", "CAP_FSETID"}
	spec := map[string]any{
		"ociVersion": "1.0.2",
		"process": map[string]any{
			"user": map[string]any{"uid": 0, "gid": 0},
			"args": []string{"/probe", "-test.run=^TestGVisorReplayProbe$", "-test.v"},
			"env":  []string{"PATH=/usr/bin:/bin", replayProbeEnv + "=guest"}, "cwd": "/",
			"capabilities": map[string]any{"bounding": caps, "effective": caps, "permitted": caps},
		},
		"root":   map[string]any{"path": "rootfs", "readonly": true},
		"mounts": mounts,
		"linux": map[string]any{"namespaces": []any{
			map[string]any{"type": "pid"}, map[string]any{"type": "ipc"}, map[string]any{"type": "uts"},
			map[string]any{"type": "mount"}, map[string]any{"type": "network"},
		}},
	}
	data, _ := json.Marshal(spec)
	writeTestFile(t, filepath.Join(bundle, "config.json"), string(data), 0o644)

	state := filepath.Join(dir, "state")
	cmd := exec.Command(runsc, "--root="+state, "--network=none", "--overlay2=none", "--ignore-cgroups",
		"run", "--bundle", bundle, "replayprobe")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = exec.Command(runsc, "--root="+state, "delete", "-force", "replayprobe").Run()
		_ = unix.Unmount(filepath.Join(state, "null-netns"), unix.MNT_DETACH)
	})
	stop := time.AfterFunc(2*time.Minute, func() { _ = cmd.Process.Kill() })
	defer stop.Stop()

	var results []replayProbeResult
	var hostEvents []inotifyEvent
	var output strings.Builder
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "probe-ready":
			writeTestFile(t, filepath.Join(ws, "hostdir", "host.txt"), "from the host", 0o644)
		case line == "probe-write":
			writeTestFile(t, filepath.Join(ws, "hostdir", "guest.txt"), "from the host", 0o644)
		case strings.HasPrefix(line, "probe-host "):
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "probe-host ")), &hostEvents); err != nil {
				t.Fatalf("bad line %q: %v", line, err)
			}
		case strings.HasPrefix(line, "probe-result "):
			var r replayProbeResult
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "probe-result ")), &r); err != nil {
				t.Fatalf("bad line %q: %v", line, err)
			}
			results = append(results, r)
		default:
			output.WriteString(line + "\n")
		}
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("runsc: %v\nguest output:\n%s\nrunsc stderr:\n%s", err, output.String(), stderr.String())
	}
	if len(results) == 0 {
		t.Fatalf("no results from the guest:\n%s", output.String())
	}
	checkReplayProbe(t, results)
	for _, r := range results {
		var all []string
		for _, e := range r.Events {
			all = append(all, e.Watch+" "+e.String())
		}
		t.Logf("%s: ack %+v, guest events %q", r.Name, r.Ack, all)
	}
	// gVisor gives no events in the guest for a change from the host. This
	// is why the replay is necessary. The test only logs it.
	t.Logf("guest events of a host write: %v", hostEvents)
	checkReplaySame(t, before, replaySnapshot(t, []string{"hostdir"}, ws, ro))

	// The replay must not give a host event that tells of a change of
	// data or names, because the host watcher sends such an event to the
	// guest again. The host gets OPEN, ATTRIB and CLOSE events. gVisor can
	// close its host file later, for example when the sandbox stops, so a
	// host CLOSE_WRITE can come long after the replay.
	var hostSide []string
	for _, e := range hostWatch.read(t, 0) {
		hostSide = append(hostSide, e.Watch+" "+e.String())
		if e.Mask&(unix.IN_MODIFY|unix.IN_CREATE|unix.IN_DELETE|unix.IN_MOVED_FROM|unix.IN_MOVED_TO) != 0 {
			t.Errorf("the replay gave the host event %s %s", e.Watch, e)
		}
	}
	t.Logf("host events of the replay: %q", hostSide)
}

// guestReplayProbe is the guest side of TestGVisorReplayProbe. It writes
// its results to stdout.
func guestReplayProbe(t *testing.T) {
	w := newInotifyWatcher(t, map[string]string{"ws": "/ws", "hostdir": "/ws/hostdir"})
	fmt.Println("probe-ready")
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat("/ws/hostdir/host.txt"); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the guest does not see the host write")
		}
	}
	time.Sleep(300 * time.Millisecond)
	b, _ := json.Marshal(w.read(t, 100*time.Millisecond))
	fmt.Println("probe-host " + string(b))
	for _, r := range runReplayProbe(t, "/ws", "/ro") {
		b, _ := json.Marshal(r)
		fmt.Println("probe-result " + string(b))
	}

	// One change gives the events one time: the events of the guest kernel for
	// a write in the guest, and the events of the replay for a host write.
	r, err := openFSReplay("", []string{"/ws"}, newLogger(io.Discard))
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	startFSSeen(t, r, "hostdir")
	const file = "/ws/hostdir/guest.txt"
	events := func(want ...string) {
		t.Helper()
		if got := quietEvents(t, w); !slices.Equal(got, want) {
			t.Errorf("guest events %q, want %q", got, want)
		}
	}
	quietEvents(t, w)
	for _, kind := range []string{guestproto.FSCreate, guestproto.FSWrite} {
		writeTestFile(t, file, "from the guest: "+kind, 0o644)
		if got := quietEvents(t, w); !slices.Contains(got, "guest.txt:MODIFY") {
			t.Fatalf("the guest events of a guest write are %q", got)
		}
		r.replay([]guestproto.FSEvent{fsEv(kind, "hostdir/guest.txt")})
		events()
	}
	fmt.Println("probe-write")
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if b, _ := os.ReadFile(file); string(b) == "from the host" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the guest does not see the second host write")
		}
	}
	quietEvents(t, w)
	for _, want := range [][]string{replayFileEvents("guest.txt"), nil} {
		r.replay([]guestproto.FSEvent{fsEv(guestproto.FSWrite, "hostdir/guest.txt")})
		events(want...)
	}
}
