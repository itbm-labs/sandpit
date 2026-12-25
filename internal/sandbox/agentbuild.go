package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/agentdef"
	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/templates"
)

// The template of an agent file with install lines.
//
// The first create of a sandbox makes the template, as a part of the create
// operation: it starts a builder from the base image, runs each install
// line in it, stops it, and saves its disk as the template
// (agentdef.Build.Ref names it). The later creates find the template in the
// store. Another base image or another install line gives another name, so
// the next create makes a new template.
//
// The builder is a helper sandbox of the kind HelperKindBuild, and its
// parent is the sandbox that is being made. It has no workspace, no
// credentials, no Docker Engine and no MCP gateway, so an install line of a
// file from the internet can read nothing of the user. It reaches the hosts
// of build.hosts and the hosts that the network policy allows. The create
// removes it in each case. The helper loop removes a builder that a stopped
// daemon left, because the create that needs it is gone.

const (
	// HelperKindBuild is the kind of a helper sandbox that makes the
	// template of an agent file.
	HelperKindBuild = "build"

	// defaultAgentBuildTimeout limits one build, with the pull of the base
	// image.
	defaultAgentBuildTimeout = time.Hour
	// builderReadyTimeout limits the boot steps of a builder, and
	// builderReadyPause is the time between two questions.
	builderReadyTimeout = 10 * time.Minute
	builderReadyPause   = 100 * time.Millisecond
	// builderRemoveTimeout limits the wait for the remove of a builder.
	builderRemoveTimeout = time.Minute
	// maxBuildLog limits the log file of a build.
	maxBuildLog = 8 << 20
	// maxBuildLine limits one line of the output in the log file. The rest
	// of a longer line is lost.
	maxBuildLine = 4 << 10
	// buildTailLines is the number of the last output lines that the error
	// of an install line shows.
	buildTailLines = 5
	// buildProgressInterval is the shortest time between two progress texts
	// with an output line.
	buildProgressInterval = 500 * time.Millisecond
	// builderSuffix ends the name of a builder.
	builderSuffix = "-build"
)

// errAgentBuildTimeout is the cause of the context of a build that took
// longer than the limit.
var errAgentBuildTimeout = errors.New("the build took too long")

// agentBuild is the build of the template of an agent file.
type agentBuild struct {
	agent string
	build *agentdef.Build
	// base is the normalised reference of the base image (setBase). It is
	// empty while the version of the built-in agent is not known.
	base string
}

// setBase sets the base image of the build, and returns the name of the
// template that the build makes from it. An error is an *Error.
func (b *agentBuild) setBase(ref string) (string, error) {
	base, err := templates.NormaliseRef(ref)
	if err != nil {
		return "", errInvalid("Correct build.base in the agent file.", "bad base image %q of the agent %s: %s",
			cleanText(ref, 256), b.agent, cleanText(err.Error(), maxErrText))
	}
	b.base = base
	return b.build.Ref(b.agent, base), nil
}

// neededTemplate returns the template that must be on the host, or in a
// registry, before a create: ref, or the base image of the build b when the
// store does not have ref. b can be nil.
func (m *manager) neededTemplate(ref string, b *agentBuild) string {
	if b == nil {
		return ref
	}
	if m.tpl != nil {
		if _, err := m.tpl.Get(ref); err == nil {
			return ref
		}
	}
	return b.base
}

// refuseAgentPull returns an error when ref is the name of a template that
// the daemon makes from an agent file: no registry has it.
func refuseAgentPull(ref string) *Error {
	name, ok := agentdef.IsBuildRef(ref)
	if !ok {
		return nil
	}
	return newError(CodeNotFound, "The daemon makes this template at the next create of a sandbox with the agent. Run: sandpit run "+name,
		"the template %s is not on this host; it comes from the agent file of %s, not from a registry", cleanText(ref, 256), name)
}

