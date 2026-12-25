package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/go-containerregistry/pkg/v1/remote/transport"

	"github.com/itbm-labs/sandpit/internal/agentdef"
	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/cloneinfo"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/diskspace"
	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/nearest"
	"github.com/itbm-labs/sandpit/internal/orgpolicy"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/internal/realpath"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/internal/workspace"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// Limits of a create request.
const (
	maxMounts     = 32
	maxShadows    = 32
	maxEnv        = 256
	maxEnvName    = 256
	maxEnvValue   = 32 << 10
	maxAgentArgs  = 256
	maxArgLen     = 32 << 10
	minMemory     = 64 << 20
	minDisk       = 64 << 20
	worktreeLimit = 2 * time.Minute
	// defaultAgentWorkdir is the workdir of a mountless sandbox when the
	// template has no WORKDIR.
	defaultAgentWorkdir = "/home/agent/workspace"
)

// systemPaths are guest paths that a mount must not cover, because the
// guest needs them. Sandpit makes the SSH agent, BROWSER, review, kit and
// agent configuration folders in the guest.
var systemPaths = []string{"/proc", "/sys", "/dev", "/.sandpit", "/run/sandpit", cloneSourceParent, guestproto.SSHAgentSocketDir, guestproto.BrowserSocketDir, guestproto.ReviewDir, guestproto.KitDir, guestproto.AgentConfigDir, "/etc/resolv.conf", "/etc/hosts"}

// createPlan is a checked create request.
type createPlan struct {
	agent   agents.Agent
	mode    Mode
	drv     backend.Driver
	tplRef  string
	ws      workspace.Info
	shadows []string // guest paths
	start   bool
	// workdir is the start folder of the request (startdir.go).
	workdir string
	pull    PullPolicy
	// helper is the plan of a helper sandbox, or nil (mcphelper.go).
	helper *helperPlan
	// def is the definition of the agent, or nil for a built-in agent
	// (useragents.go).
	def *agentdef.Definition
	// build makes the template tplRef when the store does not have it, or
	// is nil (agentbuild.go).
	build *agentBuild
	// kits is the checked kit request of a kit sandbox, or nil (kits.go).
	// tplRef is then empty until the kits are composed.
	kits *kitRequest
	// version is the version of the agent that the create asks the vendor
	// for, or nil (agentversions.go). tplRef is then empty until the answer.
	version *agentVersion
	// personal selects the template again on an image with the personal setup
	// of the user, or nil (personal.go).
	personal *personalRequest
	// move is the move import (move_import.go) or the fork (fork.go) that
	// makes the sandbox, or nil.
	move *moveCreate
	// model is the plan of the model server, or nil (model.go).
	model *modelPlan
	// ask is CreateRequest.Ask.
	ask *bool
}

func (m *manager) create(ctx context.Context, req CreateRequest) (*Operation, error) {
	if req.Builder != nil {
		return m.createBuilder(ctx, req)
	}
	return m.createWith(ctx, req, nil)
}

