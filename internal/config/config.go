// Package config reads settings.yaml, the user settings of the daemon.
//
// Example:
//
//	backend: auto            # auto | gvisor | libkrun | vz | microvm | openvmm
//	resources:
//	  cpus: 2
//	  memory: 4GiB
//	  disk: 64GiB
//	approvals:
//	  enabled: false
//	  timeout: 30s
//	docker: true
//	agent_context: true
//	host_time_zone: true     # TZ in the sandboxes
//	agent_setup:             # answer the first questions of an agent
//	  "*": true
//	  codex: false
//	agent_config: off        # share | off: your skills and instructions
//	personal:                # your setup for all new sandboxes
//	  dotfiles: ~/dotfiles   # a folder, or the URL of a Git repository
//	  install: ./install.sh
//	  packages: [fzf, tmux]
//	  shell: zsh
//	  git:
//	    name: Mia Example
//	    email: mia@example.com
//	    sign: false          # with the SSH agent
//	  env:
//	    EDITOR: vim
//	clipboard:
//	  copy: ask              # ask | on | off: text from the sandbox
//	  paste_images: true     # Ctrl-V in an agent session
//	runsc:
//	  path: /usr/bin/runsc
//	  platform: systrap
//	microvm:
//	  libkrun_path: ""        # development builds only
//	  kernel_path: ""         # libkrunfw.so.5 on Linux, kernel Image on macOS
//	  openvmm_path: ""        # openvmm.exe on Windows
//	  windows_appcontainer: false
//	agent_models:             # model servers for new sandboxes
//	  claude:
//	    provider: ollama      # "none": the model service of the agent
//	    name: coder:30b       # empty: the only model of the server
//	    base_url: ""          # empty: the usual address of the provider
//	    context_window: 65536 # 0: the value that the server tells
//	agent_ask:                # the permission prompts of the agent
//	  claude: true
//	  "*": false              # each other agent
//	hooks:
//	  start: ["/home/me/bin/notify-start"]
//	decision_hooks:
//	  - exec: /home/me/bin/opa-check
//	network:
//	  upstream_ca_file: /etc/ssl/corp-ca.pem
//	  upstream_proxy: http://proxy.example.com:3128   # http:// or https://
//	  upstream_proxy_resolves: false   # true: only the proxy resolves external names
//	ssh_agent:
//	  socket: ""              # empty: the first socket of a fixed list
//	file_events:
//	  enabled: true
//	  max_watches: 65536
//	agents:
//	  claude:
//	    version: latest       # pinned | latest | a version number
//	  codex: ghcr.io/example/codex:1   # a template of your own
//	ports:
//	  auto_publish: "off"     # off | ask | on
//	clone:
//	  auto_fetch: true        # get the commits of clone mode sandboxes
//	  origin: true            # give clones the remote origin of the host
//	templates:
//	  base_image: docker      # or slim, full, or your own image
//	  build_cache_size: 20GiB # 0 or at least 1GiB; 0 keeps no builder
//	oauth:
//	  browser_shim: true
//	  open_command: []        # empty: $BROWSER, xdg-open, open or rundll32
//	mirror:
//	  enabled: true
//	  max_size: 20GiB         # 0 or at least 1GiB; 0 turns the cache off
//	  host_credentials: true
//	history:                  # the conversations of the agents
//	  keep: true
//	  max_size: 1GiB          # 0 or at least 16MiB; 0: no limit
//	  max_age: 720h           # 0: no limit
//	usage:                    # the tokens and the cost of the agents
//	  prices:                 # US dollars for one million tokens
//	    example-large: {input: 4, output: 20, cache_read: 0.4}
//	  budget:                 # for each sandbox
//	    tokens: 20M
//	    cost_usd: 10
//	    period: day           # day | month | total
//	    action: block         # alert | block
//	remote:
//	  ssh: true               # the remote socket for clients over SSH
//	  tls:
//	    listen: ""            # for example 0.0.0.0:7443; empty: no listener
//	    names: []             # empty: the host name
//	mcp:
//	  gateway: true
//	  call_timeout: 60s       # 1s to 10m
//	  max_result: 4MiB        # 1KiB to 32MiB
//	  helper:
//	    resources:
//	      cpus: 1
//	      memory: 512MiB
//	    idle_timeout: 10m     # 0: stop only with the sandbox
//	event_sinks:
//	  - name: local
//	    type: jsonl           # jsonl | syslog | otlp | http
//	    path: /home/me/.local/state/sandpit/events.jsonl
//	signatures:               # kits and templates that need a signature
//	  - images: ["ghcr.io/acme/**"]
//	    keys: ["ssh-ed25519 AAAA..."] # SSH or PEM public keys
//	credentials:
//	  rate_limits:            # N/s, N/m or N/h for each sandbox
//	    anthropic: 600/m
//	    "*": 100/m            # each other binding
//	credential_helpers:
//	  dirs: []                # empty: the helpers folder of the config folder
//	  timeout: 10s
//	  cache_ttl: 5m           # 0: no cache
//	  pass_env: [VAULT_ADDR]
//	drivers:
//	  plugins:
//	    - name: example
//	      path: /usr/local/lib/sandpit/plugins/sandpit-driver-example
//	      sha256: 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
//	updates:
//	  check: false            # look for a new version one time each day
//	detach_keys: ctrl-p,ctrl-q  # empty: off
//
// The parts of the daemon read the settings at different times. The doc
// comment of Live tells when a change of each new key applies.
package config

