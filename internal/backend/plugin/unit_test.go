package plugin

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/pkg/driverplugin"
)

// isClean tells if s has no rune that cleanText replaces.
func isClean(s string) bool {
	return utf8.ValidString(s) && strings.IndexFunc(s, unsafeRune) < 0
}

func TestCleanText(t *testing.T) {
	for _, c := range []struct {
		in    string
		limit int
		want  string
	}{
		{"plain text", 100, "plain text"},
		{"a\x1b[31mb\nc\td", 100, "a [31mb c d"},
		{"bidi\u202eevil x", 100, "bidi evil x"},
		{"bad \xff byte", 100, "bad   byte"},
		{"abcdefghij", 8, "abcde..."},
		{"ééééé", 7, "éé..."},
		{"  spaces  ", 100, "spaces"},
		{"", 10, ""},
	} {
		got := cleanText(c.in, c.limit)
		if got != c.want {
			t.Errorf("cleanText(%q, %d) = %q, want %q", c.in, c.limit, got, c.want)
		}
		if len(got) > c.limit || !isClean(got) {
			t.Errorf("cleanText(%q, %d) = %q is not clean or too long", c.in, c.limit, got)
		}
	}
}

func TestCleanLog(t *testing.T) {
	got := string(cleanLog([]byte("line\x1b[2J one\n\tline two\xff\r\n")))
	if want := "line [2J one\n\tline two  \n"; got != want {
		t.Fatalf("cleanLog = %q, want %q", got, want)
	}
}

func TestCheckPlugin(t *testing.T) {
	good := config.DriverPlugin{Name: "fake-1", Path: "/usr/bin/fake", SHA256: strings.Repeat("ab", 32), Args: []string{"-x"}}
	if err := checkPlugin(good); err != nil {
		t.Fatalf("checkPlugin(good) = %v", err)
	}
	for name, mod := range map[string]func(p *config.DriverPlugin){
		"empty name":    func(p *config.DriverPlugin) { p.Name = "" },
		"upper name":    func(p *config.DriverPlugin) { p.Name = "Fake" },
		"dot name":      func(p *config.DriverPlugin) { p.Name = "fa.ke" },
		"digit first":   func(p *config.DriverPlugin) { p.Name = "1fake" },
		"long name":     func(p *config.DriverPlugin) { p.Name = "a" + strings.Repeat("b", 32) },
		"relative path": func(p *config.DriverPlugin) { p.Path = "bin/fake" },
		"control path":  func(p *config.DriverPlugin) { p.Path = "/usr/bin/fa\nke" },
		"short sha":     func(p *config.DriverPlugin) { p.SHA256 = "abcd" },
		"bad sha":       func(p *config.DriverPlugin) { p.SHA256 = strings.Repeat("zz", 32) },
		"many args":     func(p *config.DriverPlugin) { p.Args = make([]string, config.MaxPluginArgs+1) },
		"long arg":      func(p *config.DriverPlugin) { p.Args = []string{strings.Repeat("s", maxArg+1)} },
		"nul arg":       func(p *config.DriverPlugin) { p.Args = []string{"secret\x00value"} },
	} {
		p := good
		mod(&p)
		err := checkPlugin(p)
		if err == nil {
			t.Errorf("%s: checkPlugin accepted %+v", name, p)
			continue
		}
		if strings.Contains(err.Error(), "secret") {
			t.Errorf("%s: the error holds an argument: %v", name, err)
		}
	}
}

func TestCheckEnv(t *testing.T) {
	if err := checkEnv([]string{"FOO=bar", "lower_1=x", "EMPTY="}); err != nil {
		t.Fatalf("checkEnv(good) = %v", err)
	}
	for _, env := range [][]string{
		{"NOEQUALS"},
		{"=value"},
		{"1BAD=x"},
		{"BAD-NAME=x"},
		{"PLUGIN_UNIX_SOCKET_DIR=/tmp"},
		{"plugin_min_port=1"},
		{driverplugin.MagicCookieKey + "=x"},
		{"NUL=se\x00cret"},
		{"LONG=" + strings.Repeat("v", maxEnvItem)},
		make([]string, maxEnv+1),
	} {
		err := checkEnv(env)
		if err == nil {
			t.Errorf("checkEnv(%.40q) accepted", env)
			continue
		}
		if strings.Contains(err.Error(), "cret") || strings.Contains(err.Error(), "vvvv") {
			t.Errorf("the error holds a value: %v", err)
		}
	}
}

