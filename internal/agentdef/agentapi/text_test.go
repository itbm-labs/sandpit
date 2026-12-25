package agentapi

import (
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestTexts(t *testing.T) {
	yes, ref, msg := true, "shell", "bad"
	tests := []struct {
		name             string
		ag               api.AgentInfo
		source, template string
	}{
		{"built-in", api.AgentInfo{Source: api.AgentSourceBuiltin, OfficialTemplate: &ref}, "built-in", "build at first use"},
		{"ready", api.AgentInfo{Source: api.AgentSourceBuiltin, TemplateReady: true}, "built-in", "ready"},
		{"changed", api.AgentInfo{Source: api.AgentSourceUser, Overrides: &yes, TemplateReady: true}, "changed", "ready"},
		{"image", api.AgentInfo{Source: api.AgentSourceUser}, "agent file", "pull at first use"},
		{"build", api.AgentInfo{Source: api.AgentSourceUser, Build: &api.AgentBuild{}}, "agent file", "build at first use"},
		{"built", api.AgentInfo{Source: api.AgentSourceUser, Build: &api.AgentBuild{}, TemplateReady: true}, "agent file", "ready"},
		{"kits", api.AgentInfo{Source: api.AgentSourceUser, Kits: &[]api.KitRefArgs{}}, "agent file", "from kits"},
		{"invalid", api.AgentInfo{Source: api.AgentSourceUser, Error: &msg}, "agent file", "-"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SourceText(tt.ag); got != tt.source {
				t.Errorf("source: got %q, want %q", got, tt.source)
			}
			if got := TemplateText(tt.ag); got != tt.template {
				t.Errorf("template: got %q, want %q", got, tt.template)
			}
		})
	}
}
