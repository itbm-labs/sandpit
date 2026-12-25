package envfile

import (
	"path"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/portfwd"
)

// LocalFileName is the name of the local file: an optional file next to
// sandpit.yaml with the values of one person. It has the same keys. The
// user keeps it out of version control. ParseWithLocal merges it with the
// shared file:
//
//   - A mapping is merged key by key. A key with no value (null) changes
//     nothing.
//   - A text, a number or a boolean of the local file replaces the value
//     of the shared file.
//   - The items of a list of the local file are added after the items of
//     the shared file. An equal item is not added again.
//   - A list whose order or completeness has a meaning is replaced:
//     agent_args, mcp and ssh_agent.keys of an entry, and each list of an
//     MCP server.
//   - A port replaces the ports of the shared file with the same guest
//     port, and a mount replaces the mount with the same target.
//   - An MCP server is merged with the server of the same name.
const LocalFileName = "sandpit.local.yaml"

// ParseWithLocal is Parse with the content of the local file. The local
// file is in the folder of path. A local file that is empty or has only
// comments changes nothing.
func ParseWithLocal(path string, data, local []byte) (*File, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	d := &decoder{file: abs, pos: map[string]Pos{}}
	root, err := d.root(data)
	if err != nil {
		return nil, err
	}
	ld := &decoder{file: filepath.Join(filepath.Dir(abs), LocalFileName)}
	lroot, err := ld.tree(local)
	if err != nil {
		return nil, err
	}
	d.local = ld.file
	if !isNull(lroot) {
		if lroot.Kind != yaml.MappingNode {
			return nil, ld.errAt(lroot, "", "the file must be a mapping of keys and values, as %s", FileName)
		}
		d.localNodes = map[*yaml.Node]bool{}
		addNodes(d.localNodes, lroot)
		root = mergeNode(root, lroot, "")
	}
	return d.finish(root)
}

// addNodes adds n and all nodes under it to set.
func addNodes(set map[*yaml.Node]bool, n *yaml.Node) {
	set[n] = true
	for _, c := range n.Content {
		addNodes(set, c)
	}
}

// mergeNode returns the value of the shared file with the value of the
// local file. schema is the path of the value in the schema (see
// schemaPath). It does not change its arguments. It leaves a bad value for
// the decoder, which reports it at its position.
func mergeNode(shared, local *yaml.Node, schema string) *yaml.Node {
	switch {
	case isNull(local):
		return shared
	case shared.Kind == yaml.MappingNode && local.Kind == yaml.MappingNode:
		return mergeMapping(shared, local, schema)
	case shared.Kind == yaml.SequenceNode && local.Kind == yaml.SequenceNode:
		return mergeList(shared, local, schema)
	}
	return local
}

// withContent returns a copy of n with other content. The copy has the
// position of n.
func withContent(n *yaml.Node, content []*yaml.Node) *yaml.Node {
	c := *n
	c.Content = content
	return &c
}

// schemaPath returns the path in the schema of a key under parent. The
// keys that the user selects are "*", for example
// "sandboxes.*.secrets.custom.*.env".
func schemaPath(parent, key string) string {
	switch parent {
	case "":
		return key
	case "sandboxes", "sandboxes.*.secrets.custom":
		key = "*"
	}
	return parent + "." + key
}

// mergeMapping merges two mappings key by key. The keys of the shared file
// come first. A key that a file gives twice stays there twice, so that the
// decoder refuses it.
func mergeMapping(shared, local *yaml.Node, schema string) *yaml.Node {
	at := make(map[string]int, len(local.Content)/2)
	for i := 0; i+1 < len(local.Content); i += 2 {
		if k := local.Content[i]; k.Kind == yaml.ScalarNode {
			if _, ok := at[k.Value]; !ok {
				at[k.Value] = i
			}
		}
	}
	used := make(map[int]bool, len(at))
	out := make([]*yaml.Node, 0, len(shared.Content)+len(local.Content))
	for i := 0; i+1 < len(shared.Content); i += 2 {
		k, v := shared.Content[i], shared.Content[i+1]
		if j, ok := at[k.Value]; ok && k.Kind == yaml.ScalarNode && !used[j] {
			used[j] = true
			v = mergeNode(v, local.Content[j+1], schemaPath(schema, k.Value))
		}
		out = append(out, k, v)
	}
	for i := 0; i+1 < len(local.Content); i += 2 {
		if !used[i] {
			out = append(out, local.Content[i], local.Content[i+1])
		}
	}
	return withContent(shared, out)
}