import (
	"cmp"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/detachkeys"
	"github.com/itbm-labs/sandpit/internal/registrymap"
	"github.com/itbm-labs/sandpit/internal/signing"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// The values of Settings.AgentConfig.
const (
	AgentConfigShare = "share"
	AgentConfigOff   = "off"
)

// Settings are the daemon settings.
type Settings struct {
	// Backend is the default backend: "auto", "gvisor", "libkrun", "vz",
	// "microvm" or "openvmm". "microvm" is the microVM backend of the
	// host: libkrun on Linux, vz on macOS. "openvmm" is the OpenVMM
	// backend for Windows. Validate accepts each of these names. The
	// daemon decides if it can make a sandbox with the backend.
	Backend string `yaml:"backend" json:"backend"`
	// Resources are the default limits of a new sandbox.
	Resources Resources `yaml:"resources" json:"resources"`
	// Approvals control the approval prompts for connections that no rule
	// matches.
	Approvals Approvals `yaml:"approvals" json:"approvals"`
	// Docker turns on the Docker Engine in the guest. On the gVisor backend
	// this mode is limited.
	Docker *bool `yaml:"docker,omitempty" json:"docker,omitempty"`
	// AgentContext puts a short text about the sandbox in the instruction
	// file of the agent, in the home folder of the guest. Nil means on.
	// Use AgentContextEnabled to read it.
	AgentContext *bool `yaml:"agent_context,omitempty" json:"agent_context,omitempty"`
	// DockerContainerCA gives the CA certificate of Sandpit to each
	// container and to each RUN step of a build that the Docker Engine of
	// a sandbox runs. Nil means on. Use DockerContainerCAEnabled to read
	// it.
	DockerContainerCA *bool `yaml:"docker_container_ca,omitempty" json:"docker_container_ca,omitempty"`
	// HostTimeZone gives the name of the time zone of the host to each
	// sandbox that starts, as TZ. Nil means on. Use HostTimeZoneEnabled to
	// read it.
	HostTimeZone *bool `yaml:"host_time_zone,omitempty" json:"host_time_zone,omitempty"`
	// Runsc configures the gVisor backend.
	Runsc Runsc `yaml:"runsc" json:"runsc"`
	// Hooks are host commands that run on sandbox lifecycle events. Only the
	// user can add them, never a template or a kit.
	Hooks Hooks `yaml:"hooks" json:"hooks"`
	// AgentHooks makes the guest agent write a hook file for each agent
	// program that Sandpit knows. The hooks tell the daemon if the agent
	// works, waits or finished. Nil means on. Use AgentHooksEnabled to read
	// it.
	AgentHooks *bool `yaml:"agent_hooks,omitempty" json:"agent_hooks,omitempty"`
	// Notifications configures the notifications about the agents.
	Notifications Notifications `yaml:"notifications,omitempty" json:"notifications"`
	// DecisionHooks run when no policy rule matches, before the proxy asks
	// the user.
	DecisionHooks []DecisionHook `yaml:"decision_hooks" json:"decision_hooks"`
	// Network holds settings of the egress proxy.
	Network Network `yaml:"network" json:"network"`
	// Agents has the settings of the agents, with the agent name as the
	// key: another template, or another version of the agent.
	Agents map[string]Agent `yaml:"agents,omitempty" json:"agents,omitempty"`
	// AgentModels maps an agent name, or AnyAgent, to the model server of
	// the new sandboxes of the agent. Use ModelFor to read it.
	AgentModels map[string]AgentModel `yaml:"agent_models,omitempty" json:"agent_models,omitempty"`
	// AgentAsk maps an agent name, or AnyAgent, to true when the agent
	// asks for its own permissions in its new sandboxes. Use AskFor to read
	// it.
	AgentAsk map[string]bool `yaml:"agent_ask,omitempty" json:"agent_ask,omitempty"`
	// AgentSetup tells for each agent if Sandpit answers the questions of
	// its first start, for example the trust in the workspace folder
	// (agents.Setup). The key is an agent name, or "*" for each other
	// agent. An agent with no value gets the answers. Use
	// AgentSetupEnabled to read it.
	AgentSetup map[string]bool `yaml:"agent_setup,omitempty" json:"agent_setup,omitempty"`
	// AgentConfig tells if the sandboxes that start get the configuration
	// of the user for the agent (agents.UserConfig): AgentConfigShare or
	// AgentConfigOff. Empty means that the user made no choice, and has the
	// effect of AgentConfigOff. Use AgentConfigShared to read it.
	AgentConfig string `yaml:"agent_config,omitempty" json:"agent_config,omitempty"`
	// Personal is the personal setup of the user for the sandboxes
	// (personal.go).
	Personal Personal `yaml:"personal" json:"personal"`
	// Clipboard configures the clipboard for terminal sessions
	// (personal.go).
	Clipboard Clipboard `yaml:"clipboard" json:"clipboard"`
	// MicroVM configures the microVM backends.
	MicroVM MicroVM `yaml:"microvm" json:"microvm"`
	// SSHAgent configures the host SSH agent that the daemon forwards to
	// sandboxes.
	SSHAgent SSHAgent `yaml:"ssh_agent" json:"ssh_agent"`
	// FileEvents configures the replay of host file events in the guest.
	FileEvents FileEvents `yaml:"file_events" json:"file_events"`
	// Ports configures the ports that programs in a sandbox listen on.
	Ports Ports `yaml:"ports" json:"ports"`
	// Clone configures clone mode.
	Clone Clone `yaml:"clone" json:"clone"`
	// Guard configures the guards of the files that run on the host.
	Guard Guard `yaml:"guard" json:"guard"`
	// Templates configures the official templates.
	Templates Templates `yaml:"templates" json:"templates"`
	// OAuth configures the OAuth logins of agents.
	OAuth OAuth `yaml:"oauth" json:"oauth"`
	// Mirror configures the pull-through registry mirror of the daemon.
	Mirror Mirror `yaml:"mirror" json:"mirror"`
	// History configures the conversations of the agents that the daemon
	// keeps on the host.
	History History `yaml:"history" json:"history"`
	// Usage configures the count of the tokens of the agents.
	Usage Usage `yaml:"usage,omitempty" json:"usage"`
	// Remote configures the access to the daemon from other hosts: the
	// remote socket for SSH, the TLS listener and the HTTP listener.
	Remote Remote `yaml:"remote" json:"remote"`
	// MCP configures the MCP gateway and the helper sandboxes of local
	// MCP servers.
	MCP MCP `yaml:"mcp" json:"mcp"`
	// EventSinks are the places outside the daemon that get a copy of
	// the daemon events.
	EventSinks []EventSink `yaml:"event_sinks,omitempty" json:"event_sinks,omitempty"`
	// Signatures are the signature rules for the images of kits and
	// templates: an image that a rule names needs a signature of one of its
	// keys.
	Signatures []signing.Rule `yaml:"signatures,omitempty" json:"signatures,omitempty"`
	// Credentials configures the credential bindings of the gateway.
	Credentials Credentials `yaml:"credentials" json:"credentials"`
	// CredentialHelpers configures the programs that get secret values
	// from a password manager or a cloud secret manager.
	CredentialHelpers CredentialHelpers `yaml:"credential_helpers" json:"credential_helpers"`
	// Drivers configures the backend drivers that are plug-ins.
	Drivers Drivers `yaml:"drivers" json:"drivers"`
	// Checkpoints configures the checkpoints that the daemon makes itself.
	Checkpoints Checkpoints `yaml:"checkpoints" json:"checkpoints"`
	// Tasks configures the tasks of "sandpit task".
	Tasks Tasks `yaml:"tasks" json:"tasks"`
	// Updates configures the hint about new versions of Sandpit.
	Updates Updates `yaml:"updates" json:"updates"`
	// DetachKeys are the keys that end an attach and leave the session
	// running, in the syntax of package detachkeys. Empty turns them off.
	// Only the CLI uses them, from the file of its own computer.
	DetachKeys string `yaml:"detach_keys" json:"detach_keys"`
}

// OAuth configures the OAuth logins of agents. The daemon keeps the
// tokens on the host.
type OAuth struct {
	// BrowserShim sets BROWSER in the guest to the Sandpit browser shim
	// (guestproto.BrowserShim). The shim sends each URL that a guest
	// program opens to the daemon. The daemon checks the URL and the
	// policy of the sandbox, and then opens the URL on the host. Nil means
	// on. Use BrowserShimEnabled to read it.
	BrowserShim *bool `yaml:"browser_shim,omitempty" json:"browser_shim,omitempty"`
	// OpenCommand is the host command that opens a login URL, for example
	// ["/usr/bin/firefox", "--new-window"]. The first item is an absolute
	// path. The daemon adds the URL as the last argument and runs the
	// command with no shell. Empty means the first program that works of
	// $BROWSER, xdg-open, open and rundll32.
	OpenCommand []string `yaml:"open_command,omitempty" json:"open_command,omitempty"`
}

// Mirror configures the pull-through registry mirror. Docker Engine in a
// guest pulls images through the mirror, and the mirror keeps the layers
// in a cache on the host.
type Mirror struct {
	// Enabled turns the mirror on for the sandboxes that start. Nil means
	// on. Use MirrorEnabled to read it.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// MaxSize is the maximum size of the cache on the host: 0, or at
	// least MinMirrorSize. Zero turns the cache off: the mirror then
	// stores nothing and gets each pull from the registry. Use
	// MirrorMaxBytes to read it.
	MaxSize ByteSize `yaml:"max_size" json:"max_size"`
	// HostCredentials lets the mirror use the registry credentials of the
	// host user. Nil means on. Use MirrorHostCredentials to read it.
	HostCredentials *bool `yaml:"host_credentials,omitempty" json:"host_credentials,omitempty"`
	// Upstreams are the registries from which the daemon pulls in place of
	// others, for example docker.io: https://mirror.example.com/hub. They
	// apply to the pulls of templates and kits and to the mirror. See
	// package registrymap.
	Upstreams map[string]string `yaml:"upstreams,omitempty" json:"upstreams,omitempty"`
}

const (
	// DefaultMirrorSize is the default of mirror.max_size.
	DefaultMirrorSize = 20 << 30
	// MinMirrorSize is the lowest value of mirror.max_size that is not 0.
	MinMirrorSize = 1 << 30
)

// Remote configures the access to the daemon from other hosts. Each
// request on the remote socket, on the TLS listener and on the HTTP
// listener needs a token. The daemon reads these keys only when it starts.
type Remote struct {
	// SSH makes the remote socket (paths.Paths.RemoteSocket). A client on
	// another host connects to it over SSH with "sandpit system
	// dial-stdio". Nil means on. Use RemoteSSHEnabled to read it.
	SSH *bool `yaml:"ssh,omitempty" json:"ssh,omitempty"`
	// TLS configures the TLS listener.
	TLS RemoteTLS `yaml:"tls" json:"tls"`
	// HTTP configures the HTTP listener.
	HTTP RemoteHTTP `yaml:"http" json:"http"`
}

// RemoteHTTP configures the HTTP listener of the daemon. The listener has no
// encryption, so it is only on a loopback address. A tunnel or a reverse
// proxy on the same computer brings the requests of other computers to it.
type RemoteHTTP struct {
	// Listen is the address of the listener: 127.0.0.1 or [::1] and a port
	// from 1 to 65535, for example "127.0.0.1:7780". Empty means no
	// listener.
	Listen string `yaml:"listen,omitempty" json:"listen,omitempty"`
}

// RemoteTLS configures the TLS listener of the daemon. The listener uses
// TLS 1.3 and needs a client certificate.
type RemoteTLS struct {
	// Listen is the address of the listener, for example "0.0.0.0:7443"
	// or "[::1]:7443". The host part is empty (all addresses), an IP
	// address or a DNS name. The port is from 1 to 65535. Empty means no
	// listener.
	Listen string `yaml:"listen,omitempty" json:"listen,omitempty"`
	// Names are the DNS names and IP addresses of the server certificate
	// that the daemon makes, at most MaxRemoteTLSNames. Empty means the
	// host name.
	Names []string `yaml:"names,omitempty" json:"names,omitempty"`
	// CertFile and KeyFile are the PEM files of your own server
	// certificate and its private key. Set both or neither. Empty means
	// that the daemon makes the server certificate with its own CA. The
	// daemon writes only certificates to paths.Paths.RemoteTLSDir. It
	// keeps the private keys that it makes in the secret store.
	CertFile string `yaml:"cert_file,omitempty" json:"cert_file,omitempty"`
	KeyFile  string `yaml:"key_file,omitempty" json:"key_file,omitempty"`
	// ClientCAFile is the PEM file of your own CA for client
	// certificates. Empty means the CA of the daemon. With your own CA,
	// the daemon cannot make client certificates.
	ClientCAFile string `yaml:"client_ca_file,omitempty" json:"client_ca_file,omitempty"`
}

// Equal tells if t and o have the same values. A nil and an empty Names
// are the same.
func (t RemoteTLS) Equal(o RemoteTLS) bool {
	return t.Listen == o.Listen && slices.Equal(t.Names, o.Names) && t.CertFile == o.CertFile &&
		t.KeyFile == o.KeyFile && t.ClientCAFile == o.ClientCAFile
}

// MaxRemoteTLSNames is the largest number of remote.tls.names.
const MaxRemoteTLSNames = 32

// MCP configures the MCP gateway of the sandboxes and the helper
// sandboxes that run local (stdio) MCP servers.
type MCP struct {
	// Gateway turns on the MCP gateway for the sandboxes that start. Nil
	// means on. Use MCPGatewayEnabled to read it.
	Gateway *bool `yaml:"gateway,omitempty" json:"gateway,omitempty"`
	// CallTimeout is the longest time of one MCP request to a server,
	// from MinMCPCallTimeout to MaxMCPCallTimeout. Use MCPCallTimeout to
	// read it.
	CallTimeout Duration `yaml:"call_timeout" json:"call_timeout"`
	// MaxResult is the largest result of one MCP request that the gateway
	// sends to a sandbox, from MinMCPMaxResult to MaxMCPMaxResult. Use
	// MCPMaxResult to read it.
	MaxResult ByteSize `yaml:"max_result" json:"max_result"`
	// Helper configures the helper sandboxes.
	Helper MCPHelper `yaml:"helper" json:"helper"`
}

// MCPHelper configures the helper sandboxes of local MCP servers.
type MCPHelper struct {
	// Resources are the limits of a new helper sandbox. A zero value
	// means the value of the same key in resources, as for a sandbox.
	Resources Resources `yaml:"resources" json:"resources"`
	// IdleTimeout stops a helper sandbox that gets no MCP request for
	// this time: 0, or from MinMCPIdleTimeout to MaxMCPIdleTimeout. 0
	// means that a helper stops only with its sandbox. Nil means
	// DefaultMCPIdleTimeout. Use MCPHelperIdleTimeout to read it.
	IdleTimeout *Duration `yaml:"idle_timeout,omitempty" json:"idle_timeout,omitempty"`
}

// Defaults and limits of the mcp keys.
const (
	// DefaultMCPCallTimeout is the default of mcp.call_timeout.
	DefaultMCPCallTimeout = 60 * time.Second
	// MinMCPCallTimeout and MaxMCPCallTimeout are the limits of
	// mcp.call_timeout.
	MinMCPCallTimeout = time.Second
	MaxMCPCallTimeout = 10 * time.Minute
	// DefaultMCPMaxResult is the default of mcp.max_result.
	DefaultMCPMaxResult = 4 << 20
	// MinMCPMaxResult and MaxMCPMaxResult are the limits of
	// mcp.max_result.
	MinMCPMaxResult = 1 << 10
	MaxMCPMaxResult = 32 << 20
	// DefaultMCPHelperCPUs and DefaultMCPHelperMemory are the defaults of
	// mcp.helper.resources.
	DefaultMCPHelperCPUs   = 1
	DefaultMCPHelperMemory = 512 << 20
	// DefaultMCPIdleTimeout is the default of mcp.helper.idle_timeout.
	DefaultMCPIdleTimeout = 10 * time.Minute
	// MinMCPIdleTimeout and MaxMCPIdleTimeout are the limits of an
	// mcp.helper.idle_timeout that is not 0.
	MinMCPIdleTimeout = time.Minute
	MaxMCPIdleTimeout = 24 * time.Hour
)

// EventSink is a place outside the daemon that gets a copy of the daemon
// events. The values of credential headers, for example the API key of a
// collector, are not in the settings. They are in the secret store.
type EventSink struct {
	// Name is the name of the sink: 1 to 32 lower case letters, digits
	// and "-". Each sink has a different name.
	Name string `yaml:"name" json:"name"`
	// Type is SinkJSONL (a file of JSON lines), SinkSyslog (RFC 5424),
	// SinkOTLP (OpenTelemetry logs) or SinkHTTP (JSON lines in HTTP POST
	// requests).
	Type string `yaml:"type" json:"type"`
	// Protocol is the OTLP protocol of a sink of type otlp:
	// OTLPHTTPProtobuf, OTLPHTTPJSON or OTLPGRPC. Empty means
	// OTLPHTTPProtobuf. Other types do not have it. Use OTLPProtocol to
	// read it.
	Protocol string `yaml:"protocol,omitempty" json:"protocol,omitempty"`
	// Format is the format of the records: SinkFormatSandpit or
	// SinkFormatOCSF. Empty means SinkFormatSandpit. Use RecordFormat to
	// read it.
	Format string `yaml:"format,omitempty" json:"format,omitempty"`
	// Types are the event types that the sink gets, for example
	// "network.decision" and "alert", at most MaxSinkTypes. Empty means
	// all types.
	Types []string `yaml:"types,omitempty" json:"types,omitempty"`
	// Path is the file of a sink of type jsonl. It must be an absolute
	// path. Other types do not have it.
	Path string `yaml:"path,omitempty" json:"path,omitempty"`
	// Network is the transport of a sink of type syslog: SyslogUDP,
	// SyslogTCP, SyslogTLS or SyslogUnix (a local socket). Empty means
	// SyslogUnix. Other types do not have it. Use SyslogNetwork to read
	// it.
	Network string `yaml:"network,omitempty" json:"network,omitempty"`
	// Address is the syslog server of a sink of type syslog: host:port
	// for udp, tcp and tls, or the absolute path of a socket for unix.
	// Empty is valid only for unix, and means the syslog socket of the
	// host. Other types do not have it.
	Address string `yaml:"address,omitempty" json:"address,omitempty"`
	// Endpoint is the URL of the collector of a sink of type otlp or
	// http. It starts with https://, or with http:// for a loopback
	// address. It has no user name, password or fragment. With protocol
	// grpc, it has no path and no query. Other types do not have it.
	Endpoint string `yaml:"endpoint,omitempty" json:"endpoint,omitempty"`
	// TLSCAFile is a PEM file of CA certificates that the sink trusts in
	// addition to the system certificates. It applies to otlp, http and
	// syslog over tls. It must be an absolute path.
	TLSCAFile string `yaml:"tls_ca_file,omitempty" json:"tls_ca_file,omitempty"`
	// Queue is the largest number of events that wait for the sink: 0,
	// or from MinSinkQueue to MaxSinkQueue. When the queue is full, the
	// sink drops the oldest event. 0 means DefaultSinkQueue. Use
	// QueueSize to read it.
	Queue int `yaml:"queue,omitempty" json:"queue,omitempty"`
	// LoadError tells why Load could not read the entry of the settings
	// file. The other keys are then empty. It is empty for an entry that
	// Load read.
	LoadError string `yaml:"-" json:"-"`
}

// The values of the event sink keys.
const (
	// The values of type.
	SinkJSONL  = "jsonl"
	SinkSyslog = "syslog"
	SinkOTLP   = "otlp"
	SinkHTTP   = "http"

	// The values of format.
	SinkFormatSandpit = "sandpit"
	SinkFormatOCSF    = "ocsf"

	// The values of protocol.
	OTLPHTTPProtobuf = "http/protobuf"
	OTLPHTTPJSON     = "http/json"
	OTLPGRPC         = "grpc"

	// The values of network.
	SyslogUDP  = "udp"
	SyslogTCP  = "tcp"
	SyslogTLS  = "tls"
	SyslogUnix = "unix"
)

// Defaults and limits of the event sinks.
const (
	// MaxEventSinks is the largest number of event sinks.
	MaxEventSinks = 16
	// MaxSinkTypes is the largest number of event types of one sink.
	MaxSinkTypes = 64
	// DefaultSinkQueue is the default queue of a sink.
	DefaultSinkQueue = 10000
	// MinSinkQueue and MaxSinkQueue are the limits of a queue that is
	// not 0.
	MinSinkQueue = 100
	MaxSinkQueue = 100000
	// maxEndpoint is the largest length of an endpoint URL.
	maxEndpoint = 2048
	// maxEventType is the largest length of an event type.
	maxEventType = 64
)

// OTLPProtocol returns the OTLP protocol of the sink. For a sink of
// another type, it returns "".
func (e EventSink) OTLPProtocol() string {
	if e.Type != SinkOTLP {
		return ""
	}
	return cmp.Or(e.Protocol, OTLPHTTPProtobuf)
}

// RecordFormat returns the format of the records of the sink.
func (e EventSink) RecordFormat() string { return cmp.Or(e.Format, SinkFormatSandpit) }

// SyslogNetwork returns the transport of a syslog sink. For a sink of
// another type, it returns "".
func (e EventSink) SyslogNetwork() string {
	if e.Type != SinkSyslog {
		return ""
	}
	return cmp.Or(e.Network, SyslogUnix)
}

// QueueSize returns the largest number of events that wait for the sink.
func (e EventSink) QueueSize() int {
	if e.Queue == 0 {
		return DefaultSinkQueue
	}
	return e.Queue
}

// Credentials configures the credential bindings of the gateway. A
// binding is a credential that the gateway writes into the requests of a
// sandbox: a service such as "anthropic", a custom secret, a kit
// credential ("kit:<name>") or the credential of an MCP server
// ("mcp:<server>").
type Credentials struct {
	// RateLimits maps a binding name, or AnyBinding for each other
	// binding, to a rate limit. A limit counts, for each sandbox, the
	// requests into which the gateway writes the credential of the
	// binding. Above the limit, the gateway refuses the request. Empty
	// means no limit. Use CredentialRateLimit to read it.
	RateLimits map[string]RateLimit `yaml:"rate_limits,omitempty" json:"rate_limits,omitempty"`
	// OnlyInjected lets the sandboxes use the hosts of the model APIs and
	// the code hosts, such as GitHub, only with the credential that the
	// gateway writes. A code host also takes requests with no credential.
	// The gateway blocks a request with another credential, and a login in
	// a sandbox, because a program in the sandbox can use the key of
	// another person to send data to the account of that person.
	OnlyInjected bool `yaml:"only_injected" json:"only_injected"`
	// OwnKeyHosts are the hosts to which OnlyInjected does not apply: host
	// names, "*.example.com" for one label, or "**.example.com" for one or
	// more labels.
	OwnKeyHosts []string `yaml:"own_key_hosts,omitempty" json:"own_key_hosts,omitempty"`
}

// Limits of the credentials keys.
const (
	// MaxRateLimits is the largest number of credentials.rate_limits.
	MaxRateLimits = 256
	// MaxBindingName is the largest length of a binding name.
	MaxBindingName = 64
	// MaxOwnKeyHosts is the largest number of credentials.own_key_hosts.
	MaxOwnKeyHosts = 64
	// AnyBinding is the binding name of the rate limit for each binding
	// that has no rate limit of its own.
	AnyBinding = "*"
)

// RateLimit is at most N requests in each period Per. In the settings
// file, it is the text "N/s", "N/m" or "N/h", with N from 1 to
// MaxRateLimitCount.
type RateLimit struct {
	// N is the number of requests in each period.
	N int
	// Per is the period: time.Second, time.Minute or time.Hour.
	Per time.Duration
}

// MaxRateLimitCount is the largest number of requests of a rate limit.
const MaxRateLimitCount = 999999

// ParseRateLimit reads a rate limit: "N/s", "N/m" or "N/h", with N from 1
// to MaxRateLimitCount and no leading zero. The text has no spaces.
func ParseRateLimit(s string) (RateLimit, error) {
	n, unit, ok := strings.Cut(s, "/")
	if ok && len(n) >= 1 && len(n) <= 6 && n[0] != '0' && strings.Trim(n, "0123456789") == "" {
		var per time.Duration
		switch unit {
		case "s":
			per = time.Second
		case "m":
			per = time.Minute
		case "h":
			per = time.Hour
		}
		if v, err := strconv.Atoi(n); err == nil && per != 0 {
			return RateLimit{N: v, Per: per}, nil
		}
	}
	return RateLimit{}, fmt.Errorf("bad rate limit %q; use N/s, N/m or N/h with N from 1 to %d, for example 100/m", shortText(s), MaxRateLimitCount)
}

// valid tells if ParseRateLimit can give r.
func (r RateLimit) valid() bool {
	return r.N >= 1 && r.N <= MaxRateLimitCount && (r.Per == time.Second || r.Per == time.Minute || r.Per == time.Hour)
}

// String writes the rate limit as ParseRateLimit reads it. It returns ""
// for a rate limit that ParseRateLimit cannot give.
func (r RateLimit) String() string {
	if !r.valid() {
		return ""
	}
	unit := "s"
	switch r.Per {
	case time.Minute:
		unit = "m"
	case time.Hour:
		unit = "h"
	}
	return strconv.Itoa(r.N) + "/" + unit
}

// MarshalText writes the rate limit as text, for JSON.
func (r RateLimit) MarshalText() ([]byte, error) { return []byte(r.String()), nil }

// UnmarshalText reads a rate limit from text, for JSON.
func (r *RateLimit) UnmarshalText(b []byte) error {
	v, err := ParseRateLimit(string(b))
	if err != nil {
		return err
	}
	*r = v
	return nil
}

// UnmarshalYAML reads a rate limit such as "100/m".
func (r *RateLimit) UnmarshalYAML(n *yaml.Node) error {
	var s string
	if err := n.Decode(&s); err != nil {
		return err
	}
	return atLine(n, r.UnmarshalText([]byte(s)))
}

// MarshalYAML writes the rate limit as text.
func (r RateLimit) MarshalYAML() (any, error) { return r.String(), nil }

// CredentialHelpers configures the credential helpers: programs named
// sandpit-credential-<name> that get secret values, for example from a
// password manager or a cloud secret manager.
type CredentialHelpers struct {
	// Dirs are the folders in which the daemon finds helpers, at most
	// MaxHelperDirs. After them, the daemon also looks in the folder of
	// the sandpit binary, which has the built-in helpers. Each is an
	// absolute path. Empty means paths.Paths.CredentialHelpersDir.
	Dirs []string `yaml:"dirs,omitempty" json:"dirs,omitempty"`
	// Timeout is the longest time of one helper call, from
	// MinHelperTimeout to MaxHelperTimeout. Use CredentialHelperTimeout
	// to read it.
	Timeout Duration `yaml:"timeout" json:"timeout"`
	// CacheTTL is the time for which the daemon keeps a value from a
	// helper in memory: 0, or from MinHelperCacheTTL to
	// MaxHelperCacheTTL. 0 means no cache. Nil means
	// DefaultHelperCacheTTL. Use CredentialHelperCacheTTL to read it.
	CacheTTL *Duration `yaml:"cache_ttl,omitempty" json:"cache_ttl,omitempty"`
	// PassEnv are the names of more variables of the daemon environment
	// that a helper gets, for example VAULT_ADDR, at most
	// MaxHelperPassEnv.
	PassEnv []string `yaml:"pass_env,omitempty" json:"pass_env,omitempty"`
	// Commands are the commands of the helper exec, by the key that a
	// secret gives: the absolute path of a program, then its arguments. The
	// daemon runs one with no shell, and its output is the value.
	Commands map[string][]string `yaml:"commands,omitempty" json:"commands,omitempty"`
}

// Defaults and limits of the credential_helpers keys.
const (
	// MaxHelperCommands is the largest number of
	// credential_helpers.commands, and MaxHelperArgs the largest number of
	// items of one command.
	MaxHelperCommands = 64
	MaxHelperArgs     = 64
	// MaxHelperDirs is the largest number of credential_helpers.dirs.
	MaxHelperDirs = 16
	// MaxHelperPassEnv is the largest number of
	// credential_helpers.pass_env.
	MaxHelperPassEnv = 64
	// DefaultHelperTimeout is the default of credential_helpers.timeout.
	DefaultHelperTimeout = 10 * time.Second
	// MinHelperTimeout and MaxHelperTimeout are the limits of
	// credential_helpers.timeout.
	MinHelperTimeout = time.Second
	MaxHelperTimeout = 2 * time.Minute
	// DefaultHelperCacheTTL is the default of
	// credential_helpers.cache_ttl.
	DefaultHelperCacheTTL = 5 * time.Minute
	// MinHelperCacheTTL and MaxHelperCacheTTL are the limits of a
	// credential_helpers.cache_ttl that is not 0.
	MinHelperCacheTTL = 10 * time.Second
	MaxHelperCacheTTL = 24 * time.Hour
	// maxEnvName is the largest length of a variable name.
	maxEnvName = 256
)

// Updates configures the hint about new versions of Sandpit. Only the CLI
// reads it. The daemon never looks for a new version.
type Updates struct {
	// Check lets the CLI ask GitHub for the latest release, at most one
	// time each day. The default is off: Sandpit makes no connection of its
	// own that the user does not know about.
	Check bool `yaml:"check" json:"check"`
}

// Drivers configures the backend drivers that are plug-ins. The daemon
// reads these keys only when it starts.
type Drivers struct {
	// Plugins are the driver plug-ins, at most MaxDriverPlugins. The
	// daemon starts only the plug-ins of this list. It never starts a
	// program only because the program is in a folder.
	Plugins []DriverPlugin `yaml:"plugins,omitempty" json:"plugins,omitempty"`
}

// DriverPlugin is a backend driver in a separate program. The daemon runs
// the program as the daemon user and talks to it over gRPC.
type DriverPlugin struct {
	// Name is the backend name of the driver: 1 to 32 lower case letters,
	// digits and "-", and the first character is a letter. It must not be
	// the name of a built-in backend. Each plug-in has a different name.
	Name string `yaml:"name" json:"name"`
	// Path is the absolute path of the program.
	Path string `yaml:"path" json:"path"`
	// SHA256 is the SHA-256 digest of the program, as 64 hex digits. The
	// daemon does not start a program with another digest.
	SHA256 string `yaml:"sha256" json:"sha256"`
	// Args are the arguments of the program, at most MaxPluginArgs.
	Args []string `yaml:"args,omitempty" json:"args,omitempty"`
}

// Equal tells if p and o have the same values. A nil and an empty Args
// are the same.
func (p DriverPlugin) Equal(o DriverPlugin) bool {
	return p.Name == o.Name && p.Path == o.Path && p.SHA256 == o.SHA256 && slices.Equal(p.Args, o.Args)
}

// Limits of the drivers keys.
const (
	// MaxDriverPlugins is the largest number of drivers.plugins.
	MaxDriverPlugins = 16
	// MaxPluginArgs is the largest number of arguments of a plug-in.
	MaxPluginArgs = 64
	// maxPluginArg is the largest length of an argument of a plug-in.
	maxPluginArg = 4096
)

// Templates configures the official templates.
type Templates struct {
	// BaseImage is the base image: the template of the shell agent and the
	// base of the official agent templates. It is the short name of a base
	// template ("slim", "docker" or "full") or a registry reference. Empty
	// means docker, ghcr.io/itbm-labs/sandpit/base:1-docker (see package
	// officialtemplates). The builder sandbox uses it too, but gets docker
	// in the place of slim. The reference is part of the name of each
	// official agent template, so a new value gives new names, and the
	// next use of an agent makes its template again.
	BaseImage string `yaml:"base_image,omitempty" json:"base_image,omitempty"`
	// BuildCacheSize is the maximum size of the build cache: the disks of
	// the builder sandboxes that the daemon keeps for the next build. It is
	// at least MinBuildCacheSize. Zero turns the build cache off: each
	// build then starts with an empty builder. Use BuildCacheMaxBytes to
	// read it.
	BuildCacheSize ByteSize `yaml:"build_cache_size" json:"build_cache_size"`
}

const (
	// DefaultBuildCacheSize is the default of templates.build_cache_size.
	DefaultBuildCacheSize = 20 << 30
	// MinBuildCacheSize is the lowest value of templates.build_cache_size
	// that is not 0.
	MinBuildCacheSize = 1 << 30
)

// Resources are sandbox limits.
type Resources struct {
	CPUs   int      `yaml:"cpus" json:"cpus"`
	Memory ByteSize `yaml:"memory" json:"memory"`
	Disk   ByteSize `yaml:"disk" json:"disk"`
}

// Approvals are the approval prompt settings.
type Approvals struct {
	Enabled bool     `yaml:"enabled" json:"enabled"`
	Timeout Duration `yaml:"timeout" json:"timeout"`
}

// Runsc configures gVisor.
type Runsc struct {
	// Path is the runsc binary. Empty means "runsc" in PATH, then the
	// places of runscpath.Places.
	Path string `yaml:"path" json:"path"`
	// Platform is the gVisor platform. The default is "systrap".
	Platform string `yaml:"platform" json:"platform"`
	// ExtraFlags are added to each runsc command.
	ExtraFlags []string `yaml:"extra_flags" json:"extra_flags"`
}

// Hooks are lifecycle hook commands. Each entry is the absolute path of one
// program. The daemon runs it with no shell. The program gets only some
// variables of the daemon environment (see policy.HookEnv, and also
// XDG_RUNTIME_DIR and DBUS_SESSION_BUS_ADDRESS), and
// SANDPIT_HOOK=lifecycle, SANDPIT_EVENT, SANDPIT_SANDBOX_ID,
// SANDPIT_SANDBOX_NAME, SANDPIT_AGENT, SANDPIT_WORKSPACE and
// SANDPIT_BACKEND. Before each run, the daemon checks the owner and the
// mode of the program (see policy.CheckHookFile). Only the settings file
// can add a hook.
type Hooks struct {
	Create []string `yaml:"create" json:"create"`
	Start  []string `yaml:"start" json:"start"`
	Stop   []string `yaml:"stop" json:"stop"`
	// Notify runs for each notification of Notifications.Events, also
	// when the desktop shows it. The program also gets
	// SANDPIT_NOTIFICATION, SANDPIT_TITLE and SANDPIT_MESSAGE.
	Notify []string `yaml:"notify,omitempty" json:"notify,omitempty"`
}

// DecisionHook is an HTTP endpoint or an executable. Set one of Exec or URL.
// Exec is the absolute path of a program. URL is an http or https URL.
type DecisionHook struct {
	Exec    string   `yaml:"exec,omitempty" json:"exec,omitempty"`
	URL     string   `yaml:"url,omitempty" json:"url,omitempty"`
	Timeout Duration `yaml:"timeout,omitempty" json:"timeout,omitempty"`
}

// Network holds proxy settings.
type Network struct {
	// UpstreamCAFile adds trusted CA certificates for upstream TLS, for
	// example for a company TLS proxy.
	UpstreamCAFile string `yaml:"upstream_ca_file,omitempty" json:"upstream_ca_file,omitempty"`
	// UpstreamProxy is the proxy for outbound connections, for example
	// "http://proxy.example.com:3128" or "socks5h://proxy.example.com:1080".
	// Empty means the proxy from HTTPS_PROXY, HTTP_PROXY and NO_PROXY of the
	// daemon, else the proxy of the system settings on macOS and Windows.
	UpstreamProxy string `yaml:"upstream_proxy,omitempty" json:"upstream_proxy,omitempty"`
	// NoProxy are the hosts that the daemon connects to with no proxy, in
	// the form of one entry of NO_PROXY each: a host name, which also means
	// its subdomains, ".example.com" for the subdomains only, an IP address,
	// a CIDR block, each with an optional port, or "*". It applies to the
	// proxy of each source.
	NoProxy []string `yaml:"no_proxy,omitempty" json:"no_proxy,omitempty"`
	// UpstreamProxyResolves is for networks where only the upstream proxy
	// resolves external names. The gateway then sends a name that the host
	// cannot resolve to the proxy, when an allow rule names the host. It
	// cannot check the addresses of the name, so the name can lead to a
	// private address in the network of the proxy.
	UpstreamProxyResolves bool `yaml:"upstream_proxy_resolves,omitempty" json:"upstream_proxy_resolves,omitempty"`
}

// MicroVM configures the microVM backends: libkrun on Linux, vz on macOS
// and OpenVMM on Windows. Development builds and tests use it to load
// other files. Empty paths mean the files of the Sandpit package. Each
// path that is set must be absolute.
type MicroVM struct {
	// LibkrunPath is the libkrun library. It is for development builds
	// only.
	LibkrunPath string `yaml:"libkrun_path,omitempty" json:"libkrun_path,omitempty"`
	// KernelPath is the guest kernel: libkrunfw.so.5 on Linux, an
	// uncompressed kernel Image on macOS, or on Windows an uncompressed
	// vmlinux (x64) or Image (Arm64).
	KernelPath string `yaml:"kernel_path,omitempty" json:"kernel_path,omitempty"`
	// OpenVMMPath is the openvmm.exe program of the OpenVMM backend on
	// Windows.
	OpenVMMPath string `yaml:"openvmm_path,omitempty" json:"openvmm_path,omitempty"`
	// WindowsAppContainer runs the OpenVMM processes of a sandbox in an
	// AppContainer, in addition to the restricted token and the job
	// object. It applies only on Windows. Nil means off. Use
	// WindowsAppContainerEnabled to read it.
	WindowsAppContainer *bool `yaml:"windows_appcontainer,omitempty" json:"windows_appcontainer,omitempty"`
}

// SSHAgent configures the host SSH agent.
type SSHAgent struct {
	// Socket is the socket of the host SSH agent. It must be an absolute
	// path. Empty means the first socket of a fixed list that answers.
	// The daemon never reads SSH_AUTH_SOCK from its environment.
	Socket string `yaml:"socket,omitempty" json:"socket,omitempty"`
}

// Values of ports.auto_publish.
const (
	// AutoPublishOff publishes no port. The clients only show the ports.
	AutoPublishOff = "off"
	// AutoPublishAsk makes the CLI ask the user at the end of an attach or
	// a run. The daemon publishes nothing itself.
	AutoPublishAsk = "ask"
	// AutoPublishOn makes the daemon publish each new port on 127.0.0.1
	// with the same number, when that host port is free.
	AutoPublishOn = "on"
)

// Ports configures the ports that programs in a sandbox listen on.
type Ports struct {
	// AutoPublish is AutoPublishOff, AutoPublishAsk or AutoPublishOn. Empty
	// means AutoPublishOff. Use AutoPublishPorts to read it.
	AutoPublish string `yaml:"auto_publish,omitempty" json:"auto_publish,omitempty"`
}

// AutoPublishPorts returns ports.auto_publish. An empty value gives
// AutoPublishOff.
func (s Settings) AutoPublishPorts() string {
	return cmp.Or(s.Ports.AutoPublish, AutoPublishOff)
}

// FileEvents configures the replay of host file events in the guest. When
// a host program changes a file in the workspace, a guest program that
// watches the file gets no event. With file events on, the daemon watches
// the workspace on the host and replays each change in the guest. The
// guest kernel then sends the event.
type FileEvents struct {
	// Enabled turns the replay on. Nil means on. Use FileEventsEnabled to
	// read it.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	// MaxWatches is the maximum number of folders that the daemon watches
	// for each sandbox, from 1 to MaxWatchesLimit. Above it, the sandbox
	// gets the "file-events" limitation. Use FileEventsMaxWatches to read
	// it.
	MaxWatches int `yaml:"max_watches" json:"max_watches"`
}

const (
	// DefaultMaxWatches is the default of file_events.max_watches.
	DefaultMaxWatches = 65536
	// MaxWatchesLimit is the highest value of file_events.max_watches.
	MaxWatchesLimit = 1 << 20
)

// Clone configures clone mode, in which the agent works in a Git clone on the
// disk of the sandbox.
type Clone struct {
	// AutoFetch gets the commits of a sandbox into the host repository when
	// the sandbox stops and when an agent session ends. Nil means on. Use
	// CloneAutoFetch to read it.
	AutoFetch *bool `yaml:"auto_fetch,omitempty" json:"auto_fetch,omitempty"`
	// Origin gives the clone the remote origin of the host repository, with
	// no credentials in the URL. Nil means on. Use CloneOrigin to read it.
	Origin *bool `yaml:"origin,omitempty" json:"origin,omitempty"`
}

// CloneAutoFetch tells if the daemon fetches the commits of the sandboxes in
// clone mode.
func (s Settings) CloneAutoFetch() bool { return s.Clone.AutoFetch == nil || *s.Clone.AutoFetch }

// CloneOrigin tells if a new sandbox in clone mode gets the remote origin of
// the host repository.
func (s Settings) CloneOrigin() bool { return s.Clone.Origin == nil || *s.Clone.Origin }

// Guard configures the guards of the workspace: a sandbox must not get code to
// run on the host while the user does not know it.
type Guard struct {
	// RevertGitConfig removes the values that run a program from a Git config
	// file when they are new, and keeps a copy. When false, the daemon only
	// sends an alert. Nil means on: a shell prompt and an editor run Git
	// without the user, so an alert can come too late. Use
	// GuardRevertGitConfig to read it.
	RevertGitConfig *bool `yaml:"revert_git_config,omitempty" json:"revert_git_config,omitempty"`
	// HostFiles compares the other files of the workspace that run programs
	// on the host, for example .vscode/tasks.json, with the start of the
	// session. Nil means on. Use GuardHostFiles to read it.
	HostFiles *bool `yaml:"host_files,omitempty" json:"host_files,omitempty"`
}

// GuardRevertGitConfig tells if the Git guard removes new values that run a
// program from the Git config files.
func (s Settings) GuardRevertGitConfig() bool {
	return s.Guard.RevertGitConfig == nil || *s.Guard.RevertGitConfig
}

// GuardHostFiles tells if the daemon compares the files of the workspace that
// run programs on the host.
func (s Settings) GuardHostFiles() bool { return s.Guard.HostFiles == nil || *s.Guard.HostFiles }

// DockerEnabled tells if the Docker Engine is on in new sandboxes.
func (s Settings) DockerEnabled() bool { return s.Docker == nil || *s.Docker }

// DockerContainerCAEnabled tells if the containers in the sandboxes that
// start get the CA certificate of Sandpit.
func (s Settings) DockerContainerCAEnabled() bool {
	return s.DockerContainerCA == nil || *s.DockerContainerCA
}

// FileEventsEnabled tells if the replay of host file events is on for the
// sandboxes that start.
func (s Settings) FileEventsEnabled() bool {
	return s.FileEvents.Enabled == nil || *s.FileEvents.Enabled
}

// FileEventsMaxWatches returns file_events.max_watches. Zero gives
// DefaultMaxWatches. Load never gives zero, but a Settings value that Load
// did not make can have it.
func (s Settings) FileEventsMaxWatches() int {
	if s.FileEvents.MaxWatches == 0 {
		return DefaultMaxWatches
	}
	return s.FileEvents.MaxWatches
}

// BrowserShimEnabled tells if the sandboxes that start get the browser
// shim as BROWSER.
func (s Settings) BrowserShimEnabled() bool {
	return s.OAuth.BrowserShim == nil || *s.OAuth.BrowserShim
}

// HostTimeZoneEnabled tells if the sandboxes that start get the time zone of
// the host.
func (s Settings) HostTimeZoneEnabled() bool {
	return s.HostTimeZone == nil || *s.HostTimeZone
}

// AgentConfigShared tells if the sandboxes that start get the configuration
// of the user for the agent.
func (s Settings) AgentConfigShared() bool { return s.AgentConfig == AgentConfigShare }

// AgentSetupEnabled tells if Sandpit answers the questions of the first
// start of the agent in the sandboxes that start.
func (s Settings) AgentSetupEnabled(agent string) bool {
	if on, ok := s.AgentSetup[agent]; ok {
		return on
	}
	on, ok := s.AgentSetup[AllAgents]
	return on || !ok
}

// AllAgents is the key of agent_setup for each agent with no key of its
// own.
const AllAgents = "*"

// validateAgentSetup checks the agent names of agent_setup.
func (s Settings) validateAgentSetup() error {
	for _, name := range slices.Sorted(maps.Keys(s.AgentSetup)) {
		if name == AllAgents {
			continue
		}
		if _, ok := agents.Lookup(name); !ok {
			var names []string
			for _, a := range agents.Builtin() {
				names = append(names, a.Name)
			}
			return fmt.Errorf("agent_setup: %q is not an agent; use one of %s, or \"*\" for all agents", name, strings.Join(names, ", "))
		}
	}
	return nil
}

// MirrorEnabled tells if the registry mirror is on for the sandboxes that
// start.
func (s Settings) MirrorEnabled() bool {
	return s.Mirror.Enabled == nil || *s.Mirror.Enabled
}

// MirrorMaxBytes returns mirror.max_size in bytes. Zero means that the
// mirror keeps no cache. Load and Defaults give DefaultMirrorSize when the
// file does not set the key.
func (s Settings) MirrorMaxBytes() int64 { return int64(s.Mirror.MaxSize) }

// BuildCacheMaxBytes returns templates.build_cache_size in bytes. Zero means
// that the daemon keeps no builder sandbox. Load and Defaults give
// DefaultBuildCacheSize when the file does not set the key.
func (s Settings) BuildCacheMaxBytes() int64 { return int64(s.Templates.BuildCacheSize) }

// MirrorHostCredentials tells if the registry mirror can use the registry
// credentials of the host user.
func (s Settings) MirrorHostCredentials() bool {
	return s.Mirror.HostCredentials == nil || *s.Mirror.HostCredentials
}

// WindowsAppContainerEnabled tells if the OpenVMM backend runs the
// processes of a sandbox in an AppContainer.
func (s Settings) WindowsAppContainerEnabled() bool {
	return s.MicroVM.WindowsAppContainer != nil && *s.MicroVM.WindowsAppContainer
}

// RemoteSSHEnabled tells if the daemon makes the remote socket.
func (s Settings) RemoteSSHEnabled() bool { return s.Remote.SSH == nil || *s.Remote.SSH }

// AgentContextEnabled tells if the agents of the sandboxes that start get
// the text of Sandpit in their instruction file. The default is true.
func (s Settings) AgentContextEnabled() bool { return s.AgentContext == nil || *s.AgentContext }

// MCPGatewayEnabled tells if the sandboxes that start get the MCP
// gateway.
func (s Settings) MCPGatewayEnabled() bool { return s.MCP.Gateway == nil || *s.MCP.Gateway }

// MCPCallTimeout returns mcp.call_timeout. Zero gives
// DefaultMCPCallTimeout. Load never gives zero, but a Settings value that
// Load did not make can have it.
func (s Settings) MCPCallTimeout() time.Duration {
	if s.MCP.CallTimeout == 0 {
		return DefaultMCPCallTimeout
	}
	return s.MCP.CallTimeout.D()
}

// MCPMaxResult returns mcp.max_result in bytes. Zero gives
// DefaultMCPMaxResult.
func (s Settings) MCPMaxResult() int64 {
	if s.MCP.MaxResult == 0 {
		return DefaultMCPMaxResult
	}
	return int64(s.MCP.MaxResult)
}

// MCPHelperIdleTimeout returns mcp.helper.idle_timeout. Zero means that a
// helper sandbox stops only with its sandbox.
func (s Settings) MCPHelperIdleTimeout() time.Duration {
	if s.MCP.Helper.IdleTimeout == nil {
		return DefaultMCPIdleTimeout
	}
	return s.MCP.Helper.IdleTimeout.D()
}

// CredentialRateLimit returns the rate limit of the binding with the name
// binding: its own limit, else the limit of AnyBinding. The result is
// false when the binding has no limit.
func (s Settings) CredentialRateLimit(binding string) (RateLimit, bool) {
	if r, ok := s.Credentials.RateLimits[binding]; ok {
		return r, true
	}
	r, ok := s.Credentials.RateLimits[AnyBinding]
	return r, ok
}

// CredentialHelperTimeout returns credential_helpers.timeout. Zero gives
// DefaultHelperTimeout.
func (s Settings) CredentialHelperTimeout() time.Duration {
	if s.CredentialHelpers.Timeout == 0 {
		return DefaultHelperTimeout
	}
	return s.CredentialHelpers.Timeout.D()
}

// CredentialHelperCacheTTL returns credential_helpers.cache_ttl. Zero
// means that the daemon keeps no value of a helper.
func (s Settings) CredentialHelperCacheTTL() time.Duration {
	if s.CredentialHelpers.CacheTTL == nil {
		return DefaultHelperCacheTTL
	}
	return s.CredentialHelpers.CacheTTL.D()
}

// defaultMemory returns the default memory limit of a sandbox on a host with
// host bytes of memory: half of it, from 512 MiB to 32 GiB. On macOS, it is
// a quarter, but at least 4 GiB or the half: Virtualization.framework does
// not give the memory of a guest back to macOS before the sandbox stops, so
// two sandboxes with half of the memory each can fill the computer.
func defaultMemory(goos string, host int64) int64 {
	mem := host / 2
	if goos == "darwin" {
		mem = min(mem, max(host/4, 4<<30))
	}
	// Whole MiB: the user reads this value, for example in the settings.
	return min(max(mem>>20<<20, 512<<20), 32<<30)
}

// Defaults returns the default settings for this host.
//
// The defaults answer an open question of the design: half of the host CPUs
// (at least 1), a part of the host memory (defaultMemory), and a 64 GiB
// disk.
func Defaults() Settings {
	cpus := runtime.NumCPU() / 2
	if cpus < 1 {
		cpus = 1
	}
	return Settings{
		Backend:    "auto",
		Resources:  Resources{CPUs: cpus, Memory: ByteSize(defaultMemory(runtime.GOOS, hostMemory())), Disk: 64 << 30},
		Approvals:  Approvals{Enabled: false, Timeout: Duration(DefaultApprovalTimeout)},
		Runsc:      Runsc{Platform: "systrap"},
		FileEvents: FileEvents{MaxWatches: DefaultMaxWatches},
		Mirror:     Mirror{MaxSize: DefaultMirrorSize},
		Templates:  Templates{BuildCacheSize: DefaultBuildCacheSize},
		History:    History{MaxSize: DefaultHistorySize, MaxAge: Duration(DefaultHistoryAge)},
		MCP: MCP{
			CallTimeout: Duration(DefaultMCPCallTimeout),
			MaxResult:   DefaultMCPMaxResult,
			Helper:      MCPHelper{Resources: Resources{CPUs: DefaultMCPHelperCPUs, Memory: DefaultMCPHelperMemory}},
		},
		CredentialHelpers: CredentialHelpers{Timeout: Duration(DefaultHelperTimeout)},
		Checkpoints:       Checkpoints{Keep: DefaultKeepCheckpoints},
		DetachKeys:        detachkeys.Default,
	}
}

// FileError is an error in the content of the settings file.
type FileError struct {
	Path string
	Err  error
}

func (e *FileError) Error() string { return "read " + e.Path + ": " + e.Err.Error() }

// Unwrap returns the error of the content.
func (e *FileError) Unwrap() error { return e.Err }

// Load reads the settings file. A missing file gives the defaults. Fields
// that the file does not set keep their default values. An error in the
// file is a *FileError.
func Load(path string) (Settings, error) {
	s := Defaults()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := decodeSettings(data, &s); err != nil {
		return Defaults(), &FileError{Path: path, Err: err}
	}
	if err := s.Validate(); err != nil {
		return Defaults(), &FileError{Path: path, Err: err}
	}
	return s, nil
}

// decodeSettings decodes the text of a settings file into s. An entry of
// event_sinks that it cannot decode does not stop it: the entry gets a
// LoadError.
func decodeSettings(data []byte, s *Settings) error {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return err
	}
	if doc.Kind == 0 {
		return nil // An empty file.
	}
	bad := map[int]EventSink{}
	if len(doc.Content) > 0 && doc.Content[0].Kind == yaml.MappingNode {
		root := doc.Content[0]
		for i := 0; i+1 < len(root.Content); i += 2 {
			list := root.Content[i+1]
			if root.Content[i].Value != "event_sinks" || list.Kind != yaml.SequenceNode {
				continue
			}
			for j, n := range list.Content {
				var e EventSink
				if n.Decode(&e) == nil {
					continue
				}
				// The text of the YAML error can have the value of a key,
				// for example an endpoint with a token.
				bad[j] = EventSink{Name: e.Name, LoadError: fmt.Sprintf("the entry at line %d has a value of the wrong type", n.Line)}
				list.Content[j] = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Line: n.Line}
			}
		}
	}
	if err := doc.Decode(s); err != nil {
		return err
	}
	for j, e := range bad {
		if j < len(s.EventSinks) {
			s.EventSinks[j] = e
		}
	}
	return nil
}

