package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/service"
	"github.com/itbm-labs/sandpit/internal/update"
	"github.com/itbm-labs/sandpit/internal/version"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// This file has the steps of sandpit setup for the host, the daemon, the
// network preset, the completion, the hint about updates and the test
// sandbox.

// ---- The host and the daemon ----

// settingsOK ends setup when the settings file has an error. A daemon that
// runs keeps its old settings, so each other step would look good, but the
// daemon does not start again.
func (s *setupRun) settingsOK(context.Context) error {
	for _, c := range s.a.checkSettings() {
		if c.Status == checkFail {
			return &setupEnd{&cmdError{msg: c.Message, hint: c.Hint + " Then run: sandpit setup"}}
		}
	}
	return nil
}

// host shows the problems of this computer, and corrects them.
func (s *setupRun) host(ctx context.Context) error { return s.correctAll(ctx, nil) }

// correctAll shows each problem of the host that setup did not show before.
// It looks again after each problem, because a correction can change the
// next one: the AppArmor profile has the path of the new runsc.
func (s *setupRun) correctAll(ctx context.Context, info *api.SystemInfo) error {
	for {
		list := s.a.hostProblems(info)
		i := slices.IndexFunc(list, func(p hostProblem) bool { return !s.handled[p.name] })
		if i < 0 {
			return nil
		}
		if err := s.correct(ctx, list[i]); err != nil {
			return err
		}
	}
}

// correct shows a problem of the host, and offers to run the commands that
// correct it.
func (s *setupRun) correct(ctx context.Context, p hostProblem) error {
	a := s.a
	s.handled[p.name] = true
	if len(p.cmds) == 0 {
		s.say(stepTodo, p.name, p.text, p.hint)
		return nil
	}
	// The command that setup shows is the command that it runs.
	canAsk := s.ask && !s.o.fix
	run, able := make([][]string, len(p.cmds)), true
	var lines []string
	for i, c := range p.cmds {
		run[i] = c
		show := c
		if p.root {
			var ok bool
			run[i], ok = a.asRoot(c, s.ask)
			able = able && ok
			show, _ = a.asRoot(c, true)
		}
		lines = append(lines, shellQuote(show))
	}
	byHand := "Run: " + strings.Join(lines, " && ")
	if !able {
		byHand = "Run as root: " + strings.Join(lines, " && ")
	}
	// The user can read the files of the commands before the answer, and run
	// the commands later.
	if p.prepare != nil {
		if err := p.prepare(); err != nil {
			s.say(stepFail, p.name, "cannot write the file for the command: "+err.Error(), p.hint)
			return nil
		}
	}
	yes := s.o.fix
	switch {
	case !able:
		yes = false
	case canAsk:
		fmt.Fprintln(a.errOut, clean(upperFirst(p.text)))
		if len(lines) == 1 {
			fmt.Fprintln(a.errOut, "This command corrects it:")
		} else {
			fmt.Fprintln(a.errOut, "These commands correct it:")
		}
		for _, l := range lines {
			fmt.Fprintln(a.errOut, "  "+clean(l))
		}
		q := "Run " + map[bool]string{true: "it", false: "them"}[len(lines) == 1] + " now?"
		if p.root && a.probes.uid() != 0 {
			q += " It can ask for your password."
		}
		var err error
		if yes, err = s.choose(ctx, q, false, false); err != nil {
			return err
		}
	}
	if !yes {
		s.say(stepTodo, p.name, p.text, byHand)
		return nil
	}
	term := a.probes.terminal
	if term == nil {
		term = runTerminal
	}
	for i, c := range run {
		if !canAsk {
			a.infof("Running: %s", clean(lines[i]))
		}
		if err := term(ctx, c, a.stdin, a.errOut); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			s.say(stepFail, p.name, "the command failed ("+err.Error()+"): "+lines[i], p.hint)
			return nil
		}
	}
	if p.after != "" {
		s.say(stepTodo, p.name, "corrected, but this session does not see it yet", p.after)
		return nil
	}
	s.restart = true
	s.say(stepOK, p.name, "corrected", "")
	return nil
}

