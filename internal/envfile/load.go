package envfile

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/display"
)

// ErrNotFound is the error of Find when no folder has a file.
var ErrNotFound = errors.New("no " + FileName + " found")

// Find looks for FileName in dir, then in each parent folder of dir. The
// search stops after the first folder that has .git (a file or a folder),
// or after the folder home, or at the root folder. An empty home stops at
// the root folder or at .git only. Find returns the absolute path of the
// file. When no folder has a file, the error wraps ErrNotFound and names
// the last folder that Find looked in.
func Find(dir, home string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if home != "" {
		if h, err := filepath.Abs(home); err == nil {
			home = h
		}
	}
	for {
		p := filepath.Join(dir, FileName)
		fi, err := os.Stat(p)
		switch {
		case err == nil && fi.Mode().IsRegular():
			return p, nil
		case err == nil:
			return "", fmt.Errorf("%s is not a regular file", p)
		case !errors.Is(err, fs.ErrNotExist):
			return "", err
		}
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return "", fmt.Errorf("%w in %s or its parent folders up to the Git work tree", ErrNotFound, dir)
		}
		parent := filepath.Dir(dir)
		if dir == home || parent == dir {
			return "", fmt.Errorf("%w in %s or its parent folders", ErrNotFound, dir)
		}
		dir = parent
	}
}

// Load reads and checks the environment file at path. When the name of the
// file is FileName and its folder has LocalFileName, Load merges the
// values of that file (see LocalFileName). It reads at most MaxFileSize
// bytes of each file. The error of a bad file is an *Error, or several
// joined with errors.Join, each with the line and the column.
func Load(path string) (*File, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	data, err := readFile(abs)
	if err != nil {
		return nil, err
	}
	if filepath.Base(abs) != FileName {
		return Parse(abs, data)
	}
	local := filepath.Join(filepath.Dir(abs), LocalFileName)
	ldata, err := readFile(local)
	if errors.Is(err, fs.ErrNotExist) {
		if _, lerr := os.Lstat(local); lerr != nil {
			return Parse(abs, data)
		}
		return nil, &Error{File: local, Msg: "the file is a symbolic link to a file that does not exist"}
	}
	if err != nil {
		return nil, err
	}
	return ParseWithLocal(abs, data, ldata)
}

// readFile reads at most MaxFileSize+1 bytes of the environment file abs.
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

// Parse decodes and checks the content of an environment file. path is
// the path of the file. Relative paths in the file are relative to its
// folder.
func Parse(path string, data []byte) (*File, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	d := &decoder{file: abs, pos: map[string]Pos{}}
	root, err := d.root(data)
	if err != nil {
		return nil, err
	}
	return d.finish(root)
}

// finish decodes and checks the YAML tree of the file.
func (d *decoder) finish(root *yaml.Node) (*File, error) {
	f, err := d.decode(root)
	if err != nil {
		return nil, err
	}
	f.Path, f.Dir = d.file, filepath.Dir(d.file)
	if err := f.Validate(); err != nil {
		return nil, err
	}
	return f, nil
}

// decoder decodes a file from YAML nodes. It records the position of each
// field.
type decoder struct {
	file string
	pos  map[string]Pos
	// local is the path of the merged LocalFileName, and localNodes has
	// the nodes of that file.
	local      string
	localNodes map[*yaml.Node]bool
}

// posOf returns the position of a node, with the file when n is a node of
// the local file.
func (d *decoder) posOf(n *yaml.Node) Pos {
	p := Pos{Line: n.Line, Col: n.Column}
	if d.localNodes[n] {
		p.File = d.local
	}
	return p
}

// errAt returns an error at the position of n.
func (d *decoder) errAt(n *yaml.Node, field, format string, args ...any) error {
	var p Pos
	if n != nil {
		p = d.posOf(n)
	}
	return newError(d.file, p, field, format, args...)
}

// mark records the position of a field.
func (d *decoder) mark(field string, n *yaml.Node) {
	d.pos[field] = d.posOf(n)
}

