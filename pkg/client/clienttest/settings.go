package clienttest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The endpoints of the daemon settings. The fake keeps the settings in
// Settings, and checks a change with the rules of the daemon. A resources
// value of 0 gives back the default of the fake: the value of Settings at
// the start of the fake.

// Defaults of the settings of the fake daemon.
const (
	fakeCPUs   = 2
	fakeMemory = 4 << 30
	fakeDisk   = 64 << 30
	// fakeSettingsFile is the settings file that the fake reports. The
	// fake does not write it.
	fakeSettingsFile = "/home/user/.config/sandpit/settings.yaml"
)

// defaultSettings returns the settings of a new fake daemon.
func defaultSettings() api.DaemonSettings {
	return api.DaemonSettings{
		Backend:   "auto",
		Resources: api.Resources{Cpus: ptr(fakeCPUs), MemoryBytes: ptr(int64(fakeMemory)), DiskBytes: ptr(int64(fakeDisk))},
		File:      fakeSettingsFile,

		PortsAutoPublish: ptr(api.PortsAutoPublishOff),
	}
}

// GetDaemonSettings implements api.ServerInterface.
func (s *Server) GetDaemonSettings(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	writeJSON(w, http.StatusOK, s.settingsLocked())
}

// settingsLocked returns the settings of the answers. The template
// settings are in templateimport.go, and the MCP gateway settings in
// mcp.go. The caller holds s.mu.
func (s *Server) settingsLocked() api.DaemonSettings {
	out := s.Settings
	s.fillSettingsImport(&out)
	s.fillSettingsMCP(&out)
	return out
}

// UpdateDaemonSettings implements api.ServerInterface. As in the daemon, a
// field that the request does not have does not change.
func (s *Server) UpdateDaemonSettings(w http.ResponseWriter, r *http.Request) {
	var u api.DaemonSettingsUpdate
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&u); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_argument", "bad JSON body: "+err.Error(), "")
		return
	}
	if msg := checkSettings(u); msg != "" {
		writeError(w, http.StatusBadRequest, "invalid_argument", msg, "")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.FailSettings; e != nil {
		writeError(w, statusOf(e.Code), e.Code, e.Message, deref(e.Hint))
		return
	}
	// The MCP gateway settings are in mcp.go. As in the daemon, they come
	// before the other changes.
	if e := s.updateSettingsMCP(u); e != nil {
		writeAPIError(w, e)
		return
	}
	if u.AgentConfig != nil {
		s.Settings.AgentConfig = ptr(string(*u.AgentConfig))
	}
	def := defaultSettings().Resources
	if u.Backend != nil {
		s.Settings.Backend = *u.Backend
	}
	if res := u.Resources; res != nil {
		if res.Cpus != nil {
			s.Settings.Resources.Cpus = ptr(*res.Cpus)
			if *res.Cpus == 0 {
				s.Settings.Resources.Cpus = def.Cpus
			}
		}
		if res.MemoryBytes != nil {
			s.Settings.Resources.MemoryBytes = ptr(*res.MemoryBytes)
			if *res.MemoryBytes == 0 {
				s.Settings.Resources.MemoryBytes = def.MemoryBytes
			}
		}
		if res.DiskBytes != nil {
			s.Settings.Resources.DiskBytes = ptr(*res.DiskBytes)
			if *res.DiskBytes == 0 {
				s.Settings.Resources.DiskBytes = def.DiskBytes
			}
		}
	}
	writeJSON(w, http.StatusOK, s.settingsLocked())
}

// checkSettings checks a settings change with the rules of the daemon, and
// returns the error message, or "".
func checkSettings(u api.DaemonSettingsUpdate) string {
	if u.Backend != nil && !slices.Contains([]string{"auto", "gvisor", "libkrun", "vz", "microvm", "openvmm"}, *u.Backend) {
		return fmt.Sprintf("backend must be auto, gvisor, libkrun, vz, microvm or openvmm, not %q", *u.Backend)
	}
	if v := u.AgentConfig; v != nil && !v.Valid() {
		return fmt.Sprintf("agent_config must be share or off, not %q", string(*v))
	}
	r := u.Resources
	if r == nil {
		return ""
	}
	switch {
	case r.Cpus != nil && (*r.Cpus < 0 || *r.Cpus > 256):
		return fmt.Sprintf("resources.cpus must be from 0 to 256, not %d", *r.Cpus)
	case r.MemoryBytes != nil && (*r.MemoryBytes < 0 || *r.MemoryBytes > 0 && *r.MemoryBytes < 256<<20):
		return fmt.Sprintf("resources.memory_bytes must be 0 or at least 256 MiB (%d bytes), not %d", 256<<20, *r.MemoryBytes)
	case r.DiskBytes != nil && (*r.DiskBytes < 0 || *r.DiskBytes > 0 && *r.DiskBytes < 1<<30):
		return fmt.Sprintf("resources.disk_bytes must be 0 or at least 1 GiB (%d bytes), not %d", 1<<30, *r.DiskBytes)
	case r.MemoryBytes != nil && *r.MemoryBytes > 1<<50:
		return fmt.Sprintf("resources.memory_bytes must be at most 1 PiB (%d bytes), not %d", int64(1<<50), *r.MemoryBytes)
	case r.DiskBytes != nil && *r.DiskBytes > 1<<50:
		return fmt.Sprintf("resources.disk_bytes must be at most 1 PiB (%d bytes), not %d", int64(1<<50), *r.DiskBytes)
	}
	return ""
}
