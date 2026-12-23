package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"golang.org/x/crypto/ssh/agent"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/sshagent"
)

// The kit capability types ssh-agent@1 and git-identity@1.
//
// Both types need a resource of the host: an SSH agent, and the Git
// identity of the user. The resource is available or not when the kits
// compose (kitHostClaims). When it is not, the type is not claimed: a
// required entry stops the create or the recreate with an error that
// names the type, and an optional entry is skipped, and the selection
// records the skip.
//
// ssh-agent@1. A backing agent is available when the organisation policy
// allows SSH agent forwarding, and when the agent socket passes the checks
// of sshagent.Discover: kit_options.ssh_agent_socket, else the
// ssh_agent.socket setting, else the known sockets. The guest gets the
// socket of SSH agent forwarding (guestproto.SSHAgentSocket) at a boot
// with a runtime grant, or with an install grant when the install hooks
// run. The policy step of each phase (Phase) selects the grant that the
// daemon serves on that socket, and ends the connections of the phase
// before. A connection outside a granted phase gets no answer. The guest
// agent closes the socket at the end of the install hooks when only the
// install phase has a grant (guestproto.KitConfig.SSHAgentInstallOnly).
// SSH_AUTH_SOCK goes to the hooks of a granted phase that declare it, and
// with a runtime grant to the workload and each exec. The runtime of the
// sandbox serves each guest connection with an sshagent.Bounded agent
// (serveKitSSH): over a Filter when the sandbox selects keys (--ssh-key),
// else over the agent of the host. The host keys of the servers of
// authenticate come from kit_options.ssh_known_hosts, else from
// ~/.ssh/known_hosts of the daemon user and /etc/ssh/ssh_known_hosts.
//
// git-identity@1. The identity comes from kit_options.git_identity_config
// (a Git configuration file of the host, or "off"), else from the Git
// configuration of the daemon user. Only user.name and user.email are
// read; an include is not followed. Both must be set. The create keeps
// the pair in the data folder of the sandbox (kitGitIdentityFile), and
// each start, each restart and each recreate use that pair: a change of
// the source has an effect on new sandboxes only. The guest agent writes
// the pair to the global Git configuration of the workload user before
// the hooks (guestproto.KitConfig.GitIdentity). It does not change a file
// of the guest that it cannot change safely, for example a symbolic link.
// A kit sandbox gets no other Git identity from the daemon.
//
// No log line, event or error holds the name, the email address, a socket
// path, a key or the data of a signature.

func init() {
	registerKitHandler(kitSSHAgentHandler{})
	registerKitHandler(kitGitIdentityHandler{})
}

const (
	// kitGitIdentityFile is the file of the pinned Git identity in the
	// data folder of a sandbox. It has the mode 0600.
	kitGitIdentityFile = "kit-git-identity.json"
	// maxGitIdentitySource is the largest Git configuration file that the
	// daemon reads for git-identity@1, in bytes.
	maxGitIdentitySource = 1 << 20
	// maxKitGitIdentityFile is the largest kitGitIdentityFile, in bytes.
	maxKitGitIdentityFile = 16 << 10
	// kitSSHWarnInterval limits the warnings about the known hosts files.
	kitSSHWarnInterval = time.Minute
)

// The texts of the host resources that are not available. They name no
// path and no value.
const (
	kitSSHUnavailable      = "no SSH agent of the daemon host is available"
	kitSSHOrgOff           = "the organisation policy turns SSH agent forwarding off"
	kitGitIdentityOffText  = "the Git identity of the host is turned off (git_identity_config is off)"
	kitGitIdentityNotFound = "the Git identity of the host is not complete: it needs user.name and user.email"
)

