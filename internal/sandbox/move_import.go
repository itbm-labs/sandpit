package sandbox

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/agentdef"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/move"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/templates/layoutstage"
	"github.com/itbm-labs/sandpit/internal/templates/savelayer"
	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/internal/workspace"
)

const (
	// moveStagePrefix starts the name of each staging folder of a sandbox
	// import in paths.ImportDir.
	moveStagePrefix = "sandbox-"
	// The parts of a staging folder of a sandbox import.
	moveTemplateDir = "template"
	moveLayerFile   = "layer.tar"
	moveDiskFile    = "disk.img"
	// envLabelPrefix starts the keys of the labels of an environment file.
	// These labels do not move.
	envLabelPrefix = "io.sandpit.env."
	// envKitArgsLabel holds the version of the arguments of the kits in the
	// environment file (see envfile.LabelKitArgs).
	envKitArgsLabel = envLabelPrefix + "kit-args"
	// taskLabelPrefix starts the keys of the labels of a task (package
	// tasks). A copy of a sandbox of a task is not a part of the task.
	taskLabelPrefix = "io.sandpit.task"
	// maxMoveRules is the largest number of rules in a bundle.
	maxMoveRules = 1024
	// maxListed is the largest number of names in one warning.
	maxListed = 20
	// moveCreatedBy is the history entry of the layer of a moved sandbox.
	moveCreatedBy = "sandpit sandbox move"
	// maxMoveStream limits the bundle stream. The move.Reader applies the
	// real limits of each part, so this limit only stops a count that
	// never ends.
	maxMoveStream = 1 << 62
	// maxMoveHostPath is the longest host path of a bundle that a message
	// shows.
	maxMoveHostPath = 256
)

// errMoveTimeout is the cause of the context of a sandbox import that took
// longer than importTimeout.
var errMoveTimeout = errors.New("the sandbox import took too long")

// moveCreate is what an import or a fork gives to createWith: the parts of
// the new sandbox that a create request does not have.
type moveCreate struct {
	// id is the ID of the new sandbox. The import chooses it first,
	// because the template of the sandbox names it.
	id string
	// tplRef is the normal reference of the template. The template is in
	// the store, and the import holds a lease on it.
	tplRef string
	// workdir is the workdir of a mountless sandbox that was a sandbox in
	// clone mode, or "".
	workdir string
	// disk is the staged disk image, or "". The create moves it to
	// backend.DiskMover.DiskFile before it prepares the disk.
	disk string
	// digest is the manifest digest of the template that the import put
	// in the store, or "". runCreate refuses a template with another
	// digest: a disk image or a layer fits only its own template.
	digest string
	// kits tells that the sandbox has kits (move_kit.go). As at a create
	// with kits, only dockerd@1 turns the Docker Engine on, and the agent
	// labels of the image do not apply.
	kits bool
	// fork is what a fork adds, or nil (fork.go).
	fork *forkCreate
	// shadowDirs are the folders of the shadow folders on the disk image
	// (importSpec).
	shadowDirs []string

	// createWith sets e and plan. The import then holds the operation
	// lock of e, and it runs runCreate.
	e    *entry
	plan *createPlan
}

// hasKits tells that mv is the import of a kit sandbox. mv can be nil.
func (mv *moveCreate) hasKits() bool { return mv != nil && mv.kits }

// importSpec is the checked import of a manifest: the create request and
// the parts that the import adds.
type importSpec struct {
	req     CreateRequest
	workdir string
	// format is the form of the disk of the bundle.
	format string
	// digest is the manifest digest of the template, or "".
	digest string
	// needsTemplate is true when the store does not have the template.
	needsTemplate bool
	// imageBytes is the length of the disk image.
	imageBytes int64
	// prune are the entries that the first start removes from the review
	// overlay on the disk image.
	prune []guestproto.ReviewPrune
	rules []policy.Rule
	ports []portfwd.Mapping
	// from is the value of LabelMovedFrom.
	from string
	// kit is the checked kit extension, or nil for a sandbox with no
	// kits.
	kit *moveKitSpec
	// shadowDirs are the paths in the workspace of the folders shadow/<n>
	// of the disk image, by n. A path that starts with "/" is not in the
	// workspace, and the sandbox does not use its folder.
	shadowDirs []string
}

// movedShadowDirs returns the guest paths on the source host of the folders
// shadow/<n>, by n.
func movedShadowDirs(sb move.Sandbox) []string {
	if len(sb.ShadowDirs) > 0 {
		return sb.ShadowDirs
	}
	return sb.Shadows
}

// checkMovedShadowDirs checks the shadow folders of a manifest. The manifest
// comes from another host.
func checkMovedShadowDirs(sb move.Sandbox) *Error {
	seen := map[string]bool{}
	for _, d := range sb.ShadowDirs {
		if !isAbsClean(d) || seen[d] {
			return errInvalid("", "the manifest has a bad shadow folder %s", quoteKey(d))
		}
		seen[d] = true
	}
	if len(sb.ShadowDirs) > maxShadowDirs {
		return errInvalid("", "the manifest has %d shadow folders on the disk, and the limit is %d", len(sb.ShadowDirs), maxShadowDirs)
	}
	for _, s := range sb.Shadows {
		if len(seen) > 0 && !seen[s] {
			return errInvalid("", "the manifest has no folder on the disk for the shadow folder %s", quoteKey(s))
		}
	}
	return nil
}

// moveShadowDirs gives the new sandbox sb the folders of the shadow folders
// of mv. A path that starts with "/" stays as it is: no shadow folder of the
// sandbox has it, unless the workspace has the same path on both hosts.
func (mv *moveCreate) moveShadowDirs(sb *Sandbox) {
	if mv == nil || len(mv.shadowDirs) == 0 || len(sb.Shadows) == 0 {
		return
	}
	dirs := make([]string, 0, len(mv.shadowDirs))
	for _, d := range mv.shadowDirs {
		if !path.IsAbs(d) {
			d = path.Join(guestPath(sb.Workspace), d)
		}
		dirs = append(dirs, d)
	}
	for _, s := range sb.Shadows {
		if !slices.Contains(dirs, s) {
			return
		}
	}
	sb.ShadowDirs = dirs
}

// planner collects the problems and the warnings of an import plan.
type planner struct {
	p *ImportPlan
}

func (pl *planner) problem(code, hint, format string, args ...any) {
	pl.p.Problems = append(pl.p.Problems, ImportProblem{Code: code, Message: fmt.Sprintf(format, args...), Hint: hint})
}

func (pl *planner) warn(format string, args ...any) {
	pl.p.Warnings = append(pl.p.Warnings, fmt.Sprintf(format, args...))
}

// listNames returns the names as a list for a message: clean, at most
// maxListed of them, and the number of the others.
func listNames(names []string) string {
	var out []string
	for i, n := range names {
		if i == maxListed {
			out = append(out, fmt.Sprintf("and %d more", len(names)-maxListed))
			break
		}
		out = append(out, cleanText(n, 64))
	}
	return strings.Join(out, ", ")
}

// validDigest tells if d is a manifest digest: "sha256:" and 64 lower-case
// hex digits.
func validDigest(d string) bool {
	h, ok := strings.CutPrefix(d, "sha256:")
	return ok && len(h) == 64 && strings.Trim(h, "0123456789abcdef") == ""
}

// addSat adds sizes, and stops at the largest int64.
func addSat(n ...int64) int64 {
	var sum int64
	for _, v := range n {
		if v < 0 {
			continue
		}
		if sum > 1<<63-1-v {
			return 1<<63 - 1
		}
		sum += v
	}
	return sum
}