// createWith checks a create request and starts the create. mv is the move
// import that makes the sandbox, or nil (move_import.go). With mv, the
// sandbox gets the ID and the template of mv, the name must be free, and
// createWith starts no operation: it returns no operation, and it sets
// mv.e and mv.plan. The caller then holds the operation lock of mv.e, and
// runs runCreate.
func (m *manager) createWith(ctx context.Context, req CreateRequest, mv *moveCreate) (*Operation, error) {
	from := ctx
	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return nil, errClosed()
	}
	s := m.settings()
	// The organisation policy: a policy that is not valid or expired
	// stops each create first, before a worktree or a disk exists.
	oc := m.orgConstraints()
	if oc.FailClosed() {
		return nil, errOrgInvalid(oc)
	}

	var (
		ag   agents.Agent
		def  *agentdef.Definition
		xerr *Error
	)
	// Such a sandbox runs no agent.
	noAgent := req.helper != nil || req.Builder != nil || req.setup != nil
	if noAgent {
		// An agent file of the user does not change a helper sandbox, a
		// builder sandbox or a setup sandbox.
		ag, xerr = lookupAgent(req.Agent)
	} else if mv != nil && mv.fork != nil {
		// The agent file can have changed after the create of the source.
		if def = mv.fork.def; def != nil {
			ag = def.Adapter(nil)
		} else {
			ag, xerr = lookupAgent(req.Agent)
		}
	} else {
		ag, def, xerr = m.resolveAgent(req.Agent)
	}
	if xerr != nil {
		return nil, xerr
	}
	mode, xerr := resolveMode(req)
	if xerr != nil {
		return nil, xerr
	}
	if xerr := checkOrgMode(oc, mode); xerr != nil {
		return nil, xerr
	}
	if req.Name != "" {
		if err := validateName(req.Name); err != nil {
			return nil, errInvalid("Use 2 to 63 letters, digits, hyphens and periods.", "%v", err)
		}
	}
	res, xerr := resolveResources(req.Resources, s)
	if xerr != nil {
		return nil, xerr
	}
	env, xerr := checkEnv(req.Env)
	if xerr != nil {
		return nil, xerr
	}
	args, xerr := checkArgs(req.AgentArgs)
	if xerr != nil {
		return nil, xerr
	}
	if xerr := checkAgentConfigRequest(req, ag); xerr != nil {
		return nil, xerr
	}
	sshCfg, xerr := checkSSHRequest(req.SSHAgent)
	if xerr != nil {
		return nil, xerr
	}
	if xerr := checkOrgSSH(oc, sshCfg != nil && sshCfg.Enabled); xerr != nil {
		return nil, xerr
	}
	disp, xerr := checkDisplayRequest(req.Display)
	if xerr != nil {
		return nil, xerr
	}
	if xerr := checkOrgDisplay(oc, !disp.IsZero()); xerr != nil {
		return nil, xerr
	}
	labels, xerr := checkLabels(req.Labels)
	if xerr != nil {
		return nil, xerr
	}
	if xerr := checkLifecycle(req.RestartPolicy, req.IdleTimeout, req.AutoRemove); xerr != nil {
		return nil, xerr
	}
	if req.helper == nil && req.setup == nil {
		if xerr := checkReservedLabels(labels); xerr != nil {
			return nil, xerr
		}
	}
	// The settings that select the template of the agent.
	ts, xerr := m.withBaseImage(s, ag.Name, def, req.BaseImage, req.Template)
	if xerr != nil {
		return nil, xerr
	}
	// A moved sandbox keeps its accounts, also when this host does not have
	// their secrets yet.
	accounts, xerr := m.checkAccounts(req.Accounts, mv == nil)
	if xerr != nil {
		return nil, xerr
	}
	// The kits: the references, the arguments and kits_allowed of the
	// organisation policy, before a worktree or a disk exists.
	var kitReq *kitRequest
	if def != nil && len(def.Kits) > 0 && mv == nil {
		// The kits of the agent file come first, because they have the
		// workload kit.
		if req.Template != "" {
			return nil, errInvalid("Remove --template, or change the agent file.",
				"the image of the agent %s comes from its kits, so the sandbox cannot have a template", ag.Name)
		}
		req.Kits = append(definitionKits(def), req.Kits...)
	}
	switch {
	case len(req.Kits) > 0:
		if req.helper != nil {
			return nil, errInvalid("", "an MCP helper sandbox cannot have kits")
		}
		if kitReq, xerr = checkKitRequest(oc, req.Kits, req.RejectCapabilities, req.KitOptions); xerr != nil {
			return nil, xerr
		}
		// The template of the agent counts only when no kit is a workload
		// kit (kit_base.go). The kits of an agent file have one.
		if mv == nil && (def == nil || len(def.Kits) == 0) {
			kitReq.base = m.newKitBaseRequest(ag, def, ts, req.Template, disp)
			kitReq.base.image = req.BaseImage
		}
	case len(req.RejectCapabilities) > 0 || req.KitOptions != nil:
		return nil, errInvalid("Give at least one kit.", "reject_capabilities and kit_options need kits")
	}
	caches, cacheScope, xerr := checkCacheNames(req.Caches, req.CacheScope)
	switch {
	case xerr != nil:
		return nil, xerr
	case len(caches) == 0:
	case req.helper != nil || req.Builder != nil:
		return nil, errInvalid("", "an MCP helper sandbox and a builder sandbox cannot have package caches")
	case kitReq != nil || mv.hasKits():
		return nil, errInvalid("A kit can ask for its own storage with the capability volume@1.", "a sandbox with kits cannot have package caches")
	case cacheScope == CacheScopeProject && !hasWorkspace(mode):
		return nil, errInvalid("Give a workspace. To share the caches between all projects, use --cache-scope all.",
			"a sandbox with no workspace has no project for its package caches")
	}
	// The model server and the permission prompts of the agent. A helper
	// sandbox and a builder sandbox run no agent.
	var (
		model     *modelPlan
		modelNote string
		ask       bool
	)
	if !noAgent {
		if model, modelNote, xerr = planModel(ag, req.Model, s); xerr != nil {
			return nil, xerr
		}
		if model != nil {
			model.noCredentials = req.NoCredentials
		}
		if ask, xerr = planAsk(ag, kitReq != nil && kitReq.base == nil || mv.hasKits(), req.Ask, s); xerr != nil {
			return nil, xerr
		}
	}
	tplRef, wantBase := "", ""
	var (
		version *agentVersion
		build   *agentBuild
	)
	if mv != nil {
		// The template is in the store.
		tplRef = mv.tplRef
	} else if kitReq == nil {
		c, base, xerr := m.createTemplate(ag, def, ts, req.Template, disp)
		if xerr != nil {
			return nil, xerr
		}
		tplRef, version, build, wantBase = c.ref, c.version, c.build, base
	}
	if xerr := checkPullPolicy(req.Pull, len(req.Kits) > 0); xerr != nil {
		return nil, xerr
	}
	ports, xerr := checkCreatePorts(req.Ports)
	if xerr != nil {
		return nil, xerr
	}
	rules, xerr := createRules(req.AllowNetwork, req.DenyNetwork)
	if xerr != nil {
		return nil, xerr
	}
	if xerr := checkStartDir(req.Workdir); xerr != nil {
		return nil, xerr
	}
	extra, xerr := m.checkMounts(req.Mounts, m.guestHome(req, mode))
	if xerr != nil {
		return nil, xerr
	}
	if mode == ModeReview {
		if xerr := checkReviewMounts(extra); xerr != nil {
			return nil, xerr
		}
	}
	if len(req.Shadows) > maxShadows {
		return nil, errInvalid("", "too many shadow paths: %d (the limit is %d)", len(req.Shadows), maxShadows)
	}
	if len(req.Shadows) > 0 && mode == ModeClone {
		return nil, errInvalid("Shadow folders work only in the mode direct. The clone is on the sandbox disk.", "a sandbox in clone mode cannot have shadow folders")
	}
	if len(req.Shadows) > 0 && mode != ModeDirect && mode != ModeReview {
		return nil, errInvalid("Shadow folders are paths in the workspace.", "a mountless sandbox cannot have shadow folders")
	}
	if req.Worktree != "" && mode != ModeDirect && mode != ModeReview {
		return nil, errInvalid("Give the repository as the workspace.", "--worktree needs a workspace")
	}
	beName, drv, chk, xerr := m.resolveBackend(ctx, req.Backend, s)
	if xerr != nil {
		return nil, xerr
	}

	if xerr := checkInclude(req, mode); xerr != nil {
		return nil, xerr
	}
	if req.WorktreeFrom != "" && req.Worktree == "" {
		return nil, errInvalid("Give the branch with --worktree BRANCH.", "the start commit is for the branch of a new worktree")
	}
	if req.CloneOrigin != nil && mode != ModeClone {
		return nil, errInvalid("Use --mode clone, or remove the option.", "the option for the remote origin is only for clone mode")
	}

	var ws workspace.Info
	var wt *madeWorktree
	var patterns []shadowPattern
	if mode == ModeClone {
		// buildMounts checks the Git files of the workspace.
		if ws, xerr = m.inspectWorkspace(req.Workspace); xerr != nil {
			return nil, xerr
		}
	}
	if mode == ModeDirect || mode == ModeReview {
		if ws, xerr = m.inspectWorkspace(req.Workspace); xerr != nil {
			return nil, xerr
		}
		// Check the shadow paths before a worktree exists. The shadows of an
		// import are paths.
		if mv == nil {
			if req.Shadows, patterns, xerr = splitShadows(req.Shadows, ws); xerr != nil {
				return nil, xerr
			}
		}
		first, xerr := resolveShadows(req.Shadows, ws)
		if xerr != nil {
			return nil, xerr
		}
		req.Shadows = first.typed
		if req.Worktree != "" {
			// A refused create leaves no worktree.
			if sensitive := m.checkSensitive(req, "", extra); sensitive != nil {
				return nil, sensitive
			}
			if kitReq != nil {
				// A sandbox with kits has no official agent template.
			} else if xerr := m.checkOfficialWorktree(m.neededTemplate(tplRef, build), ws, req.Worktree); xerr != nil {
				return nil, xerr
			}
			// Before the worktree exists.
			next := ws
			next.Path = predictWorktree(ws, req.Worktree)
			next.RealPath = next.Path
			if xerr := m.checkNewModel(ctx, model, req.Name, ag.Name, mode, next, kitReq); xerr != nil {
				return nil, xerr
			}
			// A folder that does not exist fails before git makes the
			// worktree.
			if _, xerr := resolveStartDir(req.Workdir, mode, ws, extra, nil); xerr != nil {
				return nil, xerr
			}
			if ws, wt, xerr = m.makeWorktree(ctx, req, ag.Name, mode, ws, extra); xerr != nil {
				return nil, xerr
			}
		}
	}
	shadows, xerr := resolveShadows(req.Shadows, ws)
	if xerr != nil {
		return nil, xerr
	}
	notes, xerr := shadows.addMatches(ctx, patterns, ws)
	if xerr != nil {
		if wt != nil {
			wt.Undo(ctx)
		}
		return nil, xerr
	}
	mounts, gitDirs, warnings, xerr := m.buildMounts(mode, ws, extra)
	if xerr != nil {
		return nil, xerr
	}
	warnings = append(warnings, notes...)
	if beName == backendOpenVMM {
		if xerr := checkOpenVMMMounts(mounts); xerr != nil {
			return nil, xerr
		}
	}
	// The Docker Engine is on when the setting and the organisation
	// policy allow it. A fork keeps the value of its source in place of the
	// setting. A helper sandbox has none. A kit sandbox gets it only from
	// dockerd@1 (kit_dockerd.go).
	docker := s.DockerEnabled()
	if mv != nil && mv.fork != nil {
		docker = mv.fork.docker
	}
	docker = docker && oc.DockerAllowed() && req.helper == nil && req.setup == nil && kitReq == nil && !mv.hasKits()
	limited := slices.Clone(chk.Limited)
	if kitReq != nil {
		kitReq.dockerLimited = slices.Contains(limited, featureDocker)
	}
	if !docker {
		limited = slices.DeleteFunc(limited, func(f string) bool { return f == "docker" })
	}

	startDir, xerr := resolveStartDir(req.Workdir, mode, ws, mounts, shadows.folders())
	if xerr != nil {
		return nil, xerr
	}
	if mv != nil {
		xerr = m.assumeModel(ctx, model)
	} else {
		xerr = m.checkNewModel(ctx, model, req.Name, ag.Name, mode, ws, kitReq)
	}
	if xerr != nil {
		return nil, xerr
	}
	plan := &createPlan{agent: ag, mode: mode, drv: drv, tplRef: tplRef, ws: ws, shadows: shadows.paths, start: req.Start,
		workdir: req.Workdir, pull: req.Pull, helper: req.helper, def: def, version: version, build: build, kits: kitReq, move: mv, model: model, ask: req.Ask}
	if kitReq == nil && mv == nil {
		plan.personal = &personalRequest{agent: ag, def: def, settings: ts, template: req.Template, pull: req.Pull}
	}
	// An official agent template that the daemon cannot make stops a new
	// sandbox, not the reuse of an existing one.
	var missing *Error
	if kitReq == nil && mv == nil {
		missing = m.checkOfficial(m.neededTemplate(tplRef, build))
	}
	// A sensitive folder also stops only a new sandbox: the user accepted
	// the folder of a sandbox that exists.
	sensitive := m.checkSensitive(req, ws.RealPath, extra)
	// A mount over the Docker folder of a microVM guest also stops only a
	// new sandbox. A reuse keeps the backend and the mounts of the sandbox
	// that exists.
	var dockerDirErr *Error
	if docker && usesBaseDisk(drv) {
		dockerDirErr = checkDockerDir(mounts, shadows.paths)
	}

	// Find the sandbox for the same workspace and agent, or add a new one.
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, errClosed()
	}
	if (req.helper != nil || req.Builder != nil) && m.byName[req.Name] != nil {
		// A helper never uses a sandbox that exists: EnsureHelper looks
		// for the helper first. createBuilder does the same.
		m.mu.Unlock()
		return nil, newError(CodeConflict, "Try again.", "the name %s is taken", req.Name)
	}
	if mv != nil {
		// An import and a fork never use a sandbox that exists.
		if xerr := m.checkMoveLocked(mv, req.Name, ag.Name, mode, ws); xerr != nil {
			m.mu.Unlock()
			return nil, xerr
		}
	}
	var reuse *entry
	if req.Name != "" {
		e, xerr := m.checkNameLocked(req.Name, ag.Name, mode, ws)
		if xerr != nil {
			m.mu.Unlock()
			return nil, xerr
		}
		reuse = e
	} else {
		reuse = m.findReuseLocked(ag.Name, mode, ws, kitReq)
	}
	// A sandbox whose create did not end gets the settings of this
	// request, and keeps its ID and its name (repair.go).
	var broken *entry
	if reuse != nil && reuse.incompleteLocked() {
		broken, reuse = reuse, nil
	}
	if reuse != nil {
		// The kits are fixed at create; a recreate changes them.
		if xerr := checkReuseKits(reuse, kitReq, req); xerr != nil {
			m.mu.Unlock()
			return nil, xerr
		}
		// The template is fixed at create. Only a short name asks for one
		// that has something.
		if xerr := checkReuseBase(reuse.sb, wantBase); xerr != nil {
			m.mu.Unlock()
			return nil, xerr
		}
		// The SSH agent settings are fixed at create.
		if xerr := checkReuseSSH(reuse.sb, req.SSHAgent != nil, sshCfg); xerr != nil {
			m.mu.Unlock()
			return nil, xerr
		}
		// The display is also fixed at create.
		if xerr := checkReuseDisplay(reuse.sb, disp); xerr != nil {
			m.mu.Unlock()
			return nil, xerr
		}
		if xerr := checkReuseAccounts(reuse.sb, accounts); xerr != nil {
			m.mu.Unlock()
			return nil, xerr
		}
		if xerr := m.checkReuseAgentConfig(reuse.sb, req.AgentConfig); xerr != nil {
			m.mu.Unlock()
			return nil, xerr
		}
		// The labels are also fixed at create.
		if xerr := checkReuseLabels(reuse.sb, labels); xerr != nil {
			m.mu.Unlock()
			return nil, xerr
		}
		// So is a sandbox with no credentials.
		if xerr := checkReuseCredentials(reuse.sb, req.NoCredentials); xerr != nil {
			m.mu.Unlock()
			return nil, xerr
		}
		// The model server is also fixed at create.
		if xerr := checkReuseModel(reuse.sb, req.Model); xerr != nil {
			m.mu.Unlock()
			return nil, xerr
		}
		// The package caches are also fixed at create.
		if xerr := checkReuseCaches(reuse.sb, caches, cacheScope); xerr != nil {
			m.mu.Unlock()
			return nil, xerr
		}
		id, name := reuse.sb.ID, reuse.sb.Name
		m.mu.Unlock()
		add := reuseAdds{ports: ports, rules: rules, def: def, ask: req.Ask, start: req.Start}
		m.noteTerminal(ctx, reuse)
		reused := true
		return m.startOp(&Operation{Kind: OpCreate, Target: id, Reused: &reused}, name, m.withGuestReady(reuse, func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
			return m.runReuse(keepWithoutAgent(from, ctx), reuse, add, opID)
		}))
	}
	if sensitive != nil {
		m.mu.Unlock()
		return nil, sensitive
	}
	if model != nil && !model.checked {
		// A sandbox for the workspace existed, and somebody removed it
		// after checkNewModel.
		m.mu.Unlock()
		return nil, newError(CodeConflict, "Try again.", "the sandbox for the workspace was removed during the create")
	}
	if missing != nil {
		m.mu.Unlock()
		return nil, missing
	}
	if dockerDirErr != nil {
		m.mu.Unlock()
		return nil, dockerDirErr
	}
	name := req.Name
	if broken != nil {
		name = broken.sb.Name
	}
	if name == "" {
		if name, xerr = m.allocNameLocked(defaultName(ag.Name, ws.Path)); xerr != nil {
			m.mu.Unlock()
			return nil, xerr
		}
	}
	var id string
	switch {
	case mv != nil:
		id = mv.id
	case broken != nil:
		id = broken.sb.ID
	default:
		id = m.allocIDLocked()
	}
	sb := &Sandbox{
		ID:        id,
		Name:      name,
		Agent:     ag.Name,
		Workspace: ws.Path,
		Mode:      mode,
		Backend:   beName,
		Template:  TemplateRef{Ref: tplRef},
		State:     StateCreating,
		Repair:    RepairCreate,
		Resources: res,
		Mounts:    mounts,
		Shadows:   shadows.paths,
		CreatedAt: time.Now().UTC(),
		Limited:   limited,
		Warnings:  warnings,
		Env:       env,
		AgentArgs: args,
		GitDirs:   gitDirs,
		Docker:    &docker,
		SSHAgent:  sshCfg,
		Display:   disp,
		Labels:    labels,
		Accounts:  accounts,
		NoMCP:     req.NoMCP,
		StartDir:  startDir,

		NoCredentials: req.NoCredentials,
		BaseMounts:    len(mounts) - len(extra),
		RestartPolicy: normalPolicy(req.RestartPolicy),
		IdleTimeout:   req.IdleTimeout,
		AutoRemove:    req.AutoRemove,
		AgentConfig:   copyBool(req.AgentConfig),
		NoPersonal:    req.NoPersonal,
		Setup:         req.setup,

		// The store made the definition for this request, so nobody else
		// changes it.
		Definition: def,
		Ask:        ask,
	}
	if model != nil {
		sb.Model = model.cfg.clone()
		sb.Warnings = append(sb.Warnings, model.warnings...)
	}
	if modelNote != "" {
		sb.Warnings = append(sb.Warnings, modelNote)
	}
	sb.ShadowFiles = shadows.files
	if mv != nil {
		// The bundle of an import is gone after a stop of the daemon.
		sb.Repair = RepairRemove
	}
	mv.moveShadowDirs(sb)
	if mv == nil {
		// The disk is new, so it has no conversations.
		sb.History = &HistoryState{Complete: true}
	}
	setHelperFields(sb, req.helper)
	sb.Caches = m.newPackageCaches(sb, caches, cacheScope, ws)
	if cacheScope == CacheScopeAll {
		sb.Warnings = append(sb.Warnings, "The package caches of the sandbox are shared between all projects. Code in one sandbox can change a package that a sandbox of another project uses.")
	}
	if req.Builder != nil {
		sb.Builder = m.newBuilderInfoLocked(req.Builder, tplRef, beName)
		if sb.Builder.Cache != "" && req.Resources.DiskBytes == 0 {
			// The cache does not take the space of the builds.
			sb.Resources.DiskBytes += s.BuildCacheMaxBytes()
		}
	}
	if sshCfg != nil && !sshCfg.Confirms() {
		sb.Warnings = append(sb.Warnings, "SSH agent forwarding asks for no approval: the guest can sign with the selected keys at any time.")
	}
	if mode == ModeDirect || mode == ModeClone || mode == ModeReview {
		sb.Workdir = guestPath(ws.Path)
	}
	if mode == ModeClone {
		sb.Clone = &CloneState{
			Source: ws.Path, Remote: cloneRemote(name), Path: guestPath(ws.Path),
			Include: slices.Clone(req.Include), IncludeUncommitted: req.IncludeUncommitted,
			NoOrigin: !s.CloneOrigin(),
		}
		if req.CloneOrigin != nil {
			sb.Clone.NoOrigin = !*req.CloneOrigin
		}
	}
	if wt != nil {
		sb.Worktree = m.newWorktreeStateLocked(wt.Worktree, ws)
		if broken != nil && !wt.New && broken.sb.CopiedFiles != nil {
			// The create that did not end made the worktree, with the files.
			sb.CopiedFiles = broken.sb.CopiedFiles
		} else {
			sb.CopiedFiles = wt.copied
			addWarnings(sb, wt.warnings)
		}
	}
	if mode == ModeReview {
		sb.Review = &review.State{}
	}
	if broken != nil {
		m.mu.Unlock()
		// The operation makes the sandbox, as for a new one.
		add := reuseAdds{ports: ports, rules: rules, def: def, ask: req.Ask, start: req.Start}
		m.noteTerminal(ctx, broken)
		reused := false
		return m.startOp(&Operation{Kind: OpCreate, Target: id, Reused: &reused}, name, m.withGuestReady(broken, func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
			return m.runRepair(keepWithoutAgent(from, ctx), broken, sb, plan, add, opID)
		}))
	}
	e := newEntry(sb, agentState{})
	if sb.Builder != nil {
		m.armLeaseLocked(e)
	}
	if mode == ModeReview {
		e.review = &review.State{}
	}
	// The create holds the operation lock from the start, so that another
	// create for the same workspace waits for it and never sees the
	// creating state. Nobody else has the new entry, so this does not wait.
	e.lock <- struct{}{}
	m.byID[id] = e
	m.byName[name] = e
	m.accounts.Set(name, accounts)
	m.mu.Unlock()
	if mv != nil {
		// The operation of the import or of the fork runs the create.
		mv.e, mv.plan = e, plan
		return nil, nil
	}

	m.noteTerminal(ctx, e)
	// drop removes the entry of a create that does not run.
	drop := func() {
		m.mu.Lock()
		e.gone = true
		m.stopLeaseLocked(e)
		delete(m.byID, id)
		delete(m.byName, name)
		m.accounts.Set(name, nil)
		m.mu.Unlock()
		// A client can publish a port of the new entry before e.gone is
		// set. That publish holds portsMu.
		e.portsMu.Lock()
		m.portReg.ReleaseAll(id)
		e.portsMu.Unlock()
		unlockEntry(e)
	}
	if xerr := m.reserveCreatePorts(ctx, e, ports, req.Start); xerr != nil {
		drop()
		return nil, xerr
	}
	undoRules, xerr := m.addCreateRules(name, rules)
	if xerr != nil {
		drop()
		return nil, xerr
	}
	reused := false
	op, err := m.startOp(&Operation{Kind: OpCreate, Target: id, Reused: &reused}, name, m.withGuestReady(e, func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
		return m.runCreate(keepWithoutAgent(from, ctx), e, plan, opID)
	}))
	if err != nil {
		undoRules()
		drop()
		return nil, err
	}
	return op, nil
}

// createTemplate returns the template of a new sandbox of the agent ag with
// the agent file def, or nil. s are the settings, with the base image of the
// request. ref is the template that the user gave, or "". wantBase is the
// short name of a base template that ref gave. The reference of the result is
// normalised. It is empty until the vendor answers when the result has a
// version (resolveVersion).
//
// Each way to a template uses it: a create, the template under mixin kits
// (kit_base.go) and the template on the personal setup (personal.go).
func (m *manager) createTemplate(ag agents.Agent, def *agentdef.Definition, s config.Settings, ref string, disp display.Size) (c templateChoice, wantBase string, xerr *Error) {
	if b, ok := officialtemplates.LookupBase(ref); ok {
		ref, wantBase = "", b.Name
	}
	c.ref = ref
	if ref == "" {
		if c, xerr = m.defaultTemplate(ag, def, s, wantBase, disp); xerr != nil {
			return templateChoice{}, "", xerr
		}
	}
	if c.version != nil {
		return c, wantBase, nil
	}
	r, err := templates.NormaliseRef(c.ref)
	if err != nil {
		return templateChoice{}, "", errInvalid("Use an image reference, oci-layout:/path[:tag] or docker-archive:/path.tar.",
			"bad template reference %q: %s", cleanText(c.ref, 256), cleanText(err.Error(), maxErrText))
	}
	c.ref = r
	return c, wantBase, nil
}