// yamlLine finds the line in an error text of the YAML parser, such as
// "yaml: line 3: mapping values are not allowed in this context".
var yamlLine = regexp.MustCompile(`^yaml: line (\d+): (.*)$`)

// root returns the YAML tree of the shared file.
func (d *decoder) root(data []byte) (*yaml.Node, error) {
	root, err := d.tree(data)
	switch {
	case err != nil:
		return nil, err
	case root == nil:
		return nil, &Error{File: d.file, Msg: "the file is empty; it needs version: 1 and sandboxes"}
	case isNull(root):
		return nil, d.errAt(root, "", "the file is empty; it needs version: 1 and sandboxes")
	}
	return root, nil
}

// tree parses the YAML text of one file and checks its nodes (see check).
// It returns nil when the text has no document.
func (d *decoder) tree(data []byte) (*yaml.Node, error) {
	if len(data) > MaxFileSize {
		return nil, &Error{File: d.file, Msg: fmt.Sprintf("the file is larger than %d KiB", MaxFileSize>>10)}
	}
	if !utf8.Valid(data) {
		return nil, &Error{File: d.file, Msg: "the file is not UTF-8 text"}
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		return nil, d.syntaxError(err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, d.syntaxError(err)
		}
		return nil, d.errAt(&extra, "", "the file must hold only one YAML document")
	}
	root := &doc
	if root.Kind == yaml.DocumentNode && len(root.Content) == 1 {
		root = root.Content[0]
	}
	if err := d.check(root, 0); err != nil {
		return nil, err
	}
	return root, nil
}

// decode decodes the YAML tree of the file.
func (d *decoder) decode(root *yaml.Node) (*File, error) {
	f := &File{Local: d.local, pos: d.pos}
	err := d.mapping(root, "", []string{"version", "mcp", "sandboxes"}, func(key string, v *yaml.Node, field string) error {
		switch key {
		case "version":
			n, err := d.int(v, field)
			f.Version = n
			return err
		case "mcp":
			return d.mcp(v, field, &f.MCP)
		default:
			return d.sandboxes(v, field, f)
		}
	})
	return f, err
}

// syntaxError converts an error of the YAML parser.
func (d *decoder) syntaxError(err error) error {
	msg := err.Error()
	if m := yamlLine.FindStringSubmatch(msg); m != nil {
		line, _ := strconv.Atoi(m[1])
		return &Error{File: d.file, Pos: Pos{Line: line}, Msg: cleanText(m[2], 256)}
	}
	return &Error{File: d.file, Msg: cleanText(strings.TrimPrefix(msg, "yaml: "), 256)}
}

// maxDepth is the deepest nesting of YAML nodes that the decoder accepts.
// The schema needs 6 levels.
const maxDepth = 32

// allowedTags are the YAML tags that the file can have.
var allowedTags = map[string]bool{
	"!!str": true, "!!int": true, "!!float": true, "!!bool": true, "!!null": true,
	"!!timestamp": true, "!!map": true, "!!seq": true, "!!merge": true,
}

