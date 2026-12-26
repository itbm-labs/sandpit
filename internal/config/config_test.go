package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

func TestParseByteSize(t *testing.T) {
	for in, want := range map[string]int64{"1024": 1024, "512m": 512 << 20, "4GiB": 4 << 30, "8g": 8 << 30, "1.5k": 1536} {
		got, err := ParseByteSize(in)
		if err != nil || got != want {
			t.Errorf("ParseByteSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	if _, err := ParseByteSize("lots"); err == nil {
		t.Error("want error for bad size")
	}
}

func TestLoad(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.yaml")
	os.WriteFile(p, []byte("resources:\n  memory: 2g\napprovals:\n  enabled: true\n  timeout: 10s\n"), 0o600)
	s, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if s.Resources.Memory != 2<<30 || !s.Approvals.Enabled || s.Approvals.Timeout.D() != 10*time.Second {
		t.Fatalf("bad settings %+v", s)
	}
	if s.Resources.Disk != 64<<30 {
		t.Fatalf("default disk lost: %d", s.Resources.Disk)
	}
	// The microVM backend names load. The daemon gives the error when it
	// makes a sandbox with a backend that it does not have.
	for _, b := range []string{"libkrun", "openvmm"} {
		os.WriteFile(p, []byte("backend: "+b+"\n"), 0o600)
		if s, err := Load(p); err != nil || s.Backend != b {
			t.Fatalf("backend %s: %q, %v", b, s.Backend, err)
		}
	}
}

func TestValidateBackend(t *testing.T) {
	for _, tc := range []struct {
		backend string
		err     string
	}{
		{"", ""},
		{"auto", ""},
		{"gvisor", ""},
		{"libkrun", ""},
		{"vz", ""},
		{"microvm", ""},
		{"openvmm", ""},
		{"krun", `unknown backend "krun"; use auto, gvisor, libkrun, vz, microvm or openvmm`},
		{"OpenVMM", `unknown backend "OpenVMM"`},
		{"GVISOR", `unknown backend "GVISOR"`},
		{"docker", `unknown backend "docker"`},
	} {
		s := Defaults()
		s.Backend = tc.backend
		err := s.Validate()
		switch {
		case tc.err == "" && err != nil:
			t.Errorf("%q: %v", tc.backend, err)
		case tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)):
			t.Errorf("%q: error %v, want %q", tc.backend, err, tc.err)
		}
	}
}

// TestValidateBackendPlugin checks that the backend key accepts the name
// of a driver plug-in of drivers.plugins, and only such a name.
func TestValidateBackendPlugin(t *testing.T) {
	s := Defaults()
	s.Drivers.Plugins = []DriverPlugin{
		{Name: "gvplug", Path: "/opt/gvplug", SHA256: strings.Repeat("a", 64)},
		{Name: "remote-vm", Path: "/opt/remote", SHA256: strings.Repeat("b", 64)},
	}
	for _, b := range []string{"gvplug", "remote-vm", "gvisor", "auto"} {
		s.Backend = b
		if err := s.Validate(); err != nil {
			t.Errorf("%q: %v", b, err)
		}
	}
	s.Backend = "docker"
	err := s.Validate()
	if err == nil || !strings.Contains(err.Error(), `unknown backend "docker"`) || !strings.Contains(err.Error(), "drivers.plugins: gvplug, remote-vm") {
		t.Errorf("docker: %v", err)
	}
	s.Backend = strings.Repeat("x", 200)
	if err := s.Validate(); err == nil || len(err.Error()) > 300 {
		t.Errorf("long name: %v", err)
	}
}

// TestSetDefaultsPlugin checks that SetDefaults accepts the name of a
// driver plug-in of the settings file.
func TestSetDefaultsPlugin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.yaml")
	data := "drivers:\n  plugins:\n    - name: gvplug\n      path: /opt/gvplug\n      sha256: " + strings.Repeat("a", 64) + "\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := NewLive(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.SetDefaults("gvplug", nil); err != nil {
		t.Fatal(err)
	}
	if got := l.Get().Backend; got != "gvplug" {
		t.Errorf("backend = %q", got)
	}
	if err := l.SetDefaults("other", nil); err == nil || !strings.Contains(err.Error(), `unknown backend "other"`) {
		t.Errorf("other: %v", err)
	}
}

