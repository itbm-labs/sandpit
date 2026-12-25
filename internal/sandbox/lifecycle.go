package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/diskspace"
	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/realpath"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/templates"
	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/internal/vmm/vmmconf"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// Guest values.
const (
	agentUser = "agent"
	agentHome = "/home/agent"
)

func (m *manager) start(ctx context.Context, key string) (*Operation, error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	sb, _ := m.snapshot(e)
	if sb.State == StateRemoving {
		return nil, newError(CodeConflict, "", "sandbox %s is being removed", sb.Name)
	}
	if sb.Builder != nil && !sb.Builder.InUse {
		// Nothing would stop it again.
		return nil, newError(CodeConflict, "Start a build: sandpit template build", "sandbox %s keeps the build cache; only a build starts it", sb.Name)
	}
	m.noteTerminal(ctx, e)
	from := ctx
	return m.runOp(OpStart, sb.ID, sb.Name, m.withGuestReady(e, func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
		ctx = keepWithoutAgent(from, ctx)
		if err := lockEntry(ctx, e); err != nil {
			return nil, nil, err
		}
		defer unlockEntry(e)
		if xerr := m.checkGone(e); xerr != nil {
			return nil, nil, xerr
		}
		warning := m.checkpointAtStart(ctx, e, opID)
		err := m.doStart(ctx, e, opID)
		sb := m.answer(e)
		if err == nil {
			m.warnModel(ctx, sb)
		}
		if warning != "" {
			sb.Warnings = append(sb.Warnings, warning)
		}
		return sb, nil, err
	}))
}

