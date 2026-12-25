package mcpserve

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The sandbox tools: sandbox_list, sandbox_get, sandbox_create,
// sandbox_start, sandbox_stop and sandbox_remove.

// CreatedLabel is the label that sandbox_create gives each new sandbox,
// with the value "1". Use it to find the sandboxes that mcp serve made.
const CreatedLabel = "sandpit.mcp.created"

// maxList is the largest number of sandboxes in a sandbox_list result.
const maxList = 200

// Limits of the arguments of sandbox_create.
const (
	maxCPUs   = 1024
	maxMemory = 1 << 40
	maxLabels = 32
)

func init() {
	register("sandbox_list", ScopeRead, func(s *Server, m *mcp.Server) {
		addTool(s, m, &mcp.Tool{
			Name:        "sandbox_list",
			Description: "List the sandboxes, with at most 200 items. The sandboxes that this server made have the label sandpit.mcp.created=1.",
			Annotations: readOnly("List sandboxes"),
		}, s.sandboxList)
	})
	register("sandbox_get", ScopeRead, func(s *Server, m *mcp.Server) {
		addTool(s, m, &mcp.Tool{
			Name:        "sandbox_get",
			Description: "Get the details of one sandbox: state, mounts, resources, published ports, review state and warnings.",
			Annotations: readOnly("Get a sandbox"),
		}, s.sandboxGet)
	})
	register("sandbox_create", ScopeRun, func(s *Server, m *mcp.Server) {
		addTool(s, m, &mcp.Tool{
			Name: "sandbox_create",
			Description: "Make a sandbox for an agent and start it. The workspace is a host folder that the sandbox mounts. " +
				"It must be in a workspace root of this server. The new sandbox gets the label sandpit.mcp.created=1. " +
				"The call waits until the sandbox is ready.",
			Annotations: changes("Create a sandbox", false, false),
		}, s.sandboxCreate)
	})
	register("sandbox_start", ScopeRun, func(s *Server, m *mcp.Server) {
		addTool(s, m, &mcp.Tool{
			Name:        "sandbox_start",
			Description: "Start a stopped sandbox. The call waits until the sandbox runs.",
			Annotations: changes("Start a sandbox", false, true),
		}, s.sandboxStart)
	})
	register("sandbox_stop", ScopeRun, func(s *Server, m *mcp.Server) {
		addTool(s, m, &mcp.Tool{
			Name:        "sandbox_stop",
			Description: "Stop a sandbox. Its disk stays, and sandbox_start starts it again. The call waits until the sandbox stops.",
			Annotations: changes("Stop a sandbox", false, true),
		}, s.sandboxStop)
	})
	register("sandbox_remove", ScopeRun, func(s *Server, m *mcp.Server) {
		addTool(s, m, &mcp.Tool{
			Name: "sandbox_remove",
			Description: "Remove a sandbox and its disk. The changes in the sandbox that are not on the host are lost: see review and clone of sandbox_get first. " +
				"A running sandbox needs force.",
			Annotations: changes("Remove a sandbox", true, true),
		}, s.sandboxRemove)
	})
}

// sandboxSummary is a sandbox in a result.
type sandboxSummary struct {
	Name      string            `json:"name"`
	ID        string            `json:"id"`
	Agent     string            `json:"agent"`
	State     string            `json:"state" jsonschema:"creating, starting, running, stopping, stopped, removing or error."`
	Mode      string            `json:"mode" jsonschema:"The workspace mode: direct, mountless, clone or review."`
	Backend   string            `json:"backend"`
	Template  string            `json:"template"`
	Workspace string            `json:"workspace,omitempty" jsonschema:"The host folder of the workspace."`
	Labels    map[string]string `json:"labels,omitempty"`
	CreatedAt string            `json:"created_at"`
	Error     string            `json:"error,omitempty" jsonschema:"Why the sandbox is in the state error."`
}

// sandboxDetail is the result of sandbox_get.
type sandboxDetail struct {
	sandboxSummary
	Workdir    string        `json:"workdir,omitempty" jsonschema:"The folder in the sandbox where commands start."`
	StartedAt  string        `json:"started_at,omitempty"`
	Mounts     []mountInfo   `json:"mounts"`
	Resources  resourceInfo  `json:"resources"`
	Ports      []portInfo    `json:"ports,omitempty"`
	Review     *reviewState  `json:"review,omitempty" jsonschema:"The state of a sandbox in review mode."`
	Clone      *cloneState   `json:"clone,omitempty" jsonschema:"The clone of a sandbox in clone mode, at the last check."`
	SharedWith []string      `json:"shared_with,omitempty" jsonschema:"The other running sandboxes that write to the same host folder."`
	Alerts     []string      `json:"alerts,omitempty" jsonschema:"Changes in the workspace that can run code on the host, for example a new Git hook. Tell the user. Only the user can restore or accept them."`
	Warnings   []string      `json:"warnings,omitempty"`
	Services   []string      `json:"services,omitempty" jsonschema:"The credential services with a placeholder in the sandbox."`
	Limited    []string      `json:"limited,omitempty" jsonschema:"The features that work only partly in the sandbox."`
	Helper     *helperDetail `json:"helper,omitempty" jsonschema:"Set for a helper sandbox that runs a local MCP server."`
}

