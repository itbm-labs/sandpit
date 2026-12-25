package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/go-containerregistry/pkg/v1/remote/transport"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/diskspace"
	"github.com/itbm-labs/sandpit/internal/guestproto"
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
// guest needs them. Sandpit makes the SSH agent, BROWSER, review and kit
// folders in the guest.
var systemPaths = []string{"/proc", "/sys", "/dev", "/.sandpit", "/run/sandpit", cloneSourceParent, guestproto.SSHAgentSocketDir, guestproto.BrowserSocketDir, guestproto.ReviewDir, guestproto.KitDir, "/etc/resolv.conf", "/etc/hosts"}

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
	// kits is the checked kit request of a kit sandbox, or nil (kits.go).
	// tplRef is then empty until the kits are composed.
	kits *kitRequest
	// move is the move import that makes the sandbox, or nil
	// (move_import.go).
	move *moveCreate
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

	ag, xerr := lookupAgent(req.Agent)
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
	if xerr := checkHelperLabels(req.helper, labels); xerr != nil {
		return nil, xerr
	}
	// The kits: the references, the arguments and kits_allowed of the
	// organisation policy, before a worktree or a disk exists.
	var kitReq *kitRequest
	switch {
	case len(req.Kits) > 0:
		if req.helper != nil {
			return nil, errInvalid("", "an MCP helper sandbox cannot have kits")
		}
		if req.Template != "" {
			return nil, errInvalid("Give a template or kits, not both. The image of a sandbox with kits comes from its workload kit.",
				"a sandbox with kits cannot have a template")
		}
		if kitReq, xerr = checkKitRequest(oc, req.Kits, req.RejectCapabilities, req.KitOptions); xerr != nil {
			return nil, xerr
		}
	case len(req.RejectCapabilities) > 0 || req.KitOptions != nil:
		return nil, errInvalid("Give at least one kit.", "reject_capabilities and kit_options need kits")
	}
	tplRef := ""
	if mv != nil {
		// The import put the template in the store.
		tplRef = mv.tplRef
	} else if kitReq == nil {
		ref := req.Template
		if ref == "" {
			ref = s.Agents[ag.Name]
		}
		if ref == "" {
			ref = ag.TemplateFor(s.BaseImage())
		}
		if ref == "" {
			return nil, errInvalid("Give a template with --template.", "the agent %s has no default template", ag.Name)
		}
		r, err := templates.NormaliseRef(ref)
		if err != nil {
			return nil, errInvalid("Use an image reference, oci-layout:/path[:tag] or docker-archive:/path.tar.",
				"bad template reference %q: %s", cleanText(ref, 256), cleanText(err.Error(), maxErrText))
		}
		tplRef = r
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
	extra, xerr := m.checkMounts(req.Mounts)
	if xerr != nil {
		return nil, xerr
	}
	if mode == ModeReview {
		if xerr := checkReviewMounts(extra); xerr != nil {
			return nil, xerr
		}
	}
	if len(req.Shadows) > maxShadows {
		return nil, errInvalid("", "too many shadow folders: %d (the limit is %d)", len(req.Shadows), maxShadows)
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

	var ws workspace.Info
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
		// Check the shadow paths before a worktree exists.
		if _, xerr := resolveShadows(req.Shadows, ws); xerr != nil {
			return nil, xerr
		}
		if req.Worktree != "" {
			if kitReq != nil {
				// A sandbox with kits has no official agent template.
			} else if xerr := m.checkOfficialWorktree(tplRef, s.BaseImage(), ws, req.Worktree); xerr != nil {
				return nil, xerr
			}
			// A folder that does not exist fails before git makes the
			// worktree.
			if _, xerr := resolveStartDir(req.Workdir, mode, ws, extra, nil); xerr != nil {
				return nil, xerr
			}
			if ws, xerr = m.makeWorktree(ctx, req, ag.Name, mode, ws, extra); xerr != nil {
				return nil, xerr
			}
		}
	}
	shadows, xerr := resolveShadows(req.Shadows, ws)
	if xerr != nil {
		return nil, xerr
	}
	mounts, gitDirs, warnings, xerr := m.buildMounts(mode, ws, extra)
	if xerr != nil {
		return nil, xerr
	}
	if beName == backendOpenVMM {
		if xerr := checkOpenVMMMounts(mounts); xerr != nil {
			return nil, xerr
		}
	}
	// The Docker Engine is on when the setting and the organisation
	// policy allow it. A helper sandbox has none. A kit sandbox gets it
	// only from dockerd@1 (kit_dockerd.go).
	docker := s.DockerEnabled() && oc.DockerAllowed() && req.helper == nil && kitReq == nil && !mv.hasKits()
	limited := slices.Clone(chk.Limited)
	if !docker {
		limited = slices.DeleteFunc(limited, func(f string) bool { return f == "docker" })
	}

	startDir, xerr := resolveStartDir(req.Workdir, mode, ws, mounts, shadows)
	if xerr != nil {
		return nil, xerr
	}
	plan := &createPlan{agent: ag, mode: mode, drv: drv, tplRef: tplRef, ws: ws, shadows: shadows, start: req.Start,
		workdir: req.Workdir, pull: req.Pull, helper: req.helper, kits: kitReq, move: mv}
	// A missing official agent template stops a new sandbox, not the
	// reuse of an existing one.
	var missing *Error
	if kitReq == nil && mv == nil {
		missing = m.checkOfficial(tplRef, s.BaseImage())
	}
	// A mount over the Docker folder of a microVM guest also stops only a
	// new sandbox. A reuse keeps the backend and the mounts of the sandbox
	// that exists.
	var dockerDirErr *Error
	if docker && usesBaseDisk(drv) {
		dockerDirErr = checkDockerDir(mounts, shadows)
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
		// An import never uses a sandbox that exists.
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
	if reuse != nil {
		// The kits are fixed at create; a recreate changes them.
		if xerr := checkReuseKits(reuse, kitReq, req); xerr != nil {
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
		id, name := reuse.sb.ID, reuse.sb.Name
		m.mu.Unlock()
		add := reuseAdds{ports: ports, rules: rules, start: req.Start}
		return m.runOp(OpCreate, id, name, func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
			return m.runReuse(ctx, reuse, add, opID)
		})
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
	if name == "" {
		if name, xerr = m.allocNameLocked(defaultName(ag.Name, ws.Path)); xerr != nil {
			m.mu.Unlock()
			return nil, xerr
		}
	}
	var id string
	if mv != nil {
		id = mv.id
	} else {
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
		Resources: res,
		Mounts:    mounts,
		Shadows:   shadows,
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
		NoMCP:     req.NoMCP,
		StartDir:  startDir,

		NoCredentials: req.NoCredentials,
		BaseMounts:    len(mounts) - len(extra),
		RestartPolicy: normalPolicy(req.RestartPolicy),
		IdleTimeout:   req.IdleTimeout,
		AutoRemove:    req.AutoRemove,
	}
	mv.moveShadowDirs(sb)
	setHelperFields(sb, req.helper)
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
		sb.Clone = &CloneState{Source: ws.Path, Remote: cloneRemote(name), Path: guestPath(ws.Path)}
	}
	if mode == ModeReview {
		sb.Review = &review.State{}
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
	m.mu.Unlock()
	if mv != nil {
		// The import operation runs the create.
		mv.e, mv.plan = e, plan
		return nil, nil
	}

	// drop removes the entry of a create that does not run.
	drop := func() {
		m.mu.Lock()
		e.gone = true
		m.stopLeaseLocked(e)
		delete(m.byID, id)
		delete(m.byName, name)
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
	op, err := m.runOp(OpCreate, id, name, func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
		return m.runCreate(ctx, e, plan, opID)
	})
	if err != nil {
		undoRules()
		drop()
		return nil, err
	}
	return op, nil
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
	case e.sb.Agent != agent || !sameKey(e.sb, mode, ws):
		return nil, newError(CodeConflict, "Use another name, or remove the sandbox: sandpit rm "+name,
			"the name %s is taken by a sandbox for another workspace or agent", name)
	case e.sb.Helper != nil:
		return nil, newError(CodeConflict, "Use another name.", "the name %s is taken by an MCP helper sandbox", name)
	case e.sb.Builder != nil:
		return nil, newError(CodeConflict, "Use another name.", "the name %s is taken by a builder sandbox", name)
	}
	return e, nil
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
		if xerr := m.addCloneRemote(ctx, snap); xerr != nil {
			return fail(xerr)
		}
	}
	var (
		tpl     *templates.Template
		release func()
		cp      *composed
		err     error
	)
	if p.kits != nil {
		// The composed image of the kits is the template.
		if cp, err = m.composeKits(ctx, e, p.kits, false, nil, progress); err != nil {
			return fail(err)
		}
		tpl, release = cp.tpl, cp.release
		p.tplRef = composedRef(cp)
	} else if tpl, release, err = m.resolveTemplate(ctx, e, p.tplRef, p.pull, progress); err != nil {
		return fail(err)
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
		ag = ag.WithLabels(tpl.Config.Labels)
	}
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
	// The custom secrets of the global scope. A client can also define
	// custom secrets of the sandbox scope while the create runs. The start
	// adds the bindings of later definitions.
	if m.custom != nil && !snap.NoCredentials {
		creds.EnsureCustom(m.customFor(snap.Helper))
	}
	var warnings []string
	if p.helper != nil {
		warnings = m.helperWarnings(&p.helper.info)
	}
	for _, s := range skipped {
		warnings = append(warnings, fmt.Sprintf("The template asks for the credential service %q, which this Sandpit version does not support.", s))
	}
	if w := copilotSecretWarning(m.sec, name, services); w != "" {
		warnings = append(warnings, w)
	}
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
	if err := m.setTemplateRules(name, rules); err != nil {
		warnings = append(warnings, "The network rules of the template are not valid, so the sandbox has no template rules: "+cleanText(err.Error(), maxErrText))
		rules = nil
	}
	if cp != nil {
		if err := m.createKits(ctx, e, snap, p.kits, cp); err != nil {
			return fail(err)
		}
	}
	m.mu.Lock()
	e.sb.Template = TemplateRef{Ref: p.tplRef, Digest: tpl.Digest}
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
	m.setState(e, StateStopped, "")
	m.runHooks(hookCreate, e)
	if p.start {
		if err := m.doStart(ctx, e, opID); err != nil {
			if p.move == nil && opCancelled(ctx) {
				return m.removeCancelled(e)
			}
			return m.answer(e), nil, err
		}
	}
	return m.answer(e), nil, nil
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
	start bool
}

