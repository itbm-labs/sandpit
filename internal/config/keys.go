package config

import (
	"cmp"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/nearest"
)

// KeyType is the type of the value of a key.
type KeyType string

// The types of the keys.
const (
	TypeBool     KeyType = "true or false"
	TypeNumber   KeyType = "number"
	TypeSize     KeyType = "size"
	TypeDuration KeyType = "duration"
	TypeText     KeyType = "text"
	TypeRate     KeyType = "rate limit"
	// TypeDecimal is a number that can have a decimal point, for example a
	// price.
	TypeDecimal KeyType = "decimal number"
	// TypeTokens is a number of tokens, for example 20M.
	TypeTokens KeyType = "number of tokens"
	// TypeTexts is a list of texts.
	TypeTexts KeyType = "list"
	// TypeEntries is a list of maps, for example event_sinks.
	TypeEntries KeyType = "list of entries"
	// TypeMap is a map with names that the user selects, for example
	// agents. Key.Elem is the type of its values.
	TypeMap KeyType = "map"
	// TypeEntry is an entry of a map with keys that Sandpit knows, for
	// example agent_models.claude, which has the key provider.
	TypeEntry KeyType = "entry"
)

// Applies tells when a change of a key has an effect.
type Applies string

// The times at which a change has an effect. See Live.
const (
	AppliesNow     Applies = "at once"
	AppliesNew     Applies = "to new sandboxes"
	AppliesStart   Applies = "at the next start of a sandbox"
	AppliesRestart Applies = "after a restart of the daemon"
)

// Key is one key of the settings file: a value, a list, a map, or an entry
// of a map such as agents.claude.
type Key struct {
	// Name is the name of the key with its parents, for example
	// approvals.timeout.
	Name string
	Type KeyType
	// Elem is the type of the values of a TypeMap.
	Elem KeyType
	// Applies tells when a change has an effect.
	Applies Applies
	// Doc is a short description.
	Doc string
	// HostOnly tells that the key names a program or a file of the host,
	// opens the host to other computers, or turns off the check of the host
	// files. The API lets only a client of the
	// same computer change it.
	HostOnly bool
	// path has the names of Name. The last name of an entry of a map can
	// have a dot.
	path []string
	// fields are the keys of each entry of a TypeMap with entries of the
	// type TypeEntry.
	fields []Key
}

