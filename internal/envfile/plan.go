package envfile

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/internal/gitsource"
	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/internal/realpath"
	"github.com/itbm-labs/sandpit/internal/review"
	"github.com/itbm-labs/sandpit/internal/templates/imageref"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// How NewPlan found a sandbox (Item.FoundBy).
const (
	// FoundByLabels: the sandbox has the labels of the entry.
	FoundByLabels = "labels"
	// FoundByName: the sandbox has the name of the entry, and no labels
	// of an environment file.
	FoundByName = "name"
	// FoundByWorkspace: the sandbox has the workspace, the agent and the
	// mode of the entry, and no labels of an environment file.
	FoundByWorkspace = "workspace"
)

// Action is what Apply does to the sandbox of an item.
type Action string

// The actions of an item.
const (
	// ActionCreate: the sandbox does not exist.
	ActionCreate Action = "create"
	// ActionUpdate: rules, ports, secrets or MCP servers change. A
	// stopped sandbox also starts.
	ActionUpdate Action = "update"
	// ActionStart: only the start of a stopped sandbox.
	ActionStart Action = "start"
	// ActionNone: the sandbox is as the file tells.
	ActionNone Action = "none"
)

// maxLabelValue is the longest label value of the daemon.
const maxLabelValue = 512

// userHomeDir finds the home folder for "~" in a path. Tests replace it.
var userHomeDir = os.UserHomeDir

// Plan is the difference between a file and the daemon.
type Plan struct {
	// File is the environment file.
	File *File
	// Digest is the digest to keep in the TrustStore: the SHA-256 digest
	// of File.Digest and of the real host paths (with no symbolic links)
	// of the workspaces and the mount sources of all entries. An agent
	// can change a symbolic link in the folder of the file, and the file
	// stays the same. A changed link changes Digest, so that the user
	// sees the plan again.
	Digest string
	// Items has one item for each selected entry, in the order of the
	// file.
	Items []*Item
}

// Item is the plan of one entry.
type Item struct {
	// Key is the key of the entry.
	Key string
	// Spec is the entry.
	Spec *Spec
	// Request is the create request of a new sandbox, with the labels
	// LabelFile and LabelKey and start false.
	Request api.SandboxCreate
	// Sandbox is the sandbox that exists, or nil.
	Sandbox *api.Sandbox
	// FoundBy tells how NewPlan found Sandbox: FoundByLabels, FoundByName or
	// FoundByWorkspace.
	FoundBy string
	// Drift lists the create-time fields of Sandbox that differ from the
	// file. Only a new sandbox can change them.
	Drift []Drift
	// AddRules and RemoveRules are the changes of the env rules.
	AddRules    []api.PolicyRuleCreate
	RemoveRules []api.PolicyRule
	// AddPorts and RemovePorts are the changes of the published ports.
	// RemovePorts are ports that overlap a port of the file, and ports that
	// an earlier Apply published and that the file does not have (LabelPorts).
	AddPorts    []api.Port
	RemovePorts []api.Port
	// RetryPorts are published ports of the file that the daemon could not
	// open. The publish of the same port tries again.
	RetryPorts []api.Port
	// Secrets are the custom secrets that Apply defines. Apply asks for
	// each value.
	Secrets []SecretChange
	// MissingSecrets are the names in secrets.require that do not exist.
	// Apply stops for this entry until they exist.
	MissingSecrets []string
	// AddMCP are the MCP server definitions that Apply puts in the scope
	// of the sandbox, with the source env: the new ones and the ones that
	// the file changes. The daemon does not approve them.
	AddMCP []MCPChange
	// RemoveMCP are the names of the MCP server definitions with the
	// source env in the scope of the sandbox that the file does not have.
	RemoveMCP []string
	// RunSetup tells that Apply runs setup lines in the sandbox that
	// exists: the setup did not complete (LabelSetup), or RerunSetup. It
	// starts with the line at the index SetupFrom. A new sandbox always
	// runs all setup lines.
	RunSetup  bool
	SetupFrom int
	// Sensitive lists the parts of the entry that widen what the sandbox
	// can do. A caller shows them before it asks the user.
	Sensitive []string
	// Settings lists the other parts of the entry, for example the
	// template and the env variables.
	Settings []Change
	// Warnings are notes for the user, for example a sandbox with no
	// labels.
	Warnings []string

	// realPaths are the real host paths of the workspace and the mount
	// sources of Request when NewPlan made the item. Apply refuses to
	// create the sandbox when they changed.
	realPaths []string
	// mcp are the MCP server definitions of the entry, with no scope.
	mcp []mcpdef.Server
	// mcpWaiting are the names of the MCP server definitions of the file
	// in the scope of the sandbox that wait for approval and that Apply
	// does not change.
	mcpWaiting []string
	// updates tells that the daemon has api.FeatureUpdateLabels.
	updates bool
	// madePorts are the IDs (portID) of the ports of the file that an
	// earlier Apply published and that stay.
	madePorts []string
	// oldPorts tells that the sandbox has ports from before its first record
	// (partialPorts).
	oldPorts bool
}

// The reasons of an MCPChange.
const (
	MCPNew     = "new"     // the scope has no definition with the name
	MCPChanged = "changed" // the definition is not the same as in the file
)

// MCPChange is an MCP server definition that Apply puts in the scope of
// the sandbox.
type MCPChange struct {
	Name string
	// Spec is the body of the put request, with the source env.
	Spec api.McpServerSpec
	// Reason is MCPNew or MCPChanged.
	Reason string
}

// Drift is a create-time field that differs.
type Drift struct {
	// Field is the key in the file, for example "template".
	Field string
	// File is the value in the file.
	File string
	// Sandbox is the value of the sandbox.
	Sandbox string
}

// String returns the drift as one line.
func (d Drift) String() string {
	return fmt.Sprintf("%s is %s in the sandbox, and %s in the file", d.Field, d.Sandbox, d.File)
}

// The reasons of a SecretChange.
const (
	SecretNew     = "new"      // the scope has no secret with the name
	SecretChanged = "changed"  // the host or the guest variables differ
	SecretNoValue = "no value" // the definition has no value
)

// SecretChange is a custom secret that Apply defines in the scope of the
// sandbox.
type SecretChange struct {
	Name string
	Spec api.CustomSecretSpec
	// Reason is SecretNew, SecretChanged or SecretNoValue.
	Reason string
}

// Hosts returns the hosts that get the value.
func (c SecretChange) Hosts() []string { return specHosts(c.Spec) }

// Change is one line of the plan of an item, for the user.
type Change struct {
	Text string
	// Sensitive is true for a change that widens what the sandbox can do.
	Sensitive bool
}

// Item returns the item of the entry key, or nil.
func (p *Plan) Item(key string) *Item {
	for _, it := range p.Items {
		if it.Key == key {
			return it
		}
	}
	return nil
}

// Name returns the name of the sandbox of the item: the name of the
// sandbox that exists, else the name of the entry. It is empty when the
// daemon selects the name at create.
func (it *Item) Name() string {
	if it.Sandbox != nil {
		return it.Sandbox.Name
	}
	return str(it.Request.Name)
}

// Creates returns the items whose sandbox Apply creates. With recreate,
// these are also the sandboxes with drift.
func (p *Plan) Creates(recreate bool) []*Item {
	var out []*Item
	for _, it := range p.Items {
		if it.Action() == ActionCreate || recreate && len(it.Drift) > 0 {
			out = append(out, it)
		}
	}
	return out
}

// Action returns what Apply does to the sandbox, with no recreate.
func (it *Item) Action() Action {
	switch {
	case it.Sandbox == nil:
		return ActionCreate
	case it.RunSetup, len(it.AddRules)+len(it.RemoveRules)+len(it.AddPorts)+len(it.RemovePorts)+len(it.RetryPorts)+len(it.Secrets)+len(it.AddMCP)+len(it.RemoveMCP) > 0:
		return ActionUpdate
	case it.Sandbox.State != api.SandboxStateRunning:
		return ActionStart
	}
	return ActionNone
}

