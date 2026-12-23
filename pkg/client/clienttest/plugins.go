package clienttest

import (
	"net/http"
	"runtime"
	"slices"
	"sync"
	"weak"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The driver plug-ins. The fake keeps the list in memory. With no
// SetDriverPlugins, the list is empty, as on a daemon with no
// drivers.plugins. The fake starts no program, and it does not add the
// plug-ins to Info.Backends: a test that needs a plug-in backend adds it
// there with the kind plugin.

// pluginFakeStates holds the driver plug-ins of each fake daemon. Server
// has no field for them, so the fake keeps them here. A weak pointer is
// the key, so the data goes away with the server.
var pluginFakeStates struct {
	mu sync.Mutex
	m  map[weak.Pointer[Server]][]api.DriverPlugin
}

// SetDriverPlugins sets the driver plug-ins that GET /v1/system/plugins
// lists, in this order. Do not call it between Lock and Unlock.
func (s *Server) SetDriverPlugins(items []api.DriverPlugin) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := make([]api.DriverPlugin, len(items))
	for i, p := range items {
		cp[i] = clonePlugin(p)
	}
	wp := weak.Make(s)
	pluginFakeStates.mu.Lock()
	defer pluginFakeStates.mu.Unlock()
	if pluginFakeStates.m == nil {
		pluginFakeStates.m = map[weak.Pointer[Server]][]api.DriverPlugin{}
	}
	if _, ok := pluginFakeStates.m[wp]; !ok {
		runtime.AddCleanup(s, func(wp weak.Pointer[Server]) {
			pluginFakeStates.mu.Lock()
			delete(pluginFakeStates.m, wp)
			pluginFakeStates.mu.Unlock()
		}, wp)
	}
	pluginFakeStates.m[wp] = cp
}

// driverPluginsLocked returns a copy of the driver plug-ins of s. The
// caller holds s.mu.
func (s *Server) driverPluginsLocked() []api.DriverPlugin {
	pluginFakeStates.mu.Lock()
	defer pluginFakeStates.mu.Unlock()
	items := pluginFakeStates.m[weak.Make(s)]
	out := make([]api.DriverPlugin, len(items))
	for i, p := range items {
		out[i] = clonePlugin(p)
	}
	return out
}

// clonePlugin returns a deep copy of p.
func clonePlugin(p api.DriverPlugin) api.DriverPlugin {
	if p.Capabilities != nil {
		c := slices.Clone(*p.Capabilities)
		p.Capabilities = &c
	}
	if p.Error != nil {
		e := *p.Error
		p.Error = &e
	}
	if p.Kind != nil {
		k := *p.Kind
		p.Kind = &k
	}
	return p
}

// ListDriverPlugins implements api.ServerInterface.
func (s *Server) ListDriverPlugins(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	items := s.driverPluginsLocked()
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, api.DriverPluginList{Items: items})
}
