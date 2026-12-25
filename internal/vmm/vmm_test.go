//go:build linux

package vmm

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/opencontainers/runtime-spec/specs-go"
	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/userns"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
)

func testConfig(rootless bool) *vmmconf.Config {
	c := &vmmconf.Config{
		Version:    vmmconf.Version,
		SandboxID:  "0123456789ab",
		Hostname:   "claude-app",
		RuntimeDir: "/run/user/1000/sandpit/sb/0123456789ab",
		DataDir:    "/home/me/.local/share/sandpit/sandboxes/0123456789ab",
		LowerDirs:  []string{"/home/me/.local/share/sandpit/templates/rootfs/abc"},
		InitPath:   "/usr/lib/sandpit/sandpit-init",
		Runsc:      vmmconf.Runsc{Path: "/usr/bin/runsc", Platform: "systrap", ExtraFlags: []string{"--debug"}},
		Mounts: []backend.Mount{
			{Source: "/home/me/app", Destination: "/home/me/app"},
			{Source: "/home/me/ref", Destination: "/ref", ReadOnly: true},
		},
		Shadows:   []backend.Shadow{{GuestPath: "/home/me/app/node_modules", HostDir: "/home/me/.local/share/sandpit/sandboxes/0123456789ab/shadow/0"}},
		Resources: backend.Resources{CPUs: 2, MemoryBytes: 1 << 30},
		Env:       []string{"LANG=C.UTF-8"},
		AgentUID:  1000,
		AgentGID:  1000,
	}
	if rootless {
		c.Plan = userns.Plan{Rootless: true, HostUID: 1000, HostGID: 1000,
			SubUID: userns.Range{Start: 100000, Count: 65536}, SubGID: userns.Range{Start: 100000, Count: 65536}}
	}
	return c
}

