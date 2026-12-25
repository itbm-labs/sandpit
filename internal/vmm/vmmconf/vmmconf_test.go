package vmmconf

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/userns"
)

func sample(dir string) *Config {
	return &Config{
		Version:    Version,
		SandboxID:  "0123456789ab",
		Hostname:   "claude-app",
		RuntimeDir: filepath.Join(dir, "run/sb/0123456789ab"),
		DataDir:    filepath.Join(dir, "data/sandboxes/0123456789ab"),
		LowerDirs:  []string{filepath.Join(dir, "data/templates/rootfs/abc"), filepath.Join(dir, "data/templates/layers/def")},
		InitPath:   "/usr/lib/sandpit/sandpit-init",
		Runsc:      Runsc{Path: "/usr/local/bin/runsc", Platform: "systrap", ExtraFlags: []string{"--debug"}},
		Plan:       userns.Plan{Rootless: true, HostUID: 1000, HostGID: 1000, SubUID: userns.Range{Start: 100000, Count: 65536}, SubGID: userns.Range{Start: 100000, Count: 65536}},
		Mounts:     []backend.Mount{{Source: "/home/me/app", Destination: "/home/me/app"}, {Source: "/ref", Destination: "/ref", ReadOnly: true}},
		Shadows:    []backend.Shadow{{GuestPath: "/home/me/app/node_modules", HostDir: filepath.Join(dir, "data/sandboxes/0123456789ab/shadow/0")}},
		Docker:     true,
		Resources:  backend.Resources{CPUs: 2, MemoryBytes: 4 << 30, DiskBytes: 64 << 30},
		Env:        []string{"PATH=/usr/bin", "LANG=C.UTF-8"},
		AgentUID:   1000,
		AgentGID:   1000,
	}
}

func TestRoundTrip(t *testing.T) {
	dir := t.TempDir()
	c := sample(dir)
	c.NoCgroups = true
	p := filepath.Join(dir, ConfigFile)
	if err := c.Write(p); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", fi.Mode())
	}
	got, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, c) {
		t.Fatalf("round trip:\n got %+v\nwant %+v", got, c)
	}
	if got.Path(SocketFile) != filepath.Join(c.RuntimeDir, "helper.sock") || got.DataPath(UpperDir) != filepath.Join(c.DataDir, "upper") {
		t.Error("bad paths")
	}
}

func TestValidate(t *testing.T) {
	dir := t.TempDir()
	tests := []struct {
		name   string
		change func(*Config)
		want   string
	}{
		{"version", func(c *Config) { c.Version = 2 }, "version"},
		{"id", func(c *Config) { c.SandboxID = "../../etc" }, "sandbox ID"},
		{"upper-case id", func(c *Config) { c.SandboxID = "0123456789AB" }, "sandbox ID"},
		{"hostname", func(c *Config) { c.Hostname = "" }, "host name"},
		{"relative runtime", func(c *Config) { c.RuntimeDir = "run" }, "runtime_dir"},
		{"unclean lower", func(c *Config) { c.LowerDirs[1] = "/a/../b" }, "lower_dirs[1]"},
		{"no lower", func(c *Config) { c.LowerDirs = nil }, "lower_dirs"},
		{"many lowers", func(c *Config) { c.LowerDirs = slices.Repeat([]string{"/a"}, MaxLowerDirs+1) }, "lower_dirs"},
		{"comma", func(c *Config) { c.LowerDirs[1] = "/a,b" }, "comma"},
		{"colon in data", func(c *Config) { c.DataDir = "/a:b" }, "comma"},
		{"platform", func(c *Config) { c.Runsc.Platform = "" }, "platform"},
		{"mount source", func(c *Config) { c.Mounts[0].Source = "rel" }, "mounts[0].source"},
		{"mount root", func(c *Config) { c.Mounts[0].Destination = "/" }, "cannot be /"},
		{"shadow outside", func(c *Config) { c.Shadows[0].HostDir = "/etc" }, "inside"},
		{"mtu", func(c *Config) { c.MTU = 100 }, "MTU"},
		{"agent", func(c *Config) { c.AgentUID = -1 }, "agent"},
		{"backend case", func(c *Config) { c.Backend = "GVPlug" }, "backend"},
		{"backend digit", func(c *Config) { c.Backend = "1plug" }, "backend"},
		{"backend long", func(c *Config) { c.Backend = strings.Repeat("a", 33) }, "backend"},
		{"backend control", func(c *Config) { c.Backend = "plug\n" }, "backend"},
	}
	for _, tt := range tests {
		c := sample(dir)
		tt.change(c)
		err := c.Validate()
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want %q", tt.name, err, tt.want)
		}
	}
	if err := sample(dir).Validate(); err != nil {
		t.Fatal(err)
	}
	c := sample(dir)
	c.Backend = "gv-plug2"
	if err := c.Validate(); err != nil {
		t.Errorf("backend gv-plug2: %v", err)
	}
}

