package move

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// Manifest is the first member of a bundle. Its JSON form is the schema
// SandboxBundleManifest of the API, so that a client can send it to
// checkSandboxImport as it is.
//
// The manifest has the names of the secrets of the sandbox, never their
// values. ParseManifest checks the structure, the enumerations and the
// sizes. The manager checks the sandbox name, the labels, the ports, the
// rules and the paths with its own rules before it uses them.
type Manifest struct {
	// Format is always Format.
	Format  string  `json:"format"`
	Source  Source  `json:"source"`
	Sandbox Sandbox `json:"sandbox"`
	// Services are the names of the credential services of the sandbox.
	Services []string `json:"services,omitempty"`
	// CustomSecrets are the names of the global custom secrets that the
	// sandbox uses.
	CustomSecrets []string `json:"custom_secrets,omitempty"`
	// SandboxSecrets are the names of the secrets in the scope of the
	// sandbox.
	SandboxSecrets []string `json:"sandbox_secrets,omitempty"`
	// Rules are the policy rules in the scope of the sandbox.
	Rules []Rule `json:"rules,omitempty"`
	Disk  Disk   `json:"disk"`
	// TemplateBytes is the sum of the sizes of the blobs of the template.
	// A bundle can have template blobs of at most this size.
	TemplateBytes int64 `json:"template_bytes,omitempty"`
	// DockerData is true when the disk has Docker data of the sandbox.
	DockerData bool `json:"docker_data,omitempty"`
	// ReviewChanges is the number of changes of a sandbox in review mode
	// that are not applied.
	ReviewChanges int `json:"review_changes,omitempty"`
	// ReviewPrune are the entries of the review overlay on the disk image
	// that the user applied or discarded on the source, and that the
	// source did not remove yet. The first start on the target removes
	// them. Only the manifest of a bundle with a disk image has them. The
	// manifest of the export check has no such list, so it is not in the
	// schema of the API.
	ReviewPrune []guestproto.ReviewPrune `json:"review_prune,omitempty"`
	Extensions  *Extensions              `json:"extensions,omitempty"`
}

// Source is the daemon that made the bundle.
type Source struct {
	DaemonID string `json:"daemon_id"`
	Version  string `json:"version"`
	OS       string `json:"os"`
	Arch     string `json:"arch"`
	Backend  string `json:"backend"`
}