// runReuse is the create operation for a sandbox that exists. It adds the
// network rules and publishes the ports that the sandbox does not have. A
// cancel stops the start, and the sandbox stays.
func (m *manager) runReuse(ctx context.Context, e *entry, add reuseAdds, opID string) (*Sandbox, *templates.Template, error) {
	if err := lockEntry(ctx, e); err != nil {
		return nil, nil, err
	}
	defer unlockEntry(e)
	if xerr := m.checkGone(e); xerr != nil {
		return nil, nil, xerr
	}
	sb, _ := m.snapshot(e)
	if _, xerr := m.addCreateRules(sb.Name, add.rules); xerr != nil {
		return sb, nil, xerr
	}
	if err := m.publishMissing(ctx, e, add.ports, add.start); err != nil {
		return m.answer(e), nil, err
	}
	if add.start {
		if err := m.doStart(ctx, e, opID); err != nil {
			if opCancelled(ctx) {
				m.update(e, func(s *Sandbox) {
					if s.State == StateError {
						s.State, s.Error, s.StartedAt = StateStopped, "", time.Time{}
					}
				})
			}
			return m.answer(e), nil, err
		}
	}
	return m.answer(e), nil, nil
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
		if w := m.removeCloneRemote(snap); w != "" {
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
	_ = m.setTemplateRules(name, nil)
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
	}
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(m.ctx), time.Minute)
	defer cancel()
	if drv != nil {
		if err := drv.Remove(ctx, id); err != nil {
			m.log.Warn("cannot remove the disk of a sandbox whose create failed", "sandbox", name, "err", err)
		}
	}
	_ = os.RemoveAll(m.paths.SandboxDataDir(id))
	_ = os.RemoveAll(m.paths.SandboxRuntimeDir(id))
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

