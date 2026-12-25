package agentapi

import "github.com/itbm-labs/sandpit/pkg/api"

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
	case ag.OfficialTemplate != nil, ag.Build != nil:
		return "build at first use"
	}
	return "pull at first use"
}