func TestPluginEnv(t *testing.T) {
	t.Setenv("PLG_TEST_SECRET", "hidden")
	env := pluginEnv([]string{"FOO=1", "PATH=/opt/bin"}, "/sock/dir")
	joined := strings.Join(env, "\n")
	if strings.Contains(joined, "hidden") {
		t.Fatalf("the plug-in environment holds a variable of the daemon: %q", env)
	}
	if !strings.Contains(joined, "FOO=1") || !strings.Contains(joined, "PATH=/opt/bin") {
		t.Fatalf("the plug-in environment does not have the extra items: %q", env)
	}
	if strings.Count(joined, "PATH=") != 1 {
		t.Fatalf("the extra PATH did not replace the base PATH: %q", env)
	}
	if socketDirEnv && !strings.Contains(joined, "PLUGIN_UNIX_SOCKET_DIR=/sock/dir") {
		t.Fatalf("the plug-in environment has no socket folder: %q", env)
	}
}

func TestCheckEndpoint(t *testing.T) {
	dir := "/run/sb/0123456789ab"
	for _, c := range []struct {
		p  string
		ok bool
	}{
		{dir + "/helper.sock", true},
		{dir + "/guest/agent.sock", true},
		{dir, false},
		{dir + "/", false},
		{dir + "/../0123456789ac/helper.sock", false},
		{"/run/sb/0123456789abc/helper.sock", false},
		{"/run/sb/helper.sock", false},
		{"helper.sock", false},
		{dir + "/a//b", false},
		{dir + "/./b", false},
		{dir + "/he\nlper", false},
		{dir + "/he\u202elper", false},
		{dir + "/" + strings.Repeat("a", driverplugin.MaxPath), false},
		{"", false},
	} {
		err := checkEndpoint(c.p, dir)
		if (err == nil) != c.ok {
			t.Errorf("checkEndpoint(%q) = %v, want ok %v", c.p, err, c.ok)
		}
	}
	if err := checkEndpoint(dir+"/x", "relative/dir"); err == nil {
		t.Error("checkEndpoint accepted a relative folder")
	}
}

func TestCheckAddr(t *testing.T) {
	dir := "/data/plugins/fake.123"
	for _, c := range []struct {
		network, address string
		tcp, ok          bool
	}{
		{"unix", dir + "/plugin456", false, true},
		{"unix", dir + "/sub/plugin456", false, false},
		{"unix", "/data/plugins/plugin456", false, false},
		{"unix", "/tmp/plugin456", false, false},
		{"unix", dir + "/../fake.124/plugin", false, false},
		{"unix", "plugin456", false, false},
		{"unix", dir + "/plu\x00gin", false, false},
		{"tcp", "127.0.0.1:1234", false, false},
		{"tcp", "127.0.0.1:1234", true, true},
		{"tcp", "[::1]:1234", true, true},
		{"tcp", "[::ffff:127.0.0.1]:1234", true, true},
		{"tcp", "10.0.0.1:1234", true, false},
		{"tcp", "0.0.0.0:1234", true, false},
		{"tcp", "127.0.0.1:0", true, false},
		{"tcp", "[fe80::1%eth0]:1234", true, false},
		{"tcp", "localhost:1234", true, false},
		{"udp", "127.0.0.1:1234", true, false},
	} {
		err := checkAddr(c.network, c.address, dir, c.tcp)
		if (err == nil) != c.ok {
			t.Errorf("checkAddr(%q, %q, tcp %v) = %v, want ok %v", c.network, c.address, c.tcp, err, c.ok)
		}
		if err != nil && strings.Contains(err.Error(), c.address) {
			t.Errorf("the error holds the address: %v", err)
		}
	}
}

