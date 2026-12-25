package config

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/nearest"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// The values of agents.<name>.version that are not a version number.
const (
	// VersionPinned is the version that the Sandpit project tested: the one
	// of the Dockerfile of the official template. It is the default.
	VersionPinned = "pinned"
	// VersionLatest is the newest version that the vendor offers.
	VersionLatest = "latest"
)

// Agent has the settings of one agent, the value of agents.<name>. In the
// file it is a map, or only the text of Template.
type Agent struct {
	// Template is a template reference that replaces the default template
	// of the agent, or the short name of a base template ("slim", "docker"
	// or "full"). A short name keeps the default template and selects its
	// base image, in the place of templates.base_image. Use
	// Settings.AgentTemplate and Settings.AgentBase to read it.
	Template string `yaml:"template,omitempty" json:"template,omitempty"`
	// Version selects the version of the agent in its official template:
	// VersionPinned, VersionLatest or a version number. Empty is
	// VersionPinned. It cannot go with a template reference.
	Version string `yaml:"version,omitempty" json:"version,omitempty"`
}

// UnmarshalYAML reads a map, or a template reference.
func (a *Agent) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		*a = Agent{}
		return n.Decode(&a.Template)
	}
	// The type has no UnmarshalYAML method, so that Decode does not call
	// this function again.
	type plain Agent
	return n.Decode((*plain)(a))
}

// MarshalYAML writes the short form when it is sufficient.
func (a Agent) MarshalYAML() (any, error) {
	if a.Version == "" {
		return a.Template, nil
	}
	type plain Agent
	return plain(a), nil
}

// agentsKey is the key of Settings.Agents, and agentFields are the keys of
// an entry.
const agentsKey = "agents"

var agentFields = []string{"template", "version"}

// agentFieldNames returns the names of the keys of the agent name.
func agentFieldNames(name string) []string {
	var out []string
	for _, f := range agentFields {
		out = append(out, agentsKey+"."+name+"."+f)
	}
	return out
}

// cutAgentField cuts the name of an entry of agents into the name of the
// agent and its key, for example claude and version. The name of an agent can
// have dots: then field is empty. For a typing error in the key, near has the
// names of the keys.
func cutAgentField(entry string) (agent, field string, near []string) {
	if i := strings.LastIndexByte(entry, '.'); i > 0 && slices.Contains(agentFields, entry[i+1:]) {
		return entry[:i], entry[i+1:], nil
	}
	parts := strings.Split(entry, ".")
	for _, p := range parts[1:] {
		for _, f := range agentFields {
			if len(p) <= 64 && nearest.Distance(p, f) <= 2 {
				return "", "", agentFieldNames(parts[0])
			}
		}
	}
	return entry, "", nil
}

// isAgentTemplate tells if path is agents.<name>.template.
func isAgentTemplate(path []string) bool {
	return len(path) == 3 && path[0] == agentsKey && path[2] == agentFields[0]
}

// expandAgent changes an entry of agents from the short form, a text, into a
// map with the template. The comment of the line stays with the template.
func expandAgent(a *yaml.Node) {
	template, comment := a.Value, a.LineComment
	*a = emptyMap(a)
	a.LineComment = ""
	if template == "" {
		return
	}
	mapValue(a, "template").LineComment = comment
	setScalar(a, "template", template, "!!str")
}

// AgentTemplate returns the template reference that the settings have for
// the agent name in the place of its default template, or "".
func (s Settings) AgentTemplate(name string) string {
	t := strings.TrimSpace(s.Agents[name].Template)
	if _, ok := officialtemplates.LookupBase(t); ok {
		return ""
	}
	return t
}

// AgentBase returns the reference of the base image of the default template
// of the agent name: the base template of agents.<name>.template, or
// templates.base_image.
func (s Settings) AgentBase(name string) string {
	if b, ok := officialtemplates.LookupBase(s.Agents[name].Template); ok {
		return b.Ref
	}
	return s.BaseImage()
}

// AgentVersion returns the version of the agent name that the settings
// select: VersionPinned, VersionLatest, or a version number in the form of
// the vendor.
func (s Settings) AgentVersion(name string) string {
	// Validate refuses a version that is not valid.
	v, err := ParseAgentVersion(name, s.Agents[name].Version)
	if err != nil {
		return VersionPinned
	}
	return v
}

