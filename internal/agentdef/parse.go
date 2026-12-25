package agentdef

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/termtext"
)

// keys are the keys of an agent file, in the order of the documentation.
// Each list belongs to the object with the field path of its map key.
var keys = map[string][]string{
	"": {
		"version", "name", "description", "extends", "image", "build", "kits",
		"command", "permission_flags", "prompt", "resume", "env", "services", "hosts",
		"files", "workspace_trust", "state", "mcp", "model",
	},
	"build":           {"base", "install", "hosts"},
	"build.install":   {"run", "user"},
	"kits":            {"ref", "args"},
	"files":           {"path", "text", "mode", "overwrite"},
	"workspace_trust": {"path", "text", "mode", "overwrite"},
	"mcp":             {"path", "key", "url_key", "type"},
	"model":           {"api", "env"},
}

// maxDepth is the deepest nesting of YAML nodes that the decoder accepts.
// The format needs 4 levels.
const maxDepth = 16

// place is a line and a column of the file.
type place struct{ line, col int }

// decoder decodes a definition from YAML nodes. It records the place of
// each value for the errors of validate.
type decoder struct {
	file string
	at   map[string]place
	errs []error
}

// ReadFile reads the agent file at path, and returns at most MaxFileSize+1
// bytes. It refuses a file that is not a regular file: the open of a named
// pipe waits until a program writes to it.
func ReadFile(path string) ([]byte, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, &os.PathError{Op: "read", Path: path, Err: errors.New("not a regular file")}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err = f.Stat(); err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, &os.PathError{Op: "read", Path: path, Err: errors.New("not a regular file")}
	}
	return io.ReadAll(io.LimitReader(f, MaxFileSize+1))
}

// Parse decodes and checks an agent file. file is the name of the file for
// the errors. The error is an *Error, or some of them joined with
// errors.Join.
func Parse(file string, data []byte) (*Definition, error) {
	d := &decoder{file: termtext.OneLine(file, 0), at: map[string]place{}}
	def, err := d.parse(data)
	if err != nil {
		return nil, errors.Join(append(d.errs, err)...)
	}
	d.validate(def)
	if len(d.errs) > 0 {
		slices.SortStableFunc(d.errs, func(a, b error) int {
			x, y := Errors(a)[0], Errors(b)[0]
			return cmp.Or(cmp.Compare(x.Line, y.Line), cmp.Compare(x.Col, y.Col))
		})
		return nil, errors.Join(d.errs...)
	}
	return def, nil
}

// decodeJSON returns a copy of def through its JSON form.
func decodeJSON(def *Definition) (*Definition, error) {
	b, err := json.Marshal(def)
	if err != nil {
		return nil, err
	}
	var out Definition
	return &out, json.Unmarshal(b, &out)
}

// failf returns an error at the node n.
func (d *decoder) failf(n *yaml.Node, field, format string, args ...any) error {
	e := &Error{File: d.file, Field: field, Msg: fmt.Sprintf(format, args...)}
	if n != nil {
		e.Line, e.Col = n.Line, n.Column
	}
	return e
}

// add records an error of the value field.
func (d *decoder) add(field, format string, args ...any) {
	e := &Error{File: d.file, Field: field, Msg: fmt.Sprintf(format, args...)}
	// A value that is not in the file has the place of its parent. The
	// parent of all values is the file, with the field path "".
	f := field
	for f != "" && !d.has(f) {
		f = f[:max(strings.LastIndexAny(f, ".["), 0)]
	}
	p := d.at[f]
	e.Line, e.Col = p.line, p.col
	d.errs = append(d.errs, e)
}

// yamlLine finds the line in an error text of the YAML parser.
var yamlLine = regexp.MustCompile(`^yaml: line (\d+): (.*)$`)

func (d *decoder) syntaxError(err error) error {
	msg := err.Error()
	e := &Error{File: d.file}
	if m := yamlLine.FindStringSubmatch(msg); m != nil {
		e.Line, _ = strconv.Atoi(m[1])
		msg = m[2]
	}
	msg = strings.TrimPrefix(msg, "yaml: ")
	if strings.HasPrefix(msg, "mapping values are not allowed") {
		// The frequent mistake: a shell line such as "echo a: b".
		msg += `; put a text that has a colon and a space in quotes, or write it on the lines after "|"`
	}
	e.Msg = termtext.OneLine(msg, 256)
	return e
}

const emptyFile = "the file is empty; it needs version: 1, a name, and the values of the agent"

func (d *decoder) parse(data []byte) (*Definition, error) {
	switch {
	case len(data) > MaxFileSize:
		return nil, d.failf(nil, "", "the file is larger than %d KiB", MaxFileSize>>10)
	case !utf8.Valid(data):
		return nil, d.failf(nil, "", "the file is not UTF-8 text")
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc, extra yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, d.failf(nil, "", emptyFile)
		}
		return nil, d.syntaxError(err)
	}
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, d.syntaxError(err)
		}
		return nil, d.failf(&extra, "", "the file must hold only one YAML document")
	}
	root := &doc
	if root.Kind == yaml.DocumentNode && len(root.Content) == 1 {
		root = root.Content[0]
	}
	if err := d.check(root, 0); err != nil {
		return nil, err
	}
	if isNull(root) {
		return nil, d.failf(root, "", emptyFile)
	}
	return d.definition(root)
}