// Validate checks the settings. It refuses a zero file_events.max_watches,
// mcp.call_timeout, mcp.max_result, credential_helpers.timeout and
// checkpoints.keep, so start from Defaults when you make a Settings value to
// validate.
//
// Validate does not check the event sinks: SinkProblems does. The daemon
// disables a sink with an error, so that a mistake in one sink does not
// stop the other settings.
func (s Settings) Validate() error {
	if err := validateBackend(s.Backend, s.Drivers.Plugins); err != nil {
		return err
	}
	if err := validateResources(s.Resources); err != nil {
		return err
	}
	if s.Approvals.Timeout < 0 {
		return errors.New("approvals.timeout must not be negative")
	}
	if err := s.validateAgentModels(); err != nil {
		return err
	}
	if err := s.Notifications.validate(); err != nil {
		return err
	}
	if err := s.validateHooks(); err != nil {
		return err
	}
	if s.Network.UpstreamProxy != "" {
		if _, err := ParseUpstreamProxy(s.Network.UpstreamProxy); err != nil {
			return err
		}
	}
	if err := validateNoProxy(s.Network.NoProxy); err != nil {
		return err
	}
	if _, err := registrymap.Parse(s.Mirror.Upstreams); err != nil {
		return err
	}
	for _, p := range []struct{ key, path string }{
		{"microvm.libkrun_path", s.MicroVM.LibkrunPath},
		{"microvm.kernel_path", s.MicroVM.KernelPath},
		{"microvm.openvmm_path", s.MicroVM.OpenVMMPath},
		{"ssh_agent.socket", s.SSHAgent.Socket},
	} {
		if p.path != "" && !filepath.IsAbs(p.path) {
			return fmt.Errorf("%s must be an absolute path, not %q; the daemon does not expand ~ or variables", p.key, p.path)
		}
	}
	if err := s.validateAgentSetup(); err != nil {
		return err
	}
	if err := validateAgentConfig(s.AgentConfig); err != nil {
		return err
	}
	if c := s.OAuth.OpenCommand; len(c) > 0 && !filepath.IsAbs(c[0]) {
		return fmt.Errorf("oauth.open_command must start with an absolute path, not %q; the daemon runs the command with no shell and does not expand ~ or variables", c[0])
	}
	if m := s.Mirror.MaxSize; m < 0 || (m > 0 && m < MinMirrorSize) {
		return fmt.Errorf("mirror.max_size must be 0 or at least 1GiB, not %s", formatSize(int64(m)))
	}
	if b := s.Templates.BuildCacheSize; b < 0 || (b > 0 && b < MinBuildCacheSize) {
		return fmt.Errorf("templates.build_cache_size must be 0 or at least 1GiB, not %s", formatSize(int64(b)))
	}
	if err := s.History.validate(); err != nil {
		return err
	}
	if err := s.Usage.validate(); err != nil {
		return err
	}
	if w := s.FileEvents.MaxWatches; w < 1 || w > MaxWatchesLimit {
		return fmt.Errorf("file_events.max_watches must be from 1 to %d, not %d", MaxWatchesLimit, w)
	}
	switch s.Ports.AutoPublish {
	case "", AutoPublishOff, AutoPublishAsk, AutoPublishOn:
	default:
		return fmt.Errorf("ports.auto_publish must be off, ask or on, not %q", s.Ports.AutoPublish)
	}
	if b := s.Templates.BaseImage; b != "" {
		if _, err := officialtemplates.NormaliseBase(b); err != nil {
			return fmt.Errorf("templates.base_image: %w", err)
		}
	}
	if err := s.validateAgents(); err != nil {
		return err
	}
	if err := s.Remote.TLS.validate(); err != nil {
		return err
	}
	if err := s.Remote.HTTP.validate(); err != nil {
		return err
	}
	if err := s.MCP.validate(); err != nil {
		return err
	}
	if err := signing.CheckRules(s.Signatures); err != nil {
		return err
	}
	if err := s.Personal.validate(); err != nil {
		return err
	}
	if err := s.Clipboard.validate(); err != nil {
		return err
	}
	if err := s.Credentials.validate(); err != nil {
		return err
	}
	if err := s.CredentialHelpers.validate(); err != nil {
		return err
	}
	if err := s.Tasks.validate(); err != nil {
		return err
	}
	if err := s.Checkpoints.validate(); err != nil {
		return err
	}
	if _, err := detachkeys.Parse(s.DetachKeys); err != nil {
		return fmt.Errorf("detach_keys: %w", err)
	}
	return s.Drivers.validate()
}