// buildAgentTemplate returns the template ref of the build b for the new
// sandbox e, and makes it when the store does not have it. It holds the
// template until release runs, as resolveTemplate does. pull is the pull
// policy for the base image. The caller holds the operation lock of e.
func (m *manager) buildAgentTemplate(ctx context.Context, e *entry, b *agentBuild, ref string, pull PullPolicy, progress func(string)) (*templates.Template, func(), error) {
	if m.tpl == nil {
		return nil, nil, newError(CodeUnavailable, "", "the template store is not available")
	}
	if t, release, ok := m.storedBuild(ctx, b, ref); ok {
		return t, release, nil
	}
	// A forced remove of the sandbox stops the build.
	cctx, done, ok := m.stopOnRemove(ctx, e)
	if !ok {
		return nil, nil, agentBuildError(b, errPullRemoved)
	}
	defer done()
	bctx, cancel := context.WithTimeoutCause(cctx, m.agentBuildTimeout, errAgentBuildTimeout)
	defer cancel()
	progress("making the template of the agent " + b.agent)
	// Two creates can need the template at the same time. One makes it.
	unlock, err := m.lockHelperKey(bctx, "agent-build/"+ref)
	if err != nil {
		return nil, nil, agentBuildError(b, context.Cause(bctx))
	}
	defer unlock()
	if t, release, ok := m.storedBuild(ctx, b, ref); ok {
		return t, release, nil
	}
	if err := m.runAgentBuild(bctx, e, b, ref, pull, progress); err != nil {
		if bctx.Err() != nil {
			err = context.Cause(bctx)
		}
		return nil, nil, agentBuildError(b, err)
	}
	t, release, err := m.tpl.Acquire(ctx, ref)
	if err != nil {
		return nil, nil, newError(CodeConflict, "Make the sandbox again.", "the template of the agent %s was removed while the sandbox was being made", b.agent)
	}
	m.goBackground(func() { m.pruneAgentTemplates(b.agent) })
	return t, release, nil
}

// storedBuild returns the template ref of the build b when the store has it.
// When a signature rule counts for the base image, the template must come from
// the base image that the store has now, and that image must obey the rules.
// Else the build runs again, and the create of the builder checks the base
// image. The caller must call release when ok is true.
func (m *manager) storedBuild(ctx context.Context, b *agentBuild, ref string) (t *templates.Template, release func(), ok bool) {
	t, release, err := m.tpl.Acquire(ctx, ref)
	if err != nil {
		return nil, nil, false
	}
	if m.needsSigned(b.base) {
		base, err := m.tpl.Get(b.base)
		if err != nil || m.checkSigned(b.base, base, "") != nil || t.Config.Labels[templates.LabelBaseDigest] != base.Digest {
			release()
			return nil, nil, false
		}
	}
	return t, release, true
}

// buildPersonal is buildAgentTemplate with the personal setup of r on top of
// the template. r can be nil. The setup is never under the install lines: a
// line of a file from the internet must not read the dotfiles of the user. It
// returns the reference of the template, and the warnings of the setup.
func (m *manager) buildPersonal(ctx context.Context, e *entry, r *personalRequest, b *agentBuild, ref string, pull PullPolicy, progress func(string)) (*templates.Template, string, []string, func(), error) {
	t, release, err := m.buildAgentTemplate(ctx, e, b, ref, pull, progress)
	if err != nil || r == nil {
		return t, ref, nil, release, err
	}
	on := *r
	on.template, on.pull = ref, ""
	p, warnings, ok, err := m.personalTemplate(ctx, e, &on, progress)
	if err != nil {
		release()
		return nil, "", nil, nil, err
	}
	if !ok {
		return t, ref, warnings, release, nil
	}
	defer release()
	got, free, err := m.resolveTemplate(ctx, e, p.template, "", progress)
	if err != nil {
		return nil, "", nil, nil, err
	}
	return got.tpl, got.ref, warnings, free, nil
}

// agentBuildError maps an error of a build.
func agentBuildError(b *agentBuild, err error) error {
	switch {
	case errors.Is(err, errPullRemoved):
		return newError(CodeUnavailable, "", "the build of the template of the agent %s stopped: %v", b.agent, errPullRemoved)
	case errors.Is(err, errAgentBuildTimeout):
		return newError(CodeUnavailable, "Use fewer or faster install lines, or an image that has the agent (the key image).",
			"the build of the template of the agent %s did not finish in the time limit", b.agent)
	}
	return asError(err, CodeInternal)
}

