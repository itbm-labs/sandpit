package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/internal/envfile"
	"github.com/itbm-labs/sandpit/internal/hostcreds"
	"github.com/itbm-labs/sandpit/internal/realpath"
	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/internal/workspace"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// createFlags are the flags of run and create.
type createFlags struct {
	name     string
	mode     string
	template string
	backend  string
	cpus     cpuCount
	memory   string
	disk     string
	worktree string
	from     string
	mounts   []string
	shadows  []string
	env      envOptions
	// envSet is the result of env, from buildCreate (checkCopiedEnv).
	envSet  envSet
	publish []string
	workdir string
	pull    string
	// The network rules of the sandbox (createrules.go).
	allowNet []string
	denyNet  []string
	detach   bool
	noStart  bool
	// The host files of a clone or a worktree, and its remote origin (see
	// hostFileFlags).
	include     []string
	uncommitted bool
	noOrigin    bool
	// The SSH agent forwarding (see sshAgentRequest).
	sshAgent   bool
	sshKeys    []string
	sshConfirm bool
	// noMCP turns the MCP gateway off for the sandbox (SandboxCreate.mcp).
	noMCP bool
	// noPersonal leaves the personal setup of the settings out
	// (SandboxCreate.personal).
	noPersonal bool
	// display is the screen size of --display, WIDTHxHEIGHT, or "" for no
	// display (SandboxCreate.display).
	display string
	// accounts are the values of --account (see accountsRequest).
	accounts []string
	// The restart policy, the idle timeout and the automatic removal.
	life lifecycleFlags
	// allowSensitive accepts the home folder and the folders with keys (see
	// allowSensitive).
	allowSensitive bool
	// agentConfig shares the configuration of the user for the agent (see
	// agentconfig.go).
	agentConfig bool
	// The flags of run for one run of the agent (see agentRun).
	prompt string
	resume bool
	// devcontainer is the path of a devcontainer.json file, or
	// devcontainerFind (see devcontainer.go).
	devcontainer string
	// The kits of the sandbox (see kitFlags).
	kit kitFlags
	// The package caches that the sandbox shares (cache.go).
	cache cacheFlags
	// The model server and the permission prompts (see modelFlags).
	model modelFlags
}

// specFlags are the flags that only change a new sandbox.
var specFlags = append([]string{"mode", "mount", "shadow", "template", "backend", "cpus", "memory", "disk", "env", "env-file", "workdir", "pull", "worktree", "from", "include", "include-uncommitted", "no-origin", "ssh-agent", "ssh-key", "ssh-confirm", "reject-capability", "no-mcp", "no-personal", "display", "cache", "cache-scope", "restart", "idle-timeout", "rm", "allow-sensitive-folders", agentConfigFlag}, kitOptionFlags...)

func (f *createFlags) register(fs *pflag.FlagSet) {
	fs.StringVar(&f.name, "name", "", "sandbox name (default <agent>-<folder name>)")
	fs.StringVar(&f.mode, "mode", "", "workspace mode: direct, mountless, clone or review")
	fs.StringArrayVar(&f.mounts, "mount", nil, "extra mount SRC:DST[:ro] (repeatable); ~/ in DST is the home folder of the sandbox")
	fs.StringArrayVar(&f.shadows, "shadow", nil, "workspace path or pattern that gets a sandbox-local folder or file, for example node_modules, .env or '.env*' (repeatable)")
	fs.StringVar(&f.template, "template", "", "base template slim, docker or full (see sandpit template), or a template image (default from the agent and the settings)")
	fs.StringVar(&f.backend, "backend", "", "backend: auto, gvisor, libkrun, vz, openvmm, microvm or the name of a driver plug-in (default from the settings)")
	fs.Var(&f.cpus, "cpus", "number of CPUs (default from the settings)")
	fs.StringVar(&f.memory, "memory", "", "memory limit, for example 4GiB")
	fs.StringVar(&f.disk, "disk", "", "disk limit, for example 64GiB")
	f.env.register(fs, "the agent")
	fs.StringVarP(&f.workdir, "workdir", "w", "", "folder where the agent and the commands start: a path in the workspace, or an absolute path in the sandbox (default: the workspace)")
	fs.StringVar(&f.pull, "pull", "", "when to pull the template: always, missing or never (default missing)")
	registerPublish(fs, &f.publish)
	registerNetworkRules(fs, &f.allowNet, &f.denyNet)
	fs.StringVar(&f.worktree, "worktree", "", "make a Git worktree and a branch with this name on the host, and use it as the workspace")
	fs.StringVar(&f.from, "from", "", "commit, branch or tag at which the new branch of --worktree starts (default: the current commit of PATH)")
	fs.StringArrayVar(&f.include, "include", nil, "copy the host files that match PATTERN and that Git does not track into the clone or the new worktree, for example .env (.gitignore syntax; repeatable; see also the file .worktreeinclude)")
	fs.BoolVar(&f.uncommitted, "include-uncommitted", false, "copy the changes and the new files of the host that are not committed into the clone or the new worktree")
	fs.BoolVar(&f.noOrigin, "no-origin", false, "do not give the clone of --mode clone the remote origin of the host repository")
	fs.BoolVar(&f.sshAgent, "ssh-agent", false, "forward the SSH agent of the host; the sandbox sees only the keys of --ssh-key")
	fs.StringArrayVar(&f.sshKeys, "ssh-key", nil, "SSH key that the sandbox can use: a SHA256 fingerprint, the path of a public key file or the exact comment of a key (repeatable; needs --ssh-agent)")
	fs.BoolVar(&f.sshConfirm, "ssh-confirm", true, "ask for an approval before each SSH signature; --ssh-confirm=false turns it off")
	fs.BoolVar(&f.noMCP, "no-mcp", false, "turn the MCP gateway off for the sandbox: the agent gets no MCP gateway entry and no MCP_GATEWAY_URL (see sandpit mcp)")
	fs.BoolVar(&f.noPersonal, "no-personal", false, "make the sandbox without your personal setup: no dotfiles, packages, shell, Git identity or environment values of the setting personal")
	fs.StringVar(&f.display, "display", "", fmt.Sprintf("give the sandbox a virtual screen of WIDTHxHEIGHT pixels, from %s to %s; --display alone gives %s (see sandpit display)",
		display.Size{Width: display.MinWidth, Height: display.MinHeight}, display.Size{Width: display.MaxWidth, Height: display.MaxHeight}, display.Default()))
	fs.Lookup("display").NoOptDefVal = display.Default().String()
	fs.StringArrayVar(&f.accounts, "account", nil, "use the secrets of an account, not the global secrets: ACCOUNT for each service that the account has, or SERVICE=ACCOUNT for one service (repeatable; see sandpit secret set --account)")
	f.life.register(fs)
	f.model.register(fs)
	fs.BoolVar(&f.allowSensitive, "allow-sensitive-folders", false, "accept a workspace or a mount that is your home folder, that holds it, or that has keys or logins, for example ~/.ssh; a folder that holds a Sandpit folder is never accepted")
	fs.BoolVar(&f.agentConfig, agentConfigFlag, false, "give the sandbox a read-only copy of your own instructions, skills and commands for the agent, for example ~/.claude/CLAUDE.md; never your logins, settings or hooks (default from the setting agent_config)")
	f.kit.register(fs, false)
	f.cache.register(fs)
}

// looksLikePath tells if a run argument is a path and not an agent name.
func looksLikePath(s string) bool {
	return s == "." || s == ".." || strings.ContainsRune(s, '/') || strings.ContainsRune(s, filepath.Separator) || strings.HasPrefix(s, "~")
}

// remote tells if the daemon of the CLI is on a remote host
// (client.IsRemoteHost). It does not connect to the daemon. Before the CLI makes its
// client, it reads only --host, SANDPIT_HOST, the current host and the
// hosts file, not the keychain.
func (a *app) remote() bool {
	if a.c != nil {
		return a.c.Remote()
	}
	v := strings.TrimSpace(a.host)
	if v == "" {
		v = strings.TrimSpace(a.d.Getenv(client.EnvHost))
	}
	if v == "" {
		cur, err := a.currentHost()
		if err != nil {
			return false
		}
		v = cur
	}
	switch {
	case v == "" || v == hostcreds.Local:
		return false
	case isHostName(v):
		hs, err := a.hostStore()
		if err != nil {
			return false
		}
		h, err := hs.Get(v)
		if err != nil {
			return false
		}
		return client.IsRemoteHost(h.URL)
	}
	return client.IsRemoteHost(v)
}

// serverPath checks a path on the server of a remote host: an absolute
// path with "/" and no "~". The CLI cannot see the files of the server, so
// it does not check that the path exists; the daemon does. It returns the
// clean path. what names the value for the error.
func serverPath(cmd *cobra.Command, what, p string) (string, error) {
	switch {
	case strings.HasPrefix(p, "~"):
		return "", usagef(cmd, "%s %q: on a remote host, give an absolute path on the server; the CLI cannot expand ~ on the server", what, p)
	case !strings.HasPrefix(p, "/"):
		return "", usagef(cmd, "%s %q is not an absolute path on the server: on a remote host, give the full path on the server, for example /home/me/src/app", what, p)
	}
	return path.Clean(p), nil
}

// hostPath makes an absolute host path with no links.
func (a *app) hostPath(p string) (string, error) {
	p, err := a.absPath(p)
	if err != nil {
		return "", err
	}
	if r, err := realpath.Eval(p); err == nil {
		p = r
	}
	return p, nil
}

// sameHostFolder tells if the host paths a and b are the same folder: the
// same path, or two paths with the same real path. A workspace and a link
// to it are the same workspace, as for the daemon.
func sameHostFolder(a, b string) bool {
	if a == "" || b == "" {
		return a == b
	}
	if a == b {
		return true
	}
	ra, err1 := realpath.Eval(a)
	rb, err2 := realpath.Eval(b)
	return err1 == nil && err2 == nil && realpath.Same(ra, rb)
}

// hostPathKeepLink is hostPath, but it does not resolve a link at the last
// element of p. A copy to a sandbox copies such a link as a link.
func (a *app) hostPathKeepLink(p string) (string, error) {
	p, err := a.absPath(p)
	if err != nil || p == string(filepath.Separator) {
		return p, err
	}
	dir := filepath.Dir(p)
	if r, err := realpath.Eval(dir); err == nil {
		dir = r
	}
	return filepath.Join(dir, filepath.Base(p)), nil
}