// validateHooks checks the hooks and decision_hooks keys. Each program
// must have an absolute path, because the daemon runs it with no shell. A
// URL must be http or https and have a host. The error does not hold a
// URL, because a URL can hold a token. The owner and the mode of each
// program are checked before each run (policy.CheckHookFile), not here:
// a missing program must not stop the daemon.
func (s Settings) validateHooks() error {
	for _, l := range []struct {
		key  string
		list []string
	}{
		{"hooks.create", s.Hooks.Create},
		{"hooks.start", s.Hooks.Start},
		{"hooks.stop", s.Hooks.Stop},
		{"hooks.notify", s.Hooks.Notify},
	} {
		for i, p := range l.list {
			if !filepath.IsAbs(p) {
				return fmt.Errorf("%s[%d] must be the absolute path of a program, not %q; the daemon runs the hook with no shell and does not expand ~ or variables", l.key, i, shortText(p))
			}
		}
	}
	for i, h := range s.DecisionHooks {
		if (h.Exec == "") == (h.URL == "") {
			return fmt.Errorf("decision_hooks[%d]: set exec or url", i)
		}
		if h.Timeout < 0 {
			return fmt.Errorf("decision_hooks[%d].timeout must not be negative", i)
		}
		if h.Exec != "" {
			if !filepath.IsAbs(h.Exec) {
				return fmt.Errorf("decision_hooks[%d].exec must be the absolute path of a program, not %q; the daemon runs the hook with no shell and does not expand ~ or variables", i, shortText(h.Exec))
			}
			continue
		}
		u, err := url.Parse(h.URL)
		if err != nil || u.Opaque != "" || u.Hostname() == "" || u.Scheme != "http" && u.Scheme != "https" {
			return fmt.Errorf("decision_hooks[%d].url must be an http or https URL with a host, for example http://127.0.0.1:8181/v1/sandpit", i)
		}
	}
	return nil
}