// checkImport makes the plan of the import of man with o, and the import
// spec when the plan has no problems. The error is for a request that the
// target refuses whatever the state of the host.
func (m *manager) checkImport(ctx context.Context, man *move.Manifest, o ImportOptions) (*ImportPlan, *importSpec, error) {
	if man == nil {
		return nil, nil, errInvalid("", "an import needs the manifest of the bundle")
	}
	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return nil, nil, errClosed()
	}
	if m.tpl == nil {
		return nil, nil, newError(CodeUnavailable, "", "the template store is not available")
	}
	pl := &planner{p: &ImportPlan{}}
	p := pl.p
	if err := man.Validate(); err != nil {
		if man.Format != move.Format {
			pl.problem(ProblemFormatUnknown, "Use the same version of Sandpit on the two hosts.",
				"the bundle has the format %s; this host reads %s", quoteKey(man.Format), move.Format)
			return p, nil, nil
		}
		return nil, nil, errInvalid("", "the manifest of the bundle is not valid: %s", cleanText(err.Error(), maxErrText))
	}
	var kitExt *move.KitExtension
	var agentExt *move.AgentExtension
	var access move.AccessExtension
	if ext := man.Extensions; ext != nil {
		kitExt, agentExt = ext.Kit, ext.Agent
		if ext.Access != nil {
			access = *ext.Access
		}
		if len(ext.Unknown) > 0 {
			pl.problem(ProblemFormatUnknown, "Use the same version of Sandpit on the two hosts.",
				"the bundle has data that this version of Sandpit cannot read: %s", listNames(ext.Unknown))
		}
	}
	if len(man.Rules) > maxMoveRules {
		return nil, nil, errInvalid("", "the bundle has %d rules; the limit is %d", len(man.Rules), maxMoveRules)
	}
	digest := man.Sandbox.Template.Digest
	if digest != "" && !validDigest(digest) {
		return nil, nil, errInvalid("", "the bundle has a template digest that is not valid")
	}
	s := m.settings()
	oc := m.orgConstraints()
	if oc.FailClosed() {
		return nil, nil, errOrgInvalid(oc)
	}

	// The name.
	name := o.Name
	if name == "" {
		name = man.Sandbox.Name
	}
	if err := validateName(name); err != nil {
		return nil, nil, errInvalid("Give another name with --name. Use 2 to 63 letters, digits, hyphens and periods.", "%v", err)
	}
	p.Name = name
	m.mu.Lock()
	taken := m.byName[name] != nil
	m.mu.Unlock()
	if taken {
		pl.problem(ProblemNameTaken, "Give another name with --name.", "the name %s is taken on this host", name)
	}

	// The agent and the mode.
	ag, agDef, agErr := m.resolveAgent(man.Sandbox.Agent)
	if agErr != nil {
		if a := man.Sandbox.Agent; agentdef.ValidName(a) && !m.agents.Has(a) {
			// The user of this host decides what an agent gets, so a
			// bundle does not carry the agent file.
			agErr.Hint = "If " + a + " is an agent of your own: " + addAgentHint(a)
		}
		pl.problem(ProblemAgentUnknown, agErr.Hint, "%s", agErr.Message)
	} else {
		checkMovedFile(pl, ag.Name, agentExt, agDef)
	}
	mode := Mode(man.Sandbox.Mode)
	workdir := ""
	if mode == ModeClone {
		mode = ModeMountless
		// The working directory must be a clean guest path with no
		// control characters.
		if wd := path.Clean(man.Sandbox.Workdir); path.IsAbs(wd) && wd == man.Sandbox.Workdir &&
			cleanText(wd, maxGuestPath) == wd && checkDestination(wd) == nil {
			workdir = wd
		}
		if workdir != "" {
			pl.warn("The sandbox was in clone mode. On this host it is a mountless sandbox: the clone stays on its disk at %s, with its history. "+
				"The Git remote to the repository of the source host does not work here.", workdir)
		} else {
			pl.warn("The sandbox was in clone mode. On this host it is a mountless sandbox: the clone stays on its disk, with its history.")
		}
	}
	p.Mode = mode
	if xerr := checkOrgMode(oc, mode); xerr != nil {
		return nil, nil, xerr
	}

	// The workspace.
	var ws workspace.Info
	switch {
	case mode == ModeDirect || mode == ModeReview:
		wsPath := o.Workspace
		if wsPath == "" {
			wsPath = man.Sandbox.Workspace
		}
		const hint = "Give the workspace on this host with --workspace PATH."
		if wsPath == "" || !filepath.IsAbs(wsPath) || strings.IndexByte(wsPath, 0) >= 0 {
			pl.problem(ProblemWorkspaceMissing, hint, "the workspace %s is not a path on this host", quoteKey(cleanText(wsPath, maxMoveHostPath)))
			break
		}
		if _, err := os.Stat(wsPath); err != nil {
			pl.problem(ProblemWorkspaceMissing, hint, "the workspace %s is not on this host", cleanText(wsPath, maxMoveHostPath))
			break
		}
		var xerr *Error
		if ws, xerr = m.inspectWorkspace(wsPath); xerr != nil {
			return nil, nil, xerr
		}
		if agErr == nil {
			m.mu.Lock()
			other := ""
			if e := m.findReuseLocked(ag.Name, mode, ws, nil); e != nil {
				other = e.sb.Name
			}
			m.mu.Unlock()
			if other != "" {
				pl.problem(ProblemWorkspaceInUse, "Remove that sandbox, or give another workspace with --workspace.",
					"sandbox %s of the agent %s uses the workspace %s", other, ag.Name, ws.Path)
			}
		}
	case o.Workspace != "":
		return nil, nil, errInvalid("Give --workspace only for a sandbox in the mode direct or review.", "a %s sandbox has no workspace", mode)
	}
	if man.ReviewChanges > 0 {
		pl.problem(ProblemReviewChanges, "Apply or discard the changes on the source host first: sandpit diff "+cleanText(man.Sandbox.Name, 64),
			"the sandbox has %s in review mode that are not applied", countChanges(man.ReviewChanges))
	}

	// The extra mounts.
	var extra []backend.Mount
	if o.DropMounts {
		if n := len(man.Sandbox.Mounts); n > 0 {
			pl.warn("The %d extra mounts of the sandbox are left out.", n)
		}
	} else {
		for i, mt := range man.Sandbox.Mounts {
			if mt.Review {
				continue
			}
			src := mt.Source
			_, err := os.Stat(src)
			if !filepath.IsAbs(src) || strings.IndexByte(src, 0) >= 0 || err != nil {
				pl.problem(ProblemMountMissing, "Make the folder on this host, or leave out the extra mounts with --drop-mounts.",
					"the source %s of mount %d is not on this host", quoteKey(cleanText(src, maxMoveHostPath)), i+1)
				continue
			}
			extra = append(extra, backend.Mount{Source: src, Destination: mt.Destination, ReadOnly: mt.ReadOnly})
		}
	}
	if _, xerr := m.checkMounts(extra, ""); xerr != nil {
		return nil, nil, xerr
	}
	if mode == ModeReview {
		if xerr := checkReviewMounts(extra); xerr != nil {
			return nil, nil, xerr
		}
	}
	if xerr := m.checkSensitive(CreateRequest{AllowSensitive: o.AllowSensitive}, ws.RealPath, extra); xerr != nil {
		pl.problem(ProblemSensitiveFolder, moveSensitiveHint, "%s", xerr.Message)
	}

	// The shadows: paths in the workspace of the source become
	// paths in the workspace of this host.
	var shadows, shadowDirs []string
	if mode == ModeDirect || mode == ModeReview {
		base := man.Sandbox.Workdir
		dropped := 0
		for _, sh := range man.Sandbox.Shadows {
			rel, ok := strings.CutPrefix(sh, base+"/")
			if base == "" || !ok || rel == "" {
				dropped++
				continue
			}
			if slices.Contains(man.Sandbox.ShadowFiles, sh) {
				rel += shadowFileSuffix
			}
			shadows = append(shadows, rel)
		}
		if xerr := checkMovedShadowDirs(man.Sandbox); xerr != nil {
			return nil, nil, xerr
		}
		for _, sh := range movedShadowDirs(man.Sandbox) {
			if rel, ok := strings.CutPrefix(sh, base+"/"); ok && base != "" && rel != "" {
				sh = rel
			}
			shadowDirs = append(shadowDirs, sh)
		}
		if dropped > 0 {
			pl.warn("%d shadow paths are not in the workspace, so they are left out.", dropped)
		}
		if ws.Path != "" {
			if _, xerr := resolveShadows(shadows, ws); xerr != nil {
				return nil, nil, xerr
			}
		}
	}

	// The start folder: a folder in the workspace of the source becomes the
	// same folder in the workspace of this host.
	startDir := movedStartDir(man.Sandbox)
	if man.Sandbox.StartDir != "" {
		var guestShadows []string
		for _, sh := range shadows {
			if !strings.HasSuffix(sh, shadowFileSuffix) {
				guestShadows = append(guestShadows, path.Join(guestPath(ws.Path), sh))
			}
		}
		xerr := checkStartDir(startDir)
		if xerr == nil && startDir != "" && (mode == ModeMountless || ws.Path != "") {
			_, xerr = resolveStartDir(startDir, mode, ws, extra, guestShadows)
		}
		if xerr != nil || startDir == "" {
			startDir = ""
			pl.warn("The agent started in the folder %s. This host does not have that folder, so the agent starts in the default folder.",
				cleanText(man.Sandbox.StartDir, 256))
		}
	}

	// The labels, the environment, the arguments and the SSH agent.
	labels := map[string]string{}
	envLabels := false
	for k, v := range man.Sandbox.Labels {
		if strings.HasPrefix(k, taskLabelPrefix) {
			continue
		}
		if strings.HasPrefix(k, envLabelPrefix) {
			envLabels = true
			continue
		}
		labels[k] = v
	}
	if envLabels {
		pl.warn("The labels of the environment file do not move. The sandbox is not part of an environment on this host.")
	}
	labels, xerr := checkLabels(labels)
	if xerr != nil {
		return nil, nil, xerr
	}
	accounts, xerr := m.checkAccounts(man.Sandbox.Accounts, false)
	if xerr != nil {
		return nil, nil, xerr
	}
	// An MCP helper and the sandbox of a personal setup never move.
	if xerr := checkReservedLabels(labels); xerr != nil {
		return nil, nil, xerr
	}
	env, xerr := checkEnv(man.Sandbox.Env)
	if xerr != nil {
		return nil, nil, xerr
	}
	args, xerr := checkArgs(man.Sandbox.AgentArgs)
	if xerr != nil {
		return nil, nil, xerr
	}
	var sshReq *SSHAgentConfig
	if c := man.Sandbox.SSHAgent; c != nil {
		sshReq = &SSHAgentConfig{Enabled: c.Enabled, Keys: slices.Clone(c.Keys), Confirm: c.Confirm}
	}
	sshCfg, xerr := checkSSHRequest(sshReq)
	if xerr != nil {
		return nil, nil, xerr
	}
	if xerr := checkOrgSSH(oc, sshCfg != nil && sshCfg.Enabled); xerr != nil {
		return nil, nil, xerr
	}
	var disp display.Size
	if d := man.Sandbox.Display; d != nil {
		disp = display.Size{Width: d.Width, Height: d.Height}
	}
	if disp, xerr = checkDisplayRequest(disp); xerr != nil {
		return nil, nil, xerr
	}
	if xerr := checkOrgDisplay(oc, !disp.IsZero()); xerr != nil {
		xerr.Hint = "Ask your administrator to allow the display on this host. A display is fixed at create, so the sandbox cannot move without it. Run: sandpit policy org show"
		return nil, nil, xerr
	}

	// The model server and the permission prompts.
	model, ask := movedAgent(agentExt)
	if agErr == nil {
		if xerr := checkMovedAgent(pl, ag, model, ask, kitExt != nil, s); xerr != nil {
			return nil, nil, xerr
		}
	}

	// The resources.
	mr := man.Sandbox.Resources
	res := backend.Resources{CPUs: mr.CPUs, MemoryBytes: mr.MemoryBytes, DiskBytes: mr.DiskBytes}
	if n := goruntime.NumCPU(); res.CPUs > n {
		pl.warn("The sandbox had %d CPUs. It gets %d, the number of CPUs of this host.", res.CPUs, n)
		res.CPUs = n
	}
	if n := hostMemory(); n > 0 && res.MemoryBytes > n {
		pl.warn("The sandbox had %s of memory. It gets %s, the memory of this host.", termtext.Size(res.MemoryBytes), termtext.Size(n))
		res.MemoryBytes = n
	}
	if _, xerr := resolveResources(res, s); xerr != nil {
		return nil, nil, xerr
	}

	// The backend and the form of the disk.
	beName := o.Backend
	if beName == "" && m.drivers[man.Source.Backend] != nil {
		beName = man.Source.Backend
	}
	resolved, drv, _, beErr := m.resolveBackend(ctx, beName, s)
	if beErr != nil {
		p.Backend = cleanText(m.backendName(ctx, beName, s), 64)
		pl.problem(ProblemBackendUnavailable, beErr.Hint, "%s", beErr.Message)
	} else {
		p.Backend = resolved
		_, diskMover := drv.(backend.DiskMover)
		switch {
		case diskMover && man.Disk.Has(move.DiskFormatImage) && man.Source.Arch == goruntime.GOARCH:
			p.DiskFormat = move.DiskFormatImage
		case man.Disk.Has(move.DiskFormatLayer):
			p.DiskFormat = move.DiskFormatLayer
		default:
			pl.problem(ProblemFormatUnknown, "Move the sandbox to a host with a microVM backend of the same architecture.",
				"the %s backend cannot read the disk of the bundle, which has only the form %s", resolved, strings.Join(man.Disk.Formats, " and "))
		}
	}
	if p.DiskFormat == move.DiskFormatLayer {
		if man.DockerData {
			pl.warn("The Docker data of the sandbox does not move. Docker in the sandbox starts with no images and no containers.")
		}
		if len(shadows) > 0 {
			pl.warn("The shadow folders and files start empty.")
		}
	}

	// The template.
	if digest != "" {
		if _, err := m.tpl.Get(digest); err != nil {
			p.NeedsTemplate = true
		}
	} else {
		p.NeedsTemplate = true
	}
	if man.Source.Arch != goruntime.GOARCH {
		pl.warn("The sandbox comes from a %s host, and this host is %s. The programs in the sandbox may not run here.",
			cleanText(man.Source.Arch, 32), goruntime.GOARCH)
	}

	// The free disk space: the staging folder, then the copy in the
	// template store, and a margin.
	tplBytes := int64(0)
	if p.NeedsTemplate {
		tplBytes = man.TemplateBytes
	}
	need := addSat(tplBytes, tplBytes, man.Disk.LayerBytes, importFreeMargin)
	if p.DiskFormat == move.DiskFormatLayer {
		need = addSat(need, man.Disk.LayerBytes)
	}
	dir := m.paths.ImportDir()
	free, err := m.diskFree(dir)
	if err != nil {
		dir = m.paths.DataDir
		free, err = m.diskFree(dir)
	}
	if err == nil && free < need {
		pl.problem(ProblemNoSpace, "Free some disk space, or remove the templates that no sandbox uses with: sandpit template rm",
			"not enough free disk space for the import: %s free in %s, %s needed", formatSize(free), dir, formatSize(need))
	}

	// The secrets, the rules, the ports and the MCP servers.
	for _, w := range m.secretWarnings(man) {
		pl.warn("%s", w)
	}
	rules, warnings := moveRules(man.Rules, name)
	for _, w := range warnings {
		pl.warn("%s", w)
	}
	ports := m.movePorts(man.Sandbox.Ports, pl)
	pl.warn("MCP servers of the sandbox scope do not move. If the sandbox had them, add them again on this host.")

	// The kits (move_kit.go).
	var kit *moveKitSpec
	if kitExt != nil {
		if kit, err = m.planKits(ctx, pl, kitExt, name, resolved); err != nil {
			return nil, nil, err
		}
	}

	p.OK = len(p.Problems) == 0
	if !p.OK {
		return p, nil, nil
	}
	from := "unknown"
	if validDaemonID(man.Source.DaemonID) {
		from = man.Source.DaemonID
	}
	if validateName(man.Sandbox.Name) == nil {
		from += "/" + man.Sandbox.Name
	} else {
		from += "/unknown"
	}
	var prune []guestproto.ReviewPrune
	if mode == ModeReview && p.DiskFormat == move.DiskFormatImage {
		prune = man.ReviewPrune
	}
	policy, idle := RestartPolicy(man.Sandbox.RestartPolicy), time.Duration(man.Sandbox.IdleTimeoutSeconds)*time.Second
	if man.Sandbox.IdleTimeoutSeconds > int64(MaxIdleTimeout/time.Second) {
		idle = MaxIdleTimeout + 1
	}
	if xerr := checkLifecycle(policy, idle, false); xerr != nil {
		pl.warn("The restart policy and the idle timeout are left out: %s.", xerr.Message)
		policy, idle = "", 0
	}
	spec := &importSpec{
		req: CreateRequest{
			Agent:     ag.Name,
			Name:      name,
			Workspace: ws.Path,
			Mode:      mode,
			Backend:   resolved,
			Resources: res,
			Mounts:    extra,
			Shadows:   shadows,
			Env:       env,
			AgentArgs: args,
			Start:     o.Start,
			SSHAgent:  sshCfg,
			Display:   disp,
			Labels:    labels,
			Accounts:  accounts,
			Workdir:   startDir,
			NoMCP:     access.NoMCP,
			Model:     model,
			Ask:       ask,

			NoCredentials:  access.NoCredentials,
			RestartPolicy:  policy,
			IdleTimeout:    idle,
			AllowSensitive: o.AllowSensitive,
		},
		shadowDirs:    shadowDirs,
		workdir:       workdir,
		format:        p.DiskFormat,
		digest:        digest,
		needsTemplate: p.NeedsTemplate,
		imageBytes:    man.Disk.ImageBytes,
		prune:         prune,
		rules:         rules,
		ports:         ports,
		from:          from,
		kit:           kit,
	}
	return p, spec, nil
}