type mountInfo struct {
	Source      string `json:"source" jsonschema:"The host folder."`
	Destination string `json:"destination" jsonschema:"The folder in the sandbox."`
	ReadOnly    bool   `json:"read_only,omitempty"`
}

type resourceInfo struct {
	CPUs        int   `json:"cpus,omitempty"`
	MemoryBytes int64 `json:"memory_bytes,omitempty"`
	DiskBytes   int64 `json:"disk_bytes,omitempty"`
}

type portInfo struct {
	HostIP    string `json:"host_ip,omitempty"`
	HostPort  int    `json:"host_port"`
	GuestPort int    `json:"guest_port"`
	Protocol  string `json:"protocol,omitempty"`
	State     string `json:"state,omitempty"`
}

type reviewState struct {
	Pending   int    `json:"pending" jsonschema:"The number of changes that are not applied to the host, at the last check."`
	Unchecked bool   `json:"unchecked,omitempty" jsonschema:"True when the number can be too small."`
	CheckedAt string `json:"checked_at,omitempty"`
	AppliedAt string `json:"applied_at,omitempty"`
}

type cloneState struct {
	Remote           string `json:"remote" jsonschema:"The name of the Git remote of the sandbox in the host repository."`
	Branch           string `json:"branch,omitempty"`
	UnfetchedCommits int    `json:"unfetched_commits" jsonschema:"The number of commits that are only in the sandbox."`
	UnmergedCommits  int    `json:"unmerged_commits" jsonschema:"The number of commits that the host repository has only in the branches of the remote."`
	UncommittedFiles int    `json:"uncommitted_files" jsonschema:"The number of files with changes that are not committed."`
	Unchecked        bool   `json:"unchecked,omitempty" jsonschema:"True when the numbers can be too small."`
	CheckedAt        string `json:"checked_at,omitempty"`
}

type helperDetail struct {
	Parent string `json:"parent"`
	Server string `json:"server"`
}

// summary converts a sandbox of the API. The daemon makes the text
// fields, but some of them can hold text from a guest or from a template,
// so they are cleaned.
func summary(sb *api.Sandbox) sandboxSummary {
	out := sandboxSummary{
		Name:      cleanText(sb.Name, maxName),
		ID:        cleanText(sb.Id, maxName),
		Agent:     cleanText(sb.Agent, 64),
		State:     string(sb.State),
		Mode:      string(sb.Mode),
		Backend:   cleanText(sb.Backend, 64),
		Template:  cleanText(sb.Template.Ref, 512),
		Workspace: cleanText(deref(sb.Workspace), 4096),
		CreatedAt: timeText(&sb.CreatedAt),
		Error:     cleanText(deref(sb.Error), 2048),
	}
	if sb.Labels != nil && len(*sb.Labels) > 0 {
		out.Labels = map[string]string{}
		for k, v := range *sb.Labels {
			out.Labels[cleanText(k, 128)] = cleanText(v, 512)
		}
	}
	return out
}