// tags are the YAML tags that the file can have.
var tags = []string{"!!str", "!!int", "!!float", "!!bool", "!!null", "!!timestamp", "!!map", "!!seq"}

// check refuses YAML aliases, tags that the format does not use and deep
// nesting, before the decode.
func (d *decoder) check(n *yaml.Node, depth int) error {
	switch {
	case depth > maxDepth:
		return d.failf(n, "", "the YAML nesting is too deep")
	case n.Kind == yaml.AliasNode:
		return d.failf(n, "", "YAML aliases are not supported; write the value in full")
	case n.Kind != yaml.DocumentNode && !slices.Contains(tags, n.ShortTag()):
		return d.failf(n, "", "the YAML tag %s is not supported", quote(n.ShortTag()))
	}
	for _, c := range n.Content {
		if err := d.check(c, depth+1); err != nil {
			return err
		}
	}
	return nil
}

func isNull(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null" }

// quote returns s in quotes for an error, cut and with no control character.
func quote(s string) string { return strconv.Quote(termtext.OneLine(s, 80)) }

func (d *decoder) mark(field string, n *yaml.Node) { d.at[field] = place{n.Line, n.Column} }

// mapping calls fn for each key of n. known are the keys that it can have,
// or nil for each name.
func (d *decoder) mapping(n *yaml.Node, field string, known []string, fn func(key string, v *yaml.Node, field string) error) error {
	if n.Kind != yaml.MappingNode {
		if field == "" {
			return d.failf(n, field, "the file must be a mapping of keys and values, with version: 1 and a name")
		}
		return d.failf(n, field, "must be a mapping of keys and values")
	}
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		switch {
		case k.Kind != yaml.ScalarNode || isNull(k):
			return d.failf(k, field, "a key must be text")
		case known != nil && !slices.Contains(known, k.Value):
			// Go on, so that the user sees each wrong key at once.
			d.errs = append(d.errs, d.failf(k, field, "unknown key %s; the keys are %s", quote(k.Value), strings.Join(known, ", ")))
			continue
		case seen[k.Value]:
			return d.failf(k, field, "the key %s is in the file more than one time", quote(k.Value))
		}
		seen[k.Value] = true
		sub := k.Value
		if known == nil && !simpleKey.MatchString(sub) {
			sub = "[" + quote(sub) + "]"
		} else if field != "" {
			sub = "." + sub
		}
		sub = field + sub
		d.mark(sub, v)
		if err := fn(k.Value, v, sub); err != nil {
			return err
		}
	}
	return nil
}

// simpleKey is a key that a field path shows with no quotes.
var simpleKey = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// text decodes a text value. With number, a number or a boolean is text
// too, as YAML writes it.
func (d *decoder) text(n *yaml.Node, field string) (string, error) {
	if n.Kind != yaml.ScalarNode || isNull(n) {
		return "", d.failf(n, field, "must be text")
	}
	return n.Value, nil
}

func (d *decoder) bool(n *yaml.Node, field string) (bool, error) {
	var v bool
	if n.Kind != yaml.ScalarNode || n.ShortTag() != "!!bool" || n.Decode(&v) != nil {
		return false, d.failf(n, field, "must be true or false")
	}
	return v, nil
}

// items calls fn for each item of the list n.
func (d *decoder) items(n *yaml.Node, field string, limit int, fn func(v *yaml.Node, field string) error) error {
	if n.Kind != yaml.SequenceNode {
		return d.failf(n, field, `must be a list, for example ["value"]`)
	}
	if len(n.Content) > limit {
		return d.failf(n.Content[limit], field, "has %d items; the limit is %d", len(n.Content), limit)
	}
	for i, item := range n.Content {
		sub := field + "[" + strconv.Itoa(i) + "]"
		d.mark(sub, item)
		if err := fn(item, sub); err != nil {
			return err
		}
	}
	return nil
}

// list decodes a list of texts. The result is never nil, so that an empty
// list is not the same as a missing one.
func (d *decoder) list(n *yaml.Node, field string) ([]string, error) {
	out := []string{}
	err := d.items(n, field, maxList, func(v *yaml.Node, sub string) error {
		s, err := d.text(v, sub)
		out = append(out, s)
		return err
	})
	return out, err
}

// texts decodes a mapping of texts.
func (d *decoder) texts(n *yaml.Node, field string) (map[string]string, error) {
	out := map[string]string{}
	err := d.mapping(n, field, nil, func(key string, v *yaml.Node, sub string) error {
		if len(out) >= maxList {
			return d.failf(v, field, "has more than %d keys", maxList)
		}
		s, err := d.text(v, sub)
		out[key] = s
		return err
	})
	return out, err
}

