package client

import (
	"cmp"
	"context"
	"io"
	"net/http"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// This file has the typed helpers for the JSON calls of the API. Each helper
// returns an *Error for an answer that is not a success.

// ListSandboxes lists sandboxes. params can be nil.
func (c *Client) ListSandboxes(ctx context.Context, params *api.ListSandboxesParams) ([]api.Sandbox, error) {
	resp, err := c.api.ListSandboxesWithResponse(ctx, params)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return *resp.JSON200, nil
}

// GetSandbox gets one sandbox by ID or name.
func (c *Client) GetSandbox(ctx context.Context, id string) (*api.Sandbox, error) {
	resp, err := c.api.GetSandboxWithResponse(ctx, id)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// CreateSandbox starts the operation that creates a sandbox. Use Wait to
// wait for the sandbox.
func (c *Client) CreateSandbox(ctx context.Context, req api.SandboxCreate) (*api.Operation, error) {
	return withRetry(ctx, func(key string) (*api.Operation, error) {
		resp, err := c.api.CreateSandboxWithResponse(ctx, &api.CreateSandboxParams{IdempotencyKey: &key, SandpitTerminal: c.terminal}, req)
		if err != nil {
			return nil, c.transportErr(err)
		}
		if resp.JSON202 == nil {
			return nil, responseError(resp.HTTPResponse, resp.Body)
		}
		return resp.JSON202, nil
	})
}

// StartSandbox starts the operation that starts a stopped sandbox.
func (c *Client) StartSandbox(ctx context.Context, id string) (*api.Operation, error) {
	return c.startSandbox(ctx, id, nil)
}

// StartSandboxNoAgent is StartSandbox, but the sandbox starts with no agent
// session. CreateExec with Agent then starts the agent, for example with the
// arguments of one run. A daemon with no api.FeatureAgentRun starts the agent
// too.
func (c *Client) StartSandboxNoAgent(ctx context.Context, id string) (*api.Operation, error) {
	no := false
	return c.startSandbox(ctx, id, &no)
}

func (c *Client) startSandbox(ctx context.Context, id string, agent *bool) (*api.Operation, error) {
	return withRetry(ctx, func(key string) (*api.Operation, error) {
		resp, err := c.api.StartSandboxWithResponse(ctx, id, &api.StartSandboxParams{IdempotencyKey: &key, SandpitTerminal: c.terminal, StartAgent: agent})
		if err != nil {
			return nil, c.transportErr(err)
		}
		if resp.JSON202 == nil {
			return nil, responseError(resp.HTTPResponse, resp.Body)
		}
		return resp.JSON202, nil
	})
}

// StopSandbox starts the operation that stops a sandbox. timeout is the
// number of seconds before the daemon kills the guest; nil means the
// default.
func (c *Client) StopSandbox(ctx context.Context, id string, timeout *int) (*api.Operation, error) {
	return withRetry(ctx, func(key string) (*api.Operation, error) {
		resp, err := c.api.StopSandboxWithResponse(ctx, id, &api.StopSandboxParams{IdempotencyKey: &key, Timeout: timeout})
		if err != nil {
			return nil, c.transportErr(err)
		}
		if resp.JSON202 == nil {
			return nil, responseError(resp.HTTPResponse, resp.Body)
		}
		return resp.JSON202, nil
	})
}

// CheckClone counts the commits and the changes that only the clone of a
// sandbox in clone mode has, and returns the sandbox. With the setting
// clone.auto_fetch, the daemon first gets the commits into the host
// repository. The check of a large clone can take some minutes, so give a
// context with a deadline when the caller must not wait. A sandbox in
// another mode gives an *Error with the code invalid_argument, and an older
// daemon gives one with the HTTP status 404.
func (c *Client) CheckClone(ctx context.Context, id string) (*api.Sandbox, error) {
	resp, err := c.api.CheckSandboxCloneWithResponse(ctx, id)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// CheckGuards compares the files of the workspace of a sandbox that run
// programs on the host with the start of the session. It returns the open
// alerts of the workspace guards that no earlier call returned. An older daemon
// gives an *Error with the HTTP status 404.
func (c *Client) CheckGuards(ctx context.Context, id string) ([]api.GuardAlert, error) {
	resp, err := c.api.CheckSandboxGuardsWithResponse(ctx, id)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return *resp.JSON200, nil
}

// GuardAlerts lists the alerts of the workspace guards, the newest first.
// sandbox is an ID or a name, or empty for all. With closed, it also lists the
// alerts that the user accepted or restored.
func (c *Client) GuardAlerts(ctx context.Context, sandbox string, closed bool) ([]api.GuardAlert, error) {
	p := &api.ListGuardAlertsParams{}
	if sandbox != "" {
		p.Sandbox = &sandbox
	}
	if closed {
		p.Closed = &closed
	}
	resp, err := c.api.ListGuardAlertsWithResponse(ctx, p)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return *resp.JSON200, nil
}

// GuardChange returns an alert of the workspace guards with its change. The
// change is untrusted text.
func (c *Client) GuardChange(ctx context.Context, id string) (*api.GuardChange, error) {
	resp, err := c.api.GetGuardAlertWithResponse(ctx, id)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// RestoreGuardAlert puts the copy of an alert back: a Git hook, a Git config
// value, or the earlier content of a file.
func (c *Client) RestoreGuardAlert(ctx context.Context, id string) (*api.GuardAlert, error) {
	resp, err := c.api.RestoreGuardAlertWithResponse(ctx, id)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// AcceptGuardAlert closes an alert. The files stay as they are.
func (c *Client) AcceptGuardAlert(ctx context.Context, id string) (*api.GuardAlert, error) {
	resp, err := c.api.AcceptGuardAlertWithResponse(ctx, id)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// DeleteGuardAlert deletes an alert and its copy.
func (c *Client) DeleteGuardAlert(ctx context.Context, id string) error {
	resp, err := c.api.DeleteGuardAlertWithResponse(ctx, id)
	if err != nil {
		return c.transportErr(err)
	}
	if resp.StatusCode() != http.StatusNoContent {
		return responseError(resp.HTTPResponse, resp.Body)
	}
	return nil
}

// RestartSandbox starts the operation that stops a sandbox and starts it
// again. timeout is as for StopSandbox. An older daemon does not have the
// call (IsUnknownCall).
func (c *Client) RestartSandbox(ctx context.Context, id string, timeout *int) (*api.Operation, error) {
	return withRetry(ctx, func(key string) (*api.Operation, error) {
		resp, err := c.api.RestartSandboxWithResponse(ctx, id, &api.RestartSandboxParams{IdempotencyKey: &key, Timeout: timeout})
		if err != nil {
			return nil, c.transportErr(err)
		}
		if resp.JSON202 == nil {
			return nil, responseError(resp.HTTPResponse, resp.Body)
		}
		return resp.JSON202, nil
	})
}

// UpdateSandbox changes the settings of a sandbox that are in req, and
// returns the sandbox. A sandbox that runs gets most settings at its next
// start: they are in Pending until then. AfterStart returns the sandbox with
// these settings. An older daemon does not have the call (IsUnknownCall).
func (c *Client) UpdateSandbox(ctx context.Context, id string, req api.SandboxUpdate) (*api.Sandbox, error) {
	resp, err := c.api.UpdateSandboxWithResponse(ctx, id, req)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// AfterStart returns sb with the settings that it gets at its next start:
// the settings of an update that wait in Pending. The result has no Pending.
func AfterStart(sb api.Sandbox) api.Sandbox {
	p := sb.Pending
	if p == nil {
		return sb
	}
	if r := p.Resources; r != nil {
		// It has only the limits that change.
		sb.Resources.Cpus = cmp.Or(r.Cpus, sb.Resources.Cpus)
		sb.Resources.MemoryBytes = cmp.Or(r.MemoryBytes, sb.Resources.MemoryBytes)
		sb.Resources.DiskBytes = cmp.Or(r.DiskBytes, sb.Resources.DiskBytes)
	}
	if p.Mounts != nil {
		sb.Mounts = *p.Mounts
	}
	if p.Shadows != nil {
		sb.Shadows, sb.ShadowFiles = p.Shadows, p.ShadowFiles
	}
	sb.Pending = nil
	return sb
}

// RemoveSandbox starts the operation that removes a sandbox and its disk.
// With force, the daemon also removes a sandbox that runs.
func (c *Client) RemoveSandbox(ctx context.Context, id string, force bool) (*api.Operation, error) {
	return c.removeSandbox(ctx, id, &api.DeleteSandboxParams{Force: &force})
}

// RemoveSandboxAndWorktree starts the operation that removes a sandbox and
// the Git worktree that is its workspace. The daemon refuses it when the
// removal of the worktree loses work, also with force: force is only for a
// sandbox that runs. An older daemon ignores the option and removes only the
// sandbox.
func (c *Client) RemoveSandboxAndWorktree(ctx context.Context, id string, force bool) (*api.Operation, error) {
	worktree := true
	return c.removeSandbox(ctx, id, &api.DeleteSandboxParams{Force: &force, Worktree: &worktree})
}

func (c *Client) removeSandbox(ctx context.Context, id string, params *api.DeleteSandboxParams) (*api.Operation, error) {
	resp, err := c.api.DeleteSandboxWithResponse(ctx, id, params)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON202 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON202, nil
}

// GetOperation gets a long operation.
func (c *Client) GetOperation(ctx context.Context, id string) (*api.Operation, error) {
	return c.getOperation(ctx, id, nil)
}

func (c *Client) getOperation(ctx context.Context, id string, params *api.GetOperationParams) (*api.Operation, error) {
	resp, err := c.api.GetOperationWithResponse(ctx, id, params)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// CreateExec makes a command session in a sandbox. Use Attach to connect
// to it.
func (c *Client) CreateExec(ctx context.Context, sandbox string, req api.ExecCreate) (*api.Exec, error) {
	return withRetry(ctx, func(key string) (*api.Exec, error) {
		resp, err := c.api.CreateExecWithResponse(ctx, sandbox, &api.CreateExecParams{IdempotencyKey: &key, SandpitTerminal: c.terminal}, req)
		if err != nil {
			return nil, c.transportErr(err)
		}
		if resp.JSON201 == nil {
			return nil, responseError(resp.HTTPResponse, resp.Body)
		}
		return resp.JSON201, nil
	})
}

// GetExec gets a command session.
func (c *Client) GetExec(ctx context.Context, id string) (*api.Exec, error) {
	resp, err := c.api.GetExecWithResponse(ctx, id)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// ListPorts lists the published ports of a sandbox. The read-only fields of
// each port give its live state.
func (c *Client) ListPorts(ctx context.Context, sandbox string) ([]api.Port, error) {
	resp, err := c.api.ListPortsWithResponse(ctx, sandbox)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return *resp.JSON200, nil
}

// PublishPort publishes a guest port on the host. The default host address
// is 127.0.0.1. A publish that is identical to a record returns the record
// again. The daemon ignores the read-only fields of p.
//
// When the sandbox runs, the daemon opens the host port at once. When the
// sandbox is stopped, the answer has the state stopped, and the daemon
// opens the host port at the next start. The error codes are
// invalid_argument for a port or a host address that is not correct,
// forbidden when the daemon cannot listen on the host port (for example a
// port below 1024), not_found for an unknown sandbox, and conflict when
// another sandbox or another program has the host address (IsConflict).
func (c *Client) PublishPort(ctx context.Context, sandbox string, p api.Port) (*api.Port, error) {
	resp, err := c.api.PublishPortWithResponse(ctx, sandbox, p)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON201 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON201, nil
}

// UnpublishPort removes all published ports of a sandbox with this host
// port, on all host addresses. To remove one host address, use
// UnpublishPortAddr. The daemon closes the host ports and their open
// connections. When no port matches, the error is not_found (IsNotFound).
func (c *Client) UnpublishPort(ctx context.Context, sandbox string, hostPort int) error {
	return c.UnpublishPortAddr(ctx, sandbox, "", hostPort)
}

// UnpublishPortAddr removes the published port of a sandbox with this host
// address and host port. hostIP is an IP address, for example "127.0.0.1"
// or "::1". An empty hostIP removes the records on all host addresses, as
// UnpublishPort does. When no port matches, the error is not_found.
func (c *Client) UnpublishPortAddr(ctx context.Context, sandbox, hostIP string, hostPort int) error {
	params := &api.UnpublishPortParams{HostPort: hostPort}
	if hostIP != "" {
		params.HostIp = &hostIP
	}
	resp, err := c.api.UnpublishPortWithResponse(ctx, sandbox, params)
	if err != nil {
		return c.transportErr(err)
	}
	return noContent(resp.HTTPResponse, resp.Body)
}

// GetPolicy gets the policy preset and the approval settings.
func (c *Client) GetPolicy(ctx context.Context) (*api.Policy, error) {
	resp, err := c.api.GetPolicyWithResponse(ctx)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// UpdatePolicy changes the policy preset or the approval settings.
func (c *Client) UpdatePolicy(ctx context.Context, u api.PolicyUpdate) (*api.Policy, error) {
	resp, err := c.api.UpdatePolicyWithResponse(ctx, u)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// ListPolicyRules lists policy rules. params can be nil.
func (c *Client) ListPolicyRules(ctx context.Context, params *api.ListPolicyRulesParams) ([]api.PolicyRule, error) {
	resp, err := c.api.ListPolicyRulesWithResponse(ctx, params)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return *resp.JSON200, nil
}

// CreatePolicyRule adds a policy rule.
func (c *Client) CreatePolicyRule(ctx context.Context, r api.PolicyRuleCreate) (*api.PolicyRule, error) {
	return withRetry(ctx, func(key string) (*api.PolicyRule, error) {
		resp, err := c.api.CreatePolicyRuleWithResponse(ctx, &api.CreatePolicyRuleParams{IdempotencyKey: &key}, r)
		if err != nil {
			return nil, c.transportErr(err)
		}
		if resp.JSON201 == nil {
			return nil, responseError(resp.HTTPResponse, resp.Body)
		}
		return resp.JSON201, nil
	})
}

// DeletePolicyRules removes one rule (params.Id) or all user rules of a
// scope (params.Sandbox, or all global rules when both are nil).
func (c *Client) DeletePolicyRules(ctx context.Context, params api.DeletePolicyRulesParams) error {
	resp, err := c.api.DeletePolicyRulesWithResponse(ctx, &params)
	if err != nil {
		return c.transportErr(err)
	}
	return noContent(resp.HTTPResponse, resp.Body)
}

// CheckPolicy gets the decision for a destination, and the rule that made
// it.
func (c *Client) CheckPolicy(ctx context.Context, req api.PolicyCheckRequest) (*api.PolicyCheckResult, error) {
	resp, err := c.api.CheckPolicyWithResponse(ctx, req)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// PolicyLog gets network decision records, newest last. params can be nil.
func (c *Client) PolicyLog(ctx context.Context, params *api.GetPolicyLogParams) ([]api.NetworkRecord, error) {
	resp, err := c.api.GetPolicyLogWithResponse(ctx, params)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return *resp.JSON200, nil
}

// PolicyConnections lists the open connections of a sandbox, or of all sandboxes
// when sandbox is empty, oldest first.
func (c *Client) PolicyConnections(ctx context.Context, sandbox string) ([]api.NetworkConnection, error) {
	params := &api.ListPolicyConnectionsParams{}
	if sandbox != "" {
		params.Sandbox = &sandbox
	}
	resp, err := c.api.ListPolicyConnectionsWithResponse(ctx, params)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return *resp.JSON200, nil
}

// PolicyGroups lists the groups of hosts of common tools, in the order of
// their names. A daemon that does not have this call gives an *Error with the
// code not_found.
func (c *Client) PolicyGroups(ctx context.Context) ([]api.PolicyGroup, error) {
	resp, err := c.api.ListPolicyGroupsWithResponse(ctx)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return *resp.JSON200, nil
}

// ListSecrets lists secret names and scopes. No call returns a value.
func (c *Client) ListSecrets(ctx context.Context) ([]api.Secret, error) {
	resp, err := c.api.ListSecretsWithResponse(ctx)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return *resp.JSON200, nil
}

// AccountScope returns the scope of the secrets of an account, for the calls
// that take a scope.
func AccountScope(account string) string { return "account_" + account }

// PutSecret sets a secret. scope is "global", a sandbox name, or the scope
// of an account (AccountScope). name is a built-in service, or a custom
// secret with a definition. For a custom secret, the call changes only the
// value. The daemon keeps the value in the keychain. The value is not in any
// error that this call returns. The Warnings of the answer tell about a
// value that does not look correct.
func (c *Client) PutSecret(ctx context.Context, scope, name, value string) (*api.Secret, error) {
	return c.putSecret(ctx, scope, name, false, api.SecretValue{Value: value})
}

// CheckSecret checks if PutSecret can set the secret, before the caller asks
// the user for the value. With spec, it checks PutCustomSecret. It sends no
// value and changes nothing. A daemon that is older than this call gives an
// *Error with the code CodeInvalid and the text "value is required and must
// not be empty": it checked nothing.
func (c *Client) CheckSecret(ctx context.Context, scope, name string, spec *api.CustomSecretSpec) error {
	_, err := c.putSecret(ctx, scope, name, true, api.SecretValue{Custom: spec})
	return err
}

// CheckSecretValue checks if PutSecret can set the value, and changes
// nothing. The Warnings of the answer tell about a value that does not look
// correct. It first calls CheckSecret, because an older daemon ignores the
// check and stores the value: for such a daemon, it returns the error of
// CheckSecret and does not send the value.
func (c *Client) CheckSecretValue(ctx context.Context, scope, name, value string) (*api.Secret, error) {
	if err := c.CheckSecret(ctx, scope, name, nil); err != nil {
		return nil, err
	}
	return c.putSecret(ctx, scope, name, true, api.SecretValue{Value: value})
}

func (c *Client) putSecret(ctx context.Context, scope, name string, dryRun bool, body api.SecretValue) (*api.Secret, error) {
	params := &api.PutSecretParams{}
	if dryRun {
		params.DryRun = &dryRun
	}
	resp, err := c.api.PutSecretWithResponse(ctx, scope, name, params, body)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// PutCustomSecret sets a custom secret. scope is "global" or a sandbox
// name. spec gives the hosts that get the value, the places of a request
// where it goes, and the guest variables that get the placeholder. The call
// makes the definition or replaces it. To change only the value of a
// definition that exists, use PutSecret. The value is not in any error that
// this call returns.
func (c *Client) PutCustomSecret(ctx context.Context, scope, name, value string, spec api.CustomSecretSpec) (*api.Secret, error) {
	return c.putSecret(ctx, scope, name, false, api.SecretValue{Value: value, Custom: &spec})
}

// RedefineCustomSecret replaces the definition of a custom secret and keeps
// its value. A new host of spec gets the value that the secret has.
func (c *Client) RedefineCustomSecret(ctx context.Context, scope, name string, spec api.CustomSecretSpec) (*api.Secret, error) {
	keep := true
	return c.putSecret(ctx, scope, name, false, api.SecretValue{KeepValue: &keep, Custom: &spec})
}

// VerifySecret asks the server of a built-in service if it accepts the
// stored secret. The daemon sends one request that costs nothing. A service
// with no such request gives an *Error with the code not_implemented.
func (c *Client) VerifySecret(ctx context.Context, scope, name string) (*api.SecretVerification, error) {
	resp, err := c.api.VerifySecretWithResponse(ctx, scope, name)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// DeleteSecret removes a secret.
func (c *Client) DeleteSecret(ctx context.Context, scope, name string) error {
	resp, err := c.api.DeleteSecretWithResponse(ctx, scope, name)
	if err != nil {
		return c.transportErr(err)
	}
	return noContent(resp.HTTPResponse, resp.Body)
}

// ListServices lists the built-in credential services.
func (c *Client) ListServices(ctx context.Context) ([]api.Service, error) {
	resp, err := c.api.ListServicesWithResponse(ctx)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return *resp.JSON200, nil
}

// ListApprovals lists the connections that wait for approval.
func (c *Client) ListApprovals(ctx context.Context) ([]api.Approval, error) {
	resp, err := c.api.ListApprovalsWithResponse(ctx)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return *resp.JSON200, nil
}

// AnswerApproval answers an approval.
func (c *Client) AnswerApproval(ctx context.Context, id string, a api.ApprovalAnswer) (*api.Approval, error) {
	resp, err := c.api.AnswerApprovalWithResponse(ctx, id, a)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// ListTemplates lists the templates on the host.
func (c *Client) ListTemplates(ctx context.Context) ([]api.Template, error) {
	resp, err := c.api.ListTemplatesWithResponse(ctx)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return *resp.JSON200, nil
}

// PullTemplate starts the operation that pulls a template. ref is an image
// reference, "oci-layout:/path[:tag]" or "docker-archive:/path.tar".
func (c *Client) PullTemplate(ctx context.Context, ref string) (*api.Operation, error) {
	return c.pullTemplate(ctx, api.TemplatePull{Ref: ref})
}

// MakeAgentTemplate starts the operation that makes the official template of
// an agent again, on the newest base image. The template has the version of
// the agent that the settings of the daemon select. base is slim, docker,
// full or the base image of the settings. When it is empty, the template has
// the base image of a new sandbox. A daemon without the feature
// api.FeatureOfficialTemplates refuses the request.
func (c *Client) MakeAgentTemplate(ctx context.Context, agent, base string) (*api.Operation, error) {
	return c.pullTemplate(ctx, api.TemplatePull{Ref: base, Agent: &agent})
}

func (c *Client) pullTemplate(ctx context.Context, body api.TemplatePull) (*api.Operation, error) {
	return withRetry(ctx, func(key string) (*api.Operation, error) {
		resp, err := c.api.PullTemplateWithResponse(ctx, &api.PullTemplateParams{IdempotencyKey: &key}, body)
		if err != nil {
			return nil, c.transportErr(err)
		}
		if resp.JSON202 == nil {
			return nil, responseError(resp.HTTPResponse, resp.Body)
		}
		return resp.JSON202, nil
	})
}

// ListAgents lists the agents that a create can name, sorted by name: the
// built-in agents and the agents of the agent files. An agent with an
// official template has the version that a new sandbox gets.
// With check, the daemon first asks the vendor of each agent for the newest
// version, which can take up to one minute. A daemon without the feature
// api.FeatureAgentVersions gives a 404 error.
func (c *Client) ListAgents(ctx context.Context, check bool) ([]api.AgentInfo, error) {
	var params api.ListAgentsParams
	if check {
		params.Check = &check
	}
	resp, err := c.api.ListAgentsWithResponse(ctx, &params)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return *resp.JSON200, nil
}

// UpdateAgent starts the operation that gives new sandboxes another
// version of an agent. version is "pinned", "latest" or a version number:
// the new value of the setting agents.<name>.version. An empty version is
// the newest version.
func (c *Client) UpdateAgent(ctx context.Context, name, version string) (*api.Operation, error) {
	var body api.AgentUpdate
	if version != "" {
		body.Version = &version
	}
	return withRetry(ctx, func(key string) (*api.Operation, error) {
		resp, err := c.api.UpdateAgentWithResponse(ctx, name, &api.UpdateAgentParams{IdempotencyKey: &key}, body)
		if err != nil {
			return nil, c.transportErr(err)
		}
		if resp.JSON202 == nil {
			return nil, responseError(resp.HTTPResponse, resp.Body)
		}
		return resp.JSON202, nil
	})
}

// DeleteTemplate removes a template that no sandbox uses. id is a template
// ID, a digest or a reference.
func (c *Client) DeleteTemplate(ctx context.Context, id string) error {
	resp, err := c.api.DeleteTemplateWithResponse(ctx, id)
	if err != nil {
		return c.transportErr(err)
	}
	return noContent(resp.HTTPResponse, resp.Body)
}

// PruneTemplates removes the templates that lost their last reference and the
// files that a pull left when it stopped. With all, it also removes each
// template that no sandbox uses. With dryRun, it removes nothing and tells what
// it would remove. An older daemon does not have the call (IsUnknownCall).
func (c *Client) PruneTemplates(ctx context.Context, all, dryRun bool) (*api.TemplatePruneResult, error) {
	resp, err := c.api.PruneTemplatesWithResponse(ctx, api.TemplatePrune{All: &all, DryRun: &dryRun})
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// SystemInfo gets daemon and host information.
func (c *Client) SystemInfo(ctx context.Context) (*api.SystemInfo, error) {
	resp, err := c.api.GetSystemInfoWithResponse(ctx)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// Health checks that the daemon works.
func (c *Client) Health(ctx context.Context) (*api.Health, error) {
	resp, err := c.api.GetHealthWithResponse(ctx)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// DiskUsage gets the disk usage of templates and sandboxes.
func (c *Client) DiskUsage(ctx context.Context) (*api.DiskUsage, error) {
	resp, err := c.api.GetDiskUsageWithResponse(ctx)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// DaemonProfile records a performance profile of the daemon, and returns it
// in the format of the Go tool pprof. The caller must close the stream.
// seconds is the time of a CPU profile, 1 to 120, and the call takes that
// time; 0 is the default of the daemon (30). The other kinds ignore it. Only
// a client of the local socket can get a profile: else the call gives an
// *Error with the code forbidden.
func (c *Client) DaemonProfile(ctx context.Context, kind api.GetDaemonProfileParamsKind, seconds int) (io.ReadCloser, error) {
	params := &api.GetDaemonProfileParams{}
	if kind != "" {
		params.Kind = &kind
	}
	if seconds != 0 {
		params.Seconds = &seconds
	}
	resp, err := c.api.GetDaemonProfile(ctx, params)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		return nil, readError(resp)
	}
	return resp.Body, nil
}

// SaveTemplate starts the operation that saves a sandbox as a template.
// The Template field of the operation has the new template when the
// operation ends. A running sandbox gives an *Error with the code
// conflict, unless req.Stop is true.
func (c *Client) SaveTemplate(ctx context.Context, req api.TemplateSave) (*api.Operation, error) {
	return withRetry(ctx, func(key string) (*api.Operation, error) {
		resp, err := c.api.SaveTemplateWithResponse(ctx, &api.SaveTemplateParams{IdempotencyKey: &key}, req)
		if err != nil {
			return nil, c.transportErr(err)
		}
		if resp.JSON202 == nil {
			return nil, responseError(resp.HTTPResponse, resp.Body)
		}
		return resp.JSON202, nil
	})
}

// ClearMirror removes all data from the cache of the registry mirror. It
// returns the number of bytes that the daemon removed.
func (c *Client) ClearMirror(ctx context.Context) (int64, error) {
	resp, err := c.api.ClearMirrorWithResponse(ctx)
	if err != nil {
		return 0, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return 0, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200.FreedBytes, nil
}

// DaemonSettings gets the default backend and resources of new sandboxes,
// and the path of the settings file.
func (c *Client) DaemonSettings(ctx context.Context) (*api.DaemonSettings, error) {
	resp, err := c.api.GetDaemonSettingsWithResponse(ctx)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// UpdateDaemonSettings changes the default backend or resources of new
// sandboxes. The daemon writes the change to the settings file. A field
// that u does not set does not change.
func (c *Client) UpdateDaemonSettings(ctx context.Context, u api.DaemonSettingsUpdate) (*api.DaemonSettings, error) {
	resp, err := c.api.UpdateDaemonSettingsWithResponse(ctx, u)
	if err != nil {
		return nil, c.transportErr(err)
	}
	if resp.JSON200 == nil {
		return nil, responseError(resp.HTTPResponse, resp.Body)
	}
	return resp.JSON200, nil
}

// Settings gets the keys of the settings file of the daemon with their
// values. It needs the scope admin. No value has a password or a token.
func (c *Client) Settings(ctx context.Context) (*api.SettingsList, error) {
	resp, err := c.api.ListSettingsWithResponse(ctx)
	if err != nil {
		return nil, c.transportErr(err)
	}
	return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
}

// ChangeSettings sets or removes keys of the settings file of the daemon in
// one step. The daemon then reads its files again: an error of that is in
// the result. The error for a key that only a client on the computer of the
// daemon can change has the reason ReasonHostOnly.
func (c *Client) ChangeSettings(ctx context.Context, ch api.SettingsChange) (*api.SettingsChangeResult, error) {
	resp, err := c.api.ChangeSettingsWithResponse(ctx, ch)
	if err != nil {
		return nil, c.transportErr(err)
	}
	return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
}

// SetLogLevel changes the level of the daemon log until the daemon stops.
// SystemInfo has the present level.
func (c *Client) SetLogLevel(ctx context.Context, level api.LogLevel) error {
	resp, err := c.api.SetLogLevelWithResponse(ctx, api.LogLevelSettings{Level: level})
	if err != nil {
		return c.transportErr(err)
	}
	_, err = answer(resp.JSON200, resp.HTTPResponse, resp.Body)
	return err
}

// ReloadDaemon tells the daemon to read its settings, the policy and the
// other files again, as SIGHUP does. An error of one part is in the result,
// and not an error of the call. A daemon that does not have this call gives
// an *Error with the code not_found: send it the signal SIGHUP.
func (c *Client) ReloadDaemon(ctx context.Context) (*api.ReloadResult, error) {
	return withRetry(ctx, func(key string) (*api.ReloadResult, error) {
		resp, err := c.api.ReloadDaemonWithResponse(ctx, &api.ReloadDaemonParams{IdempotencyKey: &key})
		if err != nil {
			return nil, c.transportErr(err)
		}
		return answer(resp.JSON200, resp.HTTPResponse, resp.Body)
	})
}

// ShutdownDaemon tells the daemon to stop, as SIGTERM does. The sandboxes
// keep running. The daemon answers first, then stops. A daemon that does
// not have this call gives an *Error with the code not_found or
// not_implemented: stop it with a signal.
func (c *Client) ShutdownDaemon(ctx context.Context) error {
	_, err := withRetry(ctx, func(key string) (*api.ShutdownResult, error) {
		resp, err := c.api.ShutdownDaemonWithResponse(ctx, &api.ShutdownDaemonParams{IdempotencyKey: &key})
		if err != nil {
			return nil, c.transportErr(err)
		}
		if resp.JSON202 == nil {
			return nil, responseError(resp.HTTPResponse, resp.Body)
		}
		return resp.JSON202, nil
	})
	return err
}

func noContent(resp *http.Response, body []byte) error {
	if resp != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	return responseError(resp, body)
}

// answer returns v, or the error of the answer when v is nil: the daemon
// sent another status, or a body that is not the expected JSON.
func answer[T any](v *T, resp *http.Response, body []byte) (*T, error) {
	if v == nil {
		return nil, responseError(resp, body)
	}
	return v, nil
}