// doStart starts a sandbox. The caller holds the operation lock.
func (m *manager) doStart(ctx context.Context, e *entry, opID string) error {
	sb, ag := m.snapshot(e)
	switch sb.State {
	case StateRemoving:
		return newError(CodeConflict, "", "sandbox %s is being removed", sb.Name)
	case StateCreating:
		return newError(CodeConflict, "Wait for the create, then try again.", "sandbox %s is not created yet", sb.Name)
	}
	if xerr := checkRepair(sb); xerr != nil {
		return xerr
	}
	m.mu.Lock()
	rt := e.rt
	m.mu.Unlock()
	if sb.State == StateRunning && rt != nil {
		return nil
	}
	drv := m.drivers[sb.Backend]
	if drv == nil {
		return newError(CodeUnavailable, "Run: sandpit doctor", "the backend %s of sandbox %s is not available", sb.Backend, sb.Name)
	}
	// A restore that did not finish: the disk can have files of two states.
	if err := m.finishRestoreBefore(ctx, e); err != nil {
		return err
	}
	progress := m.progress(opID, sb.Name)
	// The state is starting until the kit phases end, and at the first
	// start in clone mode until the clone is made (finishStart).
	booting := needsClone(sb) || sb.Kit != nil
	if st, err := drv.Status(ctx, sb.ID); err == nil && st.State == backend.StateRunning && !m.stopUnreachable(ctx, drv, sb, st) {
		// The helper runs already: connect to it. The Git guard first
		// restores the state of its baseline.
		m.dropDeadRuntime(e)
		if sb.Kit != nil {
			m.mu.Lock()
			lost := e.kitRun == nil
			m.mu.Unlock()
			if lost {
				if err := m.kitRecovered(ctx, e); err != nil {
					// The host part of the kits is missing: the sandbox
					// must not run without it.
					xerr := asError(err, CodeInternal)
					cctx, ccancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
					if serr := drv.Stop(cctx, sb.ID, 0); serr != nil {
						m.log.Warn("cannot stop a sandbox", "sandbox", sb.Name, "err", serr)
					}
					ccancel()
					m.kitStopped(e)
					m.update(e, func(s *Sandbox) { s.State, s.Error, s.StartedAt = StateError, xerr.Message, time.Time{} })
					return xerr
				}
			}
		}
		guard := m.reconnectGuard(sb)
		booting = needsClone(sb) || m.kitUnfinished(e, sb)
		m.update(e, func(s *Sandbox) {
			s.State, s.Error, s.StartAgain, s.KeepRunning = StateRunning, "", false, true
			if booting {
				s.State = StateStarting
			}
			if s.StartedAt.IsZero() {
				s.StartedAt = st.StartedAt.UTC()
			}
			if s.StartedAt.IsZero() {
				s.StartedAt = time.Now().UTC()
			}
		})
		m.startRuntime(e, guard)
		if booting {
			m.mu.Lock()
			kr := e.kitRun
			m.mu.Unlock()
			return m.finishStart(ctx, e, kr, progress)
		}
		return nil
	}
	if sb.Pending != nil {
		// The helper is gone, and no stop gave the sandbox the settings of
		// an update.
		m.update(e, func(s *Sandbox) { s.applyPending() })
		sb, ag = m.snapshot(e)
	}
	// The organisation policy: no boot while it is not valid or expired,
	// or while it does not allow the backend, the workspace mode or the
	// SSH agent forwarding of the sandbox. A sandbox whose helper runs
	// already (above) keeps running.
	if xerr := m.checkOrgStart(sb); xerr != nil {
		return xerr
	}
	if xerr := m.checkOrgKitStart(e, sb); xerr != nil {
		return xerr
	}
	if xerr := m.checkSources(sb); xerr != nil {
		return xerr
	}
	m.checkHostDisk()
	m.admitDisk(ctx, e, drv, sb)
	m.setState(e, StateStarting, "")
	m.mu.Lock()
	e.agentCmd = nil
	m.mu.Unlock()
	fail := func(err error) error {
		xerr := asError(err, CodeInternal)
		m.update(e, func(s *Sandbox) { s.State, s.Error, s.StartAgain = StateError, xerr.Message, false })
		return xerr
	}
	tpl, err := m.templateForStart(ctx, e, sb, progress)
	if err != nil {
		return fail(err)
	}
	if tpl, err = m.templateArtefact(ctx, e, drv, tpl, len(sb.Mounts), progress); err != nil {
		return fail(err)
	}
	if m.refreshModel(ctx, e) {
		sb, ag = m.snapshot(e)
	}
	if m.ensureServices(e, tpl) {
		sb, ag = m.snapshot(e)
	}
	if m.ensureCustom(e) {
		sb, ag = m.snapshot(e)
	}
	if m.ensureMCPToken(e) {
		sb, ag = m.snapshot(e)
	}
	// The kits: the composition of the kit state, the organisation policy
	// and the first policy step (kitphase.go).
	kr, err := m.kitRunFor(e, sb, tpl)
	if err != nil {
		return fail(err)
	}
	if kr != nil {
		kitMCPEnv(kr.tr, m.mcpGuestEnv(sb))
		if err := m.startKitRun(ctx, e, kr); err != nil {
			m.kitStopped(e)
			return fail(err)
		}
	}
	spec := m.buildSpec(ctx, sb, ag, tpl)
	if kr != nil {
		cfg := kr.tr.Config
		spec.Guest.Kit = &cfg
		spec.Image.Env = kitImageEnv(spec.Image.Env, kr.comp.ContainerEnv)
		// A kit sandbox gets the Git identity of the host only from
		// git-identity@1, and the SSH agent socket also for ssh-agent@1
		// (kit_ssh.go). A built-in agent with mixin kits keeps both.
		if !cfg.AgentBase {
			spec.Guest.GitName, spec.Guest.GitEmail = "", ""
		}
		spec.Guest.SSHAgent = spec.Guest.SSHAgent || kitSSHGuest(sb.ID)
		// open-url@1 needs the BROWSER socket (kit_openurl.go).
		spec.Guest.Browser = spec.Guest.Browser || kitOpenURLGuest(sb.ID)
		spec.Mounts = append(spec.Mounts, kitStorageMounts(kr)...)
		spec.Mounts = append(spec.Mounts, kitSkillMounts(kr)...)
	}
	m.mountPackageCaches(e, spec)
	// The agent files only at a start: GuestTokens can refresh a token,
	// and Prepare at a create does not need the files.
	launch := spec.Guest.AgentCommand
	if kr != nil {
		launch = append(slices.Clone(kr.tr.Config.Launch), kr.tr.Config.Interactive...)
	}
	files, kitSetup, left := m.startFiles(sb, launch, spec.Guest.Env)
	if kr != nil {
		kr.setup = kitSetup
	}
	m.setSetupWarning(e, left)
	var laterFiles []guestproto.AgentFile
	spec.Guest.Files, laterFiles = pluginFiles(sb.Backend, files)
	spec.Guest.Context = m.contextFiles(sb, spec.Guest.AgentHome)
	spec.Guest.Seeds = m.seedFiles(sb)
	m.modelFiles(sb, spec)
	spec.Guest.Terminal = m.agentTerminal(e)
	// The configuration of the user for the agent (agentconfig.go).
	m.addAgentConfig(e, spec)
	// The kits can add mounts, and a virtual machine with many mounts can
	// have no place for the layers disk of the template.
	if tpl, err = m.templateArtefact(ctx, e, drv, tpl, len(spec.Mounts), progress); err != nil {
		m.kitStopped(e)
		return fail(err)
	}
	setArtefact(spec, drv, tpl)
	if err := drv.Prepare(ctx, spec); err != nil {
		m.kitStopped(e)
		return fail(newError(CodeInternal, "", "cannot prepare the disk of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText)))
	}
	// The gateway serves the mirror to this start only when the guest
	// config names it (startRuntime). Keep the choice before the guest
	// runs, so that a daemon that stops during the start does not give a
	// guest with no mirror config the mirror of an earlier start.
	withMirror := spec.Guest.RegistryMirror != ""
	m.update(e, func(s *Sandbox) { s.Mirror = withMirror })
	// The Git guard takes its snapshot before the guest can change files,
	// and keeps it as the baseline for a reconnect.
	guard := m.startGuard(e, sb)
	m.cloneStarted(e)
	progress("starting the sandbox")
	logs := m.logBook(e)
	logs.startHelper()
	began := time.Now()
	sctx, cancel := context.WithTimeout(ctx, m.startTimeout)
	err = drv.Start(sctx, spec)
	cancel()
	if err != nil {
		cctx, ccancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		serr := drv.Stop(cctx, sb.ID, 2*time.Second)
		if serr != nil {
			m.log.Warn("cannot clean up after a failed start", "sandbox", sb.Name, "err", serr)
		}
		ccancel()
		m.guardStartFailed(e, guard, serr == nil)
		m.kitStopped(e)
		logs.endRun()
		return fail(m.startError(sb, err, ctx))
	}
	st, _ := drv.Status(ctx, sb.ID)
	m.update(e, func(s *Sandbox) {
		s.State, s.Error, s.StartAgain, s.KeepRunning = StateRunning, "", false, true
		if booting {
			s.State = StateStarting
		}
		s.StartedAt = time.Now().UTC()
		s.Limited = runLimited(s.Limited, st)
	})
	m.reviewStarted(ctx, e, began)
	m.startRuntime(e, guard)
	m.warnPluginGuest(e, spec.Guest.Files, laterFiles)
	m.warnAgentConfigGuest(e, spec.Guest.AgentConfig)
	return m.finishStart(ctx, e, kr, progress)
}

// ensureServices gives the sandbox a credential binding for each service
// of its agent that the sandbox has no binding for. A sandbox of an earlier
// version can miss a service that its agent has now, or that the earlier
// version did not support, for example aws. The services come from the
// adapter and the labels of the template of the sandbox, as at create. A
// helper sandbox gets only the services of the secrets of its server.
// Existing bindings and placeholders never change. It returns true when
// the sandbox got a binding. The caller holds the operation lock.
func (m *manager) ensureServices(e *entry, tpl *templates.Template) bool {
	m.mu.Lock()
	// The definition and the model server do not change after the create.
	who := &Sandbox{Agent: e.sb.Agent, Definition: e.sb.Definition, Model: e.sb.Model.clone()}
	helper, kit, none := e.sb.Helper, e.sb.Kit != nil, e.sb.NoCredentials
	m.mu.Unlock()
	if tpl == nil || none {
		return false
	}
	labels := tpl.Config.Labels
	if kit {
		// A kit sandbox does not use the agent labels of its kit image,
		// as at create.
		labels = nil
	}
	ag, ok := who.adapter(labels)
	if !ok {
		return false
	}
	services, _ := availableServices(ag.Services)
	if helper != nil {
		services = helperServices(helper)
	}
	if len(services) == 0 {
		return false
	}
	var added []string
	changed := false
	m.mu.Lock()
	if !e.gone {
		creds := &credentials.Sandbox{Name: e.sb.Name, Bindings: []credentials.Binding{}}
		if e.sb.Creds != nil {
			creds.Bindings = slices.Clone(e.sb.Creds.Bindings)
		}
		before := len(creds.Bindings)
		ensured := creds.EnsureServices(services)
		if changed = creds.SetKeyOnly(ag.KeyOnly) || ensured; changed {
			for _, b := range creds.Bindings[before:] {
				added = append(added, b.Service)
			}
			// A copy, so that a snapshot of before does not change.
			e.sb.Creds = creds
			agServices := slices.Clone(e.ag.Services)
			for _, s := range added {
				if !slices.Contains(agServices, s) {
					agServices = append(agServices, s)
				}
			}
			e.ag.Services = agServices
		}
	}
	name := e.sb.Name
	m.mu.Unlock()
	if !changed {
		return false
	}
	if err := m.save(e); err != nil {
		m.log.Warn("cannot write the sandbox state", "sandbox", name, "err", err)
	}
	if len(added) == 0 {
		return false
	}
	m.log.Info("the sandbox got new credential services", "sandbox", name, "services", added)
	return true
}

// customStore is the part of *credentials.CustomStore that the manager
// uses. Its methods must accept a nil *credentials.CustomStore.
type customStore interface {
	credentials.CustomLookup
	DeleteScope(scope string) (int, error)
}

// ensureCustom gives the sandbox a credential binding for each custom
// secret of the global scope and of the sandbox scope that the sandbox has
// no binding for (credentials.Sandbox.EnsureCustom). A helper sandbox gets
// only the custom secrets of the secrets of its server. It saves the state
// when a binding changed, and returns true then. The caller holds the
// operation lock.
func (m *manager) ensureCustom(e *entry) bool {
	if m.custom == nil {
		return false
	}
	changed := false
	m.mu.Lock()
	if !e.gone && !e.sb.NoCredentials {
		// A copy, so that a snapshot of before does not change.
		creds := &credentials.Sandbox{Name: e.sb.Name, Bindings: []credentials.Binding{}}
		if e.sb.Creds != nil {
			creds.Bindings = slices.Clone(e.sb.Creds.Bindings)
		}
		if creds.EnsureCustom(m.customFor(e.sb.Helper)) {
			e.sb.Creds = creds
			changed = true
		}
	}
	name := e.sb.Name
	m.mu.Unlock()
	if !changed {
		return false
	}
	if err := m.save(e); err != nil {
		m.log.Warn("cannot write the sandbox state", "sandbox", name, "err", err)
	}
	m.log.Info("the sandbox got new custom secret bindings", "sandbox", name)
	return true
}

// startError maps an error of Driver.Start.
func (m *manager) startError(sb *Sandbox, err error, ctx context.Context) *Error {
	if ctx.Err() != nil {
		return asError(ctx.Err(), CodeUnavailable)
	}
	if xerr := lockedError(sb.Name, err); xerr != nil {
		return xerr
	}
	hint := "See the logs of the sandbox: sandpit logs " + sb.Name
	if errors.Is(err, context.DeadlineExceeded) {
		return newError(CodeUnavailable, hint, "sandbox %s did not start in %s", sb.Name, m.startTimeout)
	}
	if m.hostDiskFull(err) {
		return newError(CodeUnavailable, diskspace.Hint, "sandbox %s did not start: %s: %s",
			sb.Name, diskspace.Message, startReason(err))
	}
	return newError(CodeInternal, hint, "sandbox %s did not start: %s", sb.Name, startReason(err))
}

// logTailMark is the text between the error of a driver and the end of the
// helper log (helperproc.LogTail).
const logTailMark = "\nthe end of "

// guestStoppedMark is in the line of the helper log that tells how runsc
// ended (package vmm). The helper writes it with the level INFO, because a
// stop of the sandbox also gives it.
const guestStoppedMark = ` msg="guest stopped" runsc=`

// startReason returns the text of an error of Driver.Start for a message.
// The error can have the end of the helper log, with one entry in each
// line. The cause is in the last lines, so a long log loses its first
// lines. The lines that only tell what the helper does go too. When no line
// remains, the line about a runsc that failed is the cause.
func startReason(err error) string {
	head, tail, ok := strings.Cut(err.Error(), logTailMark)
	head = cleanText(head, maxErrText)
	if !ok {
		return head
	}
	_, tail, _ = strings.Cut(tail, "\n") // The path of the log.
	runsc := ""
	lines := slices.DeleteFunc(strings.Split(tail, "\n"), func(l string) bool {
		if strings.TrimSpace(l) == "" {
			return true
		}
		info := strings.HasPrefix(l, "time=") && strings.Contains(l, " level=INFO ")
		if info && strings.Contains(l, guestStoppedMark) && !strings.Contains(l, guestStoppedMark+`"exit status 0"`) {
			runsc = l
		}
		return info
	})
	if len(lines) == 0 {
		if runsc == "" {
			return head
		}
		lines = []string{runsc}
	}
	const sep = "; "
	room := maxErrText - len(head)
	first := len(lines) - 1
	for n := len(lines[first]); first > 0; first-- {
		if n += len(sep) + len(lines[first-1]); n > room {
			break
		}
	}
	return head + ". The log of the helper ends with: " + cleanText(strings.Join(lines[first:], sep), max(room, maxErrText/4))
}

// lockedError returns the error for a disk that another process still uses
// (vmmconf.LockedError), or nil when err is another error.
func lockedError(name string, err error) *Error {
	var locked *vmmconf.LockedError
	if !errors.As(err, &locked) {
		return nil
	}
	return newError(CodeConflict, locked.Hint(), "sandbox %s: %s", name, locked.Error())
}

// templateForStart finds the template of a sandbox by its digest. When the
// store does not have it, it pulls the reference again, which must give
// the same digest.
func (m *manager) templateForStart(ctx context.Context, e *entry, sb *Sandbox, progress func(string)) (*templates.Template, error) {
	if m.tpl == nil {
		return nil, newError(CodeUnavailable, "", "the template store is not available")
	}
	if sb.Template.Digest != "" {
		if t, err := m.tpl.Get(sb.Template.Digest); err == nil {
			return t, nil
		}
	}
	if sb.Kit != nil {
		// The image of the kits comes from the kits, not from a
		// registry.
		return nil, newError(CodeConflict, kitRecreateHint(sb.Name), "the image of the kits of sandbox %s is not on the host", sb.Name)
	}
	if strings.HasPrefix(sb.Template.Ref, personalRepo) {
		// The daemon makes this image from the settings of the user, which
		// can be different now.
		return nil, newError(CodeConflict, m.templateGoneHint(sb),
			"the image with the personal setup of sandbox %s is not on the host", sb.Name)
	}
	progress(fetchText(sb.Template.Ref))
	got, err := m.pull(ctx, e, sb.Template.Ref, false, progress)
	if err != nil {
		return nil, err
	}
	t := got.tpl
	if sb.Template.Digest != "" && t.Digest != sb.Template.Digest {
		return nil, newError(CodeConflict, m.templateGoneHint(sb),
			"the template %s of sandbox %s is not on the host, and the reference now names another image", sb.Template.Ref, sb.Name)
	}
	return t, nil
}

// templateGoneHint is the advice for a sandbox whose template is not on the
// host any more. The sandbox cannot start, and it can have the only copy of
// the work of its agent. So the advice first tells how to get the template back
// and which command reads the work of a stopped sandbox, and then tells about a
// remove. A pr of a clone and a fork need a start, and a checkpoint goes away
// with the sandbox, so they do not help here.
func (m *manager) templateGoneHint(sb *Sandbox) string {
	hint := ""
	ref := sb.Template.Ref
	_, _, local := officialtemplates.ParseRef(ref)
	for _, p := range []string{personalRepo, "oci-layout:", "docker-archive:"} {
		local = local || strings.HasPrefix(ref, p)
	}
	if !local && sb.Template.Digest != "" && !strings.Contains(ref, "@") {
		hint = "If the registry still has the image of the sandbox, get it, and then start the sandbox again: sandpit template pull " + ref + "@" + sb.Template.Digest + ". "
	}
	switch _, reads := m.drivers[sb.Backend].(backend.ReviewReader); {
	case sb.Mode == ModeReview && reads:
		hint += "To save the changes of review mode, run: sandpit apply " + sb.Name + ". "
	case sb.Mode == ModeReview:
		hint += "Sandpit cannot read the changes of review mode before the sandbox starts, so keep the sandbox when you need them. "
	case sb.Mode == ModeClone && sb.Clone != nil && sb.Clone.Head != "" && !sb.Clone.CheckedAt.IsZero():
		hint += "To see the commits that Sandpit got at the last stop, run: sandpit diff " + sb.Name + ". "
	}
	return hint + "A remove of the sandbox deletes the work that is only in it. " +
		"If you do not need this work, remove the sandbox (sandpit rm " + sb.Name + ") and make it again."
}

// folderBackHint is the start of the advice for a workspace that moved or
// went away on the host. The sandbox can have the only copy of the work of its
// agent, so a remove is not the first advice.
func folderBackHint(name string) string {
	return "Put the folder back at this path, then try again. A remove of the sandbox deletes the work that is only in it. " +
		"If you do not need this work, remove the sandbox (sandpit rm " + name + ") and make it again"
}

// checkSources checks the mount sources again before a start. The manager
// resolved each source to a real path at create time. A guest with a
// writable mount that holds a source can change the source into a symbolic
// link, and the bind mount of the next start follows it. The start is
// refused when a source is not the same real path, when it is now in a
// Sandpit folder, or when it is now another type of file, for example a
// named pipe.
func (m *manager) checkSources(sb *Sandbox) *Error {
	base := baseMounts(sb)
	for i, mt := range sb.Mounts {
		hint := folderBackHint(sb.Name) + " with the folders that you want to share."
		if i >= base && sb.Kit == nil && sb.Helper == nil {
			// An update can remove this mount, and the sandbox keeps its disk.
			hint = "Bring the folder back, or remove the mount: sandpit update " + sb.Name + " --rm-mount " + termtext.ShellWord(mt.Destination)
		}
		real, err := realpath.Eval(mt.Source)
		if err != nil {
			return newError(CodeConflict, hint, "the mount source %s of sandbox %s does not exist any more", mt.Source, sb.Name)
		}
		if real != mt.Source {
			m.log.Warn("a mount source changed into a symbolic link; the start is refused", "sandbox", sb.Name, "source", mt.Source, "real", real)
			return newError(CodeForbidden, hint, "the mount source %s of sandbox %s is now a symbolic link to %s", mt.Source, sb.Name, real)
		}
		if xerr := m.checkProtected(real); xerr != nil {
			xerr.Hint = hint
			return xerr
		}
		// As checkMounts does at a create.
		if fi, err := os.Lstat(real); err != nil || !fi.IsDir() && !fi.Mode().IsRegular() {
			return newError(CodeForbidden, hint, "the mount source %s of sandbox %s is not a folder or a regular file any more", mt.Source, sb.Name)
		}
		if xerr := checkPrivacy(real); xerr != nil {
			return xerr
		}
	}
	return nil
}

// buildSpec makes the backend spec of a sandbox.
func (m *manager) buildSpec(ctx context.Context, sb *Sandbox, ag agentState, tpl *templates.Template) *backend.Spec {
	data := m.paths.SandboxDataDir(sb.ID)
	shadows := make([]backend.Shadow, 0, len(sb.Shadows))
	for _, p := range sb.Shadows {
		i := sb.shadowIndex(p)
		shadows = append(shadows, backend.Shadow{GuestPath: p, Index: i, HostDir: filepath.Join(data, "shadow", strconv.Itoa(i)), File: sb.isShadowFile(p)})
	}
	// The organisation policy can turn the Docker Engine and the BROWSER
	// shim off.
	oc := m.orgConstraints()
	docker := (sb.Docker == nil || *sb.Docker) && oc.DockerAllowed()
	gitName, gitEmail := m.gitIdentityFor(ctx, sb)
	ag.Env = m.personalEnv(sb, ag.Env)
	cmd := sb.agentCommand(ag)
	user, home, uid, gid := m.agentIdentity(sb)
	browser := m.browserShim() && oc.BrowserShimAllowed() && sb.Helper == nil && sb.Builder == nil
	// In clone mode, the agent starts after the clone (finishClone). A
	// helper sandbox and a builder sandbox have no agent session. In a kit
	// sandbox, the agent starts after the kits (runKitPhases).
	autostart := !needsClone(sb) && sb.Helper == nil && sb.Builder == nil && sb.Kit == nil && !IsWithoutAgent(ctx)
	registryMirror := m.registryMirror()
	if sb.Helper != nil {
		// A helper sandbox has no Docker Engine, so it needs no mirror.
		registryMirror = ""
	}
	return &backend.Spec{
		ID:   sb.ID,
		Name: sb.Name,
		Image: backend.Image{
			Ref:       sb.Template.Ref,
			Digest:    tpl.Digest,
			RootfsDir: tpl.RootfsDir,
			Env:       slices.Clone(tpl.Config.Env),
		},
		Mounts:    slices.Clone(sb.Mounts),
		Shadows:   shadows,
		Resources: sb.Resources,
		Guest: guestproto.Config{
			SandboxID:      sb.ID,
			Name:           sb.Name,
			Hostname:       sb.Name,
			AgentUser:      user,
			AgentUID:       uid,
			AgentGID:       gid,
			AgentHome:      home,
			Workdir:        sb.Workdir,
			StartDir:       sb.StartDir,
			MakeStartDir:   makeStartDir(sb),
			AgentCommand:   cmd,
			AgentAutostart: autostart,
			Env:            guestEnv(sb, ag, m.sec, m.custom, m.zoneFor(tpl), browser, docker, m.mcpGuestEnv(sb)),
			GitName:        gitName,
			GitEmail:       gitEmail,
			Docker:         docker,
			Sudo:           true,
			SSHAgent:       sshForwarding(sb),
			Browser:        browser,
			AgentState:     sb.Helper == nil,
			AgentHooks:     sb.Helper == nil && m.settings().AgentHooksEnabled(),
			Review:         reviewConfig(sb),
			RegistryMirror: registryMirror,
			Display:        displayConfig(sb),

			DockerContainerCA: docker && m.settings().DockerContainerCAEnabled(),
		},
		ReviewPrune: m.reviewPrune(sb),
		CACertPEM:   slices.Clone(m.caPEM),
		DataDir:     data,
		RuntimeDir:  m.paths.SandboxRuntimeDir(sb.ID),
		Docker:      docker,
	}
}

// registryMirror returns the address of the registry mirror for the guest
// config of a start (guestproto.Config.RegistryMirror): netconf.MirrorURL
// when the daemon has a mirror and mirror.enabled is on, else "".
func (m *manager) registryMirror() string {
	if m.mirror == nil || !m.settings().MirrorEnabled() {
		return ""
	}
	return netconf.MirrorURL
}

// agentIdentity returns the user that runs the agent in the guest. The
// agent has the UID and GID of the host user, so that the owners of
// workspace files stay correct on the host. A daemon that runs as root uses
// the owner of the primary workspace. When root owns the workspace too, the
// agent runs as root in the guest, because only root can write to that
// workspace. (The agent user has sudo in the guest, so this gives it no new
// power.) A mountless sandbox of a root daemon gets the default agent user.
// In clone mode, the owner of the host repository runs the agent, so that
// git in the guest can read the repository. In review mode, the owner of
// the workspace runs the agent, as in direct mode.
// A setup sandbox has the user of the sandbox that the image is for.
func (m *manager) agentIdentity(sb *Sandbox) (user, home string, uid, gid int) {
	if s := sb.Setup; s != nil {
		return s.User, s.Home, s.UID, s.GID
	}
	if m.uid != 0 {
		return agentUser, agentHome, m.uid, m.gid
	}
	if !hasWorkspace(sb.Mode) || len(sb.Mounts) == 0 {
		return agentUser, agentHome, 0, 0 // the guest agent picks its default UID
	}
	ouid, ogid, ok := fileOwner(sb.Mounts[0].Source)
	switch {
	case !ok:
		return agentUser, agentHome, 0, 0
	case ouid == 0:
		return "root", "/root", 0, 0
	}
	return agentUser, agentHome, ouid, ogid
}

// zoneFor returns the name of the time zone of the host for the sandboxes of
// tpl, or "". A template with its own TZ keeps it.
func (m *manager) zoneFor(tpl *templates.Template) string {
	if m.timeZone == nil || !m.settings().HostTimeZoneEnabled() {
		return ""
	}
	if slices.ContainsFunc(tpl.Config.Env, func(kv string) bool { return strings.HasPrefix(kv, "TZ=") }) {
		return ""
	}
	return m.timeZone()
}

// guestEnv builds guestproto.Config.Env, in this order: the proxy
// variables, TZ (when tz is not empty), the credential placeholders (of the
// services, then of the custom secrets), BROWSER, the adapter environment,
// the user environment, the secret variables of a helper sandbox
// (helperSecretEnv), the variables of the MCP gateway (mcp, see
// manager.mcpGuestEnv), then SANDPIT, SANDPIT_SANDBOX and the four variables
// of markerEnv. A later value wins, so the user environment cannot change
// the MCP variables and the variables that name the sandbox. BROWSER is
// guestproto.BrowserShim when browser is true (the BROWSER shim of the
// guest is on), so the adapter or the user can give another value. With
// docker, NO_PROXY is netconf.NoProxyDocker. With SSH agent forwarding,
// SSH_AUTH_SOCK is guestproto.SSHAgentSocket, and the user environment
// cannot change it. With a display, DISPLAY is guestproto.DisplayName, and
// the user environment cannot change it.
func guestEnv(sb *Sandbox, ag agentState, store secrets.Store, custom credentials.CustomLookup, tz string, browser, docker bool, mcp map[string]string) map[string]string {
	env := map[string]string{}
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
		env[k] = netconf.ProxyURL
	}
	noProxy := netconf.NoProxy
	if docker {
		noProxy = netconf.NoProxyDocker
	}
	env["NO_PROXY"] = noProxy
	env["no_proxy"] = noProxy
	if tz != "" {
		env["TZ"] = tz
	}
	if sb.Creds != nil {
		creds := sb.Creds.EnvWith(store, custom)
		if ad, ok := sb.adapter(nil); ok {
			creds = ad.CredentialEnv(creds)
		}
		maps.Copy(env, creds)
	}
	if browser {
		env["BROWSER"] = guestproto.BrowserShim
	}
	maps.Copy(env, ag.Env)
	maps.Copy(env, modelEnv(sb, env, custom))
	maps.Copy(env, sb.Env)
	maps.Copy(env, helperSecretEnv(sb))
	maps.Copy(env, mcp)
	env["SANDPIT"] = "1"
	env["SANDPIT_SANDBOX"] = sb.Name
	maps.Copy(env, markerEnv(sb))
	if sshForwarding(sb) {
		env["SSH_AUTH_SOCK"] = guestproto.SSHAgentSocket
	}
	if !sb.Display.IsZero() {
		env["DISPLAY"] = guestproto.DisplayName
	}
	return env
}

// markerEnv returns the variables that tell a program that it runs in a
// sandbox, and in which one. Other sandbox products set the same names, and
// sbx@1 gives them to a kit, so a script needs no code for one product. A
// kit with sbx@1 sets its own values after them (see
// guestproto.KitConfig.RuntimeEnv).
func markerEnv(sb *Sandbox) map[string]string {
	env := map[string]string{"IS_SANDBOX": "1", "SANDBOX_NAME": sb.Name, "SANDBOX_ID": sb.ID}
	if sb.Workdir != "" {
		env["WORKSPACE_DIR"] = sb.Workdir
	}
	return env
}

func (m *manager) stop(ctx context.Context, key string, timeout time.Duration) (*Operation, error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	if timeout < 0 {
		return nil, errInvalid("Give a timeout of 0 or more seconds.", "the stop timeout must not be negative")
	}
	sb, _ := m.snapshot(e)
	boot := needsClone(sb) || sb.Kit != nil
	if boot {
		// A start that runs the kit phases or makes the clone holds the
		// operation lock for a long time: end them. A start that holds
		// the lock and did not begin them yet does not begin them.
		m.mu.Lock()
		e.stopWaits++
		if e.cancelBoot != nil {
			e.cancelBoot(errBootStopped)
		}
		m.mu.Unlock()
	}
	var once sync.Once
	waitDone := func() {
		once.Do(func() {
			if boot {
				m.mu.Lock()
				e.stopWaits--
				m.mu.Unlock()
			}
		})
	}
	op, err := m.runOp(OpStop, sb.ID, sb.Name, func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
		if err := lockEntry(ctx, e); err != nil {
			waitDone()
			return nil, nil, err
		}
		defer unlockEntry(e)
		// Before the unlock, so that a later start is complete.
		defer waitDone()
		if xerr := m.checkGone(e); xerr != nil {
			return nil, nil, xerr
		}
		sb, _ := m.snapshot(e)
		// Only the end of a run removes a sandbox with AutoRemove. The
		// daemon kept a sandbox that stopped before, so that the user can
		// use its files.
		ran := m.runs(ctx, e)
		if timeout > 0 || ran && sb.AutoRemove {
			// A stop with a timeout of 0 kills the guest at once. But the
			// daemon must know if it can remove the sandbox.
			m.checkAtStop(ctx, e, timeout, cloneStopTimeout, m.progress(opID, sb.Name))
		}
		err := m.doStop(ctx, e, timeout)
		m.dropStartAgain(e)
		var keep string
		switch {
		case err != nil:
		case ran:
			// A stop is a use. The state file keeps its time.
			m.update(e, func(s *Sandbox) { s.LastUsedAt = time.Now() })
			var removed bool
			if removed, keep, err = m.autoRemove(ctx, e); removed {
				return nil, nil, nil
			}
		case sb.AutoRemove:
			keep = fmt.Sprintf("The daemon did not remove sandbox %[1]s, because it did not run. To remove it, run: sandpit rm %[1]s", sb.Name)
		}
		sb = m.answer(e)
		if keep != "" {
			sb.Warnings = append(sb.Warnings, keep)
		}
		return sb, nil, err
	})
	if err != nil {
		waitDone()
	}
	return op, err
}