func TestStatusFromPlugin(t *testing.T) {
	yes := true
	st, err := statusFromPlugin(driverplugin.Status{
		State: driverplugin.StateRunning, HelperPID: 10, GuestPID: 11,
		StartedAt: time.Unix(1700000000, 0), Message: "ok\x1b[1m", LimitsApplied: &yes,
	})
	if err != nil {
		t.Fatal(err)
	}
	if st.State != backend.StateRunning || st.HelperPID != 10 || st.GuestPID != 11 || st.Message != "ok [1m" ||
		st.LimitsApplied == nil || !*st.LimitsApplied || st.StartedAt.Unix() != 1700000000 {
		t.Fatalf("statusFromPlugin = %+v", st)
	}
	if st.LimitsApplied == &yes {
		t.Fatal("statusFromPlugin shares the LimitsApplied pointer")
	}
	st, err = statusFromPlugin(driverplugin.Status{State: driverplugin.StateStopped, StartedAt: time.Unix(-5, 0)})
	if err != nil || st.State != backend.StateStopped || !st.StartedAt.IsZero() {
		t.Fatalf("statusFromPlugin(stopped) = %+v, %v", st, err)
	}
	for _, bad := range []driverplugin.Status{
		{State: "paused"},
		{State: driverplugin.StateRunning, HelperPID: -1},
		{State: driverplugin.StateRunning, GuestPID: -1},
	} {
		if _, err := statusFromPlugin(bad); err == nil {
			t.Errorf("statusFromPlugin(%+v) accepted", bad)
		}
	}
}

func TestCheckFromPlugin(t *testing.T) {
	c := checkFromPlugin("fake", driverplugin.Check{
		Reason:  "no\x1b[31m kvm",
		Limited: []string{"cpu\n", "", strings.Repeat("l", 100)},
		Details: map[string]string{"k\x1b": "v\u202e", "": "dropped"},
	})
	if c.Name != "fake" || c.Available || c.Reason != "no [31m kvm" {
		t.Fatalf("checkFromPlugin = %+v", c)
	}
	if len(c.Limited) != 2 || c.Limited[0] != "cpu" || len(c.Limited[1]) > maxWord {
		t.Fatalf("Limited = %q", c.Limited)
	}
	if len(c.Details) != 1 || c.Details["k"] != "v" {
		t.Fatalf("Details = %q", c.Details)
	}
	if c := checkFromPlugin("fake", driverplugin.Check{}); c.Reason == "" {
		t.Fatal("an unavailable check with no reason got no reason")
	}
	limited := make([]string, 100)
	for i := range limited {
		limited[i] = "x"
	}
	if c := checkFromPlugin("fake", driverplugin.Check{Available: true, Limited: limited}); len(c.Limited) != driverplugin.MaxLimited {
		t.Fatalf("Limited has %d items", len(c.Limited))
	}
}

func TestStatsFromPlugin(t *testing.T) {
	s := statsFromPlugin(driverplugin.ExportStats{Entries: -1, Bytes: 5, Skipped: []string{"/a\x1b", "/b"}})
	if s.Entries != 0 || s.Bytes != 5 || len(s.Skipped) != 2 || s.Skipped[0] != "/a" {
		t.Fatalf("statsFromPlugin = %+v", s)
	}
}

func testSpec(id, data, run string) *backend.Spec {
	return &backend.Spec{
		ID:   id,
		Name: "box",
		Image: backend.Image{
			Ref: "example.com/img:1", Digest: "sha256:" + strings.Repeat("0", 64),
			RootfsDir: "/var/lib/sandpit/templates/t/rootfs", Env: []string{"A=1"},
			BaseDisk: "/var/lib/sandpit/templates/t/base.img",
		},
		Mounts:     []backend.Mount{{Source: "/home/u/work", Destination: "/workspace"}},
		Resources:  backend.Resources{CPUs: 2, MemoryBytes: 1 << 30},
		Guest:      guestproto.Config{AgentUser: "agent", Env: map[string]string{"K": "v"}},
		CACertPEM:  []byte("-----BEGIN CERTIFICATE-----\n"),
		DataDir:    filepath.Join(data, id),
		RuntimeDir: filepath.Join(run, id),
		Docker:     true,
	}
}

