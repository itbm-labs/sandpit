package cli

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/envfile"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/internal/workspace"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// The options of run and create for a sandbox that exists. Most options are
// for a new sandbox only. run uses the sandbox that exists and tells which
// options have no effect. create stops, because a script that asks for a
// sandbox with 8 GiB must not get one with 4 GiB.

// otherOption is an option of run or create that a sandbox that exists does
// not have, or perhaps does not have.
type otherOption struct {
	// flag is the option as the user knows it: "--cpus 4".
	flag string
	// now is the value of the sandbox, or "" when the option has no short
	// value.
	now string
	// update is the option of sandpit update that gives the sandbox the new
	// value, or "" when only a new sandbox can have it.
	update string
	// add tells how to give the sandbox the option with another command than
	// sandpit update, or is "".
	add string
	// unknown tells that the daemon does not show the value of the sandbox.
	// So the CLI cannot tell if the value is another one.
	unknown bool
	// daemon tells that the daemon compares the option at a create, and
	// refuses another value.
	daemon bool
}

func (o otherOption) String() string {
	if o.now == "" {
		return o.flag
	}
	return fmt.Sprintf("%s (it has %s)", o.flag, o.now)
}

// microVMs are the backends that --backend microvm can select.
var microVMs = []string{"libkrun", "vz", "openvmm"}