func TestBuildSpecRootless(t *testing.T) {
	c := testConfig(true)
	c.Docker = true
	s := buildSpec(c, "/proc/42/ns/net")
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s.Process.Args, []string{"/.sandpit/bin/sandpit-init", "-conns-fd=3"}) || s.Process.User.UID != 0 || s.Process.Cwd != "/" || s.Process.Terminal {
		t.Errorf("process %+v", s.Process)
	}
	if !slices.Contains(s.Process.Env, "LANG=C.UTF-8") || !slices.Contains(s.Process.Env, defaultPath) {
		t.Errorf("env %v", s.Process.Env)
	}
	if s.Root.Path != c.RuntimeDir+"/rootfs" || s.Root.Readonly {
		t.Errorf("root %+v", s.Root)
	}
	if s.Hostname != "claude-app" {
		t.Errorf("hostname %q", s.Hostname)
	}
	var types []specs.LinuxNamespaceType
	for _, ns := range s.Linux.Namespaces {
		types = append(types, ns.Type)
		if ns.Type == specs.NetworkNamespace && ns.Path != "/proc/42/ns/net" {
			t.Errorf("network namespace path %q", ns.Path)
		}
		if ns.Type != specs.NetworkNamespace && ns.Path != "" {
			t.Errorf("namespace %s has a path", ns.Type)
		}
	}
	for _, want := range []specs.LinuxNamespaceType{specs.PIDNamespace, specs.IPCNamespace, specs.UTSNamespace, specs.MountNamespace, specs.NetworkNamespace, specs.UserNamespace} {
		if !slices.Contains(types, want) {
			t.Errorf("no %s namespace", want)
		}
	}
	wantMap := []specs.LinuxIDMapping{{ContainerID: 0, HostID: 1, Size: 1000}, {ContainerID: 1000, HostID: 0, Size: 1}, {ContainerID: 1001, HostID: 1001, Size: 64536}}
	if !reflect.DeepEqual(s.Linux.UIDMappings, wantMap) || !reflect.DeepEqual(s.Linux.GIDMappings, wantMap) {
		t.Errorf("mappings %v %v", s.Linux.UIDMappings, s.Linux.GIDMappings)
	}
	if s.Linux.CgroupsPath != "" {
		t.Errorf("rootless spec has cgroups path %q", s.Linux.CgroupsPath)
	}
	r := s.Linux.Resources
	if *r.Memory.Limit != 1<<30 || *r.CPU.Quota != 200000 || *r.CPU.Period != 100000 || r.Pids.Limit == nil || *r.Pids.Limit != 4096 {
		t.Errorf("resources %+v", r)
	}

	// The mounts and their order.
	idx := map[string]int{}
	for i, m := range s.Mounts {
		idx[m.Destination] = i
	}
	files := c.DataDir + "/guest-files"
	checks := []struct {
		dst, src string
		ro       bool
	}{
		{"/.sandpit", files, true},
		{"/.sandpit/bin/sandpit-init", "/usr/lib/sandpit/sandpit-init", true},
		{"/etc/resolv.conf", files + "/resolv.conf", true},
		{"/etc/hosts", files + "/hosts", true},
		// The workspace has a shadow, so its source is the stage.
		{"/home/me/app", c.DataDir + "/stage/0", false},
		{"/ref", "/home/me/ref", true},
		{"/home/me/app/node_modules", c.DataDir + "/shadow/0", false},
		{"/var/lib/docker", c.DataDir + "/docker", false},
	}
	for _, ck := range checks {
		i, ok := idx[ck.dst]
		if !ok {
			t.Errorf("no mount at %s", ck.dst)
			continue
		}
		m := s.Mounts[i]
		opt := "rw"
		if ck.ro {
			opt = "ro"
		}
		if m.Source != ck.src || m.Type != "bind" || !reflect.DeepEqual(m.Options, []string{"rbind", opt}) {
			t.Errorf("mount %s = %+v", ck.dst, m)
		}
	}
	// The guest gets no folder of the runtime folder of the host. Its agent
	// gets the connections of the daemon from the helper.
	for _, m := range s.Mounts {
		if strings.HasPrefix(m.Source, c.RuntimeDir) {
			t.Errorf("the guest has a mount of the runtime folder: %+v", m)
		}
	}
	if idx["/.sandpit/bin/sandpit-init"] < idx["/.sandpit"] {
		t.Error("the init binary is mounted before /.sandpit")
	}
	if idx["/home/me/app/node_modules"] < idx["/home/me/app"] {
		t.Error("the shadow folder is mounted before the workspace")
	}
	for _, d := range []string{"/proc", "/dev", "/dev/pts", "/dev/shm", "/sys"} {
		if _, ok := idx[d]; !ok {
			t.Errorf("no %s mount", d)
		}
	}
	// The SSH agent socket folder is a small tmpfs of gVisor. The workspace
	// and the other mounts come after it and cannot cover it.
	if i, ok := idx[guestproto.SSHAgentSocketDir]; !ok {
		t.Errorf("no %s mount", guestproto.SSHAgentSocketDir)
	} else {
		m := s.Mounts[i]
		want := []string{"nosuid", "nodev", "noexec", "mode=700", "size=64k"}
		if m.Type != "tmpfs" || m.Source != "tmpfs" || !reflect.DeepEqual(m.Options, want) {
			t.Errorf("mount %s = %+v", guestproto.SSHAgentSocketDir, m)
		}
		if i < idx["/.sandpit"] || i > idx["/home/me/app"] {
			t.Errorf("the SSH agent folder is mounted at index %d, not between /.sandpit and the workspace", i)
		}
	}
	// The folder of the BROWSER shim is a small tmpfs of gVisor too.
	// Programs of the agent user must reach the socket and run the shim,
	// so its mode is 755.
	if i, ok := idx[guestproto.BrowserSocketDir]; !ok {
		t.Errorf("no %s mount", guestproto.BrowserSocketDir)
	} else {
		m := s.Mounts[i]
		want := []string{"nosuid", "nodev", "noexec", "mode=755", "size=64k"}
		if m.Type != "tmpfs" || m.Source != "tmpfs" || !reflect.DeepEqual(m.Options, want) {
			t.Errorf("mount %s = %+v", guestproto.BrowserSocketDir, m)
		}
		if i < idx["/.sandpit"] || i > idx["/home/me/app"] {
			t.Errorf("the BROWSER folder is mounted at index %d, not between /.sandpit and the workspace", i)
		}
	}
	// The kit folder is a tmpfs of gVisor that only guest root can open.
	if i, ok := idx[guestproto.KitDir]; !ok {
		t.Errorf("no %s mount", guestproto.KitDir)
	} else {
		m := s.Mounts[i]
		want := []string{"nosuid", "nodev", "mode=700", "size=64m"}
		if m.Type != "tmpfs" || m.Source != "tmpfs" || !reflect.DeepEqual(m.Options, want) {
			t.Errorf("mount %s = %+v", guestproto.KitDir, m)
		}
		if i < idx["/.sandpit"] || i > idx["/home/me/app"] {
			t.Errorf("the kit folder is mounted at index %d, not between /.sandpit and the workspace", i)
		}
	}
	if _, ok := idx[guestproto.ReviewDir]; ok {
		t.Errorf("a sandbox in direct mode has a mount at %s", guestproto.ReviewDir)
	}
	if !slices.Contains(s.Process.Capabilities.Bounding, "CAP_SYS_ADMIN") {
		t.Error("capabilities are missing")
	}
	// The spec must be valid JSON for runsc.
	if _, err := json.Marshal(s); err != nil {
		t.Fatal(err)
	}
}

func TestBuildSpecRoot(t *testing.T) {
	c := testConfig(false)
	c.Env = []string{"PATH=/opt/bin", "A=b"}
	c.Shadows = nil
	s := buildSpec(c, "/proc/7/ns/net")
	for _, ns := range s.Linux.Namespaces {
		if ns.Type == specs.UserNamespace {
			t.Error("root spec has a user namespace")
		}
	}
	if s.Linux.UIDMappings != nil || s.Linux.CgroupsPath != "/sandpit/0123456789ab" {
		t.Errorf("linux %+v", s.Linux)
	}
	if !reflect.DeepEqual(s.Process.Env, []string{"PATH=/opt/bin", "A=b"}) {
		t.Errorf("env %v", s.Process.Env)
	}
	for _, m := range s.Mounts {
		if m.Destination == "/var/lib/docker" {
			t.Error("Docker folder without Docker")
		}
	}
}

