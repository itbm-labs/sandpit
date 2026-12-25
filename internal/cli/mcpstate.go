package cli

import (
	"context"
	"fmt"

	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// runningMCP connects the MCP gateway of a sandbox that runs to its servers,
// and returns their state and their tools.
func runningMCP(ctx context.Context, c *client.Client, name string) (*api.Sandbox, *api.SandboxMcp, error) {
	sb, err := c.GetSandbox(ctx, name)
	if err != nil {
		return nil, nil, err
	}
	if sb.State != api.SandboxStateRunning {
		return nil, nil, &cmdError{
			msg:  fmt.Sprintf("sandbox %s does not run (state %s)", clean(sb.Name), clean(string(sb.State))),
			hint: "The gateway connects to the servers of a sandbox that runs. Start it with: sandpit start " + sb.Name,
		}
	}
	m, err := c.SandboxMCP(ctx, sb.Id, true)
	if err != nil {
		return nil, nil, err
	}
	return sb, m, nil
}

// mcpResultCell returns the cell of the last known result of a server that
// has no connection now.
func mcpResultCell(r *api.McpServerResult) string {
	if r == nil {
		return ""
	}
	return mcpCell(string(r.State)) + " " + ago(r.At)
}

// mcpStateHint returns the command that helps with the state of a server,
// as a sentence, or "".
func mcpStateHint(s api.McpServerStatus, sandbox string) string {
	flag := ""
	if s.Scope != "global" {
		flag = mcpScopeFlag(s.Scope)
	}
	state := s.State
	if r := s.LastResult; r != nil && state == api.McpServerStatusStateStopped {
		state = api.McpServerStatusState(r.State)
	}
	switch state {
	case api.McpServerStatusStateNeedsApproval:
		return fmt.Sprintf("Approve %s with: sandpit mcp approve %s%s", mcpCell(s.Name), mcpCell(s.Name), mcpCell(flag))
	case api.McpServerStatusStateNeedsLogin:
		return fmt.Sprintf("Log in to %s with: sandpit mcp login %s%s", mcpCell(s.Name), mcpCell(s.Name), mcpCell(flag))
	case api.McpServerStatusStateDenied:
		return fmt.Sprintf("The network policy denies %s. For the reason and a command that allows it, run: sandpit policy log --summary --decision deny --sandbox %s", mcpCell(s.Name), mcpCell(sandbox))
	}
	return ""
}

// mcpNoTools tells on stderr why a server gave no tools: its state, its
// error and the command that helps. A server that the user did turn off
// needs no line. The error comes from the server, so it is untrusted.
func (a *app) mcpNoTools(s api.McpServerStatus, sandbox string) {
	if s.State == api.McpServerStatusStateReady || s.State == api.McpServerStatusStateDisabled {
		return
	}
	text := fmt.Sprintf("The list has no tools of the server %s (state %s)", mcpCell(s.Name), mcpCell(string(s.State)))
	if e := str(s.Error); e != "" {
		text += ": " + termtext.OneLine(e, maxMCPReason)
	} else {
		text += "."
	}
	if h := mcpStateHint(s, sandbox); h != "" {
		text += "\n" + h
	}
	if s.State == api.McpServerStatusStateNeedsApproval {
		a.infof("%s", text)
		return
	}
	a.warnf("%s", text)
}