// inHome tells if p is "~" or starts with it and a separator. A shell of
// Windows does not expand ~ for a program.
func inHome(p string) bool {
	return p == "~" || len(p) > 1 && p[0] == '~' && os.IsPathSeparator(p[1])
}

// absPath makes p an absolute and clean host path. It expands "~" and it
// does not resolve links.
func (a *app) absPath(p string) (string, error) {
	if inHome(p) {
		home := a.d.Getenv("HOME")
		if home == "" {
			h, err := os.UserHomeDir()
			if err != nil {
				return "", err
			}
			home = h
		}
		p = filepath.Join(home, strings.TrimPrefix(p, "~"))
	}
	if !filepath.IsAbs(p) {
		wd, err := a.d.Getwd()
		if err != nil {
			return "", err
		}
		switch {
		case filepath.VolumeName(p) != "":
			// On Windows, C:src starts at the current folder of the drive.
			return filepath.Abs(p)
		case p != "" && os.IsPathSeparator(p[0]):
			// On Windows, \src is on the current drive.
			p = filepath.VolumeName(wd) + p
		default:
			p = filepath.Join(wd, p)
		}
	}
	return filepath.Clean(p), nil
}

// hostOS is the system of the CLI. Tests change it.
var hostOS = runtime.GOOS

// guestPath returns the path at which a sandbox of the local daemon sees
// the absolute host folder p. It is p on Linux and macOS. On Windows,
// C:\Users\me\src gives /c/Users/me/src, as the daemon does for the
// workspace (workspace.GuestPathFor).
func guestPath(p string) (string, error) { return workspace.GuestPathFor(hostOS, p) }

// splitMount splits SRC[:DST][:ro|:rw] at the colons, and takes the access
// off. On Windows (goos), a drive such as C:\ or C:/ at the start of SRC
// is a part of SRC. The result has at least one part.
func splitMount(goos, s string) (parts []string, ro bool) {
	drive := ""
	if goos == "windows" && len(s) >= 3 && s[1] == ':' && (s[2] == '\\' || s[2] == '/') &&
		(s[0]|0x20 >= 'a' && s[0]|0x20 <= 'z') {
		drive, s = s[:2], s[2:]
	}
	parts = strings.Split(s, ":")
	if n := len(parts); n >= 2 && (parts[n-1] == "ro" || parts[n-1] == "rw") {
		ro = parts[n-1] == "ro"
		parts = parts[:n-1]
	}
	parts[0] = drive + parts[0]
	return parts, ro
}

func (a *app) parseMount(cmd *cobra.Command, s string) (api.Mount, error) {
	return a.parseMountOn(cmd, s, false)
}

// parseMountOn is parseMount. With remote, SRC is a path on the server of
// a remote host (see serverPath).
func (a *app) parseMountOn(cmd *cobra.Command, s string, remote bool) (api.Mount, error) {
	goos := hostOS
	if remote {
		// SRC is a path on the server, and a server path has no drive.
		goos = "linux"
	}
	parts, ro := splitMount(goos, s)
	if len(parts) > 2 || parts[0] == "" {
		return api.Mount{}, usagef(cmd, "bad --mount %q: use SRC:DST[:ro]", s)
	}
	// The daemon resolves the links of the source. With no DST, the
	// sandbox sees the folder at the path as given.
	var src string
	var err error
	if remote {
		src, err = serverPath(cmd, "--mount source", parts[0])
	} else {
		src, err = a.absPath(parts[0])
	}
	if err != nil {
		return api.Mount{}, err
	}
	var dst string
	switch {
	case len(parts) == 2:
		dst = parts[1]
		// The daemon knows the home folder of the sandbox.
		if !strings.HasPrefix(dst, "/") && !strings.HasPrefix(dst, "~/") {
			return api.Mount{}, usagef(cmd, "bad --mount %q: the destination must be an absolute path, or start with ~/ for the home folder of the sandbox", s)
		}
	case remote:
		dst = src
	default:
		if dst, err = guestPath(src); err != nil {
			return api.Mount{}, usagef(cmd, "bad --mount %q: %v; or give the path in the sandbox: SRC:DST", s, err)
		}
	}
	m := api.Mount{Source: src, Destination: dst}
	if ro {
		m.ReadOnly = ptr(true)
	}
	return m, nil
}

// buildCreate maps the flags and arguments of run and create to the API
// request.
//
// On a remote host, PATH and the source of --mount are paths on the
// server (see serverPath). With no PATH and no --mode, the sandbox is
// mountless. The CLI reads no file on this computer for them.
//
// A kit folder in --kit builds, and that takes long. A command with more
// checks calls parseCreate, then its checks, and then buildKitFolders.
func (a *app) buildCreate(cmd *cobra.Command, f *createFlags, agent string, paths, agentArgs []string) (api.SandboxCreate, error) {
	req, err := a.parseCreate(cmd, f, agent, paths, agentArgs)
	if err != nil {
		return req, err
	}
	return req, a.buildKitFolders(cmd, deref(req.Kits))
}

// workspaceHint returns the hint for a workspace that is not a folder. The
// folder can also come from task run --workspace or from the form of the
// dashboard, so only the hint of run tells about the arguments: many users
// give the task for the agent as an argument there.
func workspaceHint(cmd *cobra.Command) string {
	const hint = "Give a folder that exists."
	if cmd.Flags().Lookup("prompt") == nil {
		return hint
	}
	return "The argument after the agent is the folder for the sandbox. " + hint + " To give the agent a task, use --prompt."
}

// parseCreate is buildCreate without the build of the kit folders: the kits
// of the request have the references that the user gave.
func (a *app) parseCreate(cmd *cobra.Command, f *createFlags, agent string, paths, agentArgs []string) (api.SandboxCreate, error) {
	req := api.SandboxCreate{Agent: agent}
	remote := a.remote()
	if f.name != "" {
		if err := checkSandboxName(cmd, f.name); err != nil {
			return req, err
		}
	}
	switch f.mode {
	case "":
	case "direct", "mountless", "clone", "review":
		m := api.WorkspaceMode(f.mode)
		req.Mode = &m
	default:
		return req, usagef(cmd, "unknown --mode %q: use direct, mountless, clone or review", f.mode)
	}
	if f.mode == "clone" {
		// The clone is on the sandbox disk: the host repository stays
		// as it is.
		if f.worktree != "" {
			return req, usagef(cmd, "--worktree does not work with --mode clone; make the worktree with git worktree add and give its folder as PATH")
		}
		if len(f.shadows) > 0 {
			return req, usagef(cmd, "--shadow does not work with --mode clone; the clone is on the sandbox disk")
		}
	}
	switch {
	case f.mode == "mountless":
		if len(paths) > 0 {
			return req, usagef(cmd, "a mountless sandbox takes no PATH")
		}
		if f.worktree != "" {
			return req, usagef(cmd, "--worktree needs a workspace; it does not work with --mode mountless")
		}
	case remote && len(paths) == 0:
		// The current folder of the CLI is not on the server.
		switch {
		case f.mode != "":
			return req, usagef(cmd, "--mode %s needs a workspace: on a remote host, give the path of a folder on the server as PATH", f.mode)
		case f.worktree != "":
			return req, usagef(cmd, "--worktree needs a workspace: on a remote host, give the path of the repository on the server as PATH")
		}
		m := api.Mountless
		req.Mode = &m
		a.infof("The daemon is on a remote host and you gave no PATH, so the sandbox is mountless. To use a folder of the server, give its path as PATH.")
	case remote:
		p, err := serverPath(cmd, "PATH", paths[0])
		if err != nil {
			return req, err
		}
		req.Workspace = &p
		var mounts []api.Mount
		for _, extra := range paths[1:] {
			if f.mode == "review" {
				return req, usagef(cmd, "a sandbox in review mode can have only read-only extra mounts: use --mount %s:ro in place of the PATH %s", extra, extra)
			}
			ep, err := serverPath(cmd, "PATH", extra)
			if err != nil {
				return req, err
			}
			mounts = append(mounts, api.Mount{Source: ep, Destination: ep})
		}
		req.Mounts = &mounts
	default:
		ws := "."
		if len(paths) > 0 {
			ws = paths[0]
		}
		// The path as given, with its links: the daemon mounts the real
		// folder at this path, so that the sandbox sees the same path.
		p, err := a.absPath(ws)
		if err != nil {
			return req, err
		}
		fi, err := os.Stat(p)
		if err != nil {
			return req, &cmdError{msg: fmt.Sprintf("workspace %s: %v", p, errors.Unwrap(err)), hint: workspaceHint(cmd)}
		}
		if !fi.IsDir() {
			return req, &cmdError{msg: fmt.Sprintf("workspace %s is not a folder", p), hint: workspaceHint(cmd)}
		}
		req.Workspace = &p
		var mounts []api.Mount
		for _, extra := range paths[min(1, len(paths)):] {
			if f.mode == "review" {
				// The daemon refuses an extra mount that is not read-only
				// in review mode.
				return req, usagef(cmd, "a sandbox in review mode can have only read-only extra mounts: use --mount %s:ro in place of the PATH %s", extra, extra)
			}
			ep, err := a.absPath(extra)
			if err != nil {
				return req, err
			}
			dst, err := guestPath(ep)
			if err != nil {
				return req, &cmdError{msg: err.Error(), hint: "Use a folder on a local drive, or give the path in the sandbox: --mount SRC:DST."}
			}
			mounts = append(mounts, api.Mount{Source: ep, Destination: dst})
		}
		req.Mounts = &mounts
	}
	for _, m := range f.mounts {
		mm, err := a.parseMountOn(cmd, m, remote)
		if err != nil {
			return req, err
		}
		if f.mode == "review" && (mm.ReadOnly == nil || !*mm.ReadOnly) {
			return req, usagef(cmd, "bad --mount %q: a sandbox in review mode can have only read-only extra mounts; add :ro", m)
		}
		if req.Mounts == nil {
			req.Mounts = &[]api.Mount{}
		}
		*req.Mounts = append(*req.Mounts, mm)
	}
	if req.Mounts != nil && len(*req.Mounts) == 0 {
		req.Mounts = nil
	}
	if f.name != "" {
		req.Name = &f.name
	}
	if f.template != "" {
		req.Template = &f.template
		if !remote {
			// On a remote host, the path is a path on the server.
			ref, err := a.absImageRef(f.template)
			if err != nil {
				return req, err
			}
			req.Template = &ref
		}
	}
	if f.backend != "" {
		req.Backend = &f.backend
	}
	if f.worktree != "" {
		req.Worktree = &f.worktree
	}
	if err := hostFileFlags(cmd, f, &req); err != nil {
		return req, err
	}
	if len(f.shadows) > 0 {
		sh := append([]string(nil), f.shadows...)
		req.Shadows = &sh
	}
	env, err := a.readEnv(cmd, f.env)
	if err != nil {
		return req, err
	}
	f.envSet, req.Env = env, env.request()
	if f.workdir != "" {
		req.Workdir = &f.workdir
	}
	switch p := api.SandboxCreatePull(f.pull); {
	case f.pull == "":
	case !p.Valid():
		return req, usagef(cmd, "unknown --pull %q: use always, missing or never", f.pull)
	case len(f.kit.kits) > 0:
		return req, usagef(cmd, "--pull does not work with --kit: the image of the sandbox comes from its workload kit")
	default:
		req.Pull = &p
	}
	req.AllowNetwork, req.DenyNetwork = listPtr(splitList(f.allowNet)), listPtr(splitList(f.denyNet))
	ports, err := createPorts(f.publish)
	if err != nil {
		return req, err
	}
	req.Ports = ports
	if len(agentArgs) > 0 {
		aa := append([]string(nil), agentArgs...)
		req.AgentArgs = &aa
	}
	if req.Resources, err = resourceFlags(cmd, f.cpus, f.memory, f.disk); err != nil {
		return req, err
	}
	if req.RestartPolicy, req.IdleTimeoutSeconds, req.AutoRemove, err = f.life.values(cmd); err != nil {
		return req, err
	}
	if err := f.cache.fill(cmd, &req); err != nil {
		return req, err
	}
	if remote {
		if err := checkRemoteCreatePaths(cmd, f); err != nil {
			return req, err
		}
	}
	ssh, err := a.sshAgentRequest(cmd, f)
	if err != nil {
		return req, err
	}
	req.SshAgent = ssh
	if err := a.parseKits(cmd, f, &req); err != nil {
		return req, err
	}
	if remote {
		serverKitOptions(cmd, f, req.KitOptions)
	}
	if f.noMCP {
		req.Mcp = ptr(false)
	}
	if f.noPersonal {
		req.Personal = ptr(false)
	}
	if err := modelRequest(cmd, &f.model, &req); err != nil {
		return req, err
	}
	if flagChanged(cmd.Flags(), "display") {
		size, err := display.ParseSize(f.display)
		if err != nil {
			return req, usagef(cmd, "bad --display %q: %v", f.display, err)
		}
		req.Display = &api.DisplaySize{Width: size.Width, Height: size.Height}
	}
	if f.allowSensitive {
		req.AllowSensitiveFolders = ptr(true)
	}
	if flagChanged(cmd.Flags(), agentConfigFlag) {
		req.AgentConfig = &f.agentConfig
	}
	if f.noStart {
		req.Start = ptr(false)
	} else {
		req.Start = ptr(true)
	}
	return req, nil
}

