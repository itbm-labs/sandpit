package config

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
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

// The defaults of the phase 2 keys, when the file does not set them.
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

// SetApprovals keeps the phase 2 keys of the file.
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

// templates.base_image: a registry reference, or empty for the default of
// the build.
func TestTemplatesBaseImage(t *testing.T) {
	for _, tc := range []struct {
		in, want, err string
	}{
		{"", "ghcr.io/sandpit/base:1", ""},
		{"templates:\n", "ghcr.io/sandpit/base:1", ""},
		{"templates:\n  base_image: \"\"\n", "ghcr.io/sandpit/base:1", ""},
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
	if (Settings{}).BaseImage() != "ghcr.io/sandpit/base:1" {
		t.Errorf("zero settings: BaseImage = %q", (Settings{}).BaseImage())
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
	if !zero.BrowserShimEnabled() || !zero.MirrorEnabled() || !zero.MirrorHostCredentials() || zero.WindowsAppContainerEnabled() || zero.MirrorMaxBytes() != 0 {
		t.Errorf("zero settings: %v %v %v %v %d", zero.BrowserShimEnabled(), zero.MirrorEnabled(), zero.MirrorHostCredentials(), zero.WindowsAppContainerEnabled(), zero.MirrorMaxBytes())
	}
}

func TestOAuthMirrorKeys(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		want func(Settings) bool
		err  string
	}{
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
		{"mirror size text", "mirror:\n  max_size: lots\n", nil, `bad size "lots"`},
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
