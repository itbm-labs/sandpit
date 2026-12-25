package envfile

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/nearest"
	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// Limits of the plan texts. A longer text is cut, and the plan tells how much
// is missing, so that a file cannot hide the end of a line.
const (
	maxPlanValue = 256
	maxPlanLine  = 1024
)

// planQuote is quote for the plan. It tells how many bytes the cut removed.
func planQuote(s string, max int) string {
	q := quote(s, max)
	if len(s) > max {
		q += fmt.Sprintf(" (%d bytes in all; read the rest in the file)", len(s))
	}
	return q
}

// settings returns the parts of an entry that sensitive does not have, for the
// plan: the template, the backend, the limits, the mounts in the folder of
// the file, the shadow folders, the env variables and the agent arguments.
// The user accepts all of the file, so the plan shows all of it.
func settings(s *Spec, req api.SandboxCreate, sensitive []string) []Change {
	var out []Change
	add := func(sensitive bool, format string, args ...any) {
		out = append(out, Change{Text: fmt.Sprintf(format, args...), Sensitive: sensitive})
	}
	if s.Dev != nil {
		out = append(out, devSettings(s.Dev)...)
	}
	if s.Template != "" {
		// An image of another person has the programs that the agent runs.
		_, base := officialtemplates.LookupBase(s.Template)
		if !base {
			_, base = officialtemplates.BaseByRef(s.Template)
		}
		add(!base, "uses the template %s", quote(s.Template, maxPlanValue))
	}
	if s.Backend != "" && s.Backend != "auto" && s.Backend != "gvisor" {
		add(false, "uses the backend %s", s.Backend)
	}
	var res []string
	if n := s.Resources.CPUs; n > 0 {
		res = append(res, strconv.Itoa(n)+" CPUs")
	}
	if m := s.Resources.Memory; m != "" {
		res = append(res, m+" of memory")
	}
	if d := s.Resources.Disk; d != "" {
		res = append(res, d+" of disk")
	}
	if len(res) > 0 {
		add(false, "has at most %s", strings.Join(res, ", "))
	}
	if req.Mounts != nil {
		for _, m := range *req.Mounts {
			prefix := fmt.Sprintf("the mount %s -> %s (", cleanText(m.Source, 1024), cleanText(m.Destination, 1024))
			if !slices.ContainsFunc(sensitive, func(x string) bool { return strings.HasPrefix(x, prefix) }) {
				add(false, "mounts %s", mountText(m))
			}
		}
	}
	for _, p := range s.Shadows {
		add(false, "hides the folder %s of the workspace behind an empty folder of the sandbox", quote(p, maxPlanValue))
	}
	for _, k := range sortedKeys(s.Env) {
		why := riskyEnv(k)
		value := planQuote(s.Env[k], maxPlanValue)
		if SecretName(k) {
			value = "a value that the plan does not show, because the name is the one of a secret"
			if why == "" {
				why = "the sandbox can read the value; use secrets: for a secret"
			}
		}
		if why != "" {
			why = " (" + why + ")"
		}
		add(why != "", "sets the variable %s to %s%s", k, value, why)
	}
	if len(s.AgentArgs) > 0 {
		args := make([]string, 0, len(s.AgentArgs))
		for _, a := range s.AgentArgs {
			args = append(args, planQuote(a, maxPlanValue))
		}
		add(false, "starts the agent with the arguments %s", strings.Join(args, " "))
	}
	return out
}

// riskyEnv tells why the env variable name can change what the programs of
// the sandbox do, or "". Such a variable sends the traffic of a program to
// another server, or makes a program run other code.
func riskyEnv(name string) string {
	n := strings.ToUpper(name)
	switch {
	case strings.HasSuffix(n, "_PROXY"), strings.HasSuffix(n, "_BASE_URL"), strings.HasSuffix(n, "_API_URL"),
		strings.HasSuffix(n, "_ENDPOINT"), strings.HasSuffix(n, "_API_BASE"), strings.HasSuffix(n, "_REGISTRY"), strings.HasSuffix(n, "_INDEX_URL"):
		return "it can send the traffic of a program to another server"
	case strings.HasPrefix(n, "LD_"), strings.HasPrefix(n, "GIT_"),
		slices.Contains([]string{"PATH", "BASH_ENV", "ENV", "PROMPT_COMMAND", "NODE_OPTIONS", "PYTHONPATH", "PYTHONSTARTUP", "PERL5OPT", "RUBYOPT", "JAVA_TOOL_OPTIONS", "EDITOR", "VISUAL", "PAGER"}, n):
		return "it can make a program run other code"
	case strings.Contains(n, "SSL_") || strings.Contains(n, "_CA_") || strings.HasSuffix(n, "TLS_REJECT_UNAUTHORIZED"):
		return "it can change which servers a program trusts"
	}
	return ""
}

