package cli

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// lifecycleFlags are the flags of run, create and update that tell when the
// daemon starts, stops and removes a sandbox.
type lifecycleFlags struct {
	restart string
	idle    idleTime
	remove  bool
}

func (f *lifecycleFlags) register(fs *pflag.FlagSet) {
	fs.StringVar(&f.restart, "restart", "", "what the daemon does with the sandbox when it starts: no (the default) or unless-stopped, which starts a sandbox that ran before and that nobody stopped")
	fs.Var(&f.idle, "idle-timeout", "stop the sandbox when nobody uses it for this time, for example 30m or 2h; off (the default) turns it off")
	fs.BoolVar(&f.remove, "rm", false, "remove the sandbox and its disk when it stops or when its agent ends; a sandbox stays when it has changes of review mode that are not applied, or work of clone mode that is not on the host")
}

// values returns the settings of the flags that the user gave. The others
// are nil.
func (f *lifecycleFlags) values(cmd *cobra.Command) (policy *api.RestartPolicy, idle *int64, remove *bool, err error) {
	fs := cmd.Flags()
	if flagChanged(fs, "restart") {
		p := api.RestartPolicy(f.restart)
		if p != api.RestartNo && p != api.RestartUnlessStopped {
			return nil, nil, nil, usagef(cmd, "unknown --restart %q: use no or unless-stopped", f.restart)
		}
		policy = &p
	}
	if flagChanged(fs, "idle-timeout") {
		idle = ptr(int64(time.Duration(f.idle) / time.Second))
	}
	if flagChanged(fs, "rm") {
		remove = &f.remove
	}
	if policy != nil && *policy == api.RestartUnlessStopped && remove != nil && *remove {
		return nil, nil, nil, usagef(cmd, "--rm does not work with --restart unless-stopped: the daemon removes the sandbox when it stops")
	}
	return policy, idle, remove, nil
}

// idleTime is the value of --idle-timeout. 0 is off.
type idleTime time.Duration

func (d *idleTime) String() string {
	if *d == 0 {
		return ""
	}
	return idleText(int64(time.Duration(*d) / time.Second))
}

func (d *idleTime) Type() string { return "duration" }

func (d *idleTime) Set(s string) error {
	s = strings.TrimSpace(s)
	if s == "off" || s == "0" {
		*d = 0
		return nil
	}
	v, err := time.ParseDuration(s)
	if n, ok := strings.CutSuffix(s, "d"); ok && err != nil {
		var days int
		if days, err = strconv.Atoi(n); err == nil {
			v = time.Duration(max(-1, min(days, 1000))) * 24 * time.Hour
		}
	}
	switch {
	case err != nil:
		return errors.New("use a time such as 30m or 2h, or off")
	case v == 0:
	case v < time.Minute:
		return errors.New("the shortest time is 1m; off turns the idle timeout off")
	case v > 365*24*time.Hour:
		return errors.New("the longest time is 365d; off turns the idle timeout off")
	}
	*d = idleTime(v)
	return nil
}

// idleText returns a number of seconds as the value of --idle-timeout: "2h",
// "90m" or "off".
func idleText(seconds int64) string {
	switch {
	case seconds <= 0:
		return "off"
	case seconds%3600 == 0:
		return fmt.Sprintf("%dh", seconds/3600)
	case seconds%60 == 0:
		return fmt.Sprintf("%dm", seconds/60)
	}
	return fmt.Sprintf("%ds", seconds)
}

// resourceFlags returns the limits of the flags --cpus, --memory and --disk,
// or nil when the user gave none of them.
func resourceFlags(cmd *cobra.Command, cpus cpuCount, memory, disk string) (*api.Resources, error) {
	var res api.Resources
	set := false
	if cpus > 0 {
		res.Cpus, set = ptr(int(cpus)), true
	}
	for _, sz := range []struct {
		flag, val string
		dst       **int64
	}{{"memory", memory, &res.MemoryBytes}, {"disk", disk, &res.DiskBytes}} {
		if sz.val == "" {
			continue
		}
		n, err := config.ParseByteSize(sz.val)
		if err != nil || n <= 0 {
			return nil, usagef(cmd, "bad --%s %q: use a size such as 4GiB", sz.flag, sz.val)
		}
		*sz.dst, set = &n, true
	}
	if !set {
		return nil, nil
	}
	return &res, nil
}

// updateFlags are the flags of update.
type updateFlags struct {
	cpus               cpuCount
	memory, disk       string
	env                envOptions
	envSet             envSet // the result of env, from updateRequest
	rmEnv              []string
	mounts, rmMounts   []string
	shadows, rmShadows []string
	allowSensitive     bool
	life               lifecycleFlags
}