// checkSandboxName checks --name before the CLI tells that it creates the
// sandbox. Run and create also take the ID of a sandbox that exists, so
// createSandbox refuses a name that looks like an ID. The daemon checks the
// name again.
func checkSandboxName(cmd *cobra.Command, name string) error {
	switch {
	case len(name) < 2 || len(name) > 63:
		return usagef(cmd, "the sandbox name %s must have 2 to 63 characters", quoted(name))
	case !validSandboxName(name):
		return usagef(cmd, "the sandbox name %s is not valid: use only letters, digits, hyphens and periods, and start and end each part between periods with a letter or a digit", quoted(name))
	}
	switch strings.ToLower(name) {
	case "default", "global", "system":
		return usagef(cmd, "the sandbox name %s is reserved", quoted(name))
	}
	return nil
}

// checkNewName checks the name of a new sandbox in a command that never takes
// the ID of a sandbox that exists in its place: fork and move.
func checkNewName(cmd *cobra.Command, name string) error {
	if err := checkSandboxName(cmd, name); err != nil {
		return err
	}
	if sandboxID.MatchString(name) {
		return usagef(cmd, "the sandbox name %s looks like a sandbox ID; use another name", name)
	}
	return nil
}

// sandboxID matches the ID of a sandbox.
var sandboxID = regexp.MustCompile(`^[0-9a-f]{12}$`)

// checkRemoteCreatePaths checks the other host paths of run and create for
// a remote host. These are paths on the server: the --ssh-key paths, the
// paths of the --kit-* options and the folders of oci-layout: kits. Each
// must be absolute, because the CLI cannot make a path of the server
// absolute.
func checkRemoteCreatePaths(cmd *cobra.Command, f *createFlags) error {
	for _, k := range f.sshKeys {
		if strings.HasPrefix(k, "~/") || strings.HasPrefix(k, "./") || strings.HasPrefix(k, "../") {
			if _, err := serverPath(cmd, "--ssh-key", k); err != nil {
				return err
			}
		}
	}
	fs := cmd.Flags()
	for _, o := range remoteKitPathFlags(f) {
		if !flagChanged(fs, o.name) || strings.TrimSpace(o.val) == "" || (o.off && o.val == "off") {
			continue
		}
		if _, err := serverPath(cmd, "--"+o.name, o.val); err != nil {
			return err
		}
	}
	for _, v := range f.kit.kits {
		ref, _, _ := strings.Cut(v, ",")
		if rest, ok := strings.CutPrefix(strings.TrimSpace(ref), kitLayoutPrefix); ok && rest != "" {
			if _, err := serverPath(cmd, "--kit "+kitLayoutPrefix, rest); err != nil {
				return err
			}
		}
	}
	return nil
}

// kitPathFlag is a --kit-* flag with a path on the host of the daemon.
type kitPathFlag struct {
	name, val string
	// off tells that the value "off" is not a path.
	off bool
	dst func(o *api.KitOptions) **string
}

// remoteKitPathFlags returns the --kit-* flags with a host path.
func remoteKitPathFlags(f *createFlags) []kitPathFlag {
	return []kitPathFlag{
		{"kit-ssh-agent-socket", f.kit.sshAgentSocket, false, func(o *api.KitOptions) **string { return &o.SshAgentSocket }},
		{"kit-ssh-known-hosts", f.kit.sshKnownHosts, false, func(o *api.KitOptions) **string { return &o.SshKnownHosts }},
		{"kit-git-identity-config", f.kit.gitIdentityConfig, true, func(o *api.KitOptions) **string { return &o.GitIdentityConfig }},
		{"kit-docker-auth-config", f.kit.dockerAuthConfig, false, func(o *api.KitOptions) **string { return &o.DockerAuthConfig }},
		{"kit-skills-host-store", f.kit.skillsHostStore, false, func(o *api.KitOptions) **string { return &o.SkillsHostStore }},
	}
}

// serverKitOptions puts the server paths of the --kit-* flags into o as
// clean paths with "/". The kit code makes each path absolute with the
// rules of this computer, which are wrong for a path of a server when this
// computer runs Windows.
func serverKitOptions(cmd *cobra.Command, f *createFlags, o *api.KitOptions) {
	if o == nil {
		return
	}
	fs := cmd.Flags()
	for _, k := range remoteKitPathFlags(f) {
		if !flagChanged(fs, k.name) || (k.off && k.val == "off") {
			continue
		}
		v := path.Clean(k.val)
		*k.dst(o) = &v
	}
}

// splitDash splits the arguments at "--".
func splitDash(cmd *cobra.Command, args []string) (pre, post []string) {
	if n := cmd.ArgsLenAtDash(); n >= 0 {
		return args[:n], args[n:]
	}
	return args, nil
}

// incomplete tells if the create of a sandbox did not end, for example
// because the daemon stopped. A create with the same name, or with the same
// workspace, agent and mode, makes the sandbox complete.
func incomplete(sb *api.Sandbox) bool {
	return sb.Repair != nil && *sb.Repair == api.SandboxRepairCreate
}

// runIncomplete is the result of findSandbox for a sandbox that is not
// complete. With an agent, it is as if no sandbox exists: run then creates
// it, and the daemon makes this sandbox complete. With no agent, run cannot
// create a sandbox.
func runIncomplete(sb *api.Sandbox, agent string) error {
	if agent != "" {
		return nil
	}
	return &cmdError{
		msg:  fmt.Sprintf("sandbox %s is not complete, because its create did not end", clean(sb.Name)),
		hint: fmt.Sprintf("Run the command that made it again, with the agent, for example: sandpit run %s", clean(sb.Agent)),
	}
}