// SecretName tells if the name of a variable or an argument is probably the
// one of a secret. The plan can go to the log of a CI job, so it does not show the
// value.
func SecretName(name string) bool {
	n := strings.ReplaceAll(strings.ToUpper(name), "-", "_")
	for _, p := range []string{"SECRET", "PASSWORD", "PASSWD", "PASSPHRASE", "TOKEN", "CREDENTIAL", "PRIVATE_KEY", "API_KEY", "ACCESS_KEY", "APIKEY"} {
		if strings.Contains(n, p) {
			return true
		}
	}
	return false
}

// Details returns the items of the entry that Changes does not show. For a
// new sandbox, Changes has the rules, the ports and the secrets already. For a
// sandbox that exists, these are all the items that the entry gives it.
func (it *Item) Details() []Change {
	shown := map[string]bool{}
	for _, ch := range it.Changes() {
		shown[ch.Text] = true
	}
	var out []Change
	for _, s := range it.Sensitive {
		if shown[s] || it.Sandbox == nil && (strings.HasPrefix(s, "network rule: ") ||
			strings.HasPrefix(s, "defines the custom secret ") || strings.HasPrefix(s, "publishes the port ")) {
			continue
		}
		out = append(out, Change{Text: s, Sensitive: true})
	}
	for _, ch := range it.Settings {
		if !shown[ch.Text] {
			out = append(out, ch)
		}
	}
	return out
}

// checkAgent refuses an entry with an agent that the daemon does not have.
// The agent of a kit or of a template of the user can have any name, so the
// daemon checks it at the create.
func (f *File) checkAgent(ctx context.Context, c *client.Client, s *Spec) error {
	agent := s.agentOf()
	if _, ok := agents.Lookup(agent); ok || len(s.Kits) > 0 || s.Template != "" {
		return nil
	}
	list, err := c.ListAgents(ctx, false)
	if client.IsNotFound(err) {
		// An older daemon.
		return nil
	}
	if err != nil {
		return err
	}
	names := make([]string, 0, len(list))
	for _, a := range list {
		names = append(names, a.Name)
	}
	if slices.Contains(names, agent) {
		return nil
	}
	field := join("sandboxes", s.Key)
	help := "sandpit agent ls lists the agents"
	if near := nearest.Matches(agent, names); len(near) > 0 {
		help = "did you mean " + strings.Join(near, " or ") + "?"
	}
	if s.Agent == "" {
		return f.errAt(field, "the entry has no agent, and its key %s is not the name of an agent; add agent: to the entry. For a sandbox with no agent, use agent: shell", s.Key)
	}
	return f.errAt(field+".agent", "there is no agent %s; %s", quote(agent, 64), help)
}

// warnSamePorts adds a warning to each item with a host port that an earlier
// item has too: only one of the sandboxes can open it at a time.
func (p *Plan) warnSamePorts() {
	type owner struct {
		key string
		m   portfwd.Mapping
	}
	var seen []owner
	for _, it := range p.Items {
		for _, sp := range desiredPorts(it.Spec) {
			m := sp.Mapping()
			if i := slices.IndexFunc(seen, func(o owner) bool { return o.key != it.Key && o.m.Overlaps(m) }); i >= 0 {
				it.Warnings = append(it.Warnings, fmt.Sprintf("the entry %s publishes the host port %s too, and only one sandbox can use it at a time; give one of them another port", seen[i].key, m.HostAddr()))
			}
			seen = append(seen, owner{it.Key, m})
		}
	}
}