// otherOptions returns the options in the command line of run or create that
// the sandbox sb does not have. pathGiven tells that the user gave a PATH.
func (a *app) otherOptions(cmd *cobra.Command, f *createFlags, req *api.SandboxCreate, sb *api.Sandbox, pathGiven bool) []otherOption {
	var out []otherOption
	add := func(o otherOption) { out = append(out, o) }
	// An update that waits for a restart counts: the user asked for it.
	now := client.AfterStart(*sb)
	fs := cmd.Flags()
	remote := a.remote()

	if pathGiven && req.Workspace != nil && !remote && !sameHostFolder(str(sb.Workspace), *req.Workspace) {
		add(otherOption{flag: "the PATH " + *req.Workspace, now: orNone(str(sb.Workspace))})
	}
	have := sb.Template.Ref
	if sb.Kit != nil && val(sb.Kit.AgentBase) {
		// The template under the mixin kits.
		have = str(sb.Kit.AgentTemplate)
	}
	if req.Template != nil && normalKitRef(have) != normalKitRef(*req.Template) {
		o := otherOption{flag: "--template " + *req.Template, now: orNone(have)}
		base, short := officialtemplates.LookupBase(*req.Template)
		short = short && sb.Template.Base != nil
		if short {
			o.now = "the base template " + *sb.Template.Base
			if base.Name == officialtemplates.BaseDocker {
				o.add = "To add Docker to the sandbox, run: sandpit exec -u root " + sb.Name + " -- sandpit-add-docker"
			}
		}
		// A base template with more than the option asks for is no change.
		if !short || !officialtemplates.BaseCovers(*sb.Template.Base, base.Name) {
			add(o)
		}
	}
	if b := str(req.Backend); b != "" && b != "auto" && b != sb.Backend && !(b == "microvm" && slices.Contains(microVMs, sb.Backend)) {
		add(otherOption{flag: "--backend " + b, now: orNone(sb.Backend)})
	}
	if r := req.Resources; r != nil {
		if n := r.Cpus; n != nil && *n != val(now.Resources.Cpus) {
			o := otherOption{flag: fmt.Sprintf("--cpus %d", *n), update: fmt.Sprintf("--cpus %d", *n)}
			if v := now.Resources.Cpus; v != nil {
				o.now = fmt.Sprint(*v)
			}
			add(o)
		}
		for _, l := range []struct {
			flag, val string
			want, has *int64
		}{{"--memory ", f.memory, r.MemoryBytes, now.Resources.MemoryBytes}, {"--disk ", f.disk, r.DiskBytes, now.Resources.DiskBytes}} {
			if l.want == nil || *l.want == val(l.has) {
				continue
			}
			o := otherOption{flag: l.flag + l.val, update: l.flag + l.val}
			if l.has != nil {
				o.now = humanSize(*l.has)
			}
			add(o)
		}
	}
	if sameAccounts(sb, req.Accounts) != nil {
		// run stops before, with this error.
		add(otherOption{flag: "--account " + accountsText(*req.Accounts), now: orNone(accountsText(val(sb.Accounts))), daemon: true})
	}
	for _, m := range deref(req.Mounts) {
		i := envfile.MountAt(now.Mounts, m.Destination)
		if i >= 0 && sameFolder(now.Mounts[i].Source, m.Source, remote) && val(now.Mounts[i].ReadOnly) == val(m.ReadOnly) {
			continue
		}
		v := m.Source + ":" + m.Destination
		if val(m.ReadOnly) {
			v += ":ro"
		}
		o := otherOption{flag: "--mount " + v, update: "--mount " + shellquote.Word(v)}
		if sb.Kit != nil {
			// The kits set the mounts. The daemon refuses another mount.
			o.update = ""
		}
		add(o)
	}
	for _, s := range deref(req.Shadows) {
		if hasShadow(&now, s) {
			continue
		}
		hidden, known := a.patternHidden(cmd.Context(), &now, s)
		if hidden {
			continue
		}
		o := otherOption{flag: "--shadow " + s, update: "--shadow " + shellquote.Word(s), unknown: !known}
		if sb.Kit != nil {
			o.update = ""
		}
		add(o)
	}
	if p := req.RestartPolicy; p != nil && *p != restartPolicy(sb) {
		add(otherOption{flag: "--restart " + string(*p), now: string(restartPolicy(sb)), update: "--restart " + string(*p)})
	}
	if n := req.IdleTimeoutSeconds; n != nil && *n != val(sb.IdleTimeoutSeconds) {
		v := "--idle-timeout " + idleText(*n)
		add(otherOption{flag: v, now: idleText(val(sb.IdleTimeoutSeconds)), update: v})
	}
	if r := req.AutoRemove; r != nil && *r != val(sb.AutoRemove) {
		v := "--rm"
		if !*r {
			v = "--rm=false"
		}
		add(otherOption{flag: v, update: v})
	}
	if d := req.Display; d != nil && (sb.Display == nil || *sb.Display != *d) {
		add(otherOption{flag: fmt.Sprintf("--display %dx%d", d.Width, d.Height), daemon: true, now: displayNow(sb)})
	}
	if s := req.SshAgent; s != nil {
		has := sb.SshAgent != nil && val(sb.SshAgent.Enabled)
		if want := s.Enabled == nil || *s.Enabled; want != has {
			add(otherOption{flag: "--ssh-agent", daemon: true})
		} else if flagChanged(fs, "ssh-key") || flagChanged(fs, "ssh-confirm") {
			// The sandbox has the fingerprints of the keys, and a flag can
			// have the path of a key file or a comment.
			add(otherOption{flag: "--ssh-key and --ssh-confirm", unknown: true, daemon: true})
		}
	}
	if d := str(req.Workdir); d != "" && !sameStartDir(sb, d) {
		add(otherOption{flag: "--workdir " + d, now: orNone(str(sb.Workdir))})
	}
	if req.Pull != nil && *req.Pull == api.SandboxCreatePullAlways {
		add(otherOption{flag: "--pull always", unknown: true})
	}
	if len(f.env.vars) > 0 {
		add(otherOption{flag: "--env", update: "--env NAME=VALUE", unknown: true})
	}
	if len(f.env.files) > 0 {
		add(otherOption{flag: "--env-file", update: "--env-file FILE", unknown: true})
	}
	if f.noMCP {
		add(otherOption{flag: "--no-mcp", unknown: true})
	}
	if f.noPersonal && (sb.Personal == nil || *sb.Personal) {
		add(otherOption{flag: "--no-personal"})
	}
	for _, n := range append([]string{"reject-capability"}, kitOptionFlags...) {
		if flagChanged(fs, n) {
			add(otherOption{flag: "--" + n, unknown: true, daemon: true})
		}
	}
	if req.Kits != nil && kitArgsGiven(*req.Kits) {
		add(otherOption{flag: "the arguments of --kit", unknown: true, daemon: true})
	}
	if v := req.AgentConfig; v != nil && *v != val(sb.AgentConfig) {
		add(otherOption{flag: fmt.Sprintf("--%s=%t", agentConfigFlag, *v), daemon: true})
	}
	// A daemon of an earlier version does not show the agent arguments.
	if req.AgentArgs != nil && !slices.Equal(*req.AgentArgs, strs(sb.AgentArgs)) {
		add(otherOption{flag: "the agent arguments", unknown: true,
			add: fmt.Sprintf("For the arguments of one run, use: sandpit run --name %s %s -- ARGS", sb.Name, sb.Agent)})
	}
	return out
}

