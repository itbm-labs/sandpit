package server

import (
	"errors"
	"net/http"
	"os"
	"slices"
	"sync"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// The endpoints of the daemon settings: the default backend and the
// default resources of new sandboxes. They read and change settings.yaml
// through config.Live, so a change keeps the comments and the other keys
// of the file. A change applies to the sandboxes that are made after it.

// Limits of the daemon settings. The value 0 means the default of the
// host.
const (
	// maxSettingsCPUs is the largest number of CPUs.
	maxSettingsCPUs = 256
	// minSettingsMemory is the smallest memory size that is not 0.
	minSettingsMemory = 256 << 20
	// minSettingsDisk is the smallest disk size that is not 0.
	minSettingsDisk = 1 << 30
	// maxSettingsSize is the largest memory or disk size, 1 PiB. A larger
	// value is not real. Also, the settings file reads a size through a
	// float64, so a larger value can come back changed.
	maxSettingsSize = 1 << 50
)

// settingsBackends are the backend names that the settings accept, as
// config.Settings.Validate does.
var settingsBackends = []string{"auto", "gvisor", "libkrun", "vz", "microvm", "openvmm"}

// settingsMu orders the changes of the daemon settings. A change reads the
// resources keys of the file and then writes all of them again, so two
// changes at the same time must not mix.
var settingsMu sync.Mutex

// GetDaemonSettings implements api.ServerInterface.
func (s *server) GetDaemonSettings(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.daemonSettings())
}

// UpdateDaemonSettings implements api.ServerInterface. A field that the
// request does not have does not change. A resources field with the value
// 0 removes its key from the file, so the default of the host applies.
func (s *server) UpdateDaemonSettings(w http.ResponseWriter, r *http.Request) {
	var body api.DaemonSettingsUpdate
	if err := decodeJSON(w, r, &body); err != nil {
		s.writeError(w, r, err)
		return
	}
	if err := checkSettingsUpdate(body); err != nil {
		s.writeError(w, r, err)
		return
	}
	settingsMu.Lock()
	defer settingsMu.Unlock()
	// The values of the log line. They are not secret.
	var attrs []any
	// The MCP gateway settings are in mcp.go.
	if e := s.updateSettingsMCP(body, &attrs); e != nil {
		s.writeError(w, r, e)
		return
	}
	if v := body.AgentConfig; v != nil {
		if err := s.opts.Settings.SetAgentConfig(string(*v)); err != nil {
			s.writeError(w, r, err)
			return
		}
		attrs = append(attrs, "agent_config", string(*v))
	}
	backend := deref(body.Backend)
	u := body.Resources
	if u != nil && u.Cpus == nil && u.MemoryBytes == nil && u.DiskBytes == nil {
		u = nil
	}
	var res *config.Resources
	if u != nil {
		// SetDefaults writes all three keys, so start from the values
		// of the file. A key that the file does not have stays out.
		cur, err := fileResources(s.opts.Paths.SettingsFile())
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		if u.Cpus != nil {
			cur.CPUs = *u.Cpus
		}
		if u.MemoryBytes != nil {
			cur.Memory = config.ByteSize(*u.MemoryBytes)
		}
		if u.DiskBytes != nil {
			cur.Disk = config.ByteSize(*u.DiskBytes)
		}
		res = &cur
	}
	if err := s.opts.Settings.SetDefaults(backend, res); err != nil {
		s.writeError(w, r, err)
		return
	}
	if backend != "" {
		attrs = append(attrs, "backend", backend)
	}
	if u != nil && u.Cpus != nil {
		attrs = append(attrs, "cpus", *u.Cpus)
	}
	if u != nil && u.MemoryBytes != nil {
		attrs = append(attrs, "memory_bytes", *u.MemoryBytes)
	}
	if u != nil && u.DiskBytes != nil {
		attrs = append(attrs, "disk_bytes", *u.DiskBytes)
	}
	if len(attrs) > 0 {
		s.log.Info("daemon settings changed", attrs...)
	}
	writeJSON(w, http.StatusOK, s.daemonSettings())
}