// ParseAgentVersion checks a value of agents.<name>.version, and returns a
// version number in the form of the vendor. It refuses an agent that has no
// official template with a version.
func ParseAgentVersion(name, version string) (string, error) {
	tp, ok := officialtemplates.ForAgent(name)
	if !ok {
		return "", fmt.Errorf("the agent %q has no version in Sandpit; the agents with a version are %s", shortText(name), strings.Join(versionAgents(), ", "))
	}
	if version == VersionLatest && tp.Fixed {
		return "", fmt.Errorf("Sandpit cannot find the newest version of %s; a new version comes with a new version of Sandpit, so use %s", name, VersionPinned)
	}
	if version == VersionPinned || version == VersionLatest {
		return version, nil
	}
	v, err := tp.ParseVersion(version)
	if err != nil && tp.Fixed {
		return "", fmt.Errorf("%w; use %s", err, VersionPinned)
	}
	if err != nil {
		return "", fmt.Errorf("%w; use %s, %s or a version number", err, VersionPinned, VersionLatest)
	}
	return v, nil
}

// versionAgents returns the names of the agents with an official template.
func versionAgents() []string {
	var out []string
	for _, tp := range officialtemplates.All() {
		out = append(out, tp.Agent)
	}
	slices.Sort(out)
	return out
}

// validateAgents checks the agents key.
func (s Settings) validateAgents() error {
	for _, name := range slices.Sorted(maps.Keys(s.Agents)) {
		a := s.Agents[name]
		if a.Version == "" {
			continue
		}
		key := "agents." + shortText(name)
		if s.AgentTemplate(name) != "" {
			return fmt.Errorf("%s: set template or version, not both; a template of your own has its own version of the agent", key)
		}
		if _, err := ParseAgentVersion(name, a.Version); err != nil {
			return fmt.Errorf("%s.version: %w", key, err)
		}
	}
	return nil
}

// ErrAgentTemplate is the error of SetAgentVersion for an agent whose
// settings have a template reference.
var ErrAgentTemplate = errors.New("the settings have a template for this agent")

// SetAgentVersion writes agents.<name>.version to the file and reloads it.
// version is a value that ParseAgentVersion accepts. It keeps the comments
// and the other keys of the file. It does not change a file with an error:
// the error is a *FileError. A change applies to new sandboxes.
func (l *Live) SetAgentVersion(name, version string) error {
	version, err := ParseAgentVersion(name, version)
	if err != nil {
		return err
	}
	return l.write(func(root *yaml.Node) error {
		if version == VersionPinned && !hasAgent(root, name) {
			// Pinned is the default.
			return nil
		}
		m := mapValue(root, "agents")
		if isNull(m) {
			*m = emptyMap(m)
		}
		if m.Kind != yaml.MappingNode {
			return errors.New("the key agents of the settings file is not a map that Sandpit can change; change it with an editor")
		}
		a := mapValue(m, name)
		if isEmpty(a) {
			*a = emptyMap(a)
		}
		if a.Kind == yaml.ScalarNode {
			// Only the template.
			if !isBaseName(a) {
				return ErrAgentTemplate
			}
			expandAgent(a)
		}
		if a.Kind != yaml.MappingNode {
			return ErrAgentTemplate
		}
		if mapKey(a, "template") != nil {
			if t := mapValue(a, "template"); !isEmpty(t) && !isBaseName(t) {
				return ErrAgentTemplate
			}
		}
		setScalar(a, "version", version, "!!str")
		return nil
	})
}

// hasAgent tells if the map agents of root has the key name.
func hasAgent(root *yaml.Node, name string) bool {
	return mapKey(root, "agents") != nil && mapKey(mapValue(root, "agents"), name) != nil
}

// isBaseName tells if n is the short name of a base template.
func isBaseName(n *yaml.Node) bool {
	if n.Kind != yaml.ScalarNode {
		return false
	}
	_, ok := officialtemplates.LookupBase(n.Value)
	return ok
}

// isEmpty tells if n has no text: null, or an empty text.
func isEmpty(n *yaml.Node) bool {
	return isNull(n) || n.Kind == yaml.ScalarNode && n.Value == ""
}