func TestRunscArgs(t *testing.T) {
	c := testConfig(true)
	c.Docker = true
	got := runscArgs(c)
	want := []string{
		"--root=" + c.RuntimeDir + "/runsc", "--platform=systrap", "--network=sandbox", "--host-uds=none",
		"--overlay2=none", "--allow-suid", "--ignore-cgroups", "--net-raw", "--allow-packet-socket-write",
		"--in-sandbox-cgroup=v2", "--debug",
		"run", "--pass-fd=3:3", "--bundle", c.RuntimeDir + "/bundle", "0123456789ab",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("args\n got %v\nwant %v", got, want)
	}
	c = testConfig(false)
	c.Runsc.ExtraFlags = nil
	got = runscArgs(c)
	if slices.Contains(got, "--ignore-cgroups") || slices.Contains(got, "--net-raw") ||
		slices.Contains(got, "--in-sandbox-cgroup=v2") {
		t.Fatalf("root args %v", got)
	}
	// Root with Docker: the guest gets cgroup v2, and runsc keeps the
	// cgroups of the host.
	c.Docker = true
	got = runscArgs(c)
	if !slices.Contains(got, "--in-sandbox-cgroup=v2") || slices.Contains(got, "--ignore-cgroups") {
		t.Fatalf("root args with Docker %v", got)
	}
	if i := slices.Index(got, "--in-sandbox-cgroup=v2"); i > slices.Index(got, "run") {
		t.Fatalf("the cgroup flag comes after run: %v", got)
	}
	c.Docker = false
	// Root with no usable cgroups: no cgroup and no limits.
	c.NoCgroups = true
	if got = runscArgs(c); !slices.Contains(got, "--ignore-cgroups") {
		t.Fatalf("root args with no cgroups %v", got)
	}
	if s := buildSpec(c, "/proc/7/ns/net"); s.Linux.CgroupsPath != "" {
		t.Fatalf("cgroups path with no cgroups %q", s.Linux.CgroupsPath)
	}
}