// detail converts a sandbox of the API for sandbox_get.
func detail(sb *api.Sandbox) sandboxDetail {
	out := sandboxDetail{
		sandboxSummary: summary(sb),
		Workdir:        cleanText(deref(sb.Workdir), 4096),
		StartedAt:      timeText(sb.StartedAt),
		Mounts:         []mountInfo{},
		Resources: resourceInfo{
			CPUs:        deref(sb.Resources.Cpus),
			MemoryBytes: deref(sb.Resources.MemoryBytes),
			DiskBytes:   deref(sb.Resources.DiskBytes),
		},
		SharedWith: cleanList(deref(sb.SharedWith), maxName),
		Warnings:   cleanList(deref(sb.Warnings), 2048),
		Services:   cleanList(deref(sb.Services), 128),
		Limited:    cleanList(deref(sb.Limited), 128),
	}
	for _, mt := range sb.Mounts {
		out.Mounts = append(out.Mounts, mountInfo{
			Source:      cleanText(mt.Source, 4096),
			Destination: cleanText(mt.Destination, 4096),
			ReadOnly:    deref(mt.ReadOnly),
		})
	}
	for _, p := range deref(sb.Ports) {
		out.Ports = append(out.Ports, portInfo{
			HostIP:    cleanText(deref(p.HostIp), 64),
			HostPort:  p.HostPort,
			GuestPort: p.GuestPort,
			Protocol:  string(deref(p.Protocol)),
			State:     string(deref(p.State)),
		})
	}
	if r := sb.Review; r != nil {
		out.Review = &reviewState{Pending: r.Pending, Unchecked: deref(r.Unchecked), CheckedAt: timeText(r.CheckedAt), AppliedAt: timeText(r.AppliedAt)}
	}
	if c := sb.Clone; c != nil {
		out.Clone = &cloneState{
			Remote:           cleanText(c.Remote, maxName),
			Branch:           cleanText(deref(c.Branch), 256),
			UnfetchedCommits: deref(c.UnfetchedCommits),
			UnmergedCommits:  deref(c.UnmergedCommits),
			UncommittedFiles: deref(c.UncommittedFiles),
			Unchecked:        deref(c.Unchecked),
			CheckedAt:        timeText(c.CheckedAt),
		}
	}
	if g := sb.Guard; g != nil {
		for i := range g.Alerts {
			out.Alerts = append(out.Alerts, cleanText(g.Alerts[i].Id, 64)+": "+cleanText(g.Alerts[i].Message, 2048))
		}
	}
	if h := sb.Helper; h != nil {
		out.Helper = &helperDetail{Parent: cleanText(h.Parent, maxName), Server: cleanText(h.Server, 128)}
	}
	return out
}

type sandboxListIn struct {
	Agent     string   `json:"agent,omitempty" jsonschema:"Show only the sandboxes of this agent, for example claude or shell."`
	Labels    []string `json:"labels,omitempty" jsonschema:"Show only the sandboxes that have all these labels. Give each label as key=value."`
	Workspace string   `json:"workspace,omitempty" jsonschema:"Show only the sandboxes of this absolute host folder."`
}

type sandboxListOut struct {
	Sandboxes []sandboxSummary `json:"sandboxes"`
	Omitted   int              `json:"omitted,omitempty" jsonschema:"The number of sandboxes that are not in the list, because the list has at most 200 items."`
}

func (s *Server) sandboxList(ctx context.Context, in sandboxListIn) (sandboxListOut, error) {
	params := &api.ListSandboxesParams{}
	if in.Agent != "" {
		params.Agent = &in.Agent
	}
	if in.Workspace != "" {
		params.Workspace = &in.Workspace
	}
	if len(in.Labels) > 0 {
		if len(in.Labels) > maxLabels {
			return sandboxListOut{}, toolError("labels has more than %d items", maxLabels)
		}
		l := slices.Clone(in.Labels)
		params.Label = &l
	}
	list, err := s.c.ListSandboxes(ctx, params)
	if err != nil {
		return sandboxListOut{}, err
	}
	slices.SortFunc(list, func(a, b api.Sandbox) int { return strings.Compare(a.Name, b.Name) })
	out := sandboxListOut{Sandboxes: []sandboxSummary{}}
	for i := range list {
		if len(out.Sandboxes) == maxList {
			out.Omitted = len(list) - maxList
			break
		}
		out.Sandboxes = append(out.Sandboxes, summary(&list[i]))
	}
	return out, nil
}

type nameIn struct {
	Name string `json:"name" jsonschema:"The name or the ID of the sandbox."`
}

func (s *Server) sandboxGet(ctx context.Context, in nameIn) (sandboxDetail, error) {
	if err := checkName(in.Name); err != nil {
		return sandboxDetail{}, err
	}
	sb, err := s.c.GetSandbox(ctx, in.Name)
	if err != nil {
		return sandboxDetail{}, err
	}
	return detail(sb), nil
}