// validate checks the remote.tls keys.
func (t RemoteTLS) validate() error {
	if t.Listen != "" {
		if err := checkHostPort(t.Listen, true); err != nil {
			return fmt.Errorf("remote.tls.listen %w, for example 0.0.0.0:7443 or 127.0.0.1:7443", err)
		}
	}
	if len(t.Names) > MaxRemoteTLSNames {
		return fmt.Errorf("remote.tls.names has %d names; the limit is %d", len(t.Names), MaxRemoteTLSNames)
	}
	for i, n := range t.Names {
		if a, err := netip.ParseAddr(n); err == nil && a.Zone() == "" {
			continue
		}
		if !validDNSName(n) {
			return fmt.Errorf("remote.tls.names[%d] must be a DNS name or an IP address, not %q", i, shortText(n))
		}
	}
	if (t.CertFile == "") != (t.KeyFile == "") {
		return errors.New("remote.tls.cert_file and remote.tls.key_file go together: set both or neither")
	}
	return checkAbsPaths([]struct{ key, path string }{
		{"remote.tls.cert_file", t.CertFile},
		{"remote.tls.key_file", t.KeyFile},
		{"remote.tls.client_ca_file", t.ClientCAFile},
	})
}

// validate checks the remote.http keys. A name such as localhost is not
// accepted, because the hosts file of the computer can give it another
// address.
func (h RemoteHTTP) validate() error {
	if h.Listen == "" {
		return nil
	}
	if err := checkHostPort(h.Listen, true); err != nil {
		return fmt.Errorf("remote.http.listen %w, for example 127.0.0.1:7780", err)
	}
	ap, err := netip.ParseAddrPort(h.Listen)
	if err != nil || ap.Addr().Zone() != "" || ap.Addr().Is4In6() || !ap.Addr().IsLoopback() {
		return fmt.Errorf("remote.http.listen must have a loopback address of this computer, for example 127.0.0.1:7780 or [::1]:7780, not %q: the listener has no encryption, so use a tunnel or a reverse proxy on this computer for other computers", shortText(h.Listen))
	}
	return nil
}