// service makes the daemon run: as a service of the user, or in the
// background.
func (s *setupRun) service(ctx context.Context) error {
	a := s.a
	why := a.checkMovedFolders()
	if why == nil && a.probes.uid() == 0 && a.probes.goos != "windows" {
		why = noService("", "a service is never installed for root")
	}
	var st service.Status
	if why == nil {
		_, st, why = a.serviceManager(ctx, s.c)
	}
	if why != nil {
		var no *noServiceError
		if !errors.As(why, &no) {
			return &setupEnd{why}
		}
		return s.background(ctx, "It does not start at login: "+why.Error()+".")
	}
	good := st.Installed && st.Enabled && (st.Running || !serviceManaged(st.Kind)) && healthy(ctx, s.c)
	if !good {
		yes := false
		if !s.skipped(stepService) {
			var err error
			if yes, err = s.choose(ctx, "The daemon runs the sandboxes. Start it at each login, as a "+kindText(st.Kind)+"?", true, true); err != nil {
				return err
			}
		}
		if !yes {
			return s.background(ctx, "To start it at each login: sandpit daemon install.")
		}
	}
	// Install also writes the new path of the daemon after it moved.
	st, _, err := a.installService(ctx, s.c)
	if err != nil {
		return &setupEnd{err}
	}
	if err := s.restartDaemon(ctx); err != nil {
		return err
	}
	s.kind = st.Kind
	s.say(stepOK, stepService, "the daemon runs as a "+kindText(st.Kind), "")
	return nil
}

// background starts the daemon in the background, when it does not run.
func (s *setupRun) background(ctx context.Context, note string) error {
	if !healthy(ctx, s.c) {
		if err := runSub(ctx, s.a.daemonStartCmd()); err != nil {
			return &setupEnd{err}
		}
		s.restart = false
	}
	if err := s.restartDaemon(ctx); err != nil {
		return err
	}
	s.say(stepOK, stepService, "the daemon runs in the background. "+note, "")
	return nil
}

// restartDaemon starts the daemon again after a correction of the host. The
// sandboxes keep running.
func (s *setupRun) restartDaemon(ctx context.Context) error {
	if !s.restart {
		return nil
	}
	s.restart = false
	if err := s.a.stopDaemon(ctx, s.c); err != nil {
		return &setupEnd{err}
	}
	if err := s.a.startDaemon(ctx, s.c, startWait, false); err != nil {
		return &setupEnd{err}
	}
	return nil
}

func (s *setupRun) info(ctx context.Context) (*api.SystemInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, setupInfoTimeout)
	defer cancel()
	info, err := s.c.SystemInfo(ctx)
	if err != nil {
		return nil, &setupEnd{err}
	}
	return info, nil
}

// workingBackend returns the backend of a sandbox that selects none, when
// it works.
func workingBackend(info *api.SystemInfo) (api.BackendInfo, bool) {
	for _, b := range info.Backends {
		if b.Available && b.Name == info.DefaultBackend {
			return b, true
		}
	}
	return api.BackendInfo{}, false
}

// sandboxes checks that the daemon has a backend that works. When it has
// none, it looks again for problems that setup can correct.
func (s *setupRun) sandboxes(ctx context.Context) error {
	info, err := s.info(ctx)
	if err != nil {
		return err
	}
	if info.Version != version.Version && info.Version != "" {
		// For example after an update of Sandpit.
		q := fmt.Sprintf("The daemon that runs has version %s, and this command has version %s. Start the new daemon? The sandboxes keep running.", info.Version, version.Version)
		if s.restart, err = s.choose(ctx, q, true, true); err != nil {
			return err
		}
		if s.restart {
			if err := s.restartDaemon(ctx); err != nil {
				return err
			}
			if info, err = s.info(ctx); err != nil {
				return err
			}
		}
	}
	b, ok := workingBackend(info)
	if !ok && !s.skipped(stepHost) {
		if err := s.correctAll(ctx, info); err != nil {
			return err
		}
		if s.restart {
			if err := s.restartDaemon(ctx); err != nil {
				return err
			}
			if info, err = s.info(ctx); err != nil {
				return err
			}
			b, ok = workingBackend(info)
		}
	}
	if !ok {
		var why []string
		for _, c := range s.a.runChecks(ctx) {
			if c.Status == checkFail && (strings.HasPrefix(c.Name, "backend ") || c.Name == "default backend") {
				why = append(why, strings.TrimPrefix(c.Name, "backend ")+": "+c.Message)
			}
		}
		msg := "this computer cannot run a sandbox yet"
		if len(why) > 0 {
			msg += ". " + strings.Join(why, ". ")
		}
		return &setupEnd{&cmdError{msg: msg, hint: "Look at all checks with: sandpit doctor. Then run: sandpit setup"}}
	}
	s.works = true
	msg := "the backend " + b.Name + " works"
	if isMicroVM(b) {
		msg += ". Each sandbox is a microVM with its own kernel"
	}
	s.say(stepOK, stepSandboxes, msg, "")
	if p, ok := s.a.kvmProblem(); ok && !isMicroVM(b) && !s.skipped(stepHost) && !s.handled[p.name] {
		return s.correct(ctx, p)
	}
	return nil
}