func (f *updateFlags) register(fs *pflag.FlagSet) {
	fs.Var(&f.cpus, "cpus", "number of CPUs")
	fs.StringVar(&f.memory, "memory", "", "memory limit, for example 4GiB")
	fs.StringVar(&f.disk, "disk", "", "disk limit, for example 64GiB; the disk of a microVM can only grow")
	f.env.register(fs, "the agent")
	fs.StringArrayVar(&f.rmEnv, "rm-env", nil, "name of an environment variable to remove (repeatable)")
	fs.StringArrayVar(&f.mounts, "mount", nil, "extra mount SRC:DST[:ro] to add, or to put in place of the mount at DST (repeatable)")
	fs.StringArrayVar(&f.rmMounts, "rm-mount", nil, "path in the sandbox of an extra mount to remove (repeatable)")
	fs.StringArrayVar(&f.shadows, "shadow", nil, "workspace path or pattern that gets a sandbox-local folder or file, for example node_modules, .env or '.env*' (repeatable)")
	fs.StringArrayVar(&f.rmShadows, "rm-shadow", nil, "shadow folder or file to remove; its data stays on the disk of the sandbox (repeatable)")
	fs.BoolVar(&f.allowSensitive, "allow-sensitive-folders", false, "accept a --mount that is your home folder, that holds it, or that has keys or logins, for example ~/.ssh; a folder that holds a Sandpit folder is never accepted")
	f.life.register(fs)
}

// request makes the API request from the flags. On a remote host, the source
// of --mount is a path on the server.
func (a *app) updateRequest(cmd *cobra.Command, f *updateFlags) (api.SandboxUpdate, error) {
	var req api.SandboxUpdate
	var err error
	remote := a.remote()
	if req.Resources, err = resourceFlags(cmd, f.cpus, f.memory, f.disk); err != nil {
		return req, err
	}
	if f.envSet, err = a.readEnv(cmd, f.env); err != nil {
		return req, err
	}
	req.Env = f.envSet.request()
	if req.RestartPolicy, req.IdleTimeoutSeconds, req.AutoRemove, err = f.life.values(cmd); err != nil {
		return req, err
	}
	var mounts []api.Mount
	for _, s := range f.mounts {
		m, err := a.parseMountOn(cmd, s, remote)
		if err != nil {
			return req, err
		}
		mounts = append(mounts, m)
	}
	var gone []string
	for _, s := range f.rmMounts {
		p, err := a.mountDestination(cmd, s, remote)
		if err != nil {
			return req, err
		}
		gone = append(gone, p)
	}
	for _, l := range []struct {
		dst **[]string
		val []string
	}{{&req.RemoveEnv, f.rmEnv}, {&req.RemoveMounts, gone}, {&req.AddShadows, f.shadows}, {&req.RemoveShadows, f.rmShadows}} {
		if len(l.val) > 0 {
			*l.dst = &l.val
		}
	}
	if len(mounts) > 0 {
		req.AddMounts = &mounts
	}
	if req == (api.SandboxUpdate{}) {
		return req, usagef(cmd, "%s needs a setting to change, for example --memory 8GiB", cmd.CommandPath())
	}
	if f.allowSensitive && len(mounts) > 0 {
		req.AllowSensitiveFolders = ptr(true)
	}
	return req, nil
}

// mountDestination returns the path in the sandbox of a value of --rm-mount.
// A relative path is a folder of this computer: the mount SRC with no DST has
// the same path in the sandbox.
func (a *app) mountDestination(cmd *cobra.Command, s string, remote bool) (string, error) {
	if strings.HasPrefix(s, "/") || strings.HasPrefix(s, "~/") {
		return path.Clean(s), nil
	}
	if remote || s == "" {
		return "", usagef(cmd, "bad --rm-mount %q: give the path of the mount in the sandbox", s)
	}
	p, err := a.absPath(s)
	if err != nil {
		return "", err
	}
	dst, err := guestPath(p)
	if err != nil {
		return "", usagef(cmd, "bad --rm-mount %q: give the path of the mount in the sandbox", s)
	}
	return dst, nil
}

// oldDaemon returns the error for a call that the daemon does not have. what
// is the work of the call, for example "change a sandbox". instead can tell
// other things that the user can do.
func (a *app) oldDaemon(what string, instead ...string) error {
	hint := "Restart the daemon, so that it runs the installed version: sandpit daemon restart"
	if a.remote() {
		hint = "Update Sandpit on the server, then restart its daemon: sandpit daemon restart"
	}
	for _, s := range instead {
		hint += ". Or " + s
	}
	return &sandpitError{msg: "the daemon is older than this CLI and cannot " + what, hint: hint}
}

// oldDaemonErr explains err when it is the answer of a daemon that does not
// have the call (see oldDaemon). It returns another error as it is.
func (a *app) oldDaemonErr(err error, what string) error {
	if client.IsUnknownCall(err) {
		return a.oldDaemon(what)
	}
	return err
}