// adapterWith returns the adapter ag with the labels of a template. def is the
// agent file of the agent, or nil.
func adapterWith(ag agents.Agent, def *agentdef.Definition, labels map[string]string) agents.Agent {
	if def != nil {
		return def.Adapter(labels)
	}
	return ag.WithLabels(labels)
}

// checkNameLocked checks the name that a create request gives. It returns
// the sandbox with the name when the request can use it, or nil when no
// sandbox has the name. The caller holds m.mu.
func (m *manager) checkNameLocked(name, agent string, mode Mode, ws workspace.Info) (*entry, *Error) {
	e := m.byName[name]
	if e == nil {
		return nil, nil
	}
	switch {
	case e.gone || e.sb.State == StateRemoving:
		return nil, newError(CodeConflict, "Wait for the removal, then try again.", "sandbox %s is being removed", name)
	case e.sb.Repair == RepairStateFile:
		return nil, checkRepair(e.sb)
	case e.sb.Agent != agent || !sameKey(e.sb, mode, ws):
		return nil, newError(CodeConflict, "Use another name, or remove the sandbox: sandpit rm "+name,
			"the name %s is taken by a sandbox with %s", name, keyDifference(e.sb, agent, mode, ws))
	case e.sb.Helper != nil:
		return nil, newError(CodeConflict, "Use another name.", "the name %s is taken by an MCP helper sandbox", name)
	case e.sb.Builder != nil:
		return nil, newError(CodeConflict, "Use another name.", "the name %s is taken by a builder sandbox", name)
	}
	return e, nil
}

// keyDifference tells how the sandbox sb differs from a create request, for
// example "another mode (clone, not direct) and another workspace". It does not
// give the workspace: a client with a scope can have no access to it.
func keyDifference(sb *Sandbox, agent string, mode Mode, ws workspace.Info) string {
	var parts []string
	if sb.Agent != agent {
		parts = append(parts, fmt.Sprintf("another agent (%s, not %s)", sb.Agent, agent))
	}
	if sb.Mode != mode {
		parts = append(parts, fmt.Sprintf("another mode (%s, not %s)", sb.Mode, mode))
	}
	if hasWorkspace(mode) && hasWorkspace(sb.Mode) && !sameWorkspace(sb, ws.Path, ws.RealPath) {
		parts = append(parts, "another workspace")
	}
	return cloneinfo.List(parts)
}

// runCreate is the create operation of a new sandbox. The caller took the
// operation lock of e.
func (m *manager) runCreate(ctx context.Context, e *entry, p *createPlan, opID string) (*Sandbox, *templates.Template, error) {
	defer unlockEntry(e)
	snap, _ := m.snapshot(e)
	id, name := snap.ID, snap.Name
	failed := false
	if p.kits != nil {
		// No sandbox uses the composed image of a kit create that failed.
		// This defer runs after the release of the lease on the image.
		defer func() {
			if failed {
				m.goBackground(m.pruneTemplates)
			}
		}()
	}
	fail := func(err error) (*Sandbox, *templates.Template, error) {
		failed = true
		if opCancelled(ctx) {
			err = cancelledError()
		}
		m.rollback(e, p.drv, err)
		return nil, nil, err
	}
	if err := m.save(e); err != nil {
		return fail(newError(CodeInternal, "", "cannot write the state of sandbox %s: %s", name, cleanText(err.Error(), maxErrText)))
	}
	m.publishState(id, name, string(StateCreating), "")
	m.checkHostDisk()
	if p.move == nil {
		// reserveCreatePorts sent no events. The import of a moved sandbox
		// publishes each port itself.
		for _, pm := range snap.Ports {
			m.publishPort(name, pm, string(portfwd.StateStopped), "")
		}
	}
	progress := m.progress(opID, name)

	if p.mode == ModeClone {
		// Before the template pull, so that a remote with another URL
		// fails the create at once. The rollback removes the remote.
		progress("adding the Git remote " + cloneRemote(name))
		w, xerr := m.addCloneRemote(ctx, snap)
		if xerr != nil {
			return fail(xerr)
		}
		if w != "" {
			m.mu.Lock()
			e.sb.Warnings = append(e.sb.Warnings, w)
			m.mu.Unlock()
		}
	}
	var (
		tpl     *templates.Template
		release func()
		cp      *composed
	)
	var warnings []string
	if p.build == nil {
		// The personal setup is under the files of the agent.
		pr, notes, ok, err := m.personalTemplate(ctx, e, p.personal, progress)
		if err != nil {
			return fail(err)
		}
		warnings = append(warnings, notes...)
		if ok {
			c, _, xerr := m.createTemplate(pr.agent, pr.def, pr.settings, pr.template, snap.Display)
			if xerr != nil {
				return fail(xerr)
			}
			p.tplRef, p.version = c.ref, c.version
		}
	}
	var err error
	if p.version != nil {
		var warning string
		if p.tplRef, warning, err = m.resolveVersion(ctx, e, p.version, progress); err != nil {
			return fail(err)
		}
		if warning != "" {
			warnings = append(warnings, warning)
		}
		if p.build != nil {
			// The agent file adds its install lines to this version.
			if p.tplRef, err = p.build.setBase(p.tplRef); err != nil {
				return fail(err)
			}
		}
	}
	if p.kits != nil {
		// The composed image of the kits is the template.
		if cp, err = m.composeKits(ctx, e, p.kits, false, nil, progress); err != nil {
			return fail(err)
		}
		tpl, release = cp.tpl, cp.release
		p.tplRef = composedRef(cp)
		if err := m.useKitBase(e, p, cp); err != nil {
			release()
			return fail(err)
		}
		snap, _ = m.snapshot(e)
		if cp.base != nil {
			warnings = append(warnings, cp.base.warnings...)
		}
	} else if p.build != nil {
		// The first use of an agent with install lines makes its template.
		var notes []string
		if tpl, p.tplRef, notes, release, err = m.buildPersonal(ctx, e, p.personal, p.build, p.tplRef, p.pull, progress); err != nil {
			return fail(err)
		}
		warnings = append(warnings, notes...)
	} else {
		ref, fork := p.tplRef, p.move != nil && p.move.fork != nil
		if fork {
			// The reference can name a newer template now, and the disk of
			// a fork fits only the template of its source.
			ref = p.move.digest
		}
		var got pulled
		if got, release, err = m.resolveTemplate(ctx, e, ref, p.pull, progress); err != nil {
			return fail(err)
		}
		tpl = got.tpl
		if !fork {
			p.tplRef = got.ref
		}
		if got.warning != "" && !got.stored {
			warnings = append(warnings, got.warning)
		}
	}
	// The lease keeps the template until the sandbox records its digest:
	// from then on, digestInUse reports it.
	defer release()
	if p.move != nil && p.move.digest != "" && tpl.Digest != p.move.digest {
		// The reference of the template of a moved sandbox moved to
		// another template during the import (move_import.go).
		return fail(newError(CodeConflict, "Import the sandbox again.", "the template of sandbox %s changed during the import", name))
	}
	ag := p.agent
	if p.kits == nil && !p.move.hasKits() {
		// The agent labels of a kit image do not apply: they could add
		// network rules and credential services that no kit approval
		// covers. ensureServices has the same rule.
		ag = adapterWith(ag, p.def, tpl.Config.Labels)
	} else if cp != nil && cp.base != nil {
		// The labels of the template of the agent apply, and never those
		// of a mixin kit.
		ag = adapterWith(ag, p.def, cp.base.Template.Config.Labels)
	}
	ag = snap.Model.apply(ag)
	services, skipped := availableServices(ag.Services)
	if p.helper != nil {
		// A helper binds only the services of the secrets of its server.
		services, skipped = helperServices(&p.helper.info), nil
	}
	if snap.NoCredentials {
		services, skipped = nil, nil
	}
	creds, err := credentials.NewSandbox(name, services)
	if err != nil {
		return fail(newError(CodeInternal, "", "cannot make the credential placeholders: %s", cleanText(err.Error(), maxErrText)))
	}
	creds.SetKeyOnly(ag.KeyOnly)
	// The custom secrets of the global scope. A client can also define
	// custom secrets of the sandbox scope while the create runs. The start
	// adds the bindings of later definitions.
	if m.custom != nil && !snap.NoCredentials {
		creds.EnsureCustom(m.customFor(snap.Helper))
	}
	if p.helper != nil {
		warnings = append(warnings, m.helperWarnings(&p.helper.info)...)
	}
	for _, s := range skipped {
		warnings = append(warnings, fmt.Sprintf("The template asks for the credential service %q, which this Sandpit version does not support.", s))
	}
	if w := copilotSecretWarning(m.sec, name, services); w != "" {
		warnings = append(warnings, w)
	}
	warnings = append(warnings, keyOnlyWarnings(m.sec, name, ag)...)
	if p.mode == ModeDirect || p.mode == ModeReview {
		progress("checking the workspace")
		var rel []string
		gws := guestPath(p.ws.Path)
		for _, s := range p.shadows {
			rel = append(rel, strings.TrimPrefix(s, gws+"/"))
		}
		for _, w := range checkWorkspace(ctx, p.mode, p.ws.Path, rel) {
			msg := cleanText(w.Message, maxErrText)
			warnings = append(warnings, msg)
			m.alert(name, w.Kind, msg, map[string]string{"sandbox": name, "workspace": p.ws.Path})
		}
	}
	rules := ag.Rules
	if p.helper != nil {
		rules = helperRules(rules, p.helper.allow)
	}
	if err := m.setTemplateRules(name, rules, snap.Model); err != nil {
		warnings = append(warnings, "The network rules of the template are not valid, so the sandbox has no template rules: "+cleanText(err.Error(), maxErrText))
		rules = nil
		if snap.Model != nil {
			if err := m.setTemplateRules(name, nil, snap.Model); err != nil {
				return fail(newError(CodeInternal, "", "cannot set the network rules of the model server: %s", cleanText(err.Error(), maxErrText)))
			}
		}
	}
	if xerr := m.checkModelPolicy(ctx, name, snap.Model); xerr != nil {
		return fail(xerr)
	}
	if cp != nil {
		if err := m.createKits(ctx, e, snap, p.kits, cp); err != nil {
			return fail(err)
		}
	}
	if p.move != nil && p.move.fork != nil {
		// The copy of the disk, before the digest: after a stop of the
		// daemon in between, the sandbox has no digest, so it has the error
		// state, and never an empty disk (finishCreate).
		progress("placing the disk")
		if err := p.move.fork.place(ctx); err != nil {
			return fail(newError(CodeInternal, "", "cannot place the disk of sandbox %s: %s", name, cleanText(err.Error(), maxErrText)))
		}
		m.step("fork-placed")
	}
	m.mu.Lock()
	e.sb.Template = TemplateRef{Ref: p.tplRef, Digest: tpl.Digest, Base: baseOf(tpl)}
	if cp != nil && cp.base != nil {
		e.sb.Template.Base = baseOf(cp.base.Template)
	}
	if p.mode == ModeMountless {
		e.sb.Workdir = templateWorkdir(tpl)
		if p.move != nil && p.move.workdir != "" {
			// The clone of a moved sandbox in clone mode.
			e.sb.Workdir = p.move.workdir
		}
		if p.workdir != "" {
			// A relative folder starts at the working folder, which comes
			// from the template.
			e.sb.StartDir = joinStartDir(e.sb.Workdir, p.workdir)
		}
	}
	e.sb.Creds = creds
	e.sb.Warnings = append(e.sb.Warnings, warnings...)
	e.ag = agentState{Command: slices.Clone(ag.Command), Env: maps.Clone(ag.Env), Rules: slices.Clone(rules), Services: services}
	m.mu.Unlock()
	release()
	if err := m.save(e); err != nil {
		return fail(newError(CodeInternal, "", "cannot write the state of sandbox %s: %s", name, cleanText(err.Error(), maxErrText)))
	}

	if p.move != nil && p.move.disk != "" {
		// The disk image of a moved sandbox. Prepare keeps it.
		if err := placeMovedDisk(p.drv, id, p.move.disk); err != nil {
			return fail(newError(CodeInternal, "", "cannot place the disk image of sandbox %s: %s", name, cleanText(err.Error(), maxErrText)))
		}
	}
	progress("preparing the sandbox disk")
	sb, ags := m.snapshot(e)
	if err := p.drv.Prepare(ctx, m.buildSpec(ctx, sb, ags, tpl)); err != nil {
		return fail(newError(CodeInternal, "", "cannot prepare the disk of sandbox %s: %s", name, cleanText(err.Error(), maxErrText)))
	}
	if p.start && opCancelled(ctx) {
		return fail(cancelledError())
	}
	if err := m.createDone(e); err != nil {
		return fail(err)
	}
	warning := ""
	if p.start {
		warning = m.checkpointAtStart(ctx, e, opID)
		if err := m.doStart(ctx, e, opID); err != nil {
			if p.move == nil && opCancelled(ctx) {
				return m.removeCancelled(e)
			}
			return m.answer(e), nil, err
		}
	}
	sb = m.answer(e)
	if warning != "" {
		addWarnings(sb, []string{warning})
	}
	if p.start && p.move != nil {
		// The import did not ask the model server.
		m.warnModel(ctx, sb)
	}
	return sb, nil, nil
}

// removeCancelled removes the new sandbox of a create that CancelOperation
// cancelled during the first start. The caller holds the operation lock of
// e. When the remove fails, the sandbox stays in the state error, and the
// result shows it.
func (m *manager) removeCancelled(e *entry) (*Sandbox, *templates.Template, error) {
	ctx, cancel := context.WithTimeout(m.ctx, time.Minute)
	defer cancel()
	if _, err := m.doRemove(ctx, e, true); err != nil {
		sb, _ := m.snapshot(e)
		m.log.Warn("cannot remove the sandbox of a cancelled create", "sandbox", sb.Name, "err", err)
		return sb, nil, err
	}
	return nil, nil, cancelledError()
}