// daemonSettings returns the current settings of new sandboxes. A
// resources value is the value of the file, or the default of the host
// when the file does not set it or sets 0, as for a new sandbox.
func (s *server) daemonSettings() api.DaemonSettings {
	cur := s.opts.Settings.Get()
	backend := cur.Backend
	if backend == "" {
		backend = "auto"
	}
	cpus, mem, disk := cur.Resources.CPUs, int64(cur.Resources.Memory), int64(cur.Resources.Disk)
	if cpus <= 0 || mem <= 0 || disk <= 0 {
		def := config.Defaults().Resources
		if cpus <= 0 {
			cpus = def.CPUs
		}
		if mem <= 0 {
			mem = int64(def.Memory)
		}
		if disk <= 0 {
			disk = int64(def.Disk)
		}
	}
	out := api.DaemonSettings{
		Backend:   backend,
		Resources: api.Resources{Cpus: &cpus, MemoryBytes: &mem, DiskBytes: &disk},
		File:      s.opts.Paths.SettingsFile(),
	}
	// The template settings are in templateimport.go, and the MCP
	// gateway settings in mcp.go.
	s.fillSettingsImport(&out)
	s.fillSettingsMCP(&out)
	out.AgentConfig = ptrIf(cur.AgentConfig)
	return out
}

// checkSettingsUpdate checks the values of a settings change.
func checkSettingsUpdate(b api.DaemonSettingsUpdate) error {
	if b.Backend != nil && !slices.Contains(settingsBackends, *b.Backend) {
		return invalid("backend must be auto, gvisor, libkrun, vz, microvm or openvmm, not %q", *b.Backend).
			withHint(`Give a backend name, for example {"backend": "gvisor"}.`)
	}
	if v := b.AgentConfig; v != nil && !v.Valid() {
		return invalid("agent_config must be share or off, not %q", string(*v)).
			withHint(`Give a value, for example {"agent_config": "share"}.`)
	}
	u := b.Resources
	if u == nil {
		return nil
	}
	if u.Cpus != nil && (*u.Cpus < 0 || *u.Cpus > maxSettingsCPUs) {
		return invalid("resources.cpus must be from 0 to %d, not %d", maxSettingsCPUs, *u.Cpus).
			withHint("Use 0 for the default of the host.")
	}
	if u.MemoryBytes != nil && (*u.MemoryBytes < 0 || *u.MemoryBytes > 0 && *u.MemoryBytes < minSettingsMemory) {
		return invalid("resources.memory_bytes must be 0 or at least 256 MiB (%d bytes), not %d", minSettingsMemory, *u.MemoryBytes).
			withHint("Use 0 for the default of the host.")
	}
	if u.DiskBytes != nil && (*u.DiskBytes < 0 || *u.DiskBytes > 0 && *u.DiskBytes < minSettingsDisk) {
		return invalid("resources.disk_bytes must be 0 or at least 1 GiB (%d bytes), not %d", minSettingsDisk, *u.DiskBytes).
			withHint("Use 0 for the default of the host.")
	}
	for _, f := range []struct {
		key string
		v   *int64
	}{{"memory_bytes", u.MemoryBytes}, {"disk_bytes", u.DiskBytes}} {
		if f.v != nil && *f.v > maxSettingsSize {
			return invalid("resources.%s must be at most 1 PiB (%d bytes), not %d", f.key, int64(maxSettingsSize), *f.v)
		}
	}
	return nil
}

// fileResources returns the resources keys of the settings file at path.
// A key that the file does not have is 0. A missing file has no keys. An
// error in the content of the file is a *config.FileError.
func fileResources(path string) (config.Resources, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return config.Resources{}, nil
	}
	if err != nil {
		return config.Resources{}, err
	}
	// Start from zero values, not from config.Defaults, so that a key
	// that the file does not have stays 0.
	var f struct {
		Resources config.Resources `yaml:"resources"`
	}
	if err := yaml.Unmarshal(data, &f); err != nil {
		return config.Resources{}, &config.FileError{Path: path, Err: err}
	}
	return f.Resources, nil
}