func (a *app) updateCmd() *cobra.Command {
	var f updateFlags
	cmd := &cobra.Command{
		Use:   "update NAME...",
		Short: "Change the settings of sandboxes",
		Long: `Update changes the settings of sandboxes and keeps their disks.

--restart, --idle-timeout and --rm apply at once. The other settings apply at
the next start. For a sandbox that runs, update tells you to restart it. Then
run sandpit restart NAME. Until then, sandpit inspect NAME shows the settings
that wait.

--disk can grow the disk of a sandbox. On the gvisor backend, a new disk limit
applies at once, and it can also be smaller. The disk of a microVM can only
grow.

--mount adds a folder of the host. To change a mount, give the same path in
the sandbox again. --shadow hides a folder or a file of the workspace, and
gives the sandbox its own in its place. A pattern such as '.env*' hides each
file and folder that matches now, not the files that you add later.
--rm-mount and --rm-shadow remove a mount and a shadow. The data of a shadow
stays on the disk of the sandbox, and it comes back when you add the shadow
again.

A mount of your home folder or of a folder with keys needs your answer, as in
sandpit run. To accept it with no question, add --allow-sensitive-folders.

Update cannot change the agent, the workspace, the mode, the template or the
backend. Make a new sandbox to change them. To change the kits of a sandbox,
use sandpit recreate.

On a remote host (--host), the source of --mount is a folder on the server.`,
		Example: `  sandpit update claude-my-app --memory 8GiB --cpus 4
  sandpit update claude-my-app --disk 128GiB
  sandpit update claude-my-app --mount ~/src/shared:/src/shared:ro --shadow node_modules
  sandpit update claude-my-app --shadow .env --shadow '*.pem'
  sandpit update claude-my-app --restart unless-stopped --idle-timeout 2h
  sandpit update claude-my-app --idle-timeout off --rm=false`,
		Args:              minArgs(1, "one or more sandbox NAMEs"),
		ValidArgsFunction: a.completeSandboxes,
		RunE: func(cmd *cobra.Command, args []string) error {
			req, err := a.updateRequest(cmd, &f)
			if err != nil {
				return err
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			if err := a.allowFolders(ctx, c, "", deref(req.AddMounts), &req.AllowSensitiveFolders); err != nil {
				return err
			}
			list := []api.Sandbox{}
			pattern := slices.ContainsFunc(f.shadows, review.IsPattern)
			err = a.each(uniqueNames(args), func(name string) error {
				if err := a.checkCopiedEnv(ctx, c, f.envSet, name); err != nil {
					return err
				}
				var old []string
				if pattern {
					// The answer has the warnings of the patterns after the
					// warnings that the sandbox has.
					before, err := c.GetSandbox(ctx, name)
					if err != nil {
						return err
					}
					old = strs(before.Warnings)
				}
				sb, err := c.UpdateSandbox(ctx, name, req)
				if err != nil {
					if err = a.retrySensitive(&req.AllowSensitiveFolders, err); err == nil {
						sb, err = c.UpdateSandbox(ctx, name, req)
					}
				}
				if client.IsUnknownCall(err) {
					return a.oldDaemon("change the settings of a sandbox")
				}
				if err != nil {
					return err
				}
				list = append(list, *sb)
				if a.jsonOut() {
					return nil
				}
				if err := a.printSandbox(sb, "is updated"); err != nil {
					return err
				}
				for _, w := range strs(sb.Warnings) {
					if pattern && !slices.Contains(old, w) {
						a.warnf("%s", oneLine(w))
					}
				}
				if p := pendingText(sb); p != "" {
					a.infof("Sandbox %s runs, and it gets these settings at its next start: %s. To apply them now, run: sandpit restart %s", clean(sb.Name), oneLine(p), clean(sb.Name))
				}
				return nil
			})
			if a.jsonOut() {
				if perr := a.printJSON(list); perr != nil {
					return perr
				}
			}
			return err
		},
	}
	f.register(cmd.Flags())
	return cmd
}

// pendingText returns the settings of an update that wait for the next start
// of sb, or "" for none.
func pendingText(sb *api.Sandbox) string {
	p := sb.Pending
	if p == nil {
		return ""
	}
	var out []string
	if r := p.Resources; r != nil {
		if s := resourcesText(*r); s != "" {
			out = append(out, s)
		}
	}
	if p.Mounts != nil {
		var dst []string
		for _, m := range *p.Mounts {
			dst = append(dst, m.Destination)
		}
		out = append(out, "mounts "+listOrNone(dst))
	}
	if p.Shadows != nil {
		what, list := "shadow folders ", shadowList(*p.Shadows, strs(p.ShadowFiles))
		if len(strs(p.ShadowFiles)) > 0 {
			what = "shadow folders and files "
		}
		out = append(out, what+listOrNone(list))
	}
	if n := strs(p.Env); len(n) > 0 {
		out = append(out, "environment variables "+strings.Join(n, " "))
	}
	return strings.Join(out, ", ")
}

// shadowList returns the paths of shadows, with "(file)" after each one that is
// in files.
func shadowList(shadows, files []string) []string {
	out := make([]string, 0, len(shadows))
	for _, s := range shadows {
		if slices.Contains(files, s) {
			s += " (file)"
		}
		out = append(out, s)
	}
	return out
}

func listOrNone(l []string) string {
	if len(l) == 0 {
		return "(none)"
	}
	return strings.Join(l, " ")
}

// resourcesText returns the limits of r, for example "4 CPUs, 8.0 GiB
// memory, 64.0 GiB disk".
func resourcesText(r api.Resources) string {
	var out []string
	if r.Cpus != nil {
		out = append(out, plural(*r.Cpus, "CPU"))
	}
	if r.MemoryBytes != nil {
		out = append(out, humanSize(*r.MemoryBytes)+" memory")
	}
	if r.DiskBytes != nil {
		out = append(out, humanSize(*r.DiskBytes)+" disk")
	}
	return strings.Join(out, ", ")
}

func (a *app) restartCmd() *cobra.Command {
	var (
		timeout int
		all     allFlag
	)
	cmd := &cobra.Command{
		Use:   "restart NAME... | --all",
		Short: "Stop sandboxes and start them again (the disk stays)",
		Long: `Restart stops sandboxes and starts them again. The disks stay. The programs in
the sandbox end, and the agent session starts again. The new run has the
settings of sandpit update.

Restart also starts a sandbox that is stopped. With --all, it restarts only
the sandboxes that run. It works on up to 8 sandboxes at the same time.`,
		Example: `  sandpit restart claude-my-app
  sandpit restart --all`,
		Args:              all.args,
		ValidArgsFunction: a.completeSandboxes,
		RunE: func(cmd *cobra.Command, args []string) error {
			t, err := stopTimeout(cmd, timeout)
			if err != nil {
				return err
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			args, err = all.names(cmd.Context(), c, args, api.SandboxStateRunning, api.SandboxStateStarting)
			if err != nil {
				return err
			}
			if len(args) == 0 {
				return a.noneLeft("No running sandboxes.")
			}
			a.working("Restarting", args)
			return a.eachOperation(args, func(name string) (*api.Operation, error) {
				return a.restartSandbox(cmd.Context(), c, name, t)
			}, func(_ string, op *api.Operation) {
				a.warnFailedPorts(op.Sandbox)
				a.warnDiskStop(op.Sandbox)
				a.warnModel(cmd.Context(), c, op.Sandbox)
				a.sharedNote(op.Sandbox)
			})
		},
	}
	registerStopTimeout(cmd, &timeout)
	all.register(cmd, "restart all running sandboxes")
	return cmd
}

// restartSandbox restarts a sandbox and waits. For an older daemon with no
// restart call, it stops the sandbox and starts it.
func (a *app) restartSandbox(ctx context.Context, c *client.Client, name string, timeout *int) (*api.Operation, error) {
	op, err := c.RestartSandbox(ctx, name, timeout)
	if client.IsUnknownCall(err) {
		sb, err := c.GetSandbox(ctx, name)
		if err != nil {
			return nil, err
		}
		if sb.State != api.SandboxStateStopped {
			if op, err = c.StopSandbox(ctx, name, timeout); err != nil {
				return nil, err
			}
			if _, err = a.waitOp(ctx, c, op.Id, "stop "+name); err != nil {
				return nil, err
			}
		}
		if op, err = c.StartSandbox(ctx, name); err != nil {
			return nil, err
		}
		return a.waitOp(ctx, c, op.Id, "start "+name)
	}
	if err != nil {
		return nil, err
	}
	return a.waitOp(ctx, c, op.Id, "restart "+name)
}

// registerStopTimeout registers the --timeout flag of stop and restart.
func registerStopTimeout(cmd *cobra.Command, v *int) {
	cmd.Flags().IntVarP(v, "timeout", "t", 10, "seconds to wait before the daemon kills the guest (all processes get SIGTERM first; 0 to 86400)")
}

// stopTimeout returns the value of --timeout, or nil when the user did not
// give it.
func stopTimeout(cmd *cobra.Command, v int) (*int, error) {
	if !flagChanged(cmd.Flags(), "timeout") {
		return nil, nil
	}
	if v < 0 {
		return nil, usagef(cmd, "--timeout must not be negative")
	}
	return &v, nil
}