// runAgentBuild makes the template ref of the build b in a builder for the
// sandbox e.
func (m *manager) runAgentBuild(ctx context.Context, e *entry, b *agentBuild, ref string, pull PullPolicy, progress func(string)) error {
	parent, _ := m.snapshot(e)
	out := m.openBuildLog(b.agent)
	defer out.close()

	progress("starting a builder for the agent " + b.agent + " from " + b.base)
	m.mu.Lock()
	name, xerr := m.allocNameLocked(builderName(parent.Name))
	m.mu.Unlock()
	if xerr != nil {
		return xerr
	}
	op, err := m.create(ctx, CreateRequest{
		Agent:     helperAgent,
		Name:      name,
		Mode:      ModeMountless,
		Template:  b.base,
		Pull:      pull,
		Backend:   parent.Backend,
		Resources: parent.Resources,
		Start:     true,
		NoMCP:     true,
		helper: &helperPlan{
			info:  HelperInfo{Kind: HelperKindBuild, Parent: parent.Name, ParentID: parent.ID},
			allow: b.build.Hosts,
		},
	})
	if err != nil {
		return err
	}
	id := op.Target
	defer m.removeBuilder(id, name)
	if err := m.waitOp(ctx, op.ID); err != nil {
		return builderError(b, err)
	}
	be, xerr := m.lookup(id)
	if xerr != nil {
		return xerr
	}
	if err := m.waitBuilder(ctx, be, b); err != nil {
		return err
	}
	sb, _ := m.snapshot(be)
	exp, xerr := m.saveExporter(sb)
	if xerr != nil {
		xerr.Hint = "Use an image that has the agent (the key image of the agent file). " + xerr.Hint
		return xerr
	}
	for i, in := range b.build.Install {
		step := fmt.Sprintf("installing the agent %s (%d of %d)", b.agent, i+1, len(b.build.Install))
		progress(step)
		out.start(in.Run, func(line string) { progress(step + ": " + line) })
		code, err := m.runInstall(ctx, sb, in, out)
		if err != nil {
			return err
		}
		if code != 0 {
			return installError(b, i, code, out)
		}
	}
	if err := lockEntry(ctx, be); err != nil {
		return err
	}
	defer unlockEntry(be)
	if xerr := m.checkGone(be); xerr != nil {
		return xerr
	}
	progress("saving the template of the agent " + b.agent)
	m.markHelperStop(be)
	// The context of the daemon: a cancel does not leave the builder half
	// stopped.
	if err := m.doStop(m.ctx, be, defaultStopTimeout); err != nil {
		return err
	}
	// The work folder of an image can hold the program of the agent, so
	// the template keeps it.
	_, warnings, err := m.saveLayer(ctx, be, exp, ref, SaveRequest{IncludeWorkspace: true}, nil, progress)
	if err != nil {
		return err
	}
	for _, w := range warnings {
		m.log.Info("the template of an agent file has a warning", "agent", b.agent, "warning", w)
	}
	m.log.Info("made the template of an agent file", "agent", b.agent, "ref", ref, "base", b.base)
	return nil
}

// waitBuilder waits until the boot steps of the guest of the builder be are
// done. With a large base image on a busy host, they can take longer than
// one call may take. An install line must not start two times, so the wait
// asks for the status of the agent session, which changes nothing in the
// guest. Each guest agent answers it only after its boot steps, and a
// refusal, for example "no exec agent", is an answer too.
func (m *manager) waitBuilder(ctx context.Context, be *entry, b *agentBuild) error {
	wctx, cancel := context.WithTimeout(ctx, builderReadyTimeout)
	defer cancel()
	for {
		rt, xerr := m.guestRuntime(be)
		if xerr != nil {
			return builderError(b, xerr)
		}
		resp, err := rt.call(wctx, guestproto.Request{Op: guestproto.OpExecStatus, ExecID: guestproto.AgentExecID})
		if err == nil || resp.Error != "" && guestCallError(rt.name, resp, err).Code != CodeConflict {
			return nil
		}
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-wctx.Done():
			return newError(CodeUnavailable, "Try again when the host has less work.",
				"the builder of the agent %s was not ready after %s", b.agent, builderReadyTimeout)
		case <-time.After(builderReadyPause):
		}
	}
}