// The defaults of the optional keys, when the file does not set them.
func TestNewKeyDefaults(t *testing.T) {
	for _, in := range []string{"", "backend: gvisor\n", "microvm:\nssh_agent:\nfile_events:\n", "file_events: {}\n", "file_events:\n  enabled: ~\n  max_watches: ~\n"} {
		p := filepath.Join(t.TempDir(), "settings.yaml")
		if err := os.WriteFile(p, []byte(in), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := Load(p)
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		if s.MicroVM != (MicroVM{}) || s.SSHAgent != (SSHAgent{}) {
			t.Errorf("%q: microvm %+v, ssh_agent %+v", in, s.MicroVM, s.SSHAgent)
		}
		if s.FileEvents.Enabled != nil || !s.FileEventsEnabled() {
			t.Errorf("%q: file_events.enabled %v", in, s.FileEvents.Enabled)
		}
		if s.FileEvents.MaxWatches != 65536 || s.FileEventsMaxWatches() != 65536 {
			t.Errorf("%q: file_events.max_watches %d", in, s.FileEvents.MaxWatches)
		}
	}
	// A Settings value that Load did not make has the same effective
	// values.
	var zero Settings
	if !zero.FileEventsEnabled() || zero.FileEventsMaxWatches() != DefaultMaxWatches {
		t.Errorf("zero settings: enabled %v, max watches %d", zero.FileEventsEnabled(), zero.FileEventsMaxWatches())
	}
	// Validate needs a value that starts from Defaults.
	if err := Defaults().Validate(); err != nil {
		t.Errorf("defaults: %v", err)
	}
	if err := zero.Validate(); err == nil || !strings.Contains(err.Error(), "file_events.max_watches") {
		t.Errorf("zero settings: Validate gives %v, want the max_watches error", err)
	}
}

func TestNewKeys(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		want func(Settings) bool
		err  string
	}{
		{"microvm paths", "microvm:\n  libkrun_path: /opt/krun/libkrun.so.1\n  kernel_path: /opt/krun/libkrunfw.so.5\n",
			func(s Settings) bool {
				return s.MicroVM == MicroVM{LibkrunPath: "/opt/krun/libkrun.so.1", KernelPath: "/opt/krun/libkrunfw.so.5"}
			}, ""},
		{"ssh socket", "ssh_agent:\n  socket: /run/user/1000/ssh-agent.socket\n",
			func(s Settings) bool { return s.SSHAgent.Socket == "/run/user/1000/ssh-agent.socket" }, ""},
		{"file events off", "file_events:\n  enabled: false\n",
			func(s Settings) bool {
				return s.FileEvents.Enabled != nil && !*s.FileEvents.Enabled && !s.FileEventsEnabled() && s.FileEventsMaxWatches() == 65536
			}, ""},
		{"file events on", "file_events:\n  enabled: true\n",
			func(s Settings) bool {
				return s.FileEvents.Enabled != nil && *s.FileEvents.Enabled && s.FileEventsEnabled()
			}, ""},
		{"lowest max_watches", "file_events:\n  max_watches: 1\n",
			func(s Settings) bool { return s.FileEventsMaxWatches() == 1 && s.FileEventsEnabled() }, ""},
		{"highest max_watches", "file_events:\n  max_watches: 1048576\n",
			func(s Settings) bool { return s.FileEventsMaxWatches() == 1048576 }, ""},
		{"zero max_watches", "file_events:\n  max_watches: 0\n", nil, "file_events.max_watches must be from 1 to 1048576, not 0"},
		{"negative max_watches", "file_events:\n  max_watches: -1\n", nil, "file_events.max_watches must be from 1 to 1048576, not -1"},
		{"too many watches", "file_events:\n  max_watches: 1048577\n", nil, "file_events.max_watches must be from 1 to 1048576, not 1048577"},
		{"text max_watches", "file_events:\n  max_watches: many\n", nil, "cannot unmarshal"},
		{"text enabled", "file_events:\n  enabled: maybe\n", nil, "cannot unmarshal"},
		{"relative libkrun", "microvm:\n  libkrun_path: lib/libkrun.so.1\n", nil, `microvm.libkrun_path must be an absolute path, not "lib/libkrun.so.1"`},
		{"relative kernel", "microvm:\n  kernel_path: ./Image\n", nil, `microvm.kernel_path must be an absolute path, not "./Image"`},
		{"home socket", "ssh_agent:\n  socket: ~/.1password/agent.sock\n", nil, `ssh_agent.socket must be an absolute path, not "~/.1password/agent.sock"; the daemon does not expand ~ or variables`},
		{"variable socket", "ssh_agent:\n  socket: $SSH_AUTH_SOCK\n", nil, "ssh_agent.socket must be an absolute path"},
		{"socket list", "ssh_agent:\n  socket: [/a, /b]\n", nil, "cannot unmarshal"},
	} {
		p := filepath.Join(t.TempDir(), "settings.yaml")
		if err := os.WriteFile(p, []byte(tc.in), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := Load(p)
		if tc.err != "" {
			var fe *FileError
			if err == nil || !errors.As(err, &fe) || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s: error %v, want a *FileError with %q", tc.name, err, tc.err)
			}
			if s.SSHAgent.Socket != "" || s.FileEventsMaxWatches() != DefaultMaxWatches {
				t.Errorf("%s: an error gives the defaults, not %+v", tc.name, s)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if !tc.want(s) {
			t.Errorf("%s: bad settings %+v", tc.name, s)
		}
	}
}

// Both keys of clone are on by default.
func TestCloneKeys(t *testing.T) {
	for in, want := range map[string]bool{
		"":                       true,
		"clone:\n":               true,
		"clone:\n  KEY: ~\n":     true,
		"clone:\n  KEY: true\n":  true,
		"clone:\n  KEY: false\n": false,
	} {
		for key, get := range map[string]func(Settings) bool{"auto_fetch": Settings.CloneAutoFetch, "origin": Settings.CloneOrigin} {
			in := strings.ReplaceAll(in, "KEY", key)
			p := filepath.Join(t.TempDir(), "settings.yaml")
			if err := os.WriteFile(p, []byte(in), 0o600); err != nil {
				t.Fatal(err)
			}
			if s, err := Load(p); err != nil || get(s) != want {
				t.Errorf("%q: %v %v, want %v", in, get(s), err, want)
			}
		}
	}
}

// Both keys of guard are on by default.
func TestGuardKeys(t *testing.T) {
	for in, want := range map[string]bool{
		"":                       true,
		"guard:\n":               true,
		"guard:\n  KEY: ~\n":     true,
		"guard:\n  KEY: true\n":  true,
		"guard:\n  KEY: false\n": false,
	} {
		for key, get := range map[string]func(Settings) bool{"revert_git_config": Settings.GuardRevertGitConfig, "host_files": Settings.GuardHostFiles} {
			in := strings.ReplaceAll(in, "KEY", key)
			p := filepath.Join(t.TempDir(), "settings.yaml")
			if err := os.WriteFile(p, []byte(in), 0o600); err != nil {
				t.Fatal(err)
			}
			if s, err := Load(p); err != nil || get(s) != want {
				t.Errorf("%q: %v %v, want %v", in, get(s), err, want)
			}
		}
	}
}

// A reload applies a new ssh_agent.socket at once, and keeps the old
// settings when the new file has an error.
func TestReloadNewKeys(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.yaml")
	if err := os.WriteFile(p, []byte("ssh_agent:\n  socket: /run/a.sock\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := NewLive(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("ssh_agent:\n  socket: /run/b.sock\nfile_events:\n  max_watches: 100\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := l.Reload(); err != nil {
		t.Fatal(err)
	}
	if got := l.Get(); got.SSHAgent.Socket != "/run/b.sock" || got.FileEventsMaxWatches() != 100 {
		t.Fatalf("after reload: socket %q, max watches %d", got.SSHAgent.Socket, got.FileEventsMaxWatches())
	}
	if err := os.WriteFile(p, []byte("ssh_agent:\n  socket: c.sock\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := l.Reload(); err == nil {
		t.Fatal("no error for a relative socket")
	}
	if got := l.Get(); got.SSHAgent.Socket != "/run/b.sock" || got.FileEventsMaxWatches() != 100 {
		t.Fatalf("a bad reload changed the settings: socket %q, max watches %d", got.SSHAgent.Socket, got.FileEventsMaxWatches())
	}
}

// SetApprovals keeps the other keys of the file.
func TestSetApprovalsKeepsNewKeys(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.yaml")
	in := "backend: microvm\nmicrovm:\n  kernel_path: /opt/Image # dev\nssh_agent:\n  socket: /run/a.sock\nfile_events:\n  enabled: false\n  max_watches: 4096\n"
	if err := os.WriteFile(p, []byte(in), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := NewLive(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.SetApprovals(true, time.Minute); err != nil {
		t.Fatal(err)
	}
	s, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if s.Backend != "microvm" || s.MicroVM.KernelPath != "/opt/Image" || s.SSHAgent.Socket != "/run/a.sock" ||
		s.FileEventsEnabled() || s.FileEventsMaxWatches() != 4096 || !s.Approvals.Enabled {
		t.Fatalf("bad settings after SetApprovals: %+v", s)
	}
	if data, _ := os.ReadFile(p); !strings.Contains(string(data), "# dev") {
		t.Fatalf("comment lost:\n%s", data)
	}
}

func TestSetApprovalsKeepsComments(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.yaml")
	os.WriteFile(p, []byte("# my settings\nbackend: gvisor # pinned\n"), 0o600)
	l, err := NewLive(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.SetApprovals(true, 45*time.Second); err != nil {
		t.Fatal(err)
	}
	got := l.Get()
	if !got.Approvals.Enabled || got.Approvals.Timeout.D() != 45*time.Second || got.Backend != "gvisor" {
		t.Fatalf("bad settings %+v", got)
	}
	data, _ := os.ReadFile(p)
	if !strings.Contains(string(data), "# my settings") || !strings.Contains(string(data), "# pinned") {
		t.Fatalf("comments lost:\n%s", data)
	}
}

// templates.base_image: a short name, a registry reference, or empty for
// the default of the build.
func TestTemplatesBaseImage(t *testing.T) {
	for _, tc := range []struct {
		in, want, err string
	}{
		{"", "ghcr.io/itbm-labs/sandpit/base:1-docker", ""},
		{"templates:\n", "ghcr.io/itbm-labs/sandpit/base:1-docker", ""},
		{"templates:\n  base_image: \"\"\n", "ghcr.io/itbm-labs/sandpit/base:1-docker", ""},
		{"templates:\n  base_image: slim\n", "ghcr.io/itbm-labs/sandpit/base:1-slim", ""},
		{"templates:\n  base_image: docker\n", "ghcr.io/itbm-labs/sandpit/base:1-docker", ""},
		{"templates:\n  base_image: full\n", "ghcr.io/itbm-labs/sandpit/base:1", ""},
		{"templates:\n  base_image: docker:latest\n", "docker:latest", ""},
		{"templates:\n  base_image: registry.example.com/sandpit/base:1\n", "registry.example.com/sandpit/base:1", ""},
		{"templates:\n  base_image: localhost:5000/base@sha256:" + strings.Repeat("a", 64) + "\n", "localhost:5000/base@sha256:" + strings.Repeat("a", 64), ""},
		{"templates:\n  base_image: Bad/Name:1\n", "", "templates.base_image: the base image reference \"Bad/Name:1\" is not valid"},
		{"templates:\n  base_image: oci-layout:/tmp/base\n", "", "templates.base_image: the base image reference \"oci-layout:/tmp/base\" is a local image"},
		{"templates:\n  base_image: sandpit.invalid/codex:0123456789ab\n", "", "is an official agent template"},
		{"templates:\n  base_image: [a]\n", "", "cannot unmarshal"},
	} {
		p := filepath.Join(t.TempDir(), "settings.yaml")
		if err := os.WriteFile(p, []byte(tc.in), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := Load(p)
		switch {
		case tc.err == "" && err != nil:
			t.Errorf("%q: %v", tc.in, err)
		case tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)):
			t.Errorf("%q: error %v, want %q", tc.in, err, tc.err)
		case tc.err == "" && s.BaseImage() != tc.want:
			t.Errorf("%q: BaseImage = %q, want %q", tc.in, s.BaseImage(), tc.want)
		}
	}
	if (Settings{}).BaseImage() != "ghcr.io/itbm-labs/sandpit/base:1-docker" {
		t.Errorf("zero settings: BaseImage = %q", (Settings{}).BaseImage())
	}
}

// templates.build_cache_size: 0, or at least 1GiB. A file with no value has
// the default.
func TestTemplatesBuildCacheSize(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int64
		err  string
	}{
		{"", 20 << 30, ""},
		{"templates:\n  build_cache_size: ~\n", 20 << 30, ""},
		{"templates:\n  base_image: registry.example.com/base:1\n", 20 << 30, ""},
		{"templates:\n  build_cache_size: 0\n", 0, ""},
		{"templates:\n  build_cache_size: 1GiB\n", 1 << 30, ""},
		{"templates:\n  build_cache_size: 512MiB\n", 0, "templates.build_cache_size must be 0 or at least 1GiB, not 512MiB"},
	} {
		p := filepath.Join(t.TempDir(), "settings.yaml")
		if err := os.WriteFile(p, []byte(tc.in), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := Load(p)
		switch {
		case tc.err == "" && (err != nil || s.BuildCacheMaxBytes() != tc.want):
			t.Errorf("%q: %d, %v, want %d", tc.in, s.BuildCacheMaxBytes(), err, tc.want)
		case tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)):
			t.Errorf("%q: error %v, want %q", tc.in, err, tc.err)
		}
	}
}

// The defaults of the oauth, mirror and new microvm keys, when the file
// does not set them.
func TestOAuthMirrorDefaults(t *testing.T) {
	for _, in := range []string{
		"",
		"backend: openvmm\n",
		"oauth:\nmirror:\nmicrovm:\n",
		"oauth: {}\nmirror: {}\nmicrovm: {}\n",
		"oauth:\n  browser_shim: ~\n  open_command: ~\nmirror:\n  enabled: ~\n  max_size: ~\n  host_credentials: ~\n",
		"microvm:\n  openvmm_path: \"\"\n  windows_appcontainer: ~\n",
	} {
		p := filepath.Join(t.TempDir(), "settings.yaml")
		if err := os.WriteFile(p, []byte(in), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := Load(p)
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		if s.OAuth.BrowserShim != nil || !s.BrowserShimEnabled() || s.OAuth.OpenCommand != nil {
			t.Errorf("%q: oauth %+v", in, s.OAuth)
		}
		if s.Mirror.Enabled != nil || !s.MirrorEnabled() || s.Mirror.HostCredentials != nil || !s.MirrorHostCredentials() {
			t.Errorf("%q: mirror %+v", in, s.Mirror)
		}
		if s.Mirror.MaxSize != 20<<30 || s.MirrorMaxBytes() != 20<<30 {
			t.Errorf("%q: mirror.max_size %d", in, s.Mirror.MaxSize)
		}
		if s.MicroVM.OpenVMMPath != "" || s.MicroVM.WindowsAppContainer != nil || s.WindowsAppContainerEnabled() {
			t.Errorf("%q: microvm %+v", in, s.MicroVM)
		}
	}
	if d := Defaults(); d.Mirror.MaxSize != DefaultMirrorSize || d.OAuth.OpenCommand != nil {
		t.Errorf("defaults: mirror %+v, oauth %+v", d.Mirror, d.OAuth)
	}
	// A Settings value that Load did not make has the same switches. Its
	// zero mirror.max_size means no cache.
	var zero Settings
	if !zero.DockerContainerCAEnabled() || !Defaults().DockerContainerCAEnabled() {
		t.Error("docker_container_ca is not on by default")
	}
	if !zero.HostTimeZoneEnabled() || !zero.AgentSetupEnabled("claude") || !zero.BrowserShimEnabled() || !zero.MirrorEnabled() || !zero.MirrorHostCredentials() || zero.WindowsAppContainerEnabled() || zero.AgentConfigShared() || zero.MirrorMaxBytes() != 0 {
		t.Errorf("zero settings: %v %v %v %v %v %d", zero.HostTimeZoneEnabled(), zero.BrowserShimEnabled(), zero.MirrorEnabled(), zero.MirrorHostCredentials(), zero.WindowsAppContainerEnabled(), zero.MirrorMaxBytes())
	}
}

func TestOAuthMirrorKeys(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		want func(Settings) bool
		err  string
	}{
		{"container CA off", "docker_container_ca: false\n",
			func(s Settings) bool { return !s.DockerContainerCAEnabled() && s.DockerEnabled() }, ""},
		{"no auto publish", "backend: auto\n",
			func(s Settings) bool { return s.AutoPublishPorts() == AutoPublishOff }, ""},
		{"auto publish on", "ports:\n  auto_publish: on\n",
			func(s Settings) bool { return s.AutoPublishPorts() == AutoPublishOn }, ""},
		{"auto publish off", "ports:\n  auto_publish: \"off\"\n",
			func(s Settings) bool { return s.AutoPublishPorts() == AutoPublishOff }, ""},
		{"auto publish ask", "ports:\n  auto_publish: ask\n",
			func(s Settings) bool { return s.AutoPublishPorts() == AutoPublishAsk }, ""},
		{"bad auto publish", "ports:\n  auto_publish: yes please\n", nil, "ports.auto_publish must be off, ask or on"},
		{"host time zone off", "host_time_zone: false\n",
			func(s Settings) bool { return !s.HostTimeZoneEnabled() }, ""},
		{"host time zone on", "host_time_zone: true\n",
			func(s Settings) bool { return s.HostTimeZone != nil && s.HostTimeZoneEnabled() }, ""},
		{"agent setup off for one agent", "agent_setup:\n  claude: false\n",
			func(s Settings) bool { return !s.AgentSetupEnabled("claude") && s.AgentSetupEnabled("codex") }, ""},
		{"agent setup on for one agent", "agent_setup: {\"*\": false, codex: true}\n",
			func(s Settings) bool { return !s.AgentSetupEnabled("claude") && s.AgentSetupEnabled("codex") }, ""},
		{"agent setup of no agent", "agent_setup: {claud: false}\n", nil, `agent_setup: "claud" is not an agent; use one of antigravity, claude, `},
		{"agent config", "agent_config: share\n",
			func(s Settings) bool { return s.AgentConfigShared() }, ""},
		{"agent config off", "agent_config: off\n",
			func(s Settings) bool { return !s.AgentConfigShared() && s.AgentConfig == AgentConfigOff }, ""},
		{"agent config with a bad value", "agent_config: true\n", nil, `agent_config must be share or off, not "true"`},
		{"browser shim off", "oauth:\n  browser_shim: false\n",
			func(s Settings) bool { return !s.BrowserShimEnabled() }, ""},
		{"browser shim on", "oauth:\n  browser_shim: true\n",
			func(s Settings) bool { return s.OAuth.BrowserShim != nil && s.BrowserShimEnabled() }, ""},
		{"open command", "oauth:\n  open_command: [/usr/bin/firefox, --new-window]\n",
			func(s Settings) bool {
				return slices.Equal(s.OAuth.OpenCommand, []string{"/usr/bin/firefox", "--new-window"})
			}, ""},
		{"open command with no arguments", "oauth:\n  open_command:\n    - /usr/bin/xdg-open\n",
			func(s Settings) bool { return slices.Equal(s.OAuth.OpenCommand, []string{"/usr/bin/xdg-open"}) }, ""},
		{"empty open command", "oauth:\n  open_command: []\n",
			func(s Settings) bool { return len(s.OAuth.OpenCommand) == 0 }, ""},
		{"mirror off", "mirror:\n  enabled: false\n",
			func(s Settings) bool {
				return !s.MirrorEnabled() && s.MirrorMaxBytes() == 20<<30 && s.MirrorHostCredentials()
			}, ""},
		{"no mirror cache", "mirror:\n  max_size: 0\n",
			func(s Settings) bool { return s.MirrorMaxBytes() == 0 && s.MirrorEnabled() }, ""},
		{"lowest mirror size", "mirror:\n  max_size: 1GiB\n",
			func(s Settings) bool { return s.MirrorMaxBytes() == 1<<30 }, ""},
		{"lowest mirror size in bytes", "mirror:\n  max_size: 1073741824\n",
			func(s Settings) bool { return s.MirrorMaxBytes() == 1<<30 }, ""},
		{"large mirror", "mirror:\n  max_size: 2t\n",
			func(s Settings) bool { return s.MirrorMaxBytes() == 2<<40 }, ""},
		{"no host credentials", "mirror:\n  host_credentials: false\n",
			func(s Settings) bool { return !s.MirrorHostCredentials() && s.MirrorEnabled() }, ""},
		{"openvmm path", "microvm:\n  openvmm_path: /opt/openvmm/openvmm.exe\n",
			func(s Settings) bool { return s.MicroVM.OpenVMMPath == "/opt/openvmm/openvmm.exe" }, ""},
		{"appcontainer on", "microvm:\n  windows_appcontainer: true\n",
			func(s Settings) bool { return s.WindowsAppContainerEnabled() }, ""},
		{"appcontainer off", "microvm:\n  windows_appcontainer: false\n",
			func(s Settings) bool { return s.MicroVM.WindowsAppContainer != nil && !s.WindowsAppContainerEnabled() }, ""},
		{"relative open command", "oauth:\n  open_command: [firefox, --new-window]\n", nil,
			`oauth.open_command must start with an absolute path, not "firefox"; the daemon runs the command with no shell`},
		{"home open command", "oauth:\n  open_command: [~/bin/open]\n", nil, `oauth.open_command must start with an absolute path, not "~/bin/open"`},
		{"empty program", "oauth:\n  open_command: [\"\", /usr/bin/firefox]\n", nil, `oauth.open_command must start with an absolute path, not ""`},
		{"open command text", "oauth:\n  open_command: /usr/bin/firefox %s\n", nil, "cannot unmarshal"},
		{"browser shim text", "oauth:\n  browser_shim: maybe\n", nil, "cannot unmarshal"},
		{"small mirror", "mirror:\n  max_size: 512MiB\n", nil, "mirror.max_size must be 0 or at least 1GiB, not 512MiB"},
		{"tiny mirror", "mirror:\n  max_size: 1\n", nil, "mirror.max_size must be 0 or at least 1GiB, not 1"},
		{"mirror size just too small", "mirror:\n  max_size: 1073741823\n", nil, "mirror.max_size must be 0 or at least 1GiB, not 1073741823"},
		{"negative mirror", "mirror:\n  max_size: -1g\n", nil, `bad size "-1g"`},
		{"mirror size text", "mirror:\n  max_size: lots\n", nil, `line 2: bad size "lots"; use for example 512MiB or 4GiB`},
		{"mirror enabled text", "mirror:\n  enabled: sometimes\n", nil, "cannot unmarshal"},
		{"relative openvmm", "microvm:\n  openvmm_path: openvmm.exe\n", nil,
			`microvm.openvmm_path must be an absolute path, not "openvmm.exe"; the daemon does not expand ~ or variables`},
		{"appcontainer text", "microvm:\n  windows_appcontainer: yes please\n", nil, "cannot unmarshal"},
	} {
		p := filepath.Join(t.TempDir(), "settings.yaml")
		if err := os.WriteFile(p, []byte(tc.in), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := Load(p)
		if tc.err != "" {
			var fe *FileError
			if err == nil || !errors.As(err, &fe) || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s: error %v, want a *FileError with %q", tc.name, err, tc.err)
			}
			if s.OAuth.OpenCommand != nil || s.MirrorMaxBytes() != DefaultMirrorSize || s.MicroVM.OpenVMMPath != "" {
				t.Errorf("%s: an error gives the defaults, not %+v", tc.name, s)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if !tc.want(s) {
			t.Errorf("%s: bad settings %+v", tc.name, s)
		}
	}
	// A negative size does not come from a file, but Validate refuses it.
	s := Defaults()
	s.Mirror.MaxSize = -1 << 30
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "mirror.max_size must be 0 or at least 1GiB, not -1GiB") {
		t.Errorf("negative mirror.max_size: %v", err)
	}
}

func TestFormatSize(t *testing.T) {
	for in, want := range map[int64]string{
		0: "0", 1: "1", 1000: "1000", 1024: "1KiB", 1536: "1536", 512 << 20: "512MiB",
		4 << 30: "4GiB", 4<<30 + 512<<20: "4608MiB", 1 << 40: "1TiB", 3 << 40: "3TiB", 1 << 50: "1024TiB",
		-1024: "-1KiB",
	} {
		got := formatSize(in)
		if got != want {
			t.Errorf("formatSize(%d) = %q, want %q", in, got, want)
		}
		if in < 0 {
			continue
		}
		if back, err := ParseByteSize(got); err != nil || back != in {
			t.Errorf("ParseByteSize(%q) = %d, %v; want %d", got, back, err, in)
		}
	}
}

// loadText writes in to a settings file and loads it.
func loadText(t *testing.T, in string) (Settings, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "settings.yaml")
	if err := os.WriteFile(p, []byte(in), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(p)
}

// keyCase is a row of the tables of the new keys: a valid file and a
// check of the result, or a file with an error and a part of the error.
type keyCase struct {
	name string
	in   string
	want func(Settings) bool
	err  string
}

// runKeyCases loads each case. A file with an error gives a *FileError
// and the defaults.
func runKeyCases(t *testing.T, cases []keyCase) {
	t.Helper()
	for _, tc := range cases {
		s, err := loadText(t, tc.in)
		if tc.err != "" {
			var fe *FileError
			if err == nil || !errors.As(err, &fe) || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("%s: error %v, want a *FileError with %q", tc.name, err, tc.err)
			}
			if !reflect.DeepEqual(s, Defaults()) {
				t.Errorf("%s: an error gives the defaults, not %+v", tc.name, s)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if !tc.want(s) {
			t.Errorf("%s: bad settings %+v", tc.name, s)
		}
	}
}

// The defaults of the remote, mcp, event_sinks, credentials,
// credential_helpers and drivers keys, when the file does not set them.
func TestRemoteMCPSinkHelperDefaults(t *testing.T) {
	for _, in := range []string{
		"",
		"backend: gvisor\n",
		"remote:\nmcp:\nevent_sinks:\ncredentials:\ncredential_helpers:\ndrivers:\n",
		"remote: {}\nmcp: {}\nevent_sinks: []\ncredentials: {}\ncredential_helpers: {}\ndrivers: {}\n",
		"remote:\n  ssh: ~\n  tls: ~\n  http: ~\nmcp:\n  gateway: ~\n  call_timeout: ~\n  max_result: ~\n  helper:\n    resources: ~\n    idle_timeout: ~\n",
		"mcp:\n  helper: {}\ncredentials:\n  rate_limits: {}\ncredential_helpers:\n  dirs: []\n  timeout: ~\n  cache_ttl: ~\n  pass_env: []\ndrivers:\n  plugins: []\n",
	} {
		s, err := loadText(t, in)
		if err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		if s.Remote.SSH != nil || !s.RemoteSSHEnabled() || !s.Remote.TLS.Equal(RemoteTLS{}) || s.Remote.HTTP != (RemoteHTTP{}) {
			t.Errorf("%q: remote %+v", in, s.Remote)
		}
		if s.MCP.Gateway != nil || !s.MCPGatewayEnabled() || s.MCPCallTimeout() != time.Minute || s.MCPMaxResult() != 4<<20 {
			t.Errorf("%q: mcp %+v", in, s.MCP)
		}
		if s.MCP.Helper.Resources != (Resources{CPUs: 1, Memory: 512 << 20}) || s.MCP.Helper.IdleTimeout != nil || s.MCPHelperIdleTimeout() != 10*time.Minute {
			t.Errorf("%q: mcp.helper %+v", in, s.MCP.Helper)
		}
		if len(s.EventSinks) != 0 || len(s.Credentials.RateLimits) != 0 || len(s.Drivers.Plugins) != 0 {
			t.Errorf("%q: sinks %v, rate limits %v, plug-ins %v", in, s.EventSinks, s.Credentials.RateLimits, s.Drivers.Plugins)
		}
		if _, ok := s.CredentialRateLimit("anthropic"); ok {
			t.Errorf("%q: a rate limit with no rate_limits", in)
		}
		h := s.CredentialHelpers
		if len(h.Dirs) != 0 || len(h.PassEnv) != 0 || h.CacheTTL != nil || s.CredentialHelperTimeout() != 10*time.Second || s.CredentialHelperCacheTTL() != 5*time.Minute {
			t.Errorf("%q: credential_helpers %+v", in, h)
		}
	}
	// A Settings value that Load did not make has the same effective
	// values, except the helper resources: zero means the values of the
	// resources key.
	var zero Settings
	if !zero.RemoteSSHEnabled() || !zero.MCPGatewayEnabled() || zero.MCPCallTimeout() != DefaultMCPCallTimeout ||
		zero.MCPMaxResult() != DefaultMCPMaxResult || zero.MCPHelperIdleTimeout() != DefaultMCPIdleTimeout ||
		zero.CredentialHelperTimeout() != DefaultHelperTimeout || zero.CredentialHelperCacheTTL() != DefaultHelperCacheTTL {
		t.Errorf("zero settings: %v %v %v %v %v %v %v", zero.RemoteSSHEnabled(), zero.MCPGatewayEnabled(), zero.MCPCallTimeout(),
			zero.MCPMaxResult(), zero.MCPHelperIdleTimeout(), zero.CredentialHelperTimeout(), zero.CredentialHelperCacheTTL())
	}
	if err := Defaults().Validate(); err != nil {
		t.Errorf("defaults: %v", err)
	}
}

func TestRemoteKeys(t *testing.T) {
	runKeyCases(t, []keyCase{
		{"ssh off", "remote:\n  ssh: false\n", func(s Settings) bool { return !s.RemoteSSHEnabled() }, ""},
		{"ssh on", "remote:\n  ssh: true\n", func(s Settings) bool { return s.Remote.SSH != nil && s.RemoteSSHEnabled() }, ""},
		{"all addresses", "remote:\n  tls:\n    listen: 0.0.0.0:7443\n", func(s Settings) bool { return s.Remote.TLS.Listen == "0.0.0.0:7443" }, ""},
		{"empty host", "remote:\n  tls:\n    listen: \":7443\"\n", func(s Settings) bool { return s.Remote.TLS.Listen == ":7443" }, ""},
		{"IPv6 loopback", "remote:\n  tls:\n    listen: \"[::1]:7443\"\n", func(s Settings) bool { return s.Remote.TLS.Listen == "[::1]:7443" }, ""},
		{"IPv6 any", "remote:\n  tls:\n    listen: \"[::]:1\"\n", func(s Settings) bool { return s.Remote.TLS.Listen == "[::]:1" }, ""},
		{"host name", "remote:\n  tls:\n    listen: build-1.example.com:65535\n", func(s Settings) bool { return s.Remote.TLS.Listen == "build-1.example.com:65535" }, ""},
		{"names", "remote:\n  tls:\n    names: [build.example.com, 192.0.2.10, \"2001:db8::1\", localhost]\n",
			func(s Settings) bool {
				return slices.Equal(s.Remote.TLS.Names, []string{"build.example.com", "192.0.2.10", "2001:db8::1", "localhost"})
			}, ""},
		{"own files", "remote:\n  tls:\n    cert_file: /etc/sandpit/server.pem\n    key_file: /etc/sandpit/server.key\n    client_ca_file: /etc/sandpit/clients.pem\n",
			func(s Settings) bool {
				return s.Remote.TLS.Equal(RemoteTLS{CertFile: "/etc/sandpit/server.pem", KeyFile: "/etc/sandpit/server.key", ClientCAFile: "/etc/sandpit/clients.pem"})
			}, ""},
		{"own client CA only", "remote:\n  tls:\n    client_ca_file: /etc/sandpit/clients.pem\n", func(s Settings) bool { return s.Remote.TLS.ClientCAFile != "" }, ""},
		{"no port", "remote:\n  tls:\n    listen: 0.0.0.0\n", nil, `remote.tls.listen must be host:port, not "0.0.0.0", for example 0.0.0.0:7443`},
		{"port 0", "remote:\n  tls:\n    listen: 127.0.0.1:0\n", nil, `remote.tls.listen must have a port from 1 to 65535, not "0"`},
		{"big port", "remote:\n  tls:\n    listen: 127.0.0.1:65536\n", nil, "must have a port from 1 to 65535"},
		{"named port", "remote:\n  tls:\n    listen: 127.0.0.1:https\n", nil, "must have a port from 1 to 65535"},
		{"bad host", "remote:\n  tls:\n    listen: bad_host:7443\n", nil, `remote.tls.listen must have an IP address or a DNS name as the host, not "bad_host"`},
		{"bad IP", "remote:\n  tls:\n    listen: 300.1.1.1:7443\n", nil, "must have an IP address or a DNS name"},
		{"IPv6 with no brackets", "remote:\n  tls:\n    listen: \"::1:7443\"\n", nil, "remote.tls.listen must be host:port"},
		{"URL", "remote:\n  tls:\n    listen: tcp://0.0.0.0:7443\n", nil, "remote.tls.listen must be host:port"},
		{"bad name", "remote:\n  tls:\n    names: [ok.example.com, -bad.example.com]\n", nil, `remote.tls.names[1] must be a DNS name or an IP address, not "-bad.example.com"`},
		{"wildcard name", "remote:\n  tls:\n    names: [\"*.example.com\"]\n", nil, "remote.tls.names[0] must be a DNS name or an IP address"},
		{"IP with a zone", "remote:\n  tls:\n    names: [\"fe80::1%eth0\"]\n", nil, "remote.tls.names[0] must be a DNS name or an IP address"},
		{"bad IP name", "remote:\n  tls:\n    names: [10.0.0.256]\n", nil, "remote.tls.names[0] must be a DNS name or an IP address"},
		{"long label", "remote:\n  tls:\n    names: [" + strings.Repeat("a", 64) + ".example.com]\n", nil, "remote.tls.names[0] must be a DNS name"},
		{"too many names", "remote:\n  tls:\n    names: [" + strings.TrimSuffix(strings.Repeat("a.example.com,", 33), ",") + "]\n", nil, "remote.tls.names has 33 names; the limit is 32"},
		{"cert with no key", "remote:\n  tls:\n    cert_file: /etc/sandpit/server.pem\n", nil, "remote.tls.cert_file and remote.tls.key_file go together: set both or neither"},
		{"key with no cert", "remote:\n  tls:\n    key_file: /etc/sandpit/server.key\n", nil, "set both or neither"},
		{"relative cert", "remote:\n  tls:\n    cert_file: server.pem\n    key_file: /k\n", nil, `remote.tls.cert_file must be an absolute path, not "server.pem"`},
		{"home client CA", "remote:\n  tls:\n    client_ca_file: ~/ca.pem\n", nil, `remote.tls.client_ca_file must be an absolute path, not "~/ca.pem"; the daemon does not expand ~ or variables`},
		{"HTTP", "remote:\n  http:\n    listen: 127.0.0.1:7780\n", func(s Settings) bool { return s.Remote.HTTP.Listen == "127.0.0.1:7780" }, ""},
		{"HTTP on another loopback address", "remote:\n  http:\n    listen: 127.8.8.8:7780\n", func(s Settings) bool { return s.Remote.HTTP.Listen == "127.8.8.8:7780" }, ""},
		{"HTTP on IPv6", "remote:\n  http:\n    listen: \"[::1]:7780\"\n", func(s Settings) bool { return s.Remote.HTTP.Listen == "[::1]:7780" }, ""},
		{"HTTP empty", "remote:\n  http:\n    listen: \"\"\n", func(s Settings) bool { return s.Remote.HTTP.Listen == "" }, ""},
		{"HTTP on all addresses", "remote:\n  http:\n    listen: 0.0.0.0:7780\n", nil, `remote.http.listen must have a loopback address of this computer, for example 127.0.0.1:7780 or [::1]:7780, not "0.0.0.0:7780"`},
		{"HTTP on all IPv6 addresses", "remote:\n  http:\n    listen: \"[::]:7780\"\n", nil, "must have a loopback address"},
		{"HTTP with no host", "remote:\n  http:\n    listen: \":7780\"\n", nil, "must have a loopback address"},
		{"HTTP on a network address", "remote:\n  http:\n    listen: 192.0.2.7:7780\n", nil, "must have a loopback address"},
		{"HTTP with a name", "remote:\n  http:\n    listen: localhost:7780\n", nil, "must have a loopback address"},
		{"HTTP on a mapped address", "remote:\n  http:\n    listen: \"[::ffff:127.0.0.1]:7780\"\n", nil, "must have a loopback address"},
		{"HTTP with a zone", "remote:\n  http:\n    listen: \"[::1%lo]:7780\"\n", nil, "must have a loopback address"},
		{"HTTP with no port", "remote:\n  http:\n    listen: 127.0.0.1\n", nil, `remote.http.listen must be host:port, not "127.0.0.1", for example 127.0.0.1:7780`},
		{"HTTP on port 0", "remote:\n  http:\n    listen: 127.0.0.1:0\n", nil, "remote.http.listen must have a port from 1 to 65535"},
		{"HTTP as a URL", "remote:\n  http:\n    listen: http://127.0.0.1:7780\n", nil, "remote.http.listen must be host:port"},
		{"ssh text", "remote:\n  ssh: sometimes\n", nil, "cannot unmarshal"},
		{"names text", "remote:\n  tls:\n    names: build.example.com\n", nil, "cannot unmarshal"},
	})
}

func TestHookKeys(t *testing.T) {
	runKeyCases(t, []keyCase{
		{"lifecycle hooks", "hooks:\n  create: [/usr/local/bin/a]\n  start: [/home/me/bin/b, /c]\n  stop: [/d]\n",
			func(s Settings) bool {
				return slices.Equal(s.Hooks.Create, []string{"/usr/local/bin/a"}) && len(s.Hooks.Start) == 2 && s.Hooks.Stop[0] == "/d"
			}, ""},
		{"decision hooks", "decision_hooks:\n  - exec: /usr/local/bin/opa-check\n    timeout: 3s\n  - url: http://127.0.0.1:8181/v1/sandpit\n  - url: https://opa.example.com/v1/data?token=x\n",
			func(s Settings) bool {
				return len(s.DecisionHooks) == 3 && s.DecisionHooks[0].Timeout.D() == 3*time.Second
			}, ""},
		{"relative create hook", "hooks:\n  create: [notify.sh]\n", nil,
			`hooks.create[0] must be the absolute path of a program, not "notify.sh"; the daemon runs the hook with no shell and does not expand ~ or variables`},
		{"home start hook", "hooks:\n  start: [/ok, ~/bin/notify]\n", nil, `hooks.start[1] must be the absolute path of a program, not "~/bin/notify"`},
		{"variable stop hook", "hooks:\n  stop: [$HOME/bin/notify]\n", nil, `hooks.stop[0] must be the absolute path of a program`},
		{"empty hook", "hooks:\n  stop: [\"\"]\n", nil, `hooks.stop[0] must be the absolute path of a program, not ""`},
		{"command line hook", "hooks:\n  start: [\"notify-send started\"]\n", nil, `hooks.start[0] must be the absolute path of a program`},
		{"no exec or url", "decision_hooks:\n  - timeout: 2s\n", nil, "decision_hooks[0]: set exec or url"},
		{"exec and url", "decision_hooks:\n  - exec: /a\n    url: https://h.example.com\n", nil, "decision_hooks[0]: set exec or url"},
		{"relative exec", "decision_hooks:\n  - exec: /a\n  - exec: opa-check\n", nil,
			`decision_hooks[1].exec must be the absolute path of a program, not "opa-check"; the daemon runs the hook with no shell`},
		{"negative timeout", "decision_hooks:\n  - exec: /a\n    timeout: -1s\n", nil, "decision_hooks[0].timeout must not be negative"},
		{"url with no scheme", "decision_hooks:\n  - url: opa.example.com/v1\n", nil, "decision_hooks[0].url must be an http or https URL with a host"},
		{"file url", "decision_hooks:\n  - url: file:///etc/passwd\n", nil, "decision_hooks[0].url must be an http or https URL with a host"},
		{"url with no host", "decision_hooks:\n  - url: \"http:///v1\"\n", nil, "decision_hooks[0].url must be an http or https URL with a host"},
		{"opaque url", "decision_hooks:\n  - url: \"https:opa\"\n", nil, "decision_hooks[0].url must be an http or https URL with a host"},
		{"url with only a port", "decision_hooks:\n  - url: \"http://:8181/v1\"\n", nil, "decision_hooks[0].url must be an http or https URL with a host"},
		{"bad url", "decision_hooks:\n  - url: \"http://[::1\"\n", nil, "decision_hooks[0].url must be an http or https URL with a host"},
	})
	// The error does not hold the URL, because a URL can hold a token.
	_, err := loadText(t, "decision_hooks:\n  - url: ftp://user:secret-token@opa.example.com/x\n")
	if err == nil || strings.Contains(err.Error(), "secret-token") || strings.Contains(err.Error(), "opa.example.com") {
		t.Errorf("error %v", err)
	}
}

func TestMCPKeys(t *testing.T) {
	runKeyCases(t, []keyCase{
		{"gateway off", "mcp:\n  gateway: false\n", func(s Settings) bool { return !s.MCPGatewayEnabled() }, ""},
		{"shortest call", "mcp:\n  call_timeout: 1s\n", func(s Settings) bool { return s.MCPCallTimeout() == time.Second }, ""},
		{"longest call", "mcp:\n  call_timeout: 10m\n", func(s Settings) bool { return s.MCPCallTimeout() == 10*time.Minute }, ""},
		{"call in seconds", "mcp:\n  call_timeout: 90\n", func(s Settings) bool { return s.MCPCallTimeout() == 90*time.Second }, ""},
		{"smallest result", "mcp:\n  max_result: 1KiB\n", func(s Settings) bool { return s.MCPMaxResult() == 1<<10 }, ""},
		{"largest result", "mcp:\n  max_result: 32MiB\n", func(s Settings) bool { return s.MCPMaxResult() == 32<<20 }, ""},
		{"helper resources", "mcp:\n  helper:\n    resources:\n      cpus: 2\n",
			func(s Settings) bool { return s.MCP.Helper.Resources == Resources{CPUs: 2, Memory: 512 << 20} }, ""},
		{"helper resources of the sandbox", "mcp:\n  helper:\n    resources:\n      cpus: 0\n      memory: 0\n      disk: 8GiB\n",
			func(s Settings) bool { return s.MCP.Helper.Resources == Resources{Disk: 8 << 30} }, ""},
		{"no idle stop", "mcp:\n  helper:\n    idle_timeout: 0s\n",
			func(s Settings) bool { return s.MCP.Helper.IdleTimeout != nil && s.MCPHelperIdleTimeout() == 0 }, ""},
		{"no idle stop as a number", "mcp:\n  helper:\n    idle_timeout: 0\n", func(s Settings) bool { return s.MCPHelperIdleTimeout() == 0 }, ""},
		{"shortest idle", "mcp:\n  helper:\n    idle_timeout: 1m\n", func(s Settings) bool { return s.MCPHelperIdleTimeout() == time.Minute }, ""},
		{"longest idle", "mcp:\n  helper:\n    idle_timeout: 24h\n", func(s Settings) bool { return s.MCPHelperIdleTimeout() == 24*time.Hour }, ""},
		{"zero call", "mcp:\n  call_timeout: 0s\n", nil, "mcp.call_timeout must be from 1s to 10m0s, not 0s"},
		{"short call", "mcp:\n  call_timeout: 999ms\n", nil, "mcp.call_timeout must be from 1s to 10m0s, not 999ms"},
		{"long call", "mcp:\n  call_timeout: 11m\n", nil, "mcp.call_timeout must be from 1s to 10m0s, not 11m0s"},
		{"negative call", "mcp:\n  call_timeout: -1s\n", nil, "mcp.call_timeout must be from 1s to 10m0s"},
		{"zero result", "mcp:\n  max_result: 0\n", nil, "mcp.max_result must be from 1KiB to 32MiB, not 0"},
		{"small result", "mcp:\n  max_result: 1023\n", nil, "mcp.max_result must be from 1KiB to 32MiB, not 1023"},
		{"large result", "mcp:\n  max_result: 33MiB\n", nil, "mcp.max_result must be from 1KiB to 32MiB, not 33MiB"},
		{"negative helper", "mcp:\n  helper:\n    resources:\n      cpus: -1\n", nil, "mcp.helper.resources must not be negative"},
		{"short idle", "mcp:\n  helper:\n    idle_timeout: 59s\n", nil, "mcp.helper.idle_timeout must be 0 or from 1m0s to 24h0m0s, not 59s"},
		{"long idle", "mcp:\n  helper:\n    idle_timeout: 25h\n", nil, "mcp.helper.idle_timeout must be 0 or from 1m0s to 24h0m0s, not 25h0m0s"},
		{"negative idle", "mcp:\n  helper:\n    idle_timeout: -1m\n", nil, "mcp.helper.idle_timeout must be 0 or from"},
		{"gateway text", "mcp:\n  gateway: maybe\n", nil, "cannot unmarshal"},
		{"call text", "mcp:\n  call_timeout: soon\n", nil, `line 2: bad duration "soon"; use for example 30s, 2m or 1h`},
		// 18446744075 seconds wrap around to 1.29 seconds in a
		// time.Duration: the number must not pass the range check.
		{"call in too many seconds", "mcp:\n  call_timeout: 18446744075\n", nil, `bad duration "18446744075": use at most 9223372036 seconds`},
		{"call in too few seconds", "mcp:\n  call_timeout: -9223372037\n", nil, `bad duration "-9223372037"`},
	})
}

// A number of seconds up to the limit of a time.Duration is a duration;
// a larger number is an error, also for the keys that existed before.
func TestDurationSeconds(t *testing.T) {
	var d Duration
	if err := yaml.Unmarshal([]byte("9223372036"), &d); err != nil || d.D() != 9223372036*time.Second {
		t.Errorf("largest number: %v, %v", d.D(), err)
	}
	if err := yaml.Unmarshal([]byte("9223372037"), &d); err == nil {
		t.Errorf("no error for a number above the limit: %v", d.D())
	}
	if _, err := loadText(t, "approvals:\n  timeout: 18446744104\n"); err == nil || !strings.Contains(err.Error(), "bad duration") {
		t.Errorf("approvals.timeout: %v", err)
	}
}

func TestEventSinkKeys(t *testing.T) {
	sink := func(fields string) string {
		return "event_sinks:\n  - " + strings.ReplaceAll(fields, "\n", "\n    ") + "\n"
	}
	runSinkCases(t, []keyCase{
		{"jsonl", sink("name: local\ntype: jsonl\npath: /var/log/sandpit.jsonl"),
			func(s Settings) bool {
				e := s.EventSinks[0]
				return len(s.EventSinks) == 1 && e.Name == "local" && e.Path == "/var/log/sandpit.jsonl" && e.RecordFormat() == "sandpit" &&
					e.QueueSize() == 10000 && e.OTLPProtocol() == "" && e.SyslogNetwork() == ""
			}, ""},
		{"jsonl with all common keys", sink("name: a-1\ntype: jsonl\npath: /l\nformat: ocsf\ntypes: [network.decision, alert, approval.resolved, port.state]\nqueue: 100"),
			func(s Settings) bool {
				e := s.EventSinks[0]
				return e.RecordFormat() == "ocsf" && len(e.Types) == 4 && e.QueueSize() == 100
			}, ""},
		{"local syslog", sink("name: syslog\ntype: syslog"),
			func(s Settings) bool {
				return s.EventSinks[0].SyslogNetwork() == "unix" && s.EventSinks[0].Address == ""
			}, ""},
		{"syslog socket", sink("name: s\ntype: syslog\nnetwork: unix\naddress: /dev/log"),
			func(s Settings) bool { return s.EventSinks[0].Address == "/dev/log" }, ""},
		{"syslog udp", sink("name: s\ntype: syslog\nnetwork: udp\naddress: 192.0.2.1:514"),
			func(s Settings) bool { return s.EventSinks[0].SyslogNetwork() == "udp" }, ""},
		{"syslog tls", sink("name: s\ntype: syslog\nnetwork: tls\naddress: siem.example.com:6514\ntls_ca_file: /etc/ssl/siem.pem\nqueue: 100000"),
			func(s Settings) bool {
				return s.EventSinks[0].TLSCAFile == "/etc/ssl/siem.pem" && s.EventSinks[0].QueueSize() == 100000
			}, ""},
		{"otlp", sink("name: otel\ntype: otlp\nendpoint: https://otel.example.com:4318/v1/logs"),
			func(s Settings) bool { return s.EventSinks[0].OTLPProtocol() == "http/protobuf" }, ""},
		{"otlp json", sink("name: otel\ntype: otlp\nprotocol: http/json\nendpoint: http://127.0.0.1:4318/v1/logs\ntls_ca_file: /ca.pem"),
			func(s Settings) bool { return s.EventSinks[0].OTLPProtocol() == "http/json" }, ""},
		{"otlp grpc", sink("name: otel\ntype: otlp\nprotocol: grpc\nendpoint: https://otel.example.com:4317"),
			func(s Settings) bool { return s.EventSinks[0].OTLPProtocol() == "grpc" }, ""},
		{"otlp grpc with a slash", sink("name: otel\ntype: otlp\nprotocol: grpc\nendpoint: http://[::1]:4317/"),
			func(s Settings) bool { return s.EventSinks[0].Endpoint == "http://[::1]:4317/" }, ""},
		{"http to localhost", sink("name: hook\ntype: http\nendpoint: http://localhost:8080/ingest?source=sandpit"),
			func(s Settings) bool { return s.EventSinks[0].Type == "http" }, ""},
		{"http to 127.0.0.2", sink("name: hook\ntype: http\nendpoint: http://127.0.0.2/ingest"),
			func(s Settings) bool { return s.EventSinks[0].Type == "http" }, ""},
		{"two sinks", "event_sinks:\n  - {name: a, type: jsonl, path: /a}\n  - {name: b, type: http, endpoint: \"https://h.example.com/\"}\n",
			func(s Settings) bool { return len(s.EventSinks) == 2 }, ""},
		{"no name", sink("type: jsonl\npath: /l"), nil, `event_sinks[0]: name must be 1 to 32 lower case letters, digits and "-", not ""`},
		{"capital name", sink("name: Local\ntype: jsonl\npath: /l"), nil, `name must be 1 to 32 lower case letters, digits and "-", not "Local"`},
		{"long name", sink("name: " + strings.Repeat("a", 33) + "\ntype: jsonl\npath: /l"), nil, "name must be 1 to 32"},
		{"same name", "event_sinks:\n  - {name: a, type: jsonl, path: /a}\n  - {name: a, type: jsonl, path: /b}\n", nil,
			`event_sinks[1]: the name "a" is also the name of an earlier sink; give each sink a different name`},
		{"no type", sink("name: a"), nil, `event_sinks[0]: type must be jsonl, syslog, otlp or http, not ""`},
		{"bad type", sink("name: a\ntype: kafka"), nil, `type must be jsonl, syslog, otlp or http, not "kafka"`},
		{"bad format", sink("name: a\ntype: jsonl\npath: /l\nformat: cef"), nil, `format must be sandpit or ocsf, not "cef"`},
		{"bad event type", sink("name: a\ntype: jsonl\npath: /l\ntypes: [alert, Network.Decision]"), nil, `types[1] must be an event type such as network.decision or alert, not "Network.Decision"`},
		{"event type with two dots", sink("name: a\ntype: jsonl\npath: /l\ntypes: [network..decision]"), nil, "types[0] must be an event type"},
		{"empty event type", sink("name: a\ntype: jsonl\npath: /l\ntypes: [\"\"]"), nil, "types[0] must be an event type"},
		{"too many types", sink("name: a\ntype: jsonl\npath: /l\ntypes: [" + strings.TrimSuffix(strings.Repeat("alert,", 65), ",") + "]"), nil, "types has 65 event types; the limit is 64"},
		{"small queue", sink("name: a\ntype: jsonl\npath: /l\nqueue: 99"), nil, "queue must be 0 or from 100 to 100000, not 99"},
		{"large queue", sink("name: a\ntype: jsonl\npath: /l\nqueue: 100001"), nil, "queue must be 0 or from 100 to 100000, not 100001"},
		{"jsonl with no path", sink("name: a\ntype: jsonl"), nil, "a sink of type jsonl needs path, the absolute path of the file"},
		{"relative path", sink("name: a\ntype: jsonl\npath: events.jsonl"), nil, `path must be an absolute path, not "events.jsonl"`},
		{"jsonl endpoint", sink("name: a\ntype: jsonl\npath: /l\nendpoint: https://x.example.com/"), nil, "endpoint does not apply to a sink of type jsonl; remove it"},
		{"jsonl protocol", sink("name: a\ntype: jsonl\npath: /l\nprotocol: grpc"), nil, "protocol does not apply to a sink of type jsonl"},
		{"jsonl CA", sink("name: a\ntype: jsonl\npath: /l\ntls_ca_file: /ca.pem"), nil, "tls_ca_file does not apply to a sink of type jsonl"},
		{"syslog path", sink("name: a\ntype: syslog\npath: /l"), nil, "path does not apply to a sink of type syslog with network unix"},
		{"syslog CA with tcp", sink("name: a\ntype: syslog\nnetwork: tcp\naddress: h.example.com:514\ntls_ca_file: /ca.pem"), nil, "tls_ca_file does not apply to a sink of type syslog with network tcp"},
		{"bad syslog network", sink("name: a\ntype: syslog\nnetwork: tcp+tls"), nil, `network must be udp, tcp, tls or unix, not "tcp+tls"`},
		{"syslog with no address", sink("name: a\ntype: syslog\nnetwork: tcp"), nil, `address of a syslog sink with network tcp must be host:port, not ""`},
		{"syslog with no host", sink("name: a\ntype: syslog\nnetwork: udp\naddress: \":514\""), nil, "address of a syslog sink with network udp must have a host"},
		{"syslog URL", sink("name: a\ntype: syslog\nnetwork: tls\naddress: tcp+tls://siem:6514"), nil, "must be host:port"},
		{"relative syslog socket", sink("name: a\ntype: syslog\naddress: dev/log"), nil, `address of a syslog sink with network unix must be the absolute path of a socket, not "dev/log"`},
		{"http network", sink("name: a\ntype: http\nendpoint: https://h.example.com/\nnetwork: tcp"), nil, "network does not apply to a sink of type http"},
		{"http protocol", sink("name: a\ntype: http\nendpoint: https://h.example.com/\nprotocol: http/json"), nil, "protocol does not apply to a sink of type http"},
		{"bad protocol", sink("name: a\ntype: otlp\nendpoint: https://h.example.com/\nprotocol: thrift"), nil, `protocol must be http/protobuf, http/json or grpc, not "thrift"`},
		{"no endpoint", sink("name: a\ntype: otlp"), nil, "a sink of type otlp or http needs endpoint, the URL of the collector"},
		{"plain http", sink("name: a\ntype: http\nendpoint: http://collector.example.com/"), nil, "endpoint must start with https://; http:// is valid only for a loopback address"},
		{"plain http to a private address", sink("name: a\ntype: otlp\nendpoint: http://10.0.0.1:4318/"), nil, "http:// is valid only for a loopback address"},
		{"grpc scheme", sink("name: a\ntype: otlp\nprotocol: grpc\nendpoint: grpc://otel:4317"), nil, "endpoint must start with https://, or with http:// for a loopback address"},
		{"no scheme", sink("name: a\ntype: otlp\nendpoint: otel.example.com:4318"), nil, "endpoint"},
		{"grpc path", sink("name: a\ntype: otlp\nprotocol: grpc\nendpoint: https://otel.example.com:4317/v1/logs"), nil, "an otlp endpoint with protocol grpc has no path and no query"},
		{"grpc query", sink("name: a\ntype: otlp\nprotocol: grpc\nendpoint: https://otel.example.com:4317?x=1"), nil, "has no path and no query"},
		{"fragment", sink("name: a\ntype: http\nendpoint: https://h.example.com/#x"), nil, "endpoint must not have a fragment (#)"},
		{"port 0", sink("name: a\ntype: http\nendpoint: https://h.example.com:0/"), nil, "the port of endpoint must be a number from 1 to 65535"},
		{"long endpoint", sink("name: a\ntype: http\nendpoint: https://h.example.com/" + strings.Repeat("a", 2048)), nil, "endpoint has more than 2048 bytes"},
		{"relative CA", sink("name: a\ntype: http\nendpoint: https://h.example.com/\ntls_ca_file: ca.pem"), nil, `tls_ca_file must be an absolute path, not "ca.pem"`},
		{"too many sinks", "event_sinks:\n" + strings.Repeat("  - {name: a, type: jsonl, path: /a}\n", 17), nil, "event_sinks has 17 sinks; the limit is 16"},
		{"value of the wrong type", "event_sinks:\n  - {name: ok, type: syslog}\n  - {name: a, type: jsonl, path: /l, queue: hunter2}\n", nil, "event_sinks[1]: the entry at line 4 has a value of the wrong type"},
		{"entry that is not a map", "event_sinks: [hunter2]\n", nil, "event_sinks[0]: the entry at line 2 has a value of the wrong type"},
	})
	runKeyCases(t, []keyCase{
		{"sinks as a map", "event_sinks:\n  local: {type: jsonl}\n", nil, "cannot unmarshal"},
	})
}

// runSinkCases loads each case. An event sink with an error does not stop
// the load: the other settings apply, and ValidateEventSinks and SinkProblems
// give the error.
func runSinkCases(t *testing.T, cases []keyCase) {
	t.Helper()
	for _, tc := range cases {
		if tc.err == "" {
			runKeyCases(t, []keyCase{tc})
			continue
		}
		s, err := loadText(t, "approvals: {enabled: true}\n"+tc.in)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if !s.Approvals.Enabled {
			t.Errorf("%s: the other settings do not apply", tc.name)
		}
		err = ValidateEventSinks(s.EventSinks)
		if err == nil || !strings.Contains(err.Error(), tc.err) || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: error %v, want %q", tc.name, err, tc.err)
		}
		n := 0
		for _, p := range SinkProblems(s.EventSinks) {
			if p != nil {
				n++
			}
		}
		if n == 0 {
			t.Errorf("%s: SinkProblems gave no error", tc.name)
		}
	}
}

// The error of a bad endpoint does not hold the URL: a user name, a
// password or a token in it does not go to the daemon log.
func TestEventSinkEndpointErrorHidesURL(t *testing.T) {
	for _, ep := range []string{
		"https://user:hunter2@collector.example.com/v1/logs",
		"https://hunter2@collector.example.com/",
		"http://collector.example.com/v1/logs?token=hunter2",
		"https://collector.example.com/hunter2#hunter2",
		"ftp://collector.example.com/hunter2",
		"https://collector.example.com:hunter2/",
		"https://collector.example.com/\x00hunter2",
	} {
		s := Defaults()
		s.EventSinks = []EventSink{{Name: "a", Type: SinkOTLP, Endpoint: ep}}
		if err := SinkProblems(s.EventSinks)[0]; err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%q: SinkProblems: %v", ep, err)
		}
		// The organisation policy checks its sinks with the same
		// functions.
		if err := s.EventSinks[0].Validate(); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%q: EventSink.Validate: %v", ep, err)
		}
		if err := ValidateEventSinks(s.EventSinks); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%q: ValidateEventSinks: %v", ep, err)
		}
	}
}

// EventSink.Validate checks one sink, and ValidateEventSinks checks a
// list with the rules of the event_sinks key.
func TestValidateEventSinks(t *testing.T) {
	a := EventSink{Name: "a", Type: SinkJSONL, Path: "/a"}
	b := EventSink{Name: "b", Type: SinkOTLP, Protocol: OTLPGRPC, Endpoint: "https://otel.example.com:4317"}
	if err := a.Validate(); err != nil {
		t.Errorf("a: %v", err)
	}
	if err := ValidateEventSinks([]EventSink{a, b}); err != nil {
		t.Errorf("a and b: %v", err)
	}
	if err := ValidateEventSinks(nil); err != nil {
		t.Errorf("no sinks: %v", err)
	}
	if err := (EventSink{Name: "a", Type: SinkJSONL}).Validate(); err == nil || !strings.Contains(err.Error(), "needs path") {
		t.Errorf("no path: %v", err)
	}
	if err := ValidateEventSinks([]EventSink{a, b, a}); err == nil || !strings.Contains(err.Error(), `event_sinks[2]: the name "a" is also the name of an earlier sink`) {
		t.Errorf("same name: %v", err)
	}
	many := make([]EventSink, MaxEventSinks+1)
	if err := ValidateEventSinks(many); err == nil || !strings.Contains(err.Error(), "event_sinks has 17 sinks; the limit is 16") {
		t.Errorf("too many: %v", err)
	}
}

func TestRateLimitKeys(t *testing.T) {
	runKeyCases(t, []keyCase{
		{"limits", "credentials:\n  rate_limits:\n    anthropic: 600/m\n    my-token: 2/m\n    \"kit:npm-token\": 10/s\n    \"mcp:linear\": 1000/h\n    \"*\": 100/m\n",
			func(s Settings) bool {
				r := s.Credentials.RateLimits
				return len(r) == 5 && r["anthropic"] == RateLimit{600, time.Minute} && r["my-token"] == RateLimit{2, time.Minute} &&
					r["kit:npm-token"] == RateLimit{10, time.Second} && r["mcp:linear"] == RateLimit{1000, time.Hour} && r["*"] == RateLimit{100, time.Minute}
			}, ""},
		{"largest", "credentials:\n  rate_limits:\n    a: 999999/s\n", func(s Settings) bool { return s.Credentials.RateLimits["a"].N == 999999 }, ""},
		{"longest name", "credentials:\n  rate_limits:\n    " + strings.Repeat("a", 64) + ": 1/h\n", func(s Settings) bool { return len(s.Credentials.RateLimits) == 1 }, ""},
		{"long kit name", "credentials:\n  rate_limits:\n    kit:" + strings.Repeat("a", 60) + ": 1/h\n", func(s Settings) bool { return len(s.Credentials.RateLimits) == 1 }, ""},
		{"zero", "credentials:\n  rate_limits:\n    a: 0/s\n", nil, `bad rate limit "0/s"; use N/s, N/m or N/h with N from 1 to 999999, for example 100/m`},
		{"leading zero", "credentials:\n  rate_limits:\n    a: 01/s\n", nil, `line 3: bad rate limit "01/s"`},
		{"too large", "credentials:\n  rate_limits:\n    a: 1000000/s\n", nil, `bad rate limit "1000000/s"`},
		{"day", "credentials:\n  rate_limits:\n    a: 5/d\n", nil, `bad rate limit "5/d"`},
		{"long unit", "credentials:\n  rate_limits:\n    a: 5/min\n", nil, `bad rate limit "5/min"`},
		{"no unit", "credentials:\n  rate_limits:\n    a: 5\n", nil, `bad rate limit "5"`},
		{"spaces", "credentials:\n  rate_limits:\n    a: 5 / m\n", nil, `bad rate limit "5 / m"`},
		{"negative", "credentials:\n  rate_limits:\n    a: -5/m\n", nil, `bad rate limit "-5/m"`},
		{"map value", "credentials:\n  rate_limits:\n    a: {n: 5}\n", nil, "cannot unmarshal"},
		{"long name", "credentials:\n  rate_limits:\n    " + strings.Repeat("a", 65) + ": 1/h\n", nil, "is not a binding name"},
		{"empty kit name", "credentials:\n  rate_limits:\n    \"kit:\": 1/h\n", nil, `credentials.rate_limits: "kit:" is not a binding name`},
		{"other prefix", "credentials:\n  rate_limits:\n    \"svc:anthropic\": 1/h\n", nil, `"svc:anthropic" is not a binding name`},
		{"two stars", "credentials:\n  rate_limits:\n    \"**\": 1/h\n", nil, `"**" is not a binding name`},
		{"leading dot", "credentials:\n  rate_limits:\n    .a: 1/h\n", nil, `".a" is not a binding name`},
		{"space in name", "credentials:\n  rate_limits:\n    \"a b\": 1/h\n", nil, `"a b" is not a binding name`},
		{"too many", "credentials:\n  rate_limits:\n" + func() string {
			var b strings.Builder
			for i := range 257 {
				fmt.Fprintf(&b, "    b%d: 1/s\n", i)
			}
			return b.String()
		}(), nil, "credentials.rate_limits has 257 entries; the limit is 256"},
	})
	// A rate limit that a file cannot give does not pass Validate.
	s := Defaults()
	s.Credentials.RateLimits = map[string]RateLimit{"a": {N: 5, Per: time.Millisecond}}
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), `credentials.rate_limits["a"] must be N/s, N/m or N/h`) {
		t.Errorf("bad period: %v", err)
	}
}

func TestOwnKeyHosts(t *testing.T) {
	list := func(h ...string) string {
		return "credentials:\n  only_injected: true\n  own_key_hosts: [\"" + strings.Join(h, `", "`) + "\"]\n"
	}
	const bad = "must be a host name such as api.example.com, or *. or **. and a domain, not "
	runKeyCases(t, []keyCase{
		{"default", "{}", func(s Settings) bool {
			return !s.Credentials.OnlyInjected && len(s.Credentials.OwnKeyHosts) == 0
		}, ""},
		{"hosts", list("api.deepseek.com", "*.example.com", "**.openai.azure.com"), func(s Settings) bool {
			return s.Credentials.OnlyInjected && len(s.Credentials.OwnKeyHosts) == 3
		}, ""},
		{"URL", list("https://api.deepseek.com"), nil, "credentials.own_key_hosts[0] " + bad + `"https://api.deepseek.com"`},
		{"port", list("a.example", "b.example:443"), nil, "credentials.own_key_hosts[1] " + bad},
		{"empty", list(""), nil, bad},
		{"all hosts", list("**"), nil, bad},
		{"all hosts of a top domain", list("*.com"), nil, bad},
		{"wildcard in the middle", list("a.*.example.com"), nil, bad},
		{"too many", list(strings.Split(strings.Repeat("a.example,", MaxOwnKeyHosts)+"a.example", ",")...), nil, "credentials.own_key_hosts has 65 hosts; the limit is 64"},
	})
}

func TestOwnKeys(t *testing.T) {
	c := Credentials{OwnKeyHosts: []string{"API.example.com", "*.one.example", "**.many.example"}}
	if !c.OwnKeys("api.anthropic.com") {
		t.Error("the setting is off, but a sandbox cannot use its own keys")
	}
	c.OnlyInjected = true
	for host, want := range map[string]bool{
		"api.example.com":   true,
		"Api.Example.com.":  true,
		"x.api.example.com": false,
		"api.example.co":    false,
		"a.one.example":     true,
		"a.b.one.example":   false,
		"one.example":       false,
		".one.example":      false,
		"a.many.example":    true,
		"a.b.many.example":  true,
		"many.example":      false,
		"notmany.example":   false,
		"":                  false,
	} {
		if got := c.OwnKeys(host); got != want {
			t.Errorf("%q: %v, want %v", host, got, want)
		}
	}
}

func TestCredentialRateLimit(t *testing.T) {
	s, err := loadText(t, "credentials:\n  rate_limits:\n    anthropic: 600/m\n    \"*\": 100/m\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		binding string
		want    RateLimit
	}{
		{"anthropic", RateLimit{600, time.Minute}},
		{"openai", RateLimit{100, time.Minute}},
		{"kit:npm-token", RateLimit{100, time.Minute}},
	} {
		if got, ok := s.CredentialRateLimit(tc.binding); !ok || got != tc.want {
			t.Errorf("%s: %v %v, want %v", tc.binding, got, ok, tc.want)
		}
	}
	s, err = loadText(t, "credentials:\n  rate_limits:\n    anthropic: 1/s\n")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.CredentialRateLimit("openai"); ok {
		t.Error("a binding with no limit and no \"*\" has a limit")
	}
}

func TestParseRateLimit(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want RateLimit
	}{
		{"1/s", RateLimit{1, time.Second}},
		{"2/m", RateLimit{2, time.Minute}},
		{"100/h", RateLimit{100, time.Hour}},
		{"999999/m", RateLimit{999999, time.Minute}},
		{"10/s", RateLimit{10, time.Second}},
	} {
		got, err := ParseRateLimit(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("ParseRateLimit(%q) = %v, %v; want %v", tc.in, got, err, tc.want)
		}
		if got.String() != tc.in {
			t.Errorf("String of %q = %q", tc.in, got.String())
		}
	}
	for _, bad := range []string{"", "/", "1/", "/s", "0/s", "00/s", "1/S", "1/sec", "1/ms", "1/d", "1000000/s", "1.5/s", "+1/s", "1/s/s", " 1/s", "1/s ", "１/s", "1\x00/s"} {
		if r, err := ParseRateLimit(bad); err == nil {
			t.Errorf("ParseRateLimit(%q) = %v, want an error", bad, r)
		}
	}
	if (RateLimit{}).String() != "" || (RateLimit{N: 1, Per: 2 * time.Second}).String() != "" {
		t.Error("a rate limit that ParseRateLimit cannot give has a text")
	}
	if _, err := ParseRateLimit(strings.Repeat("9", 1000) + "/s"); err == nil || len(err.Error()) > 200 {
		t.Errorf("long text: %v", err)
	}
}