// Sandbox holds the settings of the sandbox.
type Sandbox struct {
	Name  string `json:"name"`
	Agent string `json:"agent"`
	// Mode is the workspace mode: direct, mountless, clone or review.
	Mode string `json:"mode"`
	// Workspace is the workspace on the source host.
	Workspace string            `json:"workspace,omitempty"`
	Mounts    []Mount           `json:"mounts,omitempty"`
	Shadows   []string          `json:"shadows,omitempty"`
	Workdir   string            `json:"workdir,omitempty"`
	Template  TemplateRef       `json:"template"`
	Resources Resources         `json:"resources"`
	Labels    map[string]string `json:"labels,omitempty"`
	// Accounts gives the account of each credential service that does not
	// use the global secret. The secrets never move.
	Accounts  map[string]string `json:"accounts,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	AgentArgs []string          `json:"agent_args,omitempty"`
	SSHAgent  *SSHAgent         `json:"ssh_agent,omitempty"`
	Ports     []Port            `json:"ports,omitempty"`
	CreatedAt time.Time         `json:"created_at"`
	// ShadowFiles are the items of Shadows that are files. The others are
	// folders. An old daemon does not know this field.
	ShadowFiles []string `json:"shadow_files,omitempty"`
	// Display is the screen size of the virtual display, or nil for a
	// sandbox with no display. The manager checks the size.
	Display *Display `json:"display,omitempty"`
	// StartDir is the guest folder where the agent starts, when it is not
	// Workdir. The manager checks the path.
	StartDir string `json:"start_dir,omitempty"`
	// ShadowDirs are the guest paths of the folders shadow/<n> on the disk,
	// by n, when they do not have the order of Shadows. A path that is not
	// in Shadows is a folder that the user removed from the sandbox.
	ShadowDirs []string `json:"shadow_dirs,omitempty"`
	// RestartPolicy and IdleTimeoutSeconds tell when the daemon starts and
	// stops the sandbox. The manager checks them.
	RestartPolicy      string `json:"restart_policy,omitempty"`
	IdleTimeoutSeconds int64  `json:"idle_timeout_seconds,omitempty"`
}

// Display is the virtual display of the sandbox.
type Display struct {
	Width  int `json:"width"`
	Height int `json:"height"`
}

// Mount is an extra mount of the sandbox.
type Mount struct {
	// Source is the folder on the source host.
	Source      string `json:"source"`
	Destination string `json:"destination"`
	ReadOnly    bool   `json:"read_only,omitempty"`
	// Review is true for the read-only lower layer of the review overlay.
	Review bool `json:"review,omitempty"`
}

// TemplateRef is the template of the sandbox.
type TemplateRef struct {
	Ref string `json:"ref"`
	// Digest is the manifest digest, "sha256:...".
	Digest string `json:"digest,omitempty"`
}

// Resources are the resources of the sandbox.
type Resources struct {
	CPUs        int   `json:"cpus,omitempty"`
	MemoryBytes int64 `json:"memory_bytes,omitempty"`
	DiskBytes   int64 `json:"disk_bytes,omitempty"`
}

// SSHAgent holds the SSH agent forwarding of the sandbox.
type SSHAgent struct {
	Enabled bool     `json:"enabled,omitempty"`
	Keys    []string `json:"keys,omitempty"`
	// Confirm nil means true.
	Confirm *bool `json:"confirm,omitempty"`
}

// Port is a published port of the sandbox.
type Port struct {
	HostIP    string `json:"host_ip,omitempty"`
	HostPort  int    `json:"host_port"`
	GuestPort int    `json:"guest_port"`
	Protocol  string `json:"protocol,omitempty"`
}

// Rule is a policy rule in the scope of the sandbox.
type Rule struct {
	ID       string `json:"id"`
	Decision string `json:"decision"`
	Kind     string `json:"kind"`
	// Hosts is empty for the kind group.
	Hosts []string `json:"hosts"`
	// Groups are the names of the groups of hosts, for the kind group.
	Groups  []string `json:"groups,omitempty"`
	Methods []string `json:"methods,omitempty"`
	Paths   []string `json:"paths,omitempty"`
	Sandbox string   `json:"sandbox,omitempty"`
	Source  string   `json:"source"`
}

// Disk describes the disk of the sandbox.
type Disk struct {
	// Formats are the forms of the disk that the source can export:
	// DiskFormatLayer, DiskFormatImage or both. A bundle has at most one
	// of these forms.
	Formats []string `json:"formats"`
	// LayerBytes is the size of the layer that an export in the form
	// DiskFormatLayer makes, as the source estimates it. The Reader does
	// not compare it with the stream.
	LayerBytes int64 `json:"layer_bytes"`
	// ImageBytes is the length of the disk image: the size of the disk
	// that the guest sees. It is set when Formats has DiskFormatImage.
	// It is a multiple of ExtentAlign and at most MaxDiskBytes. The
	// extents carry only the blocks that can hold data, so the stream is
	// usually much smaller.
	ImageBytes int64 `json:"image_bytes,omitempty"`
}

// Has tells if the disk has the form format.
func (d Disk) Has(format string) bool { return slices.Contains(d.Formats, format) }

// Extensions hold data of other features of the sandbox.
type Extensions struct {
	Kit   *KitExtension   `json:"kit,omitempty"`
	Agent *AgentExtension `json:"agent,omitempty"`
	// Access is set for a sandbox that has less access than the default. It
	// is an extension and not a field of Sandbox, because an earlier version
	// of Sandpit ignores a field that it does not know, but refuses such an
	// extension. So a move never gives a sandbox more access.
	Access *AccessExtension `json:"access,omitempty"`
	// Unknown holds the names of the extensions that this version of
	// Sandpit does not know, in sorted order. ParseManifest fills it, so
	// that the manager can refuse the import. Each name has 1 to 64 of
	// the characters a to z, 0 to 9, ".", "_" and "-". EncodeManifest
	// refuses a manifest with unknown extensions.
	Unknown []string `json:"-"`
}

// AccessExtension holds the limits of the sandbox from its create request.
type AccessExtension struct {
	// NoCredentials: the sandbox gets no credentials of the host.
	NoCredentials bool `json:"no_credentials,omitempty"`
	// NoMCP: the sandbox has no MCP gateway.
	NoMCP bool `json:"no_mcp,omitempty"`
}

// KitExtension holds the kits of the sandbox. The target daemon needs a
// grant for them.
type KitExtension struct {
	Refs []KitRef `json:"refs"`
	// Lock is the lock of the kit composition, as JSON text. It holds the
	// argument values of the kits: never put it in a log or an error.
	Lock string `json:"lock"`
	// SurfaceSHA256 is the SHA-256 of the permission surface.
	SurfaceSHA256 string `json:"surface_sha256,omitempty"`
	// Rejected are the optional capability types that the user turned
	// off on the source, at most MaxKitRejected of them.
	Rejected []string `json:"rejected,omitempty"`
	// Phase is the kit phase of the sandbox on the source: "install",
	// "runtime", or empty before the first install.
	Phase string `json:"phase,omitempty"`
}

// AgentExtension holds the settings of the agent that an older version of
// Sandpit must not ignore: the agent would then send the prompts and the
// code to another service, or work with no permission prompts.
type AgentExtension struct {
	// FileSHA256 is the digest of the agent file that the sandbox was made
	// with, or empty for a built-in agent that no file changed. The bundle
	// does not have the file: the user of the target host decides what an
	// agent gets there.
	FileSHA256 string `json:"file_sha256,omitempty"`
	// Model is the model server of the agent, or nil for the model service
	// of the agent.
	Model *ModelServer `json:"model,omitempty"`
	// Ask is true when the agent keeps its permission prompts.
	Ask bool `json:"ask,omitempty"`
}

// ModelServer is the model server of an agent. The manager checks the
// values.
type ModelServer struct {
	Provider string `json:"provider"`
	Name     string `json:"name"`
	// BaseURL is the URL of the server as a program on the source host uses
	// it. localhost is then the target host.
	BaseURL       string `json:"base_url"`
	ContextWindow int    `json:"context_window,omitempty"`
}

// MaxKitRejected is the largest number of types in KitExtension.Rejected.
const MaxKitRejected = 128

// KitRef is a kit reference and the arguments of the kit.
type KitRef struct {
	Ref  string            `json:"ref"`
	Args map[string]string `json:"args,omitempty"`
}

// UnmarshalJSON decodes the extensions and records the names of the
// extensions that it does not know.
func (e *Extensions) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*e = Extensions{}
	for k, v := range raw {
		switch k {
		case "kit":
			var kit *KitExtension
			if err := json.Unmarshal(v, &kit); err != nil {
				return err
			}
			e.Kit = kit
		case "access":
			var access *AccessExtension
			if err := json.Unmarshal(v, &access); err != nil {
				return err
			}
			e.Access = access
		case "agent":
			if err := json.Unmarshal(v, &e.Agent); err != nil {
				return err
			}
		default:
			e.Unknown = append(e.Unknown, k)
		}
	}
	slices.Sort(e.Unknown)
	return nil
}

// ParseManifest parses and checks the JSON of a manifest. It accepts at
// most MaxManifest bytes, and it ignores fields that it does not know. The
// error matches ErrFormat or ErrLimit.
func ParseManifest(data []byte) (*Manifest, error) {
	if len(data) > MaxManifest {
		return nil, fmt.Errorf("the manifest has more than %d bytes: %w", MaxManifest, ErrLimit)
	}
	var m Manifest
	if err := decodeJSON(data, &m); err != nil {
		return nil, fmt.Errorf("%w: the manifest is not valid JSON: %s", ErrFormat, jsonProblem(err))
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// EncodeManifest checks m and returns its JSON. The error matches
// ErrFormat or ErrLimit.
func EncodeManifest(m *Manifest) ([]byte, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	if m.Extensions != nil && len(m.Extensions.Unknown) > 0 {
		return nil, fmt.Errorf("%w: the manifest has extensions that this version of Sandpit cannot write", ErrFormat)
	}
	data, err := json.Marshal(m)
	if err != nil {
		return nil, fmt.Errorf("%w: encode the manifest: %v", ErrFormat, err)
	}
	if len(data) > MaxManifest {
		return nil, fmt.Errorf("the manifest has more than %d bytes: %w", MaxManifest, ErrLimit)
	}
	return data, nil
}

// errTrailing tells that a JSON document has data after its value.
var errTrailing = errors.New("data after the JSON value")

// decodeJSON decodes one JSON value and refuses data after it.
func decodeJSON(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errTrailing
	}
	return nil
}

// jsonProblem describes a JSON error without the data of the document.
func jsonProblem(err error) string {
	var syn *json.SyntaxError
	var typ *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syn):
		return fmt.Sprintf("syntax error at byte %d", syn.Offset)
	case errors.As(err, &typ) && typ.Field != "":
		return fmt.Sprintf("the field %s has the wrong type", quote(fieldPath(typ.Field)))
	case errors.As(err, &typ):
		return "a value has the wrong type"
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		return "the JSON ends too early"
	case errors.Is(err, errTrailing):
		return "there is data after the JSON value"
	}
	return "a field has a value that is not valid"
}

// mapFields are the fields of a manifest that are maps. Their keys come
// from the document.
var mapFields = []string{"labels", "env", "args"}

// fieldPath cuts the path of a field after the name of a map, so that an
// error does not copy a key of the document.
func fieldPath(p string) string {
	parts := strings.Split(p, ".")
	for i, s := range parts {
		if slices.Contains(mapFields, s) {
			return strings.Join(parts[:i+1], ".")
		}
	}
	return p
}

// The workspace modes.
var modes = []string{"direct", "mountless", "clone", "review"}

// Validate checks the structure of m: the format, the fields that must be
// set, the enumerations and the sizes. It does not check names, labels,
// ports, rules or paths with the rules of the manager. The error matches
// ErrFormat or ErrLimit.
func (m *Manifest) Validate() error {
	if m.Format != Format {
		return fmt.Errorf("%w: the bundle has the format %s; this version of Sandpit reads %s", ErrFormat, quote(m.Format), Format)
	}
	for _, f := range []struct{ name, v string }{
		{"source.daemon_id", m.Source.DaemonID},
		{"source.version", m.Source.Version},
		{"source.os", m.Source.OS},
		{"source.arch", m.Source.Arch},
		{"source.backend", m.Source.Backend},
		{"sandbox.name", m.Sandbox.Name},
		{"sandbox.agent", m.Sandbox.Agent},
		{"sandbox.mode", m.Sandbox.Mode},
		{"sandbox.template.ref", m.Sandbox.Template.Ref},
	} {
		if f.v == "" {
			return missing(f.name)
		}
	}
	if m.Sandbox.CreatedAt.IsZero() {
		return missing("sandbox.created_at")
	}
	if !slices.Contains(modes, m.Sandbox.Mode) {
		return fmt.Errorf("%w: the workspace mode %s is not known", ErrFormat, quote(m.Sandbox.Mode))
	}
	r := m.Sandbox.Resources
	if r.CPUs < 0 || r.MemoryBytes < 0 || r.DiskBytes < 0 {
		return fmt.Errorf("%w: a resource of the sandbox is negative", ErrFormat)
	}
	for i, mt := range m.Sandbox.Mounts {
		if mt.Source == "" || mt.Destination == "" {
			return fmt.Errorf("%w: the mount number %d has no source or no destination", ErrFormat, i+1)
		}
	}
	for i, p := range m.Sandbox.Ports {
		if p.HostPort < 1 || p.HostPort > 65535 || p.GuestPort < 1 || p.GuestPort > 65535 {
			return fmt.Errorf("%w: the port number %d has a port outside 1 to 65535", ErrFormat, i+1)
		}
		if p.Protocol != "" && p.Protocol != "tcp" {
			return fmt.Errorf("%w: the port number %d has the protocol %s; only tcp is known", ErrFormat, i+1, quote(p.Protocol))
		}
	}
	for i, rl := range m.Rules {
		if rl.Decision != "allow" && rl.Decision != "deny" {
			return fmt.Errorf("%w: the rule number %d has the decision %s", ErrFormat, i+1, quote(rl.Decision))
		}
		if rl.Kind == "group" {
			if len(rl.Groups) == 0 {
				return fmt.Errorf("%w: the rule number %d has no groups", ErrFormat, i+1)
			}
			if len(rl.Hosts) > 0 {
				return fmt.Errorf("%w: the rule number %d has groups and hosts", ErrFormat, i+1)
			}
			continue
		}
		if len(rl.Groups) > 0 {
			return fmt.Errorf("%w: the rule number %d has groups and not the kind group", ErrFormat, i+1)
		}
		if rl.Kind != "network" && rl.Kind != "http" {
			return fmt.Errorf("%w: the rule number %d has the kind %s", ErrFormat, i+1, quote(rl.Kind))
		}
		if len(rl.Hosts) == 0 {
			return fmt.Errorf("%w: the rule number %d has no hosts", ErrFormat, i+1)
		}
	}
	if err := m.Disk.validate(); err != nil {
		return err
	}
	if m.TemplateBytes < 0 {
		return fmt.Errorf("%w: template_bytes is negative", ErrFormat)
	}
	if m.ReviewChanges < 0 {
		return fmt.Errorf("%w: review_changes is negative", ErrFormat)
	}
	for i, p := range m.ReviewPrune {
		if err := guestproto.CheckReviewPrune(p); err != nil {
			return fmt.Errorf("%w: the review_prune item number %d is not valid: %v", ErrFormat, i+1, err)
		}
	}
	if e := m.Extensions; e != nil {
		for _, n := range e.Unknown {
			if !extensionName(n) {
				return fmt.Errorf("%w: the manifest has an extension with a name that is not valid", ErrFormat)
			}
		}
		if e.Kit != nil {
			if len(e.Kit.Refs) == 0 {
				return fmt.Errorf("%w: the kit extension has no kits", ErrFormat)
			}
			for i, k := range e.Kit.Refs {
				if k.Ref == "" {
					return fmt.Errorf("%w: the kit number %d has no reference", ErrFormat, i+1)
				}
			}
			if n := len(e.Kit.Rejected); n > MaxKitRejected {
				return fmt.Errorf("the kit extension turns off %d capability types: %w", n, ErrLimit)
			}
		}
		if e.Agent != nil && e.Agent.Model != nil {
			if ms := e.Agent.Model; ms.Provider == "" || ms.Name == "" || ms.BaseURL == "" {
				return fmt.Errorf("%w: the model server of the manifest has no provider, no model or no URL", ErrFormat)
			}
		}
	}
	return m.checkText()
}

// missing returns the error for a field that must be set.
func missing(field string) error {
	return fmt.Errorf("%w: the manifest has no %s", ErrFormat, field)
}

// validate checks the disk forms and sizes.
func (d Disk) validate() error {
	if len(d.Formats) == 0 {
		return missing("disk.formats")
	}
	for i, f := range d.Formats {
		if f != DiskFormatLayer && f != DiskFormatImage {
			return fmt.Errorf("%w: the disk form %s is not known", ErrFormat, quote(f))
		}
		if slices.Contains(d.Formats[:i], f) {
			return fmt.Errorf("%w: the disk form %s is in the list two times", ErrFormat, f)
		}
	}
	if d.LayerBytes < 0 || d.ImageBytes < 0 {
		return fmt.Errorf("%w: a size of the disk is negative", ErrFormat)
	}
	if d.ImageBytes > MaxDiskBytes {
		return fmt.Errorf("the disk image has more than %d bytes: %w", MaxDiskBytes, ErrLimit)
	}
	if d.Has(DiskFormatImage) && (d.ImageBytes == 0 || d.ImageBytes%ExtentAlign != 0) {
		return fmt.Errorf("%w: the disk image size %d is not a multiple of %d bytes", ErrFormat, d.ImageBytes, ExtentAlign)
	}
	return nil
}

// extensionName tells if n is a valid extension name.
func extensionName(n string) bool {
	if n == "" || len(n) > 64 {
		return false
	}
	for i := 0; i < len(n); i++ {
		c := n[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// checkText refuses a NUL byte in each text of the manifest. JSON can hold
// a NUL byte as "\u0000", but no name, path, label or argument can.
func (m *Manifest) checkText() error {
	bad := ""
	str := func(field, s string) {
		if bad == "" && strings.IndexByte(s, 0) >= 0 {
			bad = field
		}
	}
	list := func(field string, l []string) {
		for _, s := range l {
			str(field, s)
		}
	}
	dict := func(field string, d map[string]string) {
		for k, v := range d {
			str(field, k)
			str(field, v)
		}
	}
	str("source", m.Source.DaemonID+m.Source.Version+m.Source.OS+m.Source.Arch+m.Source.Backend)
	sb := &m.Sandbox
	str("sandbox", sb.Name+sb.Agent+sb.Mode+sb.Workspace+sb.Workdir+sb.StartDir+sb.Template.Ref+sb.Template.Digest+sb.RestartPolicy)
	for _, mt := range sb.Mounts {
		str("sandbox.mounts", mt.Source+mt.Destination)
	}
	list("sandbox.shadows", sb.Shadows)
	list("sandbox.shadow_files", sb.ShadowFiles)
	list("sandbox.shadow_dirs", sb.ShadowDirs)
	dict("sandbox.labels", sb.Labels)
	dict("sandbox.accounts", sb.Accounts)
	dict("sandbox.env", sb.Env)
	list("sandbox.agent_args", sb.AgentArgs)
	if sb.SSHAgent != nil {
		list("sandbox.ssh_agent.keys", sb.SSHAgent.Keys)
	}
	for _, p := range sb.Ports {
		str("sandbox.ports", p.HostIP+p.Protocol)
	}
	list("services", m.Services)
	list("custom_secrets", m.CustomSecrets)
	list("sandbox_secrets", m.SandboxSecrets)
	for _, rl := range m.Rules {
		str("rules", rl.ID+rl.Decision+rl.Kind+rl.Sandbox+rl.Source)
		list("rules", rl.Hosts)
		list("rules", rl.Groups)
		list("rules", rl.Methods)
		list("rules", rl.Paths)
	}
	list("disk.formats", m.Disk.Formats)
	if e := m.Extensions; e != nil && e.Kit != nil {
		str("extensions.kit", e.Kit.Lock+e.Kit.SurfaceSHA256+e.Kit.Phase)
		list("extensions.kit", e.Kit.Rejected)
		for _, k := range e.Kit.Refs {
			str("extensions.kit", k.Ref)
			dict("extensions.kit", k.Args)
		}
	}
	if e := m.Extensions; e != nil && e.Agent != nil {
		str("extensions.agent", e.Agent.FileSHA256)
		if c := e.Agent.Model; c != nil {
			str("extensions.agent", c.Provider+c.Name+c.BaseURL)
		}
	}
	if bad != "" {
		return fmt.Errorf("%w: the manifest field %s has a NUL byte", ErrFormat, bad)
	}
	return nil
}
