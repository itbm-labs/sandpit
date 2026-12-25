package envfile

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/portfwd"
)

// LocalFileName is the name of the local file of sandpit.yaml: an optional
// file in the same folder with the values of one person. It has the same
// keys. The user keeps it out of version control. For an environment file
// with another name, LocalPath gives the name. LoadWith merges it with the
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
//   - The tag !override replaces a value in full:
//     "ports: !override []".
//
// The trust question covers the two files, because the trust digest is of
// the result.
const LocalFileName = "sandpit.local.yaml"

// localSuffix is in the name of a local file, before the extension.
const localSuffix = ".local"

// overrideTag is the YAML tag that replaces a value in full.
const overrideTag = "!override"

// LoadOptions change LoadWith.
type LoadOptions struct {
	// Args are the values of the arguments of the file, by name.
	Args map[string]string
	// NoLocal ignores the local file.
	NoLocal bool
	// Lookup loads the file only to find its sandboxes. An argument with no
	// value is then not an error: the values that need it are missing in
	// the result, and Validate does not check them.
	Lookup bool
}

// LocalPath returns the path of the local file of the environment file path:
// LocalFileName for FileName.
func LocalPath(path string) string {
	ext := filepath.Ext(path)
	return strings.TrimSuffix(path, ext) + localSuffix + ext
}

// Load reads and checks the environment file at path, and its local file. It
// is LoadWith with no options.
func Load(path string) (*File, error) { return LoadWith(path, LoadOptions{}) }

// LoadWith reads and checks the environment file at path. It merges the local
// file (LocalPath) when there is one. It reads at most MaxFileSize bytes of
// each file. The error of a bad file is an *Error, or several joined with
// errors.Join, each with the file, the line and the column.
func LoadWith(path string, o LoadOptions) (*File, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	data, err := readFile(abs)
	if err != nil {
		return nil, err
	}
	var local *source
	if !o.NoLocal && !strings.HasSuffix(strings.TrimSuffix(abs, filepath.Ext(abs)), localSuffix) {
		p := LocalPath(abs)
		b, err := readFile(p)
		switch {
		case err == nil:
			local = &source{p, b}
		case !errors.Is(err, fs.ErrNotExist):
			return nil, err
		default:
			if _, err := os.Lstat(p); err == nil {
				return nil, &Error{File: p, Msg: "the file is a symbolic link to a file that does not exist"}
			}
		}
	}
	return parseFile(source{abs, data}, local, o)
}

// source is the content of a file.
type source struct {
	path string
	data []byte
}

// readFile reads at most MaxFileSize+1 bytes of an environment file or a
// local file.
func readFile(abs string) ([]byte, error) {
	// Check the type before the open: the open of a named pipe waits
	// until a program writes to it, and an agent can make one in the
	// workspace.
	if fi, err := os.Stat(abs); err == nil && !fi.Mode().IsRegular() {
		return nil, &Error{File: abs, Msg: "the environment file is not a regular file"}
	}
	f, err := os.Open(abs)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, &Error{File: abs, Msg: "the environment file is not a regular file"}
	}
	return io.ReadAll(io.LimitReader(f, MaxFileSize+1))
}

// ParseWithLocal is Parse with the content of the local file (LocalPath).
// A local file that is empty or has only comments changes nothing.
func ParseWithLocal(path string, data, local []byte) (*File, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	return parseFile(source{abs, data}, &source{LocalPath(abs), local}, LoadOptions{})
}

// mergeLocal parses the local file and returns the tree root of the shared
// file with its values. It marks the nodes of the local file, so that an
// error and a position name that file.
func (d *decoder) mergeLocal(root *yaml.Node, local source) (*yaml.Node, error) {
	ld := &decoder{file: local.path, override: map[*yaml.Node]bool{}}
	lroot, err := ld.tree(local.data)
	if err != nil {
		return nil, err
	}
	d.local = local.path
	if isNull(lroot) {
		return root, nil
	}
	if lroot.Kind != yaml.MappingNode {
		return nil, ld.errAt(lroot, "", "the file must be a mapping of keys and values, as %s", FileName)
	}
	d.localNodes, d.override = map[*yaml.Node]bool{}, ld.override
	addNodes(d.localNodes, lroot)
	return d.mergeNode(root, lroot, ""), nil
}

// takeOverride removes the tag !override of the node n of a local file, and
// records it.
func (d *decoder) takeOverride(n *yaml.Node) {
	if n.Tag != overrideTag || d.override == nil {
		return
	}
	d.override[n] = true
	switch n.Kind {
	case yaml.MappingNode:
		n.Tag = "!!map"
	case yaml.SequenceNode:
		n.Tag = "!!seq"
	default:
		n.Tag = ""
	}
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
func (d *decoder) mergeNode(shared, local *yaml.Node, schema string) *yaml.Node {
	switch {
	case d.override[local]:
		return local
	case isNull(local):
		return shared
	case shared.Kind == yaml.MappingNode && local.Kind == yaml.MappingNode:
		return d.mergeMapping(shared, local, schema)
	case shared.Kind == yaml.SequenceNode && local.Kind == yaml.SequenceNode:
		return d.mergeList(shared, local, schema)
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
func (d *decoder) mergeMapping(shared, local *yaml.Node, schema string) *yaml.Node {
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
			v = d.mergeNode(v, local.Content[j+1], schemaPath(schema, k.Value))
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
func (d *decoder) mergeList(shared, local *yaml.Node, schema string) *yaml.Node {
	switch schema {
	case "sandboxes.*.agent_args", "sandboxes.*.mcp", "sandboxes.*.ssh_agent.keys":
		return local
	case "sandboxes.*.ports":
		return mergePorts(shared, local)
	case "sandboxes.*.mounts":
		return mergeMounts(shared, local)
	case "mcp.servers":
		return d.mergeServers(shared, local)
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
	// The merge comes before the values of the arguments (args.go). Only an
	// argument in the guest port makes the guest port unknown.
	host, guest := "", n.Value
	if i := strings.LastIndexByte(guest, ':'); i >= 0 {
		host, guest = argRefRe.ReplaceAllString(guest[:i+1], "1"), guest[i+1:]
	}
	specs, err := portfwd.ParseSpec(host + guest)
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
func (d *decoder) mergeServers(shared, local *yaml.Node) *yaml.Node {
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
			out[i] = d.mergeNode(out[i], n, "mcp.servers.*")
			continue
		}
		out = append(out, n)
	}
	return withContent(shared, out)
}

// Title names the file, and its local file when it has one, for a message.
func (f *File) Title() string {
	if f.Local == "" {
		return f.Path
	}
	return fmt.Sprintf("%s with your local file %s", f.Path, f.Local)
}