// kitHostClaims removes the claim of ssh-agent@1 and of git-identity@1
// from sel when the host resource is not available for the sandbox sb
// with the kit options opts. It returns the reason for each type that it
// removes, by short type.
func (m *manager) kitHostClaims(ctx context.Context, sb *Sandbox, opts *KitOptions, sel *kits.Selector) map[string]string {
	withheld := map[string]string{}
	if sel.Claimed[spec.CapabilitySSHAgent] {
		if reason := m.kitSSHAvailable(opts); reason != "" {
			delete(sel.Claimed, spec.CapabilitySSHAgent)
			withheld[kits.ShortType(spec.CapabilitySSHAgent)] = reason
		}
	}
	if sel.Claimed[spec.CapabilityGitIdentity] {
		if _, reason := m.kitGitIdentity(ctx, sb, opts); reason != "" {
			delete(sel.Claimed, spec.CapabilityGitIdentity)
			withheld[kits.ShortType(spec.CapabilityGitIdentity)] = reason
		}
	}
	m.kitOpenURLClaim(opts, sel, withheld)
	m.kitClipboardClaim(opts, sel, withheld)
	return withheld
}

// kitHostError gives a clear error when the kits need a type that
// kitHostClaims withheld. err is the error of kits.Compose. Another error
// stays as it is.
func kitHostError(err error, withheld map[string]string) error {
	var ke *kits.Error
	if err == nil || len(withheld) == 0 || !errors.As(err, &ke) || ke.Reason != kits.ReasonCapabilityUnsupported || len(ke.Types) == 0 {
		return err
	}
	var parts, hints []string
	named := make(map[string]string, len(ke.Types))
	for _, t := range ke.Types {
		reason, ok := withheld[t]
		if !ok {
			return err
		}
		named[t] = reason
		// The message names the full type, as the kit specification
		// asks. The hint gives the short form that the CLI accepts.
		full, ferr := kits.FullType(t)
		if ferr != nil {
			full = t
		}
		parts = append(parts, full+" ("+reason+")")
		hints = append(hints, "--reject-capability "+t)
	}
	hint := "Turn the capability off: " + strings.Join(hints, " ") + "."
	// Give advice only for the types that the error names.
	switch named[kits.ShortType(spec.CapabilitySSHAgent)] {
	case "":
	case kitSSHOrgOff:
		hint = "Ask your administrator (sandpit policy org show). " + hint
	default:
		hint = "Start an SSH agent on the daemon host, or give its socket with --kit-ssh-agent-socket. " + hint
	}
	switch named[kits.ShortType(spec.CapabilityGitIdentity)] {
	case "", kitGitIdentityOffText:
	default:
		hint = "Set user.name and user.email in the Git configuration of the host, or give a file with --kit-git-identity-config. " + hint
	}
	return &Error{
		Code:    CodeInvalid,
		Reason:  ke.Reason,
		Message: cleanText("the kits need capability types that the host cannot give: "+strings.Join(parts, ", "), maxErrText),
		Hint:    hint,
	}
}

// kitSSHAvailable returns "" when a backing agent is available for
// ssh-agent@1, else the reason.
func (m *manager) kitSSHAvailable(opts *KitOptions) string {
	if !m.orgConstraints().SSHAgentAllowed() {
		return kitSSHOrgOff
	}
	if _, err := sshagent.Discover(m.kitSSHSocket(opts)); err != nil {
		return kitSSHUnavailable
	}
	return ""
}

// kitSSHSocket returns the configured host agent socket for ssh-agent@1:
// kit_options.ssh_agent_socket, else the ssh_agent.socket setting. "" lets
// sshagent.Discover try the known sockets.
func (m *manager) kitSSHSocket(opts *KitOptions) string {
	if opts != nil && opts.SSHAgentSocket != "" {
		return opts.SSHAgentSocket
	}
	return m.settings().SSHAgent.Socket
}

// kitGitPair is the Git identity of git-identity@1.
type kitGitPair struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

// check checks a pair: both values set, valid text with no control
// character, at most guestproto.MaxKitGitText bytes each.
func (p kitGitPair) check() bool {
	g := guestproto.KitConfig{GitIdentity: &guestproto.KitGitIdentity{Name: p.Name, Email: p.Email}}
	return g.Validate() == nil
}

// kitGitIdentity returns the Git identity for the sandbox sb: the pinned
// pair when the sandbox has one, else the pair of the source of opts. It
// returns the reason when no pair is available. "off" in opts turns the
// identity off, also over a pinned pair.
func (m *manager) kitGitIdentity(ctx context.Context, sb *Sandbox, opts *KitOptions) (kitGitPair, string) {
	if opts != nil && opts.GitIdentityConfig == gitIdentityOff {
		return kitGitPair{}, kitGitIdentityOffText
	}
	if sb != nil {
		if p, ok := m.readKitGitPin(sb.ID); ok {
			return p, ""
		}
	}
	return m.kitGitIdentitySource(ctx, opts)
}