type sandboxCreateIn struct {
	Agent     string            `json:"agent" jsonschema:"The agent of the sandbox, for example claude, codex, gemini, antigravity, copilot, cursor, opencode, pi, goose, grok, droid, kiro or shell. The user can also have agents of their own."`
	Name      string            `json:"name,omitempty" jsonschema:"The name of the new sandbox. When it is empty, the daemon makes a name from the agent and the workspace."`
	Workspace string            `json:"workspace,omitempty" jsonschema:"The host folder that the sandbox mounts as its workspace. It must be in a workspace root of this server. A relative path is relative to the first root. Leave it empty for a sandbox with no workspace."`
	Mode      string            `json:"mode,omitempty" jsonschema:"The workspace mode: direct (the sandbox writes to the host folder), review (the changes stay in the sandbox until review_apply), clone (the sandbox works on a private clone of a Git repository) or mountless (no workspace). The default is direct with a workspace and mountless with no workspace."`
	Template  string            `json:"template,omitempty" jsonschema:"A registry reference of the template image. The default comes from the agent."`
	Labels    map[string]string `json:"labels,omitempty" jsonschema:"Labels of the sandbox, at most 31. The server adds the label sandpit.mcp.created=1."`
	CPUs      int               `json:"cpus,omitempty" jsonschema:"The number of CPUs. 0 gives the default."`
	Memory    string            `json:"memory,omitempty" jsonschema:"The memory limit, for example 4GiB or 512MiB. Empty gives the default."`
	Start     *bool             `json:"start,omitempty" jsonschema:"Start the sandbox after the create. The default is true."`
}

type sandboxCreateOut struct {
	Name       string   `json:"name"`
	ID         string   `json:"id"`
	State      string   `json:"state"`
	Mode       string   `json:"mode"`
	Workspace  string   `json:"workspace,omitempty"`
	SharedWith []string `json:"shared_with,omitempty" jsonschema:"The other running sandboxes that write to the same host folder. For parallel work, use the mode clone."`
	Warnings   []string `json:"warnings,omitempty"`
}

func (s *Server) sandboxCreate(ctx context.Context, in sandboxCreateIn) (sandboxCreateOut, error) {
	req, err := s.createRequest(in)
	if err != nil {
		return sandboxCreateOut{}, err
	}
	op, err := s.c.CreateSandbox(ctx, req)
	if err != nil {
		return sandboxCreateOut{}, err
	}
	op, err = s.c.Wait(ctx, op.Id)
	if err != nil {
		return sandboxCreateOut{}, err
	}
	sb := op.Sandbox
	if sb == nil {
		sb, err = s.c.GetSandbox(ctx, deref(op.Target))
		if err != nil {
			return sandboxCreateOut{}, err
		}
	}
	sum := summary(sb)
	return sandboxCreateOut{
		Name:       sum.Name,
		ID:         sum.ID,
		State:      sum.State,
		Mode:       sum.Mode,
		Workspace:  sum.Workspace,
		SharedWith: cleanList(deref(sb.SharedWith), maxName),
		Warnings:   cleanList(deref(sb.Warnings), 2048),
	}, nil
}

// createRequest checks the arguments of sandbox_create and makes the
// create request.
func (s *Server) createRequest(in sandboxCreateIn) (api.SandboxCreate, error) {
	var req api.SandboxCreate
	if in.Agent == "" || len(in.Agent) > 64 {
		return req, toolError("agent is required: give an agent name, for example shell")
	}
	req.Agent = in.Agent
	if in.Name != "" {
		if err := checkName(in.Name); err != nil {
			return req, err
		}
		req.Name = &in.Name
	}
	if in.Mode != "" {
		mode := api.WorkspaceMode(in.Mode)
		if !mode.Valid() {
			return req, toolError("mode must be direct, mountless, clone or review")
		}
		req.Mode = &mode
	}
	if in.Workspace != "" {
		ws, err := s.checkWorkspace(in.Workspace)
		if err != nil {
			return req, err
		}
		req.Workspace = &ws
	}
	if t := strings.TrimSpace(in.Template); t != "" {
		if err := checkTemplate(t); err != nil {
			return req, err
		}
		req.Template = &t
	}
	labels := map[string]string{}
	if len(in.Labels) >= maxLabels {
		return req, toolError("labels has more than %d items", maxLabels-1)
	}
	maps.Copy(labels, in.Labels)
	labels[CreatedLabel] = "1"
	req.Labels = &labels
	var res api.Resources
	set := false
	if in.CPUs < 0 || in.CPUs > maxCPUs {
		return req, toolError("cpus must be from 0 to %d", maxCPUs)
	}
	if in.CPUs > 0 {
		res.Cpus, set = ptr(in.CPUs), true
	}
	if in.Memory != "" {
		n, err := parseSize(in.Memory)
		if err != nil || n <= 0 || n > maxMemory {
			return req, toolError("memory must be a size such as 4GiB or 512MiB")
		}
		res.MemoryBytes, set = &n, true
	}
	if set {
		req.Resources = &res
	}
	if in.Start != nil {
		req.Start = ptr(*in.Start)
	}
	return req, nil
}