// keyInfo has the text of each key. TestKeys makes sure that it has each
// key of Settings, and docs/configuration.md has more about each key.
var keyInfo = map[string]struct {
	applies Applies
	doc     string
}{
	"backend":                         {AppliesNew, "The backend: auto, gvisor, libkrun, vz, microvm, openvmm or a driver plug-in."},
	"resources.cpus":                  {AppliesNew, "The CPU limit. 0 means half of the host CPUs."},
	"resources.memory":                {AppliesNew, "The memory limit. 0 means half of the host memory. On macOS, 0 means a quarter, but at least 4 GiB."},
	"resources.disk":                  {AppliesNew, "The disk limit."},
	"approvals.enabled":               {AppliesNow, "Ask you about connections that no rule matches."},
	"approvals.timeout":               {AppliesNow, "The time to wait for an answer. With no answer, the decision is deny."},
	"docker":                          {AppliesNew, "Turn on Docker Engine in the sandbox."},
	"agent_context":                   {AppliesStart, "Tell the agent about its sandbox in its instruction file."},
	"docker_container_ca":             {AppliesStart, "Give the CA certificate of Sandpit to the containers and the image builds in the sandbox."},
	"host_time_zone":                  {AppliesStart, "Give the name of the time zone of the host to the sandbox, in the variable TZ."},
	"agent_setup":                     {AppliesStart, "Answer the questions of the first start of each agent. The name * is for all other agents."},
	"agent_config":                    {AppliesStart, "share gives the sandbox a read-only copy of your own instructions, skills and commands for its agent. off gives no copy."},
	"personal.enabled":                {AppliesNew, "Use your personal setup. false keeps the other keys."},
	"personal.dotfiles":               {AppliesNew, "A Git repository, or a folder of the host, with your dotfiles."},
	"personal.install":                {AppliesNew, "The command that installs the dotfiles in the sandbox."},
	"personal.packages":               {AppliesNew, "Packages of the Linux distribution of the template."},
	"personal.shell":                  {AppliesNew, "The login shell, for example zsh."},
	"personal.git.name":               {AppliesStart, "The name of your Git identity. Empty means the name of the Git configuration of the host."},
	"personal.git.email":              {AppliesStart, "The e-mail address of your Git identity. Empty means the address of the Git configuration of the host."},
	"personal.git.sign":               {AppliesStart, "Sign commits and tags with the first key of your SSH agent."},
	"personal.env":                    {AppliesStart, "Environment variables for each sandbox. A variable of the sandbox wins."},
	"clipboard.copy":                  {AppliesNow, "What to do when a program in a sandbox copies text in a terminal session: ask, on or off."},
	"clipboard.paste_images":          {AppliesNow, "Paste the image of your clipboard into an agent with Ctrl-V."},
	"runsc.path":                      {AppliesStart, "The runsc binary of gVisor. Empty means the binary of the package."},
	"runsc.platform":                  {AppliesStart, "The gVisor platform."},
	"runsc.extra_flags":               {AppliesStart, "Extra flags of each runsc command."},
	"hooks.create":                    {AppliesNow, "Programs that run when a sandbox is made."},
	"hooks.start":                     {AppliesNow, "Programs that run when a sandbox starts."},
	"hooks.stop":                      {AppliesNow, "Programs that run when a sandbox stops."},
	"hooks.notify":                    {AppliesNow, "Programs that run for each notification."},
	"agent_hooks":                     {AppliesStart, "Add a hook of Sandpit to each agent program, so that the agent tells when it works, waits or finished."},
	"notifications.desktop":           {AppliesNow, "auto shows the notifications on the desktop: in the desktop app while it runs, else from the daemon. off shows none there."},
	"notifications.terminal":          {AppliesNow, "auto shows a notification in an attached terminal only when no desktop shows it. on always shows it there, and off never."},
	"notifications.events":            {AppliesNow, "The events that cause a notification. An empty list turns the notifications off."},
	"decision_hooks":                  {AppliesRestart, "Programs or URLs that decide about connections that no rule matches."},
	"network.upstream_ca_file":        {AppliesRestart, "A PEM file with more trusted CA certificates for upstream TLS."},
	"network.upstream_proxy":          {AppliesNow, "The HTTP, HTTPS or SOCKS5 proxy for outbound connections. Empty means the proxy variables of the daemon, then the system proxy on macOS and Windows."},
	"network.no_proxy":                {AppliesNow, "The hosts that the daemon connects to with no proxy, for example intranet.example.com and 10.0.0.0/8."},
	"network.upstream_proxy_resolves": {AppliesNow, "Let the upstream proxy resolve the names that the host cannot resolve."},
	"agents":                          {AppliesNew, "The template or the version of each agent. The text of an entry is the template."},
	"agent_models":                    {AppliesNew, "The model server of each agent, in place of its model service."},
	"agent_ask":                       {AppliesNew, "Keep the permission prompts of an agent."},
	"microvm.libkrun_path":            {AppliesStart, "The libkrun library, for development builds."},
	"microvm.kernel_path":             {AppliesStart, "The guest kernel, for development builds."},
	"microvm.openvmm_path":            {AppliesStart, "The openvmm.exe program on Windows."},
	"microvm.windows_appcontainer":    {AppliesStart, "Run the processes of the OpenVMM backend in an AppContainer."},
	"ssh_agent.socket":                {AppliesNow, "The socket of the SSH agent of the host. Empty means the first good socket of a fixed list."},
	"file_events.enabled":             {AppliesStart, "Send the file events of the host to the sandbox."},
	"file_events.max_watches":         {AppliesStart, "The maximum number of folders to watch for each sandbox."},
	"ports.auto_publish":              {AppliesNow, "What to do with a port that a program in a sandbox listens on: off, ask or on."},
	"clone.auto_fetch":                {AppliesNow, "Get the commits of a sandbox in clone mode into your repository."},
	"clone.origin":                    {AppliesNew, "Give the clone the remote origin of your repository, with no credentials in the URL."},
	"guard.revert_git_config":         {AppliesStart, "Undo a change of the Git config that makes Git run a program on the host."},
	"guard.host_files":                {AppliesStart, "Compare the workspace files that run programs on the host with the start of the session."},
	"templates.base_image":            {AppliesNew, "The base image of the official templates."},
	"templates.build_cache_size":      {AppliesNow, "The maximum size of the build cache. 0 turns the build cache off."},
	"oauth.browser_shim":              {AppliesStart, "Open the URLs of a sandbox in the browser of the host."},
	"oauth.open_command":              {AppliesNow, "The host command that opens a URL."},
	"mirror.enabled":                  {AppliesStart, "Turn on the registry mirror for Docker Engine in the sandbox."},
	"mirror.max_size":                 {AppliesNow, "The maximum size of the cache of the registry mirror. 0 turns the cache off."},
	"mirror.host_credentials":         {AppliesNow, "Let the registry mirror use your registry credentials on the host."},
	"mirror.upstreams":                {AppliesNow, "The registries to pull from in place of others, for example docker.io: https://mirror.example.com/hub."},
	"history.keep":                    {AppliesNow, "Keep the conversations of the agents on this computer when a sandbox stops or goes."},
	"history.max_size":                {AppliesNow, "The maximum size of the conversation history. 0 means no limit."},
	"history.max_age":                 {AppliesNow, "The time to keep a conversation after its last change. 0 means no limit."},
	"usage.prices":                    {AppliesNow, "The prices of each model in US dollars for one million tokens."},
	"usage.budget.tokens":             {AppliesNow, "The largest number of tokens of each sandbox, for example 20M. 0 means no limit."},
	"usage.budget.cost_usd":           {AppliesNow, "The largest estimated cost of each sandbox in US dollars. 0 means no limit."},
	"usage.budget.period":             {AppliesNow, "When the budget starts again: day, month or total (never)."},
	"usage.budget.action":             {AppliesNow, "What happens after the budget: alert tells you, and block also refuses more requests to the model APIs."},
	"remote.ssh":                      {AppliesRestart, "Make the remote socket for clients over SSH."},
	"remote.tls.listen":               {AppliesRestart, "The address of the TLS listener. Empty means no listener."},
	"remote.tls.names":                {AppliesRestart, "The names of the server certificate that the daemon makes."},
	"remote.tls.cert_file":            {AppliesRestart, "The PEM file of your own server certificate."},
	"remote.tls.key_file":             {AppliesRestart, "The PEM file of the private key of your own server certificate."},
	"remote.tls.client_ca_file":       {AppliesRestart, "The PEM file of your own CA for client certificates."},
	"remote.http.listen":              {AppliesRestart, "The loopback address of the HTTP listener, for a tunnel or a reverse proxy. Empty means no listener."},
	"mcp.gateway":                     {AppliesStart, "Turn on the MCP gateway in the sandbox."},
	"mcp.call_timeout":                {AppliesNow, "The longest time of one MCP request."},
	"mcp.max_result":                  {AppliesNow, "The largest result of one MCP request."},
	"mcp.helper.resources.cpus":       {AppliesNow, "The CPU limit of a new MCP helper sandbox. 0 means resources.cpus."},
	"mcp.helper.resources.memory":     {AppliesNow, "The memory limit of a new MCP helper sandbox. 0 means resources.memory."},
	"mcp.helper.resources.disk":       {AppliesNow, "The disk limit of a new MCP helper sandbox. 0 means resources.disk."},
	"mcp.helper.idle_timeout":         {AppliesNow, "Stop an MCP helper sandbox after this time with no request. 0 means never."},
	"signatures":                      {AppliesNow, "The keys that must sign the images of kits and templates."},
	"event_sinks":                     {AppliesNow, "The places that get a copy of the daemon events."},
	"credentials.rate_limits":         {AppliesNow, "The largest number of requests with each credential, for each sandbox."},
	"credentials.only_injected":       {AppliesNow, "Let sandboxes use model APIs and code hosts only with the credentials that Sandpit writes."},
	"credentials.own_key_hosts":       {AppliesNow, "The hosts to which credentials.only_injected does not apply."},
	"credential_helpers.dirs":         {AppliesNow, "The folders of the credential helpers. Empty means the helpers folder of the config folder."},
	"credential_helpers.timeout":      {AppliesNow, "The longest time of one call to a credential helper."},
	"credential_helpers.cache_ttl":    {AppliesNow, "The time to keep a value from a credential helper in memory. 0 means no cache."},
	"credential_helpers.pass_env":     {AppliesNow, "The variables of the daemon that a credential helper gets."},
	"credential_helpers.commands":     {AppliesNow, "The commands of the credential helper exec: a key, then a program with its arguments."},
	"drivers.plugins":                 {AppliesRestart, "The backend drivers in separate programs."},
	"checkpoints.before_run":          {AppliesNow, "Make a checkpoint of a sandbox before its agent starts."},
	"checkpoints.before_apply":        {AppliesNow, "Make a checkpoint of the host workspace before an apply writes the changes of a sandbox in review mode."},
	"checkpoints.keep":                {AppliesNow, "The number of automatic checkpoints that each sandbox keeps, from 1 to 100."},
	"tasks.parallel":                  {AppliesNow, "The largest number of attempts of all tasks that run at the same time. 0 means half of the host CPUs, at most 4."},
	"updates.check":                   {AppliesNow, "Ask GitHub for a new version of Sandpit one time each day, and tell you in the terminal."},
	"detach_keys":                     {AppliesNow, "The keys that detach a terminal, for example ctrl-a,d. Empty turns them off."},
}

