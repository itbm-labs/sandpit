package policy

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/realpath"
)

// The policy file marks a rule that an approval added with the key
// "source: approval". A rule with no source key, or with "source: user", is
// a user rule. The file never holds preset, template or organisation rules.

// maxFileSize limits the policy file.
const maxFileSize = 4 << 20

func parseFile(data []byte) (*File, error) {
	preset, rules, err := parseFileCompiled(data)
	if err != nil {
		return nil, err
	}
	f := &File{Default: preset, Rules: make([]Rule, len(rules))}
	for i, r := range rules {
		f.Rules[i] = cloneRule(r.Rule)
	}
	return f, nil
}

// parseFileCompiled parses a policy file into its preset and its compiled
// rules.
func parseFileCompiled(data []byte) (Preset, []*cRule, error) {
	preset, rules, err := parseFileNodes(data)
	if err != nil {
		return "", nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return preset, rules, nil
}

func parseFileNodes(data []byte) (Preset, []*cRule, error) {
	if len(data) > maxFileSize {
		return "", nil, fmt.Errorf("the policy file is larger than %d bytes", maxFileSize)
	}
	root, err := decodeOneDocument(data)
	if err != nil {
		return "", nil, err
	}
	return parseRoot(root)
}

// parseRoot reads the root node of a policy file. A nil root is an empty
// file.
func parseRoot(root *yaml.Node) (Preset, []*cRule, error) {
	preset := PresetBalanced
	if root == nil {
		return preset, nil, nil
	}
	if root.Kind != yaml.MappingNode {
		return "", nil, nodeErr(root, "the policy file must be a mapping with the keys default and rules")
	}
	var rules []*cRule
	seen := map[string]bool{}
	for i := 0; i+1 < len(root.Content); i += 2 {
		k, v := root.Content[i], resolve(root.Content[i+1])
		key, err := keyOf(k, seen)
		if err != nil {
			return "", nil, err
		}
		switch key {
		case "default":
			if isNull(v) {
				continue
			}
			s, err := scalar(v, "default")
			if err != nil {
				return "", nil, err
			}
			switch p := Preset(s); p {
			case PresetAllowAll, PresetBalanced, PresetDenyAll:
				preset = p
			default:
				return "", nil, nodeErr(v, "default must be allow-all, balanced or deny-all, not %q", s)
			}
		case "rules":
			if rules, err = parseRuleList(v, ruleFileUser); err != nil {
				return "", nil, err
			}
		default:
			return "", nil, nodeErr(k, "unknown key %q; the keys are default and rules", key)
		}
	}
	ids := map[string]int{}
	for i, r := range rules {
		if j, dup := ids[r.ID]; dup {
			return "", nil, fmt.Errorf("rule %d has the same ID %q as rule %d; remove one of them or give it another id", i+1, r.ID, j+1)
		}
		ids[r.ID] = i
	}
	return preset, rules, nil
}

// decodeOneDocument decodes data into one YAML node. It returns nil for an
// empty document.
func decodeOneDocument(data []byte) (*yaml.Node, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		return nil, err
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("the file must hold only one YAML document")
	}
	root := &doc
	if root.Kind == yaml.DocumentNode {
		if len(root.Content) == 0 {
			return nil, nil
		}
		root = root.Content[0]
	}
	root = resolve(root)
	if isNull(root) {
		return nil, nil
	}
	return root, nil
}

// ruleFileKind selects the keys that a rule in a file can have.
type ruleFileKind int

const (
	ruleFileUser   ruleFileKind = iota // the policy file
	ruleFilePreset                     // a preset file
)

func parseRuleList(n *yaml.Node, kind ruleFileKind) ([]*cRule, error) {
	if isNull(n) {
		return nil, nil
	}
	if n.Kind != yaml.SequenceNode {
		return nil, nodeErr(n, "rules must be a list")
	}
	out := make([]*cRule, 0, len(n.Content))
	for i, item := range n.Content {
		r, err := parseRuleNode(resolve(item), kind)
		if err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
		out = append(out, r)
	}
	return out, nil
}

