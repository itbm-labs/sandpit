//go:build linux

package vmm

import (
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/opencontainers/runtime-spec/specs-go"
	"golang.org/x/sys/unix"

	"github.com/itbm/sandpit/internal/backend"
	"github.com/itbm/sandpit/internal/guestproto"
	"github.com/itbm/sandpit/internal/userns"
	"github.com/itbm/sandpit/internal/vmm/vmmconf"
)

func testConfig(rootless bool) *vmmconf.Config {
	c := &vmmconf.Config{
		Version:    vmmconf.Version,
		SandboxID:  "0123456789ab",
		Hostname:   "claude-app",
		RuntimeDir: "/run/user/1000/sandpit/sb/0123456789ab",
		DataDir:    "/home/me/.local/share/sandpit/sandboxes/0123456789ab",
		LowerDir:   "/home/me/.local/share/sandpit/templates/rootfs/abc",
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
	if !reflect.DeepEqual(s.Process.Args, []string{"/.sandpit/bin/sandpit-init"}) || s.Process.User.UID != 0 || s.Process.Cwd != "/" || s.Process.Terminal {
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
		{"/run/sandpit", c.RuntimeDir + "/guest", false},
		{"/etc/resolv.conf", files + "/resolv.conf", true},
		{"/etc/hosts", files + "/hosts", true},
		{"/home/me/app", "/home/me/app", false},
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
	// The SSH agent socket folder is a small tmpfs of gVisor, so that the
	// socket is never a socket file on the host. The workspace and the
	// other mounts come after it and cannot cover it.
	if i, ok := idx[guestproto.SSHAgentSocketDir]; !ok {
		t.Errorf("no %s mount", guestproto.SSHAgentSocketDir)
	} else {
		m := s.Mounts[i]
		want := []string{"nosuid", "nodev", "noexec", "mode=700", "size=64k"}
		if m.Type != "tmpfs" || m.Source != "tmpfs" || !reflect.DeepEqual(m.Options, want) {
			t.Errorf("mount %s = %+v", guestproto.SSHAgentSocketDir, m)
		}
		if i < idx["/run/sandpit"] || i > idx["/home/me/app"] {
			t.Errorf("the SSH agent folder is mounted at index %d, not between /run/sandpit and the workspace", i)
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
		if i < idx["/run/sandpit"] || i > idx["/home/me/app"] {
			t.Errorf("the BROWSER folder is mounted at index %d, not between /run/sandpit and the workspace", i)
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
		"--root=" + c.RuntimeDir + "/runsc", "--platform=systrap", "--network=sandbox", "--host-uds=create",
		"--overlay2=none", "--allow-suid", "--ignore-cgroups", "--net-raw", "--allow-packet-socket-write",
		"--in-sandbox-cgroup=v2", "--debug",
		"run", "--bundle", c.RuntimeDir + "/bundle", "0123456789ab",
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
