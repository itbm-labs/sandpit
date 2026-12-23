package server

import (
	"net/http"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The driver plug-ins (drivers.plugins). GET /v1/system/plugins lists the
// plug-ins of Options.Plugins and their state. BackendInfo.kind is plugin
// for each backend name that RegisterPluginBackends got.

// PluginLister lists the driver plug-ins (Options.Plugins).
type PluginLister interface {
	// DriverPlugins returns the plug-ins of the settings, in the order
	// of the settings. The state is running, failed or disabled.
	DriverPlugins() []api.DriverPlugin
}

// Limits of the text of a plug-in in the list.
const (
	// maxPluginText is the largest error text, in bytes.
	maxPluginText = 1024
	// maxPluginWord is the largest name, digest, kind or capability, in
	// bytes.
	maxPluginWord = 64
	// maxPluginPath is the largest path, in bytes.
	maxPluginPath = 4096
	// maxPluginCaps is the largest number of capabilities.
	maxPluginCaps = 32
)

// ListDriverPlugins implements api.ServerInterface. With no
// Options.Plugins, the list is empty.
func (s *server) ListDriverPlugins(w http.ResponseWriter, _ *http.Request) {
	items := []api.DriverPlugin{}
	if s.opts.Plugins != nil {
		for _, p := range s.opts.Plugins.DriverPlugins() {
			items = append(items, cleanDriverPlugin(p))
		}
	}
	writeJSON(w, http.StatusOK, api.DriverPluginList{Items: items})
}

// cleanDriverPlugin makes the text of a plug-in safe to show. The error,
// the kind and the capabilities can come from the plug-in program. A
// state that is not known becomes failed.
func cleanDriverPlugin(p api.DriverPlugin) api.DriverPlugin {
	out := api.DriverPlugin{
		Name:   pluginText(p.Name, maxPluginWord),
		Path:   pluginText(p.Path, maxPluginPath),
		Sha256: pluginText(p.Sha256, maxPluginWord),
		State:  p.State,
	}
	switch out.State {
	case api.DriverPluginStateRunning, api.DriverPluginStateFailed, api.DriverPluginStateDisabled:
	default:
		out.State = api.DriverPluginStateFailed
	}
	if p.Error != nil {
		out.Error = ptrIf(pluginText(*p.Error, maxPluginText))
	}
	if p.Kind != nil {
		out.Kind = ptrIf(pluginText(*p.Kind, maxPluginWord))
	}
	if p.Capabilities != nil {
		caps := make([]string, 0, min(len(*p.Capabilities), maxPluginCaps))
		for _, c := range *p.Capabilities {
			if len(caps) == maxPluginCaps {
				break
			}
			if c = pluginText(c, maxPluginWord); c != "" {
				caps = append(caps, c)
			}
		}
		out.Capabilities = &caps
	}
	return out
}

// pluginText replaces each control character, each line or paragraph
// separator, each bidirectional control and each byte that is not valid
// UTF-8 with a space, and cuts the text at limit bytes.
func pluginText(s string, limit int) string {
	var b strings.Builder
	for len(s) > 0 {
		r, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		if r == utf8.RuneError || unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029' {
			r = ' '
		}
		if b.Len()+utf8.RuneLen(r) > limit {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// pluginBackends are the backend names of the driver plug-ins
// (RegisterPluginBackends). The set only grows: the plug-ins of a daemon
// do not change while it runs.
var pluginBackends struct {
	mu    sync.Mutex
	names []string
}

// RegisterPluginBackends tells the API that the backend names are driver
// plug-ins, so that BackendInfo.kind is plugin for them. The daemon calls
// it once at its start, with the names of drivers.plugins. A name of a
// built-in backend has no effect: its kind does not change.
func RegisterPluginBackends(names ...string) {
	pluginBackends.mu.Lock()
	defer pluginBackends.mu.Unlock()
	for _, n := range names {
		if n != "" && !slices.Contains(pluginBackends.names, n) {
			pluginBackends.names = append(pluginBackends.names, n)
		}
	}
}

// pluginBackendKind returns the kind plugin when the backend name is a
// driver plug-in (RegisterPluginBackends). apiBackendKind calls it for a
// backend that is not built in.
func pluginBackendKind(name string) (api.BackendInfoKind, bool) {
	traceHook("pluginBackendKind")
	pluginBackends.mu.Lock()
	defer pluginBackends.mu.Unlock()
	if slices.Contains(pluginBackends.names, name) {
		return api.BackendInfoKindPlugin, true
	}
	return "", false
}