func parseRuleNode(n *yaml.Node, kind ruleFileKind) (*cRule, error) {
	if n.Kind != yaml.MappingNode {
		return nil, nodeErr(n, `a rule must be a mapping, for example {allow: network, hosts: ["example.com"]}`)
	}
	var r Rule
	var action, source *string
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], resolve(n.Content[i+1])
		key, err := keyOf(k, seen)
		if err != nil {
			return nil, err
		}
		switch key {
		case "allow", "deny":
			if action != nil {
				return nil, nodeErr(k, "a rule must have only one of allow and deny")
			}
			s, err := scalar(v, key)
			if err != nil {
				return nil, err
			}
			if s != string(KindNetwork) && s != string(KindHTTP) && s != string(KindGroup) {
				return nil, nodeErr(v, "%s must be network, http or group, not %q", key, s)
			}
			action = &key
			r.Action = Action(key)
			r.Kind = Kind(s)
		case "hosts":
			if r.Hosts, err = stringList(v, key); err != nil {
				return nil, err
			}
		case "groups":
			if r.Groups, err = stringList(v, key); err != nil {
				return nil, err
			}
		case "methods":
			if r.Methods, err = stringList(v, key); err != nil {
				return nil, err
			}
		case "paths":
			if r.Paths, err = stringList(v, key); err != nil {
				return nil, err
			}
		case "sandbox":
			if kind == ruleFilePreset {
				return nil, nodeErr(k, "a preset rule cannot have a sandbox")
			}
			if r.Sandbox, err = scalar(v, key); err != nil {
				return nil, err
			}
		case "id":
			if r.ID, err = scalar(v, key); err != nil {
				return nil, err
			}
			if r.ID == "" {
				return nil, nodeErr(v, "id must not be empty")
			}
		case "source":
			if kind == ruleFilePreset {
				return nil, nodeErr(k, "a preset rule cannot have a source")
			}
			s, err := scalar(v, key)
			if err != nil {
				return nil, err
			}
			if s != string(SourceUser) && s != string(SourceApproval) && s != string(SourceEnv) {
				return nil, nodeErr(v, "source must be user, approval or env, not %q", s)
			}
			source = &s
		default:
			return nil, nodeErr(k, "unknown key %q; the keys are allow, deny, hosts, groups, methods, paths, sandbox, id and source", key)
		}
	}
	if action == nil {
		return nil, nodeErr(n, "a rule must have allow or deny, for example allow: network")
	}
	if r.Kind == KindGroup && len(r.Hosts) > 0 {
		return nil, nodeErr(n, "a group rule has groups, not hosts; write the hosts into a network rule")
	}
	idPrefix := "r-"
	if kind == ruleFilePreset {
		r.Source = SourcePreset
		idPrefix = "preset-"
	} else {
		r.Source = SourceUser
		if source != nil {
			r.Source = Source(*source)
		}
	}
	c, err := compileRule(r, idPrefix)
	if err != nil {
		return nil, fmt.Errorf("line %d: %w", n.Line, err)
	}
	return c, nil
}

// resolve follows YAML aliases.
func resolve(n *yaml.Node) *yaml.Node {
	for depth := 0; n != nil && n.Kind == yaml.AliasNode && n.Alias != nil && depth < 16; depth++ {
		n = n.Alias
	}
	return n
}

func isNull(n *yaml.Node) bool {
	return n == nil || n.Kind == yaml.ScalarNode && n.Tag == "!!null"
}

func keyOf(k *yaml.Node, seen map[string]bool) (string, error) {
	k = resolve(k)
	if k.Kind != yaml.ScalarNode {
		return "", nodeErr(k, "a key must be text")
	}
	if seen[k.Value] {
		return "", nodeErr(k, "key %q is given more than once", k.Value)
	}
	seen[k.Value] = true
	return k.Value, nil
}

func scalar(n *yaml.Node, key string) (string, error) {
	if n.Kind != yaml.ScalarNode || isNull(n) {
		return "", nodeErr(n, "%s must be a text value", key)
	}
	return n.Value, nil
}

func stringList(n *yaml.Node, key string) ([]string, error) {
	if isNull(n) {
		return nil, nil
	}
	if n.Kind != yaml.SequenceNode {
		return nil, nodeErr(n, `%s must be a list, for example %s: ["value"]`, key, key)
	}
	// An empty list is the same as no list. Marshal writes neither, so
	// both must parse to nil.
	if len(n.Content) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(n.Content))
	for _, item := range n.Content {
		item = resolve(item)
		if item.Kind != yaml.ScalarNode || isNull(item) {
			return nil, nodeErr(item, "each item of %s must be a text value", key)
		}
		out = append(out, item.Value)
	}
	return out, nil
}

func nodeErr(n *yaml.Node, format string, args ...any) error {
	return fmt.Errorf("line %d: %s", n.Line, fmt.Sprintf(format, args...))
}

// fileHeader is the comment at the start of a policy file that the engine
// writes.
const fileHeader = `Sandpit network policy.
default: allow-all | balanced | deny-all
Each rule has "allow: network|http" or "deny: network|http", and hosts.
HTTP rules can also have methods and paths. A rule with "allow: group" has
groups in the place of hosts ("sandpit policy groups" lists them).
"sandbox" limits a rule to one sandbox. "source: approval" marks a rule that
an approval added, and "source: env" a rule of an environment file (it needs a
sandbox).`

