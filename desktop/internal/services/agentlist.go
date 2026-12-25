package services

import (
	"context"
	"errors"
	"net/http"
	"regexp"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// Limits of the agents that the app shows. The texts can come from an agent
// file of the internet.
const (
	maxAgents    = 500
	maxAgentDesc = 256
	maxAgentErr  = 600
)

// agentName is the form of the name of an agent. Package agentdef checks the
// names, but it needs the packages for kits, and the app does not need them.
var agentName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// AgentChoice is an agent for "New sandbox". The texts are cleaned.
type AgentChoice struct {
	// Name is the name of the agent, for the create.
	Name string `json:"name"`
	// Description is one line that tells what the agent is, or "".
	Description string `json:"description"`
	// Own tells that the agent has an agent file of the user.
	Own bool `json:"own"`
	// Changed tells that the agent file changes a built-in agent.
	Changed bool `json:"changed"`
	// Error tells why the agent file is not valid, or "". A create with the
	// agent then fails.
	Error string `json:"error"`
}

// Agents returns the agents that a new sandbox can use: the built-in agents
// and the agent files of the user. It returns an empty list for an older
// daemon, which has only the built-in agents.
func (s *SandboxService) Agents(ctx context.Context) ([]AgentChoice, error) {
	list, err := s.d.Client.ListAgents(ctx, false)
	if err != nil {
		var e *client.Error
		if errors.As(err, &e) && (e.Status == http.StatusNotFound || e.Status == http.StatusMethodNotAllowed || e.Status == http.StatusNotImplemented) {
			return []AgentChoice{}, nil
		}
		return nil, err
	}
	out := []AgentChoice{}
	for _, ag := range list {
		if len(out) == maxAgents {
			break
		}
		if !agentName.MatchString(ag.Name) {
			// The app cannot make a sandbox with this name.
			continue
		}
		own := ag.Source == api.AgentSourceUser
		out = append(out, AgentChoice{
			Name:        ag.Name,
			Description: cleanText(ag.Description, maxAgentDesc),
			Own:         own,
			Changed:     own && deref(ag.Overrides),
			Error:       cleanText(deref(ag.Error), maxAgentErr),
		})
	}
	return out, nil
}
