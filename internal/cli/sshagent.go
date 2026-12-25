package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/shellquote"
	"github.com/itbm-labs/sandpit/internal/sshagent"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// SSH agent forwarding in the CLI: the flags of run and create, the
// SSH agent row of inspect, and the SSH agent check of doctor.
//
// Forwarding is off by default. "--ssh-agent" turns it on, and it needs at
// least one "--ssh-key". Each signature needs an approval, unless
// "--ssh-confirm=false" is given. The daemon checks the keys again, and
// the settings are fixed at create.

// sshProbeTimeout limits the probe of the SSH agent when doctor cannot ask
// the daemon. It is the probe timeout of the daemon.
const sshProbeTimeout = 2 * time.Second

// sshKeyHelp tells the forms of a key for --ssh-key.
const sshKeyHelp = "a SHA256 fingerprint (SHA256:...), the path of a public key file, or the exact comment of a key"

// sshAgentRequest returns the ssh_agent part of a create request from the
// flags of run and create. It returns nil when the flags do not name SSH
// agent forwarding, so that a create with an existing sandbox keeps its
// settings. An explicit --ssh-agent=false gives enabled=false, so that the
// daemon refuses an existing sandbox with forwarding.
func (a *app) sshAgentRequest(cmd *cobra.Command, f *createFlags) (*api.SSHAgentConfig, error) {
	fl := cmd.Flags()
	if !f.sshAgent {
		switch {
		case len(f.sshKeys) > 0:
			return nil, usagef(cmd, "--ssh-key needs --ssh-agent")
		case flagChanged(fl, "ssh-confirm"):
			return nil, usagef(cmd, "--ssh-confirm needs --ssh-agent")
		case flagChanged(fl, "ssh-agent"):
			return &api.SSHAgentConfig{Enabled: ptr(false)}, nil
		}
		return nil, nil
	}
	if len(f.sshKeys) == 0 {
		return nil, usagef(cmd, "--ssh-agent needs at least one --ssh-key: %s. Run sandpit doctor to see the keys of the SSH agent", sshKeyHelp)
	}
	keys := make([]string, 0, len(f.sshKeys))
	for _, k := range f.sshKeys {
		if strings.TrimSpace(k) == "" {
			return nil, usagef(cmd, "--ssh-key is empty: give %s", sshKeyHelp)
		}
		sel, err := a.sshKeySelector(k)
		if err != nil {
			return nil, err
		}
		keys = append(keys, sel)
	}
	confirm := f.sshConfirm
	return &api.SSHAgentConfig{Enabled: ptr(true), Keys: &keys, Confirm: &confirm}, nil
}

// sshKeySelector returns the form of a --ssh-key value for the daemon. A
// path that starts with "~/", "./" or "../" becomes an absolute path, so
// that the daemon reads the file that the user means. All other values go
// to the daemon with no change: an absolute path, a fingerprint or a
// comment. For a path, it warns when the public key file does not exist:
// the daemon then matches the path only with the comments of the keys.
func (a *app) sshKeySelector(k string) (string, error) {
	isPath := strings.HasPrefix(k, "/")
	if strings.HasPrefix(k, "~/") || strings.HasPrefix(k, "./") || strings.HasPrefix(k, "../") {
		p, err := a.absPath(k)
		if err != nil {
			return "", err
		}
		k, isPath = p, true
	}
	// On a remote host, the file is on the server, and the CLI cannot see
	// it (see checkRemoteCreatePaths).
	if isPath && !a.remote() {
		// The daemon reads PATH.pub for a path that does not end in
		// ".pub", so the path of a private key also works.
		pub := k
		if !strings.HasSuffix(pub, ".pub") {
			pub += ".pub"
		}
		if _, err := os.Stat(pub); errors.Is(err, fs.ErrNotExist) {
			a.warnf("the public key file %s does not exist, so --ssh-key %s selects only a key with this path as its comment", oneLine(pub), oneLine(k))
		}
	}
	return k, nil
}

// sshAgentText describes the SSH agent forwarding of a sandbox for
// inspect, for example "on: SHA256:..., me@laptop (approval for each
// signature)".
func sshAgentText(c *api.SSHAgentConfig) string {
	if c == nil || c.Enabled == nil || !*c.Enabled {
		return "off"
	}
	mode := "approval for each signature"
	if c.Confirm != nil && !*c.Confirm {
		mode = "no approval"
	}
	return "on: " + oneLine(strings.Join(strs(c.Keys), ", ")) + " (" + mode + ")"
}

// sshKeyInfo is a public key of the SSH agent in the doctor output.
type sshKeyInfo struct {
	Fingerprint string `json:"fingerprint"`
	Type        string `json:"type,omitempty"`
	Comment     string `json:"comment,omitempty"`
}