// checkTemplate refuses a template that is a path on the daemon host. A
// prompt could use such a reference to read a host file. The daemon
// refuses it for a token below admin too.
func checkTemplate(t string) error {
	switch {
	case len(t) > 512 || strings.ContainsAny(t, " \t\n\r\x00"):
		return toolError("template is not a valid image reference")
	case strings.HasPrefix(t, "oci-layout:"), strings.HasPrefix(t, "docker-archive:"),
		strings.HasPrefix(t, "/"), strings.HasPrefix(t, "."), strings.HasPrefix(t, "~"):
		return toolError("template must be a registry reference, not a path on the host")
	}
	return nil
}

// parseSize reads a size such as "1024", "512k", "512MiB", "4g", "4GB"
// or "1.5GiB". All units are powers of 1024.
func parseSize(s string) (int64, error) {
	t := strings.ToLower(strings.TrimSpace(s))
	t = strings.TrimSuffix(t, "b")
	t = strings.TrimSuffix(t, "i")
	mult := 1.0
	if t != "" {
		switch t[len(t)-1] {
		case 'k':
			mult = 1 << 10
		case 'm':
			mult = 1 << 20
		case 'g':
			mult = 1 << 30
		case 't':
			mult = 1 << 40
		}
		if mult != 1 {
			t = t[:len(t)-1]
		}
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
	if err != nil || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) || v*mult >= math.MaxInt64 {
		return 0, fmt.Errorf("bad size %q", s)
	}
	return int64(v * mult), nil
}

type stateOut struct {
	Name  string `json:"name"`
	State string `json:"state" jsonschema:"The state after the call. removed for a sandbox that sandbox_remove removed, and for a sandbox that the daemon removes when it stops."`
}

func (s *Server) sandboxStart(ctx context.Context, in nameIn) (stateOut, error) {
	if err := checkName(in.Name); err != nil {
		return stateOut{}, err
	}
	op, err := s.c.StartSandbox(ctx, in.Name)
	if err != nil {
		return stateOut{}, err
	}
	return s.waitState(ctx, in.Name, op)
}

type sandboxStopIn struct {
	Name     string `json:"name" jsonschema:"The name or the ID of the sandbox."`
	TimeoutS int    `json:"timeout_s,omitempty" jsonschema:"The time in seconds that the sandbox gets to stop before the daemon kills it, at most 300. 0 gives the default of the daemon."`
}

func (s *Server) sandboxStop(ctx context.Context, in sandboxStopIn) (stateOut, error) {
	if err := checkName(in.Name); err != nil {
		return stateOut{}, err
	}
	if in.TimeoutS < 0 || in.TimeoutS > 300 {
		return stateOut{}, toolError("timeout_s must be from 0 to 300")
	}
	var timeout *int
	if in.TimeoutS > 0 {
		timeout = ptr(in.TimeoutS)
	}
	op, err := s.c.StopSandbox(ctx, in.Name, timeout)
	if err != nil {
		return stateOut{}, err
	}
	out, err := s.waitState(ctx, in.Name, op)
	if client.IsNotFound(err) {
		// The daemon removes a sandbox with auto_remove after its stop.
		return stateOut{Name: cleanText(in.Name, maxName), State: "removed"}, nil
	}
	return out, err
}

type sandboxRemoveIn struct {
	Name  string `json:"name" jsonschema:"The name or the ID of the sandbox."`
	Force bool   `json:"force,omitempty" jsonschema:"Remove the sandbox also when it runs."`
}

func (s *Server) sandboxRemove(ctx context.Context, in sandboxRemoveIn) (stateOut, error) {
	if err := checkName(in.Name); err != nil {
		return stateOut{}, err
	}
	op, err := s.c.RemoveSandbox(ctx, in.Name, in.Force)
	if err != nil {
		return stateOut{}, err
	}
	if _, err := s.c.Wait(ctx, op.Id); err != nil {
		return stateOut{}, err
	}
	return stateOut{Name: cleanText(in.Name, maxName), State: "removed"}, nil
}

// waitState waits for the operation of a start or a stop and returns the
// state of the sandbox.
func (s *Server) waitState(ctx context.Context, name string, op *api.Operation) (stateOut, error) {
	op, err := s.c.Wait(ctx, op.Id)
	if err != nil {
		return stateOut{}, err
	}
	sb := op.Sandbox
	if sb == nil {
		if sb, err = s.c.GetSandbox(ctx, name); err != nil {
			return stateOut{}, err
		}
	}
	return stateOut{Name: cleanText(sb.Name, maxName), State: string(sb.State)}, nil
}