// findSandbox finds the sandbox that run uses: the sandbox with --name, or
// the sandbox for the workspace and the agent. It returns no sandbox for one
// that is not complete (see runIncomplete).
func (a *app) findSandbox(ctx context.Context, c *client.Client, req api.SandboxCreate) (*api.Sandbox, error) {
	var kits []api.KitRefArgs
	if req.Kits != nil {
		kits = a.requestKits(ctx, c, req)
	}
	if req.Name != nil {
		sb, err := c.GetSandbox(ctx, *req.Name)
		if client.IsNotFound(err) {
			return nil, nil
		}
		if err == nil && req.Agent != "" && sb.Agent != req.Agent {
			return nil, &cmdError{msg: fmt.Sprintf("sandbox %s exists for the agent %s, not %s", sb.Name, sb.Agent, req.Agent), hint: "Use another --name."}
		}
		if err == nil && req.Mode != nil && sb.Mode != *req.Mode {
			// For example, a sandbox in direct mode can write the host
			// repository, and a sandbox in clone mode cannot.
			return nil, &cmdError{msg: fmt.Sprintf("sandbox %s exists in the mode %s, not %s", sb.Name, clean(string(sb.Mode)), *req.Mode),
				hint: "Use another --name. The mode is fixed when the sandbox is made."}
		}
		if err == nil && incomplete(sb) {
			return nil, runIncomplete(sb, req.Agent)
		}
		if err == nil && req.Kits != nil {
			switch {
			case sb.Kit == nil:
				return nil, &cmdError{msg: fmt.Sprintf("sandbox %s exists and has no kits", sb.Name), hint: "Use another --name."}
			case !sameKits(sb, kits):
				return nil, &cmdError{msg: fmt.Sprintf("sandbox %s exists with other kits", sb.Name),
					hint: "To change the kits, run: sandpit recreate " + sb.Name + " --kit REF"}
			}
		}
		return sb, err
	}
	if req.Worktree != nil {
		// The daemon makes the worktree path. It finds the sandbox itself.
		return nil, nil
	}
	params := &api.ListSandboxesParams{Workspace: req.Workspace}
	if req.Agent != "" {
		params.Agent = &req.Agent
	}
	list, err := c.ListSandboxes(ctx, params)
	if err != nil {
		return nil, err
	}
	var found []api.Sandbox
	var broken *api.Sandbox
	for _, sb := range list {
		if req.Agent != "" && sb.Agent != req.Agent {
			continue
		}
		if req.Mode != nil && sb.Mode != *req.Mode {
			continue
		}
		if req.Kits != nil && !incomplete(&sb) && !sameKits(&sb, kits) {
			// The daemon finds a sandbox with the same kits and
			// arguments itself.
			continue
		}
		if req.Workspace == nil {
			if str(sb.Workspace) != "" || sb.Mode != api.Mountless {
				continue
			}
		} else if !c.Remote() && !sameHostFolder(str(sb.Workspace), *req.Workspace) {
			// On a remote host, the workspace is a folder of the server,
			// and the links of this computer do not apply: the daemon
			// filter of the list (the same folder on the server) is the
			// check.
			continue
		}
		if incomplete(&sb) {
			broken = &sb
			continue
		}
		found = append(found, sb)
	}
	switch len(found) {
	case 0:
		if broken != nil {
			return nil, runIncomplete(broken, req.Agent)
		}
		return nil, nil
	case 1:
		return &found[0], nil
	}
	var names []string
	for _, sb := range found {
		names = append(names, sb.Name)
	}
	return nil, &cmdError{
		msg:  "more than one sandbox matches: " + strings.Join(names, ", "),
		hint: "Name the agent (sandpit run claude) or use: sandpit attach NAME",
	}
}

// createSandbox makes a sandbox, waits for it and shows its warnings. It
// first asks for a sensitive folder (see allowSensitive), and looks for the
// credential of the agent (see ensureCredential). The daemon makes the
// official agent template that the sandbox needs.
//
// The image and the credentials of a sandbox with kits come from its kits.
// When its kits need a kit approval, the CLI shows the new permissions and
// asks (see runKitOp). Ctrl-C cancels the create (see runCreateOp).
func (a *app) createSandbox(ctx context.Context, c *client.Client, req api.SandboxCreate) (*api.Sandbox, error) {
	// The question for a sensitive folder comes before a login.
	if err := a.checkNewSandbox(ctx, c, &req); err != nil {
		return nil, err
	}
	if err := a.checkAgentConfig(ctx, c, &req); err != nil {
		return nil, err
	}
	if err := a.checkPersonal(ctx, c, &req); err != nil {
		return nil, err
	}
	kits := a.requestKits(ctx, c, req)
	if len(kits) == 0 {
		// A model server that does not run stops the create. An agent with a
		// model server does not need its own credential.
		model, err := a.checkModel(ctx, c, req)
		if err != nil {
			return nil, err
		}
		if !model {
			if err := a.ensureCredential(ctx, c, req); err != nil {
				return nil, err
			}
		}
		if err := a.offerAgentConfig(ctx, c, req); err != nil {
			return nil, err
		}
	}
	what := "Creating the sandbox"
	if req.Name != nil {
		what = "Creating sandbox " + *req.Name
	}
	if len(kits) > 0 {
		a.infof("%s for the agent %s with %s...", what, req.Agent, plural(len(kits), "kit"))
	} else {
		a.infof("%s for the agent %s...", what, req.Agent)
	}
	a.sshCreateWarnings(ctx, c, req.SshAgent)
	sb, err := a.sendCreate(ctx, c, req, kits)
	if err != nil {
		return nil, err
	}
	a.createTips(ctx, c, sb)
	return sb, nil
}

// checkNewSandbox makes the first checks of createSandbox: the name, the base
// template and the folders.
func (a *app) checkNewSandbox(ctx context.Context, c *client.Client, req *api.SandboxCreate) error {
	if sandboxID.MatchString(str(req.Name)) {
		return &cmdError{msg: "the sandbox name " + *req.Name + " looks like a sandbox ID; use another name"}
	}
	if err := a.checkBaseTemplate(ctx, c, str(req.Template)); err != nil {
		return err
	}
	return a.allowSensitive(ctx, c, req)
}

// checkBeforeKitBuild makes the checks of a new sandbox before the build of
// the kit folders of req, because a build takes long. Only the build gives the
// references of the kits. So when a sandbox exists that perhaps has these
// kits, the checks come after the build. checks are more checks of the caller.
//
// createSandbox makes the checks again. It asks again only when the sensitive
// folders are not the same then, for example with the mounts of a dev container.
// So req does not change: a daemon with no such check does not get the field.
func (a *app) checkBeforeKitBuild(ctx context.Context, c *client.Client, req *api.SandboxCreate, checks ...func() error) error {
	if !slices.ContainsFunc(deref(req.Kits), func(k api.KitRefArgs) bool { return needsKitBuild(k.Ref) }) {
		return nil
	}
	other := *req
	other.Kits = nil
	sb, err := a.findSandbox(ctx, c, other)
	switch {
	case err != nil && req.Name != nil:
		return err // The name is for another agent or mode.
	case err != nil || sb != nil:
		return nil
	}
	for _, check := range checks {
		if err := check(); err != nil {
			return err
		}
	}
	early, text := *req, ""
	if !a.remote() {
		text, _ = a.sensitiveText(sharedWorkspace(req), deref(req.Mounts))
	}
	if err := a.checkNewSandbox(ctx, c, &early); err != nil {
		return err
	}
	a.sensitiveYes = text
	return nil
}

// requestKits returns the kits of the sandbox of a create request: the kits
// of the agent file of its agent, then the kits of the request.
func (a *app) requestKits(ctx context.Context, c *client.Client, req api.SandboxCreate) []api.KitRefArgs {
	kits := deref(req.Kits)
	if req.Template != nil || req.Agent == "" {
		return kits
	}
	if ag := a.agentInfo(ctx, c, req.Agent); ag != nil {
		kits = slices.Concat(deref(ag.Kits), kits)
	}
	return kits
}

// useSandbox is createSandbox for a sandbox sb that exists: the daemon
// starts it when req asks for it.
func (a *app) useSandbox(ctx context.Context, c *client.Client, req api.SandboxCreate, sb *api.Sandbox) (*api.Sandbox, error) {
	a.infof("Sandbox %s exists already, so create uses it.", clean(sb.Name))
	return a.sendCreate(ctx, c, req, a.requestKits(ctx, c, req))
}

// sendCreate sends the create request, waits for the sandbox and shows its
// warnings. kits are the kits of the sandbox (requestKits).
func (a *app) sendCreate(ctx context.Context, c *client.Client, req api.SandboxCreate, kits []api.KitRefArgs) (*api.Sandbox, error) {
	op, err := a.runCreateOp(ctx, c, req, kits)
	if err != nil {
		if err = a.retrySensitive(&req.AllowSensitiveFolders, err); err == nil {
			op, err = a.runCreateOp(ctx, c, req, kits)
		}
	}
	if err != nil {
		return nil, a.officialError(ctx, c, err)
	}
	sb := op.Sandbox
	if sb == nil {
		if op.Target == nil {
			return nil, &sandpitError{msg: "the daemon did not return the new sandbox"}
		}
		if sb, err = c.GetSandbox(ctx, *op.Target); err != nil {
			return nil, err
		}
	}
	a.started = sb.CreatedAt
	a.showWarnings(sb)
	a.createNotes(sb)
	if sb.Clone != nil {
		a.cloneNotes(sb)
	}
	return sb, nil
}

// cloneNotes tells how to fetch the work of a new sandbox in clone mode,
// and warns when Git cannot find the remote helper.
func (a *app) cloneNotes(sb *api.Sandbox) {
	cl := sb.Clone
	if a.remote() {
		// The source repository and the remote helper are on the server.
		a.infof("The source repository %s is on the server. To get the commits of the sandbox, run on the server: %s", clean(cl.Source), gitCommand(cl.Source, "fetch", cl.Remote))
		return
	}
	if _, err := a.probes.lookPath(GitRemoteHelper); err != nil {
		a.warnf("%s is not on your PATH, so git fetch %s does not work. Install it with sandpit, or run: sandpit doctor", GitRemoteHelper, clean(cl.Remote))
	}
	a.infof("To get the commits of the sandbox, run: %s", gitCommand(cl.Source, "fetch", cl.Remote))
}

func (a *app) showWarnings(sb *api.Sandbox) {
	for _, w := range strs(sb.Warnings) {
		if a.noCredential != "" && strings.Contains(w, setSecretCommand(a.noCredential)) {
			continue // ensureCredential told it already.
		}
		if strings.HasPrefix(w, agentConfigWarning) {
			continue
		}
		a.warnf("%s", oneLine(w))
	}
	a.showAgentConfigWarnings(sb)
	a.warnLimited(sb)
}

// ensureRunning starts a sandbox that does not run.
// It warns about each published port that the daemon cannot open.
func (a *app) ensureRunning(ctx context.Context, c *client.Client, sb *api.Sandbox) (*api.Sandbox, error) {
	return a.ensureRunningWith(ctx, c, sb, c.StartSandbox)
}