func TestConnectNoFollow(t *testing.T) {
	dir, err := os.MkdirTemp("", "conn-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte("ok"))
			c.Close()
		}
	}()
	fd, err := connectNoFollow(sock, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(fd), "conn")
	defer f.Close()
	c, err := net.FileConn(f)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	buf := make([]byte, 2)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "ok" {
		t.Fatalf("read %q, %v", buf, err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(sock, link); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{link, file, filepath.Join(dir, "none")} {
		if fd, err := connectNoFollow(p, time.Second); err == nil {
			unix.Close(fd)
			t.Errorf("connectNoFollow(%s) worked", p)
		}
	}
	ln.Close()
	if fd, err := connectNoFollow(sock, time.Second); err == nil {
		unix.Close(fd)
		t.Error("connectNoFollow to a closed listener worked")
	}
}

func TestParseRunscState(t *testing.T) {
	p, err := parseRunscState([]byte(`{"id":"x","goferPid":14725,"sandbox":{"id":"x","pid":14731,"pidIdentity":5}}`))
	if err != nil || p.Sandbox != 14731 || p.Gofer != 14725 {
		t.Fatalf("%+v %v", p, err)
	}
	p, err = parseRunscState([]byte(`{"goferPid":-4,"sandbox":null}`))
	if err != nil || p.Sandbox != 0 || p.Gofer != 0 {
		t.Fatalf("%+v %v", p, err)
	}
	if _, err := parseRunscState([]byte(`{`)); err == nil {
		t.Fatal("bad JSON accepted")
	}

	dir := t.TempDir()
	if _, err := readRunscState(dir, "0123456789ab"); err == nil {
		t.Fatal("no state file, no error")
	}
	if err := os.WriteFile(filepath.Join(dir, "0123456789ab_sandbox:0123456789ab.state"), []byte(`{"sandbox":{"pid":9}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "other_sandbox:other.state"), []byte(`{"sandbox":{"pid":1}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err = readRunscState(dir, "0123456789ab")
	if err != nil || p.Sandbox != 9 {
		t.Fatalf("%+v %v", p, err)
	}
	if err := clearDir(dir); err != nil {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 0 {
		t.Fatalf("clearDir left %v", ents)
	}
}

func FuzzParseRunscState(f *testing.F) {
	f.Add([]byte(`{"goferPid":1,"sandbox":{"pid":2}}`))
	f.Add([]byte(`null`))
	f.Fuzz(func(t *testing.T, data []byte) {
		p, err := parseRunscState(data)
		if err == nil && (p.Sandbox < 0 || p.Gofer < 0) {
			t.Fatalf("negative PID %+v", p)
		}
	})
}

func TestParseStatPPID(t *testing.T) {
	tests := []struct {
		in   string
		want int
		ok   bool
	}{
		{"1234 (runsc-sandbox) S 1200 1234 1234 0 -1", 1200, true},
		{"7 (a b) c) R 3 7", 3, true},
		{"7 (x)", 0, false},
		{"garbage", 0, false},
		{"7 (x) S notanumber", 0, false},
	}
	for _, tt := range tests {
		got, err := parseStatPPID(tt.in)
		if (err == nil) != tt.ok || got != tt.want {
			t.Errorf("parseStatPPID(%q) = %d, %v", tt.in, got, err)
		}
	}
}

func FuzzParseStatPPID(f *testing.F) {
	f.Add("1 (init) S 0 1 1")
	f.Fuzz(func(t *testing.T, s string) { _, _ = parseStatPPID(s) })
}

func TestCappedLog(t *testing.T) {
	p := filepath.Join(t.TempDir(), "vmm.log")
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	c := newCappedLog(f, 1000)
	for range 30 {
		if n, err := c.Write([]byte(strings.Repeat("x", 99) + "\n")); n != 100 || err != nil {
			t.Fatalf("write = %d, %v", n, err)
		}
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() > 1000 {
		t.Fatalf("log has %d bytes, limit 1000", fi.Size())
	}
	data, _ := os.ReadFile(p)
	if !strings.Contains(string(data), "size limit") {
		t.Fatalf("no truncation note in %q", data)
	}
	// A write larger than the limit keeps only its end.
	if n, _ := c.Write([]byte(strings.Repeat("y", 5000))); n != 5000 {
		t.Fatalf("n = %d", n)
	}
	if fi, _ := os.Stat(p); fi.Size() > 1000 {
		t.Fatalf("log has %d bytes after a large write", fi.Size())
	}
}

func TestCheckAbs(t *testing.T) {
	for p, ok := range map[string]bool{"/a/b": true, "/": false, "a": false, "/a/../b": false, "": false} {
		if (checkAbs(p) == nil) != ok {
			t.Errorf("checkAbs(%q)", p)
		}
	}
}

func TestStageEnv(t *testing.T) {
	got := withoutStageEnv([]string{"A=1", EnvSync + "=1", EnvStage + "=2", "B=2"})
	if !reflect.DeepEqual(got, []string{"A=1", "B=2"}) {
		t.Fatalf("%v", got)
	}
}

func TestMainUsage(t *testing.T) {
	if Main(nil) != 2 || Main([]string{"bogus"}) != 2 || Main([]string{"gvisor"}) != 2 || Main([]string{"rm"}) != 2 {
		t.Fatal("bad usage did not give exit code 2")
	}
	if Main([]string{"du"}) != 2 || Main([]string{"du", "--", "/a", "/b"}) != 2 {
		t.Fatal("bad du usage did not give exit code 2")
	}
}

// TestDiskUsageCommand runs "du" in this process. With no sync variable,
// it does not wait for a user namespace.
func TestDiskUsageCommand(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a"), make([]byte, 1<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	code := Main([]string{"du", "--", dir})
	os.Stdout = old
	w.Close()
	out, _ := io.ReadAll(r)
	r.Close()
	if code != 0 {
		t.Fatalf("du gave exit code %d", code)
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil || n < 1<<20 || n > 2<<20 {
		t.Errorf("du printed %q, want about 1 MiB", out)
	}
	if Main([]string{"du", "--", "relative"}) != 1 {
		t.Error("du of a relative path did not fail")
	}
}

// reviewConfig is testConfig in review mode: the workspace is the lower
// layer of the review overlay, not a mount.
func reviewConfig(rootless bool) *vmmconf.Config {
	c := testConfig(rootless)
	c.Mounts = c.Mounts[1:]
	c.Review = &vmmconf.Review{Lower: "/home/me/app", Target: "/home/me/app"}
	return c
}

func TestBuildSpecReview(t *testing.T) {
	for _, rootless := range []bool{false, true} {
		c := reviewConfig(rootless)
		if err := c.Validate(); err != nil {
			t.Fatal(err)
		}
		s := buildSpec(c, "/proc/42/ns/net")
		idx := map[string]int{}
		for i, m := range s.Mounts {
			if _, ok := idx[m.Destination]; ok {
				t.Errorf("rootless %v: two mounts at %s", rootless, m.Destination)
			}
			idx[m.Destination] = i
			if m.Source == "/home/me/app" {
				t.Errorf("rootless %v: the host workspace is bound into the guest: %+v", rootless, m)
			}
		}
		want := map[string]specs.Mount{
			guestproto.ReviewDir: {Destination: guestproto.ReviewDir, Type: "tmpfs", Source: "tmpfs",
				Options: []string{"nosuid", "nodev", "noexec", "mode=700", "size=64k"}},
			guestproto.ReviewUpperDir: {Destination: guestproto.ReviewUpperDir, Type: "bind",
				Source: c.DataDir + "/review/upper", Options: []string{"rbind", "ro"}},
			"/home/me/app": {Destination: "/home/me/app", Type: "bind",
				Source: c.RuntimeDir + "/review", Options: []string{"rbind", "rw", "dcache=0"}},
		}
		for dst, w := range want {
			i, ok := idx[dst]
			if !ok {
				t.Errorf("rootless %v: no mount at %s", rootless, dst)
				continue
			}
			if !reflect.DeepEqual(s.Mounts[i], w) {
				t.Errorf("rootless %v: mount %s = %+v, want %+v", rootless, dst, s.Mounts[i], w)
			}
		}
		// The order: the review folder, the view of the upper layer and
		// the merged view come after the system mounts and before the
		// extra mounts, and the shadow folders cover the merged view.
		order := []string{"/.sandpit", guestproto.BrowserSocketDir, guestproto.KitDir, guestproto.ReviewDir, guestproto.ReviewUpperDir,
			"/home/me/app", "/ref", "/home/me/app/node_modules"}
		for i := 1; i < len(order); i++ {
			if idx[order[i-1]] >= idx[order[i]] {
				t.Errorf("rootless %v: the mount at %s comes after %s", rootless, order[i-1], order[i])
			}
		}
		if _, err := json.Marshal(s); err != nil {
			t.Fatal(err)
		}
	}
	// A spec in direct mode has no review mounts.
	s := buildSpec(testConfig(false), "/proc/42/ns/net")
	for _, m := range s.Mounts {
		if strings.HasPrefix(m.Destination, guestproto.ReviewDir) {
			t.Errorf("a direct sandbox has the mount %+v", m)
		}
	}
}

// runHere runs sandpit-vmm with the arguments in this process, with stdin
// as its standard input, and returns the exit code and the standard
// output.
func runHere(t *testing.T, stdin string, args ...string) (int, []byte) {
	t.Helper()
	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _ = io.WriteString(inW, stdin)
		inW.Close()
	}()
	got := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(outR)
		outR.Close()
		got <- b
	}()
	oldIn, oldOut := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = inR, outW
	code := Main(args)
	os.Stdin, os.Stdout = oldIn, oldOut
	outW.Close()
	inR.Close()
	return code, <-got
}

// readBatches reads the review batches in data up to the last one. Nothing
// can come after the last batch.
func readBatches(t *testing.T, data []byte) []guestproto.ReviewEntry {
	t.Helper()
	r := bytes.NewReader(data)
	var list []guestproto.ReviewEntry
	for {
		b, err := guestproto.ReadReviewBatch(r)
		if err != nil {
			t.Fatal(err)
		}
		list = append(list, b.Entries...)
		if b.Done {
			break
		}
	}
	if r.Len() != 0 {
		t.Errorf("%d bytes after the last batch", r.Len())
	}
	return list
}

// TestReviewCommands runs "review-list" and "review-get" in this process.
// With no sync variable, they do not wait for a user namespace.
func TestReviewCommands(t *testing.T) {
	upper := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("secret data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(upper, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(upper, "d", "f"), []byte("data"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(upper, "out")); err != nil {
		t.Fatal(err)
	}
	userXattr := unix.Setxattr(filepath.Join(upper, "d"), "user.overlay.opaque", []byte("y"), 0) == nil
	plan := `{"rootless":false}`

	code, out := runHere(t, "", "review-list", "--src="+upper, "--plan="+plan)
	if code != 0 {
		t.Fatalf("review-list gave exit code %d", code)
	}
	list := readBatches(t, out)
	var paths []string
	for _, e := range list {
		paths = append(paths, e.Path)
	}
	if !reflect.DeepEqual(paths, []string{"d", "d/f", "out"}) {
		t.Fatalf("the list %q", paths)
	}
	if list[0].Opaque != userXattr || list[1].Size != 4 || list[1].SHA256 == "" || list[2].Link != outside {
		t.Errorf("the entries %+v", list)
	}

	// A scan has no SHA-256.
	code, out = runHere(t, "", "review-list", "--src="+upper, "--plan="+plan, "--no-hash")
	if code != 0 {
		t.Fatalf("review-list --no-hash gave exit code %d", code)
	}
	if scan := readBatches(t, out); len(scan) != 3 || scan[1].Path != "d/f" || scan[1].Size != 4 || scan[1].SHA256 != "" {
		t.Errorf("the scan %+v", scan)
	}

	code, out = runHere(t, `["d/f","out","d"]`, "review-get", "--src="+upper, "--plan="+plan)
	if code != 0 {
		t.Fatalf("review-get gave exit code %d", code)
	}
	tr := tar.NewReader(bytes.NewReader(out))
	var names []string
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		data, _ := io.ReadAll(tr)
		names = append(names, hdr.Name)
		if hdr.Name == "d/f" && string(data) != "data" || hdr.Name == "out" && hdr.Linkname != outside {
			t.Errorf("the entry %s: %+v %q", hdr.Name, hdr, data)
		}
	}
	if !reflect.DeepEqual(names, []string{"d/f", "out", "d/"}) {
		t.Errorf("the tar entries %q", names)
	}
	if bytes.Contains(out, []byte("secret data")) {
		t.Error("the tar stream has data from outside the upper layer")
	}

	// A link in the upper layer is never followed.
	if code, out := runHere(t, `["out/secret"]`, "review-get", "--src="+upper, "--plan="+plan); code != 1 || bytes.Contains(out, []byte("secret data")) {
		t.Errorf("review-get of a path through a link: exit %d, %q", code, out)
	}
	// Too many paths, and bad path lists.
	many, _ := json.Marshal(slices.Repeat([]string{"d/f"}, guestproto.MaxReviewGetPaths+1))
	for _, in := range []string{string(many), `["d/f"`, `["../x"]`, `{}`, ""} {
		if code, out := runHere(t, in, "review-get", "--src="+upper, "--plan="+plan); code != 1 || len(out) != 0 {
			t.Errorf("review-get of %.40q: exit %d, %d bytes", in, code, len(out))
		}
	}
	// The source must be an absolute path of a real folder.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(upper, link); err != nil {
		t.Fatal(err)
	}
	for _, src := range []string{"relative", "/", link, filepath.Join(upper, "d", "f")} {
		if code, _ := runHere(t, "[]", "review-list", "--src="+src, "--plan="+plan); code != 1 {
			t.Errorf("review-list of %s: exit %d", src, code)
		}
		if code, _ := runHere(t, "[]", "review-get", "--src="+src, "--plan="+plan); code != 1 {
			t.Errorf("review-get of %s: exit %d", src, code)
		}
	}
	if code, _ := runHere(t, "", "review-list", "--src="+upper, "--plan=x"); code != 1 {
		t.Errorf("review-list with a bad plan: exit %d", code)
	}
	for _, args := range [][]string{
		{"review-list"}, {"review-list", "--src=" + upper}, {"review-list", "--src=" + upper, "--plan=" + plan, "extra"},
		{"review-get"}, {"review-get", "--plan=" + plan}, {"review-get", "--bogus"},
	} {
		if code, _ := runHere(t, "", args...); code != 2 {
			t.Errorf("%q: exit %d, want 2", args, code)
		}
	}
}

func TestReadReviewGetPaths(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want []string
		err  string
	}{
		{`[]`, []string{}, ""},
		{" [ \"a\" , \"b/c\" ]\n\t", []string{"a", "b/c"}, ""},
		{`["a\nb","ü","<&>"]`, []string{"a\nb", "ü", "<&>"}, ""},
		{``, nil, "JSON array"},
		{`null`, nil, "JSON array"},
		{`{}`, nil, "JSON array"},
		{`"a"`, nil, "JSON array"},
		{`["a"`, nil, "JSON array"},
		{`["a",]`, nil, "JSON array"},
		{`["a"] []`, nil, "JSON array"},
		{`["a"] x`, nil, "JSON array"},
		{`[1]`, nil, "JSON array"},
		{`[null]`, nil, "JSON array"},
		{`[["a"]]`, nil, "JSON array"},
		{`[""]`, nil, "empty"},
		{`["/a"]`, nil, "relative"},
		{`["a/../b"]`, nil, `"."`},
		{`["a\u0000b"]`, nil, "NUL"},
		{`["a\\b"]`, nil, "backslash"},
	} {
		got, err := readReviewGetPaths(strings.NewReader(tc.in))
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%q: %v, want an error with %q", tc.in, err, tc.err)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
	// The limits: the number of paths and the size of the input.
	list, _ := json.Marshal(slices.Repeat([]string{"a"}, guestproto.MaxReviewGetPaths))
	if got, err := readReviewGetPaths(bytes.NewReader(list)); err != nil || len(got) != guestproto.MaxReviewGetPaths {
		t.Errorf("%d paths: %d, %v", guestproto.MaxReviewGetPaths, len(got), err)
	}
	list, _ = json.Marshal(slices.Repeat([]string{"a"}, guestproto.MaxReviewGetPaths+1))
	if _, err := readReviewGetPaths(bytes.NewReader(list)); err == nil || !strings.Contains(err.Error(), "more than 4096 paths") {
		t.Errorf("%d paths: %v", guestproto.MaxReviewGetPaths+1, err)
	}
	// The largest list that the driver can send: MaxReviewGetPaths paths
	// of MaxReviewPath bytes, made of control characters, which JSON
	// escapes with 6 bytes each.
	name := strings.Repeat("\x01", 240)
	long := strings.Repeat(name+"/", 16) + name
	if len(long) != guestproto.MaxReviewPath {
		t.Fatalf("the long path has %d bytes", len(long))
	}
	item, _ := json.Marshal(long)
	item = append(item, ',')
	parts := []io.Reader{strings.NewReader("[")}
	for range guestproto.MaxReviewGetPaths - 1 {
		parts = append(parts, bytes.NewReader(item))
	}
	parts = append(parts, bytes.NewReader(item[:len(item)-1]), strings.NewReader("]\n"))
	if got, err := readReviewGetPaths(io.MultiReader(parts...)); err != nil || len(got) != guestproto.MaxReviewGetPaths || got[0] != long {
		t.Errorf("the largest path list: %d paths, %v", len(got), err)
	}
	// An input over the limit.
	in := io.MultiReader(strings.NewReader("[]"), io.LimitReader(spaceReader{}, maxReviewGetInput))
	if _, err := readReviewGetPaths(in); err == nil || !strings.Contains(err.Error(), "bytes") {
		t.Errorf("an input over the limit: %v", err)
	}
}

// spaceReader reads an endless stream of spaces.
type spaceReader struct{}

func (spaceReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = ' '
	}
	return len(p), nil
}

// FuzzReviewGetPaths checks the path list parser of "sandpit-vmm
// review-get": it never gives more than guestproto.MaxReviewGetPaths
// paths, and each path passes guestproto.CleanReviewPath. A list that it
// accepts gives the same paths again after a round trip.
func FuzzReviewGetPaths(f *testing.F) {
	for _, s := range []string{`[]`, `["a","b/c"]`, `["a\nb"]`, `["../x"]`, `["a"`, `null`, `[1]`, `["a"] x`, ` [ "ü" ] `, `["a\u0000"]`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		paths, err := readReviewGetPaths(bytes.NewReader(b))
		if err != nil {
			if paths != nil {
				t.Fatal("an error with paths")
			}
			return
		}
		if len(paths) > guestproto.MaxReviewGetPaths {
			t.Fatalf("%d paths", len(paths))
		}
		for _, p := range paths {
			if _, err := guestproto.CleanReviewPath(p); err != nil {
				t.Fatalf("the path %q: %v", p, err)
			}
		}
		again, err := json.Marshal(paths)
		if err != nil {
			t.Fatal(err)
		}
		got, err := readReviewGetPaths(bytes.NewReader(again))
		if err != nil || !reflect.DeepEqual(got, paths) {
			t.Fatalf("round trip: %q, %v; want %q", got, err, paths)
		}
	})
}

func init() { jailChildren["review-mount"] = reviewMountChild }

// reviewMountChild runs mountReview of a helper in a new mount namespace
// (and a user namespace with no root), changes the merged view, and
// reports the results as JSON.
func reviewMountChild() int {
	res := map[string]string{}
	put := func(name string, err error) {
		if err == nil {
			res[name] = "ok"
		} else {
			res[name] = err.Error()
		}
	}
	base := os.Getenv("SANDPIT_REVIEW_BASE")
	c := testConfig(false)
	c.Plan = userns.Plan{}
	c.RuntimeDir, c.DataDir = filepath.Join(base, "run"), filepath.Join(base, "data")
	c.Mounts, c.Shadows = nil, nil
	c.Review = &vmmconf.Review{Lower: filepath.Join(base, "ws"), Target: "/work"}
	root, err := os.OpenRoot(c.RuntimeDir)
	if err != nil {
		fmt.Println(err)
		return 1
	}
	defer root.Close()
	h := &helper{cfg: c, root: root, log: slog.New(slog.DiscardHandler)}
	if err := makeMountsPrivate(); err != nil {
		fmt.Println(err)
		return 1
	}
	put("prepare", h.prepareDirs())
	put("mount", h.mountReview())
	merged := c.Path(vmmconf.ReviewDir)
	upper := c.DataPath("review/upper")
	put("write", os.WriteFile(filepath.Join(merged, "new.txt"), []byte("new"), 0o644))
	put("remove", os.Remove(filepath.Join(merged, "del.txt")))
	put("rmdir", os.RemoveAll(filepath.Join(merged, "dir")))
	put("mkdir", os.Mkdir(filepath.Join(merged, "dir"), 0o755))
	b, err := os.ReadFile(filepath.Join(merged, "keep.txt"))
	res["keep"] = string(b)
	put("read_keep", err)
	_, err = os.Lstat(filepath.Join(merged, "pruned.txt"))
	put("pruned_merged", err)
	b, _ = os.ReadFile(filepath.Join(merged, "stale.txt"))
	res["stale"] = string(b)
	var st unix.Stat_t
	if err := unix.Lstat(filepath.Join(upper, "del.txt"), &st); err == nil {
		res["whiteout"] = fmt.Sprintf("%o %d", st.Mode&unix.S_IFMT, st.Rdev)
	}
	buf := make([]byte, 8)
	if n, err := unix.Lgetxattr(filepath.Join(upper, "dir"), "user.overlay.opaque", buf); err == nil {
		res["opaque"] = string(buf[:n])
	}
	if err := unix.Lstat(upper, &st); err == nil {
		res["upper_mode"] = fmt.Sprintf("%o", st.Mode&0o7777)
	}
	var mi unix.Statfs_t
	if err := unix.Statfs(merged, &mi); err == nil {
		res["overlay"] = strconv.FormatBool(mi.Type == unix.OVERLAYFS_SUPER_MAGIC)
	}
	data, _ := json.Marshal(res)
	fmt.Println(string(data))
	return 0
}

// TestMountReview runs mountReview in a child process with a new mount
// namespace, and with a user namespace when the test has no root. The
// merged view gets the changes, the workspace does not change, and the
// prune list removes the entries that are still the same.
func TestMountReview(t *testing.T) {
	base := t.TempDir()
	// The cleanup of TempDir runs after this one.
	t.Cleanup(func() { makeRemovable(filepath.Join(base, "data")) })
	ws := filepath.Join(base, "ws")
	files := filepath.Join(base, "data", vmmconf.GuestFilesDir)
	upper := filepath.Join(base, "data", "review", "upper")
	for _, d := range []string{ws + "/dir", filepath.Join(base, "run"), files, upper} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(ws, 0o750); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"ws/keep.txt": "keep", "ws/del.txt": "del", "ws/dir/a.txt": "a",
		"data/review/upper/pruned.txt": "p", "data/review/upper/stale.txt": "s"} {
		if err := os.WriteFile(filepath.Join(base, name), []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The upper folder of an earlier start has entries, so mountReview
	// keeps its mode; a new upper folder gets the mode of the workspace.
	if err := os.Chmod(upper, 0o711); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("p"))
	prune, err := guestproto.MarshalReviewPrune([]guestproto.ReviewPrune{
		{Path: "pruned.txt", Type: guestproto.ReviewFile, SHA256: hex.EncodeToString(sum[:])},
		{Path: "stale.txt", Type: guestproto.ReviewFile, SHA256: hex.EncodeToString(sum[:])},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(files, guestproto.ReviewPruneName), prune, 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadDir(ws)
	if err != nil {
		t.Fatal(err)
	}

	res := runReviewMountChild(t, base)
	want := map[string]string{
		"prepare": "ok", "mount": "ok", "write": "ok", "remove": "ok", "rmdir": "ok", "mkdir": "ok",
		"keep": "keep", "read_keep": "ok", "stale": "s", "whiteout": "20000 0", "opaque": "y",
		"upper_mode": "711", "overlay": "true",
	}
	for k, v := range want {
		if res[k] != v {
			t.Errorf("%s = %q, want %q", k, res[k], v)
		}
	}
	if !strings.Contains(res["pruned_merged"], "no such file") {
		t.Errorf("the pruned file in the merged view: %q", res["pruned_merged"])
	}
	after, err := os.ReadDir(ws)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Errorf("the workspace changed: %v, then %v", before, after)
	}
	if b, err := os.ReadFile(filepath.Join(ws, "del.txt")); err != nil || string(b) != "del" {
		t.Errorf("the workspace file: %q, %v", b, err)
	}
	if _, err := os.Lstat(filepath.Join(ws, "new.txt")); err == nil {
		t.Error("the merged view wrote to the workspace")
	}
	if b, err := os.ReadFile(filepath.Join(upper, "new.txt")); err != nil || string(b) != "new" {
		t.Errorf("the upper layer: %q, %v", b, err)
	}
	if fi, err := os.Lstat(filepath.Join(base, "run", vmmconf.ReviewDir)); err != nil || !fi.IsDir() {
		t.Errorf("the mount point: %v", err)
	}
	// The list of the start has the entries after the prune and before the
	// changes in the merged view.
	boot, err := os.ReadFile(filepath.Join(base, "data", "review", guestproto.ReviewBootName))
	if err != nil {
		t.Fatal(err)
	}
	if list := readBatches(t, boot); len(list) != 1 || list[0].Path != "stale.txt" {
		t.Errorf("the list of the start: %+v", list)
	}

	// A new upper folder gets the mode of the workspace. With no prune
	// list, nothing is pruned.
	makeRemovable(filepath.Join(base, "data", "review"))
	if err := os.RemoveAll(filepath.Join(base, "data", "review")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(files, guestproto.ReviewPruneName)); err != nil {
		t.Fatal(err)
	}
	res = runReviewMountChild(t, base)
	if res["mount"] != "ok" || res["upper_mode"] != "750" || res["keep"] != "keep" {
		t.Errorf("a new upper folder: %v", res)
	}
}

// makeRemovable gives the owner access to each folder under dir, so that
// os.RemoveAll works without root: overlayfs makes the folder work/work
// with mode 0. WalkDir calls the function for a folder before it reads the
// folder.
func makeRemovable(dir string) {
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700)
		}
		return nil
	})
}

