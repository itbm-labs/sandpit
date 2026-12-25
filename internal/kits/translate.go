package kits

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/big"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/gateway/netconf"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/policy"
)

// Limits of a translation. The descriptor limits keep a valid
// composition far below them.
const (
	// MaxKitRules is the largest number of network rules of one kit
	// phase.
	MaxKitRules = 4096
	// MaxKitMounts is the largest number of volumes and host mounts of a
	// composition together.
	MaxKitMounts = 64
	// maxRuleHosts, maxRuleMethods and maxRulePaths are the limits of
	// one policy rule. The policy engine has the same limits.
	maxRuleHosts   = 256
	maxRuleMethods = 16
	maxRulePaths   = 64
	// maxRulePath is the longest path of a policy rule in bytes.
	maxRulePath = 1024
	// maxSizeText is the longest size text (for example "512m") in bytes.
	maxSizeText = 64
	// maxClip is the longest value that an error of Translate quotes.
	maxClip = 64
)

// TranslateOptions configures Translate.
type TranslateOptions struct {
	// Sandbox is the name of the sandbox. It is required, because each
	// kit network rule has the scope of its sandbox.
	Sandbox string
	// SandboxID is the ID of the sandbox (12 lower-case hex digits). It
	// is optional. sbx@1 gives it to the workload as SANDBOX_ID.
	SandboxID string
	// WorkspaceDir is the guest path of the workspace. It is optional.
	// sbx@1 gives it to the workload as WORKSPACE_DIR.
	WorkspaceDir string
	// Env is the environment of the container. A hook gets the value of
	// each variable that it declares from Env. Nil means
	// Composition.Environment, which a restored Composition does not
	// have. The values can be private: no error repeats them.
	Env map[string]string
}

// Translation is a composition in Sandpit terms. The capability handlers
// use it, and do not read the descriptors again. Translate checks each
// value against the rules of Sandpit.
type Translation struct {
	// Network holds the kit network rules. It is nil when no kit selects
	// a network policy. When it is not nil, the default of the sandbox is
	// deny, and a phase without rules allows nothing.
	Network *NetworkPlan
	// Credentials are the credential bindings, one for each service and
	// phase.
	Credentials []CredentialBinding
	// SSHAgents are the SSH agent grants, one for each phase.
	SSHAgents []SSHAgentGrant
	// Volumes are the volume requests.
	Volumes []VolumeRequest
	// HostMounts are the host-mount requests.
	HostMounts []HostMountRequest
	// Ports are the ports of the sandbox to publish on the host.
	Ports []PortRequest
	// HostPorts are the host ports that the sandbox can reach.
	HostPorts []HostPortRequest
	// Resources is the resource request, or nil.
	Resources *ResourceRequest
	// Dockerd is the Docker engine request, or nil.
	Dockerd *DockerdRequest
	// Config is the part of the plan that runs in the guest: the hooks,
	// the files, the launch command and the confinement. The handlers add
	// the context files, the skills, the open-url setting and the
	// credential placeholders. The hook environment and the files can
	// hold argument values. Do not log Config or send it in the API.
	Config guestproto.KitConfig
	// InstallEnv holds, at index i, the names of the variables that the
	// install hook Config.Install[i] declares. Config.Install[i].Env has
	// the values that Translate knows. The credential handler adds the
	// placeholders of the credentials.
	InstallEnv [][]string
	// StartupEnv is InstallEnv for Config.Startup.
	StartupEnv [][]string

	// Sbx tells that a kit selects sbx@1: the image user runs the
	// workload, the hooks and the file writes.
	Sbx bool
	// Privileged tells that the workload runs privileged (privileged@1
	// or dockerd@1).
	Privileged bool
	// GuestPID tells that the workload runs in the PID namespace of the
	// guest (guest-pid@1).
	GuestPID bool
	// Fuse tells that the workload can use FUSE (fuse@1).
	Fuse bool
	// LongRunning, AutoRestart, GitIdentity, OpenURL and KitRegistry tell
	// that a kit selects the capability type of the same name.
	LongRunning bool
	AutoRestart bool
	GitIdentity bool
	OpenURL     bool
	KitRegistry bool

	// Clipboard is the clipboard@1 request, or nil.
	Clipboard *spec.Clipboard
	// DockerAuth are the registries of the docker-auth@1 requests,
	// sorted and without duplicates.
	DockerAuth []string
	// AgentContexts and AgentContextsV2 are the agent-context@1 and
	// agent-context@2 requests.
	AgentContexts   []spec.AgentContext
	AgentContextsV2 []spec.AgentContextV2
	// AgentSkills are the agent-skills@1 requests (skill folders of the
	// host).
	AgentSkills []spec.AgentSkillsCapability
	// SkillBundles are the agent-skill@1 requests (skills in the image).
	SkillBundles []spec.AgentSkillCapability
	// ACPs are the acp@1 requests.
	ACPs []spec.ACPCapability
	// AgentSessions is the agent-sessions@1 or @2 request, or nil.
	// AgentSessionsVersion is 1 or 2, or 0 when there is none.
	AgentSessions        *spec.AgentSessions
	AgentSessionsVersion int
	// AgentInteractiveSessions is the agent-interactive-sessions@1
	// request, or nil.
	AgentInteractiveSessions *spec.AgentInteractiveSessions
	// Other are the selected requests of claimed types that Translate
	// does not know. Their handlers read them.
	Other []spec.Capability
}

// NetworkPlan holds the kit network rules of each phase.
type NetworkPlan struct {
	Install NetworkPhase
	Runtime NetworkPhase
}

// NetworkPhase holds the kit network rules of one phase.
type NetworkPhase struct {
	// Rules are the rules, with the source policy.SourceKit, the phase,
	// the sandbox and the computed "k-" ID. They have no duplicates.
	Rules []policy.Rule
	// HTTPOnly are the hosts (canonical patterns) that only bounded
	// entries allow. The engine refuses traffic that is not HTTP to
	// them (policy.RuleKitHTTPOnly).
	HTTPOnly []string
}

// CredentialBinding is one credential of the kits for one phase.
type CredentialBinding struct {
	// Kit is the reference of the kit that owns the credential.
	Kit string
	// Service is the name of the secret in the secret store of the host.
	Service string
	// Phase is PhaseInstall or PhaseRuntime.
	Phase string
	// Required tells that the sandbox cannot start without the secret.
	// Without the secret, an optional binding is skipped.
	Required bool
	// Name and Description come from the request, cleaned.
	Name        string
	Description string
	// Credential is the config of the request. Its Phase holds only
	// Phase.
	Credential spec.Credential
}

// SSHAgentGrant is the SSH agent access of one phase.
type SSHAgentGrant struct {
	// Phase is PhaseInstall or PhaseRuntime.
	Phase string
	// Unrestricted allows each operation of the agent. Otherwise only
	// Sign and Authenticate are allowed.
	Unrestricted bool
	// Sign are the signature namespaces that the kits can sign for.
	Sign []string
	// Authenticate are the destinations ("host" or "user@host") that the
	// kits can authenticate to.
	Authenticate []string
	// Required tells that the sandbox cannot start without the agent.
	Required bool
}

// VolumeRequest is one volume@1 request.
type VolumeRequest struct {
	// Path is the absolute, clean guest path of the volume.
	Path string
	// Size is the size text of the request, or empty. SizeBytes is the
	// size in bytes (the suffixes are powers of 1024, rounded up). It is
	// 0 when Size is empty.
	Size      string
	SizeBytes int64
	// Tmpfs makes the volume a tmpfs.
	Tmpfs bool
	// Mode is the mode of the root of the volume. HasMode tells that the
	// request gives one.
	Mode    uint32
	HasMode bool
	// Kit is the reference of a kit that asks for the volume.
	Kit string
	// Required tells that the kit cannot run without the volume.
	Required bool
}

