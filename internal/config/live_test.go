package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

func TestValidateUpstreamProxy(t *testing.T) {
	for _, ok := range []string{"", "http://proxy.corp:3128", "https://proxy.corp", "HTTP://user:pw@proxy.corp:8080", "socks5://proxy.corp:1080", "socks5h://user:pw@proxy.corp:1080"} {
		s := Defaults()
		s.Network.UpstreamProxy = ok
		if err := s.Validate(); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"proxy.corp:3128", "ftp://nope", "socks4://proxy.corp:1080", "socks5h://user@proxy.corp:1080", "socks5h://:secret@proxy.corp:1080", "http://", "://x", "http://user:secret@:3128"} {
		s := Defaults()
		s.Network.UpstreamProxy = bad
		err := s.Validate()
		if err == nil {
			t.Errorf("%q: no error", bad)
			continue
		}
		if strings.Contains(err.Error(), "secret") {
			t.Errorf("%q: the error shows the password: %v", bad, err)
		}
	}
}

// A reload changes upstream_proxy_resolves, which is off by default.
func TestUpstreamProxyResolves(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.yaml")
	if err := os.WriteFile(p, []byte("network:\n  upstream_proxy: http://proxy.example.com:3128\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := NewLive(p)
	if err != nil {
		t.Fatal(err)
	}
	if l.Get().Network.UpstreamProxyResolves {
		t.Fatal("the setting is on by default")
	}
	if err := os.WriteFile(p, []byte("network:\n  upstream_proxy: http://proxy.example.com:3128\n  upstream_proxy_resolves: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := l.Reload(); err != nil {
		t.Fatal(err)
	}
	if !l.Get().Network.UpstreamProxyResolves {
		t.Fatal("the reload did not set upstream_proxy_resolves")
	}
}

// A reload with a bad upstream_proxy keeps the old settings, as a start
// refuses them.
func TestReloadKeepsOldSettingsForBadProxy(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.yaml")
	if err := os.WriteFile(p, []byte("network:\n  upstream_proxy: http://proxy.example.com:3128\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := NewLive(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"proxy.corp:3128", "ftp://nope", "socks4://proxy.corp:1080"} {
		if err := os.WriteFile(p, []byte("network:\n  upstream_proxy: "+bad+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := l.Reload()
		var fe *FileError
		if err == nil || !errors.As(err, &fe) {
			t.Errorf("%q: reload error %v, want a *FileError", bad, err)
		}
		if got := l.Get().Network.UpstreamProxy; got != "http://proxy.example.com:3128" {
			t.Errorf("%q: the proxy is now %q", bad, got)
		}
		if _, err := Load(p); err == nil {
			t.Errorf("%q: Load has no error", bad)
		}
	}
}

// SetApprovals keeps the comments of a file with no keys, and accepts an
// empty document, which Load accepts too.
func TestSetApprovalsEmptyFiles(t *testing.T) {
	for _, tc := range []struct {
		in       string
		comments []string
	}{
		{"", nil},
		{"  \n", nil},
		{"# c\n", []string{"# c"}},
		{"# Sandpit settings\n# backend: auto\n#   cpus: 2", []string{"# Sandpit settings", "# backend: auto", "#   cpus: 2"}},
		{"---\n", nil},
		{"~\n", nil},
		{"# c\n---\n", []string{"# c"}},
		{"# hello\nnull\n", []string{"# hello"}},
		{"--- # x\n", []string{"# x"}},
	} {
		p := filepath.Join(t.TempDir(), "settings.yaml")
		if err := os.WriteFile(p, []byte(tc.in), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(p); err != nil {
			t.Fatalf("%q: Load: %v", tc.in, err)
		}
		l, err := NewLive(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := l.SetApprovals(true, 45*time.Second); err != nil {
			t.Errorf("%q: SetApprovals: %v", tc.in, err)
			continue
		}
		if got := l.Get().Approvals; !got.Enabled || got.Timeout.D() != 45*time.Second {
			t.Errorf("%q: approvals %+v", tc.in, got)
		}
		data, _ := os.ReadFile(p)
		for _, c := range tc.comments {
			if !strings.Contains(string(data), c) {
				t.Errorf("%q: comment %q lost:\n%s", tc.in, c, data)
			}
		}
		s, err := Load(p)
		if err != nil || !s.Approvals.Enabled || s.Approvals.Timeout.D() != 45*time.Second {
			t.Errorf("%q: the file has %+v, %v:\n%s", tc.in, s.Approvals, err, data)
		}
	}
}

// SetApprovals does not change a file with an error, and the error is a
// *FileError (the API answers conflict, not internal).
func TestSetApprovalsBadFile(t *testing.T) {
	for _, in := range []string{"- a\n", "just text\n", "backend: krun\n", "approvals: [\n", "mirror:\n  max_size: 1m\n"} {
		p := filepath.Join(t.TempDir(), "settings.yaml")
		if err := os.WriteFile(p, []byte(in), 0o600); err != nil {
			t.Fatal(err)
		}
		l := &Live{path: p, cur: Defaults()}
		err := l.SetApprovals(true, time.Minute)
		var fe *FileError
		if !errors.As(err, &fe) {
			t.Errorf("%q: error %v, want a *FileError", in, err)
		}
		if data, _ := os.ReadFile(p); string(data) != in {
			t.Errorf("%q: the file changed to %q", in, data)
		}
		if l.Get().Approvals.Enabled {
			t.Errorf("%q: the settings in memory changed", in)
		}
	}
}

// A reload at the same time as SetApprovals never puts back the settings
// of the file before SetApprovals.
func TestReloadAndSetApprovalsRace(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.yaml")
	if err := os.WriteFile(p, []byte("approvals:\n  enabled: false\n  timeout: 30s\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := NewLive(p)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 300; i++ {
		enabled := i%2 == 0
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			if err := l.Reload(); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			if err := l.SetApprovals(enabled, time.Duration(30+i%2)*time.Second); err != nil {
				t.Error(err)
			}
		}()
		wg.Wait()
		file, err := Load(p)
		if err != nil {
			t.Fatal(err)
		}
		if got := l.Get().Approvals; got != file.Approvals {
			t.Fatalf("round %d: memory has %+v, the file has %+v", i, got, file.Approvals)
		}
	}
}

// SetApprovals keeps the comment of a value that it changes.
func TestSetApprovalsKeepsValueComments(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.yaml")
	if err := os.WriteFile(p, []byte("approvals: # prompts\n  enabled: false # off for now\n  timeout: 30s\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := NewLive(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.SetApprovals(true, time.Minute); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(p)
	for _, c := range []string{"# prompts", "# off for now"} {
		if !strings.Contains(string(data), c) {
			t.Errorf("comment %q lost:\n%s", c, data)
		}
	}
	if got := l.Get().Approvals; !got.Enabled || got.Timeout.D() != time.Minute {
		t.Errorf("approvals %+v", got)
	}
}

// loadFile reads the settings file and fails the test on an error.
func loadFile(t *testing.T, p string) (Settings, string) {
	t.Helper()
	s, err := Load(p)
	data, _ := os.ReadFile(p)
	if err != nil {
		t.Fatalf("Load: %v\n%s", err, data)
	}
	return s, string(data)
}

// SetDefaults writes the backend and the resources, keeps the comments and
// the other keys, and reloads the file.
func TestSetDefaults(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.yaml")
	in := "# my settings\nbackend: gvisor # pinned\nresources:\n  # limits\n  cpus: 2 # two\n  memory: 4g\napprovals:\n  enabled: true # keep\nssh_agent:\n  socket: /run/a.sock\n"
	if err := os.WriteFile(p, []byte(in), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := NewLive(p)
	if err != nil {
		t.Fatal(err)
	}
	// Another program changes the file. SetDefaults reloads all keys.
	if err := os.WriteFile(p, []byte(strings.Replace(in, "/run/a.sock", "/run/b.sock", 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := l.SetDefaults("libkrun", &Resources{CPUs: 4, Memory: 8 << 30, Disk: 100 << 30}); err != nil {
		t.Fatal(err)
	}
	got := l.Get()
	if got.Backend != "libkrun" || got.Resources != (Resources{CPUs: 4, Memory: 8 << 30, Disk: 100 << 30}) {
		t.Errorf("after SetDefaults: backend %q, resources %+v", got.Backend, got.Resources)
	}
	if !got.Approvals.Enabled || got.SSHAgent.Socket != "/run/b.sock" {
		t.Errorf("other keys: approvals %+v, socket %q", got.Approvals, got.SSHAgent.Socket)
	}
	file, data := loadFile(t, p)
	if file.Backend != got.Backend || file.Resources != got.Resources || file.SSHAgent != got.SSHAgent {
		t.Errorf("memory has %+v, the file has %+v", got, file)
	}
	for _, want := range []string{"# my settings", "# pinned", "# limits", "# two", "# keep", "backend: libkrun", "cpus: 4", "memory: 8GiB", "disk: 100GiB"} {
		if !strings.Contains(data, want) {
			t.Errorf("the file has no %q:\n%s", want, data)
		}
	}
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("file mode %v, %v", fi.Mode(), err)
	}
	if l, _ := filepath.Glob(p + ".*"); len(l) != 0 {
		t.Errorf("the temporary file stays: %v", l)
	}

	// An empty backend and nil resources keep the keys. SetDefaults does
	// not write the file, but reloads it.
	const other = "backend: libkrun\nresources:\n    cpus: 4\n    memory: 8GiB\n    disk: 100GiB\nssh_agent:\n    socket: /run/c.sock # four spaces\n"
	if err := os.WriteFile(p, []byte(other), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := l.SetDefaults("", nil); err != nil {
		t.Fatal(err)
	}
	if got := l.Get(); got.Backend != "libkrun" || got.Resources.CPUs != 4 || got.SSHAgent.Socket != "/run/c.sock" {
		t.Errorf("SetDefaults with no change: %q, %+v, %q", got.Backend, got.Resources, got.SSHAgent.Socket)
	}
	if data, _ := os.ReadFile(p); string(data) != other {
		t.Errorf("SetDefaults with no change wrote the file:\n%s", data)
	}
	if err := l.SetDefaults("vz", nil); err != nil {
		t.Fatal(err)
	}
	if got := l.Get(); got.Backend != "vz" || got.Resources != (Resources{CPUs: 4, Memory: 8 << 30, Disk: 100 << 30}) {
		t.Errorf("SetDefaults with only a backend: %q, %+v", got.Backend, got.Resources)
	}

	// Sizes that no unit divides stay numbers of bytes. A zero value
	// removes its key, so the default of the host applies.
	def := Defaults().Resources
	if err := l.SetDefaults("", &Resources{CPUs: 1, Memory: 1536 << 20, Disk: 0}); err != nil {
		t.Fatal(err)
	}
	file, data = loadFile(t, p)
	if got := l.Get(); got.Backend != "vz" || got.Resources != (Resources{CPUs: 1, Memory: 1536 << 20, Disk: def.Disk}) || got.Resources != file.Resources {
		t.Errorf("SetDefaults with a zero disk: %q, %+v, file %+v", got.Backend, got.Resources, file.Resources)
	}
	if !strings.Contains(data, "memory: 1536MiB") || strings.Contains(data, "disk:") {
		t.Errorf("bad resources in the file:\n%s", data)
	}
	if err := l.SetDefaults("", &Resources{Memory: 1000 << 20, Disk: 1000}); err != nil {
		t.Fatal(err)
	}
	if _, data = loadFile(t, p); !strings.Contains(data, "memory: 1000MiB") || !strings.Contains(data, "disk: 1000\n") || strings.Contains(data, "cpus:") {
		t.Errorf("bad resources in the file:\n%s", data)
	}
	if got := l.Get().Resources; got != (Resources{CPUs: def.CPUs, Memory: 1000 << 20, Disk: 1000}) {
		t.Errorf("resources %+v", got)
	}

	// All zero: the resources key goes, and its comments stay.
	if err := l.SetDefaults("auto", &Resources{}); err != nil {
		t.Fatal(err)
	}
	file, data = loadFile(t, p)
	if got := l.Get(); got.Backend != "auto" || got.Resources != def || file.Resources != def {
		t.Errorf("SetDefaults with zero resources: %q, %+v, file %+v", got.Backend, got.Resources, file.Resources)
	}
	if strings.Contains(data, "resources") {
		t.Errorf("the resources key stays:\n%s", data)
	}
	for _, want := range []string{"# four spaces"} {
		if !strings.Contains(data, want) {
			t.Errorf("comment %q lost:\n%s", want, data)
		}
	}
}

// SetDefaults keeps the comments of the resources keys that it removes,
// in each place of the file.
func TestSetDefaultsRemovesKeys(t *testing.T) {
	for _, tc := range []struct {
		in       string
		r        Resources
		comments []string
		absent   []string
	}{
		{"resources:\n  # limits\n  cpus: 2 # two\n", Resources{}, []string{"# limits", "# two"}, []string{"resources", "cpus"}},
		{"resources: # lim\n  cpus: 2\nbackend: gvisor\n", Resources{}, []string{"# lim"}, []string{"resources"}},
		{"resources: # lim\n", Resources{}, []string{"# lim"}, []string{"resources"}},
		{"resources: {cpus: 2, memory: 4g} # flow\n", Resources{}, []string{"# flow"}, []string{"resources"}},
		{"resources: {cpus: 2, memory: 4g}\n", Resources{Disk: 2 << 30}, nil, []string{"cpus", "memory"}},
		{"resources:\n  cpus: 2\n  # the disk\n  disk: 9g # nine\n", Resources{CPUs: 3}, []string{"# the disk", "# nine"}, []string{"disk"}},
		{"resources:\n  # first\n  cpus: 2\n  memory: 4g\n# after\napprovals:\n  enabled: true\n", Resources{Memory: 2 << 30}, []string{"# first", "# after"}, []string{"cpus"}},
		{"resources: ~\n", Resources{CPUs: 1}, nil, nil},
		{"resources:\n", Resources{}, nil, []string{"resources"}},
	} {
		p := filepath.Join(t.TempDir(), "settings.yaml")
		if err := os.WriteFile(p, []byte(tc.in), 0o600); err != nil {
			t.Fatal(err)
		}
		l, err := NewLive(p)
		if err != nil {
			t.Fatalf("%q: %v", tc.in, err)
		}
		if err := l.SetDefaults("", &tc.r); err != nil {
			t.Errorf("%q: %v", tc.in, err)
			continue
		}
		file, data := loadFile(t, p)
		want := Defaults().Resources
		if tc.r.CPUs != 0 {
			want.CPUs = tc.r.CPUs
		}
		if tc.r.Memory != 0 {
			want.Memory = tc.r.Memory
		}
		if tc.r.Disk != 0 {
			want.Disk = tc.r.Disk
		}
		if file.Resources != want || l.Get().Resources != want {
			t.Errorf("%q: resources %+v in the file, %+v in memory, want %+v", tc.in, file.Resources, l.Get().Resources, want)
		}
		for _, c := range tc.comments {
			if !strings.Contains(data, c) {
				t.Errorf("%q: comment %q lost:\n%s", tc.in, c, data)
			}
		}
		for _, a := range tc.absent {
			if strings.Contains(data, a+":") {
				t.Errorf("%q: key %q stays:\n%s", tc.in, a, data)
			}
		}
	}
}

// SetDefaults accepts the files that SetApprovals accepts, and keeps
// their comments.
func TestSetDefaultsEmptyFiles(t *testing.T) {
	for _, tc := range []struct {
		in       string
		comments []string
	}{
		{"", nil},
		{"  \n", nil},
		{"# c\n", []string{"# c"}},
		{"# Sandpit settings\n# backend: auto\n#   cpus: 2", []string{"# Sandpit settings", "# backend: auto", "#   cpus: 2"}},
		{"---\n", nil},
		{"~\n", nil},
		{"# c\n---\n", []string{"# c"}},
		{"# hello\nnull\n", []string{"# hello"}},
		{"--- # x\n", []string{"# x"}},
	} {
		for _, r := range []*Resources{{CPUs: 2, Memory: 4 << 30, Disk: 1000}, {}} {
			p := filepath.Join(t.TempDir(), "settings.yaml")
			if err := os.WriteFile(p, []byte(tc.in), 0o600); err != nil {
				t.Fatal(err)
			}
			l, err := NewLive(p)
			if err != nil {
				t.Fatal(err)
			}
			if err := l.SetDefaults("gvisor", r); err != nil {
				t.Errorf("%q, %+v: SetDefaults: %v", tc.in, r, err)
				continue
			}
			want := *r
			if want == (Resources{}) {
				want = Defaults().Resources
			}
			file, data := loadFile(t, p)
			if got := l.Get(); got.Backend != "gvisor" || got.Resources != want || file.Backend != "gvisor" || file.Resources != want {
				t.Errorf("%q, %+v: memory %q %+v, file %q %+v:\n%s", tc.in, r, got.Backend, got.Resources, file.Backend, file.Resources, data)
			}
			for _, c := range tc.comments {
				if !strings.Contains(data, c) {
					t.Errorf("%q: comment %q lost:\n%s", tc.in, c, data)
				}
			}
		}
	}
}

// SetDefaults does not change a file with an error, and the error is a
// *FileError. It refuses bad values with an error that is not a
// *FileError, and does not change the file.
func TestSetDefaultsErrors(t *testing.T) {
	for _, in := range []string{"- a\n", "just text\n", "backend: krun\n", "resources: [\n", "resources:\n  cpus: -1\n", "mirror:\n  max_size: 1m\n", "oauth:\n  open_command: [firefox]\n"} {
		p := filepath.Join(t.TempDir(), "settings.yaml")
		if err := os.WriteFile(p, []byte(in), 0o600); err != nil {
			t.Fatal(err)
		}
		l := &Live{path: p, cur: Defaults()}
		err := l.SetDefaults("libkrun", &Resources{CPUs: 3})
		var fe *FileError
		if !errors.As(err, &fe) {
			t.Errorf("%q: error %v, want a *FileError", in, err)
		}
		if err := l.SetDefaults("", nil); !errors.As(err, &fe) {
			t.Errorf("%q: error %v with no change, want a *FileError", in, err)
		}
		if data, _ := os.ReadFile(p); string(data) != in {
			t.Errorf("%q: the file changed to %q", in, data)
		}
		if got := l.Get(); got.Backend != "auto" || got.Resources.CPUs == 3 {
			t.Errorf("%q: the settings in memory changed", in)
		}
	}

	p := filepath.Join(t.TempDir(), "settings.yaml")
	const in = "# mine\nbackend: gvisor\n"
	if err := os.WriteFile(p, []byte(in), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := NewLive(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		backend string
		r       *Resources
		err     string
	}{
		{"krun", nil, `unknown backend "krun"; use auto, gvisor, libkrun, vz, microvm or openvmm`},
		{"GVISOR", &Resources{CPUs: 1}, `unknown backend "GVISOR"`},
		{"", &Resources{CPUs: -1}, "resources must not be negative"},
		{"libkrun", &Resources{Memory: -1}, "resources must not be negative"},
		{"", &Resources{Disk: -1 << 30}, "resources must not be negative"},
	} {
		err := l.SetDefaults(tc.backend, tc.r)
		var fe *FileError
		if err == nil || errors.As(err, &fe) || !strings.Contains(err.Error(), tc.err) {
			t.Errorf("%q, %+v: error %v, want %q and no *FileError", tc.backend, tc.r, err, tc.err)
		}
		if data, _ := os.ReadFile(p); string(data) != in {
			t.Errorf("%q, %+v: the file changed to %q", tc.backend, tc.r, data)
		}
		if got := l.Get(); got.Backend != "gvisor" || got.Resources != Defaults().Resources {
			t.Errorf("%q, %+v: the settings in memory changed to %+v", tc.backend, tc.r, got)
		}
	}
	// The openvmm backend is a valid value of the file.
	if err := l.SetDefaults("openvmm", nil); err != nil || l.Get().Backend != "openvmm" {
		t.Errorf("openvmm: %v, backend %q", err, l.Get().Backend)
	}
}

// SetDefaults changes only the backend and the resources. The other keys
// load with the same values after the write, also in files with lists of
// maps, flow maps, block text, quoted keys, aliases and CRLF line ends.
func TestSetDefaultsKeepsOtherKeys(t *testing.T) {
	for _, in := range []string{
		"decision_hooks:\n  # first\n  - exec: /bin/a # a\n    timeout: 5s\n  - url: https://h.example.com/x\n    # foot\nhooks:\n  start:\n  - /bin/s\n  stop: [\"/bin/t\"]\nresources:\n  cpus: 2\n",
		"network:\n    upstream_proxy: http://p.example.com:3128\nrunsc:\n    extra_flags:\n        - --debug\n        - --x # y\nresources:\n    memory: 4g\nmirror:\n    max_size: 0\n",
		"resources:\r\n  cpus: 2\r\n  memory: 4g\r\n# crlf\r\noauth:\r\n  open_command: [/usr/bin/firefox, --new-window]\r\n",
		"templates:\n  base_image: >-\n    ghcr.io/itbm-labs/sandpit/base:1\nresources: {cpus: 1}\nagents:\n  claude: ghcr.io/example/claude:1\n",
		"x: &r\n  cpus: 2\nresources: *r\n'approvals':\n  \"enabled\": true\n",
		"{backend: gvisor, mirror: {enabled: false}, microvm: {windows_appcontainer: true}}\n",
	} {
		for _, r := range []*Resources{nil, {}, {CPUs: 3}, {CPUs: 1, Memory: 1536 << 20, Disk: 7 << 30}} {
			p := filepath.Join(t.TempDir(), "settings.yaml")
			if err := os.WriteFile(p, []byte(in), 0o600); err != nil {
				t.Fatal(err)
			}
			want, data := loadFile(t, p)
			l := &Live{path: p, cur: Defaults()}
			if err := l.SetDefaults("libkrun", r); err != nil {
				t.Errorf("%q, %+v: %v", in, r, err)
				continue
			}
			want.Backend = "libkrun"
			if r != nil {
				want.Resources = Defaults().Resources
				if r.CPUs != 0 {
					want.Resources.CPUs = r.CPUs
				}
				if r.Memory != 0 {
					want.Resources.Memory = r.Memory
				}
				if r.Disk != 0 {
					want.Resources.Disk = r.Disk
				}
			}
			got, out := loadFile(t, p)
			if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(l.Get(), want) {
				t.Errorf("%q, %+v:\nwant %+v\ngot  %+v\nfile:\n%s\nwas:\n%s", in, r, want, got, out, data)
			}
		}
	}
}

// updateFile does not write a file that Load refuses.
func TestUpdateFileRefusesBadResult(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.yaml")
	const in = "backend: gvisor # keep\n"
	if err := os.WriteFile(p, []byte(in), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, edit := range []func(root *yaml.Node) error{
		func(root *yaml.Node) error { setScalar(root, "backend", "krun", "!!str"); return nil },
		func(root *yaml.Node) error {
			setScalar(mapValue(root, "mirror"), "max_size", "1k", "!!str")
			return nil
		},
		func(root *yaml.Node) error { setScalar(root, "resources", "lots", "!!str"); return nil },
		func(root *yaml.Node) error { return errors.New("edit failed") },
	} {
		if err := updateFile(p, edit); err == nil {
			t.Error("no error")
		}
		if data, _ := os.ReadFile(p); string(data) != in {
			t.Errorf("the file changed to %q", data)
		}
	}
}

// A reload at the same time as SetDefaults never puts back the settings
// of the file before SetDefaults.
// A user can keep settings.yaml in another folder, and make a link to it.
// A change through the daemon keeps the link and changes the real file.
func TestSetDefaultsKeepsLink(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "dotfiles", "settings.yaml")
	if err := os.Mkdir(filepath.Dir(real), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(real, []byte("# mine\nbackend: gvisor\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "settings.yaml")
	if err := os.Symlink(real, p); err != nil {
		t.Skip("cannot make a symbolic link: ", err)
	}
	l, err := NewLive(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.SetDefaults("libkrun", nil); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(p); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link is gone: %v, %v", fi, err)
	}
	data, err := os.ReadFile(real)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(data); !strings.Contains(got, "backend: libkrun") || !strings.Contains(got, "# mine") {
		t.Errorf("the real file has %q", got)
	}
}

func TestReloadAndSetDefaultsRace(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.yaml")
	if err := os.WriteFile(p, []byte("backend: gvisor\nresources:\n  cpus: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := NewLive(p)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 200; i++ {
		var wg sync.WaitGroup
		wg.Add(3)
		go func() {
			defer wg.Done()
			if err := l.Reload(); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			if err := l.SetDefaults([]string{"gvisor", "libkrun"}[i%2], &Resources{CPUs: 1 + i%3}); err != nil {
				t.Error(err)
			}
		}()
		go func() {
			defer wg.Done()
			if err := l.SetApprovals(i%2 == 0, time.Minute); err != nil {
				t.Error(err)
			}
		}()
		wg.Wait()
		file, err := Load(p)
		if err != nil {
			t.Fatal(err)
		}
		if got := l.Get(); got.Backend != file.Backend || got.Resources != file.Resources || got.Approvals != file.Approvals {
			t.Fatalf("round %d: memory has %q %+v %+v, the file has %q %+v %+v", i, got.Backend, got.Resources, got.Approvals, file.Backend, file.Resources, file.Approvals)
		}
	}
}

// SetMCPGateway writes mcp.gateway and keeps the comments and the other
// keys of the file, also the other mcp keys.
func TestSetMCPGateway(t *testing.T) {
	for _, tc := range []struct{ name, in string }{
		{"no file", ""},
		{"no mcp key", "# my settings\nbackend: gvisor # pinned\n"},
		{"other mcp keys", "backend: gvisor # pinned\nmcp:\n  # longer calls\n  call_timeout: 2m\n  gateway: true # on\n"},
		{"null mcp key", "backend: gvisor # pinned\nmcp: ~\n"},
	} {
		p := filepath.Join(t.TempDir(), "settings.yaml")
		if tc.in != "" {
			if err := os.WriteFile(p, []byte(tc.in), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		l, err := NewLive(p)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		for _, on := range []bool{false, true, false} {
			if err := l.SetMCPGateway(on); err != nil {
				t.Fatalf("%s: SetMCPGateway(%v): %v", tc.name, on, err)
			}
			if got := l.Get(); got.MCPGatewayEnabled() != on || got.MCP.Gateway == nil {
				t.Fatalf("%s: after SetMCPGateway(%v): %+v", tc.name, on, got.MCP)
			}
			s, data := loadFile(t, p)
			if s.MCPGatewayEnabled() != on {
				t.Fatalf("%s: the file has the gateway %v:\n%s", tc.name, s.MCPGatewayEnabled(), data)
			}
			if strings.Contains(tc.in, "# pinned") && (!strings.Contains(data, "# pinned") || s.Backend != "gvisor") {
				t.Fatalf("%s: other keys lost:\n%s", tc.name, data)
			}
			if strings.Contains(tc.in, "call_timeout") && (s.MCPCallTimeout() != 2*time.Minute || !strings.Contains(data, "# longer calls")) {
				t.Fatalf("%s: other mcp keys lost:\n%s", tc.name, data)
			}
			if strings.Contains(tc.in, "# my settings") && !strings.Contains(data, "# my settings") {
				t.Fatalf("%s: comment lost:\n%s", tc.name, data)
			}
		}
	}
}

// SetAgentConfig writes agent_config, keeps the other keys, and refuses a
// value that Load would refuse.
func TestSetAgentConfig(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.yaml")
	if err := os.WriteFile(p, []byte("backend: gvisor # pinned\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := NewLive(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{AgentConfigShare, AgentConfigOff} {
		if err := l.SetAgentConfig(v); err != nil {
			t.Fatal(err)
		}
		s, data := loadFile(t, p)
		if l.Get().AgentConfig != v || s.AgentConfig != v || !strings.Contains(data, "# pinned") {
			t.Errorf("%s: %q, the file has %q", v, l.Get().AgentConfig, data)
		}
	}
	for _, v := range []string{"", "yes"} {
		if err := l.SetAgentConfig(v); err == nil || l.Get().AgentConfig != AgentConfigOff {
			t.Errorf("%q: %v, now %q", v, err, l.Get().AgentConfig)
		}
	}
}

// SetMCPGateway does not change a file with an error.
func TestSetMCPGatewayBadFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.yaml")
	in := "mcp:\n  call_timeout: 1h\n"
	if err := os.WriteFile(p, []byte(in), 0o600); err != nil {
		t.Fatal(err)
	}
	l, _ := NewLive(p)
	err := l.SetMCPGateway(false)
	var fe *FileError
	if err == nil || !errors.As(err, &fe) {
		t.Fatalf("error %v, want a *FileError", err)
	}
	if data, _ := os.ReadFile(p); string(data) != in {
		t.Fatalf("the file changed:\n%s", data)
	}
}

// A reload applies the new keys at once, and keeps the old settings when
// the new file has an error.
func TestReloadRemoteMCPSinkKeys(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.yaml")
	first := "event_sinks:\n  - {name: a, type: jsonl, path: /a}\ncredentials:\n  rate_limits:\n    anthropic: 10/m\n"
	if err := os.WriteFile(p, []byte(first), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := NewLive(p)
	if err != nil {
		t.Fatal(err)
	}
	second := "event_sinks:\n  - {name: b, type: syslog}\ncredentials:\n  rate_limits:\n    anthropic: 20/m\nremote:\n  ssh: false\n  tls:\n    listen: 127.0.0.1:7443\ndrivers:\n  plugins:\n    - {name: p, path: /p, sha256: " + strings.Repeat("ab", 32) + "}\n"
	if err := os.WriteFile(p, []byte(second), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := l.Reload(); err != nil {
		t.Fatal(err)
	}
	got := l.Get()
	if len(got.EventSinks) != 1 || got.EventSinks[0].Name != "b" || got.Credentials.RateLimits["anthropic"].N != 20 ||
		got.RemoteSSHEnabled() || got.Remote.TLS.Listen != "127.0.0.1:7443" || len(got.Drivers.Plugins) != 1 {
		t.Fatalf("after reload: %+v", got)
	}
	for _, bad := range []string{
		"credentials:\n  rate_limits:\n    anthropic: 20/d\n",
		"remote:\n  tls:\n    listen: nowhere\n",
		"drivers:\n  plugins:\n    - {name: gvisor, path: /p, sha256: " + strings.Repeat("ab", 32) + "}\n",
		"credential_helpers:\n  timeout: 1h\n",
	} {
		if err := os.WriteFile(p, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := l.Reload(); err == nil {
			t.Errorf("%q: no error", bad)
		}
		if got := l.Get(); len(got.EventSinks) != 1 || got.EventSinks[0].Name != "b" || got.Credentials.RateLimits["anthropic"].N != 20 {
			t.Fatalf("%q: a bad reload changed the settings: %+v", bad, got)
		}
	}
	// A bad event sink does not stop the reload of the other settings, and
	// it does not stop a change of a setting. The change keeps the sink.
	if err := os.WriteFile(p, []byte("event_sinks:\n  - {name: c, type: kafka}\n  - {name: d, queue: x}\ncredentials:\n  rate_limits:\n    anthropic: 30/m\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := l.Reload(); err != nil {
		t.Fatal(err)
	}
	if err := l.SetApprovals(true, time.Minute); err != nil {
		t.Fatal(err)
	}
	if got := l.Get(); got.Credentials.RateLimits["anthropic"].N != 30 || !got.Approvals.Enabled || len(got.EventSinks) != 2 || got.EventSinks[0].Type != "kafka" || got.EventSinks[1].LoadError == "" {
		t.Fatalf("after a reload with a bad sink: %+v", got)
	}
	if b, err := os.ReadFile(p); err != nil || !strings.Contains(string(b), "queue: x") {
		t.Errorf("the file lost the bad sink: %v\n%s", err, b)
	}
}