// A rate limit is text in JSON, as in the settings file.
func TestRateLimitJSON(t *testing.T) {
	in := Credentials{RateLimits: map[string]RateLimit{"anthropic": {600, time.Minute}, "*": {1, time.Second}}}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"rate_limits":{"*":"1/s","anthropic":"600/m"},"only_injected":false}` {
		t.Fatalf("JSON %s", b)
	}
	var out Credentials
	if err := json.Unmarshal(b, &out); err != nil || !maps.Equal(out.RateLimits, in.RateLimits) {
		t.Fatalf("round trip: %v, %v", out, err)
	}
	if err := json.Unmarshal([]byte(`{"rate_limits":{"a":"5/d"}}`), &out); err == nil {
		t.Error("no error for a bad rate limit in JSON")
	}
	y, err := yaml.Marshal(in)
	if err != nil || !strings.Contains(string(y), "anthropic: 600/m") {
		t.Fatalf("YAML %s, %v", y, err)
	}
}

func FuzzRateLimit(f *testing.F) {
	for _, s := range []string{"1/s", "100/m", "999999/h", "0/s", "1000000/s", "01/m", "5/d", "", "/", "1/s/s", "12345678901234567890/s",
		"\x9c\x9c" + strings.Repeat(`"`, 62), strings.Repeat("\u00e9", 40)} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		r, err := ParseRateLimit(s)
		if err != nil {
			if r != (RateLimit{}) {
				t.Fatalf("%q: error %v with a value %v", s, err, r)
			}
			// The value in the error is cut to 64 bytes, and %q gives
			// at most 4 bytes for each byte.
			if len(err.Error()) > 400 {
				t.Fatalf("%q: the error has %d bytes", s, len(err.Error()))
			}
			return
		}
		if r.N < 1 || r.N > MaxRateLimitCount || (r.Per != time.Second && r.Per != time.Minute && r.Per != time.Hour) {
			t.Fatalf("%q: bad value %+v", s, r)
		}
		// The format has one text for each value.
		if r.String() != s {
			t.Fatalf("%q: String gives %q", s, r.String())
		}
		var back RateLimit
		if err := back.UnmarshalText([]byte(s)); err != nil || back != r {
			t.Fatalf("%q: UnmarshalText gives %v, %v", s, back, err)
		}
	})
}