// HostMountRequest is one host-mount@1 request.
type HostMountRequest struct {
	// Path is the absolute, clean guest path of the mount.
	Path string
	// Mode is the mode of a new host folder. HasMode tells that the
	// request gives one.
	Mode    uint32
	HasMode bool
	// Kit is the reference of the kit that owns the host folder. The
	// folder is keyed on the identity of this kit.
	Kit string
	// Required tells that the kit cannot run without the mount.
	Required bool
}

// PortRequest is one port@1 request.
type PortRequest struct {
	// Name is the name of the port, cleaned, or empty.
	Name string
	// Container is the port in the sandbox, 1 to 65535.
	Container int
	// Transport is "tcp" or "udp".
	Transport string
	// Family is "ipv4", "ipv6" or "dual".
	Family string
}

// HostPortRequest is one host-port@1 request.
type HostPortRequest struct {
	// Host is the port on the loopback address of the host.
	Host int
	// Container is the port in the sandbox where a program connects.
	Container int
	// Transport is "tcp" or "udp".
	Transport string
	// Family is "ipv4", "ipv6" or "dual".
	Family string
}

// ResourceRequest is the resources@1 request.
type ResourceRequest struct {
	// CPU is the number of CPU cores, or 0.
	CPU float64
	// MemoryBytes is the memory in bytes, or 0.
	MemoryBytes int64
	// GPU is the GPU request, or empty.
	GPU string
}

// DockerdRequest is the dockerd@1 request.
type DockerdRequest struct {
	// AutoStart tells that Sandpit starts the engine before the startup
	// hooks.
	AutoStart bool
}

// Capabilities of the confinement of a kit workload.
var (
	// defaultCaps are the capabilities that Docker gives a container.
	defaultCaps = []string{
		"CAP_AUDIT_WRITE", "CAP_CHOWN", "CAP_DAC_OVERRIDE", "CAP_FOWNER", "CAP_FSETID", "CAP_KILL",
		"CAP_MKNOD", "CAP_NET_BIND_SERVICE", "CAP_NET_RAW", "CAP_SETFCAP", "CAP_SETGID", "CAP_SETPCAP",
		"CAP_SETUID", "CAP_SYS_CHROOT",
	}
	// allCaps are all Linux capabilities.
	allCaps = []string{
		"CAP_CHOWN", "CAP_DAC_OVERRIDE", "CAP_DAC_READ_SEARCH", "CAP_FOWNER", "CAP_FSETID", "CAP_KILL",
		"CAP_SETGID", "CAP_SETUID", "CAP_SETPCAP", "CAP_LINUX_IMMUTABLE", "CAP_NET_BIND_SERVICE",
		"CAP_NET_BROADCAST", "CAP_NET_ADMIN", "CAP_NET_RAW", "CAP_IPC_LOCK", "CAP_IPC_OWNER",
		"CAP_SYS_MODULE", "CAP_SYS_RAWIO", "CAP_SYS_CHROOT", "CAP_SYS_PTRACE", "CAP_SYS_PACCT",
		"CAP_SYS_ADMIN", "CAP_SYS_BOOT", "CAP_SYS_NICE", "CAP_SYS_RESOURCE", "CAP_SYS_TIME",
		"CAP_SYS_TTY_CONFIG", "CAP_MKNOD", "CAP_LEASE", "CAP_AUDIT_WRITE", "CAP_AUDIT_CONTROL",
		"CAP_SETFCAP", "CAP_MAC_OVERRIDE", "CAP_MAC_ADMIN", "CAP_SYSLOG", "CAP_WAKE_ALARM",
		"CAP_BLOCK_SUSPEND", "CAP_AUDIT_READ", "CAP_PERFMON", "CAP_BPF", "CAP_CHECKPOINT_RESTORE",
	}
)

// systemPaths are the guest paths that Sandpit owns. A volume, a host
// mount, a kit file or a skill folder must not be one, be in one or
// cover one. The list is the list of the boot configuration of the guest
// and of the create checks of the daemon.
var systemPaths = []string{
	"/proc", "/sys", "/dev", guestproto.GuestDir, "/run/sandpit", "/run/sandbox",
	guestproto.SSHAgentSocketDir, guestproto.BrowserSocketDir, guestproto.ReviewDir, guestproto.KitDir,
	"/etc/resolv.conf", "/etc/hosts",
}

// baselineEnv are the variables that each hook gets from the guest
// (lifecycle@1). Translate does not add them to KitHook.Env.
var baselineEnv = map[string]bool{"PATH": true, "HOME": true, "HOSTNAME": true, "TERM": true, "PWD": true, "OLDPWD": true, "SHLVL": true, "_": true}

// knownTypes are the capability types that Translate converts.
var knownTypes = map[string]bool{
	spec.CapabilityNetworkPolicy: true, spec.CapabilityNetworkPolicyV2: true, spec.CapabilityCredential: true,
	spec.CapabilitySSHAgent: true, spec.CapabilityVolume: true, spec.CapabilityHostMount: true,
	spec.CapabilityPort: true, spec.CapabilityHostPort: true, spec.CapabilityResources: true,
	spec.CapabilityPrivileged: true, spec.CapabilityDockerd: true, spec.CapabilityLifecycle: true,
	spec.CapabilitySbx: true, spec.CapabilityLongRunning: true, spec.CapabilityAutoRestart: true,
	spec.CapabilityGitIdentity: true, spec.CapabilityOpenURL: true, spec.CapabilityKitRegistry: true,
	spec.CapabilityClipboard: true, spec.CapabilityDockerAuth: true, spec.CapabilityAgentContext: true,
	spec.CapabilityAgentContextV2: true, spec.CapabilityAgentSkills: true, spec.CapabilityAgentSkill: true,
	spec.CapabilityACP: true, spec.CapabilityAgentSessions: true, spec.CapabilityAgentSessionsV2: true,
	spec.CapabilityAgentInteractiveSessions: true, typeGuestPID: true, typeFuse: true,
}

// secretName is the form of a name in the secret store of the host.
var secretName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// headerName is the form of an HTTP header name (an RFC 9110 token).
var headerName = regexp.MustCompile("^[!#$%&'*+.^_`|~0-9A-Za-z-]{1,128}$")