// ensureRunningWith is ensureRunning with the call that starts the sandbox.
func (a *app) ensureRunningWith(ctx context.Context, c *client.Client, sb *api.Sandbox, start func(context.Context, string) (*api.Operation, error)) (*api.Sandbox, error) {
	var err error
	if sb.State == api.SandboxStateCreating || sb.State == api.SandboxStateStarting || sb.State == api.SandboxStateStopping {
		if sb, err = a.pollSandbox(ctx, c, sb.Name); err != nil {
			return nil, err
		}
	}
	switch sb.State {
	case api.SandboxStateRunning:
		a.warnFailedPorts(sb)
		return sb, nil
	case api.SandboxStateStopped, api.SandboxStateError:
		if why := stoppedBecause(sb); why != "" {
			a.infof("Sandbox %s stopped before, because %s.", clean(sb.Name), why)
		}
		a.infof("Starting sandbox %s...", clean(sb.Name))
		op, err := start(ctx, sb.Name)
		if err != nil {
			return nil, err
		}
		if _, err = a.waitOp(ctx, c, op.Id, "start"); err != nil {
			return nil, err
		}
		// The sandbox of the operation does not tell the agent arguments
		// (see tellRun).
		if sb, err = c.GetSandbox(ctx, sb.Name); err != nil {
			return nil, err
		}
		if sb.StartedAt != nil {
			a.started = *sb.StartedAt
		}
		a.warnFailedPorts(sb)
		a.sharedNote(sb)
		a.warnDiskStop(sb)
		a.warnHalfRestore(sb)
		a.showAgentConfigWarnings(sb)
	}
	if sb.State != api.SandboxStateRunning {
		msg := fmt.Sprintf("sandbox %s is %s", sb.Name, sb.State)
		if e := str(sb.Error); e != "" {
			msg += ": " + e
		}
		return nil, &sandpitError{msg: msg, hint: "sandpit inspect " + sb.Name}
	}
	return sb, nil
}

// warnDiskStop warns about a sandbox that started above its disk limit: it
// can write only a little more. sb can be nil.
func (a *app) warnDiskStop(sb *api.Sandbox) {
	if sb == nil || sb.DiskStopBytes == nil {
		return
	}
	limit := "its limit"
	if n := sb.Resources.DiskBytes; n != nil {
		limit += " of " + termtext.Size(*n)
	}
	a.warnf("the disk of sandbox %s uses more than %s. The daemon stops the sandbox when the disk uses more than %s. Delete files in the sandbox, or copy your work out with: sandpit cp %s:PATH .",
		clean(sb.Name), limit, termtext.Size(*sb.DiskStopBytes), clean(sb.Name))
}

// halfRestoreWarning starts the warning of the daemon about a workspace that
// can have files of two states.
const halfRestoreWarning = "The daemon stopped during the restore of the workspace."

// warnHalfRestore shows this warning after a start: the agent goes on with
// these files. sb can be nil.
func (a *app) warnHalfRestore(sb *api.Sandbox) {
	if sb == nil {
		return
	}
	for _, w := range strs(sb.Warnings) {
		if strings.HasPrefix(w, halfRestoreWarning) {
			a.warnf("%s", oneLine(w))
		}
	}
}

// stoppedBecause tells why a sandbox stopped with no request of a user, or
// "". A user who starts the sandbox again must know it: the same can occur
// again.
func stoppedBecause(sb *api.Sandbox) string {
	limit := func(n *int64) string {
		if n == nil || *n <= 0 {
			return ""
		}
		return " of " + termtext.Size(*n)
	}
	switch str(sb.StopReason) {
	case "memory-limit":
		return "it needed more than its memory limit" + limit(sb.Resources.MemoryBytes)
	case "disk-limit":
		return "its disk used more than its limit" + limit(sb.Resources.DiskBytes)
	case "host-memory":
		return "the host had no free memory"
	case "idle-timeout":
		return "nobody used it for its idle timeout of " + idleText(val(sb.IdleTimeoutSeconds))
	}
	return ""
}

// removeEnded stops a sandbox with an automatic removal after its agent
// ended. The daemon then removes the sandbox. The exit code of the command
// stays that of the agent, so an error is a warning.
func (a *app) removeEnded(ctx context.Context, c *client.Client, name string) {
	a.infof("The agent ended. Removing sandbox %s...", clean(name))
	op, err := c.StopSandbox(ctx, name, nil)
	if err == nil {
		op, err = a.waitOp(ctx, c, op.Id, "stop "+name)
	}
	switch {
	case client.IsNotFound(err):
		// The daemon removed it.
	case err != nil:
		_, msg, _ := classify(err)
		a.warnf("cannot remove sandbox %s: %s. To remove it, run: sandpit rm -f %s", clean(name), clean(msg), clean(name))
	default:
		a.keptWarnings(op.Sandbox)
	}
}

// keptWarnings shows why the daemon kept a sandbox with an automatic removal
// after a stop. sb is nil when the daemon removed the sandbox.
func (a *app) keptWarnings(sb *api.Sandbox) {
	if sb == nil || !val(sb.AutoRemove) {
		return
	}
	for _, w := range strs(sb.Warnings) {
		a.warnf("%s", oneLine(w))
	}
}

func (a *app) printSandbox(sb *api.Sandbox, verb string) error {
	switch {
	case a.jsonOut():
		return a.printJSON(sb)
	case a.quiet:
		_, err := fmt.Fprintln(a.out, clean(sb.Name))
		return err
	}
	_, err := fmt.Fprintf(a.out, "Sandbox %s %s (%s).\n", clean(sb.Name), verb, sb.State)
	return err
}

func (a *app) runCmd() *cobra.Command {
	var f createFlags
	cmd := &cobra.Command{
		Use:   "run [AGENT] [PATH...] [-- AGENT_ARGS...]",
		Short: "Start an agent in a sandbox and attach to it",
		Long: `Run starts an agent in a sandbox for a folder and attaches the terminal to
the agent session.

A sandbox is keyed by its workspace path and its agent. If a sandbox exists
for PATH (default: the current folder) and AGENT, run uses it and starts it
if it is stopped. Else run creates it. With no AGENT, run uses the one
sandbox of the folder. More PATHs are mounted at the same path.

The arguments after -- are for this run of the agent. The sandbox does not
keep them. When the agent runs already, it cannot get arguments: run says so
and offers to attach.

With --continue, the agent goes on with its last conversation, for example
after a stop of the sandbox. A new sandbox gets the last conversation of the
agent in this folder from the history, for example of a sandbox that you
removed (see sandpit history). When there is none, the agent starts a new one.

With --prompt, the agent does one task and ends. It gets no terminal, so the
output is clean. Run sends its input to the agent, and returns the exit code
of the agent. The agent also gets no terminal when the input or the output
of run is not a terminal.

When the host has no credential for the agent of a new sandbox, run asks you
to log in or to set a key. With no terminal, or with --no-input, it shows a
warning. For an agent of your own, it only shows the warning.

In review mode (--mode review), the writes of the sandbox go to an overlay,
and the host folder does not change. See the changes with sandpit diff NAME.
Copy them to the host with sandpit apply NAME. Extra mounts must be
read-only.

The backend of a new sandbox comes from --backend, else from the backend
setting. microvm is the microVM backend of the host: libkrun on Linux, vz
on macOS and openvmm on Windows. auto selects the microVM backend when it
works on the host. Else, on Linux, it selects gvisor. A sandbox keeps its
backend. Run sandpit doctor to see which backends work.

With --provider and --model, the agent of a new sandbox uses another model
server, for example Ollama on this computer. The daemon checks that the
server runs and has the model. The sandbox can reach only that server and
that port. The model server is fixed when run makes the sandbox. To give an
option to the agent itself, put it after --.

An agent works with no question in a sandbox. With --ask, its session keeps
its own permission prompts. A sandbox keeps the value. To change it, stop the
sandbox first.

With --kit, the image and the capabilities of a new sandbox come from kits
(see sandpit kit and sandpit create --help). With no AGENT, run uses the one
sandbox of the folder that has these kits.

With --account, the sandbox uses the secrets of an account, for example the
keys for your work, and never the global secrets of these services. Make the
account with "sandpit secret set SERVICE --account NAME". The accounts are
fixed when run makes the sandbox.

With --publish, a program on the host can connect to a port of the sandbox.
Give only the guest port to get a free host port. For a sandbox that exists,
run publishes the ports that it does not have. See sandpit port.

On a remote host (--host), PATH and the source of --mount are folders on
the server. Give absolute paths. With no PATH, the sandbox is mountless.

Press Ctrl-P Ctrl-Q to detach. The agent keeps running, also when the
terminal closes. When the daemon restarts, run connects to the agent again.
To detach with other keys, use --detach-keys or the setting detach_keys.
Run returns the exit code of the agent.

Press Ctrl-C during the create to cancel it. The daemon then removes the new
sandbox.`,
		Example: `  sandpit run claude
  sandpit run claude --continue
  sandpit run claude --prompt "fix the failing test"
  git diff | sandpit run claude --prompt "review this change"
  sandpit run codex ~/src/api ~/src/shared
  sandpit run claude --devcontainer
  sandpit run claude --mode mountless --name scratch
  sandpit run claude --mode clone
  sandpit run claude --mode review
  sandpit run claude -p 3000 -p 8080:80
  sandpit run claude --worktree feature-x -- --model opus
  sandpit run claude --provider ollama --model MODEL
  sandpit run claude --ask
  sandpit run claude --ssh-agent --ssh-key ~/.ssh/id_ed25519.pub
  sandpit run claude --account work
  sandpit run shell -- -c "npm test"
  sandpit run shell --kit ghcr.io/acme/agent-kit:1`,
		ValidArgsFunction: a.completeCreate,
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.runAgent(cmd, &f, args)
		},
	}
	f.register(cmd.Flags())
	completeCacheFlags(cmd)
	a.completeModelFlags(cmd, &f)
	cmd.Flags().BoolVarP(&f.detach, "detach", "d", false, "start the sandbox and the agent, but do not attach")
	cmd.Flags().StringVar(&f.prompt, "prompt", "", "give the agent this one task, with no terminal, and end; - reads the task from the input")
	cmd.Flags().BoolVar(&f.resume, "continue", false, "go on with the last conversation of the agent in the sandbox; a new sandbox gets it from the history")
	a.addDetachKeys(cmd)
	cmd.Flags().StringVar(&f.devcontainer, devcontainerFlag, "", "make the sandbox with the devcontainer.json file of the workspace, or with the file of --devcontainer=PATH")
	cmd.Flags().Lookup(devcontainerFlag).NoOptDefVal = devcontainerFind
	return cmd
}