// Changes returns the plan of the item as lines for the user.
func (it *Item) Changes() []Change {
	var out []Change
	add := func(sensitive bool, format string, args ...any) {
		out = append(out, Change{Text: fmt.Sprintf(format, args...), Sensitive: sensitive})
	}
	s := it.Spec
	if it.Sandbox == nil {
		what := "create a sandbox for the agent " + it.Request.Agent
		if n := str(it.Request.Name); n != "" {
			what += " with the name " + n
		}
		if it.Request.Workspace != nil {
			what += " in " + cleanText(*it.Request.Workspace, 1024)
		}
		if s.Mode != "" {
			what += " (mode " + s.Mode + ")"
		}
		if d := it.Request.Display; d != nil {
			what += ", with a display of " + display.Size{Width: d.Width, Height: d.Height}.String()
		}
		if len(s.Caches) > 0 {
			what += ", with the package caches of the project for " + strings.Join(s.Caches, ", ")
		}
		add(false, "%s", what)
		for _, x := range it.Sensitive {
			if strings.HasPrefix(x, "the workspace") || strings.HasPrefix(x, "the mount") ||
				strings.HasPrefix(x, "forwards") || strings.HasPrefix(x, "uses the gvisor") || strings.HasPrefix(x, "adds the kit") ||
				strings.HasPrefix(x, sensitiveModel) || strings.HasPrefix(x, sensitiveAsk) {
				add(true, "%s", x)
			}
		}
		out = append(out, it.Settings...)
	} else if it.Sandbox.State != api.SandboxStateRunning {
		add(false, "start the sandbox %s", cleanText(it.Sandbox.Name, 128))
	}
	for _, d := range it.Drift {
		add(false, "drift: %s", d)
	}
	for _, r := range it.RemoveRules {
		add(false, "remove the env rule %s: %s", cleanText(r.Id, 64), ruleText(string(r.Decision), string(r.Kind), ruleNames(r.Hosts, r.Groups), strs(r.Methods), strs(r.Paths)))
	}
	for _, r := range it.AddRules {
		add(true, "add the env rule: %s", createRuleText(r))
	}
	for _, p := range it.RemovePorts {
		add(false, "remove the published port %s", portText(p))
	}
	for _, p := range it.AddPorts {
		add(!portLoopback(p), "publish the port %s", portText(p))
	}
	for _, p := range it.RetryPorts {
		add(false, "try again to open the published port %s", portText(p))
	}
	for _, sc := range it.Secrets {
		add(true, "define the custom secret %s for %s (%s; asks for the value)", sc.Name, customText(specHosts(sc.Spec), specPlaces(sc.Spec)), sc.Reason)
	}
	for _, name := range it.MissingSecrets {
		add(true, "the required secret %s does not exist; set it first", name)
	}
	for _, name := range it.RemoveMCP {
		add(false, "remove the MCP server %s", cleanText(name, 64))
	}
	for _, m := range it.AddMCP {
		add(true, "define the MCP server %s (%s; it waits for an approval with sandpit mcp approve)", m.Name, m.Reason)
	}
	if it.Sandbox == nil {
		for _, line := range s.Setup {
			add(false, "run once in the guest: %s", planQuote(line, maxPlanLine))
		}
	} else if it.RunSetup {
		for i, line := range s.Setup[it.SetupFrom:] {
			add(false, "run the %s in the guest: %s", s.setupAt(it.SetupFrom+i), planQuote(line, maxPlanLine))
		}
	}
	return out
}

// selectSpecs returns the entries of keys in the order of the file, or all
// entries when keys is empty.
func (f *File) selectSpecs(keys []string) ([]*Spec, error) {
	var out []*Spec
	for _, k := range keys {
		if f.Lookup(k) == nil {
			return nil, fmt.Errorf("the file %s has no entry %s; the entries are %s", f.Path, quote(k, 64), strings.Join(f.Keys(), ", "))
		}
	}
	for i := range f.Sandboxes {
		s := &f.Sandboxes[i]
		if len(keys) == 0 || slices.Contains(keys, s.Key) {
			out = append(out, s)
		}
	}
	return out, nil
}

// NewPlan compares the entries keys of f with the daemon. With no keys, it
// plans all entries. It reads the sandboxes, the env rules, the ports, the
// secrets and the services, and changes nothing. It refuses an env
// variable that is a guest variable of a credential service or of a
// custom secret that exists.
func NewPlan(ctx context.Context, c *client.Client, f *File, keys []string) (*Plan, error) {
	specs, err := f.selectSpecs(keys)
	if err != nil {
		return nil, err
	}
	services, err := c.ListServices(ctx)
	if err != nil {
		return nil, err
	}
	secrets, err := c.ListSecrets(ctx)
	if err != nil {
		return nil, err
	}
	// One read of the symbolic links gives the digest, the sensitive
	// items and the paths that Apply checks. So the user accepts the
	// paths that Apply uses.
	paths := f.allHostPaths()
	p := &Plan{File: f, Digest: f.digestOf(paths)}
	info, err := c.SystemInfo(ctx)
	if err != nil {
		return nil, err
	}
	// A daemon that can change labels also keeps the state of the setup, and
	// shows all that drift compares.
	updates := slices.Contains(strs(info.Features), api.FeatureUpdateLabels)
	var errs []error
	for _, s := range specs {
		if s.Dev != nil && !slices.Contains(strs(info.Features), api.FeatureBaseImage) {
			errs = append(errs, f.errAt(join("sandboxes", s.Key)+".devcontainer", "the daemon is older than this program and cannot use a dev container; update Sandpit, then run sandpit daemon restart"))
			continue
		}
		if err := f.checkAgent(ctx, c, s); err != nil {
			errs = append(errs, err)
			continue
		}
		it, err := planItem(ctx, c, f, s, paths[s.Key], services, secrets, updates)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		p.Items = append(p.Items, it)
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	p.warnSamePorts()
	return p, nil
}

// planItem plans the entry s. real are the real host paths of its
// workspace and mount sources (hostPaths). updates tells that the daemon has
// api.FeatureUpdateLabels.
func planItem(ctx context.Context, c *client.Client, f *File, s *Spec, real []string, services []api.Service, secrets []api.Secret, updates bool) (*Item, error) {
	req, err := f.request(s)
	if err != nil {
		return nil, err
	}
	if updates {
		(*req.Labels)[LabelPorts] = noPorts
		if len(s.Setup) > 0 {
			(*req.Labels)[LabelSetup] = newSetupState(s.Setup, 0).String()
		}
	}
	it := &Item{Key: s.Key, Spec: s, Request: req, updates: updates, Sensitive: f.sensitive(s, req, real), realPaths: real, mcp: f.mcpDefs(s)}
	it.Settings = settings(s, req, it.Sensitive)
	if s.Mode == "mountless" && s.Workspace != "" {
		it.Warnings = append(it.Warnings, "a mountless sandbox has no workspace, so env up ignores the workspace of the entry")
	}
	sb, foundBy, warn, err := find(ctx, c, f, s, req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", s.Key, err)
	}
	if sb != nil && sb.Repair != nil && *sb.Repair == api.SandboxRepairCreate {
		// The create of the sandbox did not end. The daemon makes the
		// sandbox complete at the next create, with the settings of that
		// create. So the plan is the plan of a new sandbox.
		warn = fmt.Sprintf("the create of sandbox %s did not end, so env up creates it again", cleanText(sb.Name, 128))
		sb, foundBy = nil, ""
	}
	it.Sandbox, it.FoundBy = sb, foundBy
	if warn != "" {
		it.Warnings = append(it.Warnings, warn)
	}
	scope := it.Name()
	if err := f.checkEnv(s, services, secrets, scope); err != nil {
		return nil, err
	}
	it.Warnings = append(it.Warnings, mcpSecretWarnings(s, it.mcp, scope, secrets)...)
	if sb == nil {
		it.MissingSecrets = missingSecrets(s, scope, secrets)
		it.AddRules = desiredRules(s, scope)
		for _, p := range desiredPorts(s) {
			it.AddPorts = append(it.AddPorts, portRequest(p))
		}
		it.Secrets = diffSecrets(s, "", nil)
		// The scope of a new name can already have definitions, for
		// example from sandpit mcp add --sandbox.
		if err := it.diffScopeMCP(ctx, c, scope); err != nil {
			return nil, fmt.Errorf("%s: %w", s.Key, err)
		}
		return it, nil
	}
	it.Drift = drift(req, s, sb)
	if updates && !slices.Equal(s.AgentArgs, strs(sb.AgentArgs)) {
		it.Drift = append(it.Drift, Drift{Field: "agent_args", File: argsText(s.AgentArgs), Sandbox: argsText(strs(sb.AgentArgs))})
	}
	if s.Dev != nil && sb.Labels != nil {
		if have := (*sb.Labels)[LabelDevcontainer]; have != DevcontainerLabel(s.Dev) {
			it.Drift = append(it.Drift, Drift{Field: "devcontainer", File: "version " + DevcontainerLabel(s.Dev), Sandbox: strings.TrimSpace("version " + defaultString(cleanText(have, 32), "none"))})
		}
	}
	if sb.Labels != nil {
		// A sandbox of an earlier version has no label.
		if have := (*sb.Labels)[LabelVars]; have != "" && have != varsLabel(s.Env) {
			it.Drift = append(it.Drift, Drift{Field: "env", File: "version " + varsLabel(s.Env), Sandbox: "version " + cleanText(have, 32)})
		}
		// Other kits are a drift already.
		kits := slices.ContainsFunc(it.Drift, func(d Drift) bool { return d.Field == "kits" })
		if have := (*sb.Labels)[LabelKitArgs]; !kits && have != "" && have != kitArgsLabel(s.Kits) {
			it.Drift = append(it.Drift, Drift{Field: "kits.args", File: "version " + kitArgsLabel(s.Kits), Sandbox: "version " + cleanText(have, 32)})
		}
	}
	if updates {
		it.planSetup()
	}
	if err := it.diffLive(ctx, c, secrets); err != nil {
		return nil, fmt.Errorf("%s: %w", s.Key, err)
	}
	return it, nil
}

// diffLive reads the env rules, the ports and the MCP server definitions
// of the sandbox of the item, and sets the changes of the rules, the ports,
// the secrets and the MCP server definitions.
func (it *Item) diffLive(ctx context.Context, c *client.Client, secrets []api.Secret) error {
	name := it.Sandbox.Name
	rules, err := c.ListPolicyRules(ctx, &api.ListPolicyRulesParams{Sandbox: &name})
	if err != nil {
		return err
	}
	it.AddRules, it.RemoveRules = diffRules(desiredRules(it.Spec, name), envRules(rules, name))
	ports, err := c.ListPorts(ctx, name)
	if err != nil {
		return err
	}
	it.diffLivePorts(ports)
	it.Secrets = diffSecrets(it.Spec, name, secrets)
	it.MissingSecrets = missingSecrets(it.Spec, name, secrets)
	return it.diffScopeMCP(ctx, c, name)
}

// diffScopeMCP reads the MCP server definitions of the scope name, and
// sets the changes of the definitions of the item. An empty name is the
// name that the daemon gives a new sandbox: its scope has no definitions.
// A daemon with no MCP gateway is not an error when the entry has no MCP
// servers.
func (it *Item) diffScopeMCP(ctx context.Context, c *client.Client, name string) error {
	if name == "" {
		it.AddMCP, it.RemoveMCP, it.mcpWaiting, _ = diffMCP(it.mcp, nil, name)
		return nil
	}
	if !mcpScope(name) {
		// The name cannot be a sandbox scope, so the scope has no
		// definitions.
		if len(it.mcp) == 0 {
			return nil
		}
		return fmt.Errorf("the sandbox name %s cannot be the scope of an MCP server definition", quote(name, 80))
	}
	list, err := c.ListMCPServers(ctx, &api.ListMcpServersParams{Scope: &name})
	if err != nil {
		var ae *client.Error
		if len(it.mcp) == 0 && errors.As(err, &ae) &&
			(ae.Code == client.CodeUnavailable || ae.Code == client.CodeNotImplemented || ae.Code == client.CodeNotFound) {
			return nil
		}
		return fmt.Errorf("read the MCP servers of sandbox %s: %w", cleanText(name, 128), err)
	}
	var have []api.McpServer
	for _, h := range list {
		if str(h.Scope) == name {
			have = append(have, h)
		}
	}
	var warns []string
	it.AddMCP, it.RemoveMCP, it.mcpWaiting, warns = diffMCP(it.mcp, have, name)
	for _, w := range warns {
		if !slices.Contains(it.Warnings, w) {
			it.Warnings = append(it.Warnings, w)
		}
	}
	return nil
}

// errAt returns an error of the file at the position of field.
func (f *File) errAt(field, format string, args ...any) error {
	return newError(f.Path, f.posOf(field), field, format, args...)
}

// argsText returns agent arguments as text for a drift.
func argsText(args []string) string {
	if len(args) == 0 {
		return "none"
	}
	out := make([]string, 0, len(args))
	for _, a := range args {
		out = append(out, quote(a, 64))
	}
	return cleanText(strings.Join(out, " "), 256)
}

// resolvePath returns the host path of a path in the file: "~" and "~/"
// start at the home folder, and a relative path starts at dir.
func resolvePath(dir, p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := userHomeDir(); err == nil && home != "" {
			return filepath.Join(home, filepath.FromSlash(p[1:]))
		}
	}
	p = filepath.FromSlash(p)
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(dir, p)
}

