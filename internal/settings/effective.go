package settings

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/orgpolicy"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// Effective are the parts of the daemon, other than the settings file, that
// give a setting its value.
type Effective struct {
	// Getenv reads a variable of the environment of the daemon.
	Getenv func(string) string
	// SystemProxy returns the proxy of the settings of the operating system
	// for an HTTPS connection, or "", and tells if these settings have a
	// proxy script (PAC). Nil means that the system has no such settings.
	SystemProxy func() (proxy string, script bool)
	// Bundle and Status are the organisation policy that the daemon
	// applies. Bundle is nil when the state is not StateActive.
	Bundle *orgpolicy.Bundle
	Status orgpolicy.Status
}

// Apply changes the settings of list to the values that the daemon uses: a
// proxy of the environment or of the system, and the limits of the organisation policy. A
// setting that keeps its value can get a note.
func (e Effective) Apply(list []api.Setting) {
	at := map[string]*api.Setting{}
	for i := range list {
		at[list[i].Key] = &list[i]
	}
	e.applyEnv(at)
	if oc := orgpolicy.ConstraintsFor(e.Bundle, e.Status); oc != nil {
		e.applyOrg(at, oc)
	}
}

// proxyVars are the variables of the proxy of the daemon, in the order in
// which the gateway reads them for an HTTPS connection.
var proxyVars = []string{"https_proxy", "HTTPS_PROXY", "http_proxy", "HTTP_PROXY"}

// EnvProxy returns the variable of the environment with the proxy for an
// HTTPS connection, and its value, or empty texts when there is none.
func EnvProxy(getenv func(string) string) (name, value string) {
	for _, n := range proxyVars {
		if v := getenv(n); v != "" {
			return n, v
		}
	}
	return "", ""
}

// applyEnv gives network.upstream_proxy the proxy of the environment, else
// the proxy of the system. The gateway uses it when the settings have no
// proxy.
func (e Effective) applyEnv(at map[string]*api.Setting) {
	x := at["network.upstream_proxy"]
	if x == nil || e.Getenv == nil {
		return
	}
	name, value := EnvProxy(e.Getenv)
	if name == "" {
		e.applySystemProxy(x)
		return
	}
	if x.Text != "" {
		note(x, "The daemon does not use %s of its environment, because the settings have a proxy.", name)
		return
	}
	x.Value, x.Text, x.Summary = value, value, value
	x.Source = api.SettingSourceEnvironment
	note(x, "The value is from the variable %s of the daemon.", name)
}

// applySystemProxy gives x the proxy of the system when the settings and the
// environment have none. A setting with no value and with a note means that
// the system has a proxy script, which the daemon does not run.
func (e Effective) applySystemProxy(x *api.Setting) {
	if x.Text != "" || e.SystemProxy == nil {
		return
	}
	value, script := e.SystemProxy()
	switch {
	case value != "":
		x.Value, x.Text, x.Summary = value, value, value
		x.Source = api.SettingSourceSystem
		note(x, "The value is from the proxy settings of the operating system.")
	case script:
		note(x, "The operating system has a proxy script (PAC), and the daemon does not run proxy scripts. When your network needs a proxy, set this key.")
	}
}

// applyOrg applies the limits of the organisation policy.
func (e Effective) applyOrg(at map[string]*api.Setting, oc *orgpolicy.Constraints) {
	if oc.FailClosed() {
		note(at["backend"], "The organisation policy is not valid, so the daemon refuses new sandboxes. See: sandpit policy org show")
	} else if x := at["backend"]; x != nil && len(oc.Backends) > 0 {
		ok := strings.Join(oc.Backends, ", ")
		if x.Text == "auto" || oc.BackendAllowed(x.Text) {
			note(x, "The organisation policy permits only: %s.", ok)
		} else {
			note(x, "The organisation policy does not permit this backend, so the daemon refuses new sandboxes. It permits: %s.", ok)
		}
	}
	off := func(key string, allowed bool) {
		if x := at[key]; x != nil && !allowed {
			if x.Text == "true" {
				x.Value, x.Text, x.Summary = false, "false", "false"
				x.Source = api.SettingSourceOrganisation
			}
			note(x, "The organisation policy turns it off.")
		}
	}
	off("docker", oc.DockerAllowed())
	off("oauth.browser_shim", oc.BrowserShimAllowed())
	off("mirror.host_credentials", oc.MirrorHostCredentialsAllowed())
	off("approvals.enabled", !oc.FailClosed() && (e.Bundle == nil || e.Bundle.Doc.Network.Approvals.Allowed()))
	if x := at["drivers.plugins"]; x != nil && !oc.PluginsAllowed() {
		if x.Text != "" {
			x.Value, x.Text, x.Summary = []any{}, "", ""
			x.Source = api.SettingSourceOrganisation
		}
		note(x, "The organisation policy does not permit driver plug-ins.")
	}
	if !oc.SSHAgentAllowed() {
		note(at["ssh_agent.socket"], "The organisation policy does not permit the SSH agent in a sandbox.")
	}
	if len(oc.Helpers) > 0 {
		note(at["credential_helpers.dirs"], "The organisation policy permits only these credential helpers: %s.", strings.Join(oc.Helpers, ", "))
	}
	if n := len(oc.Sinks); n > 0 {
		note(at["event_sinks"], "The organisation policy adds %s.", count(n, "event sink"))
	}
	if e.Bundle != nil {
		if n := len(e.Bundle.Doc.Network.DecisionHooks); n > 0 {
			note(at["decision_hooks"], "The organisation policy adds %s.", count(n, "decision hook"))
		}
	}
}

// note adds a sentence to the note of x. x can be nil.
func note(x *api.Setting, format string, args ...any) {
	if x == nil {
		return
	}
	s := fmt.Sprintf(format, args...)
	if x.Note != nil {
		s = *x.Note + " " + s
	}
	x.Note = &s
}

func count(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %ss", n, one)
}

// Applies returns the times at which the changes of the settings apply, in
// the order of list and with no time two times.
func Applies(list []api.Setting) []string {
	var out []string
	seen := map[string]bool{}
	for _, x := range list {
		if w := cmp.Or(x.Applies, string(config.AppliesNow)); !seen[w] {
			seen[w] = true
			out = append(out, w)
		}
	}
	return out
}