// hostOnlyKeys are the keys, or the groups of keys, with Key.HostOnly. The
// daemon runs the programs, reads the files and opens the listeners of
// these keys with the rights of its user. An event sink of the type jsonl
// writes to a file. guard.host_files is the check of the files that run
// programs on the host. The personal setup copies a folder of the host into
// each new sandbox, and runs a command there. The clipboard is the one of the
// host. With agent_hooks off, the user of the host can miss that an agent
// waits.
var hostOnlyKeys = []string{
	"runsc.path", "runsc.extra_flags", "guard.host_files", "hooks", "decision_hooks", "network.upstream_ca_file", "microvm",
	"ssh_agent.socket", "oauth.open_command", "remote", "event_sinks", "credential_helpers.dirs",
	"credential_helpers.pass_env", "credential_helpers.commands", "drivers.plugins", "agent_hooks",
	"personal", "clipboard",
}

func hostOnly(name string) bool {
	return slices.ContainsFunc(hostOnlyKeys, func(k string) bool { return name == k || strings.HasPrefix(name, k+".") })
}

// settingsKeys are the keys of Settings, in the order of its fields.
var settingsKeys = keysOf(reflect.TypeFor[Settings](), nil)

// Keys returns the keys of the settings file, in the order of the example
// in docs/configuration.md. A map is one key: its entries are not in the
// list.
func Keys() []Key { return slices.Clone(settingsKeys) }

