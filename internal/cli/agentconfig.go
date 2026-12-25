package cli

import (
	"context"
	"strings"

	"github.com/itbm-labs/sandpit/internal/agentconfig"
	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The configuration of the user for the agent: the instructions, the skills
// and the commands in the home folder of the host (agents.UserConfig).
//
// The setting agent_config of the daemon, or --agent-config for one sandbox,
// shares a copy of it with the sandboxes. While the settings file has no
// value, the first new sandbox in a terminal offers it one time: a user who
// finds no skills in a sandbox does not know that the setting exists.

const (
	agentConfigFlag = "agent-config"
	// agentConfigOffer is the key of the offer in the file of the texts that
	// the CLI showed (shown.go).
	agentConfigOffer = "agent-config offer"
	// agentConfigWarning starts the warnings of the daemon about it.
	agentConfigWarning = "Your configuration of the agent: "
)

// checkAgentConfig checks agent_config of a create request with the daemon.
func (a *app) checkAgentConfig(ctx context.Context, c *client.Client, req *api.SandboxCreate) error {
	if req.AgentConfig == nil {
		return nil
	}
	ok, err := a.hasFeature(ctx, c, api.FeatureAgentConfig)
	if err != nil || ok {
		return err
	}
	if *req.AgentConfig {
		return a.oldDaemon("share your configuration of the agent")
	}
	// An old daemon shares nothing, and it refuses the field.
	req.AgentConfig = nil
	return nil
}

// checkPersonal checks personal of a create request with the daemon. An
// earlier daemon has no personal setup, and it refuses the field.
func (a *app) checkPersonal(ctx context.Context, c *client.Client, req *api.SandboxCreate) error {
	if req.Personal == nil {
		return nil
	}
	ok, err := a.hasFeature(ctx, c, api.FeaturePersonal)
	if err == nil && !ok {
		req.Personal = nil
	}
	return err
}

// offerAgentConfig offers the setting agent_config before the create of a
// sandbox. The answer goes to the settings file, so the question comes one
// time. A problem with the settings never stops the create.
func (a *app) offerAgentConfig(ctx context.Context, c *client.Client, req api.SandboxCreate) error {
	if !a.canAsk() || a.jsonOut() || a.quiet || a.remote() || req.AgentConfig != nil || req.Kits != nil && len(*req.Kits) > 0 {
		return nil
	}
	ag, ok := agents.Lookup(req.Agent)
	if !ok || ag.UserConfig == nil || a.wasShown(agentConfigOffer) {
		return nil
	}
	home, err := a.absPath("~")
	if err != nil {
		return nil
	}
	found := agentconfig.Look(home, ag.UserConfig)
	if found.Empty() {
		return nil
	}
	if ok, err := a.hasFeature(ctx, c, api.FeatureAgentConfig); err != nil || !ok {
		return nil
	}
	cur, err := c.DaemonSettings(ctx)
	if err != nil || cur.AgentConfig != nil {
		return nil
	}
	a.infof("You have your own configuration for the agent %s: %s.", ag.Name, clean(found.Text()))
	a.infof("Sandpit can give each sandbox a read-only copy of your instructions, skills and commands. It never copies logins, settings, hooks or MCP servers.")
	yes, err := a.askYesNo(ctx, "Give your sandboxes a copy?")
	if err != nil {
		// No answer: the question comes again at the next create.
		return ctx.Err()
	}
	v := api.Off
	if yes {
		v = api.Share
	}
	set, err := c.UpdateDaemonSettings(ctx, api.DaemonSettingsUpdate{AgentConfig: &v})
	if err != nil {
		a.firstTime(agentConfigOffer)
		a.warnf("cannot save your answer: %s. To set it, add agent_config: %s to the settings file.", clean(err.Error()), v)
		return nil
	}
	a.infof("Saved agent_config: %s in %s. For one sandbox, use --%s or --%s=false.", v, clean(set.File), agentConfigFlag, agentConfigFlag)
	return nil
}

// showAgentConfigWarnings shows the warnings of the daemon about the
// configuration of the user. They tell about files of the user, and they are
// the same for each sandbox, so each text shows one time.
func (a *app) showAgentConfigWarnings(sb *api.Sandbox) {
	for _, w := range strs(sb.Warnings) {
		if w = oneLine(w); strings.HasPrefix(w, agentConfigWarning) && a.firstTime(truncate(w, 1024)) {
			a.warnf("%s", w)
		}
	}
}