func TestSpecToPlugin(t *testing.T) {
	const id = "0123456789ab"
	d := newTestDriver(nil, driverplugin.Info{Kind: driverplugin.KindMicroVM})
	ps, err := d.specToPlugin(testSpec(id, memData, memRun))
	if err != nil {
		t.Fatal(err)
	}
	if ps.Image.BaseDisk != "" {
		t.Fatal("a plug-in with no base_disk capability got the base disk")
	}
	if !ps.Docker || ps.DataDir != memData+"/"+id || ps.RuntimeDir != memRun+"/"+id || string(ps.CACertPEM) != "-----BEGIN CERTIFICATE-----\n" {
		t.Fatalf("spec = %+v", ps)
	}
	if !strings.Contains(string(ps.GuestConfigJSON), `"sandbox_id":"`+id+`"`) ||
		!strings.Contains(string(ps.GuestConfigJSON), `"hostname":"box"`) ||
		!strings.Contains(string(ps.GuestConfigJSON), `"docker":true`) {
		t.Fatalf("guest configuration = %s", ps.GuestConfigJSON)
	}

	d = newTestDriver(nil, driverplugin.Info{Kind: driverplugin.KindMicroVM, Capabilities: []driverplugin.Capability{driverplugin.CapBaseDisk, driverplugin.CapDiskBuild}})
	if ps, err = d.specToPlugin(testSpec(id, memData, memRun)); err != nil || ps.Image.BaseDisk == "" {
		t.Fatalf("a base_disk plug-in did not get the base disk: %v", err)
	}

	// A plug-in that does not know shadow files would mount the file as a
	// folder, or show the file of the host.
	secret := testSpec(id, memData, memRun)
	secret.Shadows = []backend.Shadow{{GuestPath: "/work/.env", HostDir: secret.DataDir + "/shadow/0", File: true}}
	if _, err := d.specToPlugin(secret); !errors.Is(err, driverplugin.ErrUnsupported) || !strings.Contains(err.Error(), "cannot hide the file /work/.env") {
		t.Errorf("a shadow file for a plug-in with no shadow_file: %v", err)
	}
	withFiles := newTestDriver(nil, driverplugin.Info{Kind: driverplugin.KindContainer, Capabilities: []driverplugin.Capability{driverplugin.CapShadowFile}})
	if ps, err := withFiles.specToPlugin(secret); err != nil || len(ps.Shadows) != 1 || !ps.Shadows[0].File {
		t.Errorf("a shadow file: %+v, %v", ps, err)
	}

	for name, mod := range map[string]func(s *backend.Spec){
		"bad id":          func(s *backend.Spec) { s.ID = "XYZ" },
		"other data dir":  func(s *backend.Spec) { s.DataDir = "/elsewhere/" + id },
		"other run dir":   func(s *backend.Spec) { s.RuntimeDir = memRun + "/0123456789ac" },
		"no run dir":      func(s *backend.Spec) { s.RuntimeDir = "" },
		"bad name":        func(s *backend.Spec) { s.Name = "bad name" },
		"relative mount":  func(s *backend.Spec) { s.Mounts[0].Source = "work" },
		"big guest":       func(s *backend.Spec) { s.Guest.Env["BIG"] = strings.Repeat("x", driverplugin.MaxGuestConfig) },
		"negative memory": func(s *backend.Spec) { s.Resources.MemoryBytes = -1 },
	} {
		s := testSpec(id, memData, memRun)
		mod(s)
		_, err := d.specToPlugin(s)
		if !errors.Is(err, driverplugin.ErrInvalid) {
			t.Errorf("%s: specToPlugin = %v, want ErrInvalid", name, err)
		}
	}
	if _, err := d.specToPlugin(nil); !errors.Is(err, driverplugin.ErrInvalid) {
		t.Errorf("specToPlugin(nil) = %v", err)
	}
}

// TestVariant checks that Backend has each optional interface exactly
// when the plug-in has its capability.
func TestVariant(t *testing.T) {
	caps := []driverplugin.Capability{driverplugin.CapChangeExport, driverplugin.CapReviewRead, driverplugin.CapDiskFile}
	for mask := range 8 {
		var info driverplugin.Info
		for i, c := range caps {
			if mask&(1<<i) != 0 {
				info.Capabilities = append(info.Capabilities, c)
			}
		}
		be := newTestDriver(nil, info).Backend()
		_, e := be.(backend.ChangeExporter)
		_, r := be.(backend.ReviewReader)
		_, m := be.(backend.DiskMover)
		if e != (mask&1 != 0) || r != (mask&2 != 0) || m != (mask&4 != 0) {
			t.Errorf("capabilities %v: ChangeExporter %v, ReviewReader %v, DiskMover %v", info.Capabilities, e, r, m)
		}
		if _, ok := be.(backend.DiskImager); !ok {
			t.Errorf("capabilities %v: Backend is not a DiskImager", info.Capabilities)
		}
		if _, ok := be.(templates.DiskBuilder); !ok {
			t.Errorf("capabilities %v: Backend is not a DiskBuilder", info.Capabilities)
		}
		if be.Name() != "mem" {
			t.Errorf("Name = %q", be.Name())
		}
	}
}