// runReviewMountChild runs reviewMountChild in new namespaces and returns
// its results. It skips the test when the child cannot run.
func runReviewMountChild(t *testing.T, base string) map[string]string {
	t.Helper()
	return runReviewChild(t, base, "review-mount")
}

// runReviewChild runs the child mode child in new namespaces with the test
// folder base, and returns its results. It skips the test when the child
// cannot run.
func runReviewChild(t *testing.T, base, child string) map[string]string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe)
	cmd.Env = append(os.Environ(), "SANDPIT_JAIL_CHILD="+child, "SANDPIT_REVIEW_BASE="+base)
	cmd.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWNS}
	if os.Geteuid() != 0 {
		cmd.SysProcAttr.Cloneflags |= syscall.CLONE_NEWUSER
		cmd.SysProcAttr.UidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}}
		cmd.SysProcAttr.GidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}}
	}
	out, err := cmd.Output()
	if err != nil {
		t.Skipf("the child cannot run in new namespaces: %v: %s", err, out)
	}
	var res map[string]string
	if err := json.Unmarshal(out, &res); err != nil {
		t.Fatalf("the child: %q", out)
	}
	if res["mount"] != "ok" && os.Geteuid() != 0 {
		t.Skipf("no overlay in a user namespace: %s", res["mount"])
	}
	return res
}
