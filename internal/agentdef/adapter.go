package agentdef

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/agents"
	"github.com/itbm-labs/sandpit/internal/guestproto"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// buildPrefix starts the template references of Build.Ref. The registry
// host does not resolve, so nobody can pull such a name.
const buildPrefix = officialtemplates.Registry + "/agent/"

// buildVersion is a part of the digest in a build reference. Increase it
// when the daemon makes another template from the same definition.
const buildVersion = "1"

// Adapter returns the agent adapter of the definition. labels are the OCI
// labels of the template of the sandbox. They change only an agent that
// extends a built-in agent, as they change the built-in agent, and a value
// of the file wins over them. When the file gives the image, the labels
// change nothing: the user accepted the file, and not the labels of an image
// that another person can change. The template of an agent with Build is not in
// the adapter, because its name depends on the base image of the daemon
// (Build.Ref).
func (d *Definition) Adapter(labels map[string]string) agents.Agent {
	a, ok := agents.Lookup(d.Extends)
	if ok {
		if !d.ownImage() {
			a = a.WithLabels(labels)
		}
	} else {
		a = agents.Agent{Command: agents.ShellCommand(), Services: []string{}, Rules: []string{}}
	}
	a.Name = d.Name
	a.Description = cmp.Or(d.Description, a.Description)
	if d.Image != "" {
		a.Template = d.Image
	}

	flags := a.PermissionFlags
	promptFlags := flags
	if len(a.PromptPermissionFlags) > 0 {
		promptFlags = a.PromptPermissionFlags
	}
	newFlags, newPromptFlags := flags, promptFlags
	if d.PermissionFlags != nil {
		newFlags, newPromptFlags = d.PermissionFlags, d.PermissionFlags
	}
	switch {
	case len(d.Command) > 0:
		a.Command = withFlags(d.Command, newFlags)
	case d.PermissionFlags != nil:
		a.Command = agents.ReplaceFlags(a.Command, flags, newFlags)
	}
	switch {
	case len(d.Prompt) > 0:
		a.Prompt = withFlags(d.Prompt, newPromptFlags)
	case d.PermissionFlags != nil && len(a.Prompt) > 0:
		a.Prompt = agents.ReplaceFlags(a.Prompt, promptFlags, newPromptFlags)
	}
	if len(d.Resume) > 0 {
		// The other fields of the adapter of Extends stay: it finds the
		// conversations of the agent.
		if a.Resume == nil {
			a.Resume = &agents.Resume{}
		}
		a.Resume.Args = d.Resume
	}
	if a.Resume != nil {
		switch {
		case len(d.Prompt) > 0:
			// The file does not tell how its own prompt command goes on
			// with a conversation.
			a.Resume.Prompt = nil
		case d.PermissionFlags != nil && len(a.Resume.Prompt) > 0:
			a.Resume.Prompt = agents.ReplaceFlags(a.Resume.Prompt, promptFlags, newPromptFlags)
		}
	}
	a.PermissionFlags, a.PromptPermissionFlags = newFlags, nil
	if !slices.Equal(newFlags, newPromptFlags) {
		a.PromptPermissionFlags = newPromptFlags
	}

	if len(d.Env) > 0 {
		env := maps.Clone(a.Env)
		if env == nil {
			env = map[string]string{}
		}
		maps.Copy(env, d.Env)
		a.Env = env
	}
	a.Services = expand(d.Services, a.Services)
	a.Rules = expand(d.Hosts, a.Rules)
	a.KeyOnly = slices.DeleteFunc(slices.Clone(a.KeyOnly), func(s string) bool { return !slices.Contains(a.Services, s) })
	a.StatePaths = slices.Concat(a.StatePaths, d.State)
	if d.MCP != nil {
		a.MCP = d.MCP.adapter()
	}
	if d.Model != nil {
		a.Model = d.Model.adapter()
	}
	return agents.New(a)
}

// ownImage tells if the file gives the image of the agent, or the base image
// of its build. The template of a build has the labels of its base image.
func (d *Definition) ownImage() bool {
	return d.Image != "" || d.Build != nil && d.Build.Base != ""
}

// withFlags puts the permission flags in the place of FlagsPlaceholder, or
// at the end of argv.
func withFlags(argv, flags []string) []string {
	if slices.Contains(argv, FlagsPlaceholder) {
		return agents.ReplaceFlags(argv, []string{FlagsPlaceholder}, flags)
	}
	return slices.Concat(argv, flags)
}

// expand returns list with the values of builtin in the place of
// BuiltinPlaceholder, and with no value two times. A nil list gives builtin.
func expand(list, builtin []string) []string {
	if list == nil {
		return builtin
	}
	out := []string{}
	add := func(s string) {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	for _, s := range list {
		if s != BuiltinPlaceholder {
			add(s)
			continue
		}
		for _, b := range builtin {
			add(b)
		}
	}
	return out
}

// adapter returns the MCP adapter for the file of m.
func (m *MCP) adapter() *agents.MCPAdapter {
	return agents.MCPFile{
		Path:   strings.TrimPrefix(m.Path, "~/"),
		TOML:   strings.HasSuffix(m.Path, ".toml"),
		Under:  m.Key,
		URLKey: cmp.Or(m.URLKey, "url"),
		Type:   m.Type,
	}.Adapter()
}

// SeedFiles returns the files of the definition for the guest: Files, then
// WorkspaceTrust. workdir and home are guest paths, which replace the texts
// {workspace} and {home}. A path goes into the text as the content of a JSON
// string, so that a quote in a path cannot end a string of the file. Check
// the result with guestproto.ValidateSeeds: the paths can make the files too
// large.
func (d *Definition) SeedFiles(workdir, home string) []guestproto.SeedFile {
	files := d.Files
	if d.WorkspaceTrust != nil {
		files = append(slices.Clip(files), *d.WorkspaceTrust)
	}
	r := strings.NewReplacer(workspacePlaceholder, jsonText(workdir), homePlaceholder, jsonText(home))
	var out []guestproto.SeedFile
	for _, f := range files {
		out = append(out, guestproto.SeedFile{
			Path:      strings.TrimPrefix(f.Path, "~/"),
			Content:   r.Replace(f.Text),
			Mode:      f.Mode,
			Overwrite: f.Overwrite,
		})
	}
	return out
}

// jsonText returns s as the content of a JSON string, with no quotes.
func jsonText(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return s
	}
	return strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(b.String()), `"`), `"`)
}

// Ref returns the reference of the template that the daemon makes for the
// agent name from b. base is the reference of the base image: Build.Base, or
// the base image of the settings. Another base or another install line gives
// another reference. The hosts of the build do not change what the template
// has, so they are not a part of it.
func (b *Build) Ref(name, base string) string {
	h := sha256.New()
	enc := json.NewEncoder(h)
	// Texts and lists of texts always encode.
	_ = enc.Encode([]string{buildVersion, base})
	_ = enc.Encode(b.Install)
	return buildPrefix + name + ":" + hex.EncodeToString(h.Sum(nil))[:12]
}

// IsBuildRef tells if ref is a reference of Build.Ref, and returns the name
// of the agent.
func IsBuildRef(ref string) (name string, ok bool) {
	rest, ok := strings.CutPrefix(ref, buildPrefix)
	if !ok {
		return "", false
	}
	name, _, ok = strings.Cut(rest, ":")
	return name, ok && ValidName(name)
}