// resolveTemplate finds a template in the store, or pulls it for the
// sandbox e. It holds the template (templates.Store.Acquire) until release
// runs, so that no removal deletes it before the sandbox records its
// digest. pull tells when it pulls.
func (m *manager) resolveTemplate(ctx context.Context, e *entry, ref string, pull PullPolicy, progress func(string)) (t *templates.Template, release func(), err error) {
	if m.tpl == nil {
		return nil, nil, newError(CodeUnavailable, "", "the template store is not available")
	}
	if _, _, official := officialtemplates.ParseRef(ref); pull != PullAlways || official {
		if t, release, err := m.tpl.Acquire(ctx, ref); err == nil {
			return t, release, nil
		}
	}
	if pull == PullNever {
		return nil, nil, newError(CodeNotFound, "Pull it first: sandpit template pull "+ref+". Or make the sandbox with no pull policy.",
			"the template %s is not on this host, and the pull policy is never", cleanText(ref, 256))
	}
	progress("pulling the template " + ref)
	pulled, err := m.pull(ctx, e, ref, progress)
	if err != nil {
		return nil, nil, err
	}
	// A removal can delete the template between the pull and Acquire.
	t, release, err = m.tpl.Acquire(ctx, pulled.Digest)
	if err != nil {
		return nil, nil, newError(CodeConflict, "Make the sandbox again.", "the template %s was removed while the sandbox was being made", cleanText(ref, 256))
	}
	return t, release, nil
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

// pull pulls a template. It stops after pullTimeout, because a registry
// can accept a connection and then send nothing. When e is not nil, a
// forced remove of e stops the pull, because the operation that pulls
// holds the operation lock of e.
//
// The pull makes the artefact that the backend of e starts a sandbox from
// (pullOptions).
func (m *manager) pull(ctx context.Context, e *entry, ref string, progress func(string)) (*templates.Template, error) {
	if xerr := refuseOfficialPull(ref, m.settings().BaseImage()); xerr != nil {
		return nil, xerr
	}
	cctx, done, ok := m.stopOnRemove(ctx, e)
	if !ok {
		return nil, newError(CodeUnavailable, "", "the pull of the template %s did not start: %v", ref, errPullRemoved)
	}
	defer done()
	pctx, cancel := context.WithTimeout(cctx, m.pullTimeout)
	defer cancel()
	t, err := m.tpl.PullWith(pctx, ref, m.pullOptions(ctx, e), progress)
	if err == nil {
		return t, nil
	}
	switch {
	case ctx.Err() != nil:
	case errors.Is(context.Cause(cctx), errPullRemoved):
		return nil, newError(CodeUnavailable, "", "the pull of the template %s stopped: %v", ref, errPullRemoved)
	case errors.Is(pctx.Err(), context.DeadlineExceeded):
		return nil, newError(CodeUnavailable, "Check the network and the registry, then try again: sandpit template pull "+ref,
			"the pull of the template %s did not finish in %s", ref, m.pullTimeout)
	}
	return nil, pullError(ref, err)
}

// pullError maps an error of a template pull.
func pullError(ref string, err error) *Error {
	var xerr *Error
	if errors.As(err, &xerr) && xerr.Code == CodeNotImplemented {
		// The error of a host with no backend (NoBackendError).
		return xerr
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return asError(err, CodeUnavailable)
	}
	if isDiskFull(err) || strings.Contains(err.Error(), syscall.ENOSPC.Error()) {
		// The unpack runs in a helper process, whose error is only text.
		return newError(CodeUnavailable, diskspace.Hint, "cannot pull the template %s: %s: %s", ref, diskspace.Message, cleanText(err.Error(), maxErrText))
	}
	msg := fmt.Sprintf("cannot pull the template %s: %s", ref, cleanText(err.Error(), maxErrText))
	hint := "Check the reference and the network, then try: sandpit template pull " + ref
	official := officialPullHint(ref)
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
	if e != nil {
		m.mu.Lock()
		name = e.sb.Backend
		m.mu.Unlock()
	} else {
		name = m.defaultBackend(ctx)
	}
	if b, ok := diskBuilder(m.drivers[name]); ok {
		return templates.PullOptions{NoRootfs: true, Disk: b}
	}
	return templates.PullOptions{}
}

// templateArtefact returns tpl with the artefact that drv starts the
// sandbox e from. A driver that uses a base disk gets the base disk:
// templates.Store.EnsureDisk makes it with the driver when the store has
// none. The other drivers get the unpacked root file system:
// templates.Store.EnsureRootfs unpacks it when the store has none, for
// example for a template that a microVM backend pulled. A forced remove
// of e stops the work. The caller holds the operation lock of e.
func (m *manager) templateArtefact(ctx context.Context, e *entry, drv backend.Driver, tpl *templates.Template, progress func(string)) (*templates.Template, error) {
	disk := usesBaseDisk(drv)
	if disk && tpl.BaseDisk != "" || !disk && tpl.RootfsDir != "" {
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
	if disk {
		t, err = m.tpl.EnsureDisk(cctx, tpl.Digest, b, progress)
	} else {
		t, err = m.tpl.EnsureRootfs(cctx, tpl.Digest, progress)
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
	}
	return nil, newError(CodeInternal, "Run: sandpit doctor",
		"cannot make %s of the template %s: %s", what, tpl.ID, cleanText(err.Error(), maxErrText))
}

// setBaseDisk gives spec the base disk of tpl when drv starts a sandbox
// from a base disk. The other drivers get no base disk.
func setBaseDisk(spec *backend.Spec, drv backend.Driver, tpl *templates.Template) {
	if usesBaseDisk(drv) {
		spec.Image.BaseDisk = tpl.BaseDisk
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

func lookupAgent(name string) (agents.Agent, *Error) {
	hint := "Use one of the agents: " + strings.Join(availableAgents(), ", ") + "."
	if name == "" {
		return agents.Agent{}, errInvalid(hint, "no agent; name the agent of the sandbox")
	}
	ag, ok := lookupBuiltinAgent(name)
	if !ok {
		if near := nearest.Matches(name, availableAgents()); len(near) > 0 {
			hint = "Did you mean " + strings.Join(near, " or ") + "? " + hint
		}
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
	}
	if r.DiskBytes == 0 {
		r.DiskBytes = int64(s.Resources.Disk)
		if r.DiskBytes <= 0 {
			r.DiskBytes = int64(def.Disk)
		}
	}
	return r, nil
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

// makeWorktree makes the Git worktree of a create request and returns it as
// the workspace. Before it runs git, it checks the repository
// configuration, and it checks the request with the folder that the
// worktree gets, so that a refused create leaves no worktree and no branch.
func (m *manager) makeWorktree(ctx context.Context, req CreateRequest, agent string, mode Mode, repo workspace.Info, extra []backend.Mount) (workspace.Info, *Error) {
	branch := req.Worktree
	const hint = "Check the branch name and the repository."
	if !plausibleBranch(branch) {
		return workspace.Info{}, errInvalid(hint, "invalid branch name %q", cleanText(branch, 128))
	}
	if xerr := checkWorktreeRepo(repo); xerr != nil {
		return workspace.Info{}, xerr
	}
	if xerr := m.precheckWorktree(req, agent, mode, repo, extra); xerr != nil {
		return workspace.Info{}, xerr
	}
	wctx, cancel := context.WithTimeout(ctx, worktreeLimit)
	p, err := m.createWorktree(wctx, repo.RealPath, branch)
	cancel()
	if err != nil {
		return workspace.Info{}, errInvalid(hint, "cannot make the worktree %q: %s",
			cleanText(branch, 128), cleanText(err.Error(), maxErrText))
	}
	ws, xerr := m.inspectWorkspace(p)
	if xerr != nil {
		return workspace.Info{}, xerr
	}
	// The error does not give the folder: the caller must not see it.
	if req.WorktreeAllowed != nil && !req.WorktreeAllowed(ws) {
		return workspace.Info{}, newError(CodeForbidden, "Use another branch, or remove the worktree of the branch with git worktree remove.",
			"the worktree of the branch %q is not in a folder that the request can use", cleanText(branch, 128))
	}
	return ws, nil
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
		if within(real, d) {
			return newError(CodeForbidden, "Use a folder outside the Sandpit folders.",
				"the folder %s is in the Sandpit folder %s, which a sandbox must not see", real, d)
		}
		if within(d, real) {
			return newError(CodeForbidden, "Use a folder that does not hold "+d+".",
				"the folder %s holds the Sandpit folder %s, which a sandbox must not see", real, d)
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

// checkMounts checks the extra mounts. The sources are host paths that
// exist; they become real paths.
func (m *manager) checkMounts(in []backend.Mount) ([]backend.Mount, *Error) {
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
		if !path.IsAbs(mt.Destination) {
			return nil, errInvalid("Give an absolute guest path.", "mount %d: the destination %q is not an absolute path", n, cleanText(mt.Destination, 256))
		}
		dst := path.Clean(mt.Destination)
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

// resolveShadows returns the guest paths of the shadow folders, sorted, so
// that a parent folder comes before its subfolders. A shadow folder is a
// path relative to the workspace, a guest path in the workspace, or a host
// path in the workspace. On Windows, a relative path can have
// backslashes.
func resolveShadows(in []string, ws workspace.Info) ([]string, *Error) {
	var out []string
	gws := guestPath(ws.Path)
	for _, s := range in {
		if s == "" || strings.IndexByte(s, 0) >= 0 {
			return nil, errInvalid("Give a path in the workspace, for example node_modules.", "bad shadow folder %q", cleanText(s, 256))
		}
		var guest string
		c := path.Clean(filepath.ToSlash(s))
		h := filepath.Clean(s)
		switch {
		case gws != "" && path.IsAbs(c) && strings.HasPrefix(c, gws+"/"):
			// A guest path. The guest is Linux, so the compare is case
			// sensitive, also on Windows, where within is not.
			guest = c
		case gws != "" && filepath.IsAbs(h) && within(h, ws.RealPath) && h != ws.RealPath:
			rel, _ := filepath.Rel(ws.RealPath, h)
			guest = path.Join(gws, filepath.ToSlash(rel))
		case gws != "" && filepath.IsAbs(h) && within(h, ws.Path) && h != ws.Path:
			rel, _ := filepath.Rel(ws.Path, h)
			guest = path.Join(gws, filepath.ToSlash(rel))
		case gws != "" && !path.IsAbs(c) && !filepath.IsAbs(h) && filepath.VolumeName(h) == "" &&
			c != "." && c != ".." && !strings.HasPrefix(c, "../"):
			guest = path.Join(gws, c)
		default:
			return nil, errInvalid("Give a path in the workspace, for example node_modules.",
				"the shadow folder %q is not in the workspace %s", cleanText(s, 256), ws.Path)
		}
		if slices.Contains(out, guest) {
			return nil, errInvalid("", "the shadow folder %s is in the list twice", guest)
		}
		out = append(out, guest)
	}
	sort.Strings(out)
	return out, nil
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
func (m *manager) findReuseLocked(agent string, mode Mode, ws workspace.Info, kr *kitRequest) *entry {
	var found []*entry
	for _, e := range m.byID {
		if e.gone || e.sb.State == StateRemoving || e.sb.Agent != agent || !sameKey(e.sb, mode, ws) || e.sb.Helper != nil || e.sb.Builder != nil {
			continue
		}
		if (kr == nil) != (e.sb.Kit == nil) || kr != nil && (e.kit == nil || !sameRefArgs(e.kit.Refs, kr.refs)) {
			continue
		}
		found = append(found, e)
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
	if m.byName[base] == nil {
		return base, nil
	}
	for range 32 {
		if n := withSuffix(base); m.byName[n] == nil {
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
func (m *manager) warnPluginGuest(e *entry, files []guestproto.AgentFile) {
	n := 0
	for _, f := range files {
		if f.NeedsFiles2() {
			n++
		}
	}
	if n == 0 {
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
			if !slices.Contains(features, guestproto.FeatureAgentFiles2) {
				m.log.Warn("the guest agent of the driver plug-in is too old for some agent files; it can refuse the agent files or write them at the wrong place",
					"sandbox", sb.Name, "backend", cleanText(sb.Backend, 64), "files", n)
			}
			return
		}
	})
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