// keysOf returns the keys of the struct type t below parent.
func keysOf(t reflect.Type, parent []string) []Key {
	var out []Key
	for i := range t.NumField() {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if name == "" || name == "-" {
			continue
		}
		path := append(slices.Clone(parent), name)
		typ, elem := keyType(f.Type)
		if typ == "" {
			out = append(out, keysOf(f.Type, path)...)
			continue
		}
		full := strings.Join(path, ".")
		info := keyInfo[full]
		out = append(out, Key{Name: full, Type: typ, Elem: elem, Applies: info.applies, Doc: info.doc, HostOnly: hostOnly(full), path: path, fields: entryKeys(f.Type)})
	}
	return out
}

// entryKeys returns the keys of an entry of the map type t, or nil when the
// values of the map are not of the type TypeEntry.
func entryKeys(t reflect.Type) []Key {
	if _, elem := keyType(t); elem != TypeEntry {
		return nil
	}
	return keysOf(t.Elem(), nil)
}

// keyType returns the KeyType of a Go type, and the type of the values of a
// map. A struct that holds other keys has no type.
func keyType(t reflect.Type) (typ, elem KeyType) {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t {
	case reflect.TypeFor[ByteSize]():
		return TypeSize, ""
	case reflect.TypeFor[Duration]():
		return TypeDuration, ""
	case reflect.TypeFor[RateLimit]():
		return TypeRate, ""
	case reflect.TypeFor[TokenCount]():
		return TypeTokens, ""
	case reflect.TypeFor[Agent]():
		return TypeText, "" // The short form: only the template.
	}
	switch t.Kind() {
	case reflect.Bool:
		return TypeBool, ""
	case reflect.Int:
		return TypeNumber, ""
	case reflect.Float64:
		return TypeDecimal, ""
	case reflect.String:
		return TypeText, ""
	case reflect.Map:
		if elem, _ = keyType(t.Elem()); elem == "" && t.Elem().Kind() == reflect.Struct {
			elem = TypeEntry
		}
		return TypeMap, elem
	case reflect.Slice:
		if t.Elem().Kind() == reflect.String {
			return TypeTexts, ""
		}
		return TypeEntries, ""
	}
	return "", ""
}

// KeysBelow returns the keys of the group name, for example the two keys
// of approvals, or nil when name is not a group.
func KeysBelow(name string) []Key {
	var out []Key
	for _, k := range settingsKeys {
		if strings.HasPrefix(k.Name, name+".") {
			out = append(out, k)
		}
	}
	return out
}

// FindKey returns the key with the name, for example approvals.timeout. For
// an entry of a map, for example agents.claude, it returns a key with the
// type of the values of the map. An entry of agents has the keys template
// and version. A key of an entry of the type TypeEntry also has a name, for
// example agent_models.claude.provider. The error of an unknown name gives
// the keys with a like name.
func FindKey(name string) (Key, error) {
	for _, k := range settingsKeys {
		if k.Name == name {
			return k, nil
		}
		if entry, ok := strings.CutPrefix(name, k.Name+"."); ok && k.Type == TypeMap && entry != "" {
			if k.Elem == TypeEntry {
				return k.entryKey(name, entry)
			}
			if k.Name != agentsKey {
				return k.Entry(entry), nil
			}
			agent, field, near := cutAgentField(entry)
			if near != nil {
				return Key{}, &KeyError{Name: name, Near: near}
			}
			key := k.Entry(agent)
			if field != "" {
				key.Name, key.path = name, append(key.path, field)
			}
			return key, nil
		}
	}
	if sub := KeysBelow(name); len(sub) > 0 {
		return Key{}, &KeyError{Name: name, Group: true, Near: keyNames(sub)}
	}
	return Key{}, &KeyError{Name: name, Near: nearKeys(name)}
}

// pricesKey is the map with the prices of the models. The name of a model can
// have dots.
const pricesKey = "usage.prices"

// entryKey returns the key name of the map k with entries of the type
// TypeEntry. entry is name with no k.Name: the name of an entry, and perhaps
// one of its keys.
func (k Key) entryKey(name, entry string) (Key, error) {
	good := func(s string) bool {
		if k.Name == pricesKey {
			return s != "" && !strings.HasSuffix(s, ".")
		}
		return s != "" && !strings.Contains(s, ".")
	}
	for _, f := range k.fields {
		if e, ok := strings.CutSuffix(entry, "."+f.Name); ok && good(e) {
			out := k.Entry(e)
			out.Name, out.Type, out.path = name, f.Type, append(out.path, f.path...)
			return out, nil
		}
	}
	if good(entry) {
		return k.Entry(entry), nil
	}
	entry, _, _ = strings.Cut(entry, ".")
	near := make([]string, len(k.fields))
	for i, f := range k.fields {
		near[i] = k.Name + "." + cmp.Or(entry, "NAME") + "." + f.Name
	}
	return Key{}, &KeyError{Name: name, Near: near}
}

// Entry returns the key of an entry of the map k. The name of the entry can
// have dots.
func (k Key) Entry(name string) Key {
	return Key{Name: k.Name + "." + name, Type: k.Elem, Applies: k.Applies, Doc: k.Doc, HostOnly: k.HostOnly, path: append(slices.Clone(k.path), name)}
}

// KeyError is the error for a name that is not a key.
type KeyError struct {
	Name string
	// Group tells that Name is a group of keys, for example approvals.
	Group bool
	// Near has the keys of the group, or the keys with a like name.
	Near []string
}