func TestCredentialHelperKeys(t *testing.T) {
	runKeyCases(t, []keyCase{
		{"all keys", "credential_helpers:\n  dirs: [/opt/sandpit/helpers, /usr/local/lib/sandpit/helpers]\n  timeout: 30s\n  cache_ttl: 1h\n  pass_env: [VAULT_ADDR, AWS_PROFILE, _X1]\n",
			func(s Settings) bool {
				h := s.CredentialHelpers
				return len(h.Dirs) == 2 && s.CredentialHelperTimeout() == 30*time.Second && s.CredentialHelperCacheTTL() == time.Hour &&
					slices.Equal(h.PassEnv, []string{"VAULT_ADDR", "AWS_PROFILE", "_X1"})
			}, ""},
		{"no cache", "credential_helpers:\n  cache_ttl: 0s\n", func(s Settings) bool { return s.CredentialHelpers.CacheTTL != nil && s.CredentialHelperCacheTTL() == 0 }, ""},
		{"shortest", "credential_helpers:\n  timeout: 1s\n  cache_ttl: 10s\n",
			func(s Settings) bool {
				return s.CredentialHelperTimeout() == time.Second && s.CredentialHelperCacheTTL() == 10*time.Second
			}, ""},
		{"longest", "credential_helpers:\n  timeout: 2m\n  cache_ttl: 24h\n",
			func(s Settings) bool {
				return s.CredentialHelperTimeout() == 2*time.Minute && s.CredentialHelperCacheTTL() == 24*time.Hour
			}, ""},
		{"relative dir", "credential_helpers:\n  dirs: [/ok, helpers]\n", nil, `credential_helpers.dirs[1] must be an absolute path, not "helpers"; the daemon does not expand ~ or variables`},
		{"home dir", "credential_helpers:\n  dirs: [~/bin]\n", nil, `credential_helpers.dirs[0] must be an absolute path, not "~/bin"`},
		{"too many dirs", "credential_helpers:\n  dirs: [" + strings.TrimSuffix(strings.Repeat("/d,", 17), ",") + "]\n", nil, "credential_helpers.dirs has 17 folders; the limit is 16"},
		{"zero timeout", "credential_helpers:\n  timeout: 0s\n", nil, "credential_helpers.timeout must be from 1s to 2m0s, not 0s"},
		{"long timeout", "credential_helpers:\n  timeout: 121s\n", nil, "credential_helpers.timeout must be from 1s to 2m0s, not 2m1s"},
		{"short cache", "credential_helpers:\n  cache_ttl: 9s\n", nil, "credential_helpers.cache_ttl must be 0 or from 10s to 24h0m0s, not 9s"},
		{"long cache", "credential_helpers:\n  cache_ttl: 25h\n", nil, "credential_helpers.cache_ttl must be 0 or from 10s to 24h0m0s, not 25h0m0s"},
		{"negative cache", "credential_helpers:\n  cache_ttl: -1m\n", nil, "credential_helpers.cache_ttl must be 0 or from"},
		{"digit first", "credential_helpers:\n  pass_env: [1PASSWORD]\n", nil, `credential_helpers.pass_env[0] must be a variable name of letters, digits and "_" that does not start with a digit, not "1PASSWORD"`},
		{"equals sign", "credential_helpers:\n  pass_env: [A=B]\n", nil, `credential_helpers.pass_env[0] must be a variable name`},
		{"empty name", "credential_helpers:\n  pass_env: [\"\"]\n", nil, `credential_helpers.pass_env[0] must be a variable name`},
		{"long name", "credential_helpers:\n  pass_env: [" + strings.Repeat("A", 257) + "]\n", nil, `credential_helpers.pass_env[0] must be a variable name`},
		{"too many names", "credential_helpers:\n  pass_env: [" + strings.TrimSuffix(strings.Repeat("A,", 65), ",") + "]\n", nil, "credential_helpers.pass_env has 65 names; the limit is 64"},
		{"dirs text", "credential_helpers:\n  dirs: /opt/helpers\n", nil, "cannot unmarshal"},
	})
}