// lingering keeps the daemon after a logout. It matters on a server, where
// the user logs in with SSH.
func (s *setupRun) lingering(ctx context.Context) error {
	a := s.a
	if s.kind != service.KindSystemd || !s.o.linger && !headless(a.d.Getenv, a.probes.goos) {
		if s.o.linger {
			s.say(stepSkip, stepLinger, "only a systemd user service needs it", "")
		}
		return nil
	}
	l, on := a.lingerState(ctx, s.c)
	switch {
	case l == nil || on == nil && !s.o.linger:
		return nil
	case on != nil && *on:
		s.say(stepOK, stepLinger, "the sandboxes keep running after you log out", "")
		return nil
	}
	yes := s.o.linger
	if !yes {
		var err error
		if yes, err = s.choose(ctx, "systemd stops the daemon and the sandboxes when you log out. Keep them running?", true, false); err != nil {
			return err
		}
	}
	if !yes {
		s.say(stepSkip, stepLinger, "the sandboxes stop when you log out. To keep them: sandpit daemon install --linger", "")
		return nil
	}
	if err := l.EnableLinger(ctx); err != nil {
		return s.correct(ctx, hostProblem{name: stepLinger, root: true, optional: true,
			text: "only an administrator can let your sandboxes run after you log out.",
			cmds: [][]string{a.lingerCommand()}, hint: clean(err.Error())})
	}
	s.say(stepOK, stepLinger, "the sandboxes keep running after you log out", "")
	return nil
}

// ---- The network preset ----

// preset sets the network preset. The daemon uses balanced until a person
// selects a preset, and setup asks only then.
func (s *setupRun) preset(ctx context.Context) error {
	p, err := s.c.GetPolicy(ctx)
	if err != nil {
		return err
	}
	list, fixed := s.allowedPresets(ctx)
	chosen := s.presetChosen()
	want := api.Preset(s.o.preset)
	if want == "" {
		switch {
		case fixed:
			s.say(stepOK, stepPreset, fmt.Sprintf("%s, from your organisation (%s)", p.Default, presetHelp(p.Default)), "")
			return nil
		case !chosen && s.ask:
			opts := make([]option, len(list))
			for i, x := range list {
				opts[i] = option{string(x), upperFirst(presetHelp(x)) + "."}
				if x == api.DenyAll {
					opts[i].text += " Each agent has rules for its model, and you add the rules for the other hosts."
				}
			}
			i, err := s.selectOne(ctx, "Which hosts can the sandboxes open? You can change this at any time.", opts, max(0, slices.Index(list, p.Default)))
			if err != nil {
				return err
			}
			want = list[i]
		case !chosen && !s.o.yes:
			s.say(stepOK, stepPreset, fmt.Sprintf("%s, the default (%s)", p.Default, presetHelp(p.Default)), "")
			return nil
		default:
			want = p.Default
		}
	}
	if want != p.Default || !chosen {
		if p, err = s.c.UpdatePolicy(ctx, api.PolicyUpdate{Default: &want}); err != nil {
			return err
		}
	}
	s.say(stepOK, stepPreset, fmt.Sprintf("%s (%s)", p.Default, presetHelp(p.Default)), "")
	return nil
}