// kitGitIdentitySource reads the Git identity of the source of opts: the
// file of kit_options.git_identity_config, else the Git configuration of
// the daemon user. It returns the reason when no pair is available.
func (m *manager) kitGitIdentitySource(ctx context.Context, opts *KitOptions) (kitGitPair, string) {
	src := ""
	if opts != nil {
		src = opts.GitIdentityConfig
	}
	var p kitGitPair
	switch src {
	case gitIdentityOff:
		return kitGitPair{}, kitGitIdentityOffText
	case "":
		if m.gitIdentity == nil {
			return kitGitPair{}, kitGitIdentityNotFound
		}
		p.Name, p.Email = m.gitIdentity(ctx)
	default:
		data, err := readGitIdentitySource(src)
		if err != nil {
			return kitGitPair{}, "the Git configuration file of git_identity_config cannot be read"
		}
		p.Name, p.Email = parseGitIdentity(data)
	}
	if !p.check() {
		return kitGitPair{}, kitGitIdentityNotFound
	}
	return p, ""
}

// readGitIdentitySource reads a Git configuration file of the host: a
// regular file of at most maxGitIdentitySource bytes. The error names no
// path.
func readGitIdentitySource(p string) ([]byte, error) {
	fi, err := os.Stat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, errors.New("cannot open the file")
	}
	defer f.Close()
	if fi2, err := f.Stat(); err != nil || !os.SameFile(fi, fi2) {
		return nil, errors.New("the file changed")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxGitIdentitySource+1))
	if err != nil || len(data) > maxGitIdentitySource {
		return nil, errors.New("cannot read the file, or it is too large")
	}
	return data, nil
}

// parseGitIdentity reads user.name and user.email from the Git
// configuration text data, as Git reads them: the last value wins, and
// a key with no value gives no value. It reads only the [user] sections
// with no subsection, and does not follow an include. It stops at the
// first syntax error.
func parseGitIdentity(data []byte) (name, email string) {
	s := string(data)
	s = strings.TrimPrefix(s, "\xef\xbb\xbf")
	inUser := false
	i := 0
	for i < len(s) {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			i++
		case c == '#' || c == ';':
			if j := strings.IndexByte(s[i:], '\n'); j >= 0 {
				i += j
			} else {
				i = len(s)
			}
		case c == '[':
			sect, sub, end, ok := gitSectionHeader(s, i)
			if !ok {
				return name, email
			}
			inUser = sect == "user" && !sub
			i = end
		case c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
			start := i
			for i < len(s) && gitKeyChar(s[i]) {
				i++
			}
			key := strings.ToLower(s[start:i])
			for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
				i++
			}
			switch {
			case i >= len(s) || s[i] == '\n' || s[i] == '\r' && i+1 < len(s) && s[i+1] == '\n':
				// A key with no value is the boolean true: no text.
				if inUser && key == "name" {
					name = ""
				} else if inUser && key == "email" {
					email = ""
				}
			case s[i] == '=':
				v, end, ok := gitValue(s, i+1)
				if !ok {
					return name, email
				}
				i = end
				if inUser && key == "name" {
					name = v
				} else if inUser && key == "email" {
					email = v
				}
			default:
				return name, email
			}
		default:
			return name, email
		}
	}
	return name, email
}

// gitSectionHeader reads the section line at s[i] ('['): [section] or
// [section "subsection"]. It returns the section name in lower case,
// whether it has a subsection, and the index after ']'.
func gitSectionHeader(s string, i int) (sect string, sub bool, end int, ok bool) {
	i++
	start := i
	for i < len(s) {
		c := s[i]
		switch {
		case c == ']':
			return strings.ToLower(s[start:i]), false, i + 1, true
		case c == ' ' || c == '\t':
			name := strings.ToLower(s[start:i])
			for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
				i++
			}
			if i >= len(s) || s[i] != '"' {
				return "", false, 0, false
			}
			i++
			for i < len(s) && s[i] != '"' {
				switch s[i] {
				case '\n':
					return "", false, 0, false
				case '\\':
					i++
					if i >= len(s) || s[i] == '\n' {
						return "", false, 0, false
					}
				}
				i++
			}
			if i+1 >= len(s) || s[i+1] != ']' {
				return "", false, 0, false
			}
			return name, true, i + 2, true
		case gitKeyChar(c) || c == '.':
			i++
		default:
			return "", false, 0, false
		}
	}
	return "", false, 0, false
}