// TestMemCalls runs the conversions over an in-process plug-in.
func TestMemCalls(t *testing.T) {
	ctx := context.Background()
	const id = "0123456789ab"
	m := &memDriver{
		status: driverplugin.Status{State: driverplugin.StateRunning, HelperPID: 5, Message: "fine"},
		check:  driverplugin.Check{Available: true, Details: map[string]string{"a": "b"}},
	}
	full := memFull{m}
	info := driverplugin.Info{Kind: driverplugin.KindContainer, Capabilities: []driverplugin.Capability{driverplugin.CapDiskFile, driverplugin.CapDiskBuild}}
	d := newTestDriver(memClient(t, full), info)

	if c := d.Check(ctx); !c.Available || c.Name != "mem" || c.Details["a"] != "b" {
		t.Fatalf("Check = %+v", c)
	}
	if st, err := d.Status(ctx, id); err != nil || st.State != backend.StateRunning || st.HelperPID != 5 {
		t.Fatalf("Status = %+v, %v", st, err)
	}
	if err := d.Prepare(ctx, testSpec(id, memData, memRun)); err != nil {
		t.Fatal(err)
	}
	if len(m.specs) != 1 || m.specs[0].ID != id {
		t.Fatalf("specs = %+v", m.specs)
	}
	// The endpoints of memDriver are in the folder of the sandbox, but
	// they do not exist.
	if _, err := d.DialGuest(ctx, id); !errors.Is(err, backend.ErrNotRunning) {
		t.Fatalf("DialGuest = %v, want ErrNotRunning", err)
	}
	// The endpoints are not in the folder of another sandbox.
	if _, err := d.DialHelper(ctx, "0123456789ac"); !errors.Is(err, driverplugin.ErrInvalid) {
		t.Fatalf("DialHelper(other) = %v, want ErrInvalid", err)
	}
	if _, err := d.DialHelper(ctx, "bad"); !errors.Is(err, driverplugin.ErrInvalid) {
		t.Fatalf("DialHelper(bad id) = %v, want ErrInvalid", err)
	}
	mover := d.Backend().(backend.DiskMover)
	if _, err := mover.DiskFile(id); !errors.Is(err, driverplugin.ErrInvalid) {
		t.Fatalf("DiskFile = %v, want ErrInvalid", err)
	}
	if err := d.BuildDisk(ctx, []templates.Layer{{Path: "/l", Digest: "sha256:" + strings.Repeat("1", 64)}}, "/dst/disk.img"); err != nil {
		t.Fatalf("BuildDisk = %v", err)
	}
	dir := t.TempDir()
	victim := filepath.Join(dir, "tree")
	if err := os.MkdirAll(filepath.Join(victim, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	// With no tree_remove capability, the daemon removes the folder.
	if err := d.RemoveTree(ctx, victim); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(victim); !os.IsNotExist(err) {
		t.Fatalf("RemoveTree left the folder: %v", err)
	}
	if err := d.Stop(ctx, id, 100*time.Hour); err != nil {
		t.Fatal(err)
	}

	d.Close()
	if _, err := d.Status(ctx, id); !errors.Is(err, driverplugin.ErrUnavailable) {
		t.Fatalf("Status after Close = %v, want ErrUnavailable", err)
	}
	if c := d.Check(ctx); c.Available || !isClean(c.Reason) || c.Reason == "" {
		t.Fatalf("Check after Close = %+v", c)
	}
}

func TestBuildDiskUnsupported(t *testing.T) {
	d := newTestDriver(nil, driverplugin.Info{Kind: driverplugin.KindContainer})
	err := d.BuildDisk(context.Background(), nil, "/dst")
	if !errors.Is(err, driverplugin.ErrUnsupported) {
		t.Fatalf("BuildDisk = %v, want ErrUnsupported", err)
	}
	var pe *Error
	if !errors.As(err, &pe) || !strings.Contains(pe.Error(), "driver plug-in mem") {
		t.Fatalf("the error is not an *Error with the plug-in name: %v", err)
	}
}

// syncBuffer is a bytes.Buffer that is safe for concurrent use.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestLogWriter(t *testing.T) {
	var out syncBuffer
	log := slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug}))
	w := newLogWriter(log)
	lines := `{"@level":"debug","@message":"starting plugin","@module":"driver-plugin","path":"/p","args":["-token","s3cr3t"]}` + "\n" +
		`{"@level":"error","@message":"bad\u001b[31m thing","@module":"driver-plugin.fake","detail":"x` + "\u202e" + `y"}` + "\n" +
		"not json \x1b[2J line\n" +
		`{"@level":"warn","@message":"part`
	if _, err := io.WriteString(w, lines); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(w, `ial"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if strings.Contains(got, "s3cr3t") || strings.Contains(got, "args") {
		t.Fatalf("the log holds the arguments: %s", got)
	}
	for _, want := range []string{"starting plugin", "level=ERROR", "bad [31m thing", "detail=\"x y\"", "not json  [2J line", "level=WARN msg=partial"} {
		if !strings.Contains(got, want) {
			t.Errorf("the log has no %q: %s", want, got)
		}
	}
	if strings.ContainsRune(got, 0x1b) || strings.ContainsRune(got, '‮') {
		t.Fatalf("the log has control characters: %q", got)
	}

	// The rate limit.
	out = syncBuffer{}
	w = newLogWriter(slog.New(slog.NewTextHandler(&out, nil)))
	for range maxLogLines + 50 {
		_, _ = io.WriteString(w, `{"@level":"info","@message":"flood"}`+"\n")
	}
	if n := strings.Count(out.String(), "flood"); n != maxLogLines {
		t.Fatalf("the log has %d lines, want %d", n, maxLogLines)
	}
	w.mu.Lock()
	w.second = w.second.Add(-2 * time.Second)
	w.mu.Unlock()
	_, _ = io.WriteString(w, `{"@level":"info","@message":"after"}`+"\n")
	if !strings.Contains(out.String(), "lines=50") || !strings.Contains(out.String(), "after") {
		t.Fatalf("the log does not tell about the dropped lines: %s", out.String())
	}

	// A line with no end is cut at maxLogLine.
	out = syncBuffer{}
	w = newLogWriter(slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelDebug})))
	_, _ = io.WriteString(w, strings.Repeat("z", 3*maxLogLine))
	if n := len(out.String()); n == 0 || n > maxLogLine+200 {
		t.Fatalf("the long line gave %d bytes of log", n)
	}
}

func TestCapWriter(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "fake.log")
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, p); err != nil {
		t.Skipf("no symbolic links: %v", err)
	}
	w, err := openCapWriter(p, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Fatal("the writer changed the target of the link")
	}
	if fi, err := os.Lstat(p); err != nil || !fi.Mode().IsRegular() {
		t.Fatalf("the log file is not a regular file: %v", err)
	}
	_, _ = w.Write([]byte("first \x1b[31mline\n"))
	_, _ = w.Write([]byte(strings.Repeat("a", 90) + "\n"))
	old, _ := os.ReadFile(p + ".1")
	cur, _ := os.ReadFile(p)
	if string(old) != "first  [31mline\n" || len(cur) != 91 {
		t.Fatalf("after the rotation: old %q, current %d bytes", old, len(cur))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if n, err := w.Write([]byte("x")); n != 1 || err != nil {
		t.Fatalf("Write after Close = %d, %v", n, err)
	}
}

func TestErrorWrap(t *testing.T) {
	d := newTestDriver(nil, driverplugin.Info{})
	err := d.wrap(errors.Join(driverplugin.ErrLimit, errors.New("x\x1b[2Jy")))
	if !errors.Is(err, driverplugin.ErrLimit) || !isClean(err.Error()) || !strings.HasPrefix(err.Error(), "driver plug-in mem: ") {
		t.Fatalf("wrap = %q", err)
	}
	if d.wrap(err) != err {
		t.Fatal("wrap wrapped an *Error again")
	}
	if d.wrap(nil) != nil {
		t.Fatal("wrap(nil) is not nil")
	}
}