func (e *KeyError) Error() string {
	if e.Group {
		return fmt.Sprintf("%s is a group of keys, not one key", shortText(e.Name))
	}
	return fmt.Sprintf("the settings have no key %q", shortText(e.Name))
}

func keyNames(keys []Key) []string {
	out := make([]string, len(keys))
	for i, k := range keys {
		out[i] = k.Name
	}
	return out
}

// maxNear is the largest number of like names in a KeyError.
const maxNear = 5

// nearKeys returns the keys with a name like name: the keys that hold name,
// or whose last part is the last part of name, else the keys that need a
// small number of changes.
func nearKeys(name string) []string {
	name = strings.ReplaceAll(strings.ToLower(name), "-", "_")
	last := name[strings.LastIndexByte(name, '.')+1:]
	var out []string
	for _, k := range settingsKeys {
		if last != "" && (strings.Contains(k.Name, name) || k.path[len(k.path)-1] == last) {
			out = append(out, k.Name)
		}
	}
	if len(out) == 0 {
		for _, k := range settingsKeys {
			if len(name) <= 64 && nearest.Distance(name, k.Name) <= 3 {
				out = append(out, k.Name)
			}
		}
	}
	return out[:min(len(out), maxNear)]
}

// Resolved returns s with the default of each key that s does not set, so
// that no pointer of the result is nil.
func (s Settings) Resolved() Settings {
	s.Docker = ptrTo(s.DockerEnabled())
	s.DockerContainerCA = ptrTo(s.DockerContainerCAEnabled())
	s.AgentContext = ptrTo(s.AgentContextEnabled())
	s.HostTimeZone = ptrTo(s.HostTimeZoneEnabled())
	s.AgentHooks = ptrTo(s.AgentHooksEnabled())
	s.Notifications = s.Notifications.withDefaults()
	s.History.Keep = ptrTo(s.HistoryKept())
	s.Usage.Budget = s.Usage.Budget.WithDefaults()
	s.FileEvents.Enabled = ptrTo(s.FileEventsEnabled())
	s.FileEvents.MaxWatches = s.FileEventsMaxWatches()
	s.Clone.AutoFetch = ptrTo(s.CloneAutoFetch())
	s.Clone.Origin = ptrTo(s.CloneOrigin())
	s.Personal.Enabled = ptrTo(s.Personal.Enabled == nil || *s.Personal.Enabled)
	s.Clipboard.Copy = s.Clipboard.CopyMode()
	s.Clipboard.PasteImages = ptrTo(s.Clipboard.PastesImages())
	s.Guard.RevertGitConfig = ptrTo(s.GuardRevertGitConfig())
	s.Guard.HostFiles = ptrTo(s.GuardHostFiles())
	s.OAuth.BrowserShim = ptrTo(s.BrowserShimEnabled())
	s.Mirror.Enabled = ptrTo(s.MirrorEnabled())
	s.Mirror.HostCredentials = ptrTo(s.MirrorHostCredentials())
	s.MicroVM.WindowsAppContainer = ptrTo(s.WindowsAppContainerEnabled())
	s.Remote.SSH = ptrTo(s.RemoteSSHEnabled())
	s.MCP.Gateway = ptrTo(s.MCPGatewayEnabled())
	s.MCP.CallTimeout = Duration(s.MCPCallTimeout())
	s.MCP.MaxResult = ByteSize(s.MCPMaxResult())
	s.MCP.Helper.IdleTimeout = ptrTo(Duration(s.MCPHelperIdleTimeout()))
	s.CredentialHelpers.Timeout = Duration(s.CredentialHelperTimeout())
	s.CredentialHelpers.CacheTTL = ptrTo(Duration(s.CredentialHelperCacheTTL()))
	s.Ports.AutoPublish = s.AutoPublishPorts()
	s.Checkpoints.BeforeApply = ptrTo(s.CheckpointBeforeApply())
	s.Checkpoints.Keep = s.KeepCheckpoints()
	s.Tasks.Parallel = s.TaskParallel()
	if s.Templates.BaseImage == "" {
		s.Templates.BaseImage = s.BaseImage()
	}
	if s.Backend == "" {
		s.Backend = "auto"
	}
	def := Defaults().Resources
	if s.Resources.CPUs == 0 {
		s.Resources.CPUs = def.CPUs
	}
	if s.Resources.Memory == 0 {
		s.Resources.Memory = def.Memory
	}
	if s.Resources.Disk == 0 {
		s.Resources.Disk = def.Disk
	}
	return s
}

func ptrTo[T any](v T) *T { return &v }

// Value is the value of a key.
type Value struct {
	// Any is the value for JSON: a bool, an int, a text, a list or a map.
	// It is nil for an entry that a map does not have.
	Any any
	// Items are the texts of a TypeTexts, and Entries the names of the
	// entries of a TypeMap, in alphabetical order.
	Items   []string
	Entries []string
	// Text is the value for a person and for "settings set": the texts of
	// a list are on one line each, and a map or a list of entries is YAML.
	Text string
}

