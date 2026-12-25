package agentdef

import (
	"cmp"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/credentials"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/policy"
	"github.com/itbm-labs/sandpit/internal/templates/imageref"
	"github.com/itbm-labs/sandpit/internal/termtext"
)

var (
	namePattern = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	envPattern  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,255}$`)
	// likelyKey matches a text that looks like an API key: 20 or more
	// characters of a key, with no space, and with a letter and a digit.
	likelyKey = regexp.MustCompile(`^[A-Za-z0-9_\-./+=]{20,}$`)
)

// ValidName tells if s can be the name of an agent.
func ValidName(s string) bool { return len(s) <= MaxName && namePattern.MatchString(s) }

// builtinNames returns the names of the built-in agents.
func builtinNames() []string {
	var out []string
	for _, a := range agents.Builtin() {
		if a.Available() {
			out = append(out, a.Name)
		}
	}
	return out
}

// serviceNames returns the names of the credential services.
func serviceNames() []string {
	var out []string
	for _, s := range credentials.Services() {
		if s.Available() {
			out = append(out, s.Name)
		}
	}
	return out
}

// envServices returns the credential service of each guest variable.
func envServices() map[string]string {
	out := map[string]string{}
	for _, s := range credentials.Services() {
		if s.Available() {
			for _, v := range s.EnvVars {
				out[v] = s.Name
			}
		}
	}
	return out
}

// validate checks the values of def, and sets Extends for the name of a
// built-in agent. It records each error.
func (d *decoder) validate(def *Definition) {
	switch {
	case def.Name == "":
		d.add("name", "the key name is missing; give the agent a name, for example my-agent")
	case !ValidName(def.Name):
		d.add("name", "bad name %s: use 1 to %d lower-case letters, digits and single hyphens, and start with a letter", quote(def.Name), MaxName)
	}
	d.line("description", def.Description, maxDescription)
	builtin := builtinNames()
	if slices.Contains(builtin, def.Name) {
		if def.Extends != "" && def.Extends != def.Name {
			d.add("extends", "%s is a built-in agent, and a file with its name changes that agent; remove extends, or give the agent another name", def.Name)
		}
		def.Extends = def.Name
	} else if def.Extends != "" && !slices.Contains(builtin, def.Extends) {
		d.add("extends", "unknown built-in agent %s: use one of %s", quote(def.Extends), strings.Join(builtin, ", "))
		return
	}
	base, _ := agents.Lookup(def.Extends)

	d.base(def)
	if def.Kits != nil {
		d.kits(def)
	} else {
		d.commands(def)
	}
	services := d.services(def, base)
	d.hosts("hosts", def.Hosts, def.Extends != "")
	d.env(def, services)
	d.files(def)
	d.state(def)
	d.validateModel(def.Model)
}

// line checks a text of one line.
func (d *decoder) line(field, s string, limit int) bool {
	switch {
	case len(s) > limit:
		d.add(field, "is longer than %d bytes", limit)
	case termtext.OneLine(s, 0) != s:
		d.add(field, "has a control character")
	default:
		return true
	}
	return false
}

// base checks image, build and kits.
func (d *decoder) base(def *Definition) {
	var have []string
	if d.has("image") {
		have = append(have, "image")
		d.ref("image", def.Image)
	}
	if def.Build != nil {
		have = append(have, "build")
		b := def.Build
		if d.has("build.base") {
			d.ref("build.base", b.Base)
		}
		if len(b.Install) == 0 {
			d.add("build", "needs install: the shell lines that install the agent; for an image that has the agent, use image")
		}
		for i, in := range b.Install {
			field := index("build.install", i)
			switch {
			case strings.TrimSpace(in.Run) == "":
				d.add(field, "the shell line is empty")
			case len(in.Run) > maxInstallLine:
				d.add(field, "the shell line is longer than %d KiB", maxInstallLine>>10)
			case strings.IndexByte(in.Run, 0) >= 0:
				d.add(field, "the shell line has a NUL character")
			}
			if in.User != UserRoot && in.User != UserAgent {
				d.add(field+".user", "unknown user %s: use %s or %s", quote(in.User), UserRoot, UserAgent)
			}
		}
		d.hosts("build.hosts", b.Hosts, false)
	}
	if def.Kits != nil {
		have = append(have, "kits")
	}
	switch {
	case len(have) > 1:
		d.add(have[1], "the file has %s; use only one of image, build and kits", strings.Join(have, " and "))
	case len(have) == 0 && def.Extends == "":
		d.add("", "the agent has no base: give image, build, kits or extends")
	}
}

// has tells if the file has the value field.
func (d *decoder) has(field string) bool {
	_, ok := d.at[field]
	return ok
}

// hostRefPrefixes start the template references that are a path of the host
// of the daemon.
var hostRefPrefixes = []string{"oci-layout:", "docker-archive:"}

// HostRefs returns the references of the images and the kits of d that the
// daemon reads from a path of its host, and not from a registry.
func (d *Definition) HostRefs() []string {
	refs := []string{d.Image}
	if d.Build != nil {
		refs = append(refs, d.Build.Base)
	}
	for _, k := range d.Kits {
		refs = append(refs, k.Ref)
	}
	return slices.DeleteFunc(refs, func(ref string) bool {
		return !slices.ContainsFunc(hostRefPrefixes, func(p string) bool { return strings.HasPrefix(ref, p) })
	})
}

// ref checks a template reference. The daemon reads an OCI layout and a
// Docker archive on its host, so their paths must be absolute.
func (d *decoder) ref(field, s string) {
	if !d.line(field, s, maxRef) {
		return
	}
	for _, p := range hostRefPrefixes {
		if rest, ok := strings.CutPrefix(s, p); ok {
			if !path.IsAbs(rest) && !windowsPath.MatchString(rest) {
				d.add(field, "%s needs an absolute path", p)
			}
			return
		}
	}
	if _, err := imageref.Normalise(s); err != nil {
		d.add(field, "bad image reference %s: %s", quote(s), termtext.OneLine(err.Error(), 200))
	}
}

var windowsPath = regexp.MustCompile(`^[A-Za-z]:[\\/]`)

// kits checks an agent whose base is a list of kits.
func (d *decoder) kits(def *Definition) {
	if def.Extends != "" {
		d.add("kits", "a kit gives its own commands, so an agent with kits cannot use the values of the built-in agent %s; use another name, and no extends", def.Extends)
	}
	for _, k := range []string{"command", "permission_flags", "prompt", "resume", "files", "workspace_trust", "state", "mcp"} {
		if d.has(k) {
			d.add(k, "does not work with kits: the kits give this value")
		}
	}
	if len(def.Kits) == 0 {
		d.add("kits", "the list is empty; give the reference of the workload kit first, and then the other kits")
	}
	for i, k := range def.Kits {
		field := index("kits", i)
		r, err := kits.ParseRef(k.Ref)
		switch {
		case err != nil:
			d.add(field, "%s", termtext.OneLine(err.Error(), 300))
		case r.Kind == kits.RefDir:
			d.add(field, "a kit folder does not work here, because the daemon cannot read it; run: sandpit agent add %s", termtext.OneLine(k.Ref, 200))
		default:
			// An error of the arguments does not repeat a value.
			if err := kits.ValidateRefArgs([]kits.RefArgs{{Ref: k.Ref, Args: k.Args}}); err != nil {
				d.add(field, "%s", termtext.OneLine(err.Error(), 300))
			}
		}
	}
	if len(def.Kits) > kits.MaxKits {
		d.add("kits", "has %d kits; the limit is %d", len(def.Kits), kits.MaxKits)
	}
}

// commands checks the commands of an agent with no kits.
func (d *decoder) commands(def *Definition) {
	if len(def.Command) == 0 && (def.Extends == "" || def.Command != nil) {
		d.add("command", `the start command is missing; give the program and its arguments, for example ["my-agent"]`)
	}
	d.argv("command", def.Command, true)
	if def.Prompt != nil && d.argv("prompt", def.Prompt, true) {
		if n := count(def.Prompt, agents.PromptPlaceholder); n != 1 {
			d.add("prompt", `must have the item "{prompt}" one time; the task of the user replaces it`)
		}
	}
	d.argv("resume", def.Resume, false)
	d.argv("permission_flags", def.PermissionFlags, false)
	if m := def.MCP; m != nil {
		m.URLKey = cmp.Or(m.URLKey, "url")
		if d.homePath("mcp.path", m.Path) {
			files := m.adapter().Files("http://mcp.sandpit.internal/mcp", "token")
			gf := guestproto.AgentFile{Path: files[0].Path, Merge: files[0].Merge, Mode: files[0].Mode, Format: files[0].Format, Under: files[0].Under, OwnedPrefix: files[0].OwnedPrefix}
			switch err := gf.Validate(); {
			case m.Key == "":
				d.add("mcp", "needs key: the name under which the agent reads its servers, for example mcpServers")
			case err != nil:
				d.add("mcp.key", "%s", termtext.OneLine(err.Error(), 200))
			}
		}
		if !simpleKey.MatchString(m.URLKey) {
			d.add("mcp.url_key", "must have only letters, digits, hyphens and underscores")
		}
		d.line("mcp.type", m.Type, 64)
	}
}

func count(list []string, s string) int {
	n := 0
	for _, x := range list {
		if x == s {
			n++
		}
	}
	return n
}

// argv checks the arguments of a command. A complete command has a program,
// and can have the placeholder of the permission flags.
func (d *decoder) argv(field string, argv []string, command bool) bool {
	ok := true
	bad := func(i int, format string, args ...any) {
		ok = false
		d.add(index(field, i), format, args...)
	}
	for i, s := range argv {
		switch {
		case len(s) > maxArg:
			bad(i, "is longer than %d KiB", maxArg>>10)
		case strings.IndexByte(s, 0) >= 0:
			bad(i, "has a NUL character")
		case command && i == 0 && (s == "" || strings.HasPrefix(s, "{")):
			bad(i, "must be the name of a program")
		case s == FlagsPlaceholder && !command, s == agents.PromptPlaceholder && field != "prompt":
			bad(i, "%s does not work here", s)
		}
	}
	if n := count(argv, FlagsPlaceholder); command && n > 1 {
		ok = false
		d.add(field, "has %s %d times; use it one time", FlagsPlaceholder, n)
	}
	return ok
}

// services checks the credential services, and returns the services that
// the agent gets.
func (d *decoder) services(def *Definition, base agents.Agent) []string {
	known := serviceNames()
	for i, s := range def.Services {
		switch {
		case s == BuiltinPlaceholder && def.Extends != "":
		case s == BuiltinPlaceholder:
			d.add(index("services", i), "%s works only for an agent that extends a built-in agent", s)
		case !slices.Contains(known, s):
			d.add(index("services", i), "unknown credential service %s: use one of %s. For another service, define a custom secret with: sandpit secret set-custom", quote(s), strings.Join(known, ", "))
		}
	}
	return expand(def.Services, base.Services)
}

// hosts checks host patterns. builtin tells if the list can have the item
// BuiltinPlaceholder.
func (d *decoder) hosts(field string, hosts []string, builtin bool) {
	for i, h := range hosts {
		switch _, err := policy.ParsePattern(h); {
		case h == BuiltinPlaceholder && builtin:
		case h == BuiltinPlaceholder:
			d.add(index(field, i), "%s works only in hosts, for an agent that extends a built-in agent", h)
		case strings.Contains(h, "://"):
			d.add(index(field, i), "%s is a URL; give only the host and the port, for example api.example.com:443", quote(h))
		case err != nil:
			d.add(index(field, i), "bad host pattern: %s", termtext.OneLine(err.Error(), 300))
		}
	}
}

// env checks the variables. A guest variable of a credential service of the
// agent comes from the service, and a real key does not belong in the file.
func (d *decoder) env(def *Definition, services []string) {
	owner := envServices()
	for _, k := range slices.Sorted(maps.Keys(def.Env)) {
		v := def.Env[k]
		field := "env." + k
		if !simpleKey.MatchString(k) {
			field = "env[" + quote(k) + "]"
		}
		switch svc := owner[k]; {
		case !envPattern.MatchString(k):
			d.add(field, "bad variable name: use letters, digits and underscores, and do not start with a digit")
		case len(v) > maxEnvValue:
			d.add(field, "the value is longer than %d KiB", maxEnvValue>>10)
		case !utf8.ValidString(v) || strings.IndexByte(v, 0) >= 0:
			d.add(field, "the value has a NUL character")
		case svc != "" && slices.Contains(services, svc):
			d.add(field, "the credential service %s gives this variable; remove it, and set the key with: sandpit secret set %s", svc, svc)
		case svc != "" && likelyKey.MatchString(v) && strings.ContainsAny(v, "0123456789") && strings.ContainsFunc(v, isLetter):
			// The error does not repeat the value.
			d.add(field, "the value looks like a key, and an agent file must not hold a key; add %s to services, and set the key with: sandpit secret set %s", svc, svc)
		}
	}
}

func isLetter(r rune) bool { return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' }

// homePath checks a path in the home folder.
func (d *decoder) homePath(field, p string) bool {
	rest, ok := strings.CutPrefix(p, "~/")
	switch {
	case p == "":
		d.add(field, `the path is missing; give a path in the home folder, for example ~/.my-agent/settings.json`)
	case !ok:
		d.add(field, `%s must start with "~/", the home folder of the agent`, quote(p))
	case guestproto.SeedFile{Path: rest}.Validate() != nil || len(p) > maxPath:
		d.add(field, `bad path %s: use a clean path with no ".." and no control character`, quote(p))
	default:
		return true
	}
	return false
}

// files checks the files and the workspace trust file.
func (d *decoder) files(def *Definition) {
	seen := map[string]bool{}
	size := 0
	check := func(field string, f File) {
		if !d.homePath(field+".path", f.Path) {
			return
		}
		if seen[f.Path] {
			d.add(field+".path", "another file has the path %s", quote(f.Path))
		}
		seen[f.Path] = true
		if strings.IndexByte(f.Text, 0) >= 0 {
			d.add(field+".text", "has a NUL character")
		}
		size += len(f.Text)
	}
	for i, f := range def.Files {
		check(index("files", i), f)
	}
	if f := def.WorkspaceTrust; f != nil {
		check("workspace_trust", *f)
	}
	if n := len(seen); n > guestproto.MaxSeedFiles {
		d.add("files", "has %d files; the limit is %d", n, guestproto.MaxSeedFiles)
	}
	if size > MaxFileSize/2 {
		d.add("files", "the files are larger than %d KiB together", MaxFileSize>>11)
	}
}

// state checks the paths that a saved template leaves out.
func (d *decoder) state(def *Definition) {
	for i, p := range def.State {
		d.homePath(index("state", i), p)
	}
}

func index(field string, i int) string { return field + "[" + strconv.Itoa(i) + "]" }