// builderName returns the name of the builder of the sandbox parent.
func builderName(parent string) string {
	// allocNameLocked can add a suffix.
	const room = len("-0000")
	name := parent[:min(len(parent), maxNameLen-len(builderSuffix)-room)]
	return strings.TrimRight(name, "-.") + builderSuffix
}

// builderError adds the agent to the error of the create of a builder.
func builderError(b *agentBuild, err error) error {
	xerr := *asError(err, CodeInternal)
	xerr.Message = "cannot start the builder of the agent " + b.agent + ": " + xerr.Message
	return &xerr
}

// installError is the error of the install line i that ended with code.
func installError(b *agentBuild, i, code int, out *buildOutput) *Error {
	what := fmt.Sprintf("the install line %d of the agent %s", i+1, b.agent)
	if code < 0 {
		return newError(CodeUnavailable, "Try again.", "the connection to the builder closed during %s", what)
	}
	msg := fmt.Sprintf("%s failed with exit code %d (%s)", what, code, cleanText(strings.TrimSpace(b.build.Install[i].Run), 80))
	if tail := cleanText(strings.Join(out.tail, " "), maxErrText); tail != "" {
		msg += ": " + tail
	}
	hint := "Correct the install line in the agent file."
	if out.path != "" {
		hint += " The complete output is in " + out.path + "."
	}
	return newError(CodeInvalid, hint+" When the policy stops a host that the build needs, add the host to build.hosts.", "%s", msg)
}

// removeBuilder removes the builder with force and waits for the remove. It
// has its own time limit, because it also runs after a cancel. When the
// daemon stops, the next daemon removes the builder (checkHelpers).
func (m *manager) removeBuilder(id, name string) {
	ctx, cancel := context.WithTimeout(m.ctx, builderRemoveTimeout)
	defer cancel()
	op, err := m.remove(ctx, id, true)
	if err == nil {
		err = m.waitOp(ctx, op.ID)
	}
	if err != nil && asError(err, CodeInternal).Code != CodeNotFound {
		m.log.Warn("cannot remove the builder of an agent template", "sandbox", name, "err", err)
	}
}

// installEnv is the environment of the install lines: no questions and no
// colours.
var installEnv = map[string]string{"DEBIAN_FRONTEND": "noninteractive", "NO_COLOR": "1"}

// runInstall runs an install line in the builder sb and returns its exit
// code, or -1 when the connection to the guest closed. The first command of
// the line that fails ends it (sh -e). The error is not nil only when ctx
// ended or when the line did not start.
func (m *manager) runInstall(ctx context.Context, sb *Sandbox, in agentdef.Install, out *buildOutput) (int, error) {
	req := ExecRequest{
		// The outer shell joins the error output with the output, so that
		// the log has their lines in the right order.
		Cmd:     []string{"sh", "-c", `exec sh -ec "$1" 2>&1`, "sh", in.Run},
		Env:     maps.Clone(installEnv),
		Workdir: "/",
		User:    agentdef.UserRoot,
	}
	if in.User == agentdef.UserAgent {
		_, home, _, _ := m.agentIdentity(sb)
		req.User, req.Workdir = "", home
	}
	p, err := m.startHelperExec(ctx, sb.ID, req)
	if err != nil {
		return -1, err
	}
	stop := context.AfterFunc(ctx, p.Kill)
	defer stop()
	_ = p.Stdin().Close()
	_, _ = io.Copy(out, p.Stdout())
	out.flush()
	select {
	case <-p.Done():
	case <-ctx.Done():
		// A guest that does not answer cannot hold the create: the remove
		// of the builder ends the process.
		select {
		case <-p.Done():
		case <-time.After(helperKillGrace):
		}
	}
	if ctx.Err() != nil {
		return -1, context.Cause(ctx)
	}
	return p.ExitCode(), nil
}