// allowedPresets returns the presets that the organisation policy lets the
// user select. fixed is true when it sets the preset.
func (s *setupRun) allowedPresets(ctx context.Context) (list []api.Preset, fixed bool) {
	org, err := s.c.OrgPolicy(ctx)
	if err != nil || org.State != api.OrgPolicyStateActive {
		return presets, false
	}
	list = presets
	if org.MaxPreset != nil {
		// From the narrowest preset to the widest one.
		order := []api.Preset{api.DenyAll, api.Balanced, api.AllowAll}
		if i := slices.Index(order, *org.MaxPreset); i >= 0 {
			list = slices.DeleteFunc(slices.Clone(presets), func(p api.Preset) bool { return slices.Index(order, p) > i })
		}
	}
	return list, org.Preset != nil
}

// presetChosen tells if policy.yaml has a preset.
func (s *setupRun) presetChosen() bool {
	p, err := s.a.d.Paths()
	if err != nil {
		return false
	}
	data, err := readSmallFile(p.PolicyFile(), 1<<20)
	if err != nil {
		return false
	}
	var f struct {
		Default string `yaml:"default"`
	}
	return yaml.Unmarshal(data, &f) == nil && f.Default != ""
}

// ---- The completion, the updates and the test ----

func (s *setupRun) completion(ctx context.Context) error {
	p, ok, err := s.a.completionFor(s.root)
	switch {
	case err != nil:
		return err
	case !ok:
		if s.o.completion {
			s.say(stepSkip, stepCompletion, "setup knows the completion of bash, zsh and fish only. See: sandpit completion --help", "")
		}
		return nil
	case p.installed != "":
		s.completionOn(p, "on in "+p.shell)
		return nil
	}
	yes := s.o.completion || p.old
	if !yes {
		if yes, err = s.choose(ctx, p.question(), true, false); err != nil {
			return err
		}
	}
	if !yes {
		s.say(stepSkip, stepCompletion, "off. To turn it on: sandpit setup --completion", "")
		return nil
	}
	if err := p.install(); err != nil {
		return err
	}
	s.completionOn(p, "on in "+p.shell+", in each new terminal ("+p.file+")")
	return nil
}

// completionOn tells that the file of the completion is there, and which
// package the shell also needs.
func (s *setupRun) completionOn(p completionPlan, msg string) {
	if need := s.a.completionNeeds(p); need != "" {
		s.say(stepTodo, stepCompletion, "the file for "+p.shell+" is there, but "+p.shell+" reads it only with the package bash-completion, which is not installed", need)
		return
	}
	s.say(stepOK, stepCompletion, msg, "")
}

// updates offers the hint about new versions (updatehint.go). The default
// is off, because Sandpit makes no connection of its own that the user did
// not ask for. Setup asks only one time: an answer writes the key.
func (s *setupRun) updates(ctx context.Context) error {
	a := s.a
	if _, released := update.Release(version.Version); !released && !s.o.updates {
		return nil // A build from source shows no hint.
	}
	p, err := a.d.Paths()
	if err != nil {
		return err
	}
	key, err := config.FindKey("updates.check")
	if err != nil {
		return err
	}
	// Only the CLI uses the key, so its own file has it.
	f := &settingsFile{path: p.SettingsFile(), c: s.c}
	cur, data, err := f.load()
	if err != nil {
		return err
	}
	on, asked := cur.Updates.Check, key.InFile(data)
	want := on || s.o.updates
	if !asked && !want {
		if want, err = s.choose(ctx, "Look for a new version of Sandpit one time each day? This asks GitHub for the latest release. It sends no data about you or this computer.", false, false); err != nil {
			return err
		}
	}
	if want != on || !asked && s.ask {
		ch := api.SettingsChange{Set: &[]api.SettingValue{{Key: key.Name, Values: []string{strconv.FormatBool(want)}}}}
		if _, err := a.changeFile(ctx, f, ch); err != nil {
			return err
		}
		// The daemon only shows the key, so an error does not matter.
		_, _ = s.c.ReloadDaemon(ctx)
	}
	if want {
		s.say(stepOK, stepUpdates, "a command tells you when there is a new version", "")
	} else {
		s.say(stepSkip, stepUpdates, "no hint about new versions. To look for one: sandpit upgrade --check", "")
	}
	return nil
}

