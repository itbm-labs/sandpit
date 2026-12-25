package agentapi

import (
	"github.com/itbm-labs/sandpit/pkg/api"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// The words for an agent in the CLI and in the dashboard.

// SourceText tells where an agent comes from: "built-in", "agent file", or
// "changed" for a built-in agent that an agent file changes.
func SourceText(ag api.AgentInfo) string {
	switch {
	case ag.Source != api.AgentSourceUser:
		return "built-in"
	case ag.Overrides != nil && *ag.Overrides:
		return "changed"
	}
	return "agent file"
}

// TemplateText tells what the first sandbox of an agent does for its
// template.
func TemplateText(ag api.AgentInfo) string {
	switch {
	case ag.Error != nil:
		return "-"
	case ag.Kits != nil:
		return "from kits"
	case ag.TemplateReady:
		return "ready"
	case ag.Build != nil, ag.Template != nil && official(*ag.Template):
		return "build at first use"
	}
	return "pull at first use"
}

// official tells if ref is an official agent template. The daemon makes such
// a template at the first use of the agent.
func official(ref string) bool {
	_, _, ok := officialtemplates.ParseRef(ref)
	return ok
}
