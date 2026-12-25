// Package agentapi converts an agent to the model of the API. The daemon uses
// it for its answers. The CLI uses it to show an agent file before it sends
// the file to the daemon.
package agentapi

import (
	"maps"
	"slices"

	"github.com/itbm-labs/sandpit/internal/agentdef"
	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// Fill sets the fields of out that come from the adapter ag and from the
// agent file def: all the fields except the name, the source, and the fields
// of the template and of the file. def is nil for a built-in agent.
func Fill(out *api.AgentInfo, ag agents.Agent, def *agentdef.Definition) {
	out.Description = ag.Description
	if def != nil {
		fillFile(out, def)
	}
	if out.Kits == nil {
		// Without kits, the adapter gives the commands. With kits, the
		// workload kit gives them.
		out.Command = list(ag.Command)
		out.Prompt = list(ag.Prompt)
		out.PermissionFlags = list(ag.PermissionFlags)
		if ag.CanAsk() {
			yes := true
			out.CanAsk = &yes
		}
	}
	out.ModelProviders = list(ag.ModelProviders())
	out.Services = list(ag.Services)
	out.Hosts = list(ag.Rules)
	out.Env = table(ag.Env)
}

// fillFile sets the fields of out that only an agent file has.
func fillFile(out *api.AgentInfo, def *agentdef.Definition) {
	if def.Extends != "" {
		out.Extends = &def.Extends
	}
	out.Resume = list(def.Resume)
	var files []string
	for _, f := range def.Files {
		files = append(files, f.Path)
	}
	if def.WorkspaceTrust != nil {
		files = append(files, def.WorkspaceTrust.Path)
	}
	out.Files = list(files)
	if b := def.Build; b != nil {
		build := &api.AgentBuild{Hosts: list(b.Hosts), Install: make([]api.AgentInstall, 0, len(b.Install))}
		if b.Base != "" {
			build.Base = &b.Base
		}
		for _, in := range b.Install {
			build.Install = append(build.Install, api.AgentInstall{Run: in.Run, User: api.AgentInstallUser(in.User)})
		}
		out.Build = build
	}
	if len(def.Kits) > 0 {
		refs := make([]api.KitRefArgs, 0, len(def.Kits))
		for _, k := range def.Kits {
			refs = append(refs, api.KitRefArgs{Ref: k.Ref, Args: table(k.Args)})
		}
		out.Kits = &refs
	}
}

// list returns a copy of s, or nil for an empty list.
func list(s []string) *[]string {
	if len(s) == 0 {
		return nil
	}
	s = slices.Clone(s)
	return &s
}

// table returns a copy of m, or nil for an empty map.
func table(m map[string]string) *map[string]string {
	if len(m) == 0 {
		return nil
	}
	m = maps.Clone(m)
	return &m
}