// pruneAgentTemplates removes the templates that the daemon made for an
// agent file and that neither the file nor a sandbox uses: the ones of
// earlier install lines, of an earlier base image and of a removed file.
func (m *manager) pruneAgentTemplates(agent string) {
	if m.tpl == nil {
		return
	}
	keep := ""
	switch f, err := m.agents.Get(agent); {
	case err == nil && f.Def.Build != nil:
		c, xerr := m.defaultTemplate(f.Def.Adapter(nil), f.Def, m.settings(), "", display.Size{})
		if xerr != nil || c.version != nil {
			return
		}
		keep = c.ref
	case err != nil && !errors.Is(err, agentdef.ErrNotFound):
		// The user edits the file.
		return
	}
	for _, t := range m.tpl.List() {
		for _, ref := range t.Refs {
			if name, ok := agentdef.IsBuildRef(ref); !ok || name != agent || ref == keep {
				continue
			}
			switch err := m.tpl.Remove(ref, m.digestInUse); {
			case err == nil:
				m.log.Info("removed an old template of an agent file", "agent", agent, "ref", ref)
			case !errors.Is(err, templates.ErrInUse) && !errors.Is(err, templates.ErrNotFound):
				m.log.Warn("cannot remove an old template of an agent file", "agent", agent, "ref", ref, "err", err)
			}
		}
	}
}

// templateAgent returns the agent of a template: the agent of the file that
// the daemon made it from, else the agent of its label.
func templateAgent(t *templates.Template) string {
	for _, ref := range t.Refs {
		if name, ok := agentdef.IsBuildRef(ref); ok {
			return name
		}
	}
	return t.Config.Labels[templates.LabelAgentName]
}

// ansiSequence matches a terminal escape sequence: a colour, a cursor
// movement or a title. cleanText would leave its text in the log.
var ansiSequence = regexp.MustCompile("\x1b(\\[[0-?]*[ -/]*[@-~]|\\][^\x07\x1b]*(\x07|\x1b\\\\)?|[@-Z\\\\-_])")

// buildOutput takes the output of the install lines of one build. It writes
// the log file and keeps the last lines. The output is untrusted guest
// data, so each line is cleaned. It is not safe for concurrent use.
type buildOutput struct {
	// path is the log file, or empty when the daemon cannot write it.
	path string
	file *os.File
	left int64
	line []byte
	tail []string
	show func(line string)
	last time.Time
}

// openBuildLog opens the log file of a build of an agent. It replaces the
// log of the last build. A build with no log file goes on.
func (m *manager) openBuildLog(agent string) *buildOutput {
	o := &buildOutput{left: maxBuildLog}
	name := m.paths.AgentBuildLog(agent)
	err := os.MkdirAll(filepath.Dir(name), 0o700)
	if err == nil {
		o.file, err = os.OpenFile(name, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	}
	if err != nil {
		m.log.Warn("cannot write the log of an agent build", "agent", agent, "err", err)
		o.file = nil
		return o
	}
	o.path = name
	return o
}

func (o *buildOutput) close() {
	if o.file != nil {
		_ = o.file.Close()
	}
}

// start starts the output of the install line run. show gets an output line
// from time to time.
func (o *buildOutput) start(run string, show func(line string)) {
	o.tail, o.line = nil, o.line[:0]
	o.show, o.last = show, time.Time{}
	for _, l := range strings.Split(strings.TrimRight(run, "\n"), "\n") {
		o.log("$ " + cleanText(l, maxBuildLine))
	}
}

// Write takes output. A carriage return also ends a line, because a
// progress bar writes one line many times.
func (o *buildOutput) Write(b []byte) (int, error) {
	for _, c := range b {
		switch {
		case c == '\n' || c == '\r':
			o.flush()
		case len(o.line) < maxBuildLine:
			o.line = append(o.line, c)
		}
	}
	return len(b), nil
}

// flush ends the line.
func (o *buildOutput) flush() {
	l := cleanText(ansiSequence.ReplaceAllString(string(o.line), ""), maxBuildLine)
	o.line = o.line[:0]
	if l == "" {
		return
	}
	o.log(l)
	if o.tail = append(o.tail, l); len(o.tail) > buildTailLines {
		o.tail = slices.Delete(o.tail, 0, 1)
	}
	if now := time.Now(); o.show != nil && now.Sub(o.last) >= buildProgressInterval {
		o.last = now
		o.show(l)
	}
}

// log writes a line to the log file, up to maxBuildLog bytes.
func (o *buildOutput) log(l string) {
	if o.file == nil || o.left <= 0 {
		return
	}
	n, err := io.WriteString(o.file, l+"\n")
	if o.left -= int64(n); err != nil {
		o.left = 0
	}
}