// movedStartDir returns the start folder of a moved sandbox in the form of a
// create request: relative for a folder in the working folder of the
// source, else absolute. It is empty when the manifest has no valid path.
func movedStartDir(sb move.Sandbox) string {
	switch {
	case !isAbsClean(sb.StartDir):
		return ""
	case sb.Workdir == "" || !guestWithin(sb.StartDir, sb.Workdir):
		return sb.StartDir
	case sb.StartDir == sb.Workdir:
		return "."
	}
	return strings.TrimPrefix(strings.TrimPrefix(sb.StartDir, sb.Workdir), "/")
}

// secretWarnings returns the warnings about the secrets of the manifest:
// secret values never move.
func (m *manager) secretWarnings(man *move.Manifest) []string {
	var out []string
	globals := map[string]bool{}
	have := map[[2]string]bool{}
	if m.sec != nil {
		if list, err := m.sec.List(); err == nil {
			for _, en := range list {
				have[[2]string{en.Scope, en.Name}] = true
				if en.Scope == secrets.ScopeGlobal {
					globals[en.Name] = true
				}
			}
		}
	}
	var services, custom []string
	for _, s := range man.Services {
		if a := man.Sandbox.Accounts[s]; a != "" {
			if !have[[2]string{secrets.AccountScope(a), s}] {
				out = append(out, fmt.Sprintf("The sandbox uses the account %s for %s, and this host has no secret for it. Set it with: sandpit secret set %s --account %s", a, s, s, a))
			}
			continue
		}
		if !globals[s] {
			services = append(services, s)
		}
	}
	for _, c := range man.CustomSecrets {
		ok := false
		if m.custom != nil {
			_, ok = m.custom.Get(secrets.ScopeGlobal, c)
		}
		if !ok {
			custom = append(custom, c)
		}
	}
	if len(services) > 0 {
		out = append(out, "Secret values never move. These credential services have no global secret on this host: "+
			listNames(services)+". Set them with: sandpit secret set NAME")
	}
	if len(custom) > 0 {
		out = append(out, "These custom secrets of the sandbox are not defined on this host: "+listNames(custom)+".")
	}
	if len(man.SandboxSecrets) > 0 {
		out = append(out, "Secret values never move. Set the secrets of the sandbox scope again on this host: "+
			listNames(man.SandboxSecrets)+".")
	}
	return out
}

