package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"net"
	goruntime "runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/internal/secrets"
	"github.com/itbm-labs/sandpit/internal/templates"
)

// Helper sandboxes (see the section Helper sandboxes of the package
// documentation).
const (
	// HelperKindMCP is the kind of a helper sandbox that runs a local
	// (stdio) MCP server.
	HelperKindMCP = "mcp"
	// LabelMCPParent is the label of a helper sandbox that holds the name
	// of its sandbox.
	LabelMCPParent = "sandpit.mcp.parent"
	// LabelMCPServer is the label of a helper sandbox that holds the key
	// of its MCP server: "<scope>/<name>".
	LabelMCPServer = "sandpit.mcp.server"
)

const (
	// helperAgent is the agent of a helper sandbox. The guest gets no
	// agent session, because the autostart of the agent is off.
	helperAgent = "shell"
	// helperHashBytes is the number of bytes of SHA-256 in the suffix of a
	// helper name that is too long: 6 hex digits.
	helperHashBytes = 3
	// defaultHelperInterval is the interval of the helper check.
	defaultHelperInterval = 15 * time.Second
	// helperStopTimeout is the stop timeout when the manager stops a
	// helper.
	helperStopTimeout = 5 * time.Second
	// helperOpPoll is the wait between two reads of an operation that
	// EnsureHelper waits for.
	helperOpPoll = 20 * time.Millisecond
	// helperTries limits the loop of EnsureHelper when other operations
	// change the helper at the same time.
	helperTries = 3
	// maxHelperStderr is the end of the error output of a helper process
	// that the manager keeps.
	maxHelperStderr = 2 << 10
	// maxStdinChunk is the largest standard input frame of a helper
	// process.
	maxStdinChunk = 64 << 10
	// helperKillGrace is the time that Kill waits after SIGTERM, and then
	// after SIGKILL.
	helperKillGrace = 2 * time.Second
	// mcpTokenPrefix starts the MCP gateway token of a sandbox
	// (Sandbox.MCPToken). 32 hex digits follow it.
	mcpTokenPrefix = "sandpit-mcp-"
	// mcpTokenHex is the number of hex digits of an MCP gateway token.
	mcpTokenHex = 32
	// maxHelperSpec limits the length of HelperInfo.Spec in a state file.
	maxHelperSpec = 64
)

// HelperInfo tells that a sandbox is a helper sandbox, and which sandbox
// it serves. The create sets it, and it does not change after that.
type HelperInfo struct {
	// Kind is the kind of the helper: HelperKindMCP or HelperKindBuild.
	Kind string `json:"kind"`
	// Parent is the name of the sandbox that the helper serves.
	Parent string `json:"parent"`
	// ParentID is the ID of that sandbox. A new sandbox with the same name
	// gets new helpers.
	ParentID string `json:"parent_id"`
	// Server is the key of the MCP server: "<scope>/<name>". A builder
	// (HelperKindBuild) has none, and it has no SecretEnv and no Spec.
	Server string `json:"server"`
	// SecretEnv maps each guest variable of the secrets of the server to
	// a secret name: the name of a credential service or of a custom
	// secret. The variable gets the placeholder of the credential binding
	// of that secret. The values are names, never secret values.
	SecretEnv map[string]string `json:"secret_env,omitempty"`
	// Spec is a digest of the parts of the server definition that the
	// helper sandbox uses. A definition with another digest needs a new
	// helper.
	Spec string `json:"spec"`
}

func (h *HelperInfo) clone() *HelperInfo {
	if h == nil {
		return nil
	}
	c := *h
	c.SecretEnv = maps.Clone(h.SecretEnv)
	return &c
}

// ServerName returns the name part of Server.
func (h *HelperInfo) ServerName() string {
	if h == nil {
		return ""
	}
	_, name, _ := strings.Cut(h.Server, "/")
	return name
}

// helperPlan is the helper part of a create request. Only EnsureHelper and
// runAgentBuild make it, so a client of the API cannot make a helper
// sandbox.
type helperPlan struct {
	info HelperInfo
	// allow are the host patterns of the network_allow list of the
	// server. The helper gets them as template rules, on top of the rules
	// of its template.
	allow []string
	image string
	env   map[string]string
	res   mcpdef.Resources
	// timeout is the time limit of one tool call of the server, or 0. It
	// is not part of the spec: the idle check reads it (helperUse).
	timeout time.Duration
}

// newHelperPlan checks the definition of a stdio MCP server and returns
// the plan of its helper sandbox, with no parent.
func newHelperPlan(srv mcpdef.Server, userAgent func(name string) bool) (*helperPlan, *Error) {
	if srv.Transport != mcpdef.TransportStdio {
		return nil, errInvalid("Only a stdio MCP server runs in a helper sandbox.", "the MCP server %s is not a stdio server", cleanText(srv.Name, 64))
	}
	if err := mcpdef.Validate(srv); err != nil {
		return nil, errInvalid("Correct the definition of the MCP server.", "the definition of the MCP server %s is not valid: %s", cleanText(srv.Name, 64), cleanText(err.Error(), maxErrText))
	}
	// mcpdef checks only the syntax of the agent names and of the image.
	for _, a := range srv.Agents {
		if _, ok := agents.Lookup(a); !ok && !userAgent(a) {
			return nil, errInvalid("Correct the agents of the MCP server. To see the agents, run: sandpit agent ls",
				"the MCP server %s names the unknown agent %s", srv.Name, cleanText(a, 64))
		}
	}
	if srv.Image != "" {
		if _, err := templates.NormaliseRef(srv.Image); err != nil {
			return nil, errInvalid("Use an image reference, oci-layout:/path[:tag] or docker-archive:/path.tar.",
				"the image of the MCP server %s is not a valid template reference: %s", srv.Name, cleanText(err.Error(), maxErrText))
		}
	}
	return &helperPlan{
		info: HelperInfo{
			Kind:      HelperKindMCP,
			Server:    srv.Key(),
			SecretEnv: maps.Clone(srv.Secrets),
			Spec:      helperSpec(srv),
		},
		allow:   slices.Clone(srv.NetworkAllow),
		image:   srv.Image,
		env:     maps.Clone(srv.Env),
		res:     srv.Resources,
		timeout: srv.Timeout,
	}, nil
}