func TestDriverPluginKeys(t *testing.T) {
	sum := strings.Repeat("0123456789abcdef", 4)
	plug := func(fields string) string {
		return "drivers:\n  plugins:\n    - " + strings.ReplaceAll(fields, "\n", "\n      ") + "\n"
	}
	runKeyCases(t, []keyCase{
		{"plug-in", plug("name: firecracker\npath: /usr/local/lib/sandpit/plugins/fc\nsha256: " + sum + "\nargs: [--log-level, debug]"),
			func(s Settings) bool {
				return len(s.Drivers.Plugins) == 1 && s.Drivers.Plugins[0].Equal(DriverPlugin{Name: "firecracker", Path: "/usr/local/lib/sandpit/plugins/fc", SHA256: sum, Args: []string{"--log-level", "debug"}})
			}, ""},
		{"upper case digest", plug("name: a1-b\npath: /p\nsha256: " + strings.ToUpper(sum)), func(s Settings) bool { return s.Drivers.Plugins[0].Name == "a1-b" }, ""},
		{"two plug-ins", "drivers:\n  plugins:\n    - {name: a, path: /a, sha256: " + sum + "}\n    - {name: b, path: /b, sha256: " + sum + "}\n",
			func(s Settings) bool { return len(s.Drivers.Plugins) == 2 }, ""},
		{"no name", plug("path: /p\nsha256: " + sum), nil, `drivers.plugins[0]: name must be 1 to 32 lower case letters, digits and "-", and start with a letter, not ""`},
		{"digit first", plug("name: 1fc\npath: /p\nsha256: " + sum), nil, `and start with a letter, not "1fc"`},
		{"capital name", plug("name: Fc\npath: /p\nsha256: " + sum), nil, `not "Fc"`},
		{"built-in name", plug("name: gvisor\npath: /p\nsha256: " + sum), nil, `drivers.plugins[0]: "gvisor" is the name of a built-in backend; give the plug-in another name`},
		{"auto", plug("name: auto\npath: /p\nsha256: " + sum), nil, `"auto" is the name of a built-in backend`},
		{"microvm", plug("name: microvm\npath: /p\nsha256: " + sum), nil, `"microvm" is the name of a built-in backend`},
		{"krun alias", plug("name: krun\npath: /p\nsha256: " + sum), nil, `"krun" is the name of a built-in backend`},
		{"same name", "drivers:\n  plugins:\n    - {name: a, path: /a, sha256: " + sum + "}\n    - {name: a, path: /b, sha256: " + sum + "}\n", nil,
			`drivers.plugins[1]: the name "a" is also the name of an earlier plug-in`},
		{"no path", plug("name: a\nsha256: " + sum), nil, `drivers.plugins[0]: path must be the absolute path of the program, not ""`},
		{"relative path", plug("name: a\npath: plugins/a\nsha256: " + sum), nil, `path must be the absolute path of the program, not "plugins/a"`},
		{"no digest", plug("name: a\npath: /p"), nil, "drivers.plugins[0]: sha256 must be the SHA-256 digest of the program as 64 hex digits"},
		{"short digest", plug("name: a\npath: /p\nsha256: " + sum[:63]), nil, "sha256 must be the SHA-256 digest"},
		{"not hex", plug("name: a\npath: /p\nsha256: " + sum[:63] + "g"), nil, "sha256 must be the SHA-256 digest"},
		{"prefixed digest", plug("name: a\npath: /p\nsha256: sha256:" + sum), nil, "sha256 must be the SHA-256 digest"},
		{"too many args", plug("name: a\npath: /p\nsha256: " + sum + "\nargs: [" + strings.TrimSuffix(strings.Repeat("x,", 65), ",") + "]"), nil, "drivers.plugins[0]: args has 65 arguments; the limit is 64"},
		{"long arg", plug("name: a\npath: /p\nsha256: " + sum + "\nargs: [" + strings.Repeat("x", 4097) + "]"), nil, "drivers.plugins[0]: args[0] has a NUL byte or more than 4096 bytes"},
		{"too many plug-ins", "drivers:\n  plugins:\n" + func() string {
			var b strings.Builder
			for i := range 17 {
				fmt.Fprintf(&b, "    - {name: p%d, path: /p, sha256: %s}\n", i, sum)
			}
			return b.String()
		}(), nil, "drivers.plugins has 17 plug-ins; the limit is 16"},
	})
	// An argument with a NUL byte does not come from YAML text, but
	// Validate refuses it. The error does not show the argument.
	s := Defaults()
	s.Drivers.Plugins = []DriverPlugin{{Name: "a", Path: "/p", SHA256: sum, Args: []string{"--token=hunter2\x00"}}}
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "args[0] has a NUL byte") || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("NUL byte: %v", err)
	}
}

