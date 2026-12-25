package envfile

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/display"
	"github.com/itbm-labs/sandpit/internal/mcpdef"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/portfwd"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// maxErrors is the largest number of errors that Validate returns.
const maxErrors = 20

// Value limits of an entry.
const (
	maxText       = 4 << 10 // an env value, an agent argument, a path
	maxShortText  = 512     // a template, a host, an SSH key selector
	maxAgentArgs  = 64
	maxShadows    = 32
	maxSSHKeys    = 16
	maxHTTPHosts  = 64
	maxHTTPPaths  = 64
	maxMethods    = 16
	maxPathLen    = 1024
	maxCPUs       = 1024
	maxEnvName    = 128
	maxCustomEnv  = 32
	maxPrefix     = 32
	maxCustomHost = 253 + len("**.") + len(":65535")
	// maxCustomHosts is the largest number of hosts of a custom secret.
	maxCustomHosts = 32
)

var (
	keyRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)
	agentRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)
	envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	prefixRe  = regexp.MustCompile(`^[A-Za-z0-9._~-]*$`)
	hexIDRe   = regexp.MustCompile(`^[0-9a-f]{12}$`)
)

// Values of the enumerated keys.
var (
	modes    = []string{"direct", "clone", "mountless", "review"}
	backends = []string{"auto", "gvisor", "libkrun", "vz", "microvm", "openvmm"}
	methods  = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "CONNECT", "TRACE", "ANY"}
)