func TestLoadBad(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "x.json")
	if err := os.WriteFile(p, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err == nil {
		t.Fatal("bad JSON accepted")
	}
	if _, err := Load(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("missing file accepted")
	}
}

// TestLoadOldDaemon reads the vmm.json of a daemon that knows only one folder
// for the root file system. After an update, such a daemon runs until the
// user starts it again, and it starts the new helper.
func TestLoadOldDaemon(t *testing.T) {
	const old = `{
  "version": 1,
  "sandbox_id": "0123456789ab",
  "hostname": "claude-app",
  "runtime_dir": "/run/user/1000/sandpit/sb/0123456789ab",
  "data_dir": "/home/me/.local/share/sandpit/sandboxes/0123456789ab",
  "lower_dir": %q,
  "init_path": "/usr/lib/sandpit/sandpit-init",
  "runsc": {"path": "/usr/local/bin/runsc", "platform": "systrap"},
  "plan": {"rootless": false, "host_uid": 0, "host_gid": 0, "subuid": {"start": 0, "count": 0}, "subgid": {"start": 0, "count": 0}},
  "docker": false,
  "resources": {"cpus": 2, "memory_bytes": 4294967296, "disk_bytes": 0},
  "agent_uid": 1000,
  "agent_gid": 1000%s
}`
	const dir = "/home/me/.local/share/sandpit/templates/rootfs/abc"
	p := filepath.Join(t.TempDir(), ConfigFile)
	for _, c := range []struct {
		name, dir, more string
		want            []string
		err             string
	}{
		{"one folder", dir, "", []string{dir}, ""},
		{"no folder", "", "", nil, "lower_dirs has 0 folders"},
		{"bad folder", "/a/../b", "", []string{"/a/../b"}, "lower_dirs[0]"},
		{"both keys", dir, `, "lower_dirs": ["/new"]`, []string{"/new"}, ""},
	} {
		data := fmt.Appendf(nil, old, c.dir, c.more)
		if got, err := parse(data); err != nil {
			t.Errorf("%s: %v", c.name, err)
		} else if !slices.Equal(got.LowerDirs, c.want) {
			t.Errorf("%s: parse gives %q, want %q", c.name, got.LowerDirs, c.want)
		}
		if runtime.GOOS == "windows" {
			continue // The gVisor backend is only for Linux, and Validate refuses the paths of Windows.
		}
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := Load(p)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s: %v, want %q", c.name, err, c.err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
		} else if !slices.Equal(got.LowerDirs, c.want) {
			t.Errorf("%s: %q, want %q", c.name, got.LowerDirs, c.want)
		}
	}
}

func TestValidID(t *testing.T) {
	for id, want := range map[string]bool{"0123456789ab": true, "0123456789a": false, "0123456789abc": false, "g123456789ab": false, "": false} {
		if ValidID(id) != want {
			t.Errorf("ValidID(%q) != %v", id, want)
		}
	}
}

func TestProbeResultOK(t *testing.T) {
	if !(ProbeResult{Caps: true}).OK() {
		t.Error("a good result is not OK")
	}
	for _, r := range []ProbeResult{{}, {Caps: true, TAP: "x"}, {Caps: true, Overlay: "x"}, {Caps: true, Mounts: "x"}, {Caps: true, Jail: "x"}} {
		if r.OK() {
			t.Errorf("%+v is OK", r)
		}
	}
}

// reviewSample is sample in review mode: the workspace is the lower layer
// of the review overlay, not a mount.
func reviewSample(dir string) *Config {
	c := sample(dir)
	c.Mounts = c.Mounts[1:]
	c.Review = &Review{Lower: "/home/me/my,app:x", Target: "/home/me/app"}
	return c
}

