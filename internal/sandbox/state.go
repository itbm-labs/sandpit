package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/atomicfile"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/secrets"
)

const (
	// stateFileName is the state file in the data folder of a sandbox.
	stateFileName = "sandbox.json"
	// stateVersion is the version of the state file format.
	stateVersion = 1
	// maxStateFile limits the size of a state file that the manager reads.
	maxStateFile = 4 << 20
)

// agentState is the resolved agent adapter of a sandbox. The manager keeps
// it in the state file, so that a sandbox keeps its command, environment
// and rules after a restart, also when the template or the adapter changes.
type agentState struct {
	Command  []string          `json:"command"`
	Env      map[string]string `json:"env,omitempty"`
	Rules    []string          `json:"rules,omitempty"`
	Services []string          `json:"services,omitempty"`
}

func (a agentState) clone() agentState {
	a.Command = slices.Clone(a.Command)
	a.Env = maps.Clone(a.Env)
	a.Rules = slices.Clone(a.Rules)
	a.Services = slices.Clone(a.Services)
	return a
}

// stateFile is the format of sandbox.json.
type stateFile struct {
	Version int        `json:"version"`
	Sandbox *Sandbox   `json:"sandbox"`
	Agent   agentState `json:"agent"`
}

func encodeState(sb *Sandbox, ag agentState) ([]byte, error) {
	b, err := json.MarshalIndent(stateFile{Version: stateVersion, Sandbox: sb, Agent: ag}, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

var knownStates = map[State]bool{
	StateCreating: true, StateStopped: true, StateStarting: true, StateRunning: true,
	StateStopping: true, StateRemoving: true, StateError: true,
}

// parseState reads a state file and checks it. id is the name of the
// folder of the file.
func parseState(data []byte, id string) (*Sandbox, agentState, error) {
	var f stateFile
	err := json.Unmarshal(data, &f)
	if f.Version > stateVersion {
		// This comes before err: a newer format can have a field with
		// another type.
		return nil, agentState{}, fmt.Errorf("a newer version of Sandpit wrote the state file (version %d of the format, and this daemon reads version %d); update Sandpit",
			f.Version, stateVersion)
	}
	if err != nil {
		return nil, agentState{}, fmt.Errorf("bad state file: %w", err)
	}
	if f.Version != stateVersion {
		return nil, agentState{}, fmt.Errorf("state file version %d is not supported", f.Version)
	}
	sb := f.Sandbox
	if sb == nil {
		return nil, agentState{}, errors.New("the state file has no sandbox")
	}
	if !validID(sb.ID) || sb.ID != id {
		return nil, agentState{}, fmt.Errorf("the state file has the ID %q, not %q", cleanText(sb.ID, 40), id)
	}
	if err := validateName(sb.Name); err != nil {
		return nil, agentState{}, err
	}
	if !knownStates[sb.State] {
		return nil, agentState{}, fmt.Errorf("unknown state %q", cleanText(string(sb.State), 40))
	}
	if !knownRepairs[sb.Repair] {
		return nil, agentState{}, fmt.Errorf("unknown repair %q", cleanText(string(sb.Repair), 40))
	}
	switch sb.Mode {
	case ModeDirect, ModeMountless, ModeClone, ModeReview:
	default:
		return nil, agentState{}, fmt.Errorf("unknown workspace mode %q", cleanText(string(sb.Mode), 40))
	}
	if sb.Mode == ModeDirect && !isHostAbsClean(sb.Workspace) {
		return nil, agentState{}, errors.New("a direct-mount sandbox needs an absolute workspace path")
	}
	if err := checkCloneState(sb); err != nil {
		return nil, agentState{}, err
	}
	if err := sb.Worktree.check(); err != nil {
		return nil, agentState{}, err
	}
	if err := checkReviewSandbox(sb); err != nil {
		return nil, agentState{}, err
	}
	if err := sb.currentSettings().check(); err != nil {
		return nil, agentState{}, err
	}
	if sb.Pending != nil {
		if err := sb.Pending.check(); err != nil {
			return nil, agentState{}, fmt.Errorf("the settings for the next start are not valid: %w", err)
		}
	}
	if sb.BaseMounts < 0 || sb.BaseMounts > len(sb.Mounts) {
		sb.BaseMounts = 0
	}
	if err := checkLifecycle(sb.RestartPolicy, sb.IdleTimeout, sb.AutoRemove); err != nil {
		// The sandbox stays usable: only the automatic work is off.
		sb.RestartPolicy, sb.IdleTimeout, sb.AutoRemove = "", 0, false
	}
	if sb.Workdir != "" && !isAbsClean(sb.Workdir) {
		return nil, agentState{}, errors.New("the working folder is not an absolute path")
	}
	if sb.StartDir != "" && !isAbsClean(sb.StartDir) {
		return nil, agentState{}, errors.New("the start folder is not an absolute path")
	}
	if sb.Creds != nil && sb.Creds.Name != sb.Name {
		return nil, agentState{}, errors.New("the credential bindings are for another sandbox")
	}
	if err := checkHelperState(sb); err != nil {
		return nil, agentState{}, err
	}
	if err := checkBuilderState(sb); err != nil {
		return nil, agentState{}, err
	}
	if err := sb.Kit.check(); err != nil {
		return nil, agentState{}, err
	}
	if err := sb.Setup.check(); err != nil {
		return nil, agentState{}, err
	}
	if sb.Kit != nil && sb.Helper != nil {
		return nil, agentState{}, errors.New("an MCP helper sandbox has kits")
	}
	ports, err := checkPorts(sb.Ports)
	if err != nil {
		return nil, agentState{}, err
	}
	sb.Ports = ports
	labels, xerr := checkLabels(sb.Labels)
	if xerr != nil {
		return nil, agentState{}, fmt.Errorf("the labels are not valid: %s", xerr.Message)
	}
	sb.Labels = labels
	for service, account := range sb.Accounts {
		if !secrets.ValidName(service) || !secrets.ValidAccount(account) {
			return nil, agentState{}, errors.New("an account is not valid")
		}
	}
	if sb.SSHAgent != nil {
		c, err := sb.SSHAgent.Check()
		if err != nil {
			return nil, agentState{}, fmt.Errorf("the SSH agent settings are not valid: %s", err.Error())
		}
		sb.SSHAgent = nil
		if c.Enabled {
			sb.SSHAgent = &c
		}
	}
	upgradeShell(sb, &f.Agent)
	if err := sb.Model.check(); err != nil {
		return nil, agentState{}, fmt.Errorf("the model server is not valid: %w", err)
	}
	return sb, f.Agent, nil
}

// oldShellCommand is the command of the shell agent in the state files of
// earlier versions. It gave no argument to the shell.
var oldShellCommand = []string{"/bin/sh", "-c", "command -v bash >/dev/null 2>&1 && exec bash -l; exec sh -l"}

// upgradeShell replaces the command of the shell agent of an earlier version.
// With the old command, a run with arguments would start a shell that ignores
// them and gives the exit code 0. The arguments that the sandbox keeps had no
// effect before. The user gave them for this shell, so they have an effect
// from now on, as in a new sandbox, and a warning tells it.
//
// The command of a later version, agents.BashCommand, did not look at the
// login shell. The change needs no warning: the login shell was Bash.
func upgradeShell(sb *Sandbox, ag *agentState) {
	if slices.Equal(ag.Command, agents.BashCommand()) {
		ag.Command = agents.ShellCommand()
		return
	}
	if !slices.Equal(ag.Command, oldShellCommand) {
		return
	}
	ag.Command = agents.ShellCommand()
	if len(sb.AgentArgs) > 0 {
		sb.Warnings = append(sb.Warnings, "The shell now gets the agent arguments of the sandbox at each start. An earlier version of Sandpit ignored them. "+
			"To see them, run: sandpit inspect "+sb.Name+". To remove them, make the sandbox again with no arguments.")
	}
}

// readState reads the state file of a sandbox folder. It returns an error
// that wraps os.ErrNotExist when the file does not exist.
func readState(dir, id string) (*Sandbox, agentState, error) {
	f, err := os.Open(filepath.Join(dir, stateFileName))
	if err != nil {
		return nil, agentState{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxStateFile+1))
	if err != nil {
		return nil, agentState{}, err
	}
	if len(data) > maxStateFile {
		return nil, agentState{}, errors.New("the state file is too large")
	}
	return parseState(data, id)
}

// writeFileAtomic replaces a file in one step, with mode 0600. It does not
// make the folder: a late write must not bring back a removed sandbox.
func writeFileAtomic(name string, data []byte) error {
	return atomicfile.Write(name, data, 0o600)
}

// isAbsClean tells if p is a clean absolute slash path.
func isAbsClean(p string) bool {
	return p != "" && path.IsAbs(p) && path.Clean(p) == p
}

// cloneSandbox returns a deep copy of sb.
func cloneSandbox(sb *Sandbox) *Sandbox {
	if sb == nil {
		return nil
	}
	c := *sb
	c.Mounts = slices.Clone(sb.Mounts)
	if c.Mounts == nil {
		c.Mounts = []backend.Mount{}
	}
	c.Shadows = slices.Clone(sb.Shadows)
	c.ShadowFiles = slices.Clone(sb.ShadowFiles)
	c.Limited = slices.Clone(sb.Limited)
	c.Warnings = slices.Clone(sb.Warnings)
	c.Env = maps.Clone(sb.Env)
	c.AgentArgs = slices.Clone(sb.AgentArgs)
	c.AgentConfig = copyBool(sb.AgentConfig)
	c.GitDirs = slices.Clone(sb.GitDirs)
	c.Services = slices.Clone(sb.Services)
	c.Ports = slices.Clone(sb.Ports)
	c.PortStatus = slices.Clone(sb.PortStatus)
	c.SSHAgent = cloneSSHAgent(sb.SSHAgent)
	c.Labels = maps.Clone(sb.Labels)
	c.Accounts = maps.Clone(sb.Accounts)
	c.Helper = sb.Helper.clone()
	c.Builder = sb.Builder.clone()
	c.Kit = sb.Kit.clone()
	c.Caches = sb.Caches.clone()
	c.ShadowDirs = slices.Clone(sb.ShadowDirs)
	if sb.Pending != nil {
		p := sb.Pending.clone()
		c.Pending = &p
	}
	c.Model = sb.Model.clone()
	if sb.Clone != nil {
		cl := *sb.Clone
		c.Clone = &cl
	}
	if sb.Worktree != nil {
		wt := *sb.Worktree
		c.Worktree = &wt
	}
	if sb.CopiedFiles != nil {
		cf := CopiedFiles{Count: sb.CopiedFiles.Count, Names: slices.Clone(sb.CopiedFiles.Names)}
		c.CopiedFiles = &cf
	}
	c.SharedWith = slices.Clone(sb.SharedWith)
	c.Review = sb.Review.Clone()
	if sb.ForkedFrom != nil {
		f := *sb.ForkedFrom
		c.ForkedFrom = &f
	}
	c.ForkMissing = sb.ForkMissing.clone()
	c.History = sb.History.clone()
	if sb.Creds != nil {
		cr := credentials.Sandbox{Name: sb.Creds.Name, Bindings: slices.Clone(sb.Creds.Bindings)}
		c.Creds = &cr
	}
	if sb.AgentSession != nil {
		x := cloneExec(sb.AgentSession)
		c.AgentSession = x
	}
	if sb.AgentStatus != nil {
		st := *sb.AgentStatus
		c.AgentStatus = &st
	}
	return &c
}

// publicSandbox returns a copy of sb for operations and events: it has no
// user environment, no agent arguments, no placeholders, no MCP gateway
// token and no lease ID of a builder, because these can hold values that
// the user wants to keep private.
func publicSandbox(sb *Sandbox) *Sandbox {
	if sb == nil {
		return nil
	}
	c := cloneSandbox(sb)
	c.Env = nil
	if c.Pending != nil {
		c.Pending.Env = nil
	}
	c.AgentArgs = nil
	c.Creds = nil
	c.MCPToken = ""
	if c.Builder != nil {
		c.Builder.Lease = ""
	}
	// The definition holds an environment too.
	c.Definition = nil
	if c.Kit != nil {
		// The kit options hold host paths.
		c.Kit.Options = nil
	}
	return c
}

func cloneExec(x *Exec) *Exec {
	if x == nil {
		return nil
	}
	c := *x
	c.Cmd = slices.Clone(x.Cmd)
	if x.ExitCode != nil {
		v := *x.ExitCode
		c.ExitCode = &v
	}
	return &c
}