// reuseAdds are the parts of a create request that also apply to a sandbox
// that exists.
type reuseAdds struct {
	ports []portfwd.Mapping
	rules []policy.Rule
	// def is the definition that the agent has now, or nil.
	def *agentdef.Definition
	// ask is Ask of the request.
	ask   *bool
	start bool
}

// runReuse is the create operation for a sandbox that exists. It changes the
// permission prompts, adds the network rules and publishes the ports that the
// sandbox does not have. A cancel stops the start, and the sandbox stays.
func (m *manager) runReuse(ctx context.Context, e *entry, add reuseAdds, opID string) (*Sandbox, *templates.Template, error) {
	if err := lockEntry(ctx, e); err != nil {
		return nil, nil, err
	}
	defer unlockEntry(e)
	if xerr := m.checkGone(e); xerr != nil {
		return nil, nil, xerr
	}
	if sb, _ := m.snapshot(e); sb.Repair != "" {
		return sb, nil, checkRepair(sb)
	}
	if xerr := m.reuseAsk(e, add.ask); xerr != nil {
		return nil, nil, xerr
	}
	sb, _ := m.snapshot(e)
	if _, xerr := m.addCreateRules(sb.Name, add.rules); xerr != nil {
		return sb, nil, xerr
	}
	if err := m.publishMissing(ctx, e, add.ports, add.start); err != nil {
		return m.answer(e), nil, err
	}
	warning := ""
	if add.start {
		warning = m.checkpointAtStart(ctx, e, opID)
		if err := m.doStart(ctx, e, opID); err != nil {
			if opCancelled(ctx) {
				m.update(e, func(s *Sandbox) {
					if s.State == StateError {
						s.State, s.Error, s.StartedAt, s.KeepRunning = StateStopped, "", time.Time{}, false
					}
				})
			}
			return m.answer(e), nil, err
		}
	}
	sb = m.answer(e)
	if warning != "" {
		addWarnings(sb, []string{warning})
	}
	if w := definitionWarning(sb, add.def); w != "" {
		sb.Warnings = append(sb.Warnings, w)
	}
	if add.start {
		m.warnModel(ctx, sb)
	}
	return sb, nil, nil
}

// checkGone returns a not-found error when the sandbox was removed.
func (m *manager) checkGone(e *entry) *Error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e.gone {
		return newError(CodeNotFound, "", "sandbox %s was removed", e.sb.Name)
	}
	return nil
}

// rollback removes a sandbox whose create failed. The caller holds the
// operation lock of e.
//
// While the create ran, the sandbox was visible, so a client could add
// sandbox rules and sandbox secrets for its name. They go first, while the
// entry still holds the name, so that a new sandbox with the same name
// never gets them. The entry is gone from that point, so that no new rule
// or secret can find the sandbox.
func (m *manager) rollback(e *entry, drv backend.Driver, cause error) {
	m.mu.Lock()
	if e.gone {
		m.mu.Unlock()
		return
	}
	e.gone = true
	id, name := e.sb.ID, e.sb.Name
	snap := cloneSandbox(e.sb)
	m.mu.Unlock()
	// A client could publish ports while the create ran. The entry is
	// gone, so no publish can add a host address now. A publish that
	// runs holds the port lock of the entry, so releasePorts waits for
	// it, and the folders go after it.
	m.releasePorts(e, id, name)
	m.kitRemoved(e)
	if snap.Clone != nil {
		// A remote with another URL stays: the user made it.
		if w, _ := m.removeCloneRemote(snap); w != "" {
			m.log.Info("the Git remote of a sandbox whose create failed stays", "sandbox", name, "reason", w)
		}
	}
	if m.pol != nil {
		if err := m.pol.RemoveScope(name); err != nil {
			m.log.Warn("cannot remove the policy rules of a sandbox whose create failed", "sandbox", name, "err", err)
		}
		if err := m.pol.ForgetSandbox(name); err != nil {
			m.log.Warn("cannot remove the policy rules of a sandbox whose create failed", "sandbox", name, "err", err)
		}
	}
	_ = m.setTemplateRules(name, nil, nil)
	// As in doRemove, the OAuth placeholders go before the secrets: a
	// client can start a host login for a sandbox that is being created,
	// and Forget cancels it, so that a new sandbox with the same name
	// never gets its record.
	m.forgetOAuth(name)
	if err := m.removeSecrets(name); err != nil {
		m.log.Warn("cannot remove the secrets of a sandbox whose create failed", "sandbox", name, "err", err)
	}
	m.mu.Lock()
	if m.byID[id] == e {
		delete(m.byID, id)
	}
	if m.byName[name] == e {
		delete(m.byName, name)
		m.accounts.Set(name, nil)
	}
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(m.ctx), time.Minute)
	defer cancel()
	if drv != nil {
		if err := drv.Remove(ctx, id); err != nil {
			m.log.Warn("cannot remove the disk of a sandbox whose create failed", "sandbox", name, "err", err)
		}
	}
	// The data folder goes last: it tells the next daemon what to remove.
	_ = os.RemoveAll(m.paths.SandboxRuntimeDir(id))
	_ = os.RemoveAll(m.paths.SandboxDataDir(id))
	_ = m.logBook(e).remove()
	m.gw.Forget(id)
	msg := ""
	if cause != nil {
		msg = asError(cause, CodeInternal).Message
	}
	m.publishState(id, name, stateRemoved, msg)
}

// errPullRemoved is the cause of a template pull that a forced remove
// stopped.
var errPullRemoved = errors.New("the sandbox is being removed")

// pulled is the result of a pull.
type pulled struct {
	tpl *templates.Template
	// ref is the reference of the template. It is not the one of the
	// request when the registry does not have the base image (baseFallback).
	ref string
	// warning tells the user why the pull made another template than the
	// one of the request. Empty means that there is nothing to tell.
	warning string
	// stored is true when the store had that other template already. A new
	// sandbox then does not repeat the warning.
	stored bool
}

// resolveTemplate finds a template in the store, or pulls it for the
// sandbox e. It holds the template (templates.Store.Acquire) until release
// runs, so that no removal deletes it before the sandbox records its digest.
// pull tells when it pulls.
func (m *manager) resolveTemplate(ctx context.Context, e *entry, ref string, pull PullPolicy, progress func(string)) (got pulled, release func(), err error) {
	if m.tpl == nil {
		return pulled{}, nil, newError(CodeUnavailable, "", "the template store is not available")
	}
	name, _, official := officialtemplates.ParseRef(ref)
	var unsigned *Error
	if pull != PullAlways || official || madeHere(ref) {
		if t, release, err := m.tpl.Acquire(ctx, ref); err == nil {
			if unsigned = m.checkSigned(ref, t, "sandpit template pull"); unsigned == nil {
				return pulled{tpl: t, ref: ref}, release, nil
			}
			release()
			if _, _, ok := m.officialTemplate(ref); !ok {
				return pulled{}, nil, unsigned
			}
			// The registry can have a signature of the base image, or a
			// newer base image with one.
		}
	}
	if pull == PullNever {
		if unsigned != nil {
			return pulled{}, nil, unsigned
		}
		get := "sandpit template pull " + ref
		if official {
			get = "sandpit template build --official " + name
		}
		return pulled{}, nil, newError(CodeNotFound, "Get it first: "+get+". Or make the sandbox with no pull policy.",
			"the template %s is not on this host, and the pull policy is never", cleanText(ref, 256))
	}
	progress(fetchText(ref))
	if got, err = m.pull(ctx, e, ref, unsigned != nil || pull == PullAlways && !official, progress); err != nil {
		if unsigned != nil && ctx.Err() == nil {
			return pulled{}, nil, unsigned
		}
		return pulled{}, nil, err
	}
	// A removal can delete the template between the pull and Acquire.
	got.tpl, release, err = m.tpl.Acquire(ctx, got.tpl.Digest)
	if err != nil {
		return pulled{}, nil, newError(CodeConflict, "Make the sandbox again.", "the template %s was removed while the sandbox was being made", cleanText(got.ref, 256))
	}
	return got, release, nil
}

// checkPullPolicy checks the pull policy of a create request.
func checkPullPolicy(p PullPolicy, hasKits bool) *Error {
	switch p {
	case "":
		return nil
	case PullMissing, PullAlways, PullNever:
	default:
		return errInvalid("Use always, missing or never.", "unknown pull policy %q", cleanText(string(p), 64))
	}
	if hasKits {
		return errInvalid("Leave the pull policy out. The image of a sandbox with kits comes from its workload kit.",
			"a sandbox with kits has no pull policy")
	}
	return nil
}

// pull pulls a template, or makes it when ref is the name of an official
// agent template (makeOfficial). With refresh, it looks for a new base
// image of an official template; a pull always asks the registry. It stops
// after pullTimeout, because a registry can accept a connection and then
// send nothing. When e is not nil, a forced remove of e stops the pull,
// because the operation that pulls holds the operation lock of e.
//
// The base image is the one that this Sandpit version pins, or with refresh
// the one that its tag names. When the registry does not have it, pull can
// use the full base template (baseFallback).
//
// The pull makes the artefact that the backend of e starts a sandbox from
// (pullOptions).
func (m *manager) pull(ctx context.Context, e *entry, ref string, refresh bool, progress func(string)) (pulled, error) {
	if xerr := refuseAgentPull(ref); xerr != nil {
		return pulled{}, xerr
	}
	base := ref
	var tp *officialtemplates.Template
	if _, _, ok := officialtemplates.ParseRef(ref); ok {
		o, b, ok := m.officialTemplate(ref)
		if !ok {
			return pulled{}, officialStale(ref)
		}
		tp, base = &o, b
	}
	cctx, done, ok := m.stopOnRemove(ctx, e)
	if !ok {
		return pulled{}, newError(CodeUnavailable, "", "the pull of the template %s did not start: %v", ref, errPullRemoved)
	}
	defer done()
	pctx, cancel := context.WithTimeout(cctx, m.pullTimeout)
	defer cancel()
	get := func(ref, base string) (*templates.Template, error) {
		opts := m.pullOptions(ctx, e)
		opts.Bytes = m.downloadBytes(ctx)
		if tp != nil {
			return m.makeOfficial(pctx, *tp, ref, base, refresh, opts, progress)
		}
		if !refresh {
			opts.Digest = basePin(ref)
		}
		return m.tpl.PullWith(pctx, ref, opts, progress)
	}
	t, err := get(ref, base)
	warning := ""
	if err != nil && pctx.Err() == nil {
		if f, ok := m.baseFallback(tp, base, refresh, err); ok {
			m.log.Warn(f.warn)
			progress(f.warn)
			if f.stored != nil {
				return pulled{tpl: f.stored, ref: f.ref, warning: f.warn, stored: true}, nil
			}
			ref, base, warning = f.ref, f.base, f.warn
			t, err = get(ref, base)
		}
	}
	if err == nil {
		return pulled{tpl: t, ref: ref, warning: warning}, nil
	}
	switch {
	case ctx.Err() != nil:
	case errors.Is(context.Cause(cctx), errPullRemoved):
		return pulled{}, newError(CodeUnavailable, "", "the pull of the template %s stopped: %v", ref, errPullRemoved)
	case errors.Is(pctx.Err(), context.DeadlineExceeded):
		return pulled{}, newError(CodeUnavailable, "Check the network and the registry, then try again: sandpit template pull "+ref,
			"the pull of the template %s did not finish in %s", ref, m.pullTimeout)
	}
	if tp != nil {
		return pulled{}, asError(officialError(*tp, base, err), CodeUnavailable)
	}
	xerr := pullError(ref, err)
	if xerr.Code == CodeNotFound && !refresh && basePin(ref) != "" && upstreamHint(err) == "" {
		xerr.Hint = goneHint(ref)
	}
	return pulled{}, xerr
}

// pullError maps an error of a template pull.
func pullError(ref string, err error) *Error {
	var xerr *Error
	if errors.As(err, &xerr) && (xerr.Code == CodeNotImplemented || xerr.Code == CodeForbidden) {
		// The error of a host with no backend (NoBackendError), or of the
		// signature rules (errUnsigned).
		return xerr
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return asError(err, CodeUnavailable)
	}
	if isDiskFullText(err) {
		return newError(CodeUnavailable, diskspace.Hint, "cannot pull the template %s: %s: %s", ref, diskspace.Message, cleanText(err.Error(), maxErrText))
	}
	msg := fmt.Sprintf("cannot pull the template %s: %s", ref, cleanText(err.Error(), maxErrText))
	hint := "Check the reference and the network, then try: sandpit template pull " + ref
	official := officialPullHint(ref)
	if up := upstreamHint(err); up != "" {
		hint = up
		if official == "" {
			official = up
		}
	}
	var te *transport.Error
	switch {
	case errors.As(err, &te) && te.StatusCode == 404, errors.Is(err, fs.ErrNotExist):
		if official == "" {
			official = "Check the reference: sandpit template pull " + ref
		}
		return &Error{Code: CodeNotFound, Message: msg, Hint: official}
	case errors.As(err, &te) && (te.StatusCode == 401 || te.StatusCode == 403):
		// A registry gives this answer for a private repository, and
		// Docker Hub also gives it for a repository that does not exist.
		msg = fmt.Sprintf("cannot pull the template %s: the repository does not exist, or it needs a login: %s", ref, cleanText(err.Error(), maxErrText))
		if official == "" {
			official = "Check the name. For a private repository, log in to the registry on the daemon host (docker login), then try again."
		}
		return &Error{Code: CodeForbidden, Message: msg, Hint: official}
	}
	return &Error{Code: CodeUnavailable, Message: msg, Hint: hint}
}