// validate checks the mcp keys.
func (m MCP) validate() error {
	if d := m.CallTimeout.D(); d < MinMCPCallTimeout || d > MaxMCPCallTimeout {
		return fmt.Errorf("mcp.call_timeout must be from %s to %s, not %s", MinMCPCallTimeout, MaxMCPCallTimeout, d)
	}
	if r := m.MaxResult; r < MinMCPMaxResult || r > MaxMCPMaxResult {
		return fmt.Errorf("mcp.max_result must be from %s to %s, not %s", formatSize(MinMCPMaxResult), formatSize(MaxMCPMaxResult), formatSize(int64(r)))
	}
	if err := validateResources(m.Helper.Resources); err != nil {
		return fmt.Errorf("mcp.helper.%w", err)
	}
	if t := m.Helper.IdleTimeout; t != nil && *t != 0 && (t.D() < MinMCPIdleTimeout || t.D() > MaxMCPIdleTimeout) {
		return fmt.Errorf("mcp.helper.idle_timeout must be 0 or from %s to %s, not %s", MinMCPIdleTimeout, MaxMCPIdleTimeout, t.D())
	}
	return nil
}

// ValidateEventSinks checks a list of event sinks with the rules of the
// event_sinks key: the number of sinks, each sink (EventSink.Validate) and
// a different name for each sink. The organisation policy uses it for the
// sinks of its bundle: one sink with an error makes the bundle not valid.
// For the settings file, the daemon uses SinkProblems. The error does not
// hold an endpoint.
func ValidateEventSinks(sinks []EventSink) error {
	if len(sinks) > MaxEventSinks {
		return fmt.Errorf("event_sinks has %d sinks; the limit is %d", len(sinks), MaxEventSinks)
	}
	for i, err := range SinkProblems(sinks) {
		if err != nil {
			return fmt.Errorf("event_sinks[%d]: %w", i, err)
		}
	}
	return nil
}

// SinkProblems returns an error for each sink that cannot run, and nil for
// each other sink: the entry is not valid, an earlier sink has its name, or
// it is over the limit of MaxEventSinks. No error holds an endpoint.
func SinkProblems(sinks []EventSink) []error {
	out := make([]error, len(sinks))
	names := make(map[string]bool, len(sinks))
	for i, e := range sinks {
		err := e.validate()
		switch {
		case i >= MaxEventSinks:
			out[i] = fmt.Errorf("event_sinks has %d sinks; the limit is %d", len(sinks), MaxEventSinks)
		case err != nil:
			out[i] = err
		case names[e.Name]:
			out[i] = fmt.Errorf("the name %q is also the name of an earlier sink; give each sink a different name", e.Name)
		default:
			names[e.Name] = true
		}
	}
	return out
}

// Validate checks one event sink with the rules of an entry of the
// event_sinks key. It does not compare the name with the names of other
// sinks: ValidateEventSinks does. The error does not hold the endpoint.
func (e EventSink) Validate() error { return e.validate() }