// moveRules converts the rules of the manifest into rules of the scope
// name. A rule of an environment file becomes a user rule. The engine
// gives each rule its ID. warnings tells about the rules that moveRules
// leaves out: the rules with another source, the groups that this version
// does not have, and the allow rules for localhost, which have no effect and
// which the engine refuses.
func moveRules(in []move.Rule, name string) (out []policy.Rule, warnings []string) {
	skipped, loopback := 0, 0
	var unknown []string
	for _, r := range in {
		src := policy.Source(r.Source)
		switch src {
		case policy.SourceEnv:
			src = policy.SourceUser
		case policy.SourceUser, policy.SourceApproval:
		default:
			skipped++
			continue
		}
		groups := slices.Clone(r.Groups)
		hosts := slices.Clone(r.Hosts)
		if policy.Kind(r.Kind) == policy.KindGroup {
			hosts = nil
			groups = slices.DeleteFunc(groups, func(g string) bool {
				if _, ok := policy.GroupByName(g); ok {
					return false
				}
				unknown = append(unknown, g)
				return true
			})
			if len(groups) == 0 {
				continue
			}
		} else if policy.Action(r.Decision) == policy.Allow {
			hosts = slices.DeleteFunc(hosts, func(h string) bool { return policy.CheckLoopbackHost(h) != nil })
			if len(hosts) == 0 {
				loopback++
				continue
			}
		}
		out = append(out, policy.Rule{
			Action:  policy.Action(r.Decision),
			Kind:    policy.Kind(r.Kind),
			Hosts:   hosts,
			Groups:  groups,
			Methods: slices.Clone(r.Methods),
			Paths:   slices.Clone(r.Paths),
			Sandbox: name,
			Source:  src,
		})
	}
	if skipped > 0 {
		warnings = append(warnings, fmt.Sprintf("%d rules of the sandbox have a source that does not move, so they are left out.", skipped))
	}
	if loopback > 0 {
		warnings = append(warnings, fmt.Sprintf("%d rules of the sandbox allow localhost, which is the sandbox itself. They have no effect, so they are left out.", loopback))
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		warnings = append(warnings, "This version of Sandpit does not have these groups of hosts, so the rules for them are left out: "+
			listNames(slices.Compact(unknown))+". Update Sandpit on this host, or allow the hosts with: sandpit policy allow network HOST --sandbox "+name)
	}
	return out, warnings
}

// movePorts converts the ports of the manifest. A port that is not valid
// on this host is left out with a warning. A port that another sandbox
// has gets a warning: the import does not publish it.
func (m *manager) movePorts(in []move.Port, pl *planner) []portfwd.Mapping {
	var out []portfwd.Mapping
	for i, pt := range in {
		mp := portfwd.Mapping{HostPort: uint16(pt.HostPort), GuestPort: uint16(pt.GuestPort), Protocol: pt.Protocol}
		if pt.HostIP != "" {
			ip, err := netip.ParseAddr(pt.HostIP)
			if err != nil {
				pl.warn("Port %d of the sandbox has a host address that is not valid, so it is left out.", i+1)
				continue
			}
			mp.HostIP = ip
		}
		v, err := mp.Validate()
		if err != nil {
			pl.warn("Port %d of the sandbox is left out: %s", i+1, cleanText(err.Error(), maxErrText))
			continue
		}
		if len(out) == portfwd.MaxMappings {
			pl.warn("The sandbox has more than %d ports. The others are left out.", portfwd.MaxMappings)
			break
		}
		if owner, ok := m.portReg.LookupOwner(v.HostIP, v.HostPort); ok {
			pl.warn("Sandbox %s publishes the host port %s. The import does not publish it again.", owner.Name, v.HostAddr())
		}
		out = append(out, v)
	}
	return out
}