// runs tells if the sandbox of e runs, starts or stops. The caller holds the
// operation lock.
func (m *manager) runs(ctx context.Context, e *entry) bool {
	m.mu.Lock()
	id, state, rt, drv := e.sb.ID, e.sb.State, e.rt, m.drivers[e.sb.Backend]
	m.mu.Unlock()
	switch state {
	case StateRunning, StateStarting, StateStopping:
		return true
	}
	return rt != nil || helperRuns(ctx, drv, id)
}

// helperRuns tells if the helper of the sandbox id runs. drv can be nil.
func helperRuns(ctx context.Context, drv backend.Driver, id string) bool {
	if drv == nil {
		return false
	}
	st, err := drv.Status(ctx, id)
	return err == nil && st.State == backend.StateRunning
}

// doStop copies the conversations of the agent to the host and stops a
// sandbox. The caller holds the operation lock.
func (m *manager) doStop(ctx context.Context, e *entry, timeout time.Duration) error {
	return m.doStopFor(ctx, e, timeout, "", "")
}

// doStopFor is doStop for a stop that no user asked for. The sandbox gets
// the reason and msg at the start of the stop, because a client asks for
// them when its session ends, and that is before the end of the stop.
func (m *manager) doStopFor(ctx context.Context, e *entry, timeout time.Duration, reason, msg string) error {
	var hist *HistoryState
	// A stop with a timeout of 0 kills the guest at once. At the disk limit,
	// a copy of the conversations gives the guest more time to write, and it
	// needs space on the same host disk.
	if timeout > 0 && reason != StopReasonDiskLimit {
		hist = m.saveHistory(ctx, e)
	}
	sb, _ := m.snapshot(e)
	if sb.Repair == RepairStateFile {
		return checkRepair(sb)
	}
	// The processes of a helper sandbox end because the host stops them,
	// and the helpers of a sandbox stop with it (mcphelper.go).
	m.markHelperStop(e)
	defer m.kickHelpers()
	m.mu.Lock()
	rt := e.rt
	m.mu.Unlock()
	drv := m.drivers[sb.Backend]
	if rt == nil && !helperRuns(ctx, drv, sb.ID) {
		// A sandbox that needs a repair does not run, and it keeps its
		// error.
		if sb.Repair == "" && (sb.State != StateStopped || !sb.StartedAt.IsZero() || sb.KeepRunning) {
			m.update(e, func(s *Sandbox) {
				if s.State != StateStopped {
					s.State, s.Error = StateStopped, ""
				}
				s.StartedAt, s.KeepRunning = time.Time{}, false
			})
		}
		return nil
	}
	if drv == nil {
		return newError(CodeUnavailable, "", "the backend %s of sandbox %s is not available", sb.Backend, sb.Name)
	}
	// Before the stop: a daemon that ends now does not start the sandbox
	// again.
	m.update(e, func(s *Sandbox) { s.State, s.Error, s.StopReason, s.KeepRunning = StateStopping, msg, reason, false })
	if rt != nil {
		// Before the guest shutdown: the guest can close the SSH
		// connections before the sessions stop.
		rt.stopping.Store(true)
		if timeout > 0 {
			rt.shutdownGuest(ctx, timeout)
		}
		rt.stopSessions()
	}
	err := drv.Stop(ctx, sb.ID, timeout)
	if rt != nil {
		rt.stop()
	}
	m.mu.Lock()
	if e.rt == rt {
		e.rt = nil
	}
	clear(e.execs)
	m.mu.Unlock()
	if err != nil {
		xerr := newError(CodeInternal, "Try again, or remove the sandbox with force: sandpit rm -f "+sb.Name,
			"cannot stop sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
		if st, serr := drv.Status(context.WithoutCancel(ctx), sb.ID); serr == nil && st.State == backend.StateRunning {
			// It still runs: connect to it again.
			m.setState(e, StateRunning, "")
			m.cloneStarted(e)
			m.reviewWrites(e)
			m.startRuntime(e, nil)
			return xerr
		}
		m.logBook(e).endRun()
		m.update(e, func(s *Sandbox) {
			s.State, s.Error, s.StartedAt = StateError, xerr.Message, time.Time{}
			s.History = hist
		})
		return xerr
	}
	m.logBook(e).endRun()
	m.update(e, func(s *Sandbox) {
		// A Git directory that the guard could not verify stays in the
		// error of the stopped sandbox.
		s.State, s.Error, s.StartedAt = StateStopped, cmp.Or(msg, guardFailure(s)), time.Time{}
		s.History = hist
	})
	m.consumeBaseline(sb.ID, rt)
	m.endHostFiles(e)
	m.giveBackAtStop(ctx, e)
	m.kitStopped(e)
	m.runHooks(hookStop, e)
	return nil
}

func (m *manager) remove(ctx context.Context, key string, force bool) (*Operation, error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	sb, _ := m.snapshot(e)
	if xerr := checkRemoveState(sb, force); xerr != nil {
		return nil, xerr
	}
	return m.removeThen(e, force, nil)
}

// checkRemoveState refuses the remove of a running sandbox with no force, and
// of a sandbox whose state file the manager cannot read.
func checkRemoveState(sb *Sandbox, force bool) *Error {
	if !force && sb.Repair == RepairStateFile {
		return checkRepair(sb)
	}
	if !force && (sb.State == StateRunning || sb.State == StateStarting || sb.State == StateStopping) {
		return newError(CodeConflict, "Stop it first (sandpit stop "+sb.Name+"), or remove it with force (sandpit rm -f "+sb.Name+").",
			"sandbox %s is running", sb.Name)
	}
	return nil
}

// removeThen starts the remove of e. then, when it is not nil, runs after a
// remove that succeeds. It gets the last state of the sandbox, and returns
// more warnings.
func (m *manager) removeThen(e *entry, force bool, then func(context.Context, *Sandbox) []string) (*Operation, error) {
	if force {
		// A pull can wait a long time for a registry while its operation
		// holds the operation lock. A forced remove does not wait for it.
		m.mu.Lock()
		e.removeWanted = true
		if e.cancelPull != nil {
			e.cancelPull(errPullRemoved)
		}
		if e.cancelBoot != nil {
			e.cancelBoot(errPullRemoved)
		}
		m.mu.Unlock()
	}
	op, err := m.startRemove(e, force, then)
	if err != nil && force {
		m.mu.Lock()
		e.removeWanted = false
		m.mu.Unlock()
	}
	return op, err
}

// startRemove starts a remove operation. then is as in removeThen.
func (m *manager) startRemove(e *entry, force bool, then func(context.Context, *Sandbox) []string) (*Operation, error) {
	m.mu.Lock()
	id, name := e.sb.ID, e.sb.Name
	m.mu.Unlock()
	return m.runOp(OpRemove, id, name, func(ctx context.Context, opID string) (*Sandbox, *templates.Template, error) {
		if force {
			defer func() {
				m.mu.Lock()
				e.removeWanted = false
				m.mu.Unlock()
			}()
		}
		if err := lockEntry(ctx, e); err != nil {
			return nil, nil, err
		}
		defer unlockEntry(e)
		m.mu.Lock()
		gone := e.gone
		m.mu.Unlock()
		if gone {
			return nil, nil, nil
		}
		warnings, err := m.doRemove(ctx, e, force)
		if err != nil {
			sb, _ := m.snapshot(e)
			return sb, nil, err
		}
		if then != nil {
			sb, _ := m.snapshot(e)
			warnings = append(warnings, then(ctx, sb)...)
		}
		if len(warnings) > 0 {
			// The sandbox is gone: the operation shows its last state
			// with only the warnings of the remove.
			sb, _ := m.snapshot(e)
			sb.Warnings = warnings
			return sb, nil, nil
		}
		return nil, nil, nil
	})
}

// doRemove removes a sandbox. The caller holds the operation lock. It
// returns the warnings of a remove that succeeds.
func (m *manager) doRemove(ctx context.Context, e *entry, force bool) ([]string, error) {
	sb, _ := m.snapshot(e)
	if sb.Repair == RepairStateFile {
		if !force {
			return nil, checkRepair(sb)
		}
		return m.removeUnreadable(ctx, e, sb)
	}
	m.mu.Lock()
	rt := e.rt
	m.mu.Unlock()
	drv := m.drivers[sb.Backend]
	running := rt != nil
	if drv != nil {
		if st, err := drv.Status(ctx, sb.ID); err == nil && st.State == backend.StateRunning {
			running = true
		}
	}
	if running && !force {
		return nil, newError(CodeConflict, "Stop it first (sandpit stop "+sb.Name+"), or remove it with force (sandpit rm -f "+sb.Name+").",
			"sandbox %s is running", sb.Name)
	}
	// No checkpoint operation may use the checkpoints while they go. A
	// comparison and a fork from a checkpoint stop.
	m.mu.Lock()
	e.cpClosing = true
	if e.cpCancel != nil {
		e.cpCancel(errPullRemoved)
	}
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		e.cpClosing = false
		m.mu.Unlock()
	}()
	if err := lockCheckpoints(ctx, e); err != nil {
		return nil, asError(err, CodeUnavailable)
	}
	defer unlockCheckpoints(e)
	if running {
		// For the warnings of the remove.
		m.checkAtStop(ctx, e, removeStopTimeout, cloneRemoveTimeout, nil)
		sb, _ = m.snapshot(e)
	}
	// No change of the review state may write its file while the folders
	// of the sandbox go (reviewmode.go). Only a short step of a diff can
	// hold the lock, because the remove holds the operation lock.
	if err := lockReview(ctx, e); err != nil {
		return nil, asError(err, CodeUnavailable)
	}
	defer unlockReview(e)
	// The processes of a helper sandbox end because the host removes it,
	// and the helpers of a sandbox go with it (mcphelper.go).
	m.markHelperStop(e)
	defer m.kickHelpers()
	// The disk goes, so this is the last time that Sandpit can keep the
	// conversations of the agent.
	historyWarning := ""
	if m.hasHistory(sb) {
		if running {
			sb.History = m.saveHistory(ctx, e)
		}
		historyWarning = sb.History.gap()
	}
	m.setState(e, StateRemoving, "")
	// broken is the marker of the sandbox when the remove fails. After the
	// first step that deletes data, only another remove is possible: the
	// sandbox must not start with no policy rules or with no secrets.
	broken := sb.Repair
	failHint := func(hint, format string, args ...any) error {
		xerr := newError(CodeInternal, hint, format, args...)
		m.setBroken(e, broken, xerr.Message)
		return xerr
	}
	fail := func(format string, args ...any) error {
		return failHint("Try again: sandpit rm -f "+sb.Name, format, args...)
	}
	// policyFail reports rules that cannot be removed. A policy file with
	// an error stops each change of the rules until the user corrects the
	// file, so a new try alone does not help.
	policyFail := func(err error) error {
		hint := "Try again: sandpit rm -f " + sb.Name
		if errors.Is(err, policy.ErrInvalid) {
			hint = "Correct the policy file " + m.paths.PolicyFile() + ", then run: sandpit rm -f " + sb.Name
		}
		return failHint(hint, "cannot remove the policy rules of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
	}
	if running {
		if rt != nil {
			rt.stopSessions()
		}
		var serr error
		if drv != nil {
			serr = drv.Stop(ctx, sb.ID, removeStopTimeout)
		}
		if rt != nil {
			rt.stop()
		}
		m.mu.Lock()
		if e.rt == rt {
			e.rt = nil
		}
		clear(e.execs)
		m.mu.Unlock()
		if serr != nil {
			xerr := fail("cannot stop sandbox %s: %s", sb.Name, cleanText(serr.Error(), maxErrText))
			if st, err := drv.Status(context.WithoutCancel(ctx), sb.ID); err == nil && st.State == backend.StateRunning {
				// It still runs: connect to it again.
				m.setState(e, StateRunning, "")
				m.startRuntime(e, nil)
			}
			return nil, xerr
		}
		m.endHostFiles(e)
		m.kitStopped(e)
		m.runHooks(hookStop, e)
	}
	// The rules and the secrets of the scope go first, so that a new
	// sandbox with the same name never gets them.
	if m.pol != nil {
		if err := m.pol.RemoveScope(sb.Name); err != nil {
			return nil, policyFail(err)
		}
		broken = RepairRemove
		if err := m.pol.ForgetSandbox(sb.Name); err != nil {
			return nil, policyFail(err)
		}
		_ = m.setTemplateRules(sb.Name, nil, nil)
	}
	broken = RepairRemove
	// The OAuth placeholders go with the secrets, so that a new sandbox
	// with the same name never gets them. They go before the secrets:
	// Forget cancels the host logins of the scope and waits for a login
	// that is saving its record, so that removeSecrets deletes that
	// record too.
	m.forgetOAuth(sb.Name)
	if err := m.removeSecrets(sb.Name); err != nil {
		return nil, fail("cannot remove the secrets of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
	}
	// The remote of the host repository stays when its URL changed, with
	// a warning.
	warnings := m.removeRemoteWarnings(sb)
	if w := reviewRemoveWarning(sb); w != "" {
		warnings = append(warnings, w)
	}
	if historyWarning != "" {
		warnings = append(warnings, historyWarning)
	}
	warnings = append(warnings, m.kitStorageRemoved(ctx, sb)...)
	warnings = append(warnings, m.guardWarnings(sb)...)
	warnings = append(warnings, m.giveBackAtRemove(ctx, sb)...)
	m.kitRemoved(e)
	if drv != nil {
		if err := drv.Remove(ctx, sb.ID); err != nil {
			if xerr := lockedError(sb.Name, err); xerr != nil {
				m.setBroken(e, broken, xerr.Message)
				return nil, xerr
			}
			return nil, fail("cannot remove the disk of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
		}
	}
	if err := m.removeSandboxCheckpoints(sb.ID, sb.Backend); err != nil {
		return nil, fail("cannot remove the checkpoints of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
	}
	// The data folder goes last: it tells the next daemon what to remove.
	for _, d := range []string{m.paths.SandboxRuntimeDir(sb.ID), m.paths.SandboxDataDir(sb.ID)} {
		if err := os.RemoveAll(d); err != nil {
			return nil, fail("cannot remove the folder %s: %s", d, cleanText(err.Error(), maxErrText))
		}
	}
	if err := m.logBook(e).remove(); err != nil {
		m.log.Warn("cannot remove the logs of a sandbox", "sandbox", sb.Name, "err", err)
	}
	m.gw.Forget(sb.ID)
	m.guards.SandboxRemoved(sb.ID)
	m.mu.Lock()
	e.gone = true
	m.stopLeaseLocked(e)
	delete(m.byID, sb.ID)
	if m.byName[sb.Name] == e {
		delete(m.byName, sb.Name)
		m.accounts.Set(sb.Name, nil)
	}
	m.mu.Unlock()
	// The host addresses go after the entry, so that no publish can add a
	// new one.
	m.releasePorts(e, sb.ID, sb.Name)
	m.publishState(sb.ID, sb.Name, stateRemoved, "")
	// The template that the import of a moved sandbox made goes with it
	// (move_import.go).
	m.removeMovedTemplate(sb)
	// The sandbox can be the last user of a template that lost its tag, or
	// of the template of an agent file that changed.
	m.goBackground(m.pruneTemplates)
	if sb.Definition != nil && sb.Definition.Build != nil {
		m.goBackground(func() { m.pruneAgentTemplates(sb.Agent) })
	}
	return warnings, nil
}

// removeSecrets deletes the secrets of the scope of a sandbox, and the
// definitions of the custom secrets of the scope. The definitions go
// first, so that no binding of the scope is active while the values go.
func (m *manager) removeSecrets(scope string) error {
	var errs []error
	if m.custom != nil {
		if n, err := m.custom.DeleteScope(scope); err != nil {
			errs = append(errs, fmt.Errorf("custom secret definitions: %w", err))
		} else if n > 0 {
			m.log.Info("removed the custom secret definitions of the sandbox", "sandbox", scope, "count", n)
		}
	}
	if m.sec == nil {
		return errors.Join(errs...)
	}
	list, err := m.sec.List()
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, en := range list {
		if en.Scope != scope {
			continue
		}
		if err := m.sec.Delete(en.Scope, en.Name); err != nil && !errors.Is(err, secrets.ErrNotFound) {
			errs = append(errs, fmt.Errorf("secret %s: %w", en.Name, err))
		}
	}
	return errors.Join(errs...)
}