func TestValidateReview(t *testing.T) {
	dir := t.TempDir()
	// A comma and a colon in the workspace path work: the helper gives
	// overlayfs a file descriptor of the workspace.
	if err := reviewSample(dir).Validate(); err != nil {
		t.Fatal(err)
	}
	c := reviewSample(dir)
	p := filepath.Join(dir, ConfigFile)
	if err := c.Write(p); err != nil {
		t.Fatal(err)
	}
	if got, err := Load(p); err != nil || !reflect.DeepEqual(got.Review, c.Review) {
		t.Fatalf("round trip: %+v, %v", got, err)
	}
	tests := []struct {
		name   string
		change func(*Config)
		want   string
	}{
		{"relative lower", func(c *Config) { c.Review.Lower = "app" }, "review.lower"},
		{"unclean lower", func(c *Config) { c.Review.Lower = "/home/me/app/" }, "review.lower"},
		{"empty lower", func(c *Config) { c.Review.Lower = "" }, "review.lower"},
		{"root lower", func(c *Config) { c.Review.Lower = "/" }, "cannot be /"},
		{"relative target", func(c *Config) { c.Review.Target = "app" }, "review.target"},
		{"unclean target", func(c *Config) { c.Review.Target = "/a/./b" }, "review.target"},
		{"root target", func(c *Config) { c.Review.Target = "/" }, "cannot be /"},
		{"nul", func(c *Config) { c.Review.Lower = "/a\x00b" }, "NUL"},
		{"review folder", func(c *Config) { c.Review.Target = "/run/sandpit-review" }, "review folder"},
		{"in review folder", func(c *Config) { c.Review.Target = "/run/sandpit-review/upper" }, "review folder"},
		{"over review folder", func(c *Config) { c.Review.Target = "/run" }, "review folder"},
		{"same as a mount", func(c *Config) { c.Review.Target = "/ref" }, "mounts[0]"},
		{"review mount", func(c *Config) { c.Mounts[0].Review = true }, "review mount"},
		{"microVM", func(c *Config) { c.Kind = KindLibkrun }, "no review section"},
	}
	for _, tt := range tests {
		c := reviewSample(dir)
		tt.change(c)
		err := c.Validate()
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: err = %v, want %q", tt.name, err, tt.want)
		}
	}
	// A mount in the workspace is still fine.
	c = reviewSample(dir)
	c.Mounts = append(c.Mounts, backend.Mount{Source: "/data", Destination: "/home/me/app/data", ReadOnly: true})
	if err := c.Validate(); err != nil {
		t.Errorf("a mount in the review workspace: %v", err)
	}
}

// The stage of a mount is there only when a shadow is in the mount. A shadow
// belongs to the deepest mount that has its path.
func TestStagePath(t *testing.T) {
	c := sample(t.TempDir())
	c.Mounts = []backend.Mount{
		{Source: "/home/me/app", Destination: "/home/me/app"},
		{Source: "/ref", Destination: "/ref", ReadOnly: true},
		{Source: "/data", Destination: "/home/me/app/data"},
	}
	stage := func(i int) string { return filepath.Join(c.DataDir, "stage", strconv.Itoa(i)) }
	want := func(paths ...string) {
		t.Helper()
		for i, w := range paths {
			if got := c.StagePath(i); got != w {
				t.Errorf("StagePath(%d) = %q, want %q", i, got, w)
			}
		}
	}
	want(stage(0), "", "")
	c.Shadows = []backend.Shadow{{GuestPath: "/home/me/app/data/.env", File: true}, {GuestPath: "/home/me/application/x"}}
	want("", "", stage(2))
	if i := c.ShadowMount("/home/me/application/x"); i != -1 {
		t.Errorf("a path in no mount: %d", i)
	}
	// The merged view of the review overlay needs no stage, but a mount in
	// it does.
	c.Mounts = []backend.Mount{{Source: "/data", Destination: "/home/me/app/data"}}
	c.Review = &Review{Lower: "/home/me/app", Target: "/home/me/app"}
	want(stage(0))
	c.Shadows = []backend.Shadow{{GuestPath: "/home/me/app/.env", File: true}}
	want("")
	c.Shadows = nil
	want("")
}