// validate checks one event sink. The error does not hold the endpoint,
// because an endpoint can hold a token.
func (e EventSink) validate() error {
	if e.LoadError != "" {
		return errors.New(e.LoadError)
	}
	if !validSinkName(e.Name) {
		return fmt.Errorf("name must be 1 to 32 lower case letters, digits and \"-\", not %q", shortText(e.Name))
	}
	switch e.Format {
	case "", SinkFormatSandpit, SinkFormatOCSF:
	default:
		return fmt.Errorf("format must be sandpit or ocsf, not %q", shortText(e.Format))
	}
	if len(e.Types) > MaxSinkTypes {
		return fmt.Errorf("types has %d event types; the limit is %d", len(e.Types), MaxSinkTypes)
	}
	for j, t := range e.Types {
		if !validEventType(t) {
			return fmt.Errorf("types[%d] must be an event type such as network.decision or alert, not %q", j, shortText(t))
		}
	}
	if q := e.Queue; q != 0 && (q < MinSinkQueue || q > MaxSinkQueue) {
		return fmt.Errorf("queue must be 0 or from %d to %d, not %d", MinSinkQueue, MaxSinkQueue, q)
	}
	// The keys that each type has. A key of another type is an error, so
	// that a mistake in the file does not go unseen.
	var path, network, endpoint, protocol, tlsCA bool
	switch e.Type {
	case SinkJSONL:
		path = true
		if e.Path == "" {
			return errors.New("a sink of type jsonl needs path, the absolute path of the file")
		}
	case SinkSyslog:
		network = true
		switch e.SyslogNetwork() {
		case SyslogUnix:
			if e.Address != "" && !filepath.IsAbs(e.Address) {
				return fmt.Errorf("address of a syslog sink with network unix must be the absolute path of a socket, not %q", shortText(e.Address))
			}
		case SyslogUDP, SyslogTCP, SyslogTLS:
			if err := checkHostPort(e.Address, false); err != nil {
				return fmt.Errorf("address of a syslog sink with network %s %w, for example syslog.example.com:6514", e.Network, err)
			}
			tlsCA = e.Network == SyslogTLS
		default:
			return fmt.Errorf("network must be udp, tcp, tls or unix, not %q", shortText(e.Network))
		}
	case SinkOTLP:
		endpoint, protocol, tlsCA = true, true, true
		switch e.Protocol {
		case "", OTLPHTTPProtobuf, OTLPHTTPJSON, OTLPGRPC:
		default:
			return fmt.Errorf("protocol must be http/protobuf, http/json or grpc, not %q", shortText(e.Protocol))
		}
	case SinkHTTP:
		endpoint, tlsCA = true, true
	default:
		return fmt.Errorf("type must be jsonl, syslog, otlp or http, not %q", shortText(e.Type))
	}
	for _, k := range []struct {
		key  string
		set  bool
		want bool
	}{
		{"path", e.Path != "", path},
		{"network", e.Network != "", network},
		{"address", e.Address != "", network},
		{"endpoint", e.Endpoint != "", endpoint},
		{"protocol", e.Protocol != "", protocol},
		{"tls_ca_file", e.TLSCAFile != "", tlsCA},
	} {
		if k.set && !k.want {
			kind := e.Type
			if e.Type == SinkSyslog {
				kind += " with network " + e.SyslogNetwork()
			}
			return fmt.Errorf("%s does not apply to a sink of type %s; remove it", k.key, kind)
		}
	}
	if endpoint {
		if err := checkSinkEndpoint(e.Endpoint, e.OTLPProtocol() == OTLPGRPC); err != nil {
			return err
		}
	}
	return checkAbsPaths([]struct{ key, path string }{{"path", e.Path}, {"tls_ca_file", e.TLSCAFile}})
}

// checkSinkEndpoint checks the endpoint of an otlp or http sink: an
// https:// URL, or an http:// URL to a loopback address. With grpc, the
// URL has no path and no query. The error does not hold the URL.
func checkSinkEndpoint(raw string, grpc bool) error {
	if raw == "" {
		return errors.New("a sink of type otlp or http needs endpoint, the URL of the collector")
	}
	if len(raw) > maxEndpoint {
		return fmt.Errorf("endpoint has more than %d bytes", maxEndpoint)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Host == "" || u.Hostname() == "" {
		return errors.New("endpoint is not a valid URL; use for example https://collector.example.com:4318/v1/logs")
	}
	if u.User != nil {
		return errors.New("endpoint must not have a user name or a password; put credentials in the sink credential, which the daemon keeps in the secret store")
	}
	if u.Fragment != "" || strings.Contains(raw, "#") {
		return errors.New("endpoint must not have a fragment (#)")
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.ParseUint(p, 10, 16); err != nil || n == 0 {
			return errors.New("the port of endpoint must be a number from 1 to 65535")
		}
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !loopbackHost(u.Hostname()) {
			return errors.New("endpoint must start with https://; http:// is valid only for a loopback address, such as 127.0.0.1 or localhost")
		}
	default:
		return errors.New("endpoint must start with https://, or with http:// for a loopback address")
	}
	if grpc && ((u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery) {
		return errors.New("an otlp endpoint with protocol grpc has no path and no query; use for example https://collector.example.com:4317")
	}
	return nil
}

// loopbackHost tells if host is "localhost" or a loopback IP address.
func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	a, err := netip.ParseAddr(host)
	return err == nil && a.IsLoopback()
}

// validate checks the credentials keys.
func (c Credentials) validate() error {
	if len(c.RateLimits) > MaxRateLimits {
		return fmt.Errorf("credentials.rate_limits has %d entries; the limit is %d", len(c.RateLimits), MaxRateLimits)
	}
	// Check the names in order, so that the error is the same each time.
	for _, b := range slices.Sorted(maps.Keys(c.RateLimits)) {
		if !validBinding(b) {
			return fmt.Errorf("credentials.rate_limits: %q is not a binding name; use \"*\", a service, a custom secret, kit:<name> or mcp:<server>, with at most %d characters", shortText(b), MaxBindingName)
		}
		if !c.RateLimits[b].valid() {
			return fmt.Errorf("credentials.rate_limits[%q] must be N/s, N/m or N/h with N from 1 to %d", b, MaxRateLimitCount)
		}
	}
	if len(c.OwnKeyHosts) > MaxOwnKeyHosts {
		return fmt.Errorf("credentials.own_key_hosts has %d hosts; the limit is %d", len(c.OwnKeyHosts), MaxOwnKeyHosts)
	}
	for i, h := range c.OwnKeyHosts {
		if !validHostPattern(h) {
			return fmt.Errorf("credentials.own_key_hosts[%d] must be a host name such as api.example.com, or *. or **. and a domain, not %q", i, shortText(h))
		}
	}
	return nil
}

// OwnKeys tells if a sandbox can use credentials of its own for host, which
// has no port: when OnlyInjected is off, or when OwnKeyHosts has the host.
func (c Credentials) OwnKeys(host string) bool {
	if !c.OnlyInjected {
		return true
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	return slices.ContainsFunc(c.OwnKeyHosts, func(p string) bool {
		p = strings.ToLower(p)
		if d, ok := strings.CutPrefix(p, "**."); ok {
			return strings.HasSuffix(host, "."+d) && len(host) > len(d)+1
		}
		if d, ok := strings.CutPrefix(p, "*."); ok {
			l, rest, _ := strings.Cut(host, ".")
			return l != "" && rest == d
		}
		return host == p
	})
}

// validHostPattern tells if s is a host name, or "*." or "**." and a domain
// of two or more labels. It has no scheme, no port and no path.
func validHostPattern(s string) bool {
	name := s
	for _, p := range []string{"**.", "*."} {
		if rest, ok := strings.CutPrefix(s, p); ok {
			if name = rest; !strings.Contains(name, ".") {
				return false
			}
			break
		}
	}
	if name == "" || len(name) > 253 {
		return false
	}
	for _, l := range strings.Split(name, ".") {
		if l == "" || len(l) > 63 || strings.Trim(strings.ToLower(l), "abcdefghijklmnopqrstuvwxyz0123456789-_") != "" {
			return false
		}
	}
	return true
}

// validBinding tells if s is a binding name of credentials.rate_limits:
// AnyBinding, or an optional "kit:" or "mcp:" and a name of letters,
// digits, ".", "_" and "-" that starts with a letter or a digit. The whole
// name has at most MaxBindingName characters.
func validBinding(s string) bool {
	if s == AnyBinding {
		return true
	}
	if len(s) > MaxBindingName {
		return false
	}
	name := s
	for _, p := range []string{"kit:", "mcp:"} {
		if rest, ok := strings.CutPrefix(s, p); ok {
			name = rest
			break
		}
	}
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case (c == '.' || c == '_' || c == '-') && i > 0:
		default:
			return false
		}
	}
	return true
}

// validate checks the credential_helpers keys.
func (h CredentialHelpers) validate() error {
	if len(h.Dirs) > MaxHelperDirs {
		return fmt.Errorf("credential_helpers.dirs has %d folders; the limit is %d", len(h.Dirs), MaxHelperDirs)
	}
	for i, d := range h.Dirs {
		if !filepath.IsAbs(d) {
			return fmt.Errorf("credential_helpers.dirs[%d] must be an absolute path, not %q; the daemon does not expand ~ or variables", i, shortText(d))
		}
	}
	if d := h.Timeout.D(); d < MinHelperTimeout || d > MaxHelperTimeout {
		return fmt.Errorf("credential_helpers.timeout must be from %s to %s, not %s", MinHelperTimeout, MaxHelperTimeout, d)
	}
	if t := h.CacheTTL; t != nil && *t != 0 && (t.D() < MinHelperCacheTTL || t.D() > MaxHelperCacheTTL) {
		return fmt.Errorf("credential_helpers.cache_ttl must be 0 or from %s to %s, not %s", MinHelperCacheTTL, MaxHelperCacheTTL, t.D())
	}
	if len(h.PassEnv) > MaxHelperPassEnv {
		return fmt.Errorf("credential_helpers.pass_env has %d names; the limit is %d", len(h.PassEnv), MaxHelperPassEnv)
	}
	for i, n := range h.PassEnv {
		if !validEnvName(n) {
			return fmt.Errorf("credential_helpers.pass_env[%d] must be a variable name of letters, digits and \"_\" that does not start with a digit, not %q", i, shortText(n))
		}
	}
	return h.validateCommands()
}

// validateCommands checks credential_helpers.commands. The errors do not
// hold the arguments, because an argument can be private.
func (h CredentialHelpers) validateCommands() error {
	if len(h.Commands) > MaxHelperCommands {
		return fmt.Errorf("credential_helpers.commands has %d commands; the limit is %d", len(h.Commands), MaxHelperCommands)
	}
	for _, k := range slices.Sorted(maps.Keys(h.Commands)) {
		argv := h.Commands[k]
		switch {
		case !validCommandKey(k):
			return fmt.Errorf("credential_helpers.commands: the key %q must have 1 to 64 letters, digits, \"-\", \"_\" and \".\"", shortText(k))
		case len(argv) == 0:
			return fmt.Errorf("credential_helpers.commands.%s is empty; give the program and its arguments as a list, for example [/usr/bin/gh, auth, token]", k)
		case len(argv) > MaxHelperArgs:
			return fmt.Errorf("credential_helpers.commands.%s has %d items; the limit is %d", k, len(argv), MaxHelperArgs)
		case !filepath.IsAbs(argv[0]):
			return fmt.Errorf("credential_helpers.commands.%s must start with the absolute path of a program, not %q; the daemon runs it with no shell and does not search PATH", k, shortText(argv[0]))
		case slices.ContainsFunc(argv, func(s string) bool { return strings.ContainsRune(s, 0) }):
			return fmt.Errorf("credential_helpers.commands.%s has an item with a NUL character", k)
		}
	}
	return nil
}

// validCommandKey tells if s is a key of credential_helpers.commands.
func validCommandKey(s string) bool {
	return s != "" && len(s) <= 64 && !strings.ContainsFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.')
	})
}

// validate checks the drivers keys. The error does not hold the
// arguments of a plug-in.
func (d Drivers) validate() error {
	if len(d.Plugins) > MaxDriverPlugins {
		return fmt.Errorf("drivers.plugins has %d plug-ins; the limit is %d", len(d.Plugins), MaxDriverPlugins)
	}
	names := make(map[string]bool, len(d.Plugins))
	for i, p := range d.Plugins {
		switch {
		case !validPluginName(p.Name):
			return fmt.Errorf("drivers.plugins[%d]: name must be 1 to 32 lower case letters, digits and \"-\", and start with a letter, not %q", i, shortText(p.Name))
		case slices.Contains(builtinBackends, p.Name) || slices.Contains(backendAliases, p.Name):
			return fmt.Errorf("drivers.plugins[%d]: %q is the name of a built-in backend; give the plug-in another name", i, p.Name)
		case names[p.Name]:
			return fmt.Errorf("drivers.plugins[%d]: the name %q is also the name of an earlier plug-in; give each plug-in a different name", i, p.Name)
		case !filepath.IsAbs(p.Path):
			return fmt.Errorf("drivers.plugins[%d]: path must be the absolute path of the program, not %q; the daemon does not expand ~ or variables", i, shortText(p.Path))
		case !validSHA256(p.SHA256):
			return fmt.Errorf("drivers.plugins[%d]: sha256 must be the SHA-256 digest of the program as 64 hex digits", i)
		case len(p.Args) > MaxPluginArgs:
			return fmt.Errorf("drivers.plugins[%d]: args has %d arguments; the limit is %d", i, len(p.Args), MaxPluginArgs)
		}
		for j, a := range p.Args {
			if len(a) > maxPluginArg || strings.IndexByte(a, 0) >= 0 {
				return fmt.Errorf("drivers.plugins[%d]: args[%d] has a NUL byte or more than %d bytes", i, j, maxPluginArg)
			}
		}
		names[p.Name] = true
	}
	return nil
}