// Value returns the value of k in s. Give a Settings from Resolved to get
// the defaults too.
func (k Key) Value(s Settings) (Value, error) {
	var n yaml.Node
	if err := n.Encode(s); err != nil {
		return Value{}, err
	}
	v := nodeAt(&n, k.path)
	if v == nil {
		// A key with omitempty and no value.
		switch k.Type {
		case TypeTexts, TypeEntries:
			return Value{Any: []any{}}, nil
		case TypeMap:
			return Value{Any: map[string]any{}}, nil
		case TypeBool:
			return Value{Any: false, Text: "false"}, nil
		}
		if _, err := FindKey(strings.Join(k.path[:len(k.path)-1], ".")); err == nil {
			return Value{}, nil // An entry that the map does not have.
		}
		if k.Type == TypeTokens || k.Type == TypeDecimal {
			return Value{Any: 0, Text: "0"}, nil
		}
		return Value{Any: ""}, nil
	}
	return k.nodeValue(v)
}

// nodeValue returns the Value of the encoded value n of k.
func (k Key) nodeValue(n *yaml.Node) (Value, error) {
	var out Value
	switch k.Type {
	case TypeSize:
		v, err := strconv.ParseInt(n.Value, 10, 64)
		if err != nil {
			return Value{}, err
		}
		out.Text = formatSize(v)
		out.Any = out.Text
	case TypeDuration:
		d, err := time.ParseDuration(n.Value)
		if err != nil {
			return Value{}, err
		}
		out.Text = FormatDuration(d)
		out.Any = out.Text
	case TypeTexts:
		out.Items = []string{}
		if err := n.Decode(&out.Items); err != nil {
			return Value{}, err
		}
		out.Any = out.Items
		out.Text = strings.Join(out.Items, "\n")
	case TypeEntries, TypeMap, TypeEntry:
		if err := n.Decode(&out.Any); err != nil {
			return Value{}, err
		}
		for i := 0; k.Type == TypeMap && i+1 < len(n.Content); i += 2 {
			out.Entries = append(out.Entries, n.Content[i].Value)
		}
		slices.Sort(out.Entries)
		if len(n.Content) == 0 {
			break
		}
		b, err := marshalYAML(n)
		if err != nil {
			return Value{}, err
		}
		out.Text = strings.TrimSuffix(string(b), "\n")
	default:
		if err := n.Decode(&out.Any); err != nil {
			return Value{}, err
		}
		if out.Text = n.Value; n.Kind != yaml.ScalarNode {
			// An entry of agents with a version.
			b, err := marshalYAML(n)
			if err != nil {
				return Value{}, err
			}
			out.Text = strings.TrimSuffix(string(b), "\n")
		}
	}
	return out, nil
}

// YAMLText returns v, a value from JSON or YAML, as the Text of a map or of
// a list of entries.
func YAMLText(v any) (string, error) {
	var n yaml.Node
	if err := n.Encode(v); err != nil {
		return "", err
	}
	if len(n.Content) == 0 {
		return "", nil
	}
	b, err := marshalYAML(&n)
	return strings.TrimSuffix(string(b), "\n"), err
}

// Short returns the value of k on one line for a table. It hides the
// password of a proxy URL, and it shows only the names of a list of
// entries, because an entry can hold a URL with a token.
func (k Key) Short(v Value) string {
	switch k.Type {
	case TypeTexts:
		return strings.Join(v.Items, ", ")
	case TypeMap:
		return strings.Join(v.Entries, ", ")
	case TypeEntry:
		return strings.ReplaceAll(v.Text, "\n", ", ")
	case TypeEntries:
		list, _ := v.Any.([]any)
		if len(list) == 0 {
			return ""
		}
		var names []string
		for _, e := range list {
			if m, ok := e.(map[string]any); ok {
				if name, _ := m["name"].(string); name != "" {
					names = append(names, name)
				}
			}
		}
		text := "1 entry"
		if len(list) != 1 {
			text = fmt.Sprintf("%d entries", len(list))
		}
		if len(names) > 0 {
			text += ": " + strings.Join(names, ", ")
		}
		return text
	}
	if k.Name == "network.upstream_proxy" {
		if u, err := url.Parse(v.Text); err == nil {
			return u.Redacted()
		}
	}
	return v.Text
}

// FormatDuration writes a duration with no parts that are zero, for
// example "10m" and not "10m0s".
func FormatDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// nodeAt returns the value at path in the map n, or nil.
func nodeAt(n *yaml.Node, path []string) *yaml.Node {
	for i, p := range path {
		if n.Kind != yaml.MappingNode {
			if i == 2 && isAgentTemplate(path) && n.Kind == yaml.ScalarNode {
				return n // The short form.
			}
			return nil
		}
		i := slices.IndexFunc(everySecond(n.Content), func(k *yaml.Node) bool { return k.Value == p })
		if i < 0 {
			return nil
		}
		n = n.Content[2*i+1]
	}
	return n
}

// everySecond returns the keys of the content of a map node.
func everySecond(content []*yaml.Node) []*yaml.Node {
	out := make([]*yaml.Node, 0, len(content)/2)
	for i := 0; i+1 < len(content); i += 2 {
		out = append(out, content[i])
	}
	return out
}

// InFile tells if data, the text of a settings file, sets k.
func (k Key) InFile(data []byte) bool {
	var doc yaml.Node
	if yaml.Unmarshal(data, &doc) != nil || len(doc.Content) == 0 {
		return false
	}
	n := nodeAt(doc.Content[0], k.path)
	return n != nil && !isNull(n)
}