// gitValue reads the value of an entry from s[i], after '=', as Git does:
// it removes the space at the start and at the end and the quotes, keeps
// the space between words as one space for each space character, reads
// the escapes \", \\, \n, \t and \b, stops at a comment, and joins a line
// that ends with a backslash to the next line. It returns the value and
// the index of the new line that ends it, or len(s).
func gitValue(s string, i int) (string, int, bool) {
	var b strings.Builder
	quote, comment := false, false
	space := 0
	for i < len(s) {
		c := s[i]
		i++
		if c == '\r' && i < len(s) && s[i] == '\n' {
			c = '\n'
			i++
		}
		switch {
		case c == '\n':
			if quote {
				return "", 0, false
			}
			return b.String(), i - 1, true
		case comment:
			continue
		case !quote && (c == ' ' || c == '\t' || c == '\r' || c == '\v' || c == '\f'):
			if b.Len() > 0 {
				space++
			}
			continue
		case !quote && (c == '#' || c == ';'):
			comment = true
			continue
		}
		for ; space > 0; space-- {
			b.WriteByte(' ')
		}
		switch c {
		case '\\':
			if i >= len(s) {
				// Git reads the end of the file as a new line.
				return b.String(), len(s), !quote
			}
			e := s[i]
			i++
			if e == '\r' && i < len(s) && s[i] == '\n' {
				e = '\n'
				i++
			}
			switch e {
			case '\n':
			case 't':
				b.WriteByte('\t')
			case 'b':
				b.WriteByte('\b')
			case 'n':
				b.WriteByte('\n')
			case '\\', '"':
				b.WriteByte(e)
			default:
				return "", 0, false
			}
		case '"':
			quote = !quote
		default:
			b.WriteByte(c)
		}
	}
	if quote {
		return "", 0, false
	}
	return b.String(), len(s), true
}

func gitKeyChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-'
}

// readKitGitPin reads the pinned Git identity of the sandbox with this ID.
func (m *manager) readKitGitPin(id string) (kitGitPair, bool) {
	f, err := os.Open(filepath.Join(m.paths.SandboxDataDir(id), kitGitIdentityFile))
	if err != nil {
		return kitGitPair{}, false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxKitGitIdentityFile+1))
	if err != nil || len(data) > maxKitGitIdentityFile {
		return kitGitPair{}, false
	}
	var p kitGitPair
	if json.Unmarshal(data, &p) != nil || !p.check() {
		return kitGitPair{}, false
	}
	return p, true
}

// writeKitGitPin keeps the Git identity of the sandbox with this ID.
func (m *manager) writeKitGitPin(id string, p kitGitPair) error {
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	dir := m.paths.SandboxDataDir(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, kitGitIdentityFile), data)
}

