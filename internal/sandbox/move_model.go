package sandbox

import (
	"fmt"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/modelserver"
	"github.com/itbm-labs/sandpit/internal/move"
)

// The model server and the permission prompts of a sandbox that moves to
// another host.
//
// They move in an extension of the manifest, so that a target with an older
// version refuses the move. The target takes them from the manifest and not
// from its own settings: the conversation in the sandbox started with this
// model server. The target asks the server for nothing at the import, because
// the server of the other host can have another state here. The first start
// tells when the server does not answer (modelWarning).

// agentExtension returns the extension of the manifest for sb, or nil.
func agentExtension(sb *Sandbox) *move.AgentExtension {
	if sb.Model == nil && !sb.Ask {
		return nil
	}
	ext := &move.AgentExtension{Ask: sb.Ask}
	if c := sb.Model; c != nil {
		ext.Model = &move.ModelServer{Provider: c.Provider, Name: c.Name, BaseURL: c.BaseURL, ContextWindow: c.Context}
	}
	return ext
}

// movedAgent returns the model server and the permission prompts of the
// create request of an import. A manifest with no model server means the
// model service of the agent. A manifest with no permission prompts leaves
// them to the setting agent_ask of this host.
func movedAgent(ext *move.AgentExtension) (*ModelRequest, *bool) {
	model := &ModelRequest{Provider: modelserver.None}
	if ext == nil {
		return model, nil
	}
	if c := ext.Model; c != nil {
		model = &ModelRequest{Provider: c.Provider, Name: c.Name, BaseURL: c.BaseURL, Context: c.ContextWindow}
	}
	if !ext.Ask {
		return model, nil
	}
	ask := true
	return model, &ask
}

// checkMovedAgent checks the model server and the permission prompts of an
// import with the rules of a create, and warns about the server.
func checkMovedAgent(pl *planner, ag agents.Agent, model *ModelRequest, ask *bool, kit bool, s config.Settings) *Error {
	plan, _, xerr := planModel(ag, model, s)
	if xerr != nil {
		return xerr
	}
	if _, xerr := planAsk(ag, kit, ask, s); xerr != nil {
		return xerr
	}
	if plan == nil || plan.cfg.Provider == modelserver.OpenRouter {
		return nil
	}
	e, err := plan.cfg.endpoint()
	if err != nil {
		return errInvalid("", "%v", err)
	}
	if !e.Local {
		pl.warn("The sandbox uses the model %s of the server %s. Make sure that this host can connect to the server.", plan.cfg.Name, plan.cfg.BaseURL)
		return nil
	}
	get := ""
	if e.Provider.Get != "" {
		get = " Get the model with: " + fmt.Sprintf(e.Provider.Get, plan.cfg.Name)
	}
	pl.warn("The sandbox uses the model %s of %s at %s. The model server does not move: this host needs its own server at that address.%s",
		plan.cfg.Name, e.Provider.Title, plan.cfg.BaseURL, get)
	return nil
}