// upstreamHint returns the hint for a pull that mirror.upstreams sent to
// another registry, or "" for another error. The name of the image does not
// tell which registry the daemon asked.
func upstreamHint(err error) string {
	var ue *templates.UpstreamError
	if !errors.As(err, &ue) {
		return ""
	}
	target := cleanText(ue.Target, 256)
	todo := "Check that this computer can connect to " + target + ", or change the setting"
	var te *transport.Error
	if errors.As(err, &te) {
		switch te.StatusCode {
		case http.StatusNotFound:
			todo = "Put the image into " + target + ", or change the setting"
		case http.StatusUnauthorized, http.StatusForbidden:
			todo = "Check that " + target + " has the image, and log in on the daemon host: docker login " + target
		}
	}
	return fmt.Sprintf("The daemon asked %s in place of %s, because of the setting mirror.upstreams.%[2]s. %[3]s.", target, cleanText(ue.Registry, 256), todo)
}

// officialPullHint returns the hint for a reference with only the name of an
// agent or of an official agent template, for example claude-code. Such a
// name is a repository of Docker Hub, and no registry has the official
// templates. It returns "" for another reference.
func officialPullHint(ref string) string {
	name, ok := strings.CutPrefix(ref, "docker.io/library/")
	if !ok {
		return ""
	}
	name, _, _ = strings.Cut(name, ":")
	tp, ok := officialtemplates.Lookup(name)
	if !ok {
		if tp, ok = officialtemplates.ForAgent(name); !ok {
			return ""
		}
	}
	return fmt.Sprintf("The template of the agent %s is not in a registry. Build it with: sandpit template build --official %s", tp.Agent, tp.Name)
}

// stopOnRemove returns a context that a forced remove of e ends with the
// cause errPullRemoved, and a function that releases it. The caller runs a
// long step of an operation that holds the operation lock of e, for
// example a pull, so that a forced remove does not wait for that step.
// With e nil, the context ends only with ctx. ok is false when a forced
// remove of e waits already.
func (m *manager) stopOnRemove(ctx context.Context, e *entry) (_ context.Context, done func(), ok bool) {
	cctx, cancelCause := context.WithCancelCause(ctx)
	if e == nil {
		return cctx, func() { cancelCause(nil) }, true
	}
	m.mu.Lock()
	if e.removeWanted {
		m.mu.Unlock()
		cancelCause(nil)
		return nil, nil, false
	}
	e.cancelPull = cancelCause
	m.mu.Unlock()
	return cctx, func() {
		m.mu.Lock()
		e.cancelPull = nil
		m.mu.Unlock()
		cancelCause(nil)
	}, true
}

// usesBaseDisk tells if drv starts a sandbox from the base disk of the
// template (backend.DiskImager), and not from the unpacked root file
// system.
func usesBaseDisk(drv backend.Driver) bool {
	d, ok := drv.(backend.DiskImager)
	return ok && d.UsesBaseDisk()
}

// stacksRootfs tells if drv can start a sandbox from a root file system in
// several folders (backend.RootfsStacker).
func stacksRootfs(drv backend.Driver) bool {
	d, ok := drv.(backend.RootfsStacker)
	return ok && d.StacksRootfs()
}

// stacksDisks tells if drv can start a sandbox with this number of mounts
// from a base disk and a layers disk (backend.DiskStacker).
func stacksDisks(drv backend.Driver, mounts int) bool {
	d, ok := drv.(backend.DiskStacker)
	return ok && d.StacksDisks(mounts)
}

// diskBuilder returns drv as the builder of base disks, when drv starts a
// sandbox from a base disk and can make one.
func diskBuilder(drv backend.Driver) (templates.DiskBuilder, bool) {
	if !usesBaseDisk(drv) {
		return nil, false
	}
	b, ok := drv.(templates.DiskBuilder)
	return b, ok
}

// pullOptions returns the artefacts of a pull for the sandbox e. A backend
// that starts a sandbox from a base disk gets only the base disk: the
// driver makes it, and the host does not unpack the layers. The other
// backends get the unpacked root file system. With e nil (a template
// pull), the default backend decides.
func (m *manager) pullOptions(ctx context.Context, e *entry) templates.PullOptions {
	var name string
	mounts := 0
	if e != nil {
		m.mu.Lock()
		name, mounts = e.sb.Backend, len(e.sb.Mounts)
		m.mu.Unlock()
	} else {
		name = m.defaultBackend(ctx)
	}
	drv := m.drivers[name]
	if b, ok := diskBuilder(drv); ok {
		return templates.PullOptions{NoRootfs: true, Disk: b, OneDisk: !stacksDisks(drv, mounts)}
	}
	return templates.PullOptions{OneFolder: !stacksRootfs(drv)}
}

// templateArtefact returns tpl with the artefact that drv starts the
// sandbox e with this number of mounts from. A driver that uses a base disk
// gets the base disk, and the layers disk when the template has one:
// templates.Store.EnsureDisk makes them with the driver when the store has
// none. When the driver cannot give the sandbox a second disk
// (backend.DiskStacker), the base disk has all the layers
// (templates.Store.EnsureOneDisk).
//
// The other drivers get the unpacked root file system:
// templates.Store.EnsureRootfs unpacks it when the store has none, for
// example for a template that a microVM backend pulled. A driver that is
// no backend.RootfsStacker gets it in one folder
// (templates.Store.EnsureRootfsDir).
//
// A forced remove of e stops the work. The caller holds the operation lock
// of e.
func (m *manager) templateArtefact(ctx context.Context, e *entry, drv backend.Driver, tpl *templates.Template, mounts int, progress func(string)) (*templates.Template, error) {
	disk := usesBaseDisk(drv)
	stacks := stacksRootfs(drv)
	if disk {
		stacks = stacksDisks(drv, mounts)
	}
	if disk && tpl.BaseDisk != "" && (stacks || tpl.LayersDisk == "") || !disk && (tpl.RootfsDir != "" || stacks && len(tpl.Rootfs()) > 0) {
		return tpl, nil
	}
	var b templates.DiskBuilder
	what := "the root file system"
	if disk {
		what = "the base disk"
		var ok bool
		if b, ok = diskBuilder(drv); !ok {
			return nil, newError(CodeInternal, "", "the %s backend cannot make the base disk of the template %s", drv.Name(), tpl.ID)
		}
	}
	cctx, done, ok := m.stopOnRemove(ctx, e)
	if !ok {
		return nil, newError(CodeUnavailable, "", "%s of the template %s was not made: %v", what, tpl.ID, errPullRemoved)
	}
	defer done()
	var t *templates.Template
	var err error
	switch {
	case disk && stacks:
		t, err = m.tpl.EnsureDisk(cctx, tpl.Digest, b, progress)
	case disk:
		t, err = m.tpl.EnsureOneDisk(cctx, tpl.Digest, b, progress)
	case stacks:
		t, err = m.tpl.EnsureRootfs(cctx, tpl.Digest, progress)
	default:
		t, err = m.tpl.EnsureRootfsDir(cctx, tpl.Digest, progress)
	}
	switch {
	case err == nil:
		return t, nil
	case ctx.Err() != nil:
		return nil, asError(ctx.Err(), CodeUnavailable)
	case errors.Is(context.Cause(cctx), errPullRemoved):
		return nil, newError(CodeUnavailable, "", "%s of the template %s was not made: %v", what, tpl.ID, errPullRemoved)
	case errors.Is(err, templates.ErrNotFound):
		return nil, asError(err, CodeInternal)
	case isDiskFullText(err):
		return nil, diskFullError("to make "+what+" of the template "+tpl.ID, err)
	}
	return nil, newError(CodeInternal, "Run: sandpit doctor",
		"cannot make %s of the template %s: %s", what, tpl.ID, cleanText(err.Error(), maxErrText))
}

// setArtefact gives spec the artefact of tpl that drv starts a sandbox
// from. A driver that uses a base disk gets the base disk, and the layers
// disk when the template has one. The other drivers get the root file
// system: one folder when the template has one, else the folders of the
// layers, for a backend.RootfsStacker. templateArtefact made sure that tpl
// has it.
func setArtefact(spec *backend.Spec, drv backend.Driver, tpl *templates.Template) {
	switch {
	case usesBaseDisk(drv):
		spec.Image.BaseDisk, spec.Image.LayersDisk = tpl.BaseDisk, tpl.LayersDisk
	case tpl.RootfsDir == "" && stacksRootfs(drv):
		spec.Image.RootfsDirs = tpl.Rootfs()
	}
}

// templateWorkdir returns the workdir of a mountless sandbox: the WORKDIR
// of the template, or /home/agent/workspace.
func templateWorkdir(t *templates.Template) string {
	w := t.Config.Workdir
	if isAbsClean(w) && w != "/" {
		return w
	}
	return defaultAgentWorkdir
}

// availableServices returns the services that this version of Sandpit
// supports, and the other names.
func availableServices(names []string) (ok, skipped []string) {
	seen := map[string]bool{}
	for _, n := range names {
		if seen[n] {
			continue
		}
		seen[n] = true
		if s, found := credentials.LookupService(n); found && s.Available() {
			ok = append(ok, n)
		} else {
			skipped = append(skipped, cleanText(n, 64))
		}
	}
	return ok, skipped
}

// keyOnlyWarnings are the warnings for the secrets that the agent cannot
// use: an OAuth login of a service whose API key the agent needs (see
// agents.Agent.KeyOnly).
func keyOnlyWarnings(store secrets.Store, sandbox string, ag agents.Agent) []string {
	if store == nil {
		return nil
	}
	var out []string
	for _, n := range ag.KeyOnly {
		all, err := credentials.NewSandbox(sandbox, []string{n})
		if err != nil {
			continue
		}
		keys := &credentials.Sandbox{Name: all.Name, Bindings: slices.Clone(all.Bindings)}
		keys.SetKeyOnly([]string{n})
		if len(all.Services(store)) == 0 || len(keys.Services(store)) > 0 {
			continue
		}
		out = append(out, fmt.Sprintf("The %s secret is an OAuth login. The %s agent cannot use this login, so the sandbox does not get it. "+
			"Log in from the agent, or set an API key for this sandbox: sandpit secret set %s --sandbox %s", n, ag.Name, n, sandbox))
	}
	return out
}

// copilotSecretWarning is the warning for a sandbox with the copilot
// service when the copilot service has no secret and the github service
// has one. The copilot service never uses the github secret. When the
// sandbox also has the github service, Copilot CLI then reads GH_TOKEN,
// which has the placeholder of a classic token, and refuses it. The check
// reads the secrets of the sandbox scope and of the global scope, as the
// proxy does. It returns "" when no warning applies.
func copilotSecretWarning(store secrets.Store, sandbox string, services []string) string {
	if store == nil || !slices.Contains(services, "copilot") {
		return ""
	}
	probe, err := credentials.NewSandbox(sandbox, []string{"copilot", "github"})
	if err != nil {
		return ""
	}
	have := probe.Services(store)
	if slices.Contains(have, "copilot") || !slices.Contains(have, "github") {
		return ""
	}
	return `The copilot service has no secret. Copilot CLI does not use the github secret. Set a fine-grained token with the "Copilot Requests" permission: sandpit secret set copilot`
}

// availableAgents returns the names of the agents that this version of
// Sandpit supports.
func availableAgents() []string {
	var out []string
	for _, a := range agents.Builtin() {
		if a.Available() {
			out = append(out, a.Name)
		}
	}
	return out
}

// lookupBuiltinAgent finds a built-in adapter. A test replaces it to check
// the error for an adapter that is not available.
var lookupBuiltinAgent = agents.Lookup

// unknownAgentHint is the hint for an agent that is not in names. It starts
// with the names that the user probably means.
func unknownAgentHint(name string, names []string) string {
	hint := "Use one of the agents: " + cleanText(strings.Join(names, ", "), maxErrText) + "."
	if near := nearest.Matches(name, names); len(near) > 0 {
		hint = "Did you mean " + cleanText(strings.Join(near, " or "), maxErrText) + "? " + hint
	}
	return hint
}

func lookupAgent(name string) (agents.Agent, *Error) {
	hint := unknownAgentHint(name, availableAgents())
	if name == "" {
		return agents.Agent{}, errInvalid(hint, "no agent; name the agent of the sandbox")
	}
	ag, ok := lookupBuiltinAgent(name)
	if !ok {
		return agents.Agent{}, errInvalid(hint, "unknown agent %q", cleanText(name, 64))
	}
	if !ag.Available() {
		return agents.Agent{}, errUnavailable("The " + ag.Name + " agent")
	}
	return ag, nil
}

func resolveMode(req CreateRequest) (Mode, *Error) {
	const hint = "Use the mode direct, mountless, clone or review."
	switch req.Mode {
	case "":
		if req.Workspace != "" || req.Worktree != "" {
			if req.Workspace == "" {
				return "", errInvalid("Give the repository as the workspace.", "--worktree needs a workspace")
			}
			return ModeDirect, nil
		}
		return ModeMountless, nil
	case ModeDirect:
		if req.Workspace == "" {
			return "", errInvalid("Give a workspace folder, or use the mode mountless.", "a direct-mount sandbox needs a workspace")
		}
		return ModeDirect, nil
	case ModeMountless:
		if req.Workspace != "" {
			return "", errInvalid("Give no workspace, or use the mode direct.", "a mountless sandbox has no workspace")
		}
		return ModeMountless, nil
	case ModeClone:
		switch {
		case req.Workspace == "":
			return "", errInvalid("Give the top folder of a Git repository as the workspace.", "a sandbox in clone mode needs a workspace")
		case req.Worktree != "":
			return "", errInvalid("Make the worktree with git worktree add, and give it as the workspace. Or use the mode direct.",
				"a sandbox in clone mode cannot use --worktree")
		}
		return ModeClone, nil
	case ModeReview:
		if req.Workspace == "" {
			return "", errInvalid("Give a workspace folder. Review mode shows the changes of the sandbox to the files of that folder.",
				"a sandbox in review mode needs a workspace")
		}
		return ModeReview, nil
	}
	return "", errInvalid(hint, "unknown workspace mode %q", cleanText(string(req.Mode), 64))
}

// The names of the built-in backends.
const (
	backendGVisor  = "gvisor"
	backendLibkrun = "libkrun"
	backendVZ      = "vz"
	backendOpenVMM = "openvmm"
)