// helperSpec returns the digest of the parts of a server definition that
// its helper sandbox uses: the key, the image, the variables, the secrets,
// the network_allow list and the resources. The command is not part of
// it: a new command applies to the next process.
func helperSpec(srv mcpdef.Server) string {
	b, err := json.Marshal(struct {
		Key       string            `json:"key"`
		Image     string            `json:"image"`
		Env       map[string]string `json:"env"`
		Secrets   map[string]string `json:"secrets"`
		Allow     []string          `json:"allow"`
		Resources mcpdef.Resources  `json:"resources"`
	}{srv.Key(), srv.Image, srv.Env, srv.Secrets, srv.NetworkAllow, srv.Resources})
	if err != nil {
		// A struct of strings, maps of strings and integers always
		// encodes.
		panic("helper spec: " + err.Error())
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

// helperName returns the name of the helper sandbox of the MCP server
// server for the sandbox parent: "<parent>-mcp-<server>". When that name
// is not a valid sandbox name, for example because it is too long, it
// returns hashedHelperName.
func helperName(parent, server string) string {
	name := parent + "-mcp-" + server
	if validateName(name) == nil {
		return name
	}
	return hashedHelperName(parent, server)
}

// hashedHelperName returns "<parent>-mcp-<server>", cut to leave space for
// a suffix, with "-" and 6 hex digits of the SHA-256 of the parent and the
// server names.
func hashedHelperName(parent, server string) string {
	sum := sha256.Sum256([]byte(parent + "\x00" + server))
	suffix := "-" + hex.EncodeToString(sum[:helperHashBytes])
	base := parent + "-mcp-" + server
	if len(base) > maxNameLen-len(suffix) {
		base = base[:maxNameLen-len(suffix)]
	}
	base = strings.TrimRight(base, "-.")
	name := base + suffix
	if validateName(name) != nil {
		name = "mcp" + suffix
	}
	return name
}

// helperResources returns the resources of a new helper sandbox: the
// resources of the server definition, else mcp.helper.resources. A zero
// value that is left gets the value of the resources setting at create.
// The CPUs and the memory are at most those of the host.
func helperResources(r mcpdef.Resources, s config.Settings) backend.Resources {
	out := backend.Resources{CPUs: r.CPUs, MemoryBytes: r.MemoryBytes, DiskBytes: r.DiskBytes}
	h := s.MCP.Helper.Resources
	if out.CPUs == 0 {
		out.CPUs = h.CPUs
	}
	if out.MemoryBytes == 0 {
		out.MemoryBytes = int64(h.Memory)
	}
	if out.DiskBytes == 0 {
		out.DiskBytes = int64(h.Disk)
	}
	out.CPUs = min(max(out.CPUs, 0), goruntime.NumCPU())
	out.MemoryBytes = max(out.MemoryBytes, 0)
	if host := hostMemory(); host > 0 {
		out.MemoryBytes = min(out.MemoryBytes, host)
	}
	out.DiskBytes = max(out.DiskBytes, 0)
	return out
}

// checkHelperDefaults checks the limits of res that come from
// mcp.helper.resources, and not from the server definition def. The store
// of the definitions checks its own limits.
func checkHelperDefaults(def mcpdef.Resources, res backend.Resources) *Error {
	switch {
	case def.MemoryBytes == 0 && res.MemoryBytes > 0 && res.MemoryBytes < minMemory:
		return badDefault("mcp.helper.resources.memory", "512MiB", "the MCP server", "--memory", res.MemoryBytes)
	case def.DiskBytes == 0 && res.DiskBytes > 0 && res.DiskBytes < minDisk:
		return badDefault("mcp.helper.resources.disk", "8GiB", "the MCP server", "--disk", res.DiskBytes)
	}
	return nil
}

// reservedLabels are the labels that only the daemon sets: those of an MCP
// helper and of the sandbox of the personal setup. Other keys that start with
// "sandpit.mcp." stay allowed: "sandpit mcp serve" gives each sandbox that it
// makes the label sandpit.mcp.created.
var reservedLabels = []string{LabelMCPParent, LabelMCPServer, LabelPersonal}

// checkReservedLabels refuses the reserved labels in the labels of a request
// that does not come from the daemon itself.
func checkReservedLabels(labels map[string]string) *Error {
	for _, k := range reservedLabels {
		if _, ok := labels[k]; ok {
			return errReservedLabel(k)
		}
	}
	return nil
}

func errReservedLabel(key string) *Error {
	return errInvalid("Only the daemon sets this label, for a sandbox that it makes itself. Use another label.", "the label key %s is reserved", key)
}

// setHelperFields sets the helper fields of a new sandbox: the helper info
// of a helper, or a new MCP gateway token for another sandbox.
func setHelperFields(sb *Sandbox, plan *helperPlan) {
	if plan == nil {
		sb.MCPToken = newMCPToken()
		return
	}
	sb.Helper = plan.info.clone()
}

// newMCPToken returns a new MCP gateway token.
func newMCPToken() string { return mcpTokenPrefix + randHex(mcpTokenHex/2) }

// validMCPToken tells if s has the form of an MCP gateway token.
func validMCPToken(s string) bool {
	hexPart, ok := strings.CutPrefix(s, mcpTokenPrefix)
	if !ok || len(hexPart) != mcpTokenHex {
		return false
	}
	for i := 0; i < len(hexPart); i++ {
		c := hexPart[i]
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// validServerKey tells if s has the form "<scope>/<name>" of an MCP server
// key: the scope global or a sandbox name, and a server name of 1 to 32
// lower-case letters, digits and hyphens that starts with a letter or a
// digit.
func validServerKey(s string) bool {
	scope, name, ok := strings.Cut(s, "/")
	if !ok || name == "" || len(name) > 32 {
		return false
	}
	if scope != secrets.ScopeGlobal && validateName(scope) != nil {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z' || c >= '0' && c <= '9':
		case c == '-' && i > 0:
		default:
			return false
		}
	}
	return true
}

// validSecretName tells if s can be the name of a secret of a helper.
func validSecretName(s string) bool {
	if s == "" || len(s) > 128 || !isAlnum(s[0]) {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isAlnum(s[i]) && s[i] != '.' && s[i] != '_' && s[i] != '-' {
			return false
		}
	}
	return true
}

// checkHelperState checks the helper fields of a state file. An MCP
// gateway token with a bad form goes, and the next start makes a new one.
// A helper has no token.
func checkHelperState(sb *Sandbox) error {
	if sb.MCPToken != "" && (sb.Helper != nil || !validMCPToken(sb.MCPToken)) {
		sb.MCPToken = ""
	}
	h := sb.Helper
	if h == nil {
		return nil
	}
	switch {
	case h.Kind != HelperKindMCP && h.Kind != HelperKindBuild:
		return &Error{Code: CodeInvalid, Message: "unknown helper kind " + quoteKey(cleanText(h.Kind, 40))}
	case validateName(h.Parent) != nil || !validID(h.ParentID):
		return &Error{Code: CodeInvalid, Message: "the helper sandbox has a bad parent"}
	case h.Kind == HelperKindBuild && (h.Server != "" || len(h.SecretEnv) > 0):
		return &Error{Code: CodeInvalid, Message: "the builder has an MCP server"}
	case h.Kind == HelperKindMCP && !validServerKey(h.Server):
		return &Error{Code: CodeInvalid, Message: "the helper sandbox has a bad MCP server key"}
	case sb.Mode != ModeMountless:
		return &Error{Code: CodeInvalid, Message: "a helper sandbox must be mountless"}
	case len(h.Spec) > maxHelperSpec || cleanText(h.Spec, maxHelperSpec) != h.Spec:
		return &Error{Code: CodeInvalid, Message: "the helper sandbox has a bad spec digest"}
	}
	for k, v := range h.SecretEnv {
		if !validEnvName(k) || !validSecretName(v) {
			return &Error{Code: CodeInvalid, Message: "the helper sandbox has a bad secret variable"}
		}
	}
	return nil
}

// helperSecretNames returns the sorted secret names of a helper.
func helperSecretNames(h *HelperInfo) []string {
	if h == nil {
		return nil
	}
	names := slices.Collect(maps.Values(h.SecretEnv))
	sort.Strings(names)
	return slices.Compact(names)
}

// helperServices returns the credential services of the secrets of a
// helper. The other secret names are custom secrets.
func helperServices(h *HelperInfo) []string {
	ok, _ := availableServices(helperSecretNames(h))
	return ok
}

// helperCustom is a credentials.CustomLookup that gives only the custom
// secrets of a helper.
type helperCustom struct {
	base  credentials.CustomLookup
	names map[string]bool
}

func (c helperCustom) Get(scope, name string) (credentials.Custom, bool) {
	if c.base == nil || !c.names[name] {
		return credentials.Custom{}, false
	}
	return c.base.Get(scope, name)
}

func (c helperCustom) List() []credentials.Custom {
	if c.base == nil {
		return nil
	}
	var out []credentials.Custom
	for _, d := range c.base.List() {
		if c.names[d.Name] {
			out = append(out, d)
		}
	}
	return out
}

// customFor returns the custom secret definitions that a sandbox binds:
// all definitions for a sandbox, and only the custom secrets of its
// secrets for a helper.
func (m *manager) customFor(h *HelperInfo) credentials.CustomLookup {
	if h == nil {
		return m.custom
	}
	names := map[string]bool{}
	for _, n := range helperSecretNames(h) {
		names[n] = true
	}
	return helperCustom{base: m.custom, names: names}
}

// helperWarnings returns the warnings of a new helper: one for each secret
// name that is not an available credential service and not a custom
// secret of the global scope.
func (m *manager) helperWarnings(h *HelperInfo) []string {
	services := helperServices(h)
	var out []string
	for _, n := range helperSecretNames(h) {
		if slices.Contains(services, n) {
			continue
		}
		if m.custom != nil {
			if _, ok := m.custom.Get(secrets.ScopeGlobal, n); ok {
				continue
			}
		}
		out = append(out, "The MCP server asks for the secret "+quoteKey(cleanText(n, 128))+
			". It is not a credential service or a custom secret of the global scope, so its variable gets no placeholder until you define it.")
	}
	return out
}

// helperRules returns the template rules of a helper: the rules of its
// template, then the network_allow patterns of the server, with no
// duplicates.
func helperRules(template, allow []string) []string {
	out := slices.Clone(template)
	for _, h := range allow {
		if !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	return out
}

// helperSecretEnv returns the guest variables of the secrets of a helper:
// each variable gets the placeholder of the binding of its secret. The
// placeholder of a variable with its own format (credentials.Binding.Vars)
// wins. A secret with no binding gives no variable.
func helperSecretEnv(sb *Sandbox) map[string]string {
	if sb.Helper == nil || sb.Creds == nil || len(sb.Helper.SecretEnv) == 0 {
		return nil
	}
	out := map[string]string{}
	for v, name := range sb.Helper.SecretEnv {
		for _, b := range sb.Creds.Bindings {
			if b.Service != name {
				continue
			}
			p := b.Placeholder
			if vp := b.Vars[v]; vp != "" {
				p = vp
			}
			if p != "" {
				out[v] = p
			}
			break
		}
	}
	return out
}

// ensureMCPToken gives a sandbox that is not a helper an MCP gateway token
// when it has none, for example a sandbox of an earlier version. It
// returns true when it made a token. The caller holds the operation lock.
func (m *manager) ensureMCPToken(e *entry) bool {
	changed := false
	m.mu.Lock()
	if !e.gone && e.sb.Helper == nil && e.sb.MCPToken == "" {
		e.sb.MCPToken = newMCPToken()
		changed = true
	}
	name := e.sb.Name
	m.mu.Unlock()
	if !changed {
		return false
	}
	if err := m.save(e); err != nil {
		m.log.Warn("cannot write the sandbox state", "sandbox", name, "err", err)
	}
	return true
}

// helperUse is the use of a helper sandbox. It is guarded by manager.mu.
type helperUse struct {
	// used is the time of the last EnsureHelper or StartHelperProcess.
	used time.Time
	// timeout is the time limit of one tool call of the server at the
	// last EnsureHelper, or 0.
	timeout time.Duration
	// procs are the processes of StartHelperProcess that did not end.
	procs map[*HelperProcess]struct{}
}

// touchHelper records a use of a helper sandbox for a server whose tool
// calls have the time limit timeout (0 for mcp.call_timeout).
func (m *manager) touchHelper(e *entry, timeout time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e.helper == nil {
		e.helper = &helperUse{procs: map[*HelperProcess]struct{}{}}
	}
	e.helper.used = time.Now()
	e.helper.timeout = timeout
}

// markHelperStop marks the processes of a helper sandbox as stopped by the
// host, before the manager stops or removes the helper. Their end is then
// not a failure of the MCP server.
func (m *manager) markHelperStop(e *entry) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if e.helper == nil {
		return
	}
	for p := range e.helper.procs {
		p.byHost.Store(true)
	}
}

// helperIdleLocked tells if a running helper had no use for idle: no
// EnsureHelper, no data to or from a process, and no process that waits
// for an answer. A process waits for an answer when its last input is
// newer than its last output and not older than callTimeout, or than the
// time limit of a tool call of the server when that is longer. The caller
// holds m.mu.
func helperIdleLocked(e *entry, now time.Time, idle, callTimeout time.Duration) bool {
	last := e.sb.StartedAt
	if e.helper != nil {
		if e.helper.used.After(last) {
			last = e.helper.used
		}
		busy := max(callTimeout, e.helper.timeout)
		for p := range e.helper.procs {
			w, r := p.activity()
			if w.After(r) && now.Sub(w) < busy {
				return false
			}
			if w.After(last) {
				last = w
			}
			if r.After(last) {
				last = r
			}
		}
	}
	return now.Sub(last) >= idle
}

// lockHelperKey takes the lock of EnsureHelper for one parent and server.
// It returns the function that releases it.
func (m *manager) lockHelperKey(ctx context.Context, key string) (func(), error) {
	m.mu.Lock()
	l := m.helperLocks[key]
	if l == nil {
		l = &keyLock{ch: make(chan struct{}, 1)}
		m.helperLocks[key] = l
	}
	l.refs++
	m.mu.Unlock()
	release := func() {
		m.mu.Lock()
		l.refs--
		if l.refs == 0 && m.helperLocks[key] == l {
			delete(m.helperLocks, key)
		}
		m.mu.Unlock()
	}
	select {
	case l.ch <- struct{}{}:
		return func() {
			<-l.ch
			release()
		}, nil
	case <-ctx.Done():
		release()
		return nil, ctx.Err()
	}
}

// keyLock is a lock of lockHelperKey. refs is guarded by manager.mu.
type keyLock struct {
	ch   chan struct{}
	refs int
}

// findHelper returns the helper of a parent for a server name, or nil.
func (m *manager) findHelper(parentID, server string) *entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.findHelperLocked(parentID, server)
}

func (m *manager) findHelperLocked(parentID, server string) *entry {
	var found *entry
	for _, e := range m.byID {
		h := e.sb.Helper
		if e.gone || h == nil || h.ParentID != parentID || h.ServerName() != server {
			continue
		}
		// Two helpers for one server can exist only for a short time;
		// take the newest.
		if found == nil || e.sb.CreatedAt.After(found.sb.CreatedAt) {
			found = e
		}
	}
	return found
}

// freeHelperName returns the name of a new helper: helperName, else
// hashedHelperName when another sandbox has that name.
func (m *manager) freeHelperName(parent, server string) (string, *Error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, n := range []string{helperName(parent, server), hashedHelperName(parent, server)} {
		if m.byName[n] == nil {
			return n, nil
		}
	}
	return "", newError(CodeConflict, "Remove the sandbox that has the name "+helperName(parent, server)+".",
		"the names of the helper sandbox of the MCP server %s for sandbox %s are taken", server, parent)
}

// helperName returns the name of the helper sandbox of a server for a
// sandbox (HelperName).
func (m *manager) helperName(parent, server string) string {
	if i := strings.LastIndexByte(server, '/'); i >= 0 {
		server = server[i+1:]
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if pe := m.byName[parent]; pe != nil && !pe.gone {
		if he := m.findHelperLocked(pe.sb.ID, server); he != nil {
			return he.sb.Name
		}
	}
	return helperName(parent, server)
}

// waitOp waits until an operation ends. It returns the error of an
// operation that failed.
func (m *manager) waitOp(ctx context.Context, opID string) error {
	t := time.NewTicker(helperOpPoll)
	defer t.Stop()
	for {
		op, err := m.operation(opID)
		if err != nil {
			return err
		}
		if !op.FinishedAt.IsZero() {
			if op.State != OpFailed {
				return nil
			}
			if op.Err != nil {
				return op.Err
			}
			return newError(CodeInternal, "", "the operation %s failed", op.ID)
		}
		select {
		case <-ctx.Done():
			return asError(ctx.Err(), CodeUnavailable)
		case <-m.ctx.Done():
			return errClosed()
		case <-t.C:
		}
	}
}

// ensureHelper implements Manager.EnsureHelper.
func (m *manager) ensureHelper(ctx context.Context, parentKey string, srv mcpdef.Server) (string, error) {
	plan, xerr := newHelperPlan(srv, m.agents.Has)
	if xerr != nil {
		return "", xerr
	}
	pe, xerr := m.lookup(parentKey)
	if xerr != nil {
		return "", xerr
	}
	parent, _ := m.snapshot(pe)
	if parent.Helper != nil {
		return "", errInvalid("Give the sandbox of the agent, not a helper sandbox.",
			"sandbox %s is a helper sandbox, and a helper sandbox cannot have helper sandboxes", parent.Name)
	}
	plan.info.Parent, plan.info.ParentID = parent.Name, parent.ID
	unlock, err := m.lockHelperKey(ctx, parent.ID+"/"+srv.Name)
	if err != nil {
		return "", asError(err, CodeUnavailable)
	}
	defer unlock()
	for range helperTries {
		cur, _ := m.snapshot(pe)
		if xerr := m.checkGone(pe); xerr != nil {
			return "", xerr
		}
		if xerr := m.checkHelperParent(pe, cur, srv.Name); xerr != nil {
			return "", xerr
		}
		he := m.findHelper(parent.ID, srv.Name)
		if he == nil {
			return m.createHelper(ctx, cur, plan)
		}
		hsb, _ := m.snapshot(he)
		if !sameHelper(hsb.Helper, plan.info) || hsb.State == StateRemoving || hsb.State == StateError && hsb.Repair != "" {
			// The definition changed, or the helper cannot start before a
			// repair (repair.go): the helper goes, and a new helper comes
			// in the next pass.
			if err := m.removeHelper(ctx, hsb); err != nil {
				return "", err
			}
			continue
		}
		return m.startHelper(ctx, he, hsb, plan.timeout)
	}
	return "", newError(CodeConflict, "Try again.", "the helper sandbox of the MCP server %s for sandbox %s changed during the request", srv.Name, parent.Name)
}

// checkHelperParent refuses to start the MCP server server for the sandbox
// sb of e when no process of its guest can use it. A hook of a kit can use
// it, before the sandbox has the state running (guestServes).
func (m *manager) checkHelperParent(e *entry, sb *Sandbox, server string) *Error {
	if sb.State == StateRunning {
		return nil
	}
	if _, xerr := m.guestRuntime(e); xerr == nil {
		return nil
	}
	if sb.State == StateStarting {
		return newError(CodeConflict, "Wait for the start of the sandbox, then try again.",
			"sandbox %s does not run yet, so its MCP server %s cannot start", sb.Name, server)
	}
	return newError(CodeConflict, "Start the sandbox first: sandpit start "+sb.Name,
		"sandbox %s does not run, so its MCP server %s cannot start", sb.Name, server)
}

// sameHelper tells if a helper is the helper of a plan.
func sameHelper(have *HelperInfo, want HelperInfo) bool {
	return have != nil && have.Kind == want.Kind && have.Parent == want.Parent && have.ParentID == want.ParentID &&
		have.Server == want.Server && have.Spec == want.Spec
}

// createHelper makes and starts a new helper.
func (m *manager) createHelper(ctx context.Context, parent *Sandbox, plan *helperPlan) (string, error) {
	name, xerr := m.freeHelperName(parent.Name, plan.info.ServerName())
	if xerr != nil {
		return "", xerr
	}
	res := helperResources(plan.res, m.settings())
	if xerr := checkHelperDefaults(plan.res, res); xerr != nil {
		return "", xerr
	}
	req := CreateRequest{
		Agent:     helperAgent,
		Name:      name,
		Mode:      ModeMountless,
		Template:  plan.image,
		Backend:   parent.Backend,
		Resources: res,
		Env:       maps.Clone(plan.env),
		Start:     true,
		Labels:    map[string]string{LabelMCPParent: parent.Name, LabelMCPServer: plan.info.Server},
		helper:    plan,
	}
	m.log.Info("making an MCP helper sandbox", "sandbox", name, "parent", parent.Name, "server", plan.info.Server)
	op, err := m.create(ctx, req)
	if err != nil {
		return "", err
	}
	if err := m.waitOp(ctx, op.ID); err != nil {
		return "", err
	}
	if e, xerr := m.lookup(name); xerr == nil {
		m.touchHelper(e, plan.timeout)
	}
	return name, nil
}

// startHelper starts a helper that does not run. timeout is the time limit
// of one tool call of the server (touchHelper).
func (m *manager) startHelper(ctx context.Context, e *entry, sb *Sandbox, timeout time.Duration) (string, error) {
	m.mu.Lock()
	running := sb.State == StateRunning && e.rt != nil
	m.mu.Unlock()
	if !running {
		op, err := m.start(ctx, sb.ID)
		if err != nil {
			return "", err
		}
		if err := m.waitOp(ctx, op.ID); err != nil {
			return "", err
		}
	}
	m.touchHelper(e, timeout)
	return sb.Name, nil
}

// removeHelper removes a helper with force and waits for the remove.
func (m *manager) removeHelper(ctx context.Context, sb *Sandbox) error {
	m.log.Info("removing an MCP helper sandbox to make it again", "sandbox", sb.Name)
	op, err := m.remove(ctx, sb.ID, true)
	if err != nil {
		if xerr := asError(err, CodeInternal); xerr.Code == CodeNotFound {
			return nil
		}
		return err
	}
	return m.waitOp(ctx, op.ID)
}

// kickHelpers asks the helper loop for a check now.
func (m *manager) kickHelpers() {
	select {
	case m.helperKick <- struct{}{}:
	default:
	}
}

// helperLoop checks the helper sandboxes at each interval and at each
// kick, until Close (checkHelpers).
func (m *manager) helperLoop() {
	interval := m.helperInterval
	if interval <= 0 {
		interval = defaultHelperInterval
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-t.C:
		case <-m.helperKick:
		}
		m.checkHelpers()
	}
}

// helperJob is a stop or a forced remove of a helper.
type helperJob struct {
	id, name, reason string
	remove           bool
}

// checkHelpers makes the helpers follow their sandboxes. It removes with
// force a helper whose sandbox is gone. It stops a running helper whose
// sandbox does not run, and a running helper that had no use for
// mcp.helper.idle_timeout (when the setting is not 0). It also removes the
// builder of an agent template whose sandbox is not being made any more:
// the create removes its builder, but a daemon that stops cannot.
func (m *manager) checkHelpers() {
	s := m.settings()
	idle, callTimeout := s.MCPHelperIdleTimeout(), s.MCPCallTimeout()
	now := time.Now()
	var jobs []helperJob
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	for id, e := range m.byID {
		h := e.sb.Helper
		if h == nil || e.gone || m.helperJobs[id] {
			continue
		}
		p := m.byID[h.ParentID]
		switch {
		case p == nil || p.gone || p.sb.Name != h.Parent || p.sb.State == StateRemoving,
			h.Kind == HelperKindBuild && p.sb.State != StateCreating:
			if e.sb.State != StateRemoving {
				jobs = append(jobs, helperJob{id: id, name: e.sb.Name, reason: "its sandbox is gone", remove: true})
			}
		case h.Kind == HelperKindBuild, e.sb.State != StateRunning:
		case p.sb.State != StateRunning && p.sb.State != StateStarting:
			jobs = append(jobs, helperJob{id: id, name: e.sb.Name, reason: "its sandbox does not run"})
		case idle > 0 && helperIdleLocked(e, now, idle, callTimeout):
			jobs = append(jobs, helperJob{id: id, name: e.sb.Name, reason: "it had no MCP request for " + idle.String()})
		}
	}
	for _, j := range jobs {
		m.helperJobs[j.id] = true
	}
	m.mu.Unlock()
	for _, j := range jobs {
		m.runHelperJob(j)
	}
}

// runHelperJob starts the operation of a job, and clears the mark of the
// job when the operation ends.
func (m *manager) runHelperJob(j helperJob) {
	done := func() {
		m.mu.Lock()
		delete(m.helperJobs, j.id)
		m.mu.Unlock()
	}
	var op *Operation
	var err error
	if j.remove {
		m.log.Info("removing an MCP helper sandbox", "sandbox", j.name, "reason", j.reason)
		op, err = m.remove(m.ctx, j.id, true)
	} else {
		m.log.Info("stopping an MCP helper sandbox", "sandbox", j.name, "reason", j.reason)
		op, err = m.stop(m.ctx, j.id, helperStopTimeout)
	}
	if err != nil {
		m.log.Debug("cannot change an MCP helper sandbox", "sandbox", j.name, "err", err)
		done()
		return
	}
	if !m.goBackground(func() {
		defer done()
		_ = m.waitOp(m.ctx, op.ID)
	}) {
		done()
	}
}

// startHelperProcess implements Manager.StartHelperProcess.
func (m *manager) startHelperProcess(ctx context.Context, key string, argv []string, env map[string]string) (*HelperProcess, error) {
	e, xerr := m.lookup(key)
	if xerr != nil {
		return nil, xerr
	}
	sb, _ := m.snapshot(e)
	if sb.Helper == nil {
		return nil, errInvalid("Give the name of an MCP helper sandbox.", "sandbox %s is not a helper sandbox", sb.Name)
	}
	return m.startHelperExec(ctx, sb.ID, ExecRequest{Cmd: argv, Env: env})
}

// startHelperExec starts the process of req in the helper sandbox id. The
// process has standard input and no terminal.
func (m *manager) startHelperExec(ctx context.Context, id string, req ExecRequest) (*HelperProcess, error) {
	e, xerr := m.lookup(id)
	if xerr != nil {
		return nil, xerr
	}
	req.Stdin, req.TTY = true, false
	x, err := m.exec(ctx, id, req)
	if err != nil {
		return nil, err
	}
	conn, err := m.attach(ctx, x.ID)
	if err != nil {
		// The attach starts the process. When the stream fails after
		// that, the process runs with no stream.
		m.killGuestExec(x.ID)
		return nil, err
	}
	p := newHelperProcess(conn)
	p.killGuest = func() { m.killGuestExec(x.ID) }
	m.mu.Lock()
	gone := e.gone
	if !gone {
		if e.helper == nil {
			e.helper = &helperUse{procs: map[*HelperProcess]struct{}{}}
		}
		e.helper.used = time.Now()
		e.helper.procs[p] = struct{}{}
		p.onEnd = func() {
			m.mu.Lock()
			delete(e.helper.procs, p)
			m.mu.Unlock()
		}
	}
	m.mu.Unlock()
	go p.readLoop()
	if gone {
		p.Kill()
		return nil, errNotFound(id)
	}
	return p, nil
}

// killGuestExec sends SIGKILL to an exec of a helper sandbox with a guest
// call, in the background. The guest keeps a process whose attach stream
// closed, so a stream that ended with no exit frame can leave the process
// running: for example when the guest dropped a slow stream, or when Kill
// closed a stream that the guest did not read. An exec that ended, or a
// helper that does not run, makes the call fail, and that is not an error.
func (m *manager) killGuestExec(execID string) {
	m.goBackground(func() {
		_, rt, gid, _, xerr := m.findExec(execID)
		if xerr != nil {
			return
		}
		ctx, cancel := context.WithTimeout(m.ctx, helperKillGrace)
		defer cancel()
		_, _ = rt.call(ctx, guestproto.Request{Op: guestproto.OpExecSignal, ExecID: gid, Signal: "SIGKILL"})
	})
}

// HelperProcess is a process in a helper sandbox (StartHelperProcess). It
// has standard input and output, and no terminal. Its methods are safe for
// concurrent use. The output and the exit code are untrusted guest data.
type HelperProcess struct {
	conn   net.Conn
	stdin  *helperStdin
	stdout *io.PipeReader
	outW   *io.PipeWriter
	// onEnd runs when the process ends. startHelperProcess sets it before
	// readLoop starts.
	onEnd func()
	// killGuest stops the process in the guest with a guest call, when its
	// stream ended with no exit frame (killGuestExec). startHelperProcess
	// sets it before readLoop starts.
	killGuest func()

	// wmu serialises the frames that the daemon writes.
	wmu sync.Mutex

	done chan struct{}
	// code is the exit code. readLoop sets it before it closes done.
	code int

	errMu  sync.Mutex
	errBuf []byte

	byHost    atomic.Bool
	killOnce  sync.Once
	lastWrite atomic.Int64
	lastRead  atomic.Int64
}

func newHelperProcess(conn net.Conn) *HelperProcess {
	r, w := io.Pipe()
	p := &HelperProcess{conn: conn, stdout: r, outW: w, done: make(chan struct{}), code: -1}
	p.stdin = &helperStdin{p: p}
	return p
}

// Stdin returns the standard input of the process. Close closes the
// standard input. A write after the end of the process fails with
// io.ErrClosedPipe.
func (p *HelperProcess) Stdin() io.WriteCloser { return p.stdin }

// Stdout returns the standard output of the process. It ends with io.EOF
// when the process ends. Close stops the reads: the process keeps
// running, and its later output is lost.
func (p *HelperProcess) Stdout() io.ReadCloser { return p.stdout }

// Stderr returns the end of the error output of the process: at most
// 2 KiB. It is guest data: clean it before you show it.
func (p *HelperProcess) Stderr() string {
	p.errMu.Lock()
	defer p.errMu.Unlock()
	return string(p.errBuf)
}

// Done is closed when the process ended, or when its stream to the guest
// closed.
func (p *HelperProcess) Done() <-chan struct{} { return p.done }

// ExitCode returns the exit code of the process. It is -1 while the
// process runs, and when the stream to the guest closed before the guest
// sent the exit code.
func (p *HelperProcess) ExitCode() int {
	select {
	case <-p.done:
		return p.code
	default:
		return -1
	}
}

// Wait waits until the process ends, and returns ExitCode.
func (p *HelperProcess) Wait() int {
	<-p.done
	return p.code
}

// StoppedByHost tells that the manager stopped or removed the helper
// sandbox of the process. The end of such a process is not a failure of
// the MCP server.
func (p *HelperProcess) StoppedByHost() bool { return p.byHost.Load() }

// Kill stops the process: it sends SIGTERM, and SIGKILL after 2 seconds.
// It closes Stdout at once, and the stream to the guest when the process
// ends, or after 2 more seconds. A stream that closes with no exit code
// sends SIGKILL again with a guest call.
func (p *HelperProcess) Kill() {
	p.killOnce.Do(func() {
		_ = p.stdout.Close()
		select {
		case <-p.done:
			return
		default:
		}
		go func() {
			defer p.conn.Close()
			for _, sig := range []string{"SIGTERM", "SIGKILL"} {
				data, _ := json.Marshal(guestproto.Signal{Signal: sig})
				// A write can wait for a write of the standard input.
				// Close of the stream stops both.
				go func() { _ = p.writeFrame(guestproto.FrameSignal, data) }()
				t := time.NewTimer(helperKillGrace)
				select {
				case <-p.done:
					t.Stop()
					return
				case <-t.C:
				}
			}
		}()
	})
}

// activity returns the times of the last input and of the last output.
func (p *HelperProcess) activity() (write, read time.Time) {
	if n := p.lastWrite.Load(); n != 0 {
		write = time.Unix(0, n)
	}
	if n := p.lastRead.Load(); n != 0 {
		read = time.Unix(0, n)
	}
	return write, read
}

// writeFrame writes an attach frame to the guest.
func (p *HelperProcess) writeFrame(typ byte, data []byte) error {
	select {
	case <-p.done:
		return io.ErrClosedPipe
	default:
	}
	p.wmu.Lock()
	defer p.wmu.Unlock()
	return guestproto.WriteTyped(p.conn, typ, data)
}

// addStderr keeps the end of the error output.
func (p *HelperProcess) addStderr(b []byte) {
	p.errMu.Lock()
	defer p.errMu.Unlock()
	if len(b) >= maxHelperStderr {
		p.errBuf = append(p.errBuf[:0], b[len(b)-maxHelperStderr:]...)
		return
	}
	if over := len(p.errBuf) + len(b) - maxHelperStderr; over > 0 {
		p.errBuf = append(p.errBuf[:0], p.errBuf[over:]...)
	}
	p.errBuf = append(p.errBuf, b...)
}

// readLoop reads the attach frames of the guest until the exit frame or
// the end of the stream.
func (p *HelperProcess) readLoop() {
	code := -1
	defer func() {
		p.code = code
		_ = p.outW.Close()
		_ = p.conn.Close()
		if code < 0 && !p.byHost.Load() && p.killGuest != nil {
			// The process can still run in the guest.
			p.killGuest()
		}
		if p.onEnd != nil {
			p.onEnd()
		}
		close(p.done)
	}()
	code = demuxHelperFrames(p.conn, p.outW, p.addStderr, func() { p.lastRead.Store(time.Now().UnixNano()) })
}

// demuxHelperFrames reads the attach frames of a process from r. It writes
// the standard output to out, and gives the error output to errOut. It
// calls onOut for each output frame. When a write to out fails, it drops
// the rest of the output and reads on. It returns the exit code of the
// exit frame, or -1 when the stream ends with no valid exit frame.
// guestproto.ReadTyped limits each frame to guestproto.MaxFrame.
func demuxHelperFrames(r io.Reader, out io.Writer, errOut func([]byte), onOut func()) int {
	discard := false
	for {
		typ, data, err := guestproto.ReadTyped(r)
		if err != nil {
			return -1
		}
		switch typ {
		case guestproto.FrameStdout:
			if onOut != nil {
				onOut()
			}
			if !discard && len(data) > 0 {
				if _, err := out.Write(data); err != nil {
					discard = true
				}
			}
		case guestproto.FrameStderr:
			if len(data) > 0 {
				errOut(data)
			}
		case guestproto.FrameExit:
			var x struct {
				ExitCode *int `json:"exit_code"`
			}
			if json.Unmarshal(data, &x) != nil || x.ExitCode == nil {
				return -1
			}
			return *x.ExitCode
		}
	}
}

// helperStdin is the standard input of a helper process.
type helperStdin struct {
	p    *HelperProcess
	once sync.Once
}

func (w *helperStdin) Write(b []byte) (int, error) {
	w.p.lastWrite.Store(time.Now().UnixNano())
	n := 0
	for len(b) > 0 {
		chunk := b[:min(len(b), maxStdinChunk)]
		if err := w.p.writeFrame(guestproto.FrameStdin, chunk); err != nil {
			return n, err
		}
		n += len(chunk)
		b = b[len(chunk):]
	}
	return n, nil
}

// Close closes the standard input of the process. It is not an error
// after the end of the process.
func (w *helperStdin) Close() error {
	var err error
	w.once.Do(func() {
		err = w.p.writeFrame(guestproto.FrameCloseStdin, nil)
		select {
		case <-w.p.done:
			err = nil
		default:
		}
	})
	return err
}