// text returns the key for a doctor line: the fingerprint, the comment and
// the type, for example "SHA256:... me@laptop (ssh-ed25519)".
func (k sshKeyInfo) text() string {
	parts := []string{k.Fingerprint}
	if k.Comment != "" {
		parts = append(parts, k.Comment)
	}
	if k.Type != "" {
		parts = append(parts, "("+k.Type+")")
	}
	return oneLine(strings.Join(parts, " "))
}

// sshSourceText names the source of an agent socket for a person.
func sshSourceText(source string) string {
	switch source {
	case sshagent.SourceSettings:
		return "ssh_agent.socket in settings.yaml"
	case sshagent.SourceSystemd:
		return "the ssh-agent service of systemd"
	case sshagent.SourceGCR, sshagent.SourceGnomeKeyring:
		return "GNOME Keyring"
	case sshagent.SourceGPGAgent:
		return "the GnuPG agent"
	case sshagent.Source1Password:
		return "1Password"
	case sshagent.SourceBitwarden:
		return "Bitwarden"
	case sshagent.SourceLaunchd:
		return "SSH_AUTH_SOCK of launchd"
	case "":
		return "an unknown source"
	}
	return oneLine(source)
}

// probeSSH probes the SSH agent of the host with sshagent.Probe, or with
// the probe of a test.
func (a *app) probeSSH(ctx context.Context, configured string) sshagent.Info {
	if a.probes.sshProbe != nil {
		return a.probes.sshProbe(ctx, configured)
	}
	return sshagent.Probe(ctx, configured)
}

// discoverSSH finds the socket of the SSH agent of the host with
// sshagent.Discover, or with the discovery of a test.
func (a *app) discoverSSH(configured string) (sshagent.Socket, error) {
	if a.probes.sshDiscover != nil {
		return a.probes.sshDiscover(configured)
	}
	return sshagent.Discover(configured)
}

// setSSHSocket is the command that selects the socket of the SSH agent. An
// empty path gives a command with an example path.
func setSSHSocket(path string) string {
	if path == "" {
		path = "/PATH/TO/SOCKET"
	}
	return "sandpit settings set ssh_agent.socket " + shellquote.Word(oneLine(path))
}

// settingsSSHSocket returns ssh_agent.socket from settings.yaml, or "".
func (a *app) settingsSSHSocket() string {
	p, err := a.d.Paths()
	if err != nil {
		return ""
	}
	s, err := config.Load(p.SettingsFile())
	if err != nil {
		return ""
	}
	return s.SSHAgent.Socket
}

// sameSocket tells if the socket paths x and y are the same socket: the
// same clean path, or the same path after the links.
func (a *app) sameSocket(x, y string) bool {
	if x == "" || y == "" {
		return false
	}
	x, y = filepath.Clean(x), filepath.Clean(y)
	if x == y {
		return true
	}
	if a.probes.evalSymlinks == nil {
		return false
	}
	rx, err1 := a.probes.evalSymlinks(x)
	ry, err2 := a.probes.evalSymlinks(y)
	return err1 == nil && err2 == nil && rx == ry
}

// sshCreateWarnings warns before the create of a sandbox with SSH agent
// forwarding, when the daemon has no agent to forward, and when the agent has
// no key for an --ssh-key. The sandbox still works, and a later agent or key
// works too, so nothing is an error here. A daemon that does not tell about
// its agent gives no warning.
func (a *app) sshCreateWarnings(ctx context.Context, c *client.Client, cfg *api.SSHAgentConfig) {
	if cfg == nil || cfg.Enabled == nil || !*cfg.Enabled {
		return
	}
	info, err := c.SystemInfo(ctx)
	if err != nil || info.SshAgent == nil {
		return
	}
	ag := sshInfoFromAPI(info.SshAgent)
	if !ag.Available {
		if c.Remote() {
			a.warnf("the server has no SSH agent that the daemon can use, so SSH does not work with your keys in the sandbox: %s", oneLine(ag.Error))
			return
		}
		ck := a.checkSSHAgent(ctx, info.SshAgent)
		a.warnf("the daemon has no SSH agent to forward, so SSH does not work with your keys in the sandbox: %s. %s Then restart the sandbox.", ck.Message, ck.Hint)
		return
	}
	for _, sel := range strs(cfg.Keys) {
		if sshagent.Selects(sel, ag.Keys) {
			continue
		}
		if c.Remote() && strings.HasPrefix(sel, "/") {
			// The CLI cannot read a key file of the server.
			continue
		}
		have := "The agent has no keys. Add a key with ssh-add."
		if len(ag.Keys) > 0 {
			have = "To see the keys of the agent, run: sandpit doctor. To add a key, use ssh-add."
		}
		a.warnf("the SSH agent of the host has no key for --ssh-key %s, so the sandbox cannot use it. %s", oneLine(sel), have)
	}
}