func (a *app) createCmd() *cobra.Command {
	var f createFlags
	cmd := &cobra.Command{
		Use:   "create AGENT [PATH...] [-- AGENT_ARGS...]",
		Short: "Create a sandbox and do not attach",
		Long: `Create makes a sandbox for a folder (default: the current folder) and an
agent, and starts it. If a sandbox exists for the folder, the agent and the
mode, or with --name, create uses it. When that sandbox does not have the
options of the command, create stops and tells which options are not the
same. Change the sandbox with sandpit update.

The sandbox keeps the arguments after --: the agent gets them at each start.
For the arguments of one run, use sandpit run AGENT -- ARGS.

When the host has no credential for the agent, create asks you to log in or
to set a key. With no terminal, or with --no-input, it shows a warning. For an
agent of your own, it only shows the warning.

The mode of the workspace is fixed when create makes the sandbox. In review
mode (--mode review), the writes of the sandbox go to an overlay, and the
host folder does not change. See the changes with sandpit diff NAME. Copy
them to the host with sandpit apply NAME. Extra mounts must be read-only.

With --account, the sandbox uses the secrets of an account and never the
global secrets of these services. Make the account with "sandpit secret set
SERVICE --account NAME".

With --publish, a program on the host can connect to a port of the sandbox.
Give only the guest port to get a free host port. When another program uses
a host port, create stops before it makes the sandbox. See sandpit port.

On a remote host (--host), PATH and the source of --mount are folders on
the server. Give absolute paths. With no PATH, the sandbox is mountless.

With --kit, the image of the sandbox comes from kits: the workload kit
first, then the mixin kits. Give the arguments of a kit after its
reference, for example --kit ghcr.io/acme/kit:1,region=eu. A comma that
comes before NAME= starts a new argument. Other processes on the host can
read the command line, so do not give a secret as an argument value.

The kits ask for capabilities, and these give the permissions of the
sandbox. When no grant covers the permissions, the daemon asks for a kit
approval. In a terminal, create shows the new permissions and asks. With
--no-input, create denies the approval and stops. To make a sandbox with no
question, store a grant first (sandpit kit grant). Use --reject-capability
to turn off an optional capability. The kits are fixed when create makes
the sandbox. To change them, use sandpit recreate.

Press Ctrl-C to cancel the create. The daemon then removes the new sandbox.
A sandbox that existed before stays.`,
		Example: `  sandpit create claude
  sandpit create codex ~/src/api --mode clone
  sandpit create claude --mode review --shadow node_modules
  sandpit create shell --kit ghcr.io/acme/agent-kit:1,region=eu --kit ghcr.io/acme/tools-kit:2
  sandpit create shell --kit ghcr.io/acme/agent-kit:1 --reject-capability clipboard@1`,
		ValidArgsFunction: a.completeCreate,
		RunE: func(cmd *cobra.Command, args []string) error {
			pre, agentArgs := splitDash(cmd, args)
			if len(pre) == 0 || looksLikePath(pre[0]) {
				return usagef(cmd, "create needs an AGENT, for example: sandpit create claude")
			}
			agent := agentName(pre[0])
			req, err := a.parseCreate(cmd, &f, agent, pre[1:], agentArgs)
			if err != nil {
				return err
			}
			c, err := a.client()
			if err != nil {
				return err
			}
			if err := a.checkAgent(cmd.Context(), c, cmd, agent); err != nil {
				return err
			}
			if req.Accounts, err = a.accountsRequest(cmd, c, f.accounts); err != nil {
				return err
			}
			if err := a.checkCopiedEnv(cmd.Context(), c, f.envSet, f.name); err != nil {
				return err
			}
			if err := a.checkBeforeKitBuild(cmd.Context(), c, &req); err != nil {
				return err
			}
			if err := a.buildKitFolders(cmd, deref(req.Kits)); err != nil {
				return err
			}
			sb, err := a.existingSandbox(cmd.Context(), c, req)
			if err != nil {
				return err
			}
			if sb != nil {
				if err := a.checkOtherOptions(sb, a.otherOptions(cmd, &f, &req, sb, true)); err != nil {
					return err
				}
				sb, err = a.useSandbox(cmd.Context(), c, req, sb)
			} else {
				sb, err = a.createSandbox(cmd.Context(), c, req)
			}
			if err != nil {
				return err
			}
			if req.Ports != nil {
				a.warnFailedPorts(sb)
				a.showPublished(c, sb.Name, sandboxPorts(sb))
			}
			return a.printSandbox(sb, "is ready")
		},
	}
	f.register(cmd.Flags())
	completeCacheFlags(cmd)
	a.completeModelFlags(cmd, &f)
	cmd.Flags().BoolVar(&f.noStart, "no-start", false, "create the sandbox but do not start it")
	return cmd
}

func (a *app) attachCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "attach NAME",
		Short: "Attach to the agent session of a sandbox",
		Long: `Attach connects the terminal to the agent session of a sandbox. It starts
the sandbox if it is stopped. Press Ctrl-P Ctrl-Q to detach. The agent keeps
running, also when the terminal closes. To detach with other keys, use
--detach-keys or the setting detach_keys.

When the daemon restarts, attach connects again for up to 30 seconds.`,
		Example:           "  sandpit attach claude-my-app",
		Args:              exactArgs(1, "one sandbox NAME"),
		ValidArgsFunction: a.completeFirstSandbox,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			sb, err := c.GetSandbox(ctx, args[0])
			if err != nil {
				return err
			}
			a.warnModel(ctx, c, sb)
			if sb, err = a.ensureRunning(ctx, c, sb); err != nil {
				return err
			}
			return a.attachAgent(ctx, c, sb)
		},
	}
	a.addDetachKeys(cmd)
	return cmd
}

func (a *app) lsCmd() *cobra.Command {
	var all bool
	cmd := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list", "ps"},
		Short:   "List sandboxes",
		Long: `List shows the sandboxes that are not stopped. Use -a to show all
sandboxes: also the stopped sandboxes, the helper sandboxes of local MCP
servers (AGENT "MCP helper"), the sandboxes that make the template of an
agent file (AGENT "agent build") and the builder sandboxes (AGENT "builder").
When stopped sandboxes are not in the list, a line on stderr tells how many.

PORTS shows the published ports, HOST->SANDBOX. sandpit inspect NAME shows
the state of each port. LAST USED is the last time that somebody, or the
agent, used the sandbox.

The column ACTIVITY is there when Sandpit knows what an agent does. It tells
what the agent does now, and since when: starting, working, waits for input,
waits for permission, finished, failed or idle. A question mark, as in
"idle? (3m)", tells that Sandpit guesses the state from the terminal output
of the agent.

The column CHANGES is there when a sandbox has work that you did not take.
For review mode, it is the number of changes that you did not apply. For
clone mode, it is the number of commits that you did not merge, of files that
are not committed and of Git stash entries. The numbers come from the last
check: a diff, an apply, the end of an agent session or a stop. "not checked"
is for a stopped sandbox whose work the daemon did not check, for example a
fork that did not start yet.

The column ALERTS is there when a sandbox changed something that can run code
on the host. It is the number of open alerts: see them with sandpit guard ls.`,
		Example: `  sandpit ls
  sandpit ls --all
  sandpit ls --format json`,
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			var params *api.ListSandboxesParams
			if all {
				params = &api.ListSandboxesParams{Helpers: ptr(true)}
			}
			list, err := c.ListSandboxes(cmd.Context(), params)
			if err != nil {
				return err
			}
			out := []api.Sandbox{}
			for _, sb := range list {
				if all || sb.State != api.SandboxStateStopped {
					out = append(out, sb)
				}
			}
			hidden := len(list) - len(out)
			sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
			switch {
			case a.jsonOut():
				return a.printJSON(out)
			case a.quiet:
				for _, sb := range out {
					fmt.Fprintln(a.out, clean(sb.Name))
				}
				return nil
			}
			return a.printSandboxTable(out, hidden, len(list))
		},
	}
	cmd.Flags().BoolVarP(&all, "all", "a", false, "show all sandboxes, also the stopped ones, the helper sandboxes and the builder sandboxes")
	return cmd
}

// lastUsed returns the time since the last use of a sandbox, or "" when it
// never ran.
func lastUsed(sb *api.Sandbox) string {
	if sb.LastUsedAt == nil {
		return ""
	}
	return ago(*sb.LastUsedAt)
}

// stateText returns the state of a sandbox. When a sandbox stopped with no
// request of a user, the text has the reason: "stopped (memory limit)".
func stateText(sb *api.Sandbox) string {
	if r := str(sb.StopReason); r != "" && sb.State == api.SandboxStateStopped {
		return string(sb.State) + " (" + strings.ReplaceAll(r, "-", " ") + ")"
	}
	return string(sb.State)
}

func (a *app) inspectCmd() *cobra.Command {
	return &cobra.Command{
		Use:               "inspect NAME...",
		Short:             "Show the details of sandboxes",
		Args:              minArgs(1, "one or more sandbox NAMEs"),
		ValidArgsFunction: a.completeSandboxes,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			var list []api.Sandbox
			var mcp []*api.SandboxMcp
			err = a.each(args, func(name string) error {
				sb, err := c.GetSandbox(cmd.Context(), name)
				if err != nil {
					return err
				}
				list = append(list, *sb)
				var m *api.SandboxMcp
				if !a.jsonOut() && sb.Helper == nil {
					// The MCP row is extra: a daemon with no MCP
					// gateway, or an error, gives no row.
					m, _ = c.SandboxMCP(cmd.Context(), sb.Id, false)
				}
				mcp = append(mcp, m)
				return nil
			})
			if a.jsonOut() {
				if list == nil {
					list = []api.Sandbox{}
				}
				if perr := a.printJSON(list); perr != nil {
					return perr
				}
				return err
			}
			for i, sb := range list {
				if i > 0 {
					fmt.Fprintln(a.out)
				}
				a.printSandboxDetails(&sb, mcp[i])
			}
			return err
		},
	}
}