// pinKitGitIdentity keeps the Git identity of the sandbox of kc, from the
// source of the kit options. A pair that is kept already stays.
func pinKitGitIdentity(ctx context.Context, kc *kitCreate) error {
	m, sb := kc.m, kc.sb
	if _, ok := m.readKitGitPin(sb.ID); ok {
		return nil
	}
	p, reason := m.kitGitIdentitySource(ctx, &kc.opts)
	if reason != "" {
		return &Error{Code: CodeInvalid, Reason: kits.ReasonCapabilityUnsupported,
			Hint:    "Set user.name and user.email in the Git configuration of the host, or turn the capability off: --reject-capability git-identity@1",
			Message: "sandbox " + sb.Name + " cannot get git-identity@1: " + reason}
	}
	if err := m.writeKitGitPin(sb.ID, p); err != nil {
		return newError(CodeInternal, "", "cannot keep the Git identity of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
	}
	return nil
}

// kitGitIdentityHandler is the handler of git-identity@1.
type kitGitIdentityHandler struct{}

func (kitGitIdentityHandler) Types() []string { return []string{spec.CapabilityGitIdentity} }

// Prepare keeps the Git identity of the new sandbox.
func (kitGitIdentityHandler) Prepare(ctx context.Context, kc *kitCreate) error {
	return pinKitGitIdentity(ctx, kc)
}

// Recreate keeps the pinned Git identity when the new composition has
// git-identity@1, and removes it when the composition does not.
func (kitGitIdentityHandler) Recreate(ctx context.Context, kc *kitCreate, _ *kits.KitState) error {
	if !kc.tr.GitIdentity {
		err := os.Remove(filepath.Join(kc.m.paths.SandboxDataDir(kc.sb.ID), kitGitIdentityFile))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return newError(CodeInternal, "", "cannot remove the Git identity of sandbox %s: %s", kc.sb.Name, cleanText(err.Error(), maxErrText))
		}
		return nil
	}
	return pinKitGitIdentity(ctx, kc)
}

// Phase puts the pinned Git identity in the guest config. The first
// policy step of a start runs before buildSpec copies the guest config.
// A sandbox with no pinned pair, for example after a move to another
// host, pins the pair of its source now.
func (kitGitIdentityHandler) Phase(ctx context.Context, kr *kitRun, _ string) error {
	cfg := &kr.tr.Config
	if !kr.tr.GitIdentity {
		cfg.GitIdentity = nil
		return nil
	}
	m, sb := kr.m, kr.sb
	p, ok := m.readKitGitPin(sb.ID)
	if !ok {
		kc := &kitCreate{m: m, e: kr.e, sb: sb, opts: kr.opts}
		if err := pinKitGitIdentity(ctx, kc); err != nil {
			return err
		}
		if p, ok = m.readKitGitPin(sb.ID); !ok {
			return newError(CodeInternal, "", "cannot read the Git identity of sandbox %s", sb.Name)
		}
	}
	cfg.GitIdentity = &guestproto.KitGitIdentity{Name: p.Name, Email: p.Email}
	return nil
}

// GuestReady refuses a guest agent that cannot write the Git identity
// before the hooks.
func (kitGitIdentityHandler) GuestReady(ctx context.Context, kr *kitRun, rt *runtime) error {
	if kr.tr.Config.GitIdentity == nil {
		return nil
	}
	return kitGuestFeature(ctx, rt, kr.sb, guestproto.FeatureKitGitIdentity, "git-identity@1")
}

func (kitGitIdentityHandler) Started(context.Context, *entry) error   { return nil }
func (kitGitIdentityHandler) Stopped(*entry)                          {}
func (kitGitIdentityHandler) Removed(*entry)                          {}
func (kitGitIdentityHandler) Recovered(context.Context, *entry) error { return nil }

// kitGuestFeature refuses a guest agent that does not list feature.
func kitGuestFeature(ctx context.Context, rt *runtime, sb *Sandbox, feature, typ string) error {
	features, err := rt.guestFeatures(ctx)
	if err != nil {
		return newError(CodeUnavailable, "", "cannot reach the guest agent of sandbox %s: %s", sb.Name, cleanText(err.Error(), maxErrText))
	}
	if !slices.Contains(features, feature) {
		return newError(CodeUnavailable, kitRecreateHint(sb.Name),
			"the guest agent of sandbox %s cannot apply %s; update Sandpit, then start the sandbox again", sb.Name, typ)
	}
	return nil
}

// kitSSH is the ssh-agent@1 state of a sandbox that starts or runs. The
// policy step (Phase) and Recovered set it. Stopped and Removed remove it.
type kitSSH struct {
	// grants are the grants of the kits, by phase.
	grants map[string]kits.SSHAgentGrant
	// guest tells that the guest config of this boot has the SSH agent
	// socket.
	guest bool
	// socket and knownHosts are kit_options.ssh_agent_socket and
	// kit_options.ssh_known_hosts.
	socket, knownHosts string

	mu sync.Mutex
	// phase is the phase whose grant the daemon serves now.
	phase string
	// ctx ends with the phase: its end closes the connections of the
	// phase.
	ctx    context.Context
	cancel context.CancelFunc
	// lastWarn is the time of the last warning about the known hosts.
	lastWarn time.Time
}

