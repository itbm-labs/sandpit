package agentdef

import (
	"bytes"
	"strings"

	"go.yaml.in/yaml/v3"
)

// KitFile returns the text of the agent file of an agent that kits make: the
// workload kit first, and then the other kits. The caller gives checked
// kits. An error tells that the result is not a valid agent file, for
// example because of the name.
func KitFile(name, description string, list []Kit) (string, error) {
	type kit struct {
		Ref  string            `yaml:"ref"`
		Args map[string]string `yaml:"args,omitempty"`
	}
	file := struct {
		Version     int    `yaml:"version"`
		Name        string `yaml:"name"`
		Description string `yaml:"description,omitempty"`
		Kits        []kit  `yaml:"kits"`
	}{Version: Version, Name: name, Description: description}
	for _, k := range list {
		file.Kits = append(file.Kits, kit{Ref: k.Ref, Args: k.Args})
	}
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(file); err != nil {
		return "", err
	}
	if err := enc.Close(); err != nil {
		return "", err
	}
	if _, err := Parse(name+Extension, b.Bytes()); err != nil {
		return "", err
	}
	return b.String(), nil
}

// KitName makes the name of an agent from the reference of its workload kit:
// the last part of the repository, for example "acme-agent" for
// "ghcr.io/acme/acme_agent:1.2". It returns "" when no valid name is left.
func KitName(ref string) string {
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	ref = strings.TrimRight(ref, "/\\")
	base := ref[strings.LastIndexAny(ref, "/\\")+1:]
	base, _, _ = strings.Cut(base, ":")
	var b strings.Builder
	for _, r := range strings.ToLower(base) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
			b.WriteByte('-')
		}
	}
	s := b.String()
	if len(s) > MaxName {
		s = s[:MaxName]
	}
	if s = strings.TrimRight(s, "-"); !ValidName(s) {
		return ""
	}
	return s
}