// printSandboxDetails writes the details of a sandbox. m is the MCP state
// of the sandbox, or nil.
func (a *app) printSandboxDetails(sb *api.Sandbox, m *api.SandboxMcp) {
	t := newTable(a.out)
	t.row("Name:", sb.Name)
	t.row("ID:", sb.Id)
	t.row("Agent:", sb.Agent)
	if sb.Model != nil {
		t.row("Model:", oneLine(modelText(sb.Model)))
	}
	if sb.Ask != nil && *sb.Ask {
		t.row("Permission prompts:", "on")
	}
	t.row("State:", stateText(sb))
	if e := str(sb.Error); e != "" {
		t.row("Error:", oneLine(e))
	}
	if sb.Repair != nil {
		t.row("Repair:", repairHint(sb))
	}
	activityRows(t, sb.AgentStatus)
	t.row("Mode:", string(sb.Mode))
	t.row("Workspace:", str(sb.Workspace))
	t.row("Workdir:", str(sb.Workdir))
	if cl := sb.Clone; cl != nil {
		state := "not made yet (the first start makes it)"
		if cl.Ready {
			state = "ready"
		}
		t.row("Clone:", clean(cl.Path)+", "+state)
		t.row("Clone source:", clean(cl.Source))
		t.row("Git remote:", clean(cl.Remote)+" (fetch with: "+gitCommand(cl.Source, "fetch", cl.Remote)+")")
		if u := str(cl.Origin); u != "" {
			t.row("Clone origin:", u)
		}
		cloneRows(t, sb)
	}
	hostRows(t, sb)
	guardRows(t, sb)
	t.row("Backend:", sb.Backend)
	tpl := sb.Template.Ref
	if d := str(sb.Template.Digest); d != "" {
		tpl += " (" + d + ")"
	}
	t.row("Template:", tpl)
	if k := sb.Kit; k != nil {
		refs := make([]string, 0, len(k.Refs))
		for _, r := range k.Refs {
			refs = append(refs, kitCell(r))
		}
		t.row("Kits:", strings.Join(refs, ", "))
		if val(k.AgentBase) {
			t.row("Kits add to:", "the agent "+clean(sb.Agent)+" ("+clean(orNone(str(k.AgentTemplate)))+")")
		}
		if k.Phase != nil && *k.Phase != "" {
			t.row("Kit phase:", kitCell(string(*k.Phase)))
		}
	}
	t.row("Resources:", resourcesText(sb.Resources))
	if sb.DiskUsageBytes != nil {
		usage := humanSize(*sb.DiskUsageBytes)
		if n := sb.DiskStopBytes; n != nil {
			usage += " (above the limit; the daemon stops the sandbox above " + termtext.Size(*n) + ")"
		}
		t.row("Disk usage:", usage)
	}
	if sb.MemoryUsageBytes != nil {
		t.row("Memory:", humanSize(*sb.MemoryUsageBytes)+" in use")
	}
	if k := sb.MemoryKill; k != nil {
		what, why := "1 process", "the memory limit"
		if k.Count != 1 {
			what = fmt.Sprintf("%d processes", k.Count)
		}
		if k.Reason == "host-memory" {
			why = "the memory of the host"
		}
		t.row("Memory stops:", fmt.Sprintf("the kernel of the host stopped %s because of %s, the last one %s", what, why, ago(k.At)))
	}
	if in, out := sb.NetworkReceivedBytes, sb.NetworkSentBytes; in != nil && out != nil {
		t.row("Network:", humanSize(*in)+" received, "+humanSize(*out)+" sent")
	}
	for _, m := range sb.Mounts {
		mode := "rw"
		switch {
		case m.Review != nil && *m.Review:
			mode = "review"
		case m.ReadOnly != nil && *m.ReadOnly:
			mode = "ro"
		}
		t.row("Mount:", fmt.Sprintf("%s -> %s (%s)", m.Source, m.Destination, mode))
	}
	if r := sb.Review; r != nil {
		t.row("Review:", reviewText(sb.Name, r))
	}
	if cp := checkpointsText(sb); cp != "" {
		t.row("Checkpoints:", cp)
	}
	if f := sb.ForkedFrom; f != nil {
		t.row("Forked from:", forkText(f))
	}
	for _, s := range shadowList(strs(sb.Shadows), strs(sb.ShadowFiles)) {
		t.row("Shadow:", s)
	}
	if sb.Caches != nil {
		t.row("Package caches:", cachesText(sb.Caches))
	}
	if p := pendingText(sb); p != "" {
		t.row("After a restart:", p+" (run: sandpit restart "+sb.Name+")")
	}
	if p := restartPolicy(sb); p != api.RestartNo {
		t.row("Restart policy:", string(p))
	}
	if n := val(sb.IdleTimeoutSeconds); n > 0 {
		t.row("Idle timeout:", idleText(n))
	}
	if val(sb.AutoRemove) {
		t.row("Automatic removal:", "on: the daemon removes the sandbox when it stops")
	}
	portRows(t, sb)
	if sb.SshAgent != nil {
		t.row("SSH agent:", sshAgentText(sb.SshAgent))
	}
	if d := sb.Display; d != nil {
		t.row("Display:", displayRowText(sb.Name, d))
	}
	if sb.AgentConfig != nil && *sb.AgentConfig {
		t.row("Agent config:", "a copy of your instructions, skills and commands")
	}
	if sb.Personal != nil && !*sb.Personal {
		t.row("Personal setup:", "off (the sandbox was made with --no-personal)")
	}
	mcpRow(t, sb, m)
	t.row("Services:", strings.Join(strs(sb.Services), ", "))
	if sb.Accounts != nil && len(*sb.Accounts) > 0 {
		t.row("Accounts:", accountsText(*sb.Accounts))
	}
	t.row("Limited:", strings.Join(strs(sb.Limited), ", "))
	for _, w := range strs(sb.Warnings) {
		t.row("Warning:", oneLine(w))
	}
	t.row("Created:", sb.CreatedAt.Local().Format("2006-01-02 15:04:05"))
	if sb.StartedAt != nil {
		t.row("Started:", sb.StartedAt.Local().Format("2006-01-02 15:04:05"))
	}
	if sb.LastUsedAt != nil {
		t.row("Last used:", lastUsed(sb))
	}
	if s := sb.AgentSession; s != nil {
		state := "stopped"
		if s.Running {
			state = "running"
		} else if s.ExitCode != nil {
			state = fmt.Sprintf("exited with code %d", *s.ExitCode)
		}
		t.row("Agent session:", state)
	}
	_ = t.flush()
}

// each runs fn for each name. With one name it returns the error. With more
// names it prints each error, continues, and returns a reportedError.
func (a *app) each(names []string, fn func(name string) error) error {
	if len(names) == 1 {
		return fn(names[0])
	}
	worst := 0
	for _, n := range names {
		if err := fn(n); err != nil {
			code, msg, hint := classify(err)
			text := fmt.Sprintf("Error: %s: %s\n", clean(n), clean(msg))
			if hint != "" {
				text += fmt.Sprintf("Hint: %s\n", clean(hint))
			}
			fmt.Fprint(a.errOut, text)
			worst = max(worst, code)
		}
	}
	if worst != 0 {
		return &exitError{code: worst}
	}
	return nil
}

func (a *app) startCmd() *cobra.Command {
	var all allFlag
	cmd := &cobra.Command{
		Use:   "start NAME... | --all",
		Short: "Start stopped sandboxes and do not attach",
		Long: `Start starts stopped sandboxes, up to 8 at the same time. The agent session
starts too. Use sandpit attach NAME to connect to it.`,
		Example: `  sandpit start claude-my-app
  sandpit start --all`,
		Args:              all.args,
		ValidArgsFunction: a.completeStates(api.SandboxStateStopped, api.SandboxStateError),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			args, err = all.names(cmd.Context(), c, args, api.SandboxStateStopped, api.SandboxStateError)
			if err != nil {
				return err
			}
			if len(args) == 0 {
				return a.noneLeft("No stopped sandboxes.")
			}
			a.working("Starting", args)
			return a.eachOperation(args, func(name string) (*api.Operation, error) {
				op, err := c.StartSandbox(cmd.Context(), name)
				if err != nil {
					return nil, err
				}
				return a.waitOp(cmd.Context(), c, op.Id, "start "+name)
			}, func(_ string, op *api.Operation) {
				a.warnFailedPorts(op.Sandbox)
				a.warnDiskStop(op.Sandbox)
				a.warnHalfRestore(op.Sandbox)
				a.warnModel(cmd.Context(), c, op.Sandbox)
				a.sharedNote(op.Sandbox)
				if op.Sandbox != nil {
					a.showAgentConfigWarnings(op.Sandbox)
				}
			})
		},
	}
	all.register(cmd, "start all stopped sandboxes")
	return cmd
}

func (a *app) stopCmd() *cobra.Command {
	var (
		timeout int
		all     allFlag
	)
	cmd := &cobra.Command{
		Use:   "stop NAME... | --all",
		Short: "Stop sandboxes (the disk stays)",
		Long: `Stop ends all programs in the sandboxes, and then the sandboxes. The disks
stay. Each program gets SIGTERM and the time of --timeout to end. A program
with a terminal, such as a shell, also gets SIGHUP. With --timeout 0, the
programs get no time.

Stop also removes a running sandbox that has --rm (see sandpit create) and
its disk. When the sandbox has changes of review mode that are not applied, or
work of clone mode that is not on the host, it stays, and stop tells why. A
sandbox that does not run also stays.

Stop works on up to 8 sandboxes at the same time.`,
		Example: `  sandpit stop claude-my-app
  sandpit stop --all`,
		Args:              all.args,
		ValidArgsFunction: a.completeStates(api.SandboxStateRunning, api.SandboxStateStarting),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			t, err := stopTimeout(cmd, timeout)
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
			a.working("Stopping", args)
			return a.eachOperation(args, func(name string) (*api.Operation, error) {
				op, err := c.StopSandbox(cmd.Context(), name, t)
				if err != nil {
					return nil, err
				}
				return a.waitOp(cmd.Context(), c, op.Id, "stop "+name)
			}, func(name string, op *api.Operation) {
				if op.Sandbox == nil {
					a.infof("Removed sandbox %s and its disk, because it has --rm.", clean(name))
					_ = a.historyAfterRemove(cmd.Context(), c, str(op.Target), name, false)
					return
				}
				a.keptWarnings(op.Sandbox)
				// With a timeout of 0, the user asked for a stop with no copy.
				if gap := str(op.Sandbox.HistoryGap); gap != "" && (t == nil || *t > 0) {
					a.warnf("%s", oneLine(gap))
				}
				a.guardNotes(cmd.Context(), c, name)
			})
		},
	}
	registerStopTimeout(cmd, &timeout)
	all.register(cmd, "stop all running sandboxes")
	return cmd
}

