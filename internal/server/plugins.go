package server

import (
	"net/http"

	"github.com/itbm/sandpit/pkg/api"
)

// The driver plug-ins. They are not available yet, so the endpoint
// answers 501 not_implemented, and the hook finds no plug-in.

// PluginLister lists the driver plug-ins (Options.Plugins).
type PluginLister interface{}

// ListDriverPlugins implements api.ServerInterface.
func (s *server) ListDriverPlugins(w http.ResponseWriter, r *http.Request) {
	s.writeError(w, r, phaseError("Driver plug-ins", 4))
}

// pluginBackendKind returns the kind plugin when the backend name is a
// driver plug-in. apiBackendKind calls it for a backend that is not
// built in. It returns false yet.
func pluginBackendKind(_ string) (api.BackendInfoKind, bool) {
	traceHook("pluginBackendKind")
	return "", false
}