// mergeList merges two lists with the rules of LocalFileName.
func mergeList(shared, local *yaml.Node, schema string) *yaml.Node {
	switch schema {
	case "sandboxes.*.agent_args", "sandboxes.*.mcp", "sandboxes.*.ssh_agent.keys":
		return local
	case "sandboxes.*.ports":
		return mergePorts(shared, local)
	case "sandboxes.*.mounts":
		return mergeMounts(shared, local)
	case "mcp.servers":
		return mergeServers(shared, local)
	}
	if strings.HasPrefix(schema, "mcp.servers.") {
		return local
	}
	have := make(map[string]bool, len(shared.Content))
	for _, n := range shared.Content {
		if n.Kind == yaml.ScalarNode {
			have[n.Value] = true
		}
	}
	out := slices.Clone(shared.Content)
	for _, n := range local.Content {
		if n.Kind != yaml.ScalarNode || !have[n.Value] {
			out = append(out, n)
		}
	}
	return withContent(shared, out)
}

// guestPorts returns the guest ports of a port spec, or nil for a bad one.
func guestPorts(n *yaml.Node) []uint16 {
	if n.Kind != yaml.ScalarNode {
		return nil
	}
	specs, err := portfwd.ParseSpec(n.Value)
	if err != nil {
		return nil
	}
	out := make([]uint16, 0, len(specs))
	for _, s := range specs {
		out = append(out, s.Mapping().GuestPort)
	}
	return out
}

// mergePorts merges two lists of ports. A port of the shared file goes
// when the local file has all its guest ports.
func mergePorts(shared, local *yaml.Node) *yaml.Node {
	have := map[uint16]bool{}
	for _, n := range local.Content {
		for _, p := range guestPorts(n) {
			have[p] = true
		}
	}
	var out []*yaml.Node
	for _, n := range shared.Content {
		ports := guestPorts(n)
		if len(ports) == 0 || slices.ContainsFunc(ports, func(p uint16) bool { return !have[p] }) {
			out = append(out, n)
		}
	}
	return withContent(shared, append(out, local.Content...))
}

// scalarKey returns the text of a key of the mapping n, or "".
func scalarKey(n *yaml.Node, key string) string {
	if n.Kind != yaml.MappingNode {
		return ""
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if v := n.Content[i+1]; n.Content[i].Value == key && v.Kind == yaml.ScalarNode && !isNull(v) {
			return v.Value
		}
	}
	return ""
}

// mergeMounts merges two lists of mounts. A mount of the shared file goes
// when the local file has a mount with the same target.
func mergeMounts(shared, local *yaml.Node) *yaml.Node {
	target := func(n *yaml.Node) string {
		t := scalarKey(n, "target")
		if t == "" {
			return ""
		}
		return path.Clean(t)
	}
	have := map[string]bool{}
	for _, n := range local.Content {
		have[target(n)] = true
	}
	var out []*yaml.Node
	for _, n := range shared.Content {
		if t := target(n); t == "" || !have[t] {
			out = append(out, n)
		}
	}
	return withContent(shared, append(out, local.Content...))
}

// mergeServers merges two lists of MCP servers by the name of the server.
// The other servers of the local file come last. A second server of the
// local file with the same name stays, so that Validate refuses it.
func mergeServers(shared, local *yaml.Node) *yaml.Node {
	out := slices.Clone(shared.Content)
	at := map[string]int{}
	for i, n := range out {
		if name := scalarKey(n, "name"); name != "" {
			if _, ok := at[name]; !ok {
				at[name] = i
			}
		}
	}
	for _, n := range local.Content {
		name := scalarKey(n, "name")
		if i, ok := at[name]; ok && name != "" {
			delete(at, name)
			out[i] = mergeNode(out[i], n, "mcp.servers.*")
			continue
		}
		out = append(out, n)
	}
	return withContent(shared, out)
}