// planError returns the error of a plan with problems, or nil.
func planError(p *ImportPlan) *Error {
	if len(p.Problems) == 0 {
		return nil
	}
	pr := p.Problems[0]
	code := CodeInvalid
	switch pr.Code {
	case ProblemNameTaken, ProblemWorkspaceInUse, ProblemReviewChanges:
		code = CodeConflict
	case ProblemBackendUnavailable, ProblemNoSpace:
		code = CodeUnavailable
	case ProblemKitMissing:
		code = CodeConflict
	case ProblemKitApprovalRequired, ProblemSensitiveFolder:
		code = CodeForbidden
	}
	msg := pr.Message
	if n := len(p.Problems) - 1; n == 1 {
		msg += " (and 1 more problem)"
	} else if n > 1 {
		msg += fmt.Sprintf(" (and %d more problems)", n)
	}
	out := &Error{Code: code, Message: msg, Hint: pr.Hint}
	switch pr.Code {
	case ProblemKitApprovalRequired:
		out.Reason = ReasonKitApprovalRequired
	case ProblemSensitiveFolder:
		out.Reason = ReasonSensitiveFolder
	}
	return out
}

// moveStaged is the staged content of a bundle.
type moveStaged struct {
	// template is the folder of the template layout, or "".
	template string
	// digest is the manifest digest of the staged template.
	digest string
	// layer is the layer file, or "".
	layer string
	// disk is the disk image, or "".
	disk string
}

func (m *manager) importSandbox(ctx context.Context, r io.Reader, o ImportOptions) (*Operation, error) {
	if m.tpl == nil {
		return nil, newError(CodeUnavailable, "", "the template store is not available")
	}
	if r == nil {
		return nil, errInvalid("", "an import needs the stream of a move bundle")
	}
	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return nil, errClosed()
	}
	dir := m.paths.ImportDir()
	stage, release, xerr := m.newMoveStage(dir)
	if xerr != nil {
		return nil, xerr
	}
	started := false
	unhold := func() {} // the hold of the template that the store has
	done := func() {
		m.removeMoveStage(stage)
		unhold()
		release()
	}
	defer func() {
		if !started {
			done()
		}
	}()
	if xerr := m.moveSpace(dir, importFreeMargin); xerr != nil {
		return nil, xerr
	}
	body := &importReader{ctx: ctx, r: r, limit: maxMoveStream, next: importCheckStep,
		space: func() *Error { return m.moveSpace(dir, importFreeMargin) }}
	mr := move.NewReader(body, move.DefaultLimits())
	first, err := mr.Next()
	if err != nil {
		return nil, moveStageError(err, body)
	}
	plan, spec, err := m.checkImport(ctx, first.Manifest, o)
	if err != nil {
		return nil, err
	}
	if xerr := planError(plan); xerr != nil {
		return nil, xerr
	}
	if !spec.needsTemplate {
		// The import does not read the template of the bundle, and a bundle
		// can come for a long time. The remove of the last sandbox that uses
		// the template must not remove it before the import uses it.
		_, free, err := m.tpl.Acquire(ctx, spec.digest)
		switch {
		case err == nil:
			unhold = free
		case errors.Is(err, templates.ErrNotFound):
			spec.needsTemplate = true // removed after checkImport
		default:
			return nil, asError(err, CodeInternal)
		}
	}
	st, err := stageBundle(ctx, stage, mr, spec)
	if err != nil {
		return nil, moveStageError(err, body)
	}
	// The template store copies the template and the layer.
	if xerr := m.moveSpace(dir, addSat(body.n, importFreeMargin)); xerr != nil {
		return nil, xerr
	}
	name := spec.req.Name
	op, err := m.runOp(OpSandboxImport, name, name, func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
		defer done()
		return m.runImport(ctx, opID, spec, st)
	})
	if err != nil {
		return nil, err
	}
	started = true
	return op, nil
}

// stageBundle writes the parts of the bundle after the manifest into the
// empty staging folder stage: the template layout through layoutstage,
// the layer as a new tar stream, and the disk image as a sparse file. It
// reads the bundle to its end.
func stageBundle(ctx context.Context, stage string, mr *move.Reader, spec *importSpec) (*moveStaged, error) {
	st := &moveStaged{}
	var (
		stager *layoutstage.Stager
		layerF *os.File
		layerW *firstErrWriter
		tw     *tar.Writer
		diskF  *os.File
	)
	defer func() {
		if stager != nil {
			stager.Close()
		}
		if layerF != nil {
			layerF.Close()
		}
		if diskF != nil {
			diskF.Close()
		}
	}()
	formatErr := func(got string) error {
		return errInvalid("Export the sandbox again with the form of the import plan.",
			"the bundle has the disk form %s, but the import needs %s", got, spec.format)
	}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		part, err := mr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		switch part.Kind {
		case move.PartTemplate:
			if !spec.needsTemplate {
				// The store has the template: the reader skips the data.
				continue
			}
			if stager == nil {
				st.template = filepath.Join(stage, moveTemplateDir)
				if err := os.Mkdir(st.template, 0o700); err != nil {
					return nil, err
				}
				if stager, err = layoutstage.NewStager(st.template, layoutstage.Options{}); err != nil {
					return nil, err
				}
			}
			if err := stager.Add(part.Name, part.Size, part.Data); err != nil {
				return nil, err
			}
		case move.PartRootfs:
			if spec.format != move.DiskFormatLayer {
				return nil, formatErr(move.DiskFormatLayer)
			}
			if tw == nil {
				if layerF, err = createStaged(filepath.Join(stage, moveLayerFile)); err != nil {
					return nil, err
				}
				st.layer = layerF.Name()
				layerW = &firstErrWriter{w: layerF}
				tw = tar.NewWriter(layerW)
			}
			if err := tw.WriteHeader(part.Header); err != nil {
				if layerW.err != nil {
					return nil, layerW.err
				}
				// The text of the error can hold guest names. Do not show it.
				return nil, errInvalid("Export the sandbox again.",
					"the layer entry number %d has a header that Sandpit cannot write", layerW.entries+1)
			}
			layerW.entries++
			if part.Header.Typeflag == tar.TypeReg {
				if _, err := io.CopyN(tw, part.Data, part.Size); err != nil {
					return nil, err
				}
			}
		case move.PartDisk:
			if spec.format != move.DiskFormatImage {
				return nil, formatErr(move.DiskFormatImage)
			}
			if diskF == nil {
				if diskF, err = move.CreateSparse(filepath.Join(stage, moveDiskFile), spec.imageBytes); err != nil {
					return nil, err
				}
				st.disk = diskF.Name()
			}
			if err := move.WriteSparse(diskF, part.Offset, part.Data, part.Size); err != nil {
				return nil, err
			}
		}
	}
	end := mr.End()
	switch {
	case end == nil || end.DiskFormat == "":
		return nil, errInvalid("Export the sandbox again.", "the bundle has no disk")
	case end.DiskFormat != spec.format:
		return nil, formatErr(end.DiskFormat)
	}
	// A layer or a disk with no data has no part.
	if spec.format == move.DiskFormatLayer && tw == nil {
		var err error
		if layerF, err = createStaged(filepath.Join(stage, moveLayerFile)); err != nil {
			return nil, err
		}
		st.layer = layerF.Name()
		layerW = &firstErrWriter{w: layerF}
		tw = tar.NewWriter(layerW)
	}
	if tw != nil {
		if err := tw.Close(); err != nil {
			return nil, err
		}
		if err := layerF.Close(); err != nil {
			layerF = nil
			return nil, err
		}
		layerF = nil
	}
	if spec.format == move.DiskFormatImage && diskF == nil {
		var err error
		if diskF, err = move.CreateSparse(filepath.Join(stage, moveDiskFile), spec.imageBytes); err != nil {
			return nil, err
		}
		st.disk = diskF.Name()
	}
	if diskF != nil {
		err := diskF.Sync()
		if cerr := diskF.Close(); err == nil {
			err = cerr
		}
		diskF = nil
		if err != nil {
			return nil, err
		}
	}
	if spec.needsTemplate {
		if stager == nil {
			return nil, errInvalid("Export the sandbox again with its template.", "the bundle has no template, and this host does not have it")
		}
		d, err := stager.Finish()
		stager = nil
		if err != nil {
			return nil, err
		}
		if spec.digest != "" && d != spec.digest {
			return nil, errInvalid("Export the sandbox again.", "the template of the bundle is not the template that the manifest names")
		}
		if _, err := checkStagedLayout(st.template); err != nil {
			return nil, err
		}
		st.digest = d
	}
	return st, nil
}