// maxValue is the largest size of a value of SetKey.
const maxValue = 64 << 10

// SetKey sets the key k in the settings file at path to values: one value,
// or one or more texts for a TypeTexts. A list or a map can also be one
// value in YAML or JSON. SetKey makes the file when it does not exist. It
// keeps the comments and the other keys, and it does not write a file that
// Load refuses. It refuses an event sink that the daemon would disable, and
// a value that is out of its limits (LimitErrors).
func SetKey(path string, k Key, values []string) error {
	val, err := k.newValue(values)
	if err != nil {
		return err
	}
	return updateFile(path, func(root *yaml.Node) error { return k.setIn(root, val) })
}

// newValue makes the YAML value of k from the texts of the user, and checks
// its limits.
func (k Key) newValue(values []string) (*yaml.Node, error) {
	val, err := k.parse(values)
	if err != nil {
		return nil, err
	}
	return val, checkLimits(k, val)
}

// checkLimits checks the limits of the value val of the key k, and not of
// the other values of the file.
func checkLimits(k Key, val *yaml.Node) error {
	root := &yaml.Node{Kind: yaml.MappingNode}
	m := root
	for _, p := range k.path[:len(k.path)-1] {
		m = mapValue(m, p)
	}
	*mapValue(m, k.path[len(k.path)-1]) = *val
	s := Defaults()
	if root.Decode(&s) != nil || s.Validate() != nil {
		return nil // updateFile gives the error, if the file has it too.
	}
	if errs := s.LimitErrors(); len(errs) > 0 {
		return errs[0]
	}
	return nil
}

// setIn writes the value val of k into root, the top-level map of a
// settings file.
func (k Key) setIn(root, val *yaml.Node) error {
	m := root
	for i, p := range k.path[:len(k.path)-1] {
		v := mapValue(m, p)
		switch {
		case v.Kind == yaml.MappingNode:
			if v.Style&yaml.FlowStyle != 0 && len(v.Content) == 0 {
				v.Style = 0 // "{}": write the new key on its own line.
			}
		case isNull(v):
			*v = emptyMap(v)
		case i == 1 && k.path[0] == agentsKey && v.Kind == yaml.ScalarNode:
			expandAgent(v)
		default:
			return fmt.Errorf("line %d: %s is not a map of keys", v.Line, strings.Join(k.path[:i+1], "."))
		}
		m = v
	}
	old := mapValue(m, k.path[len(k.path)-1])
	n := *val
	n.HeadComment, n.LineComment, n.FootComment = old.HeadComment, old.LineComment, old.FootComment
	*old = n
	return nil
}

// UnsetKey removes the key with the path of name from the settings file at
// path, so that its default applies. name is a key, an entry of a map or a
// group of keys. A parent with no other key goes too. UnsetKey tells if the
// file had the key.
func UnsetKey(path, name string) (bool, error) {
	missing, err := ChangeFile(path, nil, []string{name})
	return err == nil && len(missing) == 0, err
}

// keyOrGroup returns the key with the name, or a key with only a path for
// the name of a group.
func keyOrGroup(name string) (Key, error) {
	k, err := FindKey(name)
	var ke *KeyError
	if errors.As(err, &ke) && ke.Group {
		return Key{Name: name, path: strings.Split(name, ".")}, nil
	}
	return k, err
}

// unsetIn removes k from root, the top-level map of a settings file. It
// tells if root had the key.
func (k Key) unsetIn(root *yaml.Node) bool {
	if nodeAt(root, k.path) == nil {
		return false
	}
	if isAgentTemplate(k.path) && nodeAt(root, k.path[:2]).Kind == yaml.ScalarNode {
		k.path = k.path[:2] // The short form.
	}
	maps := []*yaml.Node{root}
	for i := range k.path[:len(k.path)-1] {
		maps = append(maps, nodeAt(root, k.path[:i+1]))
	}
	left := ""
	for i := len(k.path) - 1; i >= 0; i-- {
		if key := mapKey(maps[i], k.path[i]); key != nil && left != "" {
			key.HeadComment = joinComments(key.HeadComment, left)
		}
		left = deleteKey(maps[i], k.path[i])
		if len(maps[i].Content) > 0 {
			return true
		}
	}
	root.HeadComment = joinComments(root.HeadComment, left)
	return true
}