// pluginName tells if s can be the backend name of a driver plug-in
// (config.DriverPlugin.Name): 1 to 32 lower-case letters, digits and
// "-", and the first character is a letter.
func pluginName(s string) bool {
	if s == "" || len(s) > 32 || s[0] < 'a' || s[0] > 'z' {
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

// validator collects the errors of Validate.
type validator struct {
	f    *File
	errs []error
}

func (v *validator) add(field, format string, args ...any) {
	if len(v.errs) >= maxErrors {
		return
	}
	v.errs = append(v.errs, newError(v.f.Path, v.f.posOf(field), field, format, args...))
}

// posOf returns the position of a field. For a field that the file does
// not give, for example a missing read_only, it returns the position of
// the nearest parent field.
func (f *File) posOf(field string) Pos {
	for field != "" {
		if p, ok := f.pos[field]; ok {
			return p
		}
		i := strings.LastIndexAny(field, ".[")
		if i <= 0 {
			break
		}
		field = field[:i]
	}
	return Pos{}
}

// Validate checks the values of the file. It returns nil, or up to 20
// errors joined with errors.Join. Each error is an *Error. Load and Parse
// call Validate. Checks that need the daemon, for example the guest
// variables of the credential services, are part of NewPlan.
func (f *File) Validate() error {
	v := &validator{f: f}
	switch {
	case f.Version == 0:
		v.add("version", "the file has no version; add version: %d", Version)
	case f.Version != Version:
		v.add("version", "version %d is not supported; use version: %d", f.Version, Version)
	}
	switch n := len(f.Sandboxes); {
	case n == 0:
		v.add("sandboxes", "the file has no sandboxes; add at least one entry under sandboxes")
	case n > MaxSandboxes:
		v.add("sandboxes", "the file has %d sandboxes; the limit is %d", n, MaxSandboxes)
	}
	v.mcp()
	keys := map[string]bool{}
	names := map[string]string{}
	type identity struct{ agent, ws, mode string }
	same := map[identity][]string{}
	var ids []identity
	for i := range f.Sandboxes {
		s := &f.Sandboxes[i]
		field := join("sandboxes", s.Key)
		if keys[s.Key] {
			v.add(field, "the key is given more than once")
		}
		keys[s.Key] = true
		v.spec(s, field)
		if s.Name != "" {
			if other, ok := names[s.Name]; ok {
				v.add(field+".name", "the entry %s has the same name %s", quote(other, 64), quote(s.Name, 64))
			}
			names[s.Name] = s.Key
		}
		ws := ""
		if s.Mode != "mountless" {
			ws = resolvePath(f.Dir, defaultString(s.Workspace, "."))
		}
		// With a workspace, the daemon uses the mode direct by default.
		id := identity{s.agentOf(), ws, defaultString(s.Mode, "direct")}
		if _, ok := same[id]; !ok {
			ids = append(ids, id)
		}
		same[id] = append(same[id], s.Key)
	}
	for _, id := range ids {
		list := same[id]
		if len(list) < 2 {
			continue
		}
		quoted := make([]string, 0, 5)
		for _, k := range list[:min(len(list), 4)] {
			quoted = append(quoted, quote(k, 64))
		}
		if len(list) > 4 {
			quoted = append(quoted, fmt.Sprintf("and %d more", len(list)-4))
		}
		for _, k := range list {
			if f.Lookup(k).Name == "" {
				v.add(join("sandboxes", k), "the entries %s have the same agent, workspace and mode, so each one needs a name",
					strings.Join(quoted, ", "))
			}
		}
	}
	if len(v.errs) == 0 {
		return nil
	}
	slices.SortStableFunc(v.errs, func(a, b error) int {
		var ea, eb *Error
		errors.As(a, &ea)
		errors.As(b, &eb)
		if ea.Pos.Line != eb.Pos.Line {
			return ea.Pos.Line - eb.Pos.Line
		}
		return ea.Pos.Col - eb.Pos.Col
	})
	return errors.Join(v.errs...)
}

func defaultString(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// text checks a text value: at most max bytes, and no character that can
// hide text in a terminal. tab allows the tab character.
func (v *validator) text(field, s string, max int, tab bool) bool {
	if len(s) > max {
		v.add(field, "the value has %d bytes; the limit is %d", len(s), max)
		return false
	}
	for i, r := range s {
		if r == '\t' && tab {
			continue
		}
		if badRune(r, utf8.RuneLen(r)) || r == utf8.RuneError {
			v.add(field, "the value has the control character %q at byte %d; remove it", r, i)
			return false
		}
	}
	return true
}

func (v *validator) spec(s *Spec, field string) {
	if !keyRe.MatchString(s.Key) {
		v.add(field, "the key %s is not valid: use 1 to 31 lower-case letters, digits and hyphens, and start with a letter or a digit",
			quote(s.Key, 64))
	}
	if s.Agent != "" && !agentRe.MatchString(s.Agent) {
		v.add(field+".agent", "the agent %s is not valid: use lower-case letters, digits, '.', '_' and '-'", quote(s.Agent, 64))
	}
	if s.Name != "" {
		if msg := checkName(s.Name); msg != "" {
			v.add(field+".name", "%s", msg)
		}
	}
	if s.Mode != "" && !slices.Contains(modes, s.Mode) {
		v.add(field+".mode", "unknown mode %s; use %s", quote(s.Mode, 32), strings.Join(modes, ", "))
	}
	if s.Workspace != "" {
		v.text(field+".workspace", s.Workspace, maxText, false)
	}
	if s.Template != "" && v.text(field+".template", s.Template, maxShortText, false) && strings.ContainsAny(s.Template, " \t") {
		v.add(field+".template", "the template must have no spaces")
	}
	if s.Devcontainer != "" {
		v.text(field+".devcontainer", s.Devcontainer, maxText, false)
	}
	// The file does not know the driver plug-ins of the daemon, so it
	// accepts each name that can be a plug-in name. The create then
	// tells when the daemon has no such backend.
	if s.Backend != "" && !slices.Contains(backends, s.Backend) && !pluginName(s.Backend) {
		v.add(field+".backend", "unknown backend %s; use %s, or the name of a driver plug-in: 1 to 32 lower-case letters, digits and \"-\", with a letter first", quote(s.Backend, 32), strings.Join(backends, ", "))
	}
	v.resources(s.Resources, field+".resources")
	v.mounts(s, field+".mounts")
	v.shadows(s, field+".shadows")
	v.caches(s, field+".caches")
	v.env(s, field+".env")
	if len(s.AgentArgs) > maxAgentArgs {
		v.add(field+".agent_args", "the entry has %d agent arguments; the limit is %d", len(s.AgentArgs), maxAgentArgs)
	}
	for i, a := range s.AgentArgs {
		v.text(index(field+".agent_args", i), a, maxText, true)
	}
	v.ports(s, field+".ports")
	v.network(s, field+".network")
	v.secrets(s, field+".secrets")
	v.sshAgent(s, field+".ssh_agent")
	v.mcpSelect(s, field+".mcp")
	v.kits(s, field)
	if s.Display != "" {
		if _, err := display.ParseSize(s.Display); err != nil {
			v.add(field+".display", "%s", err.Error())
		}
	}
	v.model(s, field+".model")
	if len(s.Setup) > MaxSetupLines {
		v.add(field+".setup", "the entry has %d setup lines; the limit is %d", len(s.Setup), MaxSetupLines)
	}
	for i, line := range s.Setup {
		sub := index(field+".setup", i)
		if strings.TrimSpace(line) == "" {
			v.add(sub, "the setup line is empty")
			continue
		}
		v.text(sub, line, MaxSetupLine, true)
	}
}

// checkName checks a sandbox name with the rules of the daemon, and
// returns an error text or "".
func checkName(name string) string {
	if len(name) < 2 || len(name) > 63 {
		return fmt.Sprintf("the sandbox name %s must have 2 to 63 characters", quote(name, 80))
	}
	alnum := func(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' }
	for _, part := range strings.Split(name, ".") {
		if part == "" || !alnum(part[0]) || !alnum(part[len(part)-1]) {
			return fmt.Sprintf("the sandbox name %s is not valid: each part between periods must start and end with a letter or a digit", quote(name, 80))
		}
		for i := 0; i < len(part); i++ {
			if !alnum(part[i]) && part[i] != '-' {
				return fmt.Sprintf("the sandbox name %s is not valid: use only letters, digits, hyphens and periods", quote(name, 80))
			}
		}
	}
	switch {
	case slices.Contains([]string{"default", "global", "system"}, strings.ToLower(name)):
		return fmt.Sprintf("the sandbox name %s is reserved", name)
	case hexIDRe.MatchString(name):
		return fmt.Sprintf("the sandbox name %s looks like a sandbox ID; use another name", name)
	}
	return ""
}

func (v *validator) resources(r Resources, field string) {
	if r.CPUs < 0 || r.CPUs > maxCPUs {
		v.add(field+".cpus", "cpus must be from 0 to %d", maxCPUs)
	}
	for _, sz := range []struct{ key, val string }{{"memory", r.Memory}, {"disk", r.Disk}} {
		// ParseByteSize ignores white space at the start and the end,
		// also a carriage return, so check the text first: the plan
		// shows the value.
		if sz.val == "" || !v.text(field+"."+sz.key, sz.val, maxShortText, false) {
			continue
		}
		if n, err := config.ParseByteSize(sz.val); err != nil || n <= 0 {
			v.add(field+"."+sz.key, "bad size %s; use a size such as 8GiB", quote(sz.val, 64))
		}
	}
}

func (v *validator) mounts(s *Spec, field string) {
	if len(s.Mounts) > MaxMounts {
		v.add(field, "the entry has %d mounts; the limit is %d", len(s.Mounts), MaxMounts)
	}
	targets := map[string]bool{}
	for i, m := range s.Mounts {
		sub := index(field, i)
		switch {
		case m.Source == "":
			v.add(sub+".source", "the mount has no source")
		default:
			v.text(sub+".source", m.Source, maxText, false)
		}
		switch {
		case m.Target == "":
			v.add(sub+".target", "the mount has no target")
		case !strings.HasPrefix(m.Target, "/") && !strings.HasPrefix(m.Target, "~/"):
			v.add(sub+".target", "the target %s must be an absolute guest path, or start with ~/ for the home folder of the sandbox", quote(m.Target, 128))
		case v.text(sub+".target", m.Target, maxText, false):
			t := cleanTarget(m.Target)
			if t == "~/" {
				v.add(sub+".target", "a mount cannot cover the home folder of the sandbox")
			}
			if targets[t] {
				v.add(sub+".target", "another mount has the target %s", quote(t, 128))
			}
			targets[t] = true
		}
		if s.Mode == "review" && !m.ReadOnly {
			v.add(sub+".read_only", "a sandbox in review mode can have only read-only mounts; add read_only: true")
		}
	}
}

func (v *validator) shadows(s *Spec, field string) {
	if len(s.Shadows) == 0 {
		return
	}
	if s.Mode == "clone" {
		v.add(field, "shadows do not work in clone mode; the clone is on the sandbox disk")
	}
	if len(s.Shadows) > maxShadows {
		v.add(field, "the entry has %d shadows; the limit is %d", len(s.Shadows), maxShadows)
	}
	for i, sh := range s.Shadows {
		sub := index(field, i)
		if !v.text(sub, sh, maxText, false) {
			continue
		}
		sh = strings.TrimSuffix(sh, ":file")
		clean := path.Clean(filepath.ToSlash(sh))
		if sh == "" || clean == "." || strings.HasPrefix(clean, "/") || clean == ".." || strings.HasPrefix(clean, "../") {
			v.add(sub, "the shadow %s must be a path in the workspace, for example node_modules or .env", quote(sh, 128))
		}
	}
}

// caches checks the package caches. They belong to a project, so a sandbox
// with no workspace cannot have them.
func (v *validator) caches(s *Spec, field string) {
	if len(s.Caches) == 0 {
		return
	}
	if s.Mode == "mountless" {
		v.add(field, "caches do not work in mountless mode; the sandboxes of one project share a cache, and a mountless sandbox has no project")
	}
	seen := map[string]bool{}
	for i, c := range s.Caches {
		sub := index(field, i)
		switch {
		case !api.PackageCacheName(c).Valid():
			v.add(sub, "unknown cache %s: use npm, pip, uv, go, cargo, maven or gradle", quote(c, 64))
		case seen[c]:
			v.add(sub, "the cache %s is there two times", c)
		}
		seen[c] = true
	}
}

// reservedCustomEnv are the guest variables that the daemon refuses for a
// custom secret, because Sandpit or the guest needs them. The names that
// start with SANDPIT or LD_ are also reserved. A test compares these rules
// with the rules of the daemon.
var reservedCustomEnv = []string{
	"PATH", "HOME", "SSH_AUTH_SOCK",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY",
	"NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "SSL_CERT_DIR",
	"REQUESTS_CA_BUNDLE", "CURL_CA_BUNDLE", "GIT_SSL_CAINFO",
}

// customEnvRule tells the rules of validCustomEnv, for the errors.
const customEnvRule = "use A to Z, 0 to 9 and '_', do not start with a digit, and do not use PATH, HOME, SSH_AUTH_SOCK, " +
	"a proxy or CA variable, or a name that starts with SANDPIT or LD_"

// validCustomEnv tells if the daemon accepts name as a guest variable of a
// custom secret.
func validCustomEnv(name string) bool {
	if name == "" || len(name) > maxEnvName || name[0] >= '0' && name[0] <= '9' {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return !strings.HasPrefix(name, "SANDPIT") && !strings.HasPrefix(name, "LD_") && !slices.Contains(reservedCustomEnv, name)
}

// customEnv returns the guest variables of a custom secret: its env, or
// the name in upper case with "_" for each "-" and ".".
func customEnv(name string, c CustomSecret) []string {
	if len(c.Env) > 0 {
		return c.Env
	}
	return []string{strings.NewReplacer("-", "_", ".", "_").Replace(strings.ToUpper(name))}
}

func (v *validator) env(s *Spec, field string) {
	if len(s.Env) > MaxEnv {
		v.add(field, "the entry has %d env variables; the limit is %d", len(s.Env), MaxEnv)
	}
	secretVars := map[string]string{}
	for name, c := range s.Secrets.Custom {
		for _, e := range customEnv(name, c) {
			secretVars[e] = name
		}
	}
	for _, k := range sortedKeys(s.Env) {
		sub := join(field, k)
		switch {
		case len(k) > maxEnvName || !envNameRe.MatchString(k):
			v.add(sub, "the variable name %s is not valid: use letters, digits and '_', and do not start with a digit", quote(k, 64))
			continue
		case secretVars[k] != "":
			v.add(sub, "%s is a guest variable of the custom secret %s; the file must not hold its value. Use secrets: instead", k, secretVars[k])
			continue
		}
		v.text(sub, s.Env[k], maxText, true)
	}
}

func (v *validator) ports(s *Spec, field string) {
	var seen []portfwd.Spec
	for i, p := range s.Ports {
		sub := index(field, i)
		specs, err := portfwd.ParseSpec(p)
		if err != nil {
			var pe *portfwd.Error
			if errors.As(err, &pe) && pe.Hint != "" {
				v.add(sub, "%s. %s", pe.Message, pe.Hint)
			} else {
				v.add(sub, "%v", err)
			}
			continue
		}
		for _, spec := range specs {
			if msg := portClash(seen, spec); msg != "" {
				v.add(sub, "%s", msg)
				break
			}
		}
		seen = append(seen, specs...)
	}
	if len(seen) > portfwd.MaxMappings {
		v.add(field, "the entry has %d ports; the limit is %d", len(seen), portfwd.MaxMappings)
	}
}

// portClash tells why p cannot be in the same entry as the ports of seen.
// It returns "" when it can. Two ports with a host port must not overlap.
// A port with a free host port must be the only port of its guest port and
// host address, because the daemon gives such a port the host port that
// the guest port already has.
func portClash(seen []portfwd.Spec, p portfwd.Spec) string {
	m := p.Mapping()
	for _, o := range seen {
		om := o.Mapping()
		switch {
		case p.HostPort != 0 && o.HostPort != 0:
			if om.Overlaps(m) {
				return fmt.Sprintf("the port %s overlaps the port %s", m.HostAddr(), om.HostAddr())
			}
		case om.HostIP == m.HostIP && om.GuestPort == m.GuestPort:
			return fmt.Sprintf("the entry has the guest port %d two times, and one of them has no host port", m.GuestPort)
		}
	}
	return ""
}

func (v *validator) hosts(field string, hosts []string) {
	for i, h := range hosts {
		sub := index(field, i)
		if !v.text(sub, h, maxShortText, false) {
			continue
		}
		if _, err := policy.ParsePattern(h); err != nil {
			if host := urlHost(h); host != "" {
				v.add(sub, "bad host pattern %s: it is a URL; give only the host: %s", quote(h, 128), host)
				continue
			}
			v.add(sub, "bad host pattern %s: %s", quote(h, 128), cleanText(err.Error(), 256))
		}
	}
}

// urlHost returns the host pattern of a URL, or "".
func urlHost(s string) string {
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	if _, err := policy.ParsePattern(u.Host); err != nil {
		return ""
	}
	return u.Host
}

// loopback refuses the hosts of an allow rule that no rule can open, as the
// daemon does.
func (v *validator) loopback(field string, hosts []string) {
	for i, h := range hosts {
		if err := policy.CheckLoopbackHost(h); err != nil {
			v.add(index(field, i), "%s", cleanText(err.Error(), 256))
		}
	}
}

// githubRules is the largest number of rules of one repository.
const githubRules = 5

// groups checks the names of groups of hosts.
func (v *validator) groups(field string, names []string) {
	for i, n := range names {
		sub := index(field, i)
		if !v.text(sub, n, maxShortText, false) {
			continue
		}
		if err := policy.CheckGroups([]string{n}); err != nil {
			v.add(sub, "%s", cleanText(err.Error(), 256))
		}
	}
}

// hostsKey returns the canonical hosts of a rule, as the daemon compares
// them: the sorted canonical patterns with no duplicates. ok is false when
// a host is not a valid pattern.
func hostsKey(hosts []string) (key string, ok bool) {
	ch := make([]string, 0, len(hosts))
	for _, h := range hosts {
		p, err := policy.ParsePattern(h)
		if err != nil {
			return "", false
		}
		ch = append(ch, p.String())
	}
	slices.Sort(ch)
	return strings.Join(slices.Compact(ch), ","), true
}

// ruleConflicts refuses an allow rule and a deny rule of the same kind for
// the same hosts. The daemon refuses them in one sandbox, also when the
// methods or the paths of HTTP rules differ.
func (v *validator) ruleConflicts(n Network, field string) {
	type key struct{ kind, hosts string }
	type first struct{ decision, field string }
	seen := map[key]first{}
	check := func(kind, decision string, hosts []string, sub string) {
		hk, ok := hostsKey(hosts)
		if !ok || len(hosts) == 0 {
			return
		}
		k := key{kind, hk}
		f, found := seen[k]
		switch {
		case !found:
			seen[k] = first{decision, sub}
		case f.decision != decision && kind == "network":
			v.add(sub, "the host %s is in allow and in deny (%s)", quote(hosts[0], 128), f.field)
		case f.decision != decision:
			v.add(sub, "the HTTP rule has the same hosts as the HTTP rule %s, with the other decision. "+
				"A sandbox cannot have an allow rule and a deny rule for the same hosts: give the rules other hosts", f.field)
		}
	}
	for i, h := range n.Allow {
		check("network", "allow", []string{h}, index(field+".allow", i))
	}
	for i, h := range n.Deny {
		check("network", "deny", []string{h}, index(field+".deny", i))
	}
	for i, r := range n.HTTP {
		check("http", defaultString(r.Decision, "allow"), r.Hosts, index(field+".http", i))
	}
}

// rulePathError checks a path of an HTTP rule with the rules of the
// daemon, and returns an error text or "".
func rulePathError(p string) string {
	switch {
	case !strings.HasPrefix(p, "/"):
		return "must start with /"
	case strings.ContainsAny(p, " ?#"):
		return "must have no space, no query string and no fragment"
	}
	clean := p
	if len(clean) > 1 {
		clean = strings.TrimSuffix(clean, "/")
	}
	if clean == "/" {
		return ""
	}
	for _, seg := range strings.Split(clean[1:], "/") {
		switch {
		case seg == "":
			return "has an empty segment"
		case seg == "." || seg == "..":
			return "must not have . or .. segments"
		case strings.Contains(seg, "**") && seg != "**":
			return `must have "**" only as a full segment`
		}
	}
	return ""
}

func (v *validator) network(s *Spec, field string) {
	n := s.Network
	if total := len(n.Allow) + len(n.Deny) + len(n.HTTP) + len(n.Groups) + githubRules*len(n.GitHubRepos); total > MaxRules {
		v.add(field, "the entry has %d network rules; the limit is %d", total, MaxRules)
		return
	}
	v.hosts(field+".allow", n.Allow)
	v.loopback(field+".allow", n.Allow)
	v.hosts(field+".deny", n.Deny)
	v.groups(field+".groups", n.Groups)
	for i, r := range n.GitHubRepos {
		sub := index(field+".github_repos", i)
		if !v.text(sub, r, maxShortText, false) {
			continue
		}
		if _, err := ParseGitHubRepo(r); err != nil {
			v.add(sub, "%s", cleanText(err.Error(), 256))
		}
	}
	v.ruleConflicts(n, field)
	for i, r := range n.HTTP {
		sub := index(field+".http", i)
		if r.Decision != "" && r.Decision != "allow" && r.Decision != "deny" {
			v.add(sub+".decision", "the decision must be allow or deny, not %s", quote(r.Decision, 32))
		}
		switch {
		case len(r.Hosts) == 0:
			v.add(sub+".hosts", "an HTTP rule needs at least one host")
		case len(r.Hosts) > maxHTTPHosts:
			v.add(sub+".hosts", "an HTTP rule can have at most %d hosts", maxHTTPHosts)
		default:
			v.hosts(sub+".hosts", r.Hosts)
			if r.Decision != "deny" {
				v.loopback(sub+".hosts", r.Hosts)
			}
		}
		if len(r.Methods) > maxMethods {
			v.add(sub+".methods", "an HTTP rule can have at most %d methods", maxMethods)
		}
		for j, m := range r.Methods {
			if !slices.Contains(methods, m) {
				v.add(index(sub+".methods", j), "unknown HTTP method %s; write it in upper case, for example GET", quote(m, 32))
			}
		}
		if len(r.Paths) > maxHTTPPaths {
			v.add(sub+".paths", "an HTTP rule can have at most %d paths", maxHTTPPaths)
		}
		for j, p := range r.Paths {
			psub := index(sub+".paths", j)
			if !v.text(psub, p, maxPathLen, false) {
				continue
			}
			if msg := rulePathError(p); msg != "" {
				v.add(psub, "the path %s %s", quote(p, 128), msg)
			}
		}
	}
}

// validSecretName tells if s is a valid secret name, as for the daemon: 1
// to 128 letters, digits, '.', '_' and '-' that start with a letter or a
// digit.
func validSecretName(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case (c == '.' || c == '_' || c == '-') && i > 0:
		default:
			return false
		}
	}
	return true
}

func (v *validator) secrets(s *Spec, field string) {
	sec := s.Secrets
	if len(sec.Require) > MaxSecrets {
		v.add(field+".require", "the entry requires %d secrets; the limit is %d", len(sec.Require), MaxSecrets)
	}
	for i, name := range sec.Require {
		if !validSecretName(name) {
			v.add(index(field+".require", i), "the secret name %s is not valid", quote(name, 64))
		}
	}
	if len(sec.Custom) > MaxSecrets {
		v.add(field+".custom", "the entry defines %d custom secrets; the limit is %d", len(sec.Custom), MaxSecrets)
	}
	vars := map[string]string{}
	for _, name := range sortedKeys(sec.Custom) {
		c := sec.Custom[name]
		sub := join(field+".custom", name)
		if !validSecretName(name) {
			v.add(sub, "the secret name %s is not valid: use 1 to 128 letters, digits, '.', '_' and '-', and start with a letter or a digit",
				quote(name, 64))
			continue
		}
		if len(c.AllHosts()) == 0 {
			v.add(sub+".host", "the custom secret has no host")
		}
		if len(c.AllHosts()) > maxCustomHosts {
			v.add(sub+".hosts", "a custom secret can have at most %d hosts", maxCustomHosts)
		}
		if c.Host != "" {
			v.customHost(sub+".host", c.Host)
		}
		for i, h := range c.Hosts {
			v.customHost(index(sub+".hosts", i), h)
		}
		for i, p := range c.In {
			if p != "header" && p != "query" && p != "body" {
				v.add(index(sub+".in", i), "the place %s must be header, query or body", quote(p, 64))
			}
		}
		if len(c.Env) > maxCustomEnv {
			v.add(sub+".env", "a custom secret can have at most %d guest variables", maxCustomEnv)
		}
		for i, e := range c.Env {
			if !validCustomEnv(e) {
				v.add(index(sub+".env", i), "the guest variable %s is not valid: %s", quote(e, 64), customEnvRule)
			}
		}
		if len(c.Env) == 0 && !validCustomEnv(customEnv(name, c)[0]) {
			v.add(sub, "the name of the custom secret does not give a valid guest variable; give its guest variables in env (%s)", customEnvRule)
		}
		for _, e := range customEnv(name, c) {
			if other, ok := vars[e]; ok && other != name {
				v.add(sub+".env", "the guest variable %s is also a variable of the custom secret %s", e, other)
			}
			vars[e] = name
		}
		if c.Prefix != nil && (len(*c.Prefix) > maxPrefix || !prefixRe.MatchString(*c.Prefix)) {
			v.add(sub+".prefix", "the prefix must have 0 to %d letters, digits, '.', '_', '~' and '-'", maxPrefix)
		}
	}
}

// customHost checks a host of a custom secret. The daemon does the complete
// check of a wildcard.
func (v *validator) customHost(field, host string) {
	name := host
	for _, w := range []string{"**.", "*."} {
		if rest, ok := strings.CutPrefix(host, w); ok {
			name = rest
			break
		}
	}
	if name == "" || len(host) > maxCustomHost || strings.HasPrefix(name, ".") || strings.ContainsAny(name, "*/ \t@?#") || strings.Contains(name, "://") {
		v.add(field, "the host %s must be one host name or one IP address, with an optional :port. A wildcard must be the first label: *.example.com or **.example.com", quote(host, 128))
		return
	}
	v.text(field, host, maxShortText, false)
}

func (v *validator) sshAgent(s *Spec, field string) {
	a := s.SSHAgent
	if a == nil {
		return
	}
	if !a.Enabled {
		if len(a.Keys) > 0 || a.Confirm != nil {
			v.add(field, "keys and confirm need enabled: true")
		}
		return
	}
	switch {
	case len(a.Keys) == 0:
		v.add(field+".keys", "SSH agent forwarding needs at least one key: a SHA256 fingerprint, the path of a public key file or the comment of a key")
	case len(a.Keys) > maxSSHKeys:
		v.add(field+".keys", "the entry has %d SSH keys; the limit is %d", len(a.Keys), maxSSHKeys)
	}
	for i, k := range a.Keys {
		sub := index(field+".keys", i)
		if strings.TrimSpace(k) == "" {
			v.add(sub, "the key is empty")
			continue
		}
		v.text(sub, k, maxShortText, false)
	}
}

// mcpSelect checks the mcp key of an entry: names of MCP servers of the
// file, each one only once.
func (v *validator) mcpSelect(s *Spec, field string) {
	if s.MCP == nil {
		return
	}
	if len(*s.MCP) > MaxMCPServers {
		v.add(field, "the entry selects %d MCP servers; the limit is %d", len(*s.MCP), MaxMCPServers)
		return
	}
	for i, name := range *s.MCP {
		sub := index(field, i)
		switch {
		case v.f.LookupMCP(name) == nil:
			v.add(sub, "the file has no MCP server %s in mcp.servers", quote(name, 64))
		case slices.Contains((*s.MCP)[:i], name):
			v.add(sub, "the MCP server %s is given more than once", quote(name, 64))
		}
	}
}

// mcp checks the MCP servers of the file.
func (v *validator) mcp() {
	servers := v.f.MCP.Servers
	if len(servers) > MaxMCPServers {
		v.add("mcp.servers", "the file has %d MCP servers; the limit is %d", len(servers), MaxMCPServers)
		return
	}
	for i := range servers {
		m := &servers[i]
		field := index("mcp.servers", i)
		if m.Name != "" && slices.ContainsFunc(servers[:i], func(o MCPServer) bool { return o.Name == m.Name }) {
			v.add(field+".name", "another MCP server has the name %s", quote(m.Name, 64))
		}
		v.mcpServer(m, field)
	}
}

// mcpFieldNames are the keys of the file for the field names of mcpdef
// that differ.
var mcpFieldNames = map[string]string{
	"network_allow":   "network.allow",
	"tools_allow":     "tools.allow",
	"tools_deny":      "tools.deny",
	"timeout_seconds": "timeout",
}

// mcpMessage changes the field names of the API in a message of mcpdef to
// the keys of the file.
var mcpMessage = strings.NewReplacer("network_allow", "network.allow", "tools_allow", "tools.allow", "tools_deny", "tools.deny",
	"timeout_seconds", "timeout", "memory_bytes", "memory", "disk_bytes", "disk", "a stdio server", "a server with a command",
	"a remote server (http or sse)", "a server with a url")

// mcpServer checks one MCP server of the file. The checks of the file come
// first, with the keys of the file. Then mcpdef.ValidateNew checks the
// definition with the rules of the daemon.
func (v *validator) mcpServer(m *MCPServer, field string) {
	before := len(v.errs)
	if m.Name == "" {
		v.add(field+".name", "the MCP server has no name")
	}
	remote, local := m.URL != "", m.Command != ""
	switch {
	case remote && local:
		v.add(field, "give the MCP server a url or a command, not both")
	case !remote && !local:
		v.add(field, "give the MCP server a url (a remote server) or a command (a local server that runs in a helper sandbox)")
	}
	if !local && len(m.Args) > 0 {
		v.add(field+".args", "only a server with a command has args")
	}
	switch {
	case m.Transport == "":
	case local && m.Transport != string(mcpdef.TransportStdio):
		v.add(field+".transport", "a server with a command has the transport stdio, not %s", quote(m.Transport, 32))
	case remote && m.Transport != string(mcpdef.TransportHTTP) && m.Transport != string(mcpdef.TransportSSE):
		v.add(field+".transport", "use http or sse for a server with a url, not %s", quote(m.Transport, 32))
	}
	if remote {
		for _, f := range []struct {
			key string
			set bool
		}{
			{"image", m.Image != ""}, {"env", len(m.Env) > 0}, {"secrets", len(m.Secrets) > 0},
			{"network", len(m.Network.Allow) > 0}, {"resources", m.Resources != Resources{}},
		} {
			if f.set {
				v.add(field+"."+f.key, "only a server with a command has %s", f.key)
			}
		}
	}
	if local {
		if len(m.Headers) > 0 {
			v.add(field+".headers", "only a server with a url has headers")
		}
		if !m.Auth.IsZero() {
			v.add(field+".auth", "only a server with a url has auth; give a server with a command its secrets in secrets")
		}
	}
	v.mcpText(m, field)
	if m.Timeout != "" {
		if _, ok := parseMCPTimeout(m.Timeout); !ok {
			v.add(field+".timeout", "the timeout %s is not valid: use a duration of whole seconds from 1s to 1h, for example 10m",
				quote(m.Timeout, 32))
		}
	}
	v.resources(m.Resources, field+".resources")
	if len(v.errs) > before {
		return
	}
	err := mcpdef.ValidateNew(m.def())
	var fe *mcpdef.FieldError
	if err == nil || !errors.As(err, &fe) {
		return
	}
	key := fe.Field
	if k, ok := mcpFieldNames[key]; ok {
		key = k
	}
	sub := field
	if key != "" && key != "scope" && key != "source" {
		sub = field + "." + key
	}
	v.add(sub, "%s", mcpMessage.Replace(fe.Msg))
}

// mcpText checks the text values of an MCP server for characters that can
// hide text in a terminal, and for their length.
func (v *validator) mcpText(m *MCPServer, field string) {
	one := func(key, s string, max int) {
		if s != "" {
			v.text(field+"."+key, s, max, false)
		}
	}
	list := func(key string, l []string, max int) {
		for i, s := range l {
			v.text(index(field+"."+key, i), s, max, false)
		}
	}
	strMap := func(key string, m map[string]string, max int) {
		for _, k := range sortedKeys(m) {
			sub := join(field+"."+key, k)
			if v.text(sub, k, maxEnvName, false) {
				v.text(sub, m[k], max, false)
			}
		}
	}
	one("name", m.Name, mcpdef.MaxName+1)
	one("url", m.URL, mcpdef.MaxURL)
	one("transport", m.Transport, 32)
	strMap("headers", m.Headers, mcpdef.MaxHeaderValue)
	one("auth.secret", m.Auth.Secret, maxShortText)
	one("auth.kind", m.Auth.Kind, 32)
	one("auth.header", m.Auth.Header, maxShortText)
	one("auth.client_id", m.Auth.ClientID, mcpdef.MaxClientID)
	list("auth.scopes", m.Auth.Scopes, mcpdef.MaxOAuthScope)
	one("command", m.Command, mcpdef.MaxArg)
	list("args", m.Args, mcpdef.MaxArg)
	if len(m.Args) >= mcpdef.MaxCommand {
		v.add(field+".args", "give at most %d arguments", mcpdef.MaxCommand-1)
	}
	one("image", m.Image, mcpdef.MaxImage)
	strMap("env", m.Env, mcpdef.MaxEnvValue)
	strMap("secrets", m.Secrets, maxShortText)
	list("network.allow", m.Network.Allow, maxShortText)
	list("tools.allow", m.Tools.Allow, mcpdef.MaxToolPattern)
	list("tools.deny", m.Tools.Deny, mcpdef.MaxToolPattern)
	one("tool_prefix", m.ToolPrefix, mcpdef.MaxToolPrefix)
	one("timeout", m.Timeout, 32)
	list("agents", m.Agents, maxShortText)
	list("forward", m.Forward, 32)
}

// parseMCPTimeout parses the timeout of an MCP server: a duration of whole
// seconds, from 1s to mcpdef.MaxTimeout.
func parseMCPTimeout(s string) (time.Duration, bool) {
	d, err := time.ParseDuration(s)
	if err != nil || d < time.Second || d > mcpdef.MaxTimeout || d%time.Second != 0 {
		return 0, false
	}
	return d, true
}

// def returns the definition of the server for the daemon, with the
// source env and no scope. Validate checked the values.
func (m *MCPServer) def() mcpdef.Server {
	out := mcpdef.Server{
		Name:         m.Name,
		Source:       mcpdef.SourceEnv,
		URL:          m.URL,
		Headers:      maps.Clone(m.Headers),
		Image:        m.Image,
		Env:          maps.Clone(m.Env),
		Secrets:      maps.Clone(m.Secrets),
		NetworkAllow: slices.Clone(m.Network.Allow),
		Tools:        mcpdef.ToolFilter{Allow: slices.Clone(m.Tools.Allow), Deny: slices.Clone(m.Tools.Deny)},
		ToolPrefix:   m.ToolPrefix,
		Agents:       slices.Clone(m.Agents),
		Enabled:      true,
		Forward:      slices.Clone(m.Forward),
		Auth: mcpdef.Auth{Secret: m.Auth.Secret, Kind: mcpdef.AuthKind(m.Auth.Kind), Header: m.Auth.Header, OAuth: m.Auth.OAuth,
			ClientID: m.Auth.ClientID, Scopes: slices.Clone(m.Auth.Scopes)},
	}
	switch {
	case m.Transport != "":
		out.Transport = mcpdef.Transport(m.Transport)
	case m.Command != "":
		out.Transport = mcpdef.TransportStdio
	default:
		out.Transport = mcpdef.TransportHTTP
	}
	if m.Command != "" {
		out.Command = append([]string{m.Command}, m.Args...)
	}
	if out.Auth.Secret != "" && out.Auth.Kind == "" {
		out.Auth.Kind = mcpdef.AuthBearer
	}
	if d, ok := parseMCPTimeout(m.Timeout); ok {
		out.Timeout = d
	}
	out.Resources.CPUs = m.Resources.CPUs
	for _, sz := range []struct {
		val string
		dst *int64
	}{{m.Resources.Memory, &out.Resources.MemoryBytes}, {m.Resources.Disk, &out.Resources.DiskBytes}} {
		if n, err := config.ParseByteSize(sz.val); sz.val != "" && err == nil && n > 0 {
			*sz.dst = n
		}
	}
	return out
}