// createStaged makes a new file in a staging folder for writing.
func createStaged(p string) (*os.File, error) {
	return os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
}

// moveStageError maps an error of the request phase of a sandbox import.
// An error of the stream reader comes first. The text of an error of the
// client stream is not shown.
func moveStageError(err error, body *importReader) *Error {
	var xerr *Error
	if berr := body.err; berr != nil {
		switch {
		case errors.As(berr, &xerr):
			// The check of the free disk space.
			return xerr
		case errors.Is(berr, context.Canceled), errors.Is(berr, context.DeadlineExceeded):
			return newError(CodeUnavailable, "Try again.", "the read of the bundle stream stopped")
		}
		return newError(CodeUnavailable, "Try again.", "the read of the bundle stream failed")
	}
	const hint = "Export the sandbox again, and send the whole bundle."
	switch {
	case errors.As(err, &xerr):
		return xerr
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return newError(CodeUnavailable, "Try again.", "the read of the bundle stream stopped")
	case isDiskFull(err):
		return newError(CodeUnavailable, "Free some disk space, or remove the templates that no sandbox uses with: sandpit template rm",
			"not enough free disk space for the sandbox import")
	case errors.Is(err, move.ErrFormat), errors.Is(err, move.ErrLimit), errors.Is(err, move.ErrTruncated),
		errors.Is(err, layoutstage.ErrInvalid), errors.Is(err, layoutstage.ErrLimit):
		return errInvalid(hint, "%s", cleanText(err.Error(), maxErrText))
	}
	return newError(CodeInternal, "", "cannot stage the sandbox import: %s", cleanText(err.Error(), maxErrText))
}

// newMoveStage makes a new staging folder of a sandbox import in dir, and
// records it in importStages. A sandbox import counts towards the limit
// of the template imports. release frees its place; call it after the
// folder is removed. Before it makes the folder, it removes the sandbox
// staging folders in dir that no import of this process uses.
func (m *manager) newMoveStage(dir string) (stage string, release func(), xerr *Error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, newError(CodeInternal, "", "cannot make the import folder: %s", cleanText(err.Error(), maxErrText))
	}
	importStages.Lock()
	n := 0
	for p := range importStages.m {
		if filepath.Dir(p) == dir {
			n++
		}
	}
	if n >= maxImportStages {
		importStages.Unlock()
		return "", nil, newError(CodeUnavailable, "Wait for an import to end, then try again.",
			"%d imports run; the limit is %d", n, maxImportStages)
	}
	var stale []string
	if ents, err := os.ReadDir(dir); err == nil {
		for _, en := range ents {
			p := filepath.Join(dir, en.Name())
			if strings.HasPrefix(en.Name(), moveStagePrefix) && !importStages.m[p] {
				stale = append(stale, p)
			}
		}
	}
	stage, err := os.MkdirTemp(dir, moveStagePrefix)
	if err == nil {
		importStages.m[stage] = true
	}
	importStages.Unlock()
	for _, p := range stale {
		m.removeMoveStage(p)
	}
	if err != nil {
		return "", nil, newError(CodeInternal, "", "cannot make the import folder: %s", cleanText(err.Error(), maxErrText))
	}
	release = sync.OnceFunc(func() {
		importStages.Lock()
		delete(importStages.m, stage)
		importStages.Unlock()
	})
	return stage, release, nil
}

// removeMoveStage removes a staging folder of an import. The manager made
// the folder, and the files in it have names that the manager chose or
// checked.
func (m *manager) removeMoveStage(stage string) {
	if err := os.RemoveAll(stage); err != nil {
		m.log.Warn("cannot remove the staging folder of an import", "dir", stage, "err", cleanText(err.Error(), maxErrText))
	}
}

// cleanImportDir removes each entry of paths.ImportDir that no import of
// this process uses: the staging folders of the template and sandbox
// imports that a daemon left when it stopped during the import. The
// manager runs it when it starts.
func (m *manager) cleanImportDir() {
	dir := m.paths.ImportDir()
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	importStages.Lock()
	var stale []string
	for _, en := range ents {
		if p := filepath.Join(dir, en.Name()); !importStages.m[p] {
			stale = append(stale, p)
		}
	}
	importStages.Unlock()
	for _, p := range stale {
		m.removeMoveStage(p)
	}
	if len(stale) > 0 {
		m.log.Info("removed the staging folders of imports that did not finish", "count", len(stale))
	}
}

// moveSpace checks that dir has need bytes of free disk space. When the
// free space is not known, the import goes on.
func (m *manager) moveSpace(dir string, need int64) *Error {
	free, err := m.diskFree(dir)
	if err != nil || free >= need {
		return nil
	}
	return newError(CodeUnavailable, "Free some disk space, or remove the templates that no sandbox uses with: sandpit template rm",
		"not enough free disk space for the sandbox import: %s free in %s, %s needed", formatSize(free), dir, formatSize(need))
}

// moveArtefacts returns the artefacts of a template for the backend name,
// as pullOptions does for a sandbox of that backend.
func (m *manager) moveArtefacts(name string) templates.PullOptions {
	if b, ok := diskBuilder(m.drivers[name]); ok {
		return templates.PullOptions{NoRootfs: true, Disk: b}
	}
	return templates.PullOptions{}
}

// runImport is the work of an operation of the kind OpSandboxImport. It
// makes the sandbox from the staged bundle st. See the section "Sandbox
// move" in move.go.
func (m *manager) runImport(ctx context.Context, opID string, spec *importSpec, st *moveStaged) (*Sandbox, *templates.Template, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, importTimeout, errMoveTimeout)
	defer cancel()
	name := spec.req.Name
	progress := m.progress(opID, name)

	// The ID first: the reference and the labels of the template name it.
	m.mu.Lock()
	id := m.allocIDLocked()
	m.mu.Unlock()
	ownRef, err := templates.NormaliseRef(movedRef(name, "", id))
	if err != nil {
		return nil, nil, newError(CodeInternal, "", "cannot make the template reference of sandbox %s: %s", name, cleanText(err.Error(), maxErrText))
	}
	tplRef := ownRef
	if spec.format == move.DiskFormatImage && !spec.needsTemplate {
		// The disk image needs the base disk of the same template.
		t, err := m.tpl.Get(spec.digest)
		if err != nil {
			return nil, nil, newError(CodeConflict, "Import the sandbox again.", "the template of the sandbox was removed from this host during the import")
		}
		tplRef = t.Ref
	}
	mv := &moveCreate{id: id, tplRef: tplRef, workdir: spec.workdir, disk: st.disk, kits: spec.kit != nil, shadowDirs: spec.shadowDirs}
	if _, err := m.createWith(ctx, spec.req, mv); err != nil {
		return nil, nil, err
	}
	e := mv.e
	if e == nil {
		return nil, nil, newError(CodeInternal, "", "the import of sandbox %s made no sandbox", name)
	}
	// The import holds the operation lock of e now. Up to runCreate, a
	// failure removes the sandbox here.
	locked := true
	unlock := func() {
		if locked {
			locked = false
			unlockEntry(e)
		}
	}
	defer unlock()
	var made []string
	fail := func(err error) (*Sandbox, *templates.Template, error) {
		m.rollback(e, mv.plan.drv, err)
		unlock()
		m.removeImported(made)
		return nil, nil, err
	}
	m.publishState(id, name, string(StateCreating), "")
	if len(spec.prune) > 0 {
		if err := m.keepMovedPrune(e, spec.prune); err != nil {
			return fail(newError(CodeInternal, "", "cannot write the review state of sandbox %s: %s", name, cleanText(err.Error(), maxErrText)))
		}
	}
	cctx, done, ok := m.stopOnRemove(ctx, e)
	if !ok {
		return fail(newError(CodeConflict, "", "sandbox %s is being removed", name))
	}
	// The kits first: the import asks for their approval before it copies
	// the template.
	var cp *composed
	if spec.kit != nil {
		if cp, err = m.composeMovedKits(cctx, e, spec.kit, progress); err != nil {
			done()
			return fail(err)
		}
	}
	tpl, release, made, err := m.importTemplates(cctx, spec, st, id, ownRef, progress)
	done()
	if err != nil {
		return fail(err)
	}
	// A reference can move to another template before runCreate finds it
	// by the reference, for example after a pull.
	mv.digest = tpl.Digest
	var warnings []string
	w, err := m.addMovedRules(name, spec.rules)
	if err != nil {
		release()
		return fail(err)
	}
	warnings = append(warnings, w...)
	for _, p := range spec.ports {
		if _, err := m.publishPortMapping(ctx, id, p, publishOptions{}); err != nil {
			warnings = append(warnings, fmt.Sprintf("The port %s is not published: %s", p.HostAddr(), asError(err, CodeInternal).Message))
		}
	}
	if len(warnings) > 0 {
		m.mu.Lock()
		e.sb.Warnings = append(e.sb.Warnings, warnings...)
		m.mu.Unlock()
	}
	if cp != nil {
		// After the ports: a guest port of port@1 that the sandbox
		// publishes already keeps its host port (kit_ports.go).
		if err := m.createMovedKits(ctx, e, spec.kit, cp); err != nil {
			release()
			return fail(err)
		}
	}
	// runCreate releases the operation lock, and removes the sandbox when
	// it fails.
	locked = false
	sb, _, err := m.runCreate(ctx, e, mv.plan, opID)
	release()
	if err != nil && sb == nil {
		m.removeImported(made)
		return nil, nil, err
	}
	kitCount := 0
	if spec.kit != nil {
		kitCount = len(spec.kit.refs)
	}
	m.log.Info("sandbox imported", "sandbox", name, "id", id, "disk", spec.format, "template", tpl.ID, "kits", kitCount)
	return sb, nil, err
}