func (d *decoder) definition(root *yaml.Node) (*Definition, error) {
	def := &Definition{}
	d.mark("", root)
	version := false
	err := d.mapping(root, "", keys[""], func(key string, v *yaml.Node, field string) error {
		var err error
		switch key {
		case "version":
			version = true
			if v.Kind != yaml.ScalarNode || v.Value != strconv.Itoa(Version) {
				return d.failf(v, field, "this version of Sandpit reads only version: %d", Version)
			}
		case "name":
			def.Name, err = d.text(v, field)
		case "description":
			def.Description, err = d.text(v, field)
		case "extends":
			def.Extends, err = d.text(v, field)
		case "image":
			def.Image, err = d.text(v, field)
		case "build":
			def.Build, err = d.build(v, field)
		case "kits":
			def.Kits = []Kit{}
			err = d.items(v, field, maxList, func(v *yaml.Node, sub string) error {
				k, err := d.kit(v, sub)
				def.Kits = append(def.Kits, k)
				return err
			})
		case "command":
			def.Command, err = d.list(v, field)
		case "permission_flags":
			def.PermissionFlags, err = d.list(v, field)
		case "prompt":
			def.Prompt, err = d.list(v, field)
		case "resume":
			def.Resume, err = d.list(v, field)
		case "env":
			def.Env, err = d.texts(v, field)
		case "services":
			def.Services, err = d.list(v, field)
		case "hosts":
			def.Hosts, err = d.list(v, field)
		case "files":
			err = d.items(v, field, maxList, func(v *yaml.Node, sub string) error {
				f, err := d.fileValue(v, sub, "files")
				def.Files = append(def.Files, f)
				return err
			})
		case "workspace_trust":
			var f File
			f, err = d.fileValue(v, field, "workspace_trust")
			def.WorkspaceTrust = &f
		case "state":
			def.State, err = d.list(v, field)
		case "mcp":
			def.MCP, err = d.mcp(v, field)
		case "model":
			def.Model, err = d.model(v, field)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	if !version {
		return nil, d.failf(root, "", "the key version is missing; write version: %d", Version)
	}
	return def, nil
}

func (d *decoder) build(n *yaml.Node, field string) (*Build, error) {
	b := &Build{}
	err := d.mapping(n, field, keys["build"], func(key string, v *yaml.Node, sub string) error {
		var err error
		switch key {
		case "base":
			b.Base, err = d.text(v, sub)
		case "install":
			err = d.items(v, sub, maxInstall, func(v *yaml.Node, sub string) error {
				in, err := d.install(v, sub)
				b.Install = append(b.Install, in)
				return err
			})
		case "hosts":
			b.Hosts, err = d.list(v, sub)
		}
		return err
	})
	return b, err
}

// install decodes a text, which runs as root, or a mapping with run and
// user.
func (d *decoder) install(n *yaml.Node, field string) (Install, error) {
	in := Install{User: UserRoot}
	if n.Kind == yaml.ScalarNode {
		var err error
		in.Run, err = d.text(n, field)
		return in, err
	}
	err := d.mapping(n, field, keys["build.install"], func(key string, v *yaml.Node, sub string) error {
		var err error
		switch key {
		case "run":
			in.Run, err = d.text(v, sub)
		case "user":
			in.User, err = d.text(v, sub)
		}
		return err
	})
	return in, err
}

// kit decodes a kit reference, or a mapping with ref and args.
func (d *decoder) kit(n *yaml.Node, field string) (Kit, error) {
	var k Kit
	if n.Kind == yaml.ScalarNode {
		var err error
		k.Ref, err = d.text(n, field)
		return k, err
	}
	err := d.mapping(n, field, keys["kits"], func(key string, v *yaml.Node, sub string) error {
		var err error
		switch key {
		case "ref":
			k.Ref, err = d.text(v, sub)
		case "args":
			k.Args, err = d.texts(v, sub)
		}
		return err
	})
	return k, err
}

func (d *decoder) fileValue(n *yaml.Node, field, kind string) (File, error) {
	var f File
	err := d.mapping(n, field, keys[kind], func(key string, v *yaml.Node, sub string) error {
		var err error
		switch key {
		case "path":
			f.Path, err = d.text(v, sub)
		case "text":
			f.Text, err = d.text(v, sub)
		case "mode":
			// YAML reads 0644 as a number, so the text of the node counts.
			var s string
			if s, err = d.text(v, sub); err != nil {
				return err
			}
			m, perr := strconv.ParseUint(strings.TrimPrefix(s, "0o"), 8, 32)
			if perr != nil || m == 0 || m > 0o777 {
				return d.failf(v, sub, `must be permission bits as an octal number, for example "0644"`)
			}
			f.Mode = uint32(m)
		case "overwrite":
			f.Overwrite, err = d.bool(v, sub)
		}
		return err
	})
	return f, err
}

func (d *decoder) mcp(n *yaml.Node, field string) (*MCP, error) {
	m := &MCP{}
	err := d.mapping(n, field, keys["mcp"], func(key string, v *yaml.Node, sub string) error {
		s, err := d.text(v, sub)
		switch key {
		case "path":
			m.Path = s
		case "key":
			m.Key = s
		case "url_key":
			m.URLKey = s
		case "type":
			m.Type = s
		}
		return err
	})
	return m, err
}