// parse makes the YAML value of k from the texts of the user.
func (k Key) parse(values []string) (*yaml.Node, error) {
	size := 0
	for _, v := range values {
		size += len(v)
		if strings.ContainsFunc(v, func(r rune) bool { return r < ' ' && r != '\n' && r != '\t' || r == 0x7f }) {
			return nil, fmt.Errorf("the value of %s has a control character", k.Name)
		}
	}
	if size > maxValue {
		return nil, fmt.Errorf("the value of %s has more than %d bytes", k.Name, maxValue)
	}
	if k.Type == TypeTexts && (len(values) != 1 || !strings.HasPrefix(strings.TrimSpace(values[0]), "[")) {
		n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for _, v := range values {
			n.Content = append(n.Content, textNode(v))
		}
		return n, nil
	}
	if len(values) != 1 {
		return nil, fmt.Errorf("%s has one value, not %d", k.Name, len(values))
	}
	v := values[0]
	bad := func(format string, args ...any) error {
		return fmt.Errorf("bad value %q for %s: "+format, append([]any{shortText(v), k.Name}, args...)...)
	}
	scalar := func(tag, value string) *yaml.Node {
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value}
	}
	switch k.Type {
	case TypeBool:
		switch strings.ToLower(v) {
		case "true", "on", "yes":
			return scalar("!!bool", "true"), nil
		case "false", "off", "no":
			return scalar("!!bool", "false"), nil
		}
		return nil, bad("use true or false")
	case TypeNumber:
		if _, err := strconv.Atoi(v); err != nil {
			return nil, bad("use a number")
		}
		return scalar("!!int", v), nil
	case TypeDecimal:
		if _, err := strconv.ParseFloat(v, 64); err != nil || strings.Trim(v, "0123456789.") != "" {
			return nil, bad("use a number, for example 4 or 0.4")
		}
		if strings.Contains(v, ".") {
			return scalar("!!float", v), nil
		}
		return scalar("!!int", v), nil
	case TypeTokens:
		if _, err := ParseTokenCount(v); err != nil {
			return nil, err
		}
		return numberOrText(v), nil
	case TypeSize:
		if _, err := ParseByteSize(v); err != nil {
			return nil, bad("use a size, for example 512MiB or 4GiB")
		}
		return numberOrText(v), nil
	case TypeDuration:
		var d Duration
		if err := d.UnmarshalYAML(textNode(v)); err != nil {
			return nil, bad("use a time, for example 30s, 2m or 1h")
		}
		return numberOrText(v), nil
	case TypeRate:
		if _, err := ParseRateLimit(v); err != nil {
			return nil, err
		}
		return textNode(v), nil
	case TypeText:
		return textNode(v), nil
	}
	// A list or a map in YAML. JSON is YAML too.
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(v), &doc); err != nil {
		return nil, bad("use YAML or JSON: %w", err)
	}
	want, example := yaml.SequenceNode, `'[{"name": "local", "type": "jsonl", "path": "/var/log/sandpit.jsonl"}]'`
	switch {
	case k.Type == TypeTexts:
		example = `'["one", "two"]'`
	case k.Type == TypeEntry && strings.HasPrefix(k.Name, pricesKey+"."):
		want, example = yaml.MappingNode, `'{"input": 4, "output": 20}'`
	case k.Name == pricesKey:
		want, example = yaml.MappingNode, `'{"MODEL": {"input": 4, "output": 20}}'`
	case k.Type == TypeEntry:
		want, example = yaml.MappingNode, `'{"provider": "ollama"}'`
	case k.Type == TypeMap && k.Elem == TypeEntry:
		want, example = yaml.MappingNode, `'{"NAME": {"provider": "ollama"}}'`
	case k.Type == TypeMap:
		want, example = yaml.MappingNode, `'{"NAME": "VALUE"}'`
	case k.Name != "event_sinks":
		example = `'[{"KEY": "VALUE"}]'`
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != want {
		return nil, bad("use a %s in YAML or JSON, for example %s", map[yaml.Kind]string{yaml.SequenceNode: "list", yaml.MappingNode: "map"}[want], example)
	}
	n := doc.Content[0]
	blockStyle(n)
	if k.Name == "event_sinks" {
		var list []EventSink
		if err := n.Decode(&list); err != nil {
			return nil, errors.New("event_sinks has a value of the wrong type")
		}
		if err := ValidateEventSinks(list); err != nil {
			return nil, err
		}
	}
	return n, nil
}

// textNode makes a text value.
func textNode(s string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s}
}

// numberOrText makes a number from digits, and a text from another value,
// so that the file has no quotes that a person would not write.
func numberOrText(s string) *yaml.Node {
	n := textNode(s)
	if _, err := strconv.ParseInt(s, 10, 64); err == nil {
		n.Tag = "!!int"
	}
	return n
}

// blockStyle removes the flow style of n, for example of JSON, so that the
// file has one key on each line. An empty list or map stays as it is.
func blockStyle(n *yaml.Node) {
	if len(n.Content) > 0 {
		n.Style &^= yaml.FlowStyle
	}
	if n.Kind == yaml.ScalarNode && n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle) != 0 {
		// The encoder writes the quotes that the text needs.
		n.Tag, n.Style = "!!str", 0
	}
	for _, c := range n.Content {
		blockStyle(c)
	}
}

// CheckFile checks data, the text of a settings file, as Load does.
// problems has the errors that do not stop the daemon: the event sinks that
// it would disable, the values that are out of their limits, and the keys
// that have no effect.
func CheckFile(data []byte) (problems []string, err error) {
	s, err := parseFile(data)
	if err != nil {
		return nil, err
	}
	for i, err := range SinkProblems(s.EventSinks) {
		if err != nil {
			problems = append(problems, fmt.Sprintf("event_sinks[%d]: %v", i, err))
		}
	}
	for _, err := range s.LimitErrors() {
		problems = append(problems, err.Error())
	}
	keys, _ := unknownIn(data) // parseFile gave the error of a bad file.
	for _, k := range keys {
		problems = append(problems, k.String())
	}
	return problems, nil
}