// keepMovedPrune sets the review state of the new sandbox e, so that its
// first start removes the entries of list from the overlay on the moved
// disk image. The file keeps the state when the daemon restarts first.
func (m *manager) keepMovedPrune(e *entry, list []guestproto.ReviewPrune) error {
	st := review.PrunedState(list, time.Now().UTC())
	m.mu.Lock()
	e.review = st
	e.sb.Review = reviewSummary(st)
	id := e.sb.ID
	m.mu.Unlock()
	if err := m.save(e); err != nil { // makes the data folder
		return err
	}
	return m.saveReview(id, st)
}

// importTemplates imports the staged template, and in layer mode commits
// the layer on it. It returns the template of the new sandbox, with a
// lease that release ends, and the references of the templates that it
// made, which a failure removes.
func (m *manager) importTemplates(ctx context.Context, spec *importSpec, st *moveStaged, id, ownRef string,
	progress func(string)) (tpl *templates.Template, release func(), made []string, err error) {
	name := spec.req.Name
	arts := m.moveArtefacts(spec.req.Backend)
	key := spec.digest
	baseRef := ""
	if st.template != "" {
		ref := ownRef
		if spec.format == move.DiskFormatLayer {
			// The base of the commit, only for this import.
			if ref, err = templates.NormaliseRef(movedRef(name, "-base", id)); err != nil {
				return nil, nil, nil, newError(CodeInternal, "", "cannot make the template reference of sandbox %s: %s", name, cleanText(err.Error(), maxErrText))
			}
			baseRef = ref
		}
		progress("importing the template of the sandbox")
		t, err := m.tpl.Import(ctx, templates.ImportOptions{Source: "oci-layout:" + st.template, Refs: []string{ref}, Artefacts: arts}, progress)
		if err != nil {
			return nil, nil, nil, moveTemplateError(ctx, err)
		}
		if t.IsKit() {
			// The store keeps an OCI layout with a kit descriptor as a
			// kit. The template of a sandbox is never a kit.
			if err := m.tpl.RemoveKit(ref, m.digestInUse); err != nil {
				m.log.Warn("cannot remove the kit of a sandbox bundle", "ref", ref, "err", cleanText(err.Error(), maxErrText))
			}
			return nil, nil, nil, errInvalid("Export the sandbox again.", "the template of the bundle is a kit, not the image of a sandbox")
		}
		made = append(made, ref)
		key = t.Digest
	}
	if spec.format == move.DiskFormatLayer {
		progress("adding the changes of the sandbox to its template")
		t, err := m.commitMoved(ctx, spec, st.layer, key, ownRef, id, arts, progress)
		if baseRef != "" {
			// The new template lists the blobs of the base, so the base
			// can go.
			m.removeImported([]string{baseRef})
			made = slices.DeleteFunc(made, func(r string) bool { return r == baseRef })
		}
		if err != nil {
			return nil, nil, made, err
		}
		made = append(made, ownRef)
		key = t.Digest
	}
	t, release, err := m.tpl.Acquire(ctx, key)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, made, moveTemplateError(ctx, ctx.Err())
		}
		return nil, nil, made, newError(CodeConflict, "Import the sandbox again.", "the template of the sandbox was removed from this host during the import")
	}
	return t, release, made, nil
}

// commitMoved filters the staged layer again and commits it on the base
// template, as the template ref with the labels of a moved sandbox.
func (m *manager) commitMoved(ctx context.Context, spec *importSpec, layer, base, ref, id string,
	arts templates.PullOptions, progress func(string)) (*templates.Template, error) {
	f, err := os.Open(layer)
	if err != nil {
		return nil, newError(CodeInternal, "", "cannot read the staged layer: %s", cleanText(err.Error(), maxErrText))
	}
	defer f.Close()
	var exclude []string
	for _, p := range saveSystemPaths {
		exclude = append(exclude, path.Clean(p))
	}
	slices.Sort(exclude)
	exclude = slices.Compact(exclude)
	fo := savelayer.Options{Exclude: exclude, MaxBytes: savelayer.DefaultMaxBytes, MaxEntries: savelayer.DefaultMaxEntries}
	r := runSavePipeline(ctx, saveSteps{
		export: func(ctx context.Context, w io.Writer) (backend.ExportStats, error) {
			_, err := io.Copy(w, ctxReader{ctx: ctx, r: f})
			return backend.ExportStats{}, err
		},
		filter: func(ctx context.Context, r io.Reader, w io.Writer) (savelayer.Result, error) {
			return savelayer.Filter(ctx, r, w, fo)
		},
		commit: func(ctx context.Context, layer io.Reader) (*templates.Template, error) {
			return m.tpl.Commit(ctx, templates.CommitOptions{
				Base:      base,
				Ref:       ref,
				Layer:     layer,
				Labels:    map[string]string{LabelMovedSandbox: id, LabelMovedFrom: spec.from},
				CreatedBy: moveCreatedBy,
				Artefacts: arts,
			}, progress)
		},
	})
	if r.commitErr == nil && r.tpl != nil {
		return r.tpl, nil
	}
	switch {
	case ctx.Err() != nil:
		return nil, moveTemplateError(ctx, ctx.Err())
	case r.filterErr != nil && !errors.Is(r.filterErr, errSaveStep):
		msg := cleanText(r.filterErr.Error(), maxErrText)
		if errors.Is(r.filterErr, savelayer.ErrLimit) || errors.Is(r.filterErr, savelayer.ErrInvalid) {
			return nil, errInvalid("Export the sandbox again.", "the layer of the bundle is not valid: %s", msg)
		}
		return nil, newError(CodeInternal, "", "cannot read the layer of the bundle: %s", msg)
	case r.exportErr != nil && !r.exportStopped && !errors.Is(r.exportErr, errSaveStep):
		return nil, newError(CodeInternal, "", "cannot read the staged layer: %s", cleanText(r.exportErr.Error(), maxErrText))
	case r.commitErr != nil && !errors.Is(r.commitErr, errSaveStep):
		if errors.Is(r.commitErr, templates.ErrNotFound) {
			return nil, newError(CodeConflict, "Import the sandbox again.", "the template of the sandbox was removed from this host during the import")
		}
		return nil, moveTemplateError(ctx, r.commitErr)
	}
	return nil, newError(CodeInternal, "", "cannot add the changes of sandbox %s to its template", spec.req.Name)
}