// sshInfoFromAPI converts the SSH agent of the system information to the
// form of sshagent.Probe.
func sshInfoFromAPI(in *api.SSHAgentInfo) sshagent.Info {
	out := sshagent.Info{Available: in.Available, Socket: str(in.Socket), Source: str(in.Source), Error: str(in.Error)}
	if in.Keys != nil {
		for _, k := range *in.Keys {
			out.Keys = append(out.Keys, sshagent.Key{Fingerprint: str(k.Fingerprint), Type: str(k.Type), Comment: str(k.Comment)})
		}
	}
	return out
}

// checkSSHAgent reports the SSH agent of the host that the daemon forwards
// to sandboxes: the socket, its source and the public keys. daemon is the
// view of the daemon from GET /v1/system/info. When it is nil, doctor
// probes the agent itself, with the rules of the daemon and the
// ssh_agent.socket setting.
//
// The daemon never reads SSH_AUTH_SOCK. Doctor reads SSH_AUTH_SOCK of the
// CLI only to tell the user when the shell uses another agent. No agent is
// not a failure, because forwarding is off by default.
func (a *app) checkSSHAgent(ctx context.Context, daemon *api.SSHAgentInfo) check {
	c := check{Name: "ssh agent"}
	configured := a.settingsSSHSocket()
	var info sshagent.Info
	if daemon != nil {
		info = sshInfoFromAPI(daemon)
	} else {
		pctx, cancel := context.WithTimeout(ctx, sshProbeTimeout)
		info = a.probeSSH(pctx, configured)
		cancel()
	}
	shell := a.d.Getenv("SSH_AUTH_SOCK")
	useShell := ""
	if shell != "" {
		useShell = " To forward the agent of this shell, run: " + setSSHSocket(shell)
	}
	switch {
	case info.Available:
		c.Status = checkOK
		c.Message = oneLine(info.Socket) + " from " + sshSourceText(info.Source)
		if a.sameSocket(shell, info.Socket) {
			c.Message += " (the same as SSH_AUTH_SOCK)"
		}
		c.Message += fmt.Sprintf(", %d %s", len(info.Keys), map[bool]string{true: "key", false: "keys"}[len(info.Keys) == 1])
		for _, k := range info.Keys {
			c.Keys = append(c.Keys, sshKeyInfo{Fingerprint: oneLine(k.Fingerprint), Type: oneLine(k.Type), Comment: oneLine(k.Comment)})
		}
		switch {
		case len(info.Keys) == 0:
			c.Status, c.Hint = checkWarn, "The SSH agent has no keys. Add a key with ssh-add."
		case shell != "" && configured == "" && !a.sameSocket(shell, info.Socket):
			c.Status = checkWarn
			c.Hint = "This shell uses another SSH agent (SSH_AUTH_SOCK), and the daemon does not read SSH_AUTH_SOCK." + useShell
		}
	case info.Socket != "":
		// The socket passed the checks, but the agent does not answer.
		c.Status, c.Message = checkWarn, oneLine(info.Error)
		c.Hint = "Make sure that the SSH agent runs, or select the socket of another agent: " + setSSHSocket("")
	case configured != "":
		c.Status, c.Message = checkWarn, oneLine(info.Error)
		c.Hint = "Correct the setting ssh_agent.socket. Or remove it to use the known sockets of SSH agents: sandpit settings unset ssh_agent.socket."
		if shell != "" && !a.sameSocket(shell, configured) {
			c.Hint += useShell
		}
	default:
		c = a.sshNotFound(c, info, shell, useShell)
	}
	return c
}

// sshNotFound is the doctor check when the discovery found no socket. It
// runs the discovery again in the CLI to tell a missing socket from a
// socket that fails a check.
func (a *app) sshNotFound(c check, info sshagent.Info, shell, useShell string) check {
	sock, err := a.discoverSSH("")
	if err == nil {
		// The daemon has another view of the host, for example another
		// XDG_RUNTIME_DIR.
		c.Status = checkWarn
		c.Message = "the daemon finds no usable SSH agent (" + oneLine(info.Error) + "), but doctor finds " + oneLine(sock.Path) + " from " + sshSourceText(sock.Source)
		c.Hint = "The daemon and this shell see different folders. Run: " + setSSHSocket(sock.Path)
		return c
	}
	var failed []string
	var de *sshagent.DiscoverError
	if errors.As(err, &de) {
		for _, t := range de.Tried {
			if t.Err != nil && !errors.Is(t.Err, fs.ErrNotExist) {
				failed = append(failed, t.Err.Error())
			}
		}
	}
	if len(failed) > 0 {
		c.Status = checkWarn
		c.Message = oneLine("found no usable SSH agent socket: " + strings.Join(failed, "; "))
		c.Hint = "Correct the socket, or select the socket of another agent: " + setSSHSocket("") + "." + useShell
		return c
	}
	c.Status = checkInfo
	c.Message = "found no SSH agent socket, so SSH agent forwarding is not available"
	if shell != "" {
		c.Hint = "The daemon does not read SSH_AUTH_SOCK." + useShell
	} else {
		c.Hint = "Start an SSH agent, or give the socket of your agent: " + setSSHSocket("")
	}
	return c
}