// sameFolder tells if a and b are the same host folder. The links of this
// computer do not apply to the folders of a server.
func sameFolder(a, b string, remote bool) bool {
	if remote {
		return a == b
	}
	return sameHostFolder(a, b)
}

// hasShadow tells if the sandbox sb has a shadow at the workspace path want of
// --shadow. The daemon shows the path in the sandbox. With ":file", the shadow
// must be a file.
func hasShadow(sb *api.Sandbox, want string) bool {
	want, file := strings.CutSuffix(want, ":file")
	want = strings.Trim(strings.TrimPrefix(strings.ReplaceAll(want, `\`, "/"), "./"), "/")
	return slices.ContainsFunc(strs(sb.Shadows), func(has string) bool {
		return strings.Trim(strings.TrimPrefix(has, workspaceDir(sb)+"/"), "/") == want && (!file || slices.Contains(strs(sb.ShadowFiles), has))
	})
}

// patternHidden tells if want is a pattern of --shadow, and the sandbox sb has
// a shadow for each path of its workspace that the pattern matches now. known
// is false when the CLI cannot tell, for example on a remote host.
func (a *app) patternHidden(ctx context.Context, sb *api.Sandbox, want string) (hidden, known bool) {
	if !review.IsPattern(want) {
		return false, true
	}
	ws := str(sb.Workspace)
	guest, err := guestPath(ws)
	if a.remote() || err != nil || ws == "" || filepath.IsAbs(want) {
		return false, false
	}
	if _, err := os.Lstat(filepath.Join(ws, want)); err == nil {
		// A path with the characters of a pattern.
		return false, true
	}
	p, err := workspace.ShadowPattern(want, path.Clean(filepath.ToSlash(want)))
	if err != nil {
		return false, false
	}
	has := make([]string, 0, len(strs(sb.Shadows)))
	for _, s := range strs(sb.Shadows) {
		has = append(has, strings.TrimPrefix(s, guest+"/"))
	}
	ctx, cancel := context.WithTimeout(ctx, secretFind)
	defer cancel()
	found, err := workspace.FindShadows(ctx, ws, []review.Pattern{p}, has)
	return err == nil && len(found) == 0, err == nil
}

// workspaceDir returns the folder in the sandbox sb that the relative paths of
// the options start at: the workspace. A sandbox with another start folder
// (--workdir) has that folder in Workdir.
func workspaceDir(sb *api.Sandbox) string {
	dir := str(sb.Workdir)
	if ws := str(sb.Workspace); ws != "" {
		if p, err := guestPath(ws); err == nil && strings.HasPrefix(dir+"/", p+"/") {
			return p
		}
	}
	return dir
}

// sameStartDir tells if the agent of the sandbox sb starts in the folder dir
// of --workdir.
func sameStartDir(sb *api.Sandbox, dir string) bool {
	has, want := str(sb.Workdir), path.Clean(dir)
	switch {
	case path.IsAbs(want):
		return has == want
	case str(sb.Workspace) != "":
		return has == path.Join(workspaceDir(sb), want)
	}
	// The user does not know the home folder of a mountless sandbox.
	return want == "." || strings.HasSuffix(has, "/"+want)
}

func restartPolicy(sb *api.Sandbox) api.RestartPolicy {
	if sb.RestartPolicy == nil {
		return api.RestartNo
	}
	return *sb.RestartPolicy
}

func displayNow(sb *api.Sandbox) string {
	if sb.Display == nil {
		return "no display"
	}
	return fmt.Sprintf("%dx%d", sb.Display.Width, sb.Display.Height)
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// optionsHint tells how to get the options: with sandpit update, or with
// another sandbox.
func optionsHint(sb *api.Sandbox, opts []otherOption) string {
	var update, fixed, kit, more []string
	for _, o := range opts {
		switch {
		case o.update != "":
			update = append(update, o.update)
		case o.add != "":
			more = append(more, clean(o.add))
		case sb.Kit != nil:
			kit = append(kit, o.flag)
		default:
			fixed = append(fixed, o.flag)
		}
	}
	name := clean(sb.Name)
	var out []string
	if len(update) > 0 {
		out = append(out, fmt.Sprintf("To change the sandbox, run: sandpit update %s %s", name, clean(strings.Join(update, " "))))
	}
	out = append(out, more...)
	if len(kit) > 0 {
		out = append(out, fmt.Sprintf("To change its kits, run: sandpit recreate %s --kit REF", name))
	}
	if len(fixed) > 0 {
		what := "these options"
		if len(update)+len(more) > 0 {
			what = clean(strings.Join(fixed, ", "))
		}
		out = append(out, fmt.Sprintf("Only a new sandbox can have %s: give it another --name, or remove this sandbox first with: sandpit rm %s", what, name))
	}
	return strings.Join(out, ". ")
}

func optionList(opts []otherOption) string {
	l := make([]string, 0, len(opts))
	for _, o := range opts {
		l = append(l, o.String())
	}
	return clean(strings.Join(l, ", "))
}

// warnOtherOptions tells the user of run which options have no effect,
// because the sandbox exists.
func (a *app) warnOtherOptions(sb *api.Sandbox, opts []otherOption) {
	if len(opts) == 0 {
		return
	}
	a.warnf("sandbox %s exists, so these options have no effect: %s. %s", clean(sb.Name), optionList(opts), optionsHint(sb, opts))
}

// checkOtherOptions stops a create for a sandbox that exists and that has
// other options. An option that the CLI cannot compare gives a warning, when
// the daemon does not compare it.
func (a *app) checkOtherOptions(sb *api.Sandbox, opts []otherOption) error {
	var other, unknown []otherOption
	for _, o := range opts {
		switch {
		case !o.unknown:
			other = append(other, o)
		case !o.daemon:
			unknown = append(unknown, o)
		}
	}
	if len(other) > 0 {
		return &cmdError{
			msg:  fmt.Sprintf("sandbox %s exists with other options: %s", clean(sb.Name), optionList(other)),
			hint: optionsHint(sb, other),
		}
	}
	a.warnOtherOptions(sb, unknown)
	return nil
}

// existingSandbox returns the sandbox that the daemon uses for the create
// request req, or nil when the daemon makes a new sandbox, or makes a
// sandbox complete whose create did not end. It also returns nil when the
// CLI cannot tell: then the daemon decides.
func (a *app) existingSandbox(ctx context.Context, c *client.Client, req api.SandboxCreate) (*api.Sandbox, error) {
	if req.Worktree != nil {
		// The daemon makes the path of the worktree.
		return nil, nil
	}
	if req.Mode == nil {
		// The mode that the daemon uses.
		m := api.Mountless
		if req.Workspace != nil {
			m = api.Direct
		}
		req.Mode = &m
	}
	if req.Name != nil {
		return a.findSandbox(ctx, c, req)
	}
	kits := a.requestKits(ctx, c, req)
	if kitArgsGiven(kits) {
		// The daemon uses only a sandbox with the same arguments, and it
		// does not show them.
		return nil, nil
	}
	list, err := c.ListSandboxes(ctx, &api.ListSandboxesParams{Workspace: req.Workspace, Agent: &req.Agent})
	if err != nil {
		return nil, err
	}
	var found *api.Sandbox
	for i, sb := range list {
		switch {
		case sb.Agent != req.Agent, sb.Mode != *req.Mode, sb.Helper != nil, sb.State == api.SandboxStateRemoving, incomplete(&sb),
			(len(kits) == 0) != (sb.Kit == nil), len(kits) > 0 && !sameKits(&sb, kits),
			req.Workspace == nil && str(sb.Workspace) != "",
			req.Workspace != nil && !c.Remote() && !sameHostFolder(str(sb.Workspace), *req.Workspace):
			continue
		case found != nil:
			// The daemon has rules for more than one.
			return nil, nil
		}
		found = &list[i]
	}
	return found, nil
}
