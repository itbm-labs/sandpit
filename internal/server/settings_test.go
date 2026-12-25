package server

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// writeSettingsFile writes settings.yaml of the harness.
func (h *harness) writeSettingsFile(data string) {
	h.t.Helper()
	if err := os.WriteFile(h.paths.SettingsFile(), []byte(data), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

// readSettingsFile returns the content of settings.yaml of the harness.
func (h *harness) readSettingsFile() string {
	h.t.Helper()
	data, err := os.ReadFile(h.paths.SettingsFile())
	if err != nil {
		h.t.Fatal(err)
	}
	return string(data)
}

// checkDaemonSettings checks the backend, the resources and the file of a
// settings answer.
func (h *harness) checkDaemonSettings(got api.DaemonSettings, backend string, cpus int, mem, disk int64) {
	h.t.Helper()
	if got.Backend != backend || deref(got.Resources.Cpus) != cpus || deref(got.Resources.MemoryBytes) != mem ||
		deref(got.Resources.DiskBytes) != disk || got.File != h.paths.SettingsFile() {
		h.t.Fatalf("settings %s %d %d %d %q; want %s %d %d %d %q", got.Backend, deref(got.Resources.Cpus),
			deref(got.Resources.MemoryBytes), deref(got.Resources.DiskBytes), got.File, backend, cpus, mem, disk, h.paths.SettingsFile())
	}
}

// With no settings file, the settings are the defaults of the host.
func TestDaemonSettingsDefaults(t *testing.T) {
	h := newHarness(t)
	def := config.Defaults()
	var got api.DaemonSettings
	h.expect(http.StatusOK, "GET", "/v1/system/settings", nil, &got)
	h.checkDaemonSettings(got, "auto", def.Resources.CPUs, int64(def.Resources.Memory), int64(def.Resources.Disk))

	// A value of 0 in the file also means the default of the host, as for
	// a new sandbox.
	h.writeSettingsFile("backend: gvisor\nresources:\n  cpus: 0\n  memory: 0\n  disk: 2GiB\n")
	if err := h.live.Reload(); err != nil {
		t.Fatal(err)
	}
	h.expect(http.StatusOK, "GET", "/v1/system/settings", nil, &got)
	h.checkDaemonSettings(got, "gvisor", def.Resources.CPUs, int64(def.Resources.Memory), 2<<30)
}

// The settings answer tells what happens with the ports that programs in a
// sandbox listen on.
func TestDaemonSettingsAutoPublish(t *testing.T) {
	h := newHarness(t)
	for _, tc := range []struct {
		file string
		want api.DaemonSettingsPortsAutoPublish
	}{
		{"", api.PortsAutoPublishOff},
		{"ports:\n  auto_publish: ask\n", api.PortsAutoPublishAsk},
		{"ports:\n  auto_publish: on\n", api.PortsAutoPublishOn},
	} {
		h.writeSettingsFile(tc.file)
		if err := h.live.Reload(); err != nil {
			t.Fatal(err)
		}
		var got api.DaemonSettings
		h.expect(http.StatusOK, "GET", "/v1/system/settings", nil, &got)
		if deref(got.PortsAutoPublish) != tc.want {
			t.Errorf("ports_auto_publish %q with the file %q, want %q", deref(got.PortsAutoPublish), tc.file, tc.want)
		}
	}
}

// A change writes only the keys of the request, keeps the comments and the
// other keys of the file, and applies at once to the settings in memory.
func TestDaemonSettingsUpdate(t *testing.T) {
	h := newHarness(t)
	def := config.Defaults().Resources
	h.writeSettingsFile("# My settings.\nbackend: gvisor # the default\nresources:\n  # Two CPUs are enough.\n  cpus: 2\napprovals:\n  enabled: true\n")
	if err := h.live.Reload(); err != nil {
		t.Fatal(err)
	}
	var got api.DaemonSettings
	h.expect(http.StatusOK, "GET", "/v1/system/settings", nil, &got)
	h.checkDaemonSettings(got, "gvisor", 2, int64(def.Memory), int64(def.Disk))

	// Only the memory: the cpus key stays, and the disk key stays out.
	h.expect(http.StatusOK, "PUT", "/v1/system/settings", map[string]any{"resources": map[string]any{"memory_bytes": 512 << 20}}, &got)
	h.checkDaemonSettings(got, "gvisor", 2, 512<<20, int64(def.Disk))
	file := h.readSettingsFile()
	for _, want := range []string{"# My settings.", "backend: gvisor # the default", "# Two CPUs are enough.", "cpus: 2", "memory: 512MiB", "enabled: true"} {
		if !strings.Contains(file, want) {
			t.Errorf("the file has no %q:\n%s", want, file)
		}
	}
	if strings.Contains(file, "disk") {
		t.Errorf("the file has a disk key:\n%s", file)
	}
	if s := h.live.Get(); s.Resources.Memory != 512<<20 || s.Resources.CPUs != 2 || !s.Approvals.Enabled {
		t.Errorf("settings in memory: %+v, approvals %+v", s.Resources, s.Approvals)
	}

	// The backend and all resources.
	h.expect(http.StatusOK, "PUT", "/v1/system/settings", map[string]any{
		"backend":   "libkrun",
		"resources": map[string]any{"cpus": 4, "memory_bytes": 8 << 30, "disk_bytes": 100 << 30},
	}, &got)
	h.checkDaemonSettings(got, "libkrun", 4, 8<<30, 100<<30)
	file = h.readSettingsFile()
	for _, want := range []string{"backend: libkrun # the default", "cpus: 4", "memory: 8GiB", "disk: 100GiB"} {
		if !strings.Contains(file, want) {
			t.Errorf("the file has no %q:\n%s", want, file)
		}
	}

	// A zero value removes its key, so the default of the host applies.
	h.expect(http.StatusOK, "PUT", "/v1/system/settings", map[string]any{"resources": map[string]any{"cpus": 0, "disk_bytes": 0}}, &got)
	h.checkDaemonSettings(got, "libkrun", def.CPUs, 8<<30, int64(def.Disk))
	file = h.readSettingsFile()
	if strings.Contains(file, "cpus") || strings.Contains(file, "disk") || !strings.Contains(file, "memory: 8GiB") {
		t.Errorf("the file after zero values:\n%s", file)
	}

	// A request with no change does not write the file.
	before := h.readSettingsFile()
	for _, body := range []any{map[string]any{}, map[string]any{"resources": map[string]any{}}} {
		h.expect(http.StatusOK, "PUT", "/v1/system/settings", body, &got)
		h.checkDaemonSettings(got, "libkrun", def.CPUs, 8<<30, int64(def.Disk))
	}
	if after := h.readSettingsFile(); after != before {
		t.Errorf("a request with no change wrote the file:\n%s", after)
	}

	logs := h.logs.String()
	for _, want := range []string{`"msg":"daemon settings changed","backend":"libkrun","cpus":4`, `"msg":"daemon settings changed","memory_bytes":536870912`} {
		if !strings.Contains(logs, want) {
			t.Errorf("the log has no %s:\n%s", want, logs)
		}
	}
	if n := strings.Count(logs, "daemon settings changed"); n != 3 {
		t.Errorf("the log has %d changes, want 3:\n%s", n, logs)
	}
}

// A change to an empty file or to a file that does not exist makes only
// the keys of the request.
func TestDaemonSettingsNewFile(t *testing.T) {
	h := newHarness(t)
	if err := os.Remove(h.paths.SettingsFile()); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var got api.DaemonSettings
	h.expect(http.StatusOK, "PUT", "/v1/system/settings", map[string]any{"resources": map[string]any{"disk_bytes": 2 << 30}}, &got)
	if file := h.readSettingsFile(); file != "resources:\n  disk: 2GiB\n" {
		t.Errorf("new file:\n%s", file)
	}
	h.writeSettingsFile("")
	h.expect(http.StatusOK, "PUT", "/v1/system/settings", map[string]any{"backend": "gvisor"}, &got)
	if file := h.readSettingsFile(); file != "backend: gvisor\n" {
		t.Errorf("empty file:\n%s", file)
	}
}

// Bad values give invalid_argument, and the file does not change. The
// limits themselves are good values.
func TestDaemonSettingsInvalid(t *testing.T) {
	h := newHarness(t)
	const start = "# Keep.\nbackend: gvisor\n"
	h.writeSettingsFile(start)
	for _, tc := range []struct {
		body any
		want string
	}{
		{map[string]any{"backend": "qemu"}, `backend must be auto, gvisor, libkrun, vz, microvm or openvmm, not "qemu"`},
		{map[string]any{"backend": ""}, `backend must be auto`},
		{map[string]any{"backend": "GVISOR"}, `backend must be auto`},
		{map[string]any{"resources": map[string]any{"cpus": -1}}, "resources.cpus must be from 0 to 256, not -1"},
		{map[string]any{"resources": map[string]any{"cpus": 257}}, "resources.cpus must be from 0 to 256, not 257"},
		{map[string]any{"resources": map[string]any{"memory_bytes": 1}}, "resources.memory_bytes must be 0 or at least 256 MiB"},
		{map[string]any{"resources": map[string]any{"memory_bytes": 256<<20 - 1}}, "resources.memory_bytes must be 0 or at least 256 MiB"},
		{map[string]any{"resources": map[string]any{"memory_bytes": -1}}, "resources.memory_bytes must be 0 or at least 256 MiB"},
		{map[string]any{"resources": map[string]any{"disk_bytes": 1<<30 - 1}}, "resources.disk_bytes must be 0 or at least 1 GiB"},
		{map[string]any{"resources": map[string]any{"disk_bytes": -5}}, "resources.disk_bytes must be 0 or at least 1 GiB"},
		{map[string]any{"resources": map[string]any{"memory_bytes": int64(1<<50 + 1)}}, "resources.memory_bytes must be at most 1 PiB"},
		{map[string]any{"resources": map[string]any{"memory_bytes": int64(math.MaxInt64)}}, "resources.memory_bytes must be at most 1 PiB"},
		{map[string]any{"resources": map[string]any{"disk_bytes": int64(1<<53 + 1)}}, "resources.disk_bytes must be at most 1 PiB"},
		{map[string]any{"backend": "gvisor", "resources": map[string]any{"cpus": 1, "disk_bytes": 1}}, "resources.disk_bytes"},
		{map[string]any{"resources": map[string]any{"cpus": "two"}}, "bad JSON body"},
		{map[string]any{"approvals": true}, "bad JSON body"},
		{[]byte("not json"), "bad JSON body"},
	} {
		e := h.expectError(http.StatusBadRequest, "invalid_argument", "PUT", "/v1/system/settings", tc.body)
		if !strings.Contains(e.Message, tc.want) {
			t.Errorf("%v: message %q, want %q", tc.body, e.Message, tc.want)
		}
	}
	if file := h.readSettingsFile(); file != start {
		t.Errorf("bad requests changed the file:\n%s", file)
	}
	var got api.DaemonSettings
	h.expect(http.StatusOK, "PUT", "/v1/system/settings", map[string]any{
		"backend":   "openvmm",
		"resources": map[string]any{"cpus": 256, "memory_bytes": 256 << 20, "disk_bytes": 1 << 30},
	}, &got)
	h.checkDaemonSettings(got, "openvmm", 256, 256<<20, 1<<30)
	// The largest sizes come back as they are.
	h.expect(http.StatusOK, "PUT", "/v1/system/settings", map[string]any{
		"resources": map[string]any{"memory_bytes": 1 << 50, "disk_bytes": 1<<50 - 1},
	}, &got)
	h.checkDaemonSettings(got, "openvmm", 256, 1<<50, 1<<50-1)
	if s := h.live.Get().Resources; s.Memory != 1<<50 || s.Disk != 1<<50-1 {
		t.Errorf("settings in memory after the largest sizes: %+v", s)
	}
}

// A settings file with an error does not change, and the answer is
// conflict. The settings in memory stay.
func TestDaemonSettingsBadFile(t *testing.T) {
	h := newHarness(t)
	def := config.Defaults().Resources
	for _, bad := range []string{
		"backend: gvisor\nresources: [\n",
		"backend: qemu\n",
		"resources:\n  cpus: many\n",
		"- a list\n",
	} {
		h.writeSettingsFile(bad)
		for _, body := range []any{
			map[string]any{"backend": "gvisor"},
			map[string]any{"resources": map[string]any{"cpus": 1}},
			map[string]any{},
		} {
			e := h.expectError(http.StatusConflict, "conflict", "PUT", "/v1/system/settings", body)
			if !strings.Contains(e.Message, h.paths.SettingsFile()) || e.Hint == nil || !strings.Contains(*e.Hint, "Fix the error in the settings file") {
				t.Errorf("%q, %v: error %q, hint %v", bad, body, e.Message, e.Hint)
			}
		}
		if file := h.readSettingsFile(); file != bad {
			t.Errorf("the bad file changed to:\n%s", file)
		}
		var got api.DaemonSettings
		h.expect(http.StatusOK, "GET", "/v1/system/settings", nil, &got)
		h.checkDaemonSettings(got, "auto", def.CPUs, int64(def.Memory), int64(def.Disk))
	}
}

// Changes at the same time do not lose each other: each change reads the
// keys of the file and writes them all again.
func TestDaemonSettingsConcurrent(t *testing.T) {
	h := newHarness(t)
	const n = 15
	var wg sync.WaitGroup
	for _, field := range []string{"cpus", "disk_bytes"} {
		wg.Go(func() {
			for i := range n {
				v := int64(i%3 + 1)
				if field == "disk_bytes" {
					v <<= 30
				}
				resp, body := h.do("PUT", "/v1/system/settings", map[string]any{"resources": map[string]any{field: v}})
				if resp.StatusCode != http.StatusOK {
					t.Errorf("PUT %s: %d %s", field, resp.StatusCode, body)
					return
				}
			}
		})
	}
	wg.Wait()
	last := int64((n-1)%3 + 1)
	s := h.live.Get().Resources
	if int64(s.CPUs) != last || int64(s.Disk) != last<<30 {
		t.Errorf("settings after the changes: %+v; want %d CPUs and %d GiB", s, last, last)
	}
	file := h.readSettingsFile()
	if !strings.Contains(file, fmt.Sprintf("cpus: %d\n", last)) || !strings.Contains(file, fmt.Sprintf("disk: %dGiB\n", last)) {
		t.Errorf("file after the changes:\n%s", file)
	}
}

// The SDK reads and changes the settings of the daemon and of the fake
// daemon, and maps a bad value to a *client.Error.
func TestDaemonSettingsSDK(t *testing.T) {
	h := newHarness(t)
	fake := clienttest.New(t)
	fc, err := client.New(fake.Host())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for i, c := range []*client.Client{serveLocal(t, h), fc} {
		before, err := c.DaemonSettings(ctx)
		if err != nil || before.Backend != "auto" || before.File == "" || deref(before.Resources.Cpus) < 1 {
			t.Fatalf("client %d: DaemonSettings = %+v, %v", i, before, err)
		}
		backend, cpus := "gvisor", 3
		got, err := c.UpdateDaemonSettings(ctx, api.DaemonSettingsUpdate{Backend: &backend, Resources: &api.Resources{Cpus: &cpus}})
		if err != nil || got.Backend != "gvisor" || deref(got.Resources.Cpus) != 3 ||
			deref(got.Resources.MemoryBytes) != deref(before.Resources.MemoryBytes) || deref(got.Resources.DiskBytes) != deref(before.Resources.DiskBytes) {
			t.Errorf("client %d: UpdateDaemonSettings = %+v, %v", i, got, err)
		}
		if again, err := c.DaemonSettings(ctx); err != nil || again.Backend != "gvisor" || deref(again.Resources.Cpus) != 3 {
			t.Errorf("client %d: DaemonSettings after the change = %+v, %v", i, again, err)
		}
		// The configuration of the user for the agents has no value at
		// first: then the command line offers it.
		share, wrong := api.Share, api.DaemonSettingsUpdateAgentConfig("yes")
		if before.AgentConfig != nil {
			t.Errorf("client %d: agent_config is %q at first", i, *before.AgentConfig)
		}
		if got, err := c.UpdateDaemonSettings(ctx, api.DaemonSettingsUpdate{AgentConfig: &share}); err != nil || deref(got.AgentConfig) != "share" || got.Backend != "gvisor" {
			t.Errorf("client %d: agent_config: %+v, %v", i, got, err)
		}
		// Zero gives the default back.
		zero := 0
		if got, err := c.UpdateDaemonSettings(ctx, api.DaemonSettingsUpdate{Resources: &api.Resources{Cpus: &zero}}); err != nil ||
			deref(got.Resources.Cpus) != deref(before.Resources.Cpus) {
			t.Errorf("client %d: UpdateDaemonSettings with 0 CPUs = %+v, %v", i, got, err)
		}
		bad := int64(1 << 20)
		_, err = c.UpdateDaemonSettings(ctx, api.DaemonSettingsUpdate{Resources: &api.Resources{MemoryBytes: &bad}})
		var e *client.Error
		if !errors.As(err, &e) || e.Status != http.StatusBadRequest || e.Code != client.CodeInvalid ||
			!strings.Contains(e.Message, "resources.memory_bytes") {
			t.Errorf("client %d: a bad memory size gives %#v", i, err)
		}
		huge := int64(1<<50 + 1)
		if _, err := c.UpdateDaemonSettings(ctx, api.DaemonSettingsUpdate{Resources: &api.Resources{DiskBytes: &huge}}); !errors.As(err, &e) ||
			e.Code != client.CodeInvalid || !strings.Contains(e.Message, "resources.disk_bytes must be at most 1 PiB") {
			t.Errorf("client %d: a disk size above 1 PiB gives %#v", i, err)
		}
		if _, err := c.UpdateDaemonSettings(ctx, api.DaemonSettingsUpdate{AgentConfig: &wrong}); !errors.As(err, &e) || e.Code != client.CodeInvalid ||
			!strings.Contains(e.Message, "share or off") {
			t.Errorf("client %d: a bad agent_config gives %#v", i, err)
		}
		unknown := "qemu"
		if _, err := c.UpdateDaemonSettings(ctx, api.DaemonSettingsUpdate{Backend: &unknown}); !errors.As(err, &e) || e.Code != client.CodeInvalid {
			t.Errorf("client %d: an unknown backend gives %#v", i, err)
		}
	}

	// The fake daemon can fail a change on purpose.
	fake.Lock()
	fake.FailSettings = &api.Error{Code: "conflict", Message: "read settings.yaml: bad"}
	fake.Unlock()
	backend := "gvisor"
	_, err = fc.UpdateDaemonSettings(ctx, api.DaemonSettingsUpdate{Backend: &backend})
	var e *client.Error
	if !errors.As(err, &e) || e.Status != http.StatusConflict || e.Code != client.CodeConflict {
		t.Errorf("FailSettings gives %#v", err)
	}
}