// sizeText is the form of a size of the Kit Specification.
var sizeText = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)\s*([kKmMgGtT]i?[bB]?)?$`)

// Translate converts the selected requests of c into Sandpit values, and
// checks them against the rules of Sandpit. It does not check the claims:
// NewPlan does that. Each error is an *Error with ReasonInvalid or
// ReasonTooLarge, and no error repeats an argument value or a value of
// o.Env.
func Translate(c *Composition, o TranslateOptions) (*Translation, error) {
	if c == nil || c.Descriptor == nil {
		return nil, errorf(ReasonInvalid, "no composition of kits")
	}
	env := o.Env
	if env == nil {
		env = c.Environment
	}
	private := argValues(c.Refs)
	for _, v := range env {
		private = append(private, v)
	}
	t, err := translate(c, o, env, private)
	if err != nil {
		return nil, redactError(err, private)
	}
	return t, nil
}

// translate does the work of Translate. private are the argument values
// and the values of env: each error removes them before it cleans and
// cuts a value, so that no part of a private value stays.
func translate(c *Composition, o TranslateOptions, env map[string]string, private []string) (*Translation, error) {
	if err := checkSandboxName(o.Sandbox); err != nil {
		return nil, err
	}
	if o.SandboxID != "" && !sandboxID.MatchString(o.SandboxID) {
		return nil, errorf(ReasonInvalid, "the sandbox ID is not 12 lower-case hex digits")
	}
	if o.WorkspaceDir != "" && !cleanAbs(o.WorkspaceDir) {
		return nil, errorf(ReasonInvalid, "the workspace folder is not an absolute, clean guest path")
	}
	caps := spec.DeclaredCapabilities(c.Descriptor.Capabilities)
	t := &Translation{
		Sbx:         spec.HasCapability(caps, spec.CapabilitySbx),
		Privileged:  spec.PrivilegedOf(caps),
		GuestPID:    spec.HasCapability(caps, typeGuestPID),
		Fuse:        spec.HasCapability(caps, typeFuse),
		LongRunning: spec.HasCapability(caps, spec.CapabilityLongRunning),
		AutoRestart: spec.HasCapability(caps, spec.CapabilityAutoRestart),
		GitIdentity: spec.HasCapability(caps, spec.CapabilityGitIdentity),
		OpenURL:     spec.HasCapability(caps, spec.CapabilityOpenURL),
		KitRegistry: spec.HasCapability(caps, spec.CapabilityKitRegistry),
	}
	for _, n := range caps {
		if (n.Type == typeGuestPID || n.Type == typeFuse) && len(n.Config) > 0 {
			return nil, errorf(ReasonInvalid, "%s has no config, but a kit gives one", ShortType(n.Type))
		}
		if !knownTypes[n.Type] {
			t.Other = append(t.Other, n)
		}
	}
	net, err := spec.NetworkPolicyV2Of(caps)
	if err != nil {
		return nil, wrapError(ReasonInvalid, err, private)
	}
	if net != nil {
		if t.Network, err = translateNetwork(net, o.Sandbox, private); err != nil {
			return nil, err
		}
	}
	owners, err := unitOwners(c, private)
	if err != nil {
		return nil, err
	}
	if t.Credentials, err = translateCredentials(caps, net, owners, private); err != nil {
		return nil, err
	}
	if t.SSHAgents, err = translateSSHAgents(caps, private); err != nil {
		return nil, err
	}
	if err := translateStorage(t, caps, owners, private); err != nil {
		return nil, err
	}
	if err := translatePorts(t, caps, private); err != nil {
		return nil, err
	}
	if err := translateResources(t, caps, private); err != nil {
		return nil, err
	}
	if err := translateAgent(t, caps, private); err != nil {
		return nil, err
	}
	if err := translateConfig(t, c, o, env, caps, private); err != nil {
		return nil, err
	}
	return t, nil
}

// checkSandboxName checks a sandbox name with the rules of the policy
// engine: 2 to 63 letters, digits, hyphens and periods; each part between
// periods starts and ends with a letter or a digit; not a reserved name.
func checkSandboxName(s string) error {
	bad := errorf(ReasonInvalid, "the sandbox name %q is not valid for a kit network rule", clip(s, nil))
	if len(s) < 2 || len(s) > 63 || s == "default" || s == "global" || s == "system" {
		return bad
	}
	alnum := func(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' }
	for _, part := range strings.Split(s, ".") {
		if part == "" || !alnum(part[0]) || !alnum(part[len(part)-1]) {
			return bad
		}
		for i := 0; i < len(part); i++ {
			if !alnum(part[i]) && part[i] != '-' {
				return bad
			}
		}
	}
	return nil
}

// owners records the kit of each request that has one owner.
type owners struct {
	credential map[string]string // service + "\x00" + phase
	hostMount  map[string]string // clean path
	volume     map[string]string // clean path; the first kit
}

// unitOwners reads the owners of the requests from the selected requests
// of each kit.
func unitOwners(c *Composition, private []string) (owners, error) {
	o := owners{credential: map[string]string{}, hostMount: map[string]string{}, volume: map[string]string{}}
	for _, u := range c.Kits {
		if u == nil || u.Descriptor == nil {
			return o, errorf(ReasonInvalid, "the composition has a kit without a descriptor")
		}
		for _, n := range spec.DeclaredCapabilities(u.Descriptor.Capabilities) {
			switch n.Type {
			case spec.CapabilityCredential:
				var cr spec.Credential
				if err := spec.DecodeCapabilityConfig(n, &cr); err != nil {
					return o, wrapError(ReasonInvalid, err, private)
				}
				for _, ph := range cr.Phase {
					o.credential[cr.Service+"\x00"+ph] = u.Reference
				}
			case spec.CapabilityHostMount:
				var m spec.HostMount
				if err := spec.DecodeCapabilityConfig(n, &m); err != nil {
					return o, wrapError(ReasonInvalid, err, private)
				}
				o.hostMount[path.Clean(m.Path)] = u.Reference
			case spec.CapabilityVolume:
				var v spec.Volume
				if err := spec.DecodeCapabilityConfig(n, &v); err != nil {
					return o, wrapError(ReasonInvalid, err, private)
				}
				if _, ok := o.volume[path.Clean(v.Path)]; !ok {
					o.volume[path.Clean(v.Path)] = u.Reference
				}
			}
		}
	}
	return o, nil
}

// translateNetwork converts a network policy into kit rules for the
// sandbox.
func translateNetwork(p *spec.PhasedNetworkV2, sandbox string, private []string) (*NetworkPlan, error) {
	out := &NetworkPlan{}
	for _, ph := range []struct {
		name  string
		phase policy.KitPhase
		rules *spec.NetworkRulesV2
		into  *NetworkPhase
	}{
		{PhaseInstall, policy.KitPhaseInstall, p.Install, &out.Install},
		{PhaseRuntime, policy.KitPhaseRuntime, p.Runtime, &out.Runtime},
	} {
		if ph.rules == nil {
			continue
		}
		b := ruleBuilder{sandbox: sandbox, phase: ph.phase, name: ph.name, private: private, seen: map[string]bool{}}
		if err := b.add(ph.rules); err != nil {
			return nil, err
		}
		*ph.into = NetworkPhase{Rules: b.rules, HTTPOnly: b.httpOnly}
	}
	return out, nil
}

// ruleBuilder makes the kit rules of one phase.
type ruleBuilder struct {
	sandbox  string
	phase    policy.KitPhase
	name     string
	rules    []policy.Rule
	httpOnly []string
	// private are the values that an error does not repeat.
	private []string
	seen    map[string]bool
}

// add converts the entries of one phase. An unbounded allow entry is a
// network rule. A bounded allow entry is a network rule and an HTTP rule
// for the hosts that no unbounded allow entry covers: an HTTP rule
// narrows its host, so a bound must not narrow a host that the kits allow
// for all traffic. A deny entry is a network rule, or an HTTP rule when it
// is bounded.
func (b *ruleBuilder) add(r *spec.NetworkRulesV2) error {
	unbounded := newHostIndex()
	for _, e := range r.Allow {
		if e.Bounded() {
			continue
		}
		for _, h := range e.Hosts {
			p, err := b.pattern(h, true)
			if err != nil {
				return err
			}
			unbounded.add(p)
		}
	}
	for _, e := range r.Allow {
		var hosts []string
		for _, h := range e.Hosts {
			p, err := b.pattern(h, true)
			if err != nil {
				return err
			}
			if e.Bounded() {
				if p.Wildcard != "" {
					return errorf(ReasonInvalid, "the %s network rules of the kits bound the host pattern %q; a bounded entry names its hosts exactly", b.name, clip(h, b.private))
				}
				if unbounded.covers(p) {
					continue
				}
				b.httpOnly = append(b.httpOnly, p.String())
			}
			hosts = append(hosts, p.String())
		}
		if len(hosts) == 0 {
			continue
		}
		if err := b.emit(policy.Allow, policy.KindNetwork, hosts, nil, nil); err != nil {
			return err
		}
		if e.Bounded() {
			methods, paths, err := b.bounds(e)
			if err != nil {
				return err
			}
			if err := b.emit(policy.Allow, policy.KindHTTP, hosts, methods, paths); err != nil {
				return err
			}
		}
	}
	for _, e := range r.Deny {
		var hosts []string
		for _, h := range e.Hosts {
			p, err := b.pattern(h, false)
			if err != nil {
				return err
			}
			hosts = append(hosts, p.String())
		}
		if !e.Bounded() {
			if err := b.emit(policy.Deny, policy.KindNetwork, hosts, nil, nil); err != nil {
				return err
			}
			continue
		}
		methods, paths, err := b.bounds(e)
		if err != nil {
			return err
		}
		if err := b.emit(policy.Deny, policy.KindHTTP, hosts, methods, paths); err != nil {
			return err
		}
	}
	slices.Sort(b.httpOnly)
	b.httpOnly = slices.Compact(b.httpOnly)
	return nil
}

// pattern parses the host pattern h of a kit. The kit patterns "*" and
// "**" both allow all hosts, which is "**" in Sandpit. An allow pattern
// cannot be an IP address or range, because only such a pattern can open
// a private address, and it cannot name or cover a Sandpit service name
// (sandpit.internal). A kit for Docker can allow host.docker.internal. The
// policy engine never lets a kit rule open a host service, so this pattern
// has no effect.
func (b *ruleBuilder) pattern(h string, allow bool) (policy.Pattern, error) {
	s := h
	if s == "*" || strings.HasPrefix(s, "*:") {
		s = "*" + s
	}
	p, err := policy.ParsePattern(s)
	if err != nil {
		return policy.Pattern{}, errorf(ReasonInvalid, "the %s network rules of the kits have the host pattern %q, which Sandpit cannot use", b.name, clip(h, b.private))
	}
	if !allow {
		return p, nil
	}
	if p.IsIP() {
		return policy.Pattern{}, errorf(ReasonInvalid, "the %s network rules of the kits allow the IP address or range %q; a kit can allow only host names", b.name, clip(h, b.private))
	}
	if h, _, _ := strings.Cut(strings.ToLower(s), ":"); internalHost(p) && !netconf.IsHostAlias(strings.TrimSuffix(h, ".")) {
		return policy.Pattern{}, errorf(ReasonInvalid, "the %s network rules of the kits allow %q, which is a Sandpit service name; a kit cannot allow it", b.name, clip(h, b.private))
	}
	return p, nil
}

// internalHost tells if a host pattern names or covers a name in the
// sandpit.internal zone.
func internalHost(p policy.Pattern) bool {
	const zone = "sandpit.internal"
	base := strings.TrimPrefix(strings.TrimPrefix(p.Host, "**."), "*.")
	if base == zone || strings.HasSuffix(base, "."+zone) {
		return true
	}
	return p.Wildcard != "" && p.Wildcard != "**" && strings.HasSuffix(zone, "."+base)
}

// hostIndex holds the unbounded allow patterns of one phase by host name,
// so that a check compares a host only with the patterns that can match
// it. A kit can have many hosts, and a check of each pair would take too
// long.
type hostIndex struct {
	seen map[string]bool
	// exact holds the patterns without a wildcard, by host name.
	exact map[string][]policy.Pattern
	// wild holds the "*." and "**." patterns, by the name after the
	// wildcard.
	wild map[string][]policy.Pattern
	// all holds the "**" patterns.
	all []policy.Pattern
}

func newHostIndex() *hostIndex {
	return &hostIndex{seen: map[string]bool{}, exact: map[string][]policy.Pattern{}, wild: map[string][]policy.Pattern{}}
}

// add adds a host name pattern. It ignores a pattern that it has.
func (x *hostIndex) add(p policy.Pattern) {
	key := p.String()
	if x.seen[key] {
		return
	}
	x.seen[key] = true
	switch {
	case p.Wildcard == "**":
		x.all = append(x.all, p)
	case p.Wildcard != "":
		_, base, _ := strings.Cut(p.Host, ".")
		x.wild[base] = append(x.wild[base], p)
	default:
		x.exact[p.Host] = append(x.exact[p.Host], p)
	}
}

// covers tells if one of the patterns allows the exact host p on its port
// (or on all ports when p has no port).
func (x *hostIndex) covers(p policy.Pattern) bool {
	match := func(ps []policy.Pattern) bool {
		for _, u := range ps {
			if u.MatchHost(p.Host, p.Port) {
				return true
			}
		}
		return false
	}
	if match(x.exact[p.Host]) || match(x.all) {
		return true
	}
	// A wildcard pattern can match only a host that ends with the name
	// after its wildcard.
	for base := p.Host; ; {
		_, rest, ok := strings.Cut(base, ".")
		if !ok {
			return false
		}
		if match(x.wild[rest]) {
			return true
		}
		base = rest
	}
}

// bounds returns the methods and the paths of a bounded entry as a
// policy rule has them: no methods for every method, no paths for every
// path.
func (b *ruleBuilder) bounds(e spec.NetworkEntry) ([]string, []string, error) {
	var methods []string
	for _, m := range e.Methods {
		switch m {
		case spec.MethodAny:
		case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "CONNECT", "TRACE":
			methods = append(methods, m)
		default:
			return nil, nil, errorf(ReasonInvalid, "the %s network rules of the kits have the HTTP method %q, which Sandpit cannot use", b.name, clip(m, b.private))
		}
	}
	if slices.Contains(e.Methods, spec.MethodAny) {
		methods = nil
	}
	var paths []string
	for _, p := range e.Paths {
		c, err := rulePath(p)
		if err != nil {
			return nil, nil, errorf(ReasonInvalid, "the %s network rules of the kits have the path %q: %v", b.name, clip(p, b.private), err)
		}
		paths = append(paths, c)
	}
	slices.Sort(methods)
	slices.Sort(paths)
	return slices.Compact(methods), slices.Compact(paths), nil
}

// rulePath checks a path pattern with the rules of the policy engine and
// returns its clean form.
func rulePath(p string) (string, error) {
	if !strings.HasPrefix(p, "/") {
		return "", fmt.Errorf("it does not start with /")
	}
	if len(p) > maxRulePath {
		return "", fmt.Errorf("it is longer than %d bytes", maxRulePath)
	}
	for i := 0; i < len(p); i++ {
		if c := p[i]; c <= ' ' || c == 0x7f || c == '?' || c == '#' {
			return "", fmt.Errorf("it has a space, a control character, a query or a fragment")
		}
	}
	clean := p
	if len(clean) > 1 {
		clean = strings.TrimSuffix(clean, "/")
	}
	if clean == "/" {
		return clean, nil
	}
	for _, s := range strings.Split(clean[1:], "/") {
		switch {
		case s == "":
			return "", fmt.Errorf("it has an empty segment")
		case s == "." || s == "..":
			return "", fmt.Errorf("it has a . or .. segment")
		case strings.Contains(s, "**") && s != "**":
			return "", fmt.Errorf(`"**" is not a full segment`)
		}
	}
	return clean, nil
}

// emit adds rules with the hosts, in parts of at most maxRuleHosts hosts
// and maxRulePaths paths. It skips a rule that it added before.
func (b *ruleBuilder) emit(action policy.Action, kind policy.Kind, hosts, methods, paths []string) error {
	hosts = slices.Clone(hosts)
	slices.Sort(hosts)
	hosts = slices.Compact(hosts)
	if len(methods) > maxRuleMethods {
		return errorf(ReasonTooLarge, "a %s network rule of the kits has %d methods; the limit is %d", b.name, len(methods), maxRuleMethods)
	}
	pathParts := [][]string{paths}
	if len(paths) > maxRulePaths {
		pathParts = nil
		for len(paths) > 0 {
			n := min(len(paths), maxRulePaths)
			pathParts = append(pathParts, paths[:n])
			paths = paths[n:]
		}
	}
	for len(hosts) > 0 {
		n := min(len(hosts), maxRuleHosts)
		part := hosts[:n]
		hosts = hosts[n:]
		for _, ps := range pathParts {
			r := policy.Rule{
				Action:   action,
				Kind:     kind,
				Hosts:    slices.Clone(part),
				Methods:  slices.Clone(methods),
				Paths:    slices.Clone(ps),
				Sandbox:  b.sandbox,
				Source:   policy.SourceKit,
				KitPhase: b.phase,
			}
			r.ID = KitRuleID(r)
			if b.seen[r.ID] {
				continue
			}
			b.seen[r.ID] = true
			if len(b.rules) >= MaxKitRules {
				return errorf(ReasonTooLarge, "the %s network rules of the kits make more than %d rules", b.name, MaxKitRules)
			}
			b.rules = append(b.rules, r)
		}
	}
	return nil
}

// KitRuleID returns the ID that the policy engine computes for a kit rule
// r: "k-" and the first 8 hex digits of the SHA-256 of the canonical rule
// text. The hosts of r must be canonical patterns (policy.Pattern.String),
// and its paths clean.
func KitRuleID(r policy.Rule) string {
	hosts := slices.Clone(r.Hosts)
	slices.Sort(hosts)
	hosts = slices.Compact(hosts)
	var methods []string
	if !slices.Contains(r.Methods, "ANY") {
		methods = slices.Clone(r.Methods)
		slices.Sort(methods)
		methods = slices.Compact(methods)
	}
	paths := slices.Clone(r.Paths)
	slices.Sort(paths)
	paths = slices.Compact(paths)
	var b strings.Builder
	b.WriteString(string(r.Action))
	b.WriteByte(' ')
	b.WriteString(string(r.Kind))
	b.WriteString("\nhosts: ")
	b.WriteString(strings.Join(hosts, ","))
	b.WriteString("\nmethods: ")
	b.WriteString(strings.Join(methods, ","))
	b.WriteString("\npaths: ")
	b.WriteString(strings.Join(paths, ","))
	b.WriteString("\nsandbox: ")
	b.WriteString(r.Sandbox)
	b.WriteString("\nsource: kit\nkit_phase: ")
	b.WriteString(r.KitPhase.String())
	sum := sha256.Sum256([]byte(b.String()))
	return "k-" + hex.EncodeToString(sum[:4])
}

// translateCredentials converts the credential requests. An inject domain
// must be in the allow list of the same phase.
func translateCredentials(caps []spec.Capability, net *spec.PhasedNetworkV2, o owners, private []string) ([]CredentialBinding, error) {
	all, err := spec.CredentialsOf(caps)
	if err != nil {
		return nil, wrapError(ReasonInvalid, err, private)
	}
	var out []CredentialBinding
	seen := map[string]bool{}
	for _, cr := range all {
		if !secretName.MatchString(cr.Service) {
			return nil, errorf(ReasonInvalid, "the credential service %q is not a valid secret name", clip(cr.Service, private))
		}
		if err := checkCredential(cr.Credential, private); err != nil {
			return nil, err
		}
		for _, ph := range cr.Phase {
			if ph != PhaseInstall && ph != PhaseRuntime {
				return nil, errorf(ReasonInvalid, "the credential %s has the phase %q", cr.Service, clip(ph, private))
			}
			key := cr.Service + "\x00" + ph
			if seen[key] {
				return nil, errorf(ReasonInvalid, "two kits declare the credential %s for the %s phase; one credential has one owner", cr.Service, ph)
			}
			seen[key] = true
			if cr.APIKey != nil {
				allow := allowedHosts(net, ph)
				for _, inj := range cr.APIKey.Inject {
					domain, _, _ := strings.Cut(strings.ToLower(inj.Domain), ":")
					if !allow[domain] && !allow["*"] && !allow["**"] {
						return nil, errorf(ReasonInvalid, "the credential %s injects into %q, which the %s network rules of the kits do not allow", cr.Service, clip(inj.Domain, private), ph)
					}
				}
			}
			one := cr.Credential
			one.Phase = spec.Phases{ph}
			out = append(out, CredentialBinding{
				Kit:         o.credential[key],
				Service:     cr.Service,
				Phase:       ph,
				Required:    cr.Required,
				Name:        planText(cr.Name, maxPlanName, private),
				Description: planText(cr.Description, maxPlanText, private),
				Credential:  one,
			})
		}
	}
	return out, nil
}

// checkCredential checks the parts of a credential config that Sandpit
// applies: each inject rule sets a header (with a format that has one
// %s) or uses the basic scheme, and a credential file has an absolute,
// clean guest path outside the system paths, or a clean path in the home
// folder ("~/" and a relative path).
func checkCredential(cr spec.Credential, private []string) error {
	if cr.APIKey != nil {
		if cr.APIKey.Name != "" && !validEnvName(cr.APIKey.Name) {
			return errorf(ReasonInvalid, "the credential %s has an environment variable name that is not valid", cr.Service)
		}
		for i, inj := range cr.APIKey.Inject {
			switch {
			case inj.Scheme != "" && inj.Scheme != "basic":
				return errorf(ReasonInvalid, "inject rule %d of the credential %s has the scheme %q; Sandpit supports only basic", i, cr.Service, clip(inj.Scheme, private))
			case inj.Scheme != "" && (inj.Header != "" || inj.Format != ""):
				return errorf(ReasonInvalid, "inject rule %d of the credential %s has a scheme and a header; use one of them", i, cr.Service)
			case inj.Scheme == "" && inj.Username != "":
				return errorf(ReasonInvalid, "inject rule %d of the credential %s has a username without the basic scheme", i, cr.Service)
			case inj.Scheme == "" && inj.Header == "":
				return errorf(ReasonInvalid, "inject rule %d of the credential %s has no header and no scheme", i, cr.Service)
			case inj.Header != "" && !headerName.MatchString(inj.Header):
				return errorf(ReasonInvalid, "inject rule %d of the credential %s has a header name that is not valid", i, cr.Service)
			case inj.Format != "" && !oneValueFormat(inj.Format):
				return errorf(ReasonInvalid, "inject rule %d of the credential %s has a format without exactly one %%s", i, cr.Service)
			}
		}
	}
	if cr.OAuth != nil && cr.OAuth.CredentialFile != nil {
		p := cr.OAuth.CredentialFile.Path
		if rel, ok := strings.CutPrefix(p, "~/"); ok {
			// A path in the home folder of the user of the workload, as
			// the Kit Specification shows it ("~/.config/tool/credentials.json").
			if !cleanAbs("/" + rel) {
				return errorf(ReasonInvalid, "the credential file of the credential %s does not have a clean path in the home folder after ~/", cr.Service)
			}
			return nil
		}
		if !cleanAbs(p) {
			return errorf(ReasonInvalid, "the credential file of the credential %s does not have an absolute, clean guest path or a path in the home folder (~/)", cr.Service)
		}
		if sp := systemPathOf(p, true); sp != "" {
			return errorf(ReasonInvalid, "the credential file of the credential %s covers or is in the Sandpit system path %s", cr.Service, sp)
		}
	}
	return nil
}

// oneValueFormat tells if a format has exactly one %s and no other verb.
// "%%" is a literal percent sign.
func oneValueFormat(f string) bool {
	values := 0
	for i := 0; i < len(f); i++ {
		if f[i] != '%' {
			continue
		}
		if i+1 >= len(f) {
			return false
		}
		switch f[i+1] {
		case '%':
		case 's':
			values++
		default:
			return false
		}
		i++
	}
	return values == 1
}

// allowedHosts returns the hosts (without a port) of the allow entries of
// one phase, bounded or not.
func allowedHosts(net *spec.PhasedNetworkV2, phase string) map[string]bool {
	out := map[string]bool{}
	if net == nil {
		return out
	}
	r := net.Runtime
	if phase == PhaseInstall {
		r = net.Install
	}
	if r == nil {
		return out
	}
	for _, e := range r.Allow {
		for _, h := range e.Hosts {
			name, _, _ := strings.Cut(strings.ToLower(h), ":")
			out[name] = true
		}
	}
	return out
}

// translateSSHAgents converts the SSH agent requests.
func translateSSHAgents(caps []spec.Capability, private []string) ([]SSHAgentGrant, error) {
	all, err := spec.SSHAgentsOf(caps)
	if err != nil {
		return nil, wrapError(ReasonInvalid, err, private)
	}
	var out []SSHAgentGrant
	seen := map[string]bool{}
	for _, a := range all {
		for _, ph := range a.Phase {
			if ph != PhaseInstall && ph != PhaseRuntime {
				return nil, errorf(ReasonInvalid, "an SSH agent request has the phase %q", clip(ph, private))
			}
			if seen[ph] {
				return nil, errorf(ReasonInvalid, "the kits have two SSH agent requests for the %s phase", ph)
			}
			seen[ph] = true
			g := SSHAgentGrant{Phase: ph, Unrestricted: !a.Bounded(), Required: !a.Optional}
			if a.Bounded() {
				g.Sign = slices.Clone(a.Sign)
				g.Authenticate = slices.Clone(a.Authenticate)
			}
			out = append(out, g)
		}
	}
	return out, nil
}

// translateStorage converts the volume and host-mount requests.
func translateStorage(t *Translation, caps []spec.Capability, o owners, private []string) error {
	docker := spec.HasCapability(caps, spec.CapabilityDockerd)
	for _, n := range caps {
		switch n.Type {
		case spec.CapabilityVolume:
			var v spec.Volume
			if err := spec.DecodeCapabilityConfig(n, &v); err != nil {
				return wrapError(ReasonInvalid, err, private)
			}
			p, err := mountPath("volume", v.Path, private)
			if err != nil {
				return err
			}
			if docker && (within(p, spec.DockerStoragePath) || within(spec.DockerStoragePath, p)) {
				return errorf(ReasonInvalid, "the volume %q and the store of the Docker engine (%s) overlap", clip(p, private), spec.DockerStoragePath)
			}
			r := VolumeRequest{Path: p, Size: v.Size, Tmpfs: v.Tmpfs, Kit: o.volume[p], Required: !n.Optional}
			if v.Size != "" {
				if r.SizeBytes, err = parseSize(v.Size); err != nil {
					return errorf(ReasonInvalid, "the size of the volume %q: %v", clip(p, private), err)
				}
			}
			if v.Mode != "" {
				if r.Mode, err = parseMode(v.Mode); err != nil {
					return errorf(ReasonInvalid, "the mode of the volume %q: %v", clip(p, private), err)
				}
				r.HasMode = true
			}
			t.Volumes = append(t.Volumes, r)
		case spec.CapabilityHostMount:
			var m spec.HostMount
			if err := spec.DecodeCapabilityConfig(n, &m); err != nil {
				return wrapError(ReasonInvalid, err, private)
			}
			p, err := mountPath("host mount", m.Path, private)
			if err != nil {
				return err
			}
			if docker && (within(p, spec.DockerStoragePath) || within(spec.DockerStoragePath, p)) {
				return errorf(ReasonInvalid, "the host mount %q and the store of the Docker engine (%s) overlap", clip(p, private), spec.DockerStoragePath)
			}
			r := HostMountRequest{Path: p, Kit: o.hostMount[p], Required: !n.Optional}
			if r.Kit == "" {
				return errorf(ReasonInvalid, "no kit owns the host mount %q", clip(p, private))
			}
			if m.Mode != "" {
				if r.Mode, err = parseMode(m.Mode); err != nil {
					return errorf(ReasonInvalid, "the mode of the host mount %q: %v", clip(p, private), err)
				}
				r.HasMode = true
			}
			t.HostMounts = append(t.HostMounts, r)
		}
	}
	if n := len(t.Volumes) + len(t.HostMounts); n > MaxKitMounts {
		return errorf(ReasonTooLarge, "the kits ask for %d volumes and host mounts; the limit is %d", n, MaxKitMounts)
	}
	seen := map[string]bool{}
	for _, p := range append(volumePaths(t.Volumes), hostMountPaths(t.HostMounts)...) {
		if seen[p] {
			return errorf(ReasonInvalid, "the kits ask for two mounts at %q", clip(p, private))
		}
		seen[p] = true
	}
	return nil
}

func volumePaths(vs []VolumeRequest) []string {
	out := make([]string, len(vs))
	for i, v := range vs {
		out[i] = v.Path
	}
	return out
}

func hostMountPaths(ms []HostMountRequest) []string {
	out := make([]string, len(ms))
	for i, m := range ms {
		out[i] = m.Path
	}
	return out
}

// mountPath returns the clean form of the guest path p of a mount. It
// refuses a relative path, /, and a path that is, is in or covers a
// Sandpit system path.
func mountPath(what, p string, private []string) (string, error) {
	if !strings.HasPrefix(p, "/") || len(p) > 4096 || !plainText(p) {
		return "", errorf(ReasonInvalid, "the %s %q does not have an absolute guest path", what, clip(p, private))
	}
	c := path.Clean(p)
	if c == "/" {
		return "", errorf(ReasonInvalid, "the %s cannot be at /", what)
	}
	if sp := systemPathOf(c, true); sp != "" {
		return "", errorf(ReasonInvalid, "the %s %q covers or is in the Sandpit system path %s", what, clip(c, private), sp)
	}
	return c, nil
}

// systemPathOf returns the system path that the clean path p is or is in,
// or "". With cover, it also returns a system path that is in p.
func systemPathOf(p string, cover bool) string {
	for _, sp := range systemPaths {
		if within(p, sp) || cover && within(sp, p) {
			return sp
		}
	}
	return ""
}

// within tells if the clean path p is base or is in base.
func within(p, base string) bool {
	return p == base || base == "/" || strings.HasPrefix(p, base+"/")
}

// cleanAbs tells if p is an absolute, clean path other than /.
func cleanAbs(p string) bool {
	return strings.HasPrefix(p, "/") && p != "/" && path.Clean(p) == p && len(p) <= 4096 && plainText(p)
}

// parseSize returns the bytes of a size of the Kit Specification: a
// number with an optional suffix k, m, g or t (powers of 1024, with or
// without i and b). It rounds a part of a byte up.
func parseSize(s string) (int64, error) {
	if len(s) > maxSizeText {
		return 0, fmt.Errorf("the size is longer than %d bytes", maxSizeText)
	}
	m := sizeText.FindStringSubmatch(s)
	if m == nil {
		return 0, fmt.Errorf("the size is not a number with an optional suffix such as 512m or 2g")
	}
	v, ok := new(big.Rat).SetString(m[1])
	if !ok {
		return 0, fmt.Errorf("the size is not a number")
	}
	if m[2] != "" {
		power := strings.IndexByte("kmgt", strings.ToLower(m[2])[0]) + 1
		v.Mul(v, new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(1024), big.NewInt(int64(power)), nil)))
	}
	q, r := new(big.Int).QuoRem(v.Num(), v.Denom(), new(big.Int))
	if r.Sign() != 0 {
		q.Add(q, big.NewInt(1))
	}
	if !q.IsInt64() {
		return 0, fmt.Errorf("the size is too large")
	}
	return q.Int64(), nil
}

// parseMode returns the bits of an octal mode such as "0755" or "1777".
func parseMode(s string) (uint32, error) {
	if len(s) < 3 || len(s) > 4 {
		return 0, fmt.Errorf("the mode is not 3 or 4 octal digits")
	}
	v, err := strconv.ParseUint(s, 8, 32)
	if err != nil || v > 0o7777 {
		return 0, fmt.Errorf("the mode is not 3 or 4 octal digits")
	}
	return uint32(v), nil
}

// translatePorts converts the port and host-port requests.
func translatePorts(t *Translation, caps []spec.Capability, private []string) error {
	ports, err := spec.PortsOf(caps)
	if err != nil {
		return wrapError(ReasonInvalid, err, private)
	}
	for _, p := range ports {
		if p.Container < 1 || p.Container > 65535 {
			return errorf(ReasonInvalid, "the kits publish the port %d, which is not 1 to 65535", p.Container)
		}
		t.Ports = append(t.Ports, PortRequest{
			Name:      planText(p.Name, maxPlanName, private),
			Container: p.Container,
			Transport: spec.PortTransport(p),
			Family:    spec.PortFamily(p),
		})
	}
	for _, n := range caps {
		if n.Type != spec.CapabilityHostPort {
			continue
		}
		var hp spec.HostPort
		if err := spec.DecodeCapabilityConfig(n, &hp); err != nil {
			return wrapError(ReasonInvalid, err, private)
		}
		if hp.Host < 1 || hp.Host > 65535 || hp.ContainerPort() < 1 || hp.ContainerPort() > 65535 {
			return errorf(ReasonInvalid, "a host port of the kits is not 1 to 65535")
		}
		t.HostPorts = append(t.HostPorts, HostPortRequest{
			Host:      hp.Host,
			Container: hp.ContainerPort(),
			Transport: hp.EffectiveTransport(),
			Family:    hp.EffectiveFamily(),
		})
	}
	for _, p := range t.Ports {
		if p.Transport != "tcp" && p.Transport != "udp" {
			return errorf(ReasonInvalid, "the port %d has the transport %q; use tcp or udp", p.Container, clip(p.Transport, private))
		}
	}
	for _, p := range t.HostPorts {
		if p.Transport != "tcp" && p.Transport != "udp" {
			return errorf(ReasonInvalid, "the host port %d has the transport %q; use tcp or udp", p.Host, clip(p.Transport, private))
		}
	}
	return nil
}

// translateResources converts the resources@1 and dockerd@1 requests.
func translateResources(t *Translation, caps []spec.Capability, private []string) error {
	r, err := spec.ResourcesOf(caps)
	if err != nil {
		return wrapError(ReasonInvalid, err, private)
	}
	if r != nil {
		if r.CPU < 0 {
			return errorf(ReasonInvalid, "the kits ask for a CPU count less than 0")
		}
		rr := &ResourceRequest{CPU: r.CPU, GPU: cleanText(r.GPU, maxPlanName)}
		if r.Memory != "" {
			if rr.MemoryBytes, err = parseSize(r.Memory); err != nil {
				return errorf(ReasonInvalid, "the memory of the kits: %v", err)
			}
		}
		t.Resources = rr
	}
	d, err := spec.DockerdOf(caps)
	if err != nil {
		return wrapError(ReasonInvalid, err, private)
	}
	if d != nil {
		t.Dockerd = &DockerdRequest{AutoStart: d.AutoStarts()}
	}
	return nil
}

// translateAgent decodes the requests that the agent handlers apply, and
// checks their guest paths.
func translateAgent(t *Translation, caps []spec.Capability, private []string) error {
	var err error
	if t.AgentContexts, err = spec.AgentContextsOf(caps); err != nil {
		return wrapError(ReasonInvalid, err, private)
	}
	if t.AgentContextsV2, err = spec.AgentContextsV2Of(caps); err != nil {
		return wrapError(ReasonInvalid, err, private)
	}
	if t.AgentSkills, err = spec.AgentSkillsOf(caps); err != nil {
		return wrapError(ReasonInvalid, err, private)
	}
	for _, s := range t.AgentSkills {
		if !cleanAbs(s.Path) {
			return errorf(ReasonInvalid, "the skill folder %q is not an absolute, clean guest path", clip(s.Path, private))
		}
		if sp := systemPathOf(s.Path, true); sp != "" {
			return errorf(ReasonInvalid, "the skill folder %q covers or is in the Sandpit system path %s", clip(s.Path, private), sp)
		}
	}
	if t.SkillBundles, err = spec.AgentSkillRequestsOf(caps); err != nil {
		return wrapError(ReasonInvalid, err, private)
	}
	for _, s := range t.SkillBundles {
		if !cleanAbs(s.Path) {
			return errorf(ReasonInvalid, "the skill %q is not an absolute, clean guest path", clip(s.Path, private))
		}
		if sp := systemPathOf(s.Path, false); sp != "" {
			return errorf(ReasonInvalid, "the skill %q is in the Sandpit system path %s", clip(s.Path, private), sp)
		}
	}
	if t.ACPs, err = spec.ACPsOf(caps); err != nil {
		return wrapError(ReasonInvalid, err, private)
	}
	if t.AgentSessions, err = spec.AgentSessionsV2Of(caps); err != nil {
		return wrapError(ReasonInvalid, err, private)
	}
	if t.AgentSessions != nil {
		t.AgentSessionsVersion = 2
	} else {
		if t.AgentSessions, err = spec.AgentSessionsOf(caps); err != nil {
			return wrapError(ReasonInvalid, err, private)
		}
		if t.AgentSessions != nil {
			t.AgentSessionsVersion = 1
		}
	}
	if t.AgentInteractiveSessions, err = spec.AgentInteractiveSessionsOf(caps); err != nil {
		return wrapError(ReasonInvalid, err, private)
	}
	var registries []string
	for _, n := range caps {
		switch n.Type {
		case spec.CapabilityClipboard:
			var cb spec.Clipboard
			if err := spec.DecodeCapabilityConfig(n, &cb); err != nil {
				return wrapError(ReasonInvalid, err, private)
			}
			t.Clipboard = &cb
		case spec.CapabilityDockerAuth:
			var a spec.DockerAuth
			if err := spec.DecodeCapabilityConfig(n, &a); err != nil {
				return wrapError(ReasonInvalid, err, private)
			}
			registries = append(registries, a.Registries...)
		}
	}
	slices.Sort(registries)
	t.DockerAuth = slices.Compact(registries)
	return nil
}

// translateConfig makes the guest part of the plan: the hooks and the
// files of each kit in the order of the dependency graph, the launch
// command and the confinement. It checks the result with
// guestproto.KitConfig.Validate.
func translateConfig(t *Translation, c *Composition, o TranslateOptions, env map[string]string, caps []spec.Capability, private []string) error {
	cfg := &t.Config
	cfg.ImageUser = t.Sbx
	if t.Sbx {
		cfg.Shell = "/bin/bash"
		cfg.RuntimeEnv = map[string]string{"IS_SANDBOX": "1", "SANDBOX_NAME": o.Sandbox}
		if o.SandboxID != "" {
			cfg.RuntimeEnv["SANDBOX_ID"] = o.SandboxID
		}
		if o.WorkspaceDir != "" {
			cfg.RuntimeEnv["WORKSPACE_DIR"] = o.WorkspaceDir
		}
	}
	installUser, startupUser := guestproto.KitUserRoot, guestproto.KitUserAgent
	if t.Sbx {
		installUser, startupUser = guestproto.KitUserImage, guestproto.KitUserImage
	}
	paths := map[string]bool{}
	for _, u := range c.Kits {
		kit := cleanText(u.Reference, 500)
		for _, n := range spec.DeclaredCapabilities(u.Descriptor.Capabilities) {
			if n.Type != spec.CapabilityLifecycle {
				continue
			}
			var l spec.Lifecycle
			if err := spec.DecodeCapabilityConfig(n, &l); err != nil {
				return wrapError(ReasonInvalid, err, private)
			}
			for _, h := range l.Install {
				i := len(cfg.Install)
				user, err := hookUser(h.User, installUser, private)
				if err != nil {
					return errorf(ReasonInvalid, "install hook %d of kit %q: %v", i, kit, err)
				}
				cfg.Install = append(cfg.Install, guestproto.KitHook{
					Kit:  kit,
					Name: hookName("install", i, h.Description, private),
					Argv: slices.Clone(h.Command),
					User: user,
					Env:  hookEnv(h.Env, t.Sbx, o, env),
				})
				t.InstallEnv = append(t.InstallEnv, slices.Clone(h.Env))
			}
			for _, h := range l.Startup {
				i := len(cfg.Startup)
				user, err := hookUser(h.User, startupUser, private)
				if err != nil {
					return errorf(ReasonInvalid, "startup hook %d of kit %q: %v", i, kit, err)
				}
				cfg.Startup = append(cfg.Startup, guestproto.KitHook{
					Kit:        kit,
					Name:       hookName("startup", i, h.Description, private),
					Argv:       slices.Clone(h.Command),
					User:       user,
					Env:        hookEnv(h.Env, t.Sbx, o, env),
					Background: h.Background,
				})
				t.StartupEnv = append(t.StartupEnv, slices.Clone(h.Env))
			}
			for _, f := range l.Files {
				i := len(cfg.Files)
				kf, err := kitFile(f)
				if err != nil {
					// The path can hold a private value: leave it out.
					return errorf(ReasonInvalid, "lifecycle file %d of kit %q: %v", i, kit, err)
				}
				if paths[kf.Path] {
					return errorf(ReasonInvalid, "lifecycle file %d of kit %q has the path of another file", i, kit)
				}
				paths[kf.Path] = true
				cfg.Files = append(cfg.Files, kf)
			}
		}
	}
	merged, err := spec.LifecycleOf(caps)
	if err != nil {
		return wrapError(ReasonInvalid, err, private)
	}
	if merged != nil {
		if len(merged.Install) != len(cfg.Install) || len(merged.Startup) != len(cfg.Startup) || len(merged.Files) != len(cfg.Files) {
			return errorf(ReasonInvalid, "the lifecycle requests of the kits do not agree with the composed descriptor")
		}
		cfg.Interactive = slices.Clone(merged.Interactive)
	} else if len(cfg.Install)+len(cfg.Startup)+len(cfg.Files) > 0 {
		return errorf(ReasonInvalid, "the lifecycle requests of the kits do not agree with the composed descriptor")
	}
	if c.Image != nil {
		ic := c.Image.Config.Config
		cfg.Launch = append(slices.Clone(ic.Entrypoint), ic.Cmd...)
	}
	cfg.Confine = confinement(t)
	if err := cfg.Validate(); err != nil {
		return errorf(ReasonInvalid, "the guest part of the kit plan is not valid: %s", redact(err.Error(), private))
	}
	return nil
}

// hookUser maps the user of a hook to a user of guestproto.KitHook: "0"
// and "root" to root, "1000" and "agent" to the agent user, and "" to def.
// It refuses other users.
func hookUser(u, def string, private []string) (string, error) {
	switch u {
	case "":
		return def, nil
	case "0", "root":
		return guestproto.KitUserRoot, nil
	case "1000", "agent":
		return guestproto.KitUserAgent, nil
	}
	return "", fmt.Errorf("the user %q is not root, 0, agent or 1000, which are the users that Sandpit can run a hook as", clip(u, private))
}

// hookName returns the name of a hook for errors and logs: the phase, the
// index and the description without the private values.
func hookName(phase string, i int, desc string, private []string) string {
	name := fmt.Sprintf("%s hook %d", phase, i)
	if d := cleanText(redact(desc, private), 400); d != "" {
		name += ": " + d
	}
	return name
}

// hookEnv returns the NAME=VALUE items of the variables that a hook
// declares and that have a known value. The guest gives the baseline
// variables. With sbx@1, the sandbox variables come from o.
func hookEnv(names []string, sbx bool, o TranslateOptions, env map[string]string) []string {
	var out []string
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] || baselineEnv[name] || !validEnvName(name) {
			continue
		}
		seen[name] = true
		v, ok := "", false
		if sbx {
			switch name {
			case "IS_SANDBOX":
				v, ok = "1", true
			case "SANDBOX_NAME":
				v, ok = o.Sandbox, true
			case "SANDBOX_ID":
				v, ok = o.SandboxID, o.SandboxID != ""
			case "WORKSPACE_DIR":
				v, ok = o.WorkspaceDir, o.WorkspaceDir != ""
			default:
				v, ok = env[name]
			}
		} else {
			v, ok = env[name]
		}
		if ok && !strings.ContainsRune(v, 0) {
			out = append(out, name+"="+v)
		}
	}
	return out
}

// validEnvName tells if s is a portable environment variable name.
func validEnvName(s string) bool {
	if s == "" || len(s) > 256 || s[0] >= '0' && s[0] <= '9' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

// kitFile converts a lifecycle file. It refuses a relative path, a path
// that is, is in or covers a Sandpit system path, and a mode with the
// setuid, setgid or sticky bit. The error does not quote the path or the
// content.
func kitFile(f spec.File) (guestproto.KitFile, error) {
	if !strings.HasPrefix(f.Path, "/") || len(f.Path) > 4096 || !plainText(f.Path) {
		return guestproto.KitFile{}, fmt.Errorf("the path is not an absolute guest path")
	}
	p := path.Clean(f.Path)
	if p == "/" {
		return guestproto.KitFile{}, fmt.Errorf("the path is /")
	}
	if sp := systemPathOf(p, true); sp != "" {
		return guestproto.KitFile{}, fmt.Errorf("the path covers or is in the Sandpit system path %s", sp)
	}
	if len(f.Content) > MaxFileBytes {
		return guestproto.KitFile{}, fmt.Errorf("the content has %d bytes; the limit is %d", len(f.Content), MaxFileBytes)
	}
	kf := guestproto.KitFile{Path: p, Content: []byte(f.Content), Overwrite: f.Overwrite == nil || *f.Overwrite}
	if f.Mode != "" {
		m, err := parseMode(f.Mode)
		if err != nil {
			return guestproto.KitFile{}, err
		}
		if m&0o7000 != 0 {
			return guestproto.KitFile{}, fmt.Errorf("the mode %04o has the setuid, setgid or sticky bit; Sandpit does not write such a file", m)
		}
		kf.Mode = m
	}
	return kf, nil
}

// confinement returns the confinement of the workload: by default the
// capabilities that Docker gives a container, the default seccomp filter
// and a child PID namespace. Privileged mode gives all capabilities and
// no seccomp filter. guest-pid@1 uses the PID namespace of the guest.
// fuse@1 adds CAP_SYS_ADMIN and /dev/fuse.
func confinement(t *Translation) guestproto.KitConfine {
	c := guestproto.KitConfine{
		Caps:    slices.Clone(defaultCaps),
		Seccomp: guestproto.KitSeccompDefault,
		PIDNS:   guestproto.KitPIDNSChild,
	}
	if t.Privileged {
		c.Caps = slices.Clone(allCaps)
		c.Seccomp = guestproto.KitSeccompOff
	}
	if t.GuestPID {
		c.PIDNS = guestproto.KitPIDNSInitial
	}
	if t.Fuse {
		c.Caps = append(c.Caps, "CAP_SYS_ADMIN")
		c.Devices = []string{"/dev/fuse"}
	}
	slices.Sort(c.Caps)
	c.Caps = slices.Compact(c.Caps)
	return c
}

// clip makes a value from a kit short and clean for an error. It removes
// the private values first, because a value that the cut or the clean
// changes does not match a private value any more.
func clip(s string, private []string) string {
	return cleanText(redact(s, private), maxClip)
}