// checkAbsPaths returns an error for the first path that is set and not
// absolute.
func checkAbsPaths(paths []struct{ key, path string }) error {
	for _, p := range paths {
		if p.path != "" && !filepath.IsAbs(p.path) {
			return fmt.Errorf("%s must be an absolute path, not %q; the daemon does not expand ~ or variables", p.key, shortText(p.path))
		}
	}
	return nil
}

// checkHostPort checks an address host:port. The host is an IP address or
// a DNS name; with emptyHost, it can also be empty. The port is a number
// from 1 to 65535. The error text starts with a verb, so that the caller
// can put the key in front of it.
func checkHostPort(s string, emptyHost bool) error {
	host, port, err := net.SplitHostPort(s)
	if err != nil {
		return fmt.Errorf("must be host:port, not %q", shortText(s))
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return fmt.Errorf("must have a port from 1 to 65535, not %q", shortText(port))
	}
	if host == "" {
		if emptyHost {
			return nil
		}
		return fmt.Errorf("must have a host, not %q", shortText(s))
	}
	if _, err := netip.ParseAddr(host); err == nil || validDNSName(host) {
		return nil
	}
	return fmt.Errorf("must have an IP address or a DNS name as the host, not %q", shortText(host))
}

// validDNSName tells if s is a DNS name: labels of 1 to 63 letters, digits
// and "-" that do not start or end with "-", separated by dots, with at
// most 253 characters. The last label is not all digits, so that a bad IP
// address is not a DNS name.
func validDNSName(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	labels := strings.Split(s, ".")
	for _, l := range labels {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	return strings.Trim(labels[len(labels)-1], "0123456789") != ""
}

// validSinkName tells if s is the name of an event sink: 1 to 32 lower
// case letters, digits and "-".
func validSinkName(s string) bool {
	if s == "" || len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			return false
		}
	}
	return true
}

// validPluginName tells if s is the name of a driver plug-in: 1 to 32
// lower case letters, digits and "-", and the first character is a
// letter.
func validPluginName(s string) bool {
	return validSinkName(s) && s[0] >= 'a' && s[0] <= 'z'
}

// validEventType tells if s has the form of an event type, for example
// "network.decision" or "alert": at most 64 lower case letters and digits
// in parts that ".", "_" or "-" separate, and the first character is a
// letter.
func validEventType(s string) bool {
	if s == "" || len(s) > maxEventType || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	sep := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			sep = false
		case c == '.' || c == '_' || c == '-':
			if sep {
				return false
			}
			sep = true
		default:
			return false
		}
	}
	return !sep
}

// validEnvName tells if s is a portable variable name: letters, digits
// and "_", and the first character is not a digit.
func validEnvName(s string) bool {
	if s == "" || len(s) > maxEnvName || s[0] >= '0' && s[0] <= '9' {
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

// validSHA256 tells if s is a SHA-256 digest as 64 hex digits.
func validSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// shortText cuts a value of the settings file for an error message, at
// most 64 bytes and not in the middle of a UTF-8 character. The callers
// quote the result with %q, so each byte gives at most 4 bytes of the
// message.
func shortText(s string) string {
	const max = 64
	if len(s) <= max {
		return s
	}
	n := max
	for n > max-utf8.UTFMax && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "..."
}

// BaseImage returns the reference of templates.base_image, or of the
// default base image of the build when it is not set.
func (s Settings) BaseImage() string { return officialtemplates.BaseImage(s.Templates.BaseImage) }

// builtinBackends are the names of the built-in backends: the values of
// the backend key that need no plug-in.
var builtinBackends = []string{"auto", "gvisor", "libkrun", "vz", "microvm", "openvmm"}

// backendAliases are other names of built-in backends that a create
// request accepts: krun is libkrun. A driver plug-in cannot have such a
// name, because the create would select the built-in backend.
var backendAliases = []string{"krun"}

// backendNames are the values of the backend key, for error messages.
const backendNames = "auto, gvisor, libkrun, vz, microvm or openvmm"

// validateBackend checks a value of the backend key: a built-in backend
// or the name of a driver plug-in of plugins (drivers.plugins).
func validateBackend(b string, plugins []DriverPlugin) error {
	switch b {
	case "", "auto", "gvisor", "libkrun", "vz", "microvm", "openvmm":
		return nil
	}
	names := make([]string, 0, len(plugins))
	for _, p := range plugins {
		if p.Name == b {
			return nil
		}
		if validPluginName(p.Name) {
			names = append(names, p.Name)
		}
	}
	if len(names) == 0 {
		return fmt.Errorf("unknown backend %q; use %s", shortText(b), backendNames)
	}
	return fmt.Errorf("unknown backend %q; use %s, or a driver plug-in of drivers.plugins: %s", shortText(b), backendNames, strings.Join(names, ", "))
}

// validateResources checks the resources key.
func validateResources(r Resources) error {
	if r.CPUs < 0 || r.Memory < 0 || r.Disk < 0 {
		return errors.New("resources must not be negative")
	}
	return nil
}

// ParseUpstreamProxy checks network.upstream_proxy and returns its URL. The
// scheme must be one of ProxySchemes. The error does not hold the value,
// because the value can hold a password.
func ParseUpstreamProxy(s string) (*url.URL, error) {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return nil, errors.New("network.upstream_proxy is not a valid URL; use for example http://proxy.example.com:3128")
	}
	if !ValidProxyScheme(u.Scheme) {
		return nil, fmt.Errorf("network.upstream_proxy must start with http://, https:// or socks5h://, not %s://", u.Scheme)
	}
	if u.User != nil && IsSOCKS(u) {
		// The lengths of the user name and the password have one byte in
		// the protocol (RFC 1929).
		pw, _ := u.User.Password()
		if n := len(u.User.Username()); n == 0 || n > 255 || len(pw) == 0 || len(pw) > 255 {
			return nil, errors.New("network.upstream_proxy: a SOCKS proxy needs a user name and a password of 1 to 255 bytes, or neither of them")
		}
	}
	return u, nil
}

// ValidProxyScheme tells if the daemon can use a proxy with the URL scheme s.
// socks5 and socks5h mean the same: the proxy gets the name of the host.
func ValidProxyScheme(s string) bool {
	return s == "http" || s == "https" || s == "socks5" || s == "socks5h"
}

// IsSOCKS tells if u is the URL of a SOCKS proxy.
func IsSOCKS(u *url.URL) bool { return u != nil && (u.Scheme == "socks5" || u.Scheme == "socks5h") }

// MaxNoProxy is the largest number of entries of network.no_proxy.
const MaxNoProxy = 256

// validateNoProxy checks network.no_proxy. The library that reads the
// entries ignores a bad one, and the user then sees only a connection that
// fails.
func validateNoProxy(list []string) error {
	if len(list) > MaxNoProxy {
		return fmt.Errorf("network.no_proxy has %d entries; the limit is %d", len(list), MaxNoProxy)
	}
	for i, e := range list {
		bad := func(format string, args ...any) error {
			return fmt.Errorf("network.no_proxy[%d]: %q "+format, append([]any{i, shortText(e)}, args...)...)
		}
		switch {
		case strings.TrimSpace(e) == "":
			return fmt.Errorf("network.no_proxy[%d] is empty", i)
		case strings.Contains(e, ","):
			return bad("has a comma; give each host as its own entry")
		case strings.Contains(e, "://"):
			return bad("is a URL; give only the host, for example intranet.example.com")
		case strings.ContainsFunc(e, func(r rune) bool { return r <= ' ' || r == 0x7f }):
			return bad("has a space")
		case e == "*":
			continue
		}
		if strings.Contains(e, "/") {
			if _, err := netip.ParsePrefix(e); err != nil {
				return bad("is not a block of addresses, for example 10.0.0.0/8, and not a host")
			}
			continue
		}
		if strings.HasPrefix(e, ":") && !strings.HasPrefix(e, "::") {
			return bad("has no host; use for example intranet.example.com:8443")
		}
		// The library knows a "*" only as the full first label.
		if strings.Contains(strings.TrimPrefix(e, "*."), "*") {
			return bad(`has a "*" in the wrong place; use for example *.example.com`)
		}
	}
	return nil
}

// Duration is a time.Duration that YAML reads from text such as "30s".
type Duration time.Duration

// maxDurationSeconds is the largest number of seconds that a
// time.Duration can hold.
const maxDurationSeconds = int64(1<<63-1) / int64(time.Second)

// D returns the time.Duration.
func (d Duration) D() time.Duration { return time.Duration(d) }

// UnmarshalYAML reads "30s", "2m" or a number of seconds.
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	var s string
	if err := n.Decode(&s); err != nil {
		return err
	}
	if v, err := strconv.ParseInt(s, 10, 64); err == nil {
		// A number of seconds that a time.Duration cannot hold would
		// wrap around to another value, which can be in the range of the
		// key.
		if v > maxDurationSeconds || v < -maxDurationSeconds {
			return atLine(n, fmt.Errorf("bad duration %q: use at most %d seconds", shortText(s), maxDurationSeconds))
		}
		*d = Duration(time.Duration(v) * time.Second)
		return nil
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return atLine(n, fmt.Errorf("bad duration %q; use for example 30s, 2m or 1h", shortText(s)))
	}
	*d = Duration(v)
	return nil
}

// MarshalYAML writes the duration as text.
func (d Duration) MarshalYAML() (any, error) { return time.Duration(d).String(), nil }

// ByteSize is a number of bytes that YAML reads from text such as "4GiB",
// "512m" or "8g".
type ByteSize int64

// UnmarshalYAML reads a size.
func (b *ByteSize) UnmarshalYAML(n *yaml.Node) error {
	var s string
	if err := n.Decode(&s); err != nil {
		return err
	}
	v, err := ParseByteSize(s)
	if err != nil {
		return atLine(n, fmt.Errorf("%w; use for example 512MiB or 4GiB", err))
	}
	*b = ByteSize(v)
	return nil
}

// atLine adds the line of a value to its error, because the YAML package adds
// it only to its own errors.
func atLine(n *yaml.Node, err error) error {
	if err == nil || n.Line == 0 {
		return err
	}
	return fmt.Errorf("line %d: %w", n.Line, err)
}

// MarshalYAML writes the size in bytes.
func (b ByteSize) MarshalYAML() (any, error) { return int64(b), nil }

// formatSize writes a size with the largest unit of 1024 that divides it,
// for example "4GiB" or "1536KiB". ParseByteSize reads the result. A size
// that no unit divides stays a number of bytes.
func formatSize(v int64) string {
	if v != 0 {
		for _, u := range []struct {
			suffix string
			size   int64
		}{{"TiB", 1 << 40}, {"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10}} {
			if v%u.size == 0 {
				return strconv.FormatInt(v/u.size, 10) + u.suffix
			}
		}
	}
	return strconv.FormatInt(v, 10)
}

// ParseByteSize reads "1024", "512k", "512m", "4g", "4GiB", "4GB" or "1t".
// All units are powers of 1024.
func ParseByteSize(s string) (int64, error) {
	t := strings.TrimSpace(strings.ToLower(s))
	t = strings.TrimSuffix(strings.TrimSuffix(t, "ib"), "b")
	mult := int64(1)
	if t != "" {
		switch t[len(t)-1] {
		case 'k':
			mult = 1 << 10
		case 'm':
			mult = 1 << 20
		case 'g':
			mult = 1 << 30
		case 't':
			mult = 1 << 40
		}
		if mult != 1 {
			t = t[:len(t)-1]
		}
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("bad size %q", s)
	}
	return int64(v * float64(mult)), nil
}

// validateAgentConfig checks a value of Settings.AgentConfig.
func validateAgentConfig(v string) error {
	switch v {
	case "", AgentConfigShare, AgentConfigOff:
		return nil
	}
	return fmt.Errorf("agent_config must be %s or %s, not %q", AgentConfigShare, AgentConfigOff, v)
}