// kitSSHRuns holds the kitSSH of each sandbox, by sandbox ID. The runtime
// reads it (newSSHRun, serveKitSSH) by the ID of the sandbox.
var kitSSHRuns = struct {
	mu sync.Mutex
	m  map[string]*kitSSH
}{m: map[string]*kitSSH{}}

// kitSSHFor returns the kitSSH of the sandbox with this ID, or nil.
func kitSSHFor(id string) *kitSSH {
	kitSSHRuns.mu.Lock()
	defer kitSSHRuns.mu.Unlock()
	return kitSSHRuns.m[id]
}

// kitSSHGuest tells that the guest of the sandbox with this ID gets the SSH
// agent socket for ssh-agent@1 at this boot.
func kitSSHGuest(id string) bool {
	k := kitSSHFor(id)
	return k != nil && k.guest
}

// endKitSSH removes the kitSSH of the sandbox with this ID, and ends its
// connections.
func endKitSSH(id string) {
	kitSSHRuns.mu.Lock()
	k := kitSSHRuns.m[id]
	delete(kitSSHRuns.m, id)
	kitSSHRuns.mu.Unlock()
	if k != nil {
		k.setPhase("")
	}
}

// setPhase makes the grant of phase the grant that the daemon serves, and
// ends the connections of the phase before. "" serves no grant.
func (k *kitSSH) setPhase(phase string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.cancel != nil {
		k.cancel()
	}
	k.phase = phase
	k.ctx, k.cancel = context.WithCancel(context.Background())
	if phase == "" {
		k.cancel()
	}
}

// current returns the grant of the phase that the daemon serves now, and
// the context of the phase. ok is false when no grant applies now.
func (k *kitSSH) current() (kits.SSHAgentGrant, context.Context, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	g, ok := k.grants[k.phase]
	if !ok || k.ctx == nil || k.ctx.Err() != nil {
		return kits.SSHAgentGrant{}, nil, false
	}
	return g, k.ctx, true
}

// warnKnownHosts tells if a warning about the known hosts files can go to
// the log now, at most once in kitSSHWarnInterval.
func (k *kitSSH) warnKnownHosts() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	now := time.Now()
	if !k.lastWarn.IsZero() && now.Sub(k.lastWarn) < kitSSHWarnInterval {
		return false
	}
	k.lastWarn = now
	return true
}

// kitSSHAgentHandler is the handler of ssh-agent@1.
type kitSSHAgentHandler struct{}

func (kitSSHAgentHandler) Types() []string { return []string{spec.CapabilitySSHAgent} }

// Prepare and Recreate change nothing: kitHostClaims judged the backing
// agent when the kits composed.
func (kitSSHAgentHandler) Prepare(context.Context, *kitCreate) error { return nil }

func (kitSSHAgentHandler) Recreate(context.Context, *kitCreate, *kits.KitState) error { return nil }

// Phase selects the grant of phase. The first policy step of a start also
// records the kitSSH of the sandbox, and puts the socket and the
// variables in the guest config before buildSpec copies it.
func (kitSSHAgentHandler) Phase(_ context.Context, kr *kitRun, phase string) error {
	if len(kr.tr.SSHAgents) == 0 {
		return nil
	}
	if !kr.m.orgConstraints().SSHAgentAllowed() {
		return errOrgLocked("Turn the capability off (sandpit recreate "+kr.sb.Name+" --reject-capability ssh-agent@1), or ask your administrator. Run: sandpit policy org show",
			"the organisation policy turns SSH agent forwarding off, so sandbox %s cannot have the SSH agent of ssh-agent@1", kr.sb.Name)
	}
	k := kitSSHFor(kr.sb.ID)
	if k == nil {
		k = newKitSSH(kr, phase)
		kitSSHRuns.mu.Lock()
		kitSSHRuns.m[kr.sb.ID] = k
		kitSSHRuns.mu.Unlock()
		applyKitSSHConfig(kr, k)
	}
	k.setPhase(phase)
	return nil
}