func (a *app) rmCmd() *cobra.Command {
	var (
		force, worktree, forget bool
		all                     allFlag
	)
	cmd := &cobra.Command{
		Use:     "rm NAME... | --all",
		Aliases: []string{"remove"},
		Short:   "Remove sandboxes and their disks",
		Long: `Rm removes sandboxes, their disks, their checkpoints, their sandbox rules
and their sandbox secrets. A running sandbox needs --force: its programs get
SIGTERM and 1 second to end. A fork of the sandbox stays.

For a sandbox in clone mode, rm asks first when the clone has work that is
not on the host: commits, files that are not committed or Git stash entries.
The numbers come from the check at the last stop, which also gets the
commits into the host repository (the setting clone.auto_fetch). With
--force, rm does the same check on a running sandbox, does not ask, and
warns about the work that it deleted. Rm removes the remote sandpit-NAME from
the host repository, but only when its URL is still sandpit::NAME. Branches
sandpit-NAME/* with commits that you did not merge stay.

For a sandbox in review mode, rm asks first when the sandbox has changes
that you did not apply. The changes are lost with the disk. The count comes
from the last check of the changes: a diff, an apply or a stop. Rm also asks
when Sandpit did not count the changes, for example in a fork that did not
start yet.

Rm also asks first when the sandbox has checkpoints that you made (sandpit
checkpoint). They are lost with the sandbox.

The conversations of the agent stay in the history (sandpit history). To
remove them too, use --forget-history. When the history can miss
conversations of a stopped sandbox, for example after a crash, rm asks
first. To copy them, start the sandbox and stop it again.

The Git worktree of --worktree stays, and rm prints the command that removes
it. With --worktree, rm removes the worktree that is the workspace, and the
branch when Sandpit made it. It does this only when no work is lost: the
worktree has no file that is not committed, and another branch or a tag has
all commits. Else rm says why, and removes nothing, also with --force. The files
that .gitignore ignores are deleted with the worktree. But rm refuses when an
ignored folder is a Git repository with commits that no remote of it has.

With --all, rm removes all the sandboxes, also those that run. It asks one
question first. The question gives the names and what you lose. With
--all --force, it does not ask.`,
		Example: `  sandpit rm claude-my-app
  sandpit rm -f claude-my-app shell-scratch
  sandpit rm --worktree claude-feature-x`,
		Args:              all.args,
		ValidArgsFunction: a.completeSandboxes,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.client()
			if err != nil {
				return err
			}
			if all {
				if worktree {
					return usagef(cmd, "--worktree needs sandbox NAMEs; it does not work with --all")
				}
				list, err := c.ListSandboxes(cmd.Context(), nil)
				if err != nil {
					return err
				}
				list = slices.DeleteFunc(list, func(sb api.Sandbox) bool {
					return sb.Helper != nil || sb.State == api.SandboxStateRemoving
				})
				if len(list) == 0 {
					return a.noneLeft("There are no sandboxes to remove.")
				}
				if !force {
					if forget {
						// The user does not want the conversations.
						for i := range list {
							list[i].HistoryGap = nil
						}
					}
					q, err := a.removeQuestion(cmd.Context(), c, "all "+plural(len(list), "sandbox"), list)
					if err != nil {
						return err
					}
					if err := a.confirm(q, "sandpit rm --all -f"); err != nil {
						return err
					}
				}
				// The answer yes is also for the sandboxes that run.
				force = true
				args = sandboxNames(list)
			}
			return a.removeSandboxes(cmd.Context(), c, args, removeOptions{force: force, worktree: worktree, forget: forget})
		},
	}
	cmd.Flags().BoolVarP(&force, "force", "f", false, "stop a running sandbox first, and do not ask about work that is only in the sandbox")
	cmd.Flags().BoolVar(&worktree, "worktree", false, "remove also the Git worktree that is the workspace, when no work is lost")
	cmd.Flags().BoolVar(&forget, "forget-history", false, "also remove the conversations of the sandbox from the history")
	all.register(cmd, "remove all sandboxes, also those that run (asks one question)")
	return cmd
}

// removeOptions are the options of removeSandboxes.
type removeOptions struct {
	// force removes with no question.
	force bool
	// worktree also removes the Git worktrees that are the workspaces.
	worktree bool
	// forget also removes the conversations from the history.
	forget bool
}

// removeSandboxes removes the sandboxes of names for rm. Without force, it
// first asks for each sandbox that has work that is lost.
func (a *app) removeSandboxes(ctx context.Context, c *client.Client, names []string, o removeOptions) error {
	force, worktree := o.force, o.worktree
	// The sandboxes before the remove, or nil for one that it cannot get.
	var mu sync.Mutex
	before := map[string]*api.Sandbox{}
	// The questions come first, and one at a time.
	refused := map[string]error{}
	var agreed []string
	for _, name := range uniqueNames(names) {
		if !force {
			sb, err := a.beforeRemove(ctx, c, name, false)
			if err == nil {
				err = a.confirmPending(ctx, c, sb, name, o)
			}
			if err != nil {
				refused[name] = err
				continue
			}
			before[name] = sb
		}
		agreed = append(agreed, name)
	}
	if len(agreed) > 0 {
		a.working("Removing", agreed)
	}
	remove := c.RemoveSandbox
	if worktree {
		remove = c.RemoveSandboxAndWorktree
	}
	var gone []*api.Sandbox
	kept := false
	err := a.eachOperation(names, func(name string) (*api.Operation, error) {
		if err := refused[name]; err != nil {
			return nil, err
		}
		if force {
			sb, err := a.beforeRemove(ctx, c, name, true)
			if err != nil {
				return nil, err
			}
			mu.Lock()
			before[name] = sb
			mu.Unlock()
		}
		return a.removeSandbox(ctx, c, name, force, remove)
	}, func(name string, op *api.Operation) {
		mu.Lock()
		sb := before[name]
		mu.Unlock()
		if !worktree {
			gone = append(gone, sb)
		} else if op.Sandbox == nil || len(strs(op.Sandbox.Warnings)) == 0 {
			a.worktreeGone(sb)
		}
		if err := a.historyAfterRemove(ctx, c, str(op.Target), name, o.forget); err != nil {
			kept = true
			_, msg, _ := classify(err)
			a.warnf("cannot remove the conversations of %s from the history: %s", clean(name), oneLine(msg))
		}
	})
	a.worktreeNotes(ctx, c, gone)
	if err == nil && kept {
		return &exitError{code: exitSandpit}
	}
	return err
}

// confirmPending asks before the remove of a sandbox sb in review mode that
// has changes that are not applied, and of a sandbox in clone mode with work
// that is not on the host. It also asks when the sandbox has checkpoints
// that the user made, and when the history can miss conversations, unless the user does not want them (--forget-history). It
// asks only when a remove with no --force can work, so not for a running
// sandbox: the daemon refuses its remove.
func (a *app) confirmPending(ctx context.Context, c *client.Client, sb *api.Sandbox, name string, o removeOptions) error {
	if sb.State == api.SandboxStateRunning {
		return nil
	}
	q := cloneRemoveQuestion(sb)
	if q == "" {
		q = reviewRemoveQuestion(sb)
	}
	made, err := envfile.UserCheckpoints(ctx, c, sb)
	if err != nil {
		return err
	}
	if made > 0 {
		s := fmt.Sprintf("Sandbox %s has %s that you made.", clean(sb.Name), plural(made, "checkpoint"))
		if q == "" {
			q = "Remove it and lose them?"
		}
		q = s + " " + q
	}
	note := ""
	if gap := str(sb.HistoryGap); gap != "" && !o.forget {
		if q == "" {
			q = "Remove it and lose them?"
		}
		q = oneLine(gap) + " " + q
		note = " (to copy the conversations first, start the sandbox and stop it again)"
	}
	if q == "" {
		return nil
	}
	command := "sandpit rm -f "
	if o.worktree {
		command += "--worktree "
	}
	if o.forget {
		command += "--forget-history "
	}
	return a.confirm(q, command+name+note)
}

// reviewRemoveQuestion returns the question before the remove of a stopped
// sandbox in review mode, or "" when the remove loses nothing. An older daemon
// gives no unchecked field. Not only a stop with no count gives unchecked
// changes: a new fork or a restored disk had no stop, so the question does not
// name the reason.
func reviewRemoveQuestion(sb *api.Sandbox) string {
	r := sb.Review
	if r == nil {
		return ""
	}
	name, unknown := clean(sb.Name), isTrue(r.Unchecked)
	switch {
	case unknown && r.Pending > 0:
		return fmt.Sprintf("Sandbox %s had %s that you did not apply at the last check, and it can have more. Remove it and lose them?", name, plural(r.Pending, "change"))
	case unknown:
		return fmt.Sprintf("Sandpit did not count the changes of sandbox %s, so it can have changes that you did not apply. Remove it and lose them?", name)
	case r.Pending > 0:
		return fmt.Sprintf("Sandbox %s has %s that you did not apply. Remove it and lose them?", name, plural(r.Pending, "change"))
	}
	return ""
}

// reviewText returns the Review row of inspect: the number of changes that
// are not applied at the last check, and the times of the last check and
// the last apply.
func reviewText(name string, r *api.ReviewInfo) string {
	if r.CheckedAt == nil {
		return "no check of the changes yet (see them with: sandpit diff " + name + ")"
	}
	s := plural(r.Pending, "change") + " not applied (checked " + clock(*r.CheckedAt)
	if r.AppliedAt != nil {
		s += ", last apply " + clock(*r.AppliedAt)
	}
	if isTrue(r.Unchecked) {
		s += "; there can be more now"
	}
	return s + ")"
}

// clock formats a time for a status row: the time of day for a time of
// today, else the date and the time.
func clock(t time.Time) string {
	l := t.Local()
	y, m, d := l.Date()
	ny, nm, nd := time.Now().Local().Date()
	if y == ny && m == nm && d == nd {
		return l.Format("15:04")
	}
	return l.Format("2006-01-02 15:04")
}

// removeSandbox removes a sandbox with remove, a method of the client, and
// waits for the end.
func (a *app) removeSandbox(ctx context.Context, c *client.Client, name string, force bool, remove func(context.Context, string, bool) (*api.Operation, error)) (*api.Operation, error) {
	op, err := remove(ctx, name, force)
	if err != nil {
		var ae *client.Error
		if !force && errors.As(err, &ae) && ae.Code == client.CodeConflict && ae.Hint == "" {
			ae.Hint = "Stop it first, or run: sandpit rm -f " + name
		}
		return nil, err
	}
	if op, err = a.waitOp(ctx, c, op.Id, "remove "+name); err != nil {
		return nil, err
	}
	if op.Sandbox != nil {
		// A remove that succeeds shows only its warnings, for example a
		// Git remote that stays.
		for _, w := range strs(op.Sandbox.Warnings) {
			a.warnf("%s", oneLine(w))
		}
	}
	return op, nil
}