func marshalFile(f *File) ([]byte, error) {
	preset, rules, err := f.compiled()
	if err != nil {
		return nil, err
	}
	return marshalRules(preset, rules)
}

// compiled validates the file for Marshal. It skips rules with a source
// other than user, approval and env.
func (f *File) compiled() (Preset, []*cRule, error) {
	preset := f.Default
	if preset == "" {
		preset = PresetBalanced
	}
	switch preset {
	case PresetAllowAll, PresetBalanced, PresetDenyAll:
	default:
		return "", nil, invalidf("unknown preset %q", preset)
	}
	rules := make([]*cRule, 0, len(f.Rules))
	ids := map[string]bool{}
	for i, r := range f.Rules {
		switch r.Source {
		case "", SourceUser, SourceApproval, SourceEnv:
		default:
			continue
		}
		c, err := compileRule(r, "r-")
		if err != nil {
			return "", nil, fmt.Errorf("%w: rule %d: %v", ErrInvalid, i+1, err)
		}
		if ids[c.ID] {
			return "", nil, fmt.Errorf("%w: rule %d: duplicate rule ID %q", ErrInvalid, i+1, c.ID)
		}
		ids[c.ID] = true
		rules = append(rules, c)
	}
	return preset, rules, nil
}

// UnmarshalYAML reads the documented format, so that yaml.Unmarshal into a
// File works as ParseFile does.
func (f *File) UnmarshalYAML(n *yaml.Node) error {
	root := resolve(n)
	if root != nil && root.Kind == yaml.DocumentNode && len(root.Content) > 0 {
		root = resolve(root.Content[0])
	}
	if isNull(root) {
		root = nil
	}
	preset, rules, err := parseRoot(root)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	f.Default, f.Rules = preset, make([]Rule, len(rules))
	for i, r := range rules {
		f.Rules[i] = cloneRule(r.Rule)
	}
	return nil
}

// MarshalYAML writes the documented format, so that yaml.Marshal of a File
// works as Marshal does.
func (f File) MarshalYAML() (any, error) {
	preset, rules, err := f.compiled()
	if err != nil {
		return nil, err
	}
	return fileNode(preset, rules), nil
}

func marshalRules(preset Preset, rules []*cRule) ([]byte, error) {
	doc := &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{fileNode(preset, rules)}}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// fileNode builds the YAML node of a policy file.
func fileNode(preset Preset, rules []*cRule) *yaml.Node {
	str := func(s string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s} }
	quoted := func(s string) *yaml.Node {
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s, Style: yaml.DoubleQuotedStyle}
	}
	flow := func(list []string, q bool) *yaml.Node {
		n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Style: yaml.FlowStyle}
		for _, s := range list {
			if q {
				n.Content = append(n.Content, quoted(s))
			} else {
				n.Content = append(n.Content, str(s))
			}
		}
		return n
	}
	seq := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	if len(rules) == 0 {
		seq.Style = yaml.FlowStyle
	}
	for _, r := range rules {
		m := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		add := func(k string, v *yaml.Node) { m.Content = append(m.Content, str(k), v) }
		add(string(r.Action), str(string(r.Kind)))
		if r.Kind == KindGroup {
			add("groups", flow(r.Groups, false))
		} else {
			add("hosts", flow(r.Hosts, true))
		}
		if len(r.Methods) > 0 {
			add("methods", flow(r.Methods, false))
		}
		if len(r.Paths) > 0 {
			add("paths", flow(r.Paths, true))
		}
		if r.Sandbox != "" {
			add("sandbox", str(r.Sandbox))
		}
		if r.explicitID {
			add("id", str(r.ID))
		}
		if r.Source == SourceApproval || r.Source == SourceEnv {
			add("source", str(string(r.Source)))
		}
		seq.Content = append(seq.Content, m)
	}
	return &yaml.Node{
		Kind:        yaml.MappingNode,
		Tag:         "!!map",
		HeadComment: fileHeader,
		Content:     []*yaml.Node{str("default"), str(string(preset)), str("rules"), seq},
	}
}

// readPolicyFile reads the policy file. A missing file gives nil data and
// no error.
func readPolicyFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxFileSize+1))
	if err != nil {
		return nil, err
	}
	return data, nil
}

// writeFileAtomic writes data to a temporary file in the folder of path,
// and renames it to path. The file has mode 0600. When path is a symbolic
// link, it replaces the target of the link.
func writeFileAtomic(path string, data []byte) (err error) {
	target := path
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		if real, err := realpath.Eval(path); err == nil {
			target = real
		}
	}
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(target)+".tmp-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	if err = tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmp.Name(), target); err != nil {
		return err
	}
	if d, derr := os.Open(dir); derr == nil {
		d.Sync() //nolint:errcheck // Best effort: the rename is done.
		d.Close()
	}
	return nil
}