// newKitSSH returns the kitSSH of a start whose first policy step is of
// phase.
func newKitSSH(kr *kitRun, phase string) *kitSSH {
	k := &kitSSH{grants: map[string]kits.SSHAgentGrant{}, socket: kr.opts.SSHAgentSocket, knownHosts: kr.opts.SSHKnownHosts}
	for _, g := range kr.tr.SSHAgents {
		k.grants[g.Phase] = g
	}
	_, install := k.grants[kits.PhaseInstall]
	_, run := k.grants[kits.PhaseRuntime]
	// The install hooks run at this boot only when the first policy step
	// is of the install phase.
	k.guest = run || install && phase == kits.PhaseInstall
	return k
}

// applyKitSSHConfig puts SSH_AUTH_SOCK in the hooks of the granted phases
// that declare it, and with a runtime grant in the environment of the
// workload. It asks the guest agent to close the socket after the install
// hooks when only the install phase has a grant, and when the sandbox
// does not forward the SSH agent for its own use.
func applyKitSSHConfig(kr *kitRun, k *kitSSH) {
	cfg := &kr.tr.Config
	sock := map[string]string{"SSH_AUTH_SOCK": guestproto.SSHAgentSocket}
	_, install := k.grants[kits.PhaseInstall]
	_, run := k.grants[kits.PhaseRuntime]
	if install {
		kitCredHookEnv(cfg.Install, kr.tr.InstallEnv, sock)
	}
	if run {
		kitCredHookEnv(cfg.Startup, kr.tr.StartupEnv, sock)
		if cfg.RuntimeEnv == nil {
			cfg.RuntimeEnv = map[string]string{}
		}
		maps.Copy(cfg.RuntimeEnv, sock)
	}
	cfg.SSHAgentInstallOnly = install && !run && !sshForwarding(kr.sb) && k.guest
}

// GuestReady refuses a guest agent that cannot serve the SSH agent of the
// kits.
func (kitSSHAgentHandler) GuestReady(ctx context.Context, kr *kitRun, rt *runtime) error {
	if !kitSSHGuest(kr.sb.ID) {
		return nil
	}
	if err := kitGuestFeature(ctx, rt, kr.sb, guestproto.FeatureSSHAgent, "ssh-agent@1"); err != nil {
		return err
	}
	if kr.tr.Config.SSHAgentInstallOnly {
		return kitGuestFeature(ctx, rt, kr.sb, guestproto.FeatureKitSSHAgent, "ssh-agent@1")
	}
	return nil
}

func (kitSSHAgentHandler) Started(context.Context, *entry) error { return nil }

func (kitSSHAgentHandler) Stopped(e *entry) { endKitSSH(kitEntryID(e)) }

func (kitSSHAgentHandler) Removed(e *entry) { endKitSSH(kitEntryID(e)) }

// Recovered serves the runtime grant again when a new daemon loads a
// running sandbox. The runtime of the sandbox starts after the handlers
// (kitRecovered).
func (kitSSHAgentHandler) Recovered(_ context.Context, e *entry) error {
	// kitRecovered sets e.kitRun before it calls the handlers, in the same
	// goroutine.
	kr := e.kitRun
	if kr == nil || len(kr.tr.SSHAgents) == 0 {
		return nil
	}
	k := newKitSSH(kr, kits.PhaseRuntime)
	kitSSHRuns.mu.Lock()
	old := kitSSHRuns.m[kr.sb.ID]
	kitSSHRuns.m[kr.sb.ID] = k
	kitSSHRuns.mu.Unlock()
	if old != nil {
		old.setPhase("")
	}
	k.setPhase(kits.PhaseRuntime)
	return nil
}

// kitEntryID returns the sandbox ID of e.
// It does not read e.kitRun: Stopped can run on the goroutine of the
// runtime, without the manager lock.
func kitEntryID(e *entry) string {
	if e == nil || e.sb == nil {
		return ""
	}
	return e.sb.ID
}