func TestEqual(t *testing.T) {
	a := RemoteTLS{Listen: ":7443", Names: []string{"a"}, CertFile: "/c", KeyFile: "/k", ClientCAFile: "/ca"}
	if !a.Equal(a) || !(RemoteTLS{}).Equal(RemoteTLS{Names: []string{}}) {
		t.Error("equal values differ")
	}
	for _, b := range []RemoteTLS{
		{Listen: ":7444", Names: []string{"a"}, CertFile: "/c", KeyFile: "/k", ClientCAFile: "/ca"},
		{Listen: ":7443", Names: []string{"b"}, CertFile: "/c", KeyFile: "/k", ClientCAFile: "/ca"},
		{Listen: ":7443", Names: []string{"a", "b"}, CertFile: "/c", KeyFile: "/k", ClientCAFile: "/ca"},
		{Listen: ":7443", Names: []string{"a"}, CertFile: "/c2", KeyFile: "/k", ClientCAFile: "/ca"},
		{Listen: ":7443", Names: []string{"a"}, CertFile: "/c", KeyFile: "/k2", ClientCAFile: "/ca"},
		{Listen: ":7443", Names: []string{"a"}, CertFile: "/c", KeyFile: "/k", ClientCAFile: "/ca2"},
	} {
		if a.Equal(b) || b.Equal(a) {
			t.Errorf("%+v and %+v are equal", a, b)
		}
	}
	p := DriverPlugin{Name: "a", Path: "/p", SHA256: "s", Args: []string{"x"}}
	if !p.Equal(p) || !(DriverPlugin{}).Equal(DriverPlugin{Args: []string{}}) {
		t.Error("equal plug-ins differ")
	}
	for _, q := range []DriverPlugin{
		{Name: "b", Path: "/p", SHA256: "s", Args: []string{"x"}},
		{Name: "a", Path: "/q", SHA256: "s", Args: []string{"x"}},
		{Name: "a", Path: "/p", SHA256: "t", Args: []string{"x"}},
		{Name: "a", Path: "/p", SHA256: "s", Args: []string{"y"}},
		{Name: "a", Path: "/p", SHA256: "s"},
	} {
		if p.Equal(q) || q.Equal(p) {
			t.Errorf("%+v and %+v are equal", p, q)
		}
	}
}