// autoBackends are the backends that the value auto selects from, in this
// order. The microVM backends come first, because each microVM has its own
// guest kernel.
var autoBackends = []string{backendLibkrun, backendVZ, backendOpenVMM, backendGVisor}

// microVMBackend returns the backend that the value microvm names on the
// operating system goos (runtime.GOOS): vz on macOS, openvmm on Windows,
// libkrun on the other systems.
func microVMBackend(goos string) string {
	switch goos {
	case "darwin":
		return backendVZ
	case "windows":
		return backendOpenVMM
	}
	return backendLibkrun
}

// backendName returns the backend of a create: the backend of the request
// (name), else the backend setting. It replaces the value auto with the
// backend that autoBackend selects, and the aliases microvm and krun with
// the name of a driver. Other names stay as they are.
func (m *manager) backendName(ctx context.Context, name string, s config.Settings) string {
	if name == "" {
		name = s.Backend
	}
	switch name {
	case "", "auto":
		return m.autoBackend(ctx)
	case "microvm":
		return microVMBackend(hostOS)
	case "krun":
		return backendLibkrun
	}
	return name
}

// autoBackend returns the backend that the value auto selects: the first
// backend of autoBackends that the daemon has and whose check passes. It
// uses the cached checks (checkDriver). When no backend passes, it
// returns gvisor when the daemon has it, else the first backend of
// autoBackends that the daemon has, else gvisor. The error of the create
// then tells why that backend does not work.
//
// With an organisation policy, auto selects only from the backends that
// the policy allows. When none of them passes, it returns the first of
// them that the daemon has, so that the create gives the reason of that
// backend.
func (m *manager) autoBackend(ctx context.Context) string {
	oc := m.orgConstraints()
	for _, name := range autoBackends {
		if drv := m.drivers[name]; drv != nil && oc.BackendAllowed(name) && m.checkDriver(ctx, drv).Available {
			return name
		}
	}
	if m.drivers[backendGVisor] != nil && oc.BackendAllowed(backendGVisor) {
		return backendGVisor
	}
	for _, name := range autoBackends {
		if m.drivers[name] != nil && oc.BackendAllowed(name) {
			return name
		}
	}
	if m.drivers[backendGVisor] != nil {
		return backendGVisor
	}
	for _, name := range autoBackends {
		if m.drivers[name] != nil {
			return name
		}
	}
	return backendGVisor
}

// defaultBackend returns the backend that a create with no backend gets
// now: the backend setting, with auto and the aliases replaced
// (backendName). The backend does not have to work on this host.
func (m *manager) defaultBackend(ctx context.Context) string {
	return m.backendName(ctx, "", m.settings())
}

// DefaultBackend returns the backend that a create with no backend gets
// now. The value auto of the backend setting selects the first backend of
// libkrun, vz, openvmm and gvisor that the daemon has and that works on
// this host. It uses the cached availability checks of the manager. The
// value microvm selects the microVM backend of the host: libkrun on Linux,
// vz on macOS, openvmm on Windows. When no backend works, DefaultBackend
// returns gvisor (or the microVM backend on a host with no gVisor
// backend), and a create gives the reason. ctx limits a check that is not
// in the cache.
func (m *Manager) DefaultBackend(ctx context.Context) string { return m.impl.defaultBackend(ctx) }

// resolveBackend finds the driver of a backend and checks that it works.
func (m *manager) resolveBackend(ctx context.Context, name string, s config.Settings) (string, backend.Driver, backend.Check, *Error) {
	name = m.backendName(ctx, name, s)
	drv := m.drivers[name]
	if drv == nil && len(m.drivers) == 0 && (name == backendGVisor || name == microVMBackend(hostOS)) {
		// This version has no backend for the system of the host, for
		// example FreeBSD.
		if xerr := NoBackendError(hostOS); xerr != nil {
			return "", nil, backend.Check{}, xerr
		}
	}
	if drv == nil {
		if xerr := backendOSError(name, hostOS); xerr != nil {
			return "", nil, backend.Check{}, xerr
		}
	}
	if drv == nil {
		names := make([]string, 0, len(m.drivers))
		for n := range m.drivers {
			names = append(names, n)
		}
		sort.Strings(names)
		hint := "This daemon has no backends. Run: sandpit doctor"
		if len(names) > 0 {
			hint = "Use one of the backends: " + strings.Join(names, ", ") + "."
		}
		return "", nil, backend.Check{}, errInvalid(hint, "unknown backend %q", cleanText(name, 64))
	}
	if xerr := m.checkOrgBackend(m.orgConstraints(), name); xerr != nil {
		return "", nil, backend.Check{}, xerr
	}
	chk := m.checkDriver(ctx, drv)
	if !chk.Available {
		if m.noDiskSpace() {
			// The test of the backend writes files too.
			return "", nil, chk, newError(CodeUnavailable, diskspace.Hint, "cannot use the %s backend: %s", name, diskspace.Message)
		}
		hint := cleanText(chk.Reason, maxErrText)
		if hint == "" {
			hint = "Run: sandpit doctor"
		}
		return "", nil, chk, newError(CodeUnavailable, hint, "the %s backend does not work on this host", name)
	}
	return name, drv, chk, nil
}

// hostMemory returns the memory of the host in bytes, or 0 when it is not
// known. Then no check compares a memory limit with it. Tests replace it.
var hostMemory = config.HostMemory

func resolveResources(r backend.Resources, s config.Settings) (backend.Resources, *Error) {
	if r.CPUs < 0 || r.MemoryBytes < 0 || r.DiskBytes < 0 {
		return r, errInvalid("Use 0 for the default value.", "resource limits must not be negative")
	}
	if n := goruntime.NumCPU(); r.CPUs > n {
		return r, errInvalid(fmt.Sprintf("Use at most %d CPUs.", n), "the sandbox cannot have %d CPUs; the host has %d", r.CPUs, n)
	}
	if r.MemoryBytes != 0 && r.MemoryBytes < minMemory {
		return r, errInvalid("Give at least 64 MiB.", "the memory limit %s is too small", termtext.Size(r.MemoryBytes))
	}
	if host := hostMemory(); host > 0 && r.MemoryBytes > host {
		return r, errInvalid(fmt.Sprintf("Use at most %s.", termtext.Size(host)), "the sandbox cannot have %s of memory; the host has %s", termtext.Size(r.MemoryBytes), termtext.Size(host))
	}
	if r.DiskBytes != 0 && r.DiskBytes < minDisk {
		return r, errInvalid("Give at least 64 MiB.", "the disk limit %s is too small", termtext.Size(r.DiskBytes))
	}
	def := config.Defaults().Resources
	if r.CPUs == 0 {
		r.CPUs = s.Resources.CPUs
		if r.CPUs <= 0 {
			r.CPUs = def.CPUs
		}
		r.CPUs = min(r.CPUs, goruntime.NumCPU())
	}
	if r.MemoryBytes == 0 {
		r.MemoryBytes = int64(s.Resources.Memory)
		if r.MemoryBytes <= 0 {
			r.MemoryBytes = int64(def.Memory)
		}
		if r.MemoryBytes < minMemory {
			return r, badDefault("resources.memory", "4GiB", "this sandbox", "--memory", r.MemoryBytes)
		}
	}
	if r.DiskBytes == 0 {
		r.DiskBytes = int64(s.Resources.Disk)
		if r.DiskBytes <= 0 {
			r.DiskBytes = int64(def.Disk)
		}
		if r.DiskBytes < minDisk {
			return r, badDefault("resources.disk", "64GiB", "this sandbox", "--disk", r.DiskBytes)
		}
	}
	return r, nil
}

// badDefault is the error for a default limit in the settings with which no
// sandbox can start, for example 8 in place of 8GiB. "sandpit settings set"
// refuses such a value, but a person can write it into the file. good is a
// good value, and flag sets the limit of what.
func badDefault(key, good, what, flag string, v int64) *Error {
	return errInvalid(fmt.Sprintf("Correct the setting, for example: sandpit settings set %s %s. Or give a limit to %s with %s.", key, good, what, flag),
		"the setting %s is %d bytes, which is too small for a sandbox", key, v)
}