// ctxReader stops reading when its context ends.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// moveTemplateError maps an error of the template store in an import.
func moveTemplateError(ctx context.Context, err error) *Error {
	switch {
	case errors.Is(context.Cause(ctx), errMoveTimeout):
		return newError(CodeUnavailable, "Try again.", "the sandbox import did not finish in %s", importTimeout)
	case errors.Is(context.Cause(ctx), errPullRemoved):
		return newError(CodeConflict, "", "the import stopped: %v", errPullRemoved)
	case ctx.Err() != nil:
		return asError(ctx.Err(), CodeUnavailable)
	case isDiskFull(err):
		return diskFullError("for the sandbox import", err)
	}
	return newError(CodeInternal, "", "cannot keep the template of the imported sandbox: %s", cleanText(err.Error(), maxErrText))
}

// removeImported removes the templates that an import made, by their
// references. A template that another reference names keeps that
// reference.
func (m *manager) removeImported(refs []string) {
	for _, ref := range refs {
		err := m.tpl.Remove(ref, m.digestInUse)
		if err != nil && !errors.Is(err, templates.ErrNotFound) {
			m.log.Warn("cannot remove a template of a sandbox import", "ref", ref, "err", cleanText(err.Error(), maxErrText))
		}
	}
}

// addMovedRules adds the rules of a moved sandbox. A deny rule that the
// engine refuses stops the import, so that the sandbox never runs with
// fewer limits than on the source. An allow rule that the engine refuses
// gives a warning.
func (m *manager) addMovedRules(name string, rules []policy.Rule) ([]string, error) {
	if m.pol == nil || len(rules) == 0 {
		return nil, nil
	}
	var warnings []string
	for _, r := range rules {
		hosts := cleanText(strings.Join(r.Hosts, ", "), 128)
		if _, err := m.pol.AddRule(r); err != nil {
			msg := cleanText(err.Error(), maxErrText)
			if r.Action == policy.Deny {
				return nil, newError(CodeConflict, "Correct the rules on the source host, then move the sandbox again.",
					"cannot add the deny rule for %s of sandbox %s: %s", hosts, name, msg)
			}
			warnings = append(warnings, fmt.Sprintf("The allow rule for %s is left out: %s", hosts, msg))
		}
	}
	return warnings, nil
}

// checkMoveLocked checks the new sandbox of an import or a fork in
// createWith: the name and the ID must be free, and no sandbox of the agent
// may use the workspace of an import. An import and a fork never use a
// sandbox that exists. The caller holds m.mu.
func (m *manager) checkMoveLocked(mv *moveCreate, name, agent string, mode Mode, ws workspace.Info) *Error {
	if e := m.byName[name]; e != nil {
		if mv.fork != nil {
			return errForkName(name)
		}
		return newError(CodeConflict, "Give another name with --name.", "the name %s is taken on this host", name)
	}
	if m.byID[mv.id] != nil {
		return newError(CodeConflict, "Try again.", "the sandbox ID %s is taken", mv.id)
	}
	if mv.fork != nil {
		// A fork can share the workspace with its source.
		return nil
	}
	if mode == ModeDirect || mode == ModeReview {
		if e := m.findReuseLocked(agent, mode, ws, nil); e != nil {
			return newError(CodeConflict, "Remove that sandbox, or give another workspace with --workspace.",
				"sandbox %s of the agent %s uses the workspace %s", e.sb.Name, agent, ws.Path)
		}
	}
	return nil
}

// placeMovedDisk moves the staged disk image of an import to the disk file
// of the sandbox id, before the driver prepares the disk. A rename works
// on one file system; else it copies the blocks that hold data.
func placeMovedDisk(drv backend.Driver, id, staged string) error {
	dm, ok := drv.(backend.DiskMover)
	if !ok {
		return fmt.Errorf("the %s backend has no disk image", drv.Name())
	}
	dst, err := dm.DiskFile(id)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	if _, err := os.Lstat(dst); err == nil {
		return errors.New("the sandbox has a disk image already")
	}
	if err := os.Rename(staged, dst); err == nil {
		return nil
	}
	return copySparse(staged, dst)
}

// copySparse copies the disk image src to the new file dst, and writes
// only the blocks that hold data.
func copySparse(src, dst string) (err error) {
	in, err := openDiskImage(src)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	out, err := move.CreateSparse(dst, fi.Size())
	if err != nil {
		return err
	}
	defer func() {
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(dst)
		}
	}()
	return move.Extents(in, func(e move.Extent) error {
		return move.WriteSparse(out, e.Offset, io.NewSectionReader(in, e.Offset, e.Size), e.Size)
	})
}

// removeMovedTemplate removes the template that the import of the removed
// sandbox sb made (movedTemplate). doRemove runs it after the entry is
// gone. A template that another sandbox uses stays.
func (m *manager) removeMovedTemplate(sb *Sandbox) {
	if m.tpl == nil {
		return
	}
	if sb.Template.Digest == "" {
		// A stop of the daemon during the import left a sandbox that does
		// not know its template.
		m.removeLostMoves()
		return
	}
	t, err := m.tpl.Get(sb.Template.Digest)
	if err != nil {
		return
	}
	id := sb.ID
	if o := t.Config.Labels[LabelMovedSandbox]; sb.ForkedFrom != nil && o != "" {
		// A fork of a moved sandbox uses the same template, and it can be
		// the last user.
		id = o
	}
	if !movedTemplate(t, id) {
		return
	}
	switch err := m.tpl.Remove(t.Digest, m.digestInUse); {
	case err == nil:
		m.log.Info("removed the template of a moved sandbox", "sandbox", sb.Name, "template", t.ID)
	case errors.Is(err, templates.ErrNotFound), errors.Is(err, templates.ErrInUse):
	default:
		m.log.Warn("cannot remove the template of a moved sandbox", "sandbox", sb.Name, "template", t.ID, "err", cleanText(err.Error(), maxErrText))
	}
}

// removeLostMoves removes the templates of moved sandboxes that are gone: a
// stop of the daemon during an import or a remove leaves them. A template
// that another sandbox uses stays.
func (m *manager) removeLostMoves() {
	if m.tpl == nil {
		return
	}
	for _, t := range m.tpl.List() {
		id := movedTemplateID(t)
		if id == "" {
			continue
		}
		m.mu.Lock()
		used := false
		for have := range m.byID {
			used = used || strings.HasPrefix(have, id)
		}
		m.mu.Unlock()
		if used {
			continue
		}
		switch err := m.tpl.Remove(t.Digest, m.digestInUse); {
		case err == nil:
			m.log.Info("removed the template of a moved sandbox that is gone", "template", t.ID)
		case errors.Is(err, templates.ErrNotFound), errors.Is(err, templates.ErrInUse):
		default:
			m.log.Warn("cannot remove the template of a moved sandbox that is gone", "template", t.ID, "err", cleanText(err.Error(), maxErrText))
		}
	}
}

// movedTemplateID returns the first 8 digits of the ID of the sandbox
// whose import made the template t, or "" when no import made it
// (movedTemplate).
func movedTemplateID(t *templates.Template) string {
	id := t.Config.Labels[LabelMovedSandbox]
	if len(t.Refs) > 0 || t.Ref != "" {
		ref := t.Ref
		if len(t.Refs) > 0 {
			ref = t.Refs[0]
		}
		_, id, _ = strings.Cut(strings.TrimPrefix(ref, "docker.io/"), ":")
	}
	if len(id) < 8 {
		return ""
	}
	id = id[:8]
	// movedTemplate checks each reference. It compares the label with the
	// full ID.
	full := id
	if l := t.Config.Labels[LabelMovedSandbox]; strings.HasPrefix(l, id) {
		full = l
	}
	if !movedTemplate(t, full) {
		return ""
	}
	return id
}

// firstErrWriter keeps the first write error of w. It also counts the
// layer entries that stageBundle wrote.
type firstErrWriter struct {
	w       io.Writer
	err     error
	entries int
}

func (f *firstErrWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if err != nil && f.err == nil {
		f.err = err
	}
	return n, err
}