func TestValidDNSName(t *testing.T) {
	for _, ok := range []string{"localhost", "a", "build-1.example.com", "EXAMPLE.com", "1a.example", "xn--bcher-kva.example", strings.Repeat("a", 63) + ".example"} {
		if !validDNSName(ok) {
			t.Errorf("%q is not a DNS name", ok)
		}
	}
	for _, bad := range []string{"", ".", "a..b", ".a", "a.", "-a", "a-", "a_b", "a b", "*.example.com", "1.2.3.4", "10.0.0.256", "123", strings.Repeat("a", 64), strings.Repeat("a.", 127) + "a"} {
		if validDNSName(bad) {
			t.Errorf("%q is a DNS name", bad)
		}
	}
}

func TestShortText(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"", ""},
		{strings.Repeat("a", 64), strings.Repeat("a", 64)},
		{strings.Repeat("a", 65), strings.Repeat("a", 64) + "..."},
		// "é" has 2 bytes, so byte 64 is the start of the 33rd "é".
		{strings.Repeat("é", 40), strings.Repeat("é", 32) + "..."},
		// "a" and then 2-byte characters: byte 64 is in a character.
		{"a" + strings.Repeat("é", 40), "a" + strings.Repeat("é", 31) + "..."},
		// Bytes that are not UTF-8: the cut moves back at most 4 bytes.
		{strings.Repeat("\x9c", 70), strings.Repeat("\x9c", 60) + "..."},
	} {
		if got := shortText(c.in); got != c.want {
			t.Errorf("shortText(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestSignatures(t *testing.T) {
	const key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFUHglVyondunw9muuPx5iK6kAly94X72cNq2+pWEfSk"
	s, err := loadText(t, "signatures:\n  - images: [\"ghcr.io/acme/**\"]\n    keys: [\""+key+"\"]\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Signatures) != 1 || s.Signatures[0].Images[0] != "ghcr.io/acme/**" || s.Signatures[0].Keys[0] != key {
		t.Errorf("signatures %+v", s.Signatures)
	}
	// A rule that no image can obey is an error, not a rule that Sandpit leaves
	// out.
	for _, bad := range []string{"[{images: [a/b]}]", "[{images: [a/b], keys: [no-key]}]"} {
		if _, err := loadText(t, "signatures: "+bad+"\n"); err == nil || !strings.Contains(err.Error(), "signatures[0].keys") {
			t.Errorf("%s: %v", bad, err)
		}
	}
}

func TestDefaultMemory(t *testing.T) {
	const gib = 1 << 30
	for _, tt := range []struct {
		goos       string
		host, want int64
	}{
		{"linux", 512 << 20, 512 << 20},
		{"linux", 16 * gib, 8 * gib},
		{"linux", 128 * gib, 32 * gib},
		{"linux", 16473148 << 10, 8043 << 20},
		{"windows", 8 * gib, 4 * gib},
		{"darwin", 4 * gib, 2 * gib},
		{"darwin", 8 * gib, 4 * gib},
		{"darwin", 16 * gib, 4 * gib},
		{"darwin", 36 * gib, 9 * gib},
		{"darwin", 192 * gib, 32 * gib},
	} {
		if got := defaultMemory(tt.goos, tt.host); got != tt.want {
			t.Errorf("%s with %d MiB: %d MiB, want %d MiB", tt.goos, tt.host>>20, got>>20, tt.want>>20)
		}
	}
}