// check refuses YAML aliases, tags that the schema does not use and deep
// nesting, before the decode.
func (d *decoder) check(n *yaml.Node, depth int) error {
	if depth > maxDepth {
		return d.errAt(n, "", "the YAML nesting is too deep")
	}
	if n.Kind == yaml.AliasNode {
		return d.errAt(n, "", "YAML aliases are not supported; write the value in full")
	}
	if n.Kind != yaml.DocumentNode && !allowedTags[n.ShortTag()] {
		return d.errAt(n, "", "the YAML tag %s is not supported", quote(n.Tag, 64))
	}
	for _, c := range n.Content {
		if err := d.check(c, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// isNull tells if n is empty or null.
func isNull(n *yaml.Node) bool {
	return n == nil || n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null"
}

// simpleKey is a key that a field path can show with no quotes.
var simpleKey = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// join returns the field path of a key under parent.
func join(parent, key string) string {
	if !simpleKey.MatchString(key) {
		key = "[" + quote(key, 64) + "]"
		if parent == "" {
			return key
		}
		return parent + key
	}
	if parent == "" {
		return key
	}
	return parent + "." + key
}

// index returns the field path of a list item.
func index(parent string, i int) string { return parent + "[" + strconv.Itoa(i) + "]" }

// mapping calls fn for each key of the mapping n, in the order of the file.
// It refuses a key that is not text, a key that is not in known (when
// known is not nil) and a key that is given twice.
func (d *decoder) mapping(n *yaml.Node, field string, known []string, fn func(key string, v *yaml.Node, field string) error) error {
	if n.Kind != yaml.MappingNode {
		what := "a mapping of keys and values"
		if field == "" {
			return d.errAt(n, field, "the file must be %s, with version: 1 and sandboxes", what)
		}
		return d.errAt(n, field, "must be %s", what)
	}
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Kind != yaml.ScalarNode || isNull(k) {
			return d.errAt(k, field, "a key must be text")
		}
		sub := join(field, k.Value)
		if known != nil && !contains(known, k.Value) {
			return d.errAt(k, field, "unknown key %s; the keys are %s", quote(k.Value, 64), strings.Join(known, ", "))
		}
		if seen[k.Value] {
			return d.errAt(k, field, "the key %s is given more than once", quote(k.Value, 64))
		}
		seen[k.Value] = true
		d.mark(sub, v)
		if err := fn(k.Value, v, sub); err != nil {
			return err
		}
	}
	return nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// str decodes a text value. A number or a boolean is text too, as YAML
// writes it. Null gives "".
func (d *decoder) str(n *yaml.Node, field string) (string, error) {
	if isNull(n) {
		return "", nil
	}
	if n.Kind != yaml.ScalarNode {
		return "", d.errAt(n, field, "must be a text value")
	}
	return n.Value, nil
}

// int decodes a whole number. Null gives 0.
func (d *decoder) int(n *yaml.Node, field string) (int, error) {
	if isNull(n) {
		return 0, nil
	}
	if n.Kind != yaml.ScalarNode || n.ShortTag() != "!!int" {
		return 0, d.errAt(n, field, "must be a whole number")
	}
	var v int
	if err := n.Decode(&v); err != nil {
		return 0, d.errAt(n, field, "must be a whole number that is not too large")
	}
	return v, nil
}

// bool decodes true or false.
func (d *decoder) bool(n *yaml.Node, field string) (bool, error) {
	if n.Kind != yaml.ScalarNode || n.ShortTag() != "!!bool" {
		return false, d.errAt(n, field, "must be true or false")
	}
	var v bool
	if err := n.Decode(&v); err != nil {
		return false, d.errAt(n, field, "must be true or false")
	}
	return v, nil
}

// list decodes a list of text values. Null gives nil.
func (d *decoder) list(n *yaml.Node, field string) ([]string, error) {
	if isNull(n) {
		return nil, nil
	}
	if n.Kind != yaml.SequenceNode {
		return nil, d.errAt(n, field, `must be a list, for example ["value"]`)
	}
	out := make([]string, 0, len(n.Content))
	for i, item := range n.Content {
		sub := index(field, i)
		d.mark(sub, item)
		if item.Kind != yaml.ScalarNode || isNull(item) {
			return nil, d.errAt(item, sub, "must be a text value")
		}
		out = append(out, item.Value)
	}
	return out, nil
}

// items calls fn for each item of a list. Null has no items.
func (d *decoder) items(n *yaml.Node, field string, fn func(i int, v *yaml.Node, field string) error) error {
	if isNull(n) {
		return nil
	}
	if n.Kind != yaml.SequenceNode {
		return d.errAt(n, field, "must be a list")
	}
	for i, item := range n.Content {
		sub := index(field, i)
		d.mark(sub, item)
		if err := fn(i, item, sub); err != nil {
			return err
		}
	}
	return nil
}

func (d *decoder) sandboxes(n *yaml.Node, field string, f *File) error {
	if isNull(n) {
		return nil
	}
	return d.mapping(n, field, nil, func(key string, v *yaml.Node, sub string) error {
		s := Spec{Key: key}
		if err := d.spec(v, sub, &s); err != nil {
			return err
		}
		f.Sandboxes = append(f.Sandboxes, s)
		return nil
	})
}

// specKeys are the keys of an entry.
var specKeys = []string{
	"agent", "name", "workspace", "mode", "template", "backend", "resources", "mounts", "shadows", "caches",
	"env", "agent_args", "ports", "network", "secrets", "ssh_agent", "setup", "mcp", "display",
	"model", "ask",
}

func (d *decoder) spec(n *yaml.Node, field string, s *Spec) error {
	if isNull(n) {
		return nil
	}
	return d.mapping(n, field, specKeys, func(key string, v *yaml.Node, sub string) error {
		var err error
		switch key {
		case "agent":
			s.Agent, err = d.str(v, sub)
		case "name":
			s.Name, err = d.str(v, sub)
		case "workspace":
			s.Workspace, err = d.str(v, sub)
		case "mode":
			s.Mode, err = d.str(v, sub)
		case "template":
			s.Template, err = d.str(v, sub)
		case "backend":
			s.Backend, err = d.str(v, sub)
		case "resources":
			err = d.resources(v, sub, &s.Resources)
		case "mounts":
			err = d.items(v, sub, func(_ int, item *yaml.Node, f string) error {
				var m Mount
				if err := d.mount(item, f, &m); err != nil {
					return err
				}
				s.Mounts = append(s.Mounts, m)
				return nil
			})
		case "shadows":
			s.Shadows, err = d.list(v, sub)
		case "caches":
			s.Caches, err = d.list(v, sub)
		case "env":
			s.Env, err = d.strMap(v, sub)
		case "agent_args":
			s.AgentArgs, err = d.list(v, sub)
		case "ports":
			s.Ports, err = d.list(v, sub)
		case "network":
			err = d.network(v, sub, &s.Network)
		case "secrets":
			err = d.secrets(v, sub, &s.Secrets)
		case "ssh_agent":
			err = d.sshAgent(v, sub, s)
		case "setup":
			s.Setup, err = d.list(v, sub)
		case "mcp":
			if isNull(v) {
				return d.errAt(v, sub, "must be a list of names of MCP servers of the file, for example [github]; use [] for none")
			}
			var names []string
			names, err = d.list(v, sub)
			if names == nil {
				names = []string{}
			}
			s.MCP = &names
		case "display":
			s.Display, err = d.display(v, sub)
		case "model":
			err = d.model(v, sub, s)
		case "ask":
			s.Ask, err = d.ask(v, sub)
		}
		return err
	})
}

// display decodes the display key: true (the default size), false or null
// (no display), or a size WIDTHxHEIGHT. Validate checks the size.
func (d *decoder) display(n *yaml.Node, field string) (string, error) {
	if n.Kind == yaml.ScalarNode && n.ShortTag() == "!!bool" {
		on, err := d.bool(n, field)
		if err != nil || !on {
			return "", err
		}
		return display.Default().String(), nil
	}
	if n.Kind != yaml.ScalarNode && !isNull(n) {
		return "", d.errAt(n, field, "must be true, false or a size WIDTHxHEIGHT, for example 1280x800")
	}
	return d.str(n, field)
}

// mcpServerKeys are the keys of an MCP server of the file.
var mcpServerKeys = []string{
	"name", "url", "transport", "headers", "auth", "command", "args", "image", "env", "secrets",
	"network", "resources", "tools", "tool_prefix", "timeout", "agents", "forward",
}

// mcp decodes the mcp key of the file.
func (d *decoder) mcp(n *yaml.Node, field string, m *MCP) error {
	if isNull(n) {
		return nil
	}
	return d.mapping(n, field, []string{"servers"}, func(_ string, v *yaml.Node, sub string) error {
		return d.items(v, sub, func(_ int, item *yaml.Node, f string) error {
			if isNull(item) {
				return d.errAt(item, f, "must be an MCP server with a name, and a url or a command")
			}
			var srv MCPServer
			err := d.mcpServer(item, f, &srv)
			m.Servers = append(m.Servers, srv)
			return err
		})
	})
}

func (d *decoder) mcpServer(n *yaml.Node, field string, m *MCPServer) error {
	return d.mapping(n, field, mcpServerKeys, func(key string, v *yaml.Node, sub string) error {
		var err error
		switch key {
		case "name":
			m.Name, err = d.str(v, sub)
		case "url":
			m.URL, err = d.str(v, sub)
		case "transport":
			m.Transport, err = d.str(v, sub)
		case "headers":
			m.Headers, err = d.strMap(v, sub)
		case "auth":
			err = d.mcpAuth(v, sub, &m.Auth)
		case "command":
			m.Command, err = d.str(v, sub)
		case "args":
			m.Args, err = d.list(v, sub)
		case "image":
			m.Image, err = d.str(v, sub)
		case "env":
			m.Env, err = d.strMap(v, sub)
		case "secrets":
			m.Secrets, err = d.strMap(v, sub)
		case "network":
			if isNull(v) {
				return nil
			}
			err = d.mapping(v, sub, []string{"allow"}, func(_ string, v *yaml.Node, sub string) error {
				var err error
				m.Network.Allow, err = d.list(v, sub)
				return err
			})
		case "resources":
			err = d.resources(v, sub, &m.Resources)
		case "tools":
			if isNull(v) {
				return nil
			}
			err = d.mapping(v, sub, []string{"allow", "deny"}, func(key string, v *yaml.Node, sub string) error {
				var err error
				if key == "allow" {
					m.Tools.Allow, err = d.list(v, sub)
				} else {
					m.Tools.Deny, err = d.list(v, sub)
				}
				return err
			})
		case "tool_prefix":
			m.ToolPrefix, err = d.str(v, sub)
		case "timeout":
			m.Timeout, err = d.str(v, sub)
		case "agents":
			m.Agents, err = d.list(v, sub)
		case "forward":
			m.Forward, err = d.list(v, sub)
		}
		return err
	})
}

func (d *decoder) mcpAuth(n *yaml.Node, field string, a *MCPAuth) error {
	if isNull(n) {
		return nil
	}
	return d.mapping(n, field, []string{"secret", "kind", "header", "oauth", "client_id", "scopes"}, func(key string, v *yaml.Node, sub string) error {
		var err error
		switch key {
		case "secret":
			a.Secret, err = d.str(v, sub)
		case "kind":
			a.Kind, err = d.str(v, sub)
		case "header":
			a.Header, err = d.str(v, sub)
		case "oauth":
			a.OAuth, err = d.bool(v, sub)
		case "client_id":
			a.ClientID, err = d.str(v, sub)
		case "scopes":
			a.Scopes, err = d.list(v, sub)
		}
		return err
	})
}

func (d *decoder) resources(n *yaml.Node, field string, r *Resources) error {
	if isNull(n) {
		return nil
	}
	return d.mapping(n, field, []string{"cpus", "memory", "disk"}, func(key string, v *yaml.Node, sub string) error {
		var err error
		switch key {
		case "cpus":
			r.CPUs, err = d.int(v, sub)
		case "memory":
			r.Memory, err = d.str(v, sub)
		case "disk":
			r.Disk, err = d.str(v, sub)
		}
		return err
	})
}

func (d *decoder) mount(n *yaml.Node, field string, m *Mount) error {
	if isNull(n) {
		return d.errAt(n, field, "must be a mount with source and target")
	}
	return d.mapping(n, field, []string{"source", "target", "read_only"}, func(key string, v *yaml.Node, sub string) error {
		var err error
		switch key {
		case "source":
			m.Source, err = d.str(v, sub)
		case "target":
			m.Target, err = d.str(v, sub)
		case "read_only":
			m.ReadOnly, err = d.bool(v, sub)
		}
		return err
	})
}

// strMap decodes a mapping of text values, for env.
func (d *decoder) strMap(n *yaml.Node, field string) (map[string]string, error) {
	if isNull(n) {
		return nil, nil
	}
	out := map[string]string{}
	err := d.mapping(n, field, nil, func(key string, v *yaml.Node, sub string) error {
		if v.Kind != yaml.ScalarNode {
			return d.errAt(v, sub, "must be a text value")
		}
		val := v.Value
		if isNull(v) {
			val = ""
		}
		out[key] = val
		return nil
	})
	return out, err
}

func (d *decoder) network(n *yaml.Node, field string, nw *Network) error {
	if isNull(n) {
		return nil
	}
	return d.mapping(n, field, []string{"allow", "groups", "github_repos", "deny", "http"}, func(key string, v *yaml.Node, sub string) error {
		var err error
		switch key {
		case "allow":
			nw.Allow, err = d.list(v, sub)
		case "groups":
			nw.Groups, err = d.list(v, sub)
		case "github_repos":
			nw.GitHubRepos, err = d.list(v, sub)
		case "deny":
			nw.Deny, err = d.list(v, sub)
		case "http":
			err = d.items(v, sub, func(_ int, item *yaml.Node, f string) error {
				var r HTTPRule
				if isNull(item) {
					return d.errAt(item, f, "must be an HTTP rule with hosts")
				}
				err := d.mapping(item, f, []string{"decision", "hosts", "methods", "paths"}, func(key string, v *yaml.Node, sub string) error {
					var err error
					switch key {
					case "decision":
						r.Decision, err = d.str(v, sub)
					case "hosts":
						r.Hosts, err = d.list(v, sub)
					case "methods":
						r.Methods, err = d.list(v, sub)
					case "paths":
						r.Paths, err = d.list(v, sub)
					}
					return err
				})
				nw.HTTP = append(nw.HTTP, r)
				return err
			})
		}
		return err
	})
}

func (d *decoder) secrets(n *yaml.Node, field string, s *Secrets) error {
	if isNull(n) {
		return nil
	}
	return d.mapping(n, field, []string{"require", "custom"}, func(key string, v *yaml.Node, sub string) error {
		if key == "require" {
			var err error
			s.Require, err = d.list(v, sub)
			return err
		}
		if isNull(v) {
			return nil
		}
		return d.mapping(v, sub, nil, func(name string, item *yaml.Node, f string) error {
			var c CustomSecret
			if isNull(item) {
				return d.errAt(item, f, "must be a custom secret with a host")
			}
			err := d.mapping(item, f, []string{"host", "hosts", "in", "env", "prefix"}, func(key string, v *yaml.Node, sub string) error {
				var err error
				switch key {
				case "host":
					c.Host, err = d.str(v, sub)
				case "hosts":
					c.Hosts, err = d.list(v, sub)
				case "in":
					c.In, err = d.list(v, sub)
				case "env":
					c.Env, err = d.list(v, sub)
				case "prefix":
					p, perr := d.str(v, sub)
					c.Prefix, err = &p, perr
				}
				return err
			})
			if s.Custom == nil {
				s.Custom = map[string]CustomSecret{}
			}
			s.Custom[name] = c
			return err
		})
	})
}

func (d *decoder) sshAgent(n *yaml.Node, field string, s *Spec) error {
	if isNull(n) {
		return nil
	}
	a := &SSHAgent{Enabled: true}
	s.SSHAgent = a
	return d.mapping(n, field, []string{"enabled", "keys", "confirm"}, func(key string, v *yaml.Node, sub string) error {
		var err error
		switch key {
		case "enabled":
			a.Enabled, err = d.bool(v, sub)
		case "keys":
			a.Keys, err = d.list(v, sub)
		case "confirm":
			c, cerr := d.bool(v, sub)
			a.Confirm, err = &c, cerr
		}
		return err
	})
}