// validEnvName tells if s is a portable environment variable name.
func validEnvName(s string) bool {
	if s == "" || len(s) > maxEnvName {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || i > 0 && c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

func checkEnv(env map[string]string) (map[string]string, *Error) {
	if len(env) == 0 {
		return nil, nil
	}
	if len(env) > maxEnv {
		return nil, errInvalid("", "too many environment variables: %d (the limit is %d)", len(env), maxEnv)
	}
	for k, v := range env {
		if !validEnvName(k) {
			return nil, errInvalid("A name has letters, digits and underscores, and does not start with a digit.",
				"bad environment variable name %q", cleanText(k, 64))
		}
		if strings.IndexByte(v, 0) >= 0 {
			return nil, errInvalid("", "the value of the environment variable %s has a NUL byte", k)
		}
		if len(v) > maxEnvValue {
			return nil, errInvalid("", "the value of the environment variable %s is too long", k)
		}
	}
	return maps.Clone(env), nil
}

func checkArgs(args []string) ([]string, *Error) {
	if len(args) > maxAgentArgs {
		return nil, errInvalid("", "too many agent arguments: %d (the limit is %d)", len(args), maxAgentArgs)
	}
	for i, a := range args {
		if strings.IndexByte(a, 0) >= 0 {
			return nil, errInvalid("", "agent argument %d has a NUL byte", i+1)
		}
		if len(a) > maxArgLen {
			return nil, errInvalid("", "agent argument %d is too long", i+1)
		}
	}
	return slices.Clone(args), nil
}

// Limits of the labels of a sandbox (see CheckLabels).
const (
	// MaxLabels is the largest number of labels of a sandbox.
	MaxLabels = 32
	// MaxLabelKey is the longest label key in bytes.
	MaxLabelKey = 128
	// MaxLabelValue is the longest label value in bytes.
	MaxLabelValue = 512
)

// CheckLabels checks the labels of a sandbox, or the labels of a list
// filter. These are the rules:
//   - at most MaxLabels labels;
//   - a key has 1 to MaxLabelKey bytes: lower-case ASCII letters, digits,
//     ".", "_", "/" and "-", and it starts and ends with a letter or a
//     digit;
//   - a value has at most MaxLabelValue bytes of printable UTF-8 text: no
//     control character, no format character (for example a bidi control)
//     and no space other than U+0020. An empty value is allowed.
//
// The error is an *Error with CodeInvalid. It names the key, never the
// value.
func CheckLabels(labels map[string]string) error {
	if _, xerr := checkLabels(labels); xerr != nil {
		return xerr
	}
	return nil
}

// checkLabels checks labels with the rules of CheckLabels and returns a
// copy. No labels give nil.
func checkLabels(labels map[string]string) (map[string]string, *Error) {
	if len(labels) == 0 {
		return nil, nil
	}
	if len(labels) > MaxLabels {
		return nil, errInvalid("", "too many labels: %d (the limit is %d)", len(labels), MaxLabels)
	}
	// Check the keys in order, so that the error is the same each time.
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		if !validLabelKey(k) {
			return nil, errInvalid(fmt.Sprintf("A label key has 1 to %d lower-case letters, digits, '.', '_', '/' and '-', and starts and ends with a letter or a digit. For example: io.sandpit.env.key", MaxLabelKey),
				"bad label key %q", cleanText(k, 64))
		}
		v := labels[k]
		if len(v) > MaxLabelValue {
			return nil, errInvalid("", "the value of the label %s is longer than %d bytes", k, MaxLabelValue)
		}
		if !printableText(v) {
			return nil, errInvalid("Use printable text with no control characters, tabs or line breaks.",
				"the value of the label %s is not printable text", k)
		}
	}
	return maps.Clone(labels), nil
}

// validLabelKey tells if k is a valid label key:
// ^[a-z0-9]([a-z0-9._/-]{0,126}[a-z0-9])?$.
func validLabelKey(k string) bool {
	if k == "" || len(k) > MaxLabelKey {
		return false
	}
	alnum := func(c byte) bool { return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' }
	if !alnum(k[0]) || !alnum(k[len(k)-1]) {
		return false
	}
	for i := 1; i < len(k)-1; i++ {
		c := k[i]
		if !alnum(c) && c != '.' && c != '_' && c != '/' && c != '-' {
			return false
		}
	}
	return true
}

// printableText tells if s is valid UTF-8 and has only printable runes
// (unicode.IsPrint): letters, marks, numbers, punctuation, symbols and the
// ASCII space.
func printableText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// checkReuseLabels checks the labels of a create request against the
// sandbox that the request finds. Labels that are not empty must be the
// same as the labels of the sandbox, because the labels are fixed at
// create.
func checkReuseLabels(sb *Sandbox, want map[string]string) *Error {
	if len(want) == 0 || maps.Equal(sb.Labels, want) {
		return nil
	}
	return newError(CodeConflict,
		"The labels are fixed at create. Remove the sandbox (sandpit rm "+sb.Name+") and make it again, or give another name.",
		"sandbox %s exists with other labels", sb.Name)
}

// checkReuseCredentials refuses a create with no credentials when the
// sandbox sb exists with credentials: the client wants to run work in it
// that must not use the secrets of the user.
func checkReuseCredentials(sb *Sandbox, none bool) *Error {
	if !none || sb.NoCredentials {
		return nil
	}
	return newError(CodeConflict,
		"The credentials are fixed at create. Remove the sandbox (sandpit rm "+sb.Name+") and make it again, or give another name.",
		"sandbox %s exists with credentials", sb.Name)
}

// inspectWorkspace checks a workspace path and resolves it.
func (m *manager) inspectWorkspace(p string) (workspace.Info, *Error) {
	if strings.IndexByte(p, 0) >= 0 {
		return workspace.Info{}, errInvalid("", "the workspace path has a NUL byte")
	}
	if !filepath.IsAbs(p) {
		return workspace.Info{}, errInvalid("Give an absolute path.", "the workspace %q is not an absolute path", cleanText(p, 256))
	}
	info, err := workspace.Inspect(p)
	if err != nil {
		return workspace.Info{}, errInvalid("Give a folder that exists.", "%s", cleanText(err.Error(), maxErrText))
	}
	g, err := workspace.GuestPathFor(hostOS, info.Path)
	if err != nil {
		return workspace.Info{}, errInvalid("Use a folder on a local drive as the workspace.", "%s", cleanText(err.Error(), maxErrText))
	}
	if xerr := checkDestination(g); xerr != nil {
		return workspace.Info{}, errInvalid("Use another folder as the workspace.", "the workspace %s would cover a system folder of the sandbox", info.Path)
	}
	if xerr := m.checkProtected(info.RealPath); xerr != nil {
		return workspace.Info{}, xerr
	}
	return info, nil
}

// madeWorktree is the result of makeWorktree.
type madeWorktree struct {
	*workspace.Worktree
	copied   *CopiedFiles
	warnings []string
}

// makeWorktree makes the Git worktree of a create request, copies the host
// files into it (copyIntoWorktree) and returns it as the workspace. Before it
// runs git, it checks the repository configuration, and it checks the request
// with the folder that the worktree gets, so that a refused create leaves no
// worktree and no branch.
func (m *manager) makeWorktree(ctx context.Context, req CreateRequest, agent string, mode Mode, repo workspace.Info, extra []backend.Mount) (workspace.Info, *madeWorktree, *Error) {
	branch := req.Worktree
	const hint = "Check the branch name and the repository."
	if !plausibleBranch(branch) {
		return workspace.Info{}, nil, errInvalid(hint, "invalid branch name %q", cleanText(branch, 128))
	}
	if xerr := checkWorktreeRepo(repo); xerr != nil {
		return workspace.Info{}, nil, xerr
	}
	if xerr := m.precheckWorktree(req, agent, mode, repo, extra); xerr != nil {
		return workspace.Info{}, nil, xerr
	}
	wctx, cancel := context.WithTimeout(ctx, worktreeLimit)
	defer cancel()
	wt, err := m.createWorktree(wctx, repo.RealPath, workspace.WorktreeOptions{Branch: branch, From: req.WorktreeFrom})
	if errors.Is(err, workspace.ErrNoCommits) {
		return workspace.Info{}, nil, errInvalid("Make a first commit, then try again: "+gitCommand(repo.WorkTree, "commit", "--allow-empty", "-m", "First commit"),
			"the repository %s has no commits, so Git cannot make a worktree", repo.WorkTree)
	}
	if err != nil {
		return workspace.Info{}, nil, errInvalid(hint, "cannot make the worktree %q: %s",
			cleanText(branch, 128), cleanText(err.Error(), maxErrText))
	}
	ws, xerr := m.inspectWorkspace(wt.Path)
	if xerr != nil {
		return workspace.Info{}, nil, xerr
	}
	// The error does not give the folder: the caller must not see it.
	if req.WorktreeAllowed != nil && !req.WorktreeAllowed(ws) {
		return workspace.Info{}, nil, newError(CodeForbidden, "Use another branch, or remove the worktree of the branch with git worktree remove.",
			"the worktree of the branch %q is not in a folder that the request can use", cleanText(branch, 128))
	}
	made := &madeWorktree{Worktree: wt}
	if made.copied, made.warnings, xerr = copyIntoWorktree(wctx, req, repo, wt); xerr != nil {
		// Without the files, the next create would find the worktree and
		// copy nothing.
		wt.Undo(ctx)
		return workspace.Info{}, nil, xerr
	}
	return ws, made, nil
}

// plausibleBranch refuses branch names that Git never accepts, so that a
// path made from the name stays in the worktrees folder: an empty part, a
// part that starts with a period, "..", a leading "-", a backslash and
// control characters. git check-ref-format checks the name in full.
func plausibleBranch(b string) bool {
	if b == "" || len(b) > 255 || strings.HasPrefix(b, "-") || strings.HasSuffix(b, ".") || strings.Contains(b, "..") {
		return false
	}
	for _, part := range strings.Split(b, "/") {
		if part == "" || strings.HasPrefix(part, ".") {
			return false
		}
	}
	for _, r := range b {
		if r < 0x20 || r == 0x7f || r == '\\' {
			return false
		}
	}
	return true
}

// precheckWorktree checks a create request with the folder that its new
// worktree gets: the guest paths, the Sandpit folders, the shadow folders,
// the guest paths of the mounts and the name. mode is ModeDirect or
// ModeReview.
func (m *manager) precheckWorktree(req CreateRequest, agent string, mode Mode, repo workspace.Info, extra []backend.Mount) *Error {
	p := predictWorktree(repo, req.Worktree)
	common := repo.CommonDir
	if common == "" {
		common = repo.GitDir
	}
	ws := workspace.Info{Path: p, RealPath: p, WorkTree: p, CommonDir: common,
		GitDir: filepath.Join(common, "worktrees", filepath.Base(p))}
	gws := guestPath(ws.Path)
	if xerr := checkDestination(gws); xerr != nil {
		return errInvalid("Use another folder as the workspace.", "the worktree %s would cover a system folder of the sandbox", ws.Path)
	}
	if xerr := m.checkProtected(ws.RealPath); xerr != nil {
		return xerr
	}
	if _, xerr := resolveShadows(req.Shadows, ws); xerr != nil {
		return xerr
	}
	dsts := []string{gws}
	if real, err := realpath.Eval(common); err == nil && !within(real, ws.RealPath) {
		if xerr := m.checkProtected(real); xerr != nil {
			return xerr
		}
		if dst := guestPath(common); checkDestination(dst) == nil && !within(dst, gws) {
			dsts = append(dsts, dst)
		}
	}
	for i, mt := range extra {
		if slices.Contains(dsts, mt.Destination) {
			return errInvalid("Give each mount its own guest path.", "mount %d: another mount has the guest path %s", i+1, mt.Destination)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errClosed()
	}
	if req.Name != "" {
		if _, xerr := m.checkNameLocked(req.Name, agent, mode, ws); xerr != nil {
			return xerr
		}
	}
	return nil
}

// checkProtected refuses a host folder that is in a Sandpit folder or that
// holds one: a sandbox must never see the API socket, the secret store or
// the disks of other sandboxes.
func (m *manager) checkProtected(real string) *Error {
	if hostOS == "windows" && strings.HasPrefix(real, `\\`) {
		// The network path of a local folder, for example
		// \\localhost\C$\Users, does not compare with the Sandpit folders.
		return newError(CodeForbidden, "Use a folder on a drive of this computer, for example C:\\src.",
			"the folder %s has a network path or a device path, which a sandbox cannot use", cleanText(real, 256))
	}
	for _, d := range m.protected {
		if workspace.Holds(d, real) {
			return newError(CodeForbidden, "Use a folder outside the Sandpit folders.",
				"the folder %s is in the Sandpit folder %s, which a sandbox must not see", real, d)
		}
		if workspace.Holds(real, d) {
			return m.holdsProtected(real, d)
		}
	}
	return nil
}

// guestDockerDir is the Docker folder of a microVM guest. Stage 0 mounts
// the dockerd data of the read-write disk there, before the shares.
const guestDockerDir = "/var/lib/docker"

// checkDockerDir refuses a mount or a shadow folder at or over the Docker
// folder of a microVM guest. The mount would hide the Docker folder, and
// the guest refuses such a boot configuration (guestproto.ParseBootConfig).
// The caller checks only a sandbox of a backend that uses a base disk and
// that has the Docker Engine.
func checkDockerDir(mounts []backend.Mount, shadows []string) *Error {
	const hint = "Use another guest path, or turn off the Docker Engine with docker: false in settings.yaml."
	for _, mt := range mounts {
		if within(guestDockerDir, mt.Destination) {
			return errInvalid(hint, "the mount at %s would hide the Docker folder %s of the sandbox", mt.Destination, guestDockerDir)
		}
	}
	for _, p := range shadows {
		if within(guestDockerDir, p) {
			return errInvalid(hint, "the shadow folder %s would hide the Docker folder %s of the sandbox", p, guestDockerDir)
		}
	}
	return nil
}

// guestPath returns the path at which the guest sees the host folder p
// (workspace.GuestPathFor for the host system). On Linux and macOS, it is
// the clean form of p. On Windows, C:\Users\me\src gives /c/Users/me/src.
// It returns "" for a folder that has no guest path, for example a
// network share on Windows: checkDestination refuses "".
func guestPath(p string) string {
	g, err := workspace.GuestPathFor(hostOS, p)
	if err != nil {
		return ""
	}
	return g
}

// isHostAbsClean tells if the host path p is absolute and clean. On Linux
// and macOS, it is isAbsClean. On Windows, p is a path such as C:\x.
func isHostAbsClean(p string) bool {
	return p != "" && filepath.IsAbs(p) && filepath.Clean(p) == p
}

// checkOpenVMMMounts refuses a host folder that the openvmm backend cannot
// share: OpenVMM splits the value of its --virtio-fs option at each comma.
func checkOpenVMMMounts(mounts []backend.Mount) *Error {
	for _, mt := range mounts {
		if strings.ContainsRune(mt.Source, ',') {
			return errInvalid("Use a folder with no comma in its path.", "the openvmm backend cannot share the folder %s, because its path has a comma", mt.Source)
		}
	}
	return nil
}

// checkDestination refuses a guest path over a system path of the guest.
func checkDestination(dst string) *Error {
	if !isAbsClean(dst) || dst == "/" {
		return errInvalid("Give an absolute guest path other than /.", "bad guest path %q", cleanText(dst, 256))
	}
	for _, p := range systemPaths {
		if within(dst, p) || within(p, dst) {
			return errInvalid("Use another guest path.", "a mount at %s would cover the system path %s of the sandbox", dst, p)
		}
	}
	return nil
}

// guestHome returns the home folder of the user that runs the agent in the
// sandbox of a create request (agentIdentity).
func (m *manager) guestHome(req CreateRequest, mode Mode) string {
	sb := &Sandbox{Mode: mode}
	if hasWorkspace(mode) && req.Workspace != "" {
		if req.Worktree != "" && m.uid == 0 {
			// The new worktree belongs to the user of the daemon.
			return "/root"
		}
		if real, err := realpath.Eval(filepath.Clean(req.Workspace)); err == nil {
			sb.Mounts = []backend.Mount{{Source: real}}
		}
	}
	_, home, _, _ := m.agentIdentity(sb)
	return home
}

// checkMounts checks the extra mounts. The sources are host paths that
// exist; they become real paths. A destination that starts with "~/" is in
// the home folder home of the sandbox.
func (m *manager) checkMounts(in []backend.Mount, home string) ([]backend.Mount, *Error) {
	if len(in) > maxMounts {
		return nil, errInvalid("", "too many mounts: %d (the limit is %d)", len(in), maxMounts)
	}
	var out []backend.Mount
	for i, mt := range in {
		n := i + 1
		if strings.IndexByte(mt.Source, 0) >= 0 || strings.IndexByte(mt.Destination, 0) >= 0 {
			return nil, errInvalid("", "mount %d has a NUL byte", n)
		}
		if !filepath.IsAbs(mt.Source) {
			return nil, errInvalid("Give an absolute host path.", "mount %d: the source %q is not an absolute path", n, cleanText(mt.Source, 256))
		}
		fi, err := os.Stat(mt.Source)
		if err != nil {
			return nil, errInvalid("Give a host folder that exists.", "mount %d: the source %s does not exist", n, filepath.Clean(mt.Source))
		}
		if !fi.IsDir() && !fi.Mode().IsRegular() {
			return nil, errInvalid("Give a folder or a file.", "mount %d: the source %s is not a folder or a file", n, filepath.Clean(mt.Source))
		}
		real, err := realpath.Eval(filepath.Clean(mt.Source))
		if err != nil {
			return nil, errInvalid("", "mount %d: %s", n, cleanText(err.Error(), maxErrText))
		}
		if xerr := m.checkProtected(real); xerr != nil {
			return nil, xerr
		}
		dst := mt.Destination
		if rest, ok := strings.CutPrefix(dst, "~/"); ok && home != "" {
			// "/" stops a path such as ~/../etc at the home folder.
			if rest = path.Clean("/" + rest); rest == "/" {
				return nil, errInvalid("Give a folder in the home folder, for example ~/data.", "mount %d: a mount cannot cover the home folder of the sandbox", n)
			}
			dst = home + rest
		}
		if !path.IsAbs(dst) {
			return nil, errInvalid("Give an absolute guest path, or a path that starts with ~/ for the home folder of the sandbox.",
				"mount %d: the destination %q is not an absolute path", n, cleanText(mt.Destination, 256))
		}
		dst = path.Clean(dst)
		if xerr := checkDestination(dst); xerr != nil {
			xerr.Message = fmt.Sprintf("mount %d: %s", n, xerr.Message)
			return nil, xerr
		}
		out = append(out, backend.Mount{Source: real, Destination: dst, ReadOnly: mt.ReadOnly})
	}
	return out, nil
}

// buildMounts returns the mounts of a sandbox, primary first: the
// workspace, then the main Git directory of a linked worktree, then the
// extra mounts. It also returns the Git directories to watch. In clone
// mode, the workspace and the main Git directory are read-only, the
// workspace is at cloneSourceDir, and the Git guard does not watch them.
// In review mode, the workspace is the lower layer of the review overlay
// (reviewMounts), and the Git guard watches nothing.
func (m *manager) buildMounts(mode Mode, ws workspace.Info, extra []backend.Mount) ([]backend.Mount, []string, []string, *Error) {
	mounts := []backend.Mount{}
	var warnings []string
	common := ""
	if mode == ModeClone {
		var xerr *Error
		if mounts, xerr = m.cloneMounts(ws, extra); xerr != nil {
			return nil, nil, nil, xerr
		}
	}
	if mode == ModeDirect {
		gws := guestPath(ws.Path)
		mounts = append(mounts, backend.Mount{Source: ws.RealPath, Destination: gws})
		var trusted bool
		if common, trusted = trustedCommonDir(ws); !trusted {
			m.log.Warn("the Git files of a workspace name a main Git directory that is not trusted",
				"workspace", ws.Path, "common_dir", ws.CommonDir)
			warnings = append(warnings, forgedCommonDirWarning(ws))
		}
		if common != "" {
			if real, err := realpath.Eval(common); err == nil && !within(real, ws.RealPath) {
				if xerr := m.checkProtected(real); xerr != nil {
					return nil, nil, nil, xerr
				}
				dst := guestPath(common)
				if checkDestination(dst) == nil && !within(dst, gws) {
					mounts = append(mounts, backend.Mount{Source: real, Destination: dst})
					warnings = append(warnings, fmt.Sprintf("The workspace is a linked Git worktree, so the sandbox can also change the main Git directory %s.", dst))
				}
			}
		}
		if ws.WorkTree != "" && ws.WorkTree != ws.RealPath {
			warnings = append(warnings, fmt.Sprintf("The workspace is a subfolder of the Git work tree %s, so Git does not work in the sandbox. Use %s as the workspace.", ws.WorkTree, ws.WorkTree))
		}
	}
	if mode == ModeReview {
		var xerr *Error
		if mounts, warnings, xerr = m.reviewMounts(ws); xerr != nil {
			return nil, nil, nil, xerr
		}
	}
	for i, mt := range extra {
		for _, prev := range mounts {
			if prev.Destination == mt.Destination {
				return nil, nil, nil, errInvalid("Give each mount its own guest path.", "mount %d: another mount has the guest path %s", i+1, mt.Destination)
			}
		}
		mounts = append(mounts, mt)
	}

	var gitDirs []string
	if mode == ModeReview {
		// All mounts are read-only, so the guest cannot change a host
		// Git directory.
		return mounts, nil, warnings, nil
	}
	if mode == ModeDirect {
		gitDirs = addGitDir(gitDirs, mounts, ws.GitDir)
		gitDirs = addGitDir(gitDirs, mounts, common)
	}
	return mounts, extraGitDirs(gitDirs, mounts, extra), warnings, nil
}

// addGitDir adds the real path of the Git folder d to dirs when it is in one
// of mounts and not in dirs.
func addGitDir(dirs []string, mounts []backend.Mount, d string) []string {
	if d == "" {
		return dirs
	}
	real, err := realpath.Eval(d)
	if err != nil || slices.Contains(dirs, real) || !inMounts(real, mounts) {
		return dirs
	}
	return append(dirs, real)
}

// extraGitDirs adds the Git folders of the extra mounts to dirs.
func extraGitDirs(dirs []string, mounts, extra []backend.Mount) []string {
	for _, mt := range extra {
		if fi, err := os.Stat(mt.Source); err != nil || !fi.IsDir() {
			continue
		}
		if info, err := workspace.Inspect(mt.Source); err == nil {
			dirs = addGitDir(dirs, mounts, info.GitDir)
			dirs = addGitDir(dirs, mounts, info.CommonDir)
		}
	}
	return dirs
}

// sameKey tells if a sandbox has the same workspace key: the same mode,
// and the same workspace for a sandbox in direct, clone or review mode.
func sameKey(sb *Sandbox, mode Mode, ws workspace.Info) bool {
	if sb.Mode != mode {
		return false
	}
	if !hasWorkspace(mode) {
		return true
	}
	return sameWorkspace(sb, ws.Path, ws.RealPath)
}

// findReuseLocked finds the sandbox for an agent and a workspace. When
// more than one matches, it prefers the default name, then the oldest.
//
// A request with kits finds only a sandbox with the same kits and
// arguments, and a request with no kits finds only a sandbox with no kits.
// When no sandbox matches, it finds a sandbox whose create did not end,
// with any kits.
func (m *manager) findReuseLocked(agent string, mode Mode, ws workspace.Info, kr *kitRequest) *entry {
	var found, broken []*entry
	for _, e := range m.byID {
		if e.gone || e.sb.State == StateRemoving || e.sb.Agent != agent || !sameKey(e.sb, mode, ws) || e.sb.Helper != nil || e.sb.Builder != nil || e.sb.Repair == RepairStateFile {
			continue
		}
		if e.incompleteLocked() {
			// The request makes it complete, with the kits of the request.
			broken = append(broken, e)
			continue
		}
		if (kr == nil) != (e.sb.Kit == nil) || kr != nil && (e.kit == nil || !sameRefArgs(kits.UserRefs(e.kit.Refs), kr.refs)) {
			continue
		}
		found = append(found, e)
	}
	if len(found) == 0 {
		found = broken
	}
	if len(found) == 0 {
		return nil
	}
	def := defaultName(agent, ws.Path)
	sort.Slice(found, func(i, j int) bool {
		di, dj := found[i].sb.Name == def, found[j].sb.Name == def
		if di != dj {
			return di
		}
		if !found[i].sb.CreatedAt.Equal(found[j].sb.CreatedAt) {
			return found[i].sb.CreatedAt.Before(found[j].sb.CreatedAt)
		}
		return found[i].sb.ID < found[j].sb.ID
	})
	return found[0]
}

// allocNameLocked returns base, or base with a suffix when another sandbox
// has the name.
func (m *manager) allocNameLocked(base string) (string, *Error) {
	free := func(n string) bool { return m.byName[n] == nil && !m.reserved[n] }
	if free(base) {
		return base, nil
	}
	for range 32 {
		if n := withSuffix(base); free(n) {
			return n, nil
		}
	}
	return "", newError(CodeConflict, "Give a name with --name.", "cannot find a free name for the sandbox %s", base)
}

// allocIDLocked returns a new sandbox ID that no sandbox and no folder has.
func (m *manager) allocIDLocked() string {
	for {
		id := newID()
		if m.byID[id] != nil {
			continue
		}
		if _, err := os.Lstat(m.paths.SandboxDataDir(id)); !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		return id
	}
}

// orgHint is the hint of each refusal of the organisation policy.
const orgHint = "Ask your administrator. Run: sandpit policy org show"

// orgConstraints returns the limits of the organisation policy
// (Options.Org), or nil when there is no organisation policy.
func (m *manager) orgConstraints() *orgpolicy.Constraints {
	if m.org == nil {
		return nil
	}
	return m.org()
}

// errOrgInvalid is the error of a create or a start while the organisation
// policy is not valid or expired.
func errOrgInvalid(oc *orgpolicy.Constraints) *Error {
	return &Error{
		Code:    CodeForbidden,
		Reason:  ReasonOrgPolicyInvalid,
		Message: "the organisation policy is not valid or expired, so Sandpit starts no sandbox: " + cleanText(oc.Closed, 512),
		Hint:    orgHint,
	}
}

// errOrgLocked is the error of a request that the organisation policy does
// not allow. An empty hint gives orgHint.
func errOrgLocked(hint, format string, args ...any) *Error {
	if hint == "" {
		hint = orgHint
	}
	return &Error{Code: CodeForbidden, Reason: ReasonOrgLocked, Message: fmt.Sprintf(format, args...), Hint: hint}
}

// builtinBackend tells if name is a backend that Sandpit has built in.
// Each other backend is a driver plug-in.
func builtinBackend(name string) bool {
	switch name {
	case backendGVisor, backendLibkrun, backendVZ, backendOpenVMM:
		return true
	}
	return false
}

// warnPluginGuest writes a warning to the log when a sandbox on a driver
// plug-in started with agent files that need
// guestproto.FeatureAgentFiles2, and its guest agent does not have the
// feature. A plug-in can boot an older guest agent than the one of the
// daemon. Such a guest agent can refuse all the agent files, or write an
// entry at the wrong place. The check runs in the background, so the start
// does not wait for the guest agent. The log line has no file content.
//
// later are the files that pluginFiles took out of the guest config. The
// guest gets them now when its agent has guestproto.FeatureAgentFiles3.
func (m *manager) warnPluginGuest(e *entry, files, later []guestproto.AgentFile) {
	n := 0
	for _, f := range files {
		if f.NeedsFiles2() {
			n++
		}
	}
	if n == 0 && len(later) == 0 {
		return
	}
	sb, _ := m.snapshot(e)
	if builtinBackend(sb.Backend) {
		return
	}
	m.mu.Lock()
	rt := e.rt
	m.mu.Unlock()
	if rt == nil {
		return
	}
	m.goBackground(func() {
		ctx, cancel := context.WithTimeout(rt.ctx, agentFilesTimeout)
		defer cancel()
		for {
			features, err := rt.guestFeatures(ctx)
			if errors.Is(err, errGuestChanged) {
				select {
				case <-ctx.Done():
					return
				case <-time.After(100 * time.Millisecond):
					continue
				}
			}
			if err != nil {
				// The runtime stopped, or the guest agent does not answer.
				// Other parts of the manager report that.
				return
			}
			if len(later) > 0 {
				m.sendPluginFiles(ctx, rt, sb.Name, features, later)
			}
			if n > 0 && !slices.Contains(features, guestproto.FeatureAgentFiles2) {
				m.log.Warn("the guest agent of the driver plug-in is too old for some agent files; it can refuse the agent files or write them at the wrong place",
					"sandbox", sb.Name, "backend", cleanText(sb.Backend, 64), "files", n)
			}
			return
		}
	})
}

// pluginFiles splits the agent files of a start for a sandbox on a driver
// plug-in. The guest agent of a plug-in can be older than the daemon, and an
// older guest agent writes a file with a Rule over the values of the user.
// So the guest config has no such file (later), and warnPluginGuest sends
// it when the guest agent can write it. A built-in backend boots the guest
// agent of the daemon and gets all files in its config.
func pluginFiles(backend string, files []guestproto.AgentFile) (now, later []guestproto.AgentFile) {
	if builtinBackend(backend) {
		return files, nil
	}
	for _, f := range files {
		if f.NeedsFiles3() {
			later = append(later, f)
		} else {
			now = append(now, f)
		}
	}
	return now, later
}

// sendPluginFiles sends the files that pluginFiles left out to the guest
// agent of a driver plug-in with the features features.
func (m *manager) sendPluginFiles(ctx context.Context, rt *runtime, name string, features []string, files []guestproto.AgentFile) {
	if !slices.Contains(features, guestproto.FeatureAgentFiles) || !slices.Contains(features, guestproto.FeatureAgentFiles3) {
		m.log.Info("the guest agent of the driver plug-in cannot write the answers to the first questions of the agent", "sandbox", name)
		return
	}
	resp, err := rt.call(ctx, guestproto.Request{Op: guestproto.OpAgentFiles, Files: files})
	if err != nil || !resp.OK {
		m.log.Warn("the guest agent did not write the answers to the first questions of the agent", "sandbox", name, "err", cleanText(resp.Error, maxErrText))
	}
}

// checkOrgBackend checks a backend against the organisation policy: the
// list of backends, and the switch of the driver plug-ins.
func (m *manager) checkOrgBackend(oc *orgpolicy.Constraints, name string) *Error {
	if oc == nil {
		return nil
	}
	if oc.FailClosed() {
		return errOrgInvalid(oc)
	}
	if !oc.BackendAllowed(name) {
		var ok []string
		for _, n := range slices.Sorted(maps.Keys(m.drivers)) {
			if oc.BackendAllowed(n) && (builtinBackend(n) || oc.PluginsAllowed()) {
				ok = append(ok, n)
			}
		}
		hint := orgHint
		if len(ok) > 0 {
			hint = "Use one of the backends that the organisation policy allows: " + strings.Join(ok, ", ") + "."
		}
		return errOrgLocked(hint, "the organisation policy does not allow the backend %s", cleanText(name, 64))
	}
	if !builtinBackend(name) && !oc.PluginsAllowed() {
		return errOrgLocked("", "the organisation policy does not allow driver plug-ins, and the backend %s is a plug-in", cleanText(name, 64))
	}
	return nil
}

// checkOrgMode checks a workspace mode against the organisation policy.
func checkOrgMode(oc *orgpolicy.Constraints, mode Mode) *Error {
	if oc == nil || oc.WorkspaceModeAllowed(string(mode)) {
		return nil
	}
	if oc.FailClosed() {
		return errOrgInvalid(oc)
	}
	hint := orgHint
	if len(oc.WorkspaceModes) > 0 {
		hint = "Use one of the workspace modes that the organisation policy allows: " + strings.Join(oc.WorkspaceModes, ", ") + "."
	}
	return errOrgLocked(hint, "the organisation policy does not allow the workspace mode %s", mode)
}

// checkOrgSSH checks SSH agent forwarding against the organisation policy.
// ssh tells if the sandbox forwards the SSH agent.
func checkOrgSSH(oc *orgpolicy.Constraints, ssh bool) *Error {
	if !ssh || oc.SSHAgentAllowed() {
		return nil
	}
	if oc.FailClosed() {
		return errOrgInvalid(oc)
	}
	return errOrgLocked("Make the sandbox without SSH agent forwarding, or ask your administrator. Run: sandpit policy org show",
		"the organisation policy does not allow SSH agent forwarding")
}

// checkOrgStart checks a sandbox against the organisation policy before a
// start: the policy must be valid, and it must allow the backend, the
// workspace mode, the SSH agent forwarding and the display of the sandbox.
func (m *manager) checkOrgStart(sb *Sandbox) *Error {
	oc := m.orgConstraints()
	if oc == nil {
		return nil
	}
	if oc.FailClosed() {
		return errOrgInvalid(oc)
	}
	// The user cannot change these values of a sandbox, so the hint
	// tells the user to make the sandbox again. A hint with the values
	// that the policy allows stays after it.
	recreate := func(xerr *Error, how string) *Error {
		hint := "Ask your administrator, or remove the sandbox (sandpit rm " + sb.Name + ") and make it again " + how + "."
		if xerr.Hint != orgHint {
			hint += " " + xerr.Hint
		}
		xerr.Hint = hint
		return xerr
	}
	if xerr := m.checkOrgBackend(oc, sb.Backend); xerr != nil {
		return recreate(xerr, "with another backend")
	}
	if xerr := checkOrgMode(oc, sb.Mode); xerr != nil {
		return recreate(xerr, "with another workspace mode")
	}
	if xerr := checkOrgSSH(oc, sshForwarding(sb)); xerr != nil {
		xerr.Hint = orgHint
		return recreate(xerr, "without SSH agent forwarding")
	}
	if xerr := checkOrgDisplay(oc, !sb.Display.IsZero()); xerr != nil {
		xerr.Hint = orgHint
		return recreate(xerr, "without a display")
	}
	return nil
}