// varsLabel returns the value of LabelVars for the variables env. The
// daemon does not show the variables of a sandbox, so the label has only 16
// bits of their digest: enough to see a change, and too few to confirm a
// guess of a value.
func varsLabel(env map[string]string) string {
	b, _ := json.Marshal(env) // sorts the names
	if len(env) == 0 {
		b = nil
	}
	return shortDigest(b)
}

// kitArgsLabel returns the value of LabelKitArgs for the kits of an entry.
// The daemon does not show the arguments of a kit, so this is the way of
// varsLabel. The references of the kits are not in the digest, because a kit
// folder gets another one at its build.
func kitArgsLabel(kits []Kit) string {
	args := make([]map[string]string, len(kits))
	for i, k := range kits {
		if len(k.Args) > 0 {
			args[i] = k.Args
		}
	}
	b, _ := json.Marshal(args)
	return shortDigest(b)
}

// shortDigest returns the first 16 bits of the digest of b.
func shortDigest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:2])
}

// printableLabel tells if s is a valid label value for the daemon.
func printableLabel(s string) bool {
	if len(s) > maxLabelValue || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

// request returns the create request of an entry. It checks that the
// workspace and the sources of the mounts exist.
func (f *File) request(s *Spec) (api.SandboxCreate, error) {
	field := join("sandboxes", s.Key)
	req := api.SandboxCreate{Agent: s.agentOf(), Start: ptr(false)}
	if !printableLabel(f.Path) {
		return req, &Error{File: f.Path, Msg: fmt.Sprintf("the path of the file must be printable text of at most %d bytes, because it becomes the label %s", maxLabelValue, LabelFile)}
	}
	req.Labels = &map[string]string{LabelFile: f.Path, LabelKey: s.Key, LabelVars: varsLabel(s.Env)}
	if len(s.Kits) > 0 {
		(*req.Labels)[LabelKitArgs] = kitArgsLabel(s.Kits)
	}
	if s.Name != "" {
		req.Name = ptr(s.Name)
	}
	// With a workspace, the daemon uses the mode direct by default. The
	// request gives the mode, so that NewPlan finds only a sandbox in that
	// mode.
	req.Mode = ptr(api.WorkspaceMode(defaultString(s.Mode, string(api.Direct))))
	if s.Mode != "mountless" {
		ws := resolvePath(f.Dir, defaultString(s.Workspace, "."))
		fi, err := os.Stat(ws)
		switch {
		case err != nil:
			return req, f.errAt(field+".workspace", "the workspace %s does not exist", cleanText(ws, 1024))
		case !fi.IsDir():
			return req, f.errAt(field+".workspace", "the workspace %s is not a folder", cleanText(ws, 1024))
		}
		req.Workspace = &ws
	}
	if len(s.Mounts) > 0 {
		mounts := make([]api.Mount, 0, len(s.Mounts))
		for i, m := range s.Mounts {
			src := resolvePath(f.Dir, m.Source)
			if _, err := os.Stat(src); err != nil {
				return req, f.errAt(index(field+".mounts", i)+".source", "the mount source %s does not exist", cleanText(src, 1024))
			}
			mt := api.Mount{Source: src, Destination: cleanTarget(m.Target)}
			if m.ReadOnly {
				mt.ReadOnly = ptr(true)
			}
			mounts = append(mounts, mt)
		}
		req.Mounts = &mounts
	}
	if s.Template != "" {
		req.Template = ptr(s.Template)
	}
	if s.Backend != "" {
		req.Backend = ptr(s.Backend)
	}
	if res := s.resources(); res != nil {
		req.Resources = res
	}
	if len(s.Shadows) > 0 {
		req.Shadows = ptr(slices.Clone(s.Shadows))
	}
	if len(s.Caches) > 0 {
		names := make([]api.PackageCacheName, 0, len(s.Caches))
		for _, c := range s.Caches {
			names = append(names, api.PackageCacheName(c))
		}
		req.Caches = &names
	}
	if len(s.Env) > 0 {
		req.Env = ptr(maps.Clone(s.Env))
	}
	if len(s.AgentArgs) > 0 {
		req.AgentArgs = ptr(slices.Clone(s.AgentArgs))
	}
	if a := s.SSHAgent; a != nil {
		if !a.Enabled {
			req.SshAgent = &api.SSHAgentConfig{Enabled: ptr(false)}
		} else {
			keys := make([]string, 0, len(a.Keys))
			for _, k := range a.Keys {
				keys = append(keys, f.sshKey(k))
			}
			req.SshAgent = &api.SSHAgentConfig{Enabled: ptr(true), Keys: &keys, Confirm: ptr(a.Confirm == nil || *a.Confirm)}
		}
	}
	if size, ok := s.displaySize(); ok {
		req.Display = &api.DisplaySize{Width: size.Width, Height: size.Height}
	}
	f.kitRequest(s, &req)
	if s.Dev != nil {
		(*req.Labels)[LabelDevcontainer] = DevcontainerLabel(s.Dev)
		if s.Dev.Image != "" {
			req.BaseImage = ptr(s.Dev.Image)
		}
	}
	req.Model = s.Model.request()
	req.Ask = s.Ask
	return req, nil
}

// displaySize returns the display size of the entry. ok is false for an
// entry with no display, or with a size that Validate refuses.
func (s Spec) displaySize() (display.Size, bool) {
	if s.Display == "" {
		return display.Size{}, false
	}
	size, err := display.ParseSize(s.Display)
	return size, err == nil
}

// sshKey returns the form of an SSH key selector for the daemon. A path
// that starts with "~/", "./" or "../" becomes an absolute path. All other
// values go to the daemon with no change.
func (f *File) sshKey(k string) string {
	if strings.HasPrefix(k, "~/") || strings.HasPrefix(k, "./") || strings.HasPrefix(k, "../") {
		return resolvePath(f.Dir, k)
	}
	return k
}

// resources returns the resources of the entry, or nil for the defaults.
// Validate checked the sizes.
func (s *Spec) resources() *api.Resources {
	var res api.Resources
	set := false
	if s.Resources.CPUs > 0 {
		res.Cpus, set = ptr(s.Resources.CPUs), true
	}
	for _, sz := range []struct {
		val string
		dst **int64
	}{{s.Resources.Memory, &res.MemoryBytes}, {s.Resources.Disk, &res.DiskBytes}} {
		if n, err := config.ParseByteSize(sz.val); sz.val != "" && err == nil && n > 0 {
			*sz.dst, set = ptr(n), true
		}
	}
	if !set {
		return nil
	}
	return &res
}

// realPath returns p with no symbolic links when p exists, else the clean
// path.
func realPath(p string) string {
	if r, err := realpath.Eval(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// hostPaths returns the real host paths of the workspace and the mount
// sources of an entry, in the order of requestPaths.
func (f *File) hostPaths(s *Spec) []string {
	var out []string
	if s.Mode != "mountless" {
		out = append(out, realPath(resolvePath(f.Dir, defaultString(s.Workspace, "."))))
	}
	for _, m := range s.Mounts {
		out = append(out, realPath(resolvePath(f.Dir, m.Source)))
	}
	return out
}

// requestPaths returns the real host paths of the workspace and the mount
// sources of a create request.
func requestPaths(req api.SandboxCreate) []string {
	var out []string
	if req.Workspace != nil {
		out = append(out, realPath(*req.Workspace))
	}
	if req.Mounts != nil {
		for _, m := range *req.Mounts {
			out = append(out, realPath(m.Source))
		}
	}
	return out
}

// allHostPaths returns the hostPaths of all entries, by key.
func (f *File) allHostPaths() map[string][]string {
	paths := make(map[string][]string, len(f.Sandboxes))
	for i := range f.Sandboxes {
		paths[f.Sandboxes[i].Key] = f.hostPaths(&f.Sandboxes[i])
	}
	return paths
}

// trustDigest returns Plan.Digest: the SHA-256 digest of File.Digest and
// of the real host paths of the workspaces and the mount sources of all
// entries.
func (f *File) trustDigest() string {
	return f.digestOf(f.allHostPaths())
}

// digestOf returns the trust digest of the file with paths, the result of
// allHostPaths.
func (f *File) digestOf(paths map[string][]string) string {
	b, err := json.Marshal(struct {
		File  string              `json:"file"`
		Paths map[string][]string `json:"paths"`
	}{f.Digest(), paths})
	if err != nil {
		// Strings and a map with string keys do not fail.
		panic("envfile: " + err.Error())
	}
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// within tells if p is dir or in dir.
func within(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// sensitive returns the parts of an entry that widen what the sandbox can
// do. real are the real host paths of the workspace and the mount sources
// of req, in the order of requestPaths.
func (f *File) sensitive(s *Spec, req api.SandboxCreate, real []string) []string {
	var out []string
	dir := realPath(f.Dir)
	n := 0
	// outside tells if the next path of real is outside dir. A missing
	// path is outside.
	outside := func() bool {
		n++
		return n > len(real) || !within(real[n-1], dir)
	}
	if req.Workspace != nil && outside() {
		out = append(out, fmt.Sprintf("the workspace %s is outside the folder of the file", cleanText(*req.Workspace, 1024)))
	}
	if req.Mounts != nil {
		for _, m := range *req.Mounts {
			if !outside() {
				continue
			}
			access := "with write access"
			if m.ReadOnly != nil && *m.ReadOnly {
				access = "read-only"
			}
			out = append(out, fmt.Sprintf("the mount %s -> %s (%s) is outside the folder of the file",
				cleanText(m.Source, 1024), cleanText(m.Destination, 1024), access))
		}
	}
	if req.Kits != nil {
		for _, k := range *req.Kits {
			// The daemon asks for the permissions of the kit at the create.
			text := "adds the kit " + quote(k.Ref, 1024)
			if IsKitFolder(k.Ref) || gitsource.Is(k.Ref) {
				text += ", which the create builds"
			}
			out = append(out, text)
		}
	}
	for _, h := range s.Network.Allow {
		out = append(out, "network rule: allow "+quote(h, 256))
	}
	for _, name := range s.Network.Groups {
		out = append(out, "network rule: allow group "+groupText(name))
	}
	for _, name := range s.Network.GitHubRepos {
		if r, err := ParseGitHubRepo(name); err == nil {
			can := "read and change"
			if r.ReadOnly {
				can = "read"
			}
			out = append(out, fmt.Sprintf("network rules: %s the repository %s on GitHub", can, r))
		}
	}
	for _, h := range s.Network.Deny {
		out = append(out, "network rule: deny "+quote(h, 256))
	}
	for _, r := range s.Network.HTTP {
		out = append(out, "network rule: "+ruleText(defaultString(r.Decision, "allow"), "http", r.Hosts, r.Methods, r.Paths))
	}
	for _, name := range s.Secrets.Require {
		out = append(out, "uses the secret "+name)
	}
	for _, name := range sortedKeys(s.Secrets.Custom) {
		c := s.Secrets.Custom[name]
		out = append(out, fmt.Sprintf("defines the custom secret %s for %s", name, customText(c.AllHosts(), c.In)))
	}
	if s.sshEnabled() {
		keys := make([]string, 0, len(s.SSHAgent.Keys))
		for _, k := range s.SSHAgent.Keys {
			keys = append(keys, quote(k, 256))
		}
		text := "forwards the SSH agent of the host with the keys " + strings.Join(keys, ", ")
		if s.SSHAgent.Confirm != nil && !*s.SSHAgent.Confirm {
			text += ", with no approval before each signature"
		}
		out = append(out, text)
		// The daemon reads a public key file at each use of the agent,
		// and an agent in a sandbox can change a file in the folder of
		// the environment file.
		for _, k := range s.SSHAgent.Keys {
			if p := f.sshKey(k); filepath.IsAbs(p) && within(realPath(p), dir) {
				out = append(out, fmt.Sprintf("forwards the SSH key of the file %s, which is in the folder of the file, so an agent can change it; "+
					"give the SHA256 fingerprint of the key", cleanText(p, 1024)))
			}
		}
	}
	for _, p := range desiredPorts(s) {
		if ip := p.Mapping().HostIP; !ip.IsLoopback() {
			out = append(out, fmt.Sprintf("publishes the port %s on an address that other computers can connect to", portText(portRequest(p))))
		}
	}
	if s.Backend == "gvisor" {
		out = append(out, "uses the gvisor backend, which isolates the sandbox less strongly than a microVM")
	}
	out = append(out, s.modelSensitive()...)
	for _, d := range f.mcpDefs(s) {
		out = append(out, mcpSensitive(d))
	}
	return out
}

// checkEnv refuses an env variable that is a guest variable of a
// credential service, or of a custom secret that exists in the global
// scope or in the scope of the sandbox. It also refuses a custom secret
// with the name of a credential service.
func (f *File) checkEnv(s *Spec, services []api.Service, secrets []api.Secret, scope string) error {
	owner := map[string]string{}
	for _, svc := range services {
		for _, e := range svc.Env {
			owner[e] = "the service " + cleanText(svc.Name, 64)
		}
	}
	for _, sec := range secrets {
		if sec.Kind != api.SecretKindCustom || sec.Scope != "global" && (scope == "" || sec.Scope != scope) {
			continue
		}
		for _, e := range strs(sec.Env) {
			owner[e] = "the custom secret " + cleanText(sec.Name, 64)
		}
	}
	var errs []error
	for _, k := range sortedKeys(s.Env) {
		if o, ok := owner[k]; ok {
			field := join(join("sandboxes", s.Key)+".env", k)
			errs = append(errs, f.errAt(field, "%s is a guest variable of %s; the file must not hold its value. Use secrets: instead", k, o))
		}
	}
	// The daemon refuses a custom secret with the name of a service.
	for _, name := range sortedKeys(s.Secrets.Custom) {
		if slices.ContainsFunc(services, func(svc api.Service) bool { return svc.Name == name }) {
			field := join(join("sandboxes", s.Key)+".secrets.custom", name)
			errs = append(errs, f.errAt(field, "%s is the name of a credential service; give the custom secret another name, or put the service in secrets.require", name))
		}
	}
	return errors.Join(errs...)
}

// missingSecrets returns the names in secrets.require that are not a
// secret of the global scope or of scope, and not a custom secret of the
// entry.
func missingSecrets(s *Spec, scope string, secrets []api.Secret) []string {
	var out []string
	for _, name := range s.Secrets.Require {
		if _, ok := s.Secrets.Custom[name]; ok {
			continue
		}
		found := slices.ContainsFunc(secrets, func(e api.Secret) bool {
			return e.Name == name && (e.Scope == "global" || scope != "" && e.Scope == scope)
		})
		if !found && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// find finds the sandbox of an entry: by its labels, else by the name of
// the entry, else by the workspace, the agent and the mode. It returns the
// sandbox or nil, how it found it, and a warning.
func find(ctx context.Context, c *client.Client, f *File, s *Spec, req api.SandboxCreate) (*api.Sandbox, string, string, error) {
	list, err := c.ListSandboxes(ctx, &api.ListSandboxesParams{Label: &[]string{LabelFile + "=" + f.Path, LabelKey + "=" + s.Key}})
	if err != nil {
		return nil, "", "", err
	}
	switch len(list) {
	case 0:
	case 1:
		return &list[0], FoundByLabels, "", nil
	default:
		return nil, "", "", fmt.Errorf("more than one sandbox has the labels of this entry: %s; remove the extra sandboxes", names(list))
	}
	noLabels := func(sb *api.Sandbox, how string) string {
		return fmt.Sprintf("sandbox %s has no labels of an environment file, so env up found it by its %s. "+
			"Labels are fixed at create: recreate the sandbox to add them", cleanText(sb.Name, 128), how)
	}
	if s.Name != "" {
		sb, err := c.GetSandbox(ctx, s.Name)
		if client.IsNotFound(err) {
			return nil, "", "", nil
		}
		if err != nil {
			return nil, "", "", err
		}
		if o := envOwner(sb); o != "" {
			return nil, "", "", fmt.Errorf("sandbox %s belongs to %s; give this entry another name", cleanText(sb.Name, 128), o)
		}
		if sb.Agent != req.Agent {
			return nil, "", "", fmt.Errorf("sandbox %s exists for the agent %s, not %s; give this entry another name",
				cleanText(sb.Name, 128), cleanText(sb.Agent, 64), req.Agent)
		}
		if req.Mode != nil && sb.Mode != *req.Mode {
			return nil, "", "", fmt.Errorf("sandbox %s exists in the mode %s, not %s; give this entry another name",
				cleanText(sb.Name, 128), cleanText(string(sb.Mode), 32), *req.Mode)
		}
		return sb, FoundByName, noLabels(sb, "name"), nil
	}
	params := &api.ListSandboxesParams{Agent: &req.Agent, Workspace: req.Workspace}
	if list, err = c.ListSandboxes(ctx, params); err != nil {
		return nil, "", "", err
	}
	var free, owned []api.Sandbox
	for _, sb := range list {
		switch {
		case sb.Agent != req.Agent:
			continue
		case req.Mode != nil && sb.Mode != *req.Mode:
			continue
		case req.Workspace == nil && (str(sb.Workspace) != "" || sb.Mode != api.Mountless):
			continue
		case req.Workspace != nil && !sameHostFolder(str(sb.Workspace), *req.Workspace):
			continue
		}
		if envOwner(&sb) != "" {
			owned = append(owned, sb)
		} else {
			free = append(free, sb)
		}
	}
	switch {
	case len(free) == 1:
		return &free[0], FoundByWorkspace, noLabels(&free[0], "workspace, agent and mode"), nil
	case len(free) > 1:
		return nil, "", "", fmt.Errorf("more than one sandbox has the workspace, the agent and the mode of this entry: %s; give the entry a name", names(free))
	case len(owned) > 0:
		return nil, "", "", fmt.Errorf("sandbox %s has the workspace, the agent and the mode of this entry, and belongs to %s; give this entry a name",
			cleanText(owned[0].Name, 128), envOwner(&owned[0]))
	}
	return nil, "", "", nil
}

// envOwner returns "the entry KEY of FILE" for a sandbox with the labels
// of an environment file, or "".
func envOwner(sb *api.Sandbox) string {
	if sb.Labels == nil {
		return ""
	}
	file, ok := (*sb.Labels)[LabelFile]
	if !ok {
		return ""
	}
	return fmt.Sprintf("the entry %s of %s", cleanText((*sb.Labels)[LabelKey], 64), cleanText(file, 1024))
}

// names returns the names of sandboxes, separated by commas.
func names(list []api.Sandbox) string {
	out := make([]string, 0, len(list))
	for _, sb := range list {
		out = append(out, cleanText(sb.Name, 128))
	}
	return strings.Join(out, ", ")
}

// sameHostFolder tells if the host paths a and b are the same folder: the
// same path, or two paths with the same real path.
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

// drift returns the create-time fields of sb that differ from the entry.
// It compares only the fields that the file sets and that the API shows:
// the env variables are not in the API, and an older daemon does not show the
// agent arguments, so planItem compares them.
func drift(req api.SandboxCreate, s *Spec, sb *api.Sandbox) []Drift {
	var out []Drift
	add := func(field, file, have string) {
		out = append(out, Drift{Field: field, File: file, Sandbox: cleanText(have, 256)})
	}
	if sb.Agent != req.Agent {
		add("agent", req.Agent, sb.Agent)
	}
	// A sandbox that NewPlan found by its labels can have another name.
	if s.Name != "" && sb.Name != s.Name {
		add("name", s.Name, sb.Name)
	}
	if req.Mode != nil && sb.Mode != *req.Mode {
		add("mode", string(*req.Mode), string(sb.Mode))
	}
	if req.Workspace != nil && !sameHostFolder(str(sb.Workspace), *req.Workspace) {
		add("workspace", cleanText(*req.Workspace, 256), defaultString(str(sb.Workspace), "none"))
	}
	if b, ok := officialtemplates.LookupBase(s.Template); ok {
		// The sandbox can start from a base template that has more. A daemon
		// that does not tell the base template gives no drift.
		if have := str(sb.Template.Base); !officialtemplates.BaseCovers(have, b.Name) {
			add("template", b.Name, have)
		}
	} else if s.Template != "" {
		want := s.Template
		if n, err := imageref.Normalise(want); err == nil {
			want = n
		}
		have := sb.Template.Ref
		if k := sb.Kit; k != nil && boolOr(k.AgentBase) {
			// The template under the mixin kits.
			have = str(k.AgentTemplate)
		}
		if want != have && s.Template != have {
			add("template", quote(s.Template, 256), have)
		}
	}
	if file, have, ok := kitDrift(req, sb); ok {
		add("kits", cleanText(file, 512), have)
	}
	switch s.Backend {
	case "", "auto":
	case "microvm":
		if sb.Backend == "gvisor" {
			add("backend", s.Backend, sb.Backend)
		}
	default:
		if sb.Backend != s.Backend {
			add("backend", s.Backend, sb.Backend)
		}
	}
	// The settings of an update that wait for the next start count: up starts
	// the sandbox with them.
	now := client.AfterStart(*sb)
	if res := req.Resources; res != nil {
		if res.Cpus != nil && intOr(now.Resources.Cpus) != *res.Cpus {
			add("resources.cpus", strconv.Itoa(*res.Cpus), strconv.Itoa(intOr(now.Resources.Cpus)))
		}
		if res.MemoryBytes != nil && int64Or(now.Resources.MemoryBytes) != *res.MemoryBytes {
			add("resources.memory", s.Resources.Memory, sizeText(int64Or(now.Resources.MemoryBytes)))
		}
		if res.DiskBytes != nil && int64Or(now.Resources.DiskBytes) != *res.DiskBytes {
			add("resources.disk", s.Resources.Disk, sizeText(int64Or(now.Resources.DiskBytes)))
		}
	}
	if req.Mounts != nil {
		for _, m := range *req.Mounts {
			want := mountText(m)
			i := MountAt(now.Mounts, m.Destination)
			if i < 0 {
				add("mounts", want, "no mount at "+m.Destination)
				continue
			}
			h := now.Mounts[i]
			if !sameHostFolder(realPath(m.Source), h.Source) || boolOr(m.ReadOnly) != boolOr(h.ReadOnly) {
				add("mounts", want, mountText(h))
			}
		}
	}
	if !sameShadows(s.Shadows, strs(now.Shadows)) {
		add("shadows", strings.Join(s.Shadows, ", "), defaultString(strings.Join(strs(now.Shadows), ", "), "none"))
	}
	wantCaches, haveCaches := slices.Sorted(slices.Values(s.Caches)), []string{}
	if sb.Caches != nil {
		for _, c := range sb.Caches.Names {
			haveCaches = append(haveCaches, string(c))
		}
		slices.Sort(haveCaches)
	}
	switch {
	case !slices.Equal(wantCaches, haveCaches):
		add("caches", defaultString(strings.Join(wantCaches, ", "), "none"), defaultString(cleanText(strings.Join(haveCaches, ", "), 256), "none"))
	case sb.Caches != nil && sb.Caches.Scope != api.PackageCacheScopeProject:
		add("caches", "shared by the project", "shared by all projects")
	}
	haveSSH := sb.SshAgent != nil && boolOr(sb.SshAgent.Enabled)
	switch {
	case s.sshEnabled() != haveSSH:
		add("ssh_agent.enabled", strconv.FormatBool(s.sshEnabled()), strconv.FormatBool(haveSSH))
	case haveSSH:
		want := slices.Sorted(slices.Values(strs(req.SshAgent.Keys)))
		have := slices.Sorted(slices.Values(strs(sb.SshAgent.Keys)))
		if !slices.Equal(want, have) {
			add("ssh_agent.keys", strings.Join(want, ", "), strings.Join(have, ", "))
		}
		if wantC, haveC := boolOr(req.SshAgent.Confirm), sb.SshAgent.Confirm == nil || *sb.SshAgent.Confirm; wantC != haveC {
			add("ssh_agent.confirm", strconv.FormatBool(wantC), strconv.FormatBool(haveC))
		}
	}
	// The display is fixed at create.
	want, have := "none", "none"
	if size, ok := s.displaySize(); ok {
		want = size.String()
	}
	if d := sb.Display; d != nil {
		have = display.Size{Width: d.Width, Height: d.Height}.String()
	}
	if want != have {
		add("display", want, have)
	}
	s.modelDrift(sb, add)
	return out
}

// sameShadows tells if the shadows of the file (workspace paths) are the
// shadows of the sandbox (guest paths). The suffix ":file" gives the type of
// a path, and the sandbox does not show it. The sandbox has the paths that a
// pattern gave at the create, which can be none, and not the pattern.
func sameShadows(want, have []string) bool {
	used := make([]bool, len(have))
	var patterns []review.Pattern
	for _, w := range want {
		w = path.Clean(filepath.ToSlash(strings.TrimSuffix(w, ":file")))
		found := false
		for i, h := range have {
			if !used[i] && (h == w || strings.HasSuffix(h, "/"+w)) {
				used[i], found = true, true
				break
			}
		}
		if found {
			continue
		}
		p, err := review.ParsePattern(w)
		if err != nil || !review.IsPattern(w) {
			return false
		}
		patterns = append(patterns, p)
	}
	for i, h := range have {
		if !used[i] && !slices.ContainsFunc(patterns, func(p review.Pattern) bool { return matchEnd(p, h) }) {
			return false
		}
	}
	return true
}

// matchEnd tells if the pattern p matches the guest path h, for some
// workspace folder in h.
func matchEnd(p review.Pattern, h string) bool {
	for ok := true; ok; _, h, ok = strings.Cut(h, "/") {
		if h != "" && (p.Match(h, false) || p.Match(h, true)) {
			return true
		}
	}
	return false
}

// cleanTarget returns the clean form of the target of a mount. "~/" stays: the
// daemon knows the home folder of the sandbox.
func cleanTarget(t string) string {
	if rest, ok := strings.CutPrefix(t, "~/"); ok {
		return "~" + path.Clean("/"+rest)
	}
	return path.Clean(t)
}

// MountAt returns the index in have of the mount with the destination dst of a
// request, or -1. have are the mounts of a sandbox: the daemon wrote the home
// folder of the sandbox in place of "~".
func MountAt(have []api.Mount, dst string) int {
	return slices.IndexFunc(have, func(h api.Mount) bool {
		if rest, ok := strings.CutPrefix(dst, "~/"); ok {
			return h.Destination == "/home/agent/"+rest || h.Destination == "/root/"+rest
		}
		return h.Destination == dst
	})
}

func mountText(m api.Mount) string {
	s := cleanText(m.Source, 512) + " -> " + cleanText(m.Destination, 512)
	if boolOr(m.ReadOnly) {
		s += " (read-only)"
	}
	return s
}

// sizeText returns a size in bytes as text, for example 8GiB.
func sizeText(n int64) string {
	for _, u := range []struct {
		suffix string
		shift  uint
	}{{"TiB", 40}, {"GiB", 30}, {"MiB", 20}, {"KiB", 10}} {
		if n > 0 && n%(1<<u.shift) == 0 {
			return strconv.FormatInt(n>>u.shift, 10) + u.suffix
		}
	}
	return strconv.FormatInt(n, 10)
}

// desiredRules returns the env rules of an entry for the sandbox name:
// one network rule for each allow and deny host, one group rule for each
// group, the rules of each GitHub repository, and one HTTP rule for each http
// item.
func desiredRules(s *Spec, sandbox string) []api.PolicyRuleCreate {
	src := api.PolicyRuleCreateSourceEnv
	rule := func(decision api.RuleDecision, kind api.RuleKind, hosts, methods, paths []string) api.PolicyRuleCreate {
		r := api.PolicyRuleCreate{Decision: decision, Kind: kind, Hosts: slices.Clone(hosts), Source: &src}
		if sandbox != "" {
			r.Sandbox = ptr(sandbox)
		}
		if len(methods) > 0 {
			r.Methods = ptr(slices.Clone(methods))
		}
		if len(paths) > 0 {
			r.Paths = ptr(slices.Clone(paths))
		}
		return r
	}
	var out []api.PolicyRuleCreate
	seen := map[string]bool{}
	add := func(r api.PolicyRuleCreate) {
		// The daemon keeps one rule for two rules with the same
		// canonical form, so a second one would be added again at each
		// Apply.
		k := ruleKey(string(r.Decision), string(r.Kind), ruleNames(r.Hosts, r.Groups), strs(r.Methods), strs(r.Paths))
		if !seen[k] {
			seen[k] = true
			out = append(out, r)
		}
	}
	for _, h := range s.Network.Allow {
		add(rule(api.RuleDecisionAllow, api.Network, []string{h}, nil, nil))
	}
	for _, name := range s.Network.Groups {
		r := rule(api.RuleDecisionAllow, api.Group, []string{}, nil, nil)
		r.Groups = &[]string{name}
		add(r)
	}
	for _, name := range s.Network.GitHubRepos {
		repo, err := ParseGitHubRepo(name)
		if err != nil {
			continue // The check of the file refuses it.
		}
		for _, r := range repo.Rules() {
			add(rule(api.RuleDecisionAllow, api.RuleKind(r.Kind), r.Hosts, r.Methods, r.Paths))
		}
	}
	for _, h := range s.Network.Deny {
		add(rule(api.RuleDecisionDeny, api.Network, []string{h}, nil, nil))
	}
	for _, r := range s.Network.HTTP {
		add(rule(api.RuleDecision(defaultString(r.Decision, "allow")), api.Http, r.Hosts, r.Methods, r.Paths))
	}
	return out
}

// envRules returns the env rules of the sandbox name.
func envRules(rules []api.PolicyRule, name string) []api.PolicyRule {
	var out []api.PolicyRule
	for _, r := range rules {
		if r.Source == api.PolicyRuleSourceEnv && r.Sandbox != nil && *r.Sandbox == name {
			out = append(out, r)
		}
	}
	return out
}

// ruleKey returns the canonical form of a rule, to compare rules: the
// decision, the kind, and the sorted canonical hosts, methods and paths.
// No method or ANY means all methods. A path has no "/" at the end, as in
// the daemon.
func ruleKey(decision, kind string, hosts, methods, paths []string) string {
	ch := make([]string, 0, len(hosts))
	for _, h := range hosts {
		if p, err := policy.ParsePattern(h); err == nil {
			h = p.String()
		}
		ch = append(ch, h)
	}
	slices.Sort(ch)
	ch = slices.Compact(ch)
	var cm []string
	if !slices.Contains(methods, "ANY") {
		cm = slices.Compact(slices.Sorted(slices.Values(methods)))
	}
	cp := make([]string, 0, len(paths))
	for _, p := range paths {
		if len(p) > 1 {
			p = strings.TrimSuffix(p, "/")
		}
		cp = append(cp, p)
	}
	slices.Sort(cp)
	cp = slices.Compact(cp)
	return decision + " " + kind + "\n" + strings.Join(ch, ",") + "\n" + strings.Join(cm, ",") + "\n" + strings.Join(cp, ",")
}

// diffRules returns the rules of want that have no match in have, and the
// rules of have that have no match in want.
func diffRules(want []api.PolicyRuleCreate, have []api.PolicyRule) (add []api.PolicyRuleCreate, remove []api.PolicyRule) {
	used := make([]bool, len(have))
	keys := make([]string, len(have))
	for i, h := range have {
		keys[i] = ruleKey(string(h.Decision), string(h.Kind), ruleNames(h.Hosts, h.Groups), strs(h.Methods), strs(h.Paths))
	}
	for _, w := range want {
		k := ruleKey(string(w.Decision), string(w.Kind), ruleNames(w.Hosts, w.Groups), strs(w.Methods), strs(w.Paths))
		found := false
		for i := range have {
			if !used[i] && keys[i] == k {
				used[i], found = true, true
				break
			}
		}
		if !found {
			add = append(add, w)
		}
	}
	for i, h := range have {
		if !used[i] {
			remove = append(remove, h)
		}
	}
	return add, remove
}

// ruleNames returns the names of the groups of a group rule, and the hosts of
// another rule. The hosts of a group are in the daemon: they can change with
// a new version, and the rule stays the same.
func ruleNames(hosts []string, groups *[]string) []string {
	if g := strs(groups); len(g) > 0 {
		return g
	}
	return hosts
}

// createRuleText returns a rule that Apply adds as text for the user.
func createRuleText(r api.PolicyRuleCreate) string {
	return ruleText(string(r.Decision), string(r.Kind), ruleNames(r.Hosts, r.Groups), strs(r.Methods), strs(r.Paths))
}

// groupText returns the name of a group of hosts and its hosts, for a user
// who decides about the rule.
func groupText(name string) string {
	g, ok := policy.GroupByName(name)
	if !ok {
		return quote(name, 64)
	}
	hosts := slices.Clone(g.Hosts)
	for _, d := range g.Downloads {
		hosts = append(hosts, "some downloads of "+d.Host)
	}
	return quote(name, 64) + " (" + strings.Join(hosts, ", ") + ")"
}

// ruleText returns a rule as text for the user, for example
// `allow network "example.com"`.
func ruleText(decision, kind string, hosts, methods, paths []string) string {
	q := make([]string, 0, len(hosts))
	for _, h := range hosts {
		q = append(q, quote(h, 256))
	}
	s := decision + " " + kind + " " + strings.Join(q, ", ")
	if len(methods) > 0 {
		s += " methods " + quote(strings.Join(methods, ","), 128)
	}
	if len(paths) > 0 {
		pq := make([]string, 0, len(paths))
		for _, p := range paths {
			pq = append(pq, quote(p, 256))
		}
		s += " paths " + strings.Join(pq, ", ")
	}
	return s
}

// desiredPorts returns the ports of an entry, with one spec for each port
// of a range. Validate checked them. The ports with a host port come
// first, so that a free host port never takes the host port of another
// port of the entry.
func desiredPorts(s *Spec) []portfwd.Spec {
	var fixed, free []portfwd.Spec
	for _, p := range s.Ports {
		specs, err := portfwd.ParseSpec(p)
		if err != nil {
			continue
		}
		for _, spec := range specs {
			if spec.HostPort == 0 {
				free = append(free, spec)
			} else {
				fixed = append(fixed, spec)
			}
		}
	}
	return append(fixed, free...)
}

// portRequest returns the publish request of a port spec. With no host
// address, the daemon uses 127.0.0.1. With the host port 0, it selects a
// free host port.
func portRequest(p portfwd.Spec) api.Port {
	out := api.Port{HostPort: int(p.HostPort), GuestPort: int(p.GuestPort), Protocol: ptr(api.PortProtocolTcp)}
	if p.HostIP.IsValid() {
		out.HostIp = ptr(p.HostIP.String())
	}
	return out
}

// apiMapping returns the mapping of a published port. An empty or bad host
// address gives DefaultHostIP.
func apiMapping(p api.Port) portfwd.Mapping {
	ip := portfwd.DefaultHostIP()
	if s := str(p.HostIp); s != "" {
		if a, err := netip.ParseAddr(s); err == nil {
			ip = a.Unmap()
		}
	}
	m := portfwd.Mapping{HostIP: ip, HostPort: uint16(min(max(p.HostPort, 0), 65535)), GuestPort: uint16(min(max(p.GuestPort, 0), 65535))}
	if p.Protocol != nil {
		m.Protocol = string(*p.Protocol)
	}
	return m
}

// noPorts is the value of LabelPorts when Apply published no port.
const noPorts = "none"

// partialPorts is the first word of LabelPorts when the sandbox had ports
// before Apply made the first record. Apply cannot tell who published them.
const partialPorts = "partial"

// portID identifies a published port in LabelPorts: 8 hex digits of a digest
// of its addresses and the time of its publish. So a port that the user
// published again after sandpit port rm is another port. It returns "" for a
// port with no time.
func portID(p api.Port) string {
	if p.CreatedAt == nil || p.CreatedAt.IsZero() {
		return ""
	}
	sum := sha256.Sum256([]byte(portText(p) + " " + p.CreatedAt.UTC().Format(time.RFC3339Nano)))
	return hex.EncodeToString(sum[:4])
}

// diffLivePorts sets the changes of the published ports from the ports have of
// the sandbox. A port that an earlier Apply published and that is no longer in
// the file goes away. A sandbox with no record of these ports gets a warning
// for each port that a new port of the file can replace: the user can also
// have published it.
func (it *Item) diffLivePorts(have []api.Port) {
	want := desiredPorts(it.Spec)
	it.AddPorts, it.RemovePorts, it.RetryPorts = diffPorts(want, have)
	record, known := "", false
	if l := it.Sandbox.Labels; l != nil && (*l)[LabelFile] != "" {
		record, known = (*l)[LabelPorts]
	}
	made := strings.Fields(record)
	known = known && !slices.Contains(made, partialPorts)
	it.madePorts, it.oldPorts = nil, false
	for _, h := range have {
		m := apiMapping(h)
		id := portID(h)
		mine := id != "" && slices.Contains(made, id)
		switch {
		case slices.ContainsFunc(it.RemovePorts, func(p api.Port) bool { return apiMapping(p).SameAs(m) }):
		case slices.ContainsFunc(want, func(w portfwd.Spec) bool {
			return w.HostPort == 0 && w.Mapping().SameGuest(m) || w.Mapping().SameAs(m)
		}):
			if mine {
				it.madePorts = append(it.madePorts, id)
			} else if !known {
				it.oldPorts = true
			}
		case mine:
			it.RemovePorts = append(it.RemovePorts, h)
		case !known && (h.Auto == nil || !*h.Auto):
			it.oldPorts = true
			if slices.ContainsFunc(it.AddPorts, func(p api.Port) bool { return p.GuestPort == h.GuestPort }) {
				it.Warnings = append(it.Warnings, fmt.Sprintf("the published port %s stays, and the file does not have it. To remove it, run: sandpit port rm %s %s",
					portText(h), cleanText(it.Sandbox.Name, 128), m.HostAddr()))
			}
		}
	}
}

// diffPorts returns the ports of want that are not published, and the
// published ports that overlap a port of want with another mapping. A port
// of want with a free host port is published when its guest port has a host
// port on the same host address. A port that the daemon published itself
// (ports.auto_publish) goes away with its program, so it is in add: the
// publish of the same port keeps it. A port of want that the daemon could not
// open is in retry.
func diffPorts(want []portfwd.Spec, have []api.Port) (add, remove, retry []api.Port) {
	removed := make([]bool, len(have))
	for _, w := range want {
		m := w.Mapping()
		i := slices.IndexFunc(have, func(h api.Port) bool {
			hm := apiMapping(h)
			if w.HostPort == 0 {
				return hm.SameGuest(m)
			}
			return hm.SameAs(m)
		})
		if i >= 0 {
			switch h := have[i]; {
			case h.State != nil && *h.State == api.PortStateFailed:
				// Keep a host port that the daemon selected.
				p := portRequest(w)
				p.HostPort = h.HostPort
				retry = append(retry, p)
			case h.Auto != nil && *h.Auto:
				add = append(add, portRequest(w))
			}
			continue
		}
		add = append(add, portRequest(w))
		for i, h := range have {
			if !removed[i] && apiMapping(h).Overlaps(m) {
				removed[i] = true
				remove = append(remove, h)
			}
		}
	}
	return add, remove, retry
}

// portText returns a port as text, for example 127.0.0.1:8080 -> 3000/tcp,
// or 127.0.0.1:(free port) -> 3000/tcp when the daemon selects the host
// port.
func portText(p api.Port) string {
	m := apiMapping(p)
	if m.HostPort != 0 {
		return m.String()
	}
	host := m.HostIP.String()
	if m.HostIP.Is6() {
		host = "[" + host + "]"
	}
	return fmt.Sprintf("%s:(free port) -> %d/%s", host, m.GuestPort, portfwd.ProtocolTCP)
}

// portLoopback tells if a port listens on a loopback address only.
func portLoopback(p api.Port) bool { return apiMapping(p).HostIP.IsLoopback() }

// diffSecrets returns the custom secrets of the entry that Apply defines
// in scope. An empty scope means a new sandbox: all secrets are new.
func diffSecrets(s *Spec, scope string, secrets []api.Secret) []SecretChange {
	var out []SecretChange
	for _, name := range sortedKeys(s.Secrets.Custom) {
		c := s.Secrets.Custom[name]
		spec := customSpec(c)
		if len(c.Env) > 0 {
			spec.Env = ptr(slices.Clone(c.Env))
		}
		ch := SecretChange{Name: name, Spec: spec, Reason: SecretNew}
		i := -1
		if scope != "" {
			i = slices.IndexFunc(secrets, func(e api.Secret) bool { return e.Scope == scope && e.Name == name })
		}
		if i >= 0 {
			e := secrets[i]
			hosts := strs(e.Hosts)
			wantEnv := slices.Sorted(slices.Values(customEnv(name, c)))
			haveEnv := slices.Sorted(slices.Values(strs(e.Env)))
			switch {
			case e.Kind != api.SecretKindCustom || !sameHosts(hosts, c.AllHosts()) || !samePlaces(e.Places, c.In) || !slices.Equal(wantEnv, haveEnv):
				ch.Reason = SecretChanged
			case e.Store == nil:
				ch.Reason = SecretNoValue
			default:
				continue
			}
		}
		out = append(out, ch)
	}
	return out
}

// customSpec returns the definition of a custom secret for the API. One host
// with no wildcard goes in Host, which each daemon knows.
func customSpec(c CustomSecret) api.CustomSecretSpec {
	spec := api.CustomSecretSpec{Prefix: c.Prefix}
	if hosts := c.AllHosts(); len(hosts) == 1 && !strings.Contains(hosts[0], "*") {
		spec.Host = &hosts[0]
	} else {
		spec.Hosts = &hosts
	}
	if len(c.In) > 0 {
		places := make([]api.SecretPlace, len(c.In))
		for i, p := range c.In {
			places[i] = api.SecretPlace(p)
		}
		spec.Places = &places
	}
	return spec
}

// specHosts and specPlaces return the hosts and the places of a definition.
func specHosts(s api.CustomSecretSpec) []string {
	if s.Host != nil {
		return append([]string{*s.Host}, strs(s.Hosts)...)
	}
	return strs(s.Hosts)
}

func specPlaces(s api.CustomSecretSpec) []string {
	if s.Places == nil {
		return nil
	}
	out := make([]string, len(*s.Places))
	for i, p := range *s.Places {
		out[i] = string(p)
	}
	return out
}

// customText names the hosts of a custom secret, and the places when they
// are not the header only.
func customText(hosts, places []string) string {
	text := "the host "
	if len(hosts) > 1 {
		text = "the hosts "
	}
	for i, h := range hosts {
		if i > 0 {
			text += ", "
		}
		text += quote(h, 128)
	}
	if len(places) > 0 && !slices.Equal(places, []string{"header"}) {
		text += " in the " + strings.Join(places, " and the ")
	}
	return text
}

// sameHosts tells if two lists have the same hosts.
func sameHosts(a, b []string) bool {
	norm := func(l []string) []string {
		out := make([]string, len(l))
		for i, h := range l {
			out[i] = normHost(h)
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	return slices.Equal(norm(a), norm(b))
}

// samePlaces tells if a secret has the places of the file. With no places in
// the file, it does not compare them: a secret of an older version has all
// places, and env up must not ask for its value again.
func samePlaces(have *[]api.SecretPlace, want []string) bool {
	if have == nil || len(want) == 0 {
		return true
	}
	h := specPlaces(api.CustomSecretSpec{Places: have})
	w := slices.Clone(want)
	slices.Sort(h)
	slices.Sort(w)
	return slices.Equal(slices.Compact(h), slices.Compact(w))
}

// normHost returns a host of a custom secret in its normal form: lower
// case with no trailing dot.
func normHost(h string) string {
	h = strings.ToLower(h)
	if host, port, ok := strings.Cut(h, ":"); ok && !strings.Contains(port, ":") && !strings.HasPrefix(h, "[") {
		return strings.TrimSuffix(host, ".") + ":" + port
	}
	return strings.TrimSuffix(h, ".")
}

// sortedKeys returns the keys of a map in order.
func sortedKeys[V any](m map[string]V) []string {
	return slices.SortedFunc(maps.Keys(m), cmp.Compare[string])
}

func ptr[T any](v T) *T { return &v }

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func strs(p *[]string) []string {
	if p == nil {
		return nil
	}
	return *p
}

func boolOr(p *bool) bool { return p != nil && *p }

func intOr(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

func int64Or(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

// mcpScope tells if the sandbox name can be the scope of an MCP server
// definition.
func mcpScope(name string) bool {
	scope, err := mcpdef.NormaliseScope(name)
	return err == nil && scope == name && scope != mcpdef.ScopeGlobal
}

// mcpDefs returns the MCP server definitions of the entry s, with no
// scope, in the order of the file.
func (f *File) mcpDefs(s *Spec) []mcpdef.Server {
	var out []mcpdef.Server
	for _, m := range f.mcpServers(s) {
		out = append(out, m.def())
	}
	return out
}

// diffMCP compares the MCP server definitions of an entry (want) with the
// definitions of the scope of its sandbox (have). It returns the
// definitions to put, the names of the definitions with the source env to
// remove, the names of the definitions of the file that do not change and
// wait for approval, and a warning for each definition of the file that
// has the name of a definition with another source.
func diffMCP(want []mcpdef.Server, have []api.McpServer, sandbox string) (add []MCPChange, remove, waiting, warns []string) {
	for _, w := range want {
		i := slices.IndexFunc(have, func(h api.McpServer) bool { return str(h.Name) == w.Name })
		if i < 0 {
			add = append(add, MCPChange{Name: w.Name, Spec: mcpSpecOf(w), Reason: MCPNew})
			continue
		}
		h := have[i]
		if h.Source == nil || *h.Source != api.McpServerSourceEnv {
			warns = append(warns, fmt.Sprintf("sandbox %s already has the MCP server %s, which did not come from an environment file, so env up does not change it. "+
				"To use the server of the file, remove it with: sandpit mcp rm %s --sandbox %s", cleanText(sandbox, 128), w.Name, w.Name, cleanText(sandbox, 128)))
			continue
		}
		if liveDef(h).SameSpec(w) {
			if h.Approved == nil || !*h.Approved {
				waiting = append(waiting, w.Name)
			}
			continue
		}
		add = append(add, MCPChange{Name: w.Name, Spec: mcpSpecOf(w), Reason: MCPChanged})
	}
	for _, h := range have {
		name := str(h.Name)
		if h.Source != nil && *h.Source == api.McpServerSourceEnv && !slices.ContainsFunc(want, func(w mcpdef.Server) bool { return w.Name == name }) {
			remove = append(remove, name)
		}
	}
	return add, remove, waiting, warns
}

// mcpSpecOf returns the put request of a definition of the file, with the
// source env.
func mcpSpecOf(d mcpdef.Server) api.McpServerSpec {
	spec := api.McpServerSpec{Transport: api.McpTransport(d.Transport), Source: ptr(api.McpServerSourceEnv)}
	text := func(s string) *string {
		if s == "" {
			return nil
		}
		return ptr(s)
	}
	list := func(l []string) *[]string {
		if len(l) == 0 {
			return nil
		}
		return ptr(slices.Clone(l))
	}
	dict := func(m map[string]string) *map[string]string {
		if len(m) == 0 {
			return nil
		}
		return ptr(maps.Clone(m))
	}
	spec.Url, spec.Headers = text(d.URL), dict(d.Headers)
	if !d.Auth.IsZero() {
		a := &api.McpAuth{Secret: text(d.Auth.Secret), Header: text(d.Auth.Header), ClientId: text(d.Auth.ClientID), Scopes: list(d.Auth.Scopes)}
		if d.Auth.Kind != "" {
			a.Kind = ptr(api.McpAuthKind(d.Auth.Kind))
		}
		if d.Auth.OAuth {
			a.Oauth = ptr(true)
		}
		spec.Auth = a
	}
	spec.Command, spec.Image, spec.Env, spec.Secrets = list(d.Command), text(d.Image), dict(d.Env), dict(d.Secrets)
	spec.NetworkAllow = list(d.NetworkAllow)
	if r := d.Resources; r != (mcpdef.Resources{}) {
		res := &api.Resources{}
		if r.CPUs > 0 {
			res.Cpus = ptr(r.CPUs)
		}
		if r.MemoryBytes > 0 {
			res.MemoryBytes = ptr(r.MemoryBytes)
		}
		if r.DiskBytes > 0 {
			res.DiskBytes = ptr(r.DiskBytes)
		}
		spec.Resources = res
	}
	spec.ToolsAllow, spec.ToolsDeny, spec.ToolPrefix = list(d.Tools.Allow), list(d.Tools.Deny), text(d.ToolPrefix)
	if d.Timeout > 0 {
		spec.TimeoutSeconds = ptr(int(d.Timeout / time.Second))
	}
	spec.Agents = list(d.Agents)
	if len(d.Forward) > 0 {
		fw := make([]api.McpForward, 0, len(d.Forward))
		for _, v := range d.Forward {
			fw = append(fw, api.McpForward(v))
		}
		spec.Forward = &fw
	}
	return spec
}

// liveDef returns the spec of a definition of the daemon in the form of
// mcpdef, to compare it with a definition of the file.
func liveDef(h api.McpServer) mcpdef.Server {
	out := mcpdef.Server{
		Name:         str(h.Name),
		Transport:    mcpdef.Transport(h.Transport),
		URL:          str(h.Url),
		Command:      strs(h.Command),
		Image:        str(h.Image),
		NetworkAllow: strs(h.NetworkAllow),
		Tools:        mcpdef.ToolFilter{Allow: strs(h.ToolsAllow), Deny: strs(h.ToolsDeny)},
		ToolPrefix:   str(h.ToolPrefix),
		Agents:       strs(h.Agents),
		Enabled:      h.Enabled == nil || *h.Enabled,
	}
	if h.Headers != nil {
		out.Headers = *h.Headers
	}
	if h.Env != nil {
		out.Env = *h.Env
	}
	if h.Secrets != nil {
		out.Secrets = *h.Secrets
	}
	if a := h.Auth; a != nil {
		out.Auth = mcpdef.Auth{Secret: str(a.Secret), Header: str(a.Header), OAuth: boolOr(a.Oauth), ClientID: str(a.ClientId), Scopes: strs(a.Scopes)}
		if a.Kind != nil {
			out.Auth.Kind = mcpdef.AuthKind(*a.Kind)
		}
		if out.Auth.Secret != "" && out.Auth.Kind == "" {
			out.Auth.Kind = mcpdef.AuthBearer
		}
	}
	if r := h.Resources; r != nil {
		out.Resources = mcpdef.Resources{CPUs: intOr(r.Cpus), MemoryBytes: int64Or(r.MemoryBytes), DiskBytes: int64Or(r.DiskBytes)}
	}
	if h.TimeoutSeconds != nil {
		out.Timeout = time.Duration(min(max(*h.TimeoutSeconds, 0), int(mcpdef.MaxTimeout/time.Second))) * time.Second
	}
	if h.Forward != nil {
		for _, v := range *h.Forward {
			out.Forward = append(out.Forward, string(v))
		}
	}
	return out
}

// mcpSensitive returns the sensitive item of an MCP server of an entry.
// It names the host of a remote server, not its URL: the path or the
// query of a URL can hold a value that must not show.
func mcpSensitive(d mcpdef.Server) string {
	var b strings.Builder
	if d.Transport == mcpdef.TransportStdio {
		var text strings.Builder
		for i, a := range d.Command {
			if i > 0 {
				text.WriteByte(' ')
			}
			if text.Len() > 512 {
				text.WriteString("...")
				break
			}
			text.WriteString(quote(a, 128))
		}
		fmt.Fprintf(&b, "MCP server %s: runs %s in a helper sandbox", d.Name, text.String())
		if d.Image != "" {
			fmt.Fprintf(&b, " of the template %s", quote(d.Image, mcpdef.MaxImage))
		}
		if len(d.NetworkAllow) > 0 {
			hosts := make([]string, 0, len(d.NetworkAllow))
			for _, h := range d.NetworkAllow {
				hosts = append(hosts, quote(h, 256))
			}
			fmt.Fprintf(&b, " that can connect to %s", strings.Join(hosts, ", "))
		}
		if len(d.Secrets) > 0 {
			names := make([]string, 0, len(d.Secrets))
			for _, k := range sortedKeys(d.Secrets) {
				names = append(names, d.Secrets[k])
			}
			fmt.Fprintf(&b, ", with the secrets %s", strings.Join(slices.Compact(slices.Sorted(slices.Values(names))), ", "))
		}
	} else {
		fmt.Fprintf(&b, "MCP server %s: connects to %s", d.Name, mcpHost(d))
		switch {
		case d.Auth.Secret != "":
			fmt.Fprintf(&b, " with the secret %s", d.Auth.Secret)
		case d.Auth.OAuth:
			b.WriteString(" with an OAuth login of the host")
		}
	}
	if len(d.Forward) > 0 {
		fmt.Fprintf(&b, "; it can send %s requests to the agent", strings.Join(slices.Sorted(slices.Values(d.Forward)), " and "))
	}
	if len(d.Agents) > 0 {
		fmt.Fprintf(&b, "; only for the agents %s", strings.Join(d.Agents, ", "))
	}
	return b.String()
}

// mcpHost returns the scheme and the host of the URL of a remote server,
// for example https://mcp.example.com.
func mcpHost(d mcpdef.Server) string {
	u, err := url.Parse(d.URL)
	if err != nil || u.Host == "" {
		return "a URL that is not valid"
	}
	return cleanText(u.Scheme+"://"+u.Host, 300)
}

// mcpSecretWarnings returns a warning for each secret that an MCP server of
// the entry names and that does not exist in the global scope, in scope or
// in secrets.custom of the entry.
func mcpSecretWarnings(s *Spec, defs []mcpdef.Server, scope string, secrets []api.Secret) []string {
	var out []string
	for _, d := range defs {
		names := []string{d.Auth.Secret}
		for _, k := range sortedKeys(d.Secrets) {
			names = append(names, d.Secrets[k])
		}
		seen := map[string]bool{}
		for _, name := range names {
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			if _, ok := s.Secrets.Custom[name]; ok {
				continue
			}
			if slices.ContainsFunc(secrets, func(e api.Secret) bool {
				return e.Name == name && (e.Scope == "global" || scope != "" && e.Scope == scope)
			}) {
				continue
			}
			out = append(out, fmt.Sprintf("the MCP server %s uses the secret %s, which does not exist; set it before the agent uses the server", d.Name, name))
		}
	}
	return out
}