// testPrefix is the start of the name of the test sandbox.
const testPrefix = "sandpit-setup-"

// test starts a small sandbox, runs a command in it and removes it.
func (s *setupRun) test(ctx context.Context) error {
	tpl, size := s.template, ""
	if tpl == "" {
		tpl, size = testImage, " from the small image "+testImage
	}
	s.a.infof("Starting a test sandbox%s...", size)
	took, err := s.testSandbox(ctx, tpl)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		_, msg, hint := classify(err)
		if h := s.proxyHint(ctx, msg); h != "" {
			hint = h
		}
		if hint == "" || strings.Contains(hint, testPrefix) {
			// Setup removed the test sandbox, so it has no logs of its own.
			hint = "Look at the log of the daemon: sandpit daemon logs --tail 20"
		}
		return &cmdError{msg: "the test sandbox does not work: " + msg, hint: hint}
	}
	s.say(stepOK, stepTest, fmt.Sprintf("a sandbox started and ran a command in %.1f seconds", took.Seconds()), "")
	return nil
}

// testSandbox makes a sandbox from the template tpl, runs a command in it
// and removes it. It returns the time from the create to the end of the
// command.
func (s *setupRun) testSandbox(ctx context.Context, tpl string) (took time.Duration, err error) {
	a, c := s.a, s.c
	name, mode := testPrefix+randomHex(3), api.Mountless
	tctx, cancel := context.WithTimeout(ctx, setupTestTimeout)
	defer cancel()
	begin := time.Now()
	op, err := c.CreateSandbox(tctx, api.SandboxCreate{Agent: "shell", Name: &name, Mode: &mode, Template: &tpl, Start: ptr(true),
		Resources: &api.Resources{Cpus: ptr(1), MemoryBytes: ptr(int64(512 << 20))}})
	if err != nil {
		return 0, err
	}
	defer func() {
		if rerr := a.removeTest(ctx, c, op.Id, name); rerr != nil {
			a.warnf("cannot remove the test sandbox %s: %s. Remove it with: sandpit rm -f %s", name, apiMessage(rerr), name)
		}
	}()
	if _, err := a.waitOp(tctx, c, op.Id, "test"); err != nil {
		return 0, err
	}
	// The sandbox gives the output, so the size has a limit.
	var out strings.Builder
	if err := s.execTest(tctx, name, &limitedWriter{w: &out, n: 1024}); err != nil {
		return 0, err
	}
	if strings.TrimSpace(out.String()) != "ok" {
		return 0, errors.New("the command in the sandbox gave no output")
	}
	return time.Since(begin), nil
}

func (s *setupRun) execTest(ctx context.Context, name string, out io.Writer) error {
	x, err := s.c.CreateExec(ctx, name, api.ExecCreate{Cmd: &[]string{"sh", "-c", "echo ok"}, User: ptr("root")})
	if err != nil {
		return err
	}
	sess, err := s.c.Attach(ctx, x.Id, client.AttachOptions{Stdout: out, Stderr: io.Discard})
	if err != nil {
		return err
	}
	defer sess.Close()
	code, err := sess.Wait()
	if err == nil && code != 0 {
		err = fmt.Errorf("the command in the sandbox failed with exit code %d", code)
	}
	return err
}

// limitedWriter keeps the first n bytes, and drops the rest.
type limitedWriter struct {
	w io.Writer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	keep := p[:min(len(p), l.n)]
	l.n -= len(keep)
	if _, err := l.w.Write(keep); err != nil {
		return 0, err
	}
	return len(p), nil
}

// removeTest removes the test sandbox, also after Ctrl-C. The daemon can
// remove a sandbox only after the end of its create.
func (a *app) removeTest(ctx context.Context, c *client.Client, create, name string) error {
	if ctx.Err() != nil {
		fmt.Fprintln(a.errOut, "Removing the test sandbox...")
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	_, _ = c.Wait(cctx, create)
	op, err := c.RemoveSandbox(cctx, name, true)
	if err == nil {
		_, err = c.Wait(cctx, op.Id)
	}
	if client.IsNotFound(err) {
		return nil
	}
	return err
}