// serveKitSSH serves one guest connection of the SSH agent socket for
// ssh-agent@1. It returns false when the sandbox has no SSH agent of the
// kits, or when no grant applies now and the sandbox forwards the SSH
// agent for its own use: then serveSSH serves the connection. Otherwise
// it serves the connection with the grant of the phase, or closes it when
// no grant applies, and returns true.
func (rt *runtime) serveKitSSH(st net.Conn, proc *sshagent.Process) bool {
	k := kitSSHFor(rt.id)
	if k == nil {
		return false
	}
	m, s := rt.m, rt.ssh
	g, pctx, ok := k.current()
	if !ok {
		if s != nil && s.cfg.Enabled {
			return false
		}
		_ = st.Close()
		m.log.Debug("an SSH agent connection of the guest came outside the phase of the ssh-agent@1 grant; closed it", "sandbox", rt.name)
		return true
	}
	ctx, cancel := context.WithCancel(rt.ctx)
	defer cancel()
	stopPhase := context.AfterFunc(pctx, cancel)
	defer stopPhase()
	defer st.Close()
	stopGuest := context.AfterFunc(ctx, func() { _ = st.SetDeadline(time.Now()) })
	defer stopGuest()

	sock := k.socket
	if sock == "" {
		sock = m.settings().SSHAgent.Socket
	}
	host, err := dialKitSSH(ctx, sock)
	if err != nil {
		if ctx.Err() == nil && s != nil {
			s.warnHost(rt, err)
		}
		return true
	}
	defer host.Close()
	stopHost := context.AfterFunc(ctx, func() { _ = host.Close() })
	defer stopHost()

	name := rt.name
	onSign := func(ev sshagent.SignEvent) {
		if s != nil {
			m.publishSSHSign(s, name, ev)
		}
	}
	var inner agent.ExtendedAgent = agent.NewClient(host)
	reportAll := true
	if s != nil && s.cfg.Enabled {
		// The sandbox selects keys (--ssh-key): the Filter applies the
		// selection and the questions, and reports the signatures that it
		// gets.
		opts := sshagent.Options{Keys: slices.Clone(s.cfg.Keys), Grants: &s.grants, Process: proc, OnSign: onSign}
		if s.cfg.Confirms() {
			opts.Confirmer = m.sshConfirmer(name)
		}
		inner = sshagent.NewFilter(ctx, inner, opts)
		reportAll = false
	}
	bo := sshagent.BoundedOptions{Unrestricted: g.Unrestricted, Sign: g.Sign, OnSign: onSign, ReportAll: reportAll}
	if !g.Unrestricted && len(g.Authenticate) > 0 {
		for _, a := range g.Authenticate {
			if d, ok := sshagent.ParseDestination(a); ok {
				bo.Authenticate = append(bo.Authenticate, d)
			}
		}
		kh, err := sshagent.ReadKnownHosts(k.knownHostsFiles()...)
		if err != nil && k.warnKnownHosts() {
			m.log.Warn("a known hosts file for the ssh-agent@1 grant fails a check; the kits cannot log in to the servers of its keys",
				"sandbox", name, "err", cleanText(err.Error(), maxErrText))
		}
		bo.KnownHosts = kh
	}
	if err := sshagent.Serve(st, sshagent.NewBounded(inner, bo)); err != nil && ctx.Err() == nil {
		// The errors of Serve have no guest data.
		m.log.Debug("an SSH agent connection of the kits ended with an error", "sandbox", name, "err", cleanText(err.Error(), maxErrText))
	}
	return true
}

// knownHostsFiles returns the known hosts files of the host:
// kit_options.ssh_known_hosts, else ~/.ssh/known_hosts of the daemon user
// and /etc/ssh/ssh_known_hosts.
func (k *kitSSH) knownHostsFiles() []string {
	if k.knownHosts != "" {
		return []string{k.knownHosts}
	}
	var out []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		out = append(out, filepath.Join(home, ".ssh", "known_hosts"))
	}
	return append(out, "/etc/ssh/ssh_known_hosts")
}

// dialKitSSH connects to the host agent socket for ssh-agent@1 (see
// kitSSHSocket).
func dialKitSSH(ctx context.Context, configured string) (net.Conn, error) {
	sock, err := sshagent.Discover(configured)
	if err != nil {
		return nil, err
	}
	dctx, cancel := context.WithTimeout(ctx, sshDialTimeout)
	defer cancel()
	return sock.Dial(dctx)
}
