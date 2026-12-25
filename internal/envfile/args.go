package envfile

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Arguments of a file.
//
// The args key at the top of the file declares arguments. A value under
// sandboxes and mcp can have a reference ${args.NAME}, and the user gives the
// value with --arg NAME=VALUE:
//
//	args:
//	  node: "22"
//	  region: {description: The test region}
//	sandboxes:
//	  web: {agent: claude, setup: ["nvm install ${args.node}"]}
//
// The loader puts the value in the text of one YAML scalar after the parse,
// so a value can never add a key or a line to the file. An environment
// variable of the host is never a value: a file could else read the secrets
// of the user into a sandbox. The trust digest is of the file with the
// values.

// Limits of the arguments.
const (
	// MaxArgs is the largest number of arguments of a file.
	MaxArgs = 32
	// maxExpanded limits the bytes that the references add to a file.
	maxExpanded = 1 << 20
)

var (
	argNameRe = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
	// argRefRe finds a reference, with the "$" that turns it off.
	argRefRe = regexp.MustCompile(`\$?\$\{args\.[^}]*\}`)
)

// Arg is an argument of the file.
type Arg struct {
	Name string
	// Value is the value of LoadOptions.Args, else the default of the file.
	Value string
	// Description tells the user what the argument is.
	Description string
	// Set tells that the argument has a value.
	Set bool
}

// Args returns the arguments of the file with their values, in the order of
// the file.
func (f *File) Args() []Arg { return slices.Clone(f.args) }

// ArgsText returns the arguments that have a value as text for the plan, for
// example "node=24". It does not have the value of an argument whose name is
// the one of a secret.
func (f *File) ArgsText() string {
	var out []string
	for _, a := range f.args {
		switch {
		case !a.Set:
		case SecretName(a.Name):
			out = append(out, a.Name+"=(not shown)")
		default:
			out = append(out, a.Name+"="+planQuote(a.Value, maxPlanValue))
		}
	}
	return strings.Join(out, ", ")
}

// readArgs decodes the args key.
func (d *decoder) readArgs(n *yaml.Node, field string) error {
	if isNull(n) {
		return nil
	}
	err := d.mapping(n, field, nil, func(name string, v *yaml.Node, sub string) error {
		if !argNameRe.MatchString(name) {
			return d.errAt(v, field, "the argument name %s is not valid: use 1 to 32 lower-case letters, digits, '_' and '-', and start with a letter", quote(name, 64))
		}
		a := Arg{Name: name}
		var err error
		switch {
		case isNull(v):
		case v.Kind == yaml.ScalarNode:
			a.Value, a.Set = v.Value, true
		default:
			err = d.mapping(v, sub, []string{"default", "description"}, func(key string, v *yaml.Node, sub string) error {
				var err error
				if key == "description" {
					a.Description, err = d.str(v, sub)
				} else if !isNull(v) {
					a.Value, err = d.str(v, sub)
					a.Set = true
				}
				return err
			})
		}
		d.args = append(d.args, a)
		return err
	})
	if err == nil && len(d.args) > MaxArgs {
		return d.errAt(n, field, "the file has %d arguments; the limit is %d", len(d.args), MaxArgs)
	}
	return err
}

// setArgs gives the arguments of the file the values of the user.
func (d *decoder) setArgs(values map[string]string) error {
	names := make([]string, 0, len(d.args))
	for _, a := range d.args {
		names = append(names, a.Name)
	}
	for _, k := range sortedKeys(values) {
		i := slices.Index(names, k)
		if i < 0 {
			have := "the file has no args"
			if len(names) > 0 {
				have = "the arguments are " + strings.Join(names, ", ")
			}
			return &Error{File: d.file, Msg: fmt.Sprintf("the file has no argument %s; %s", quote(k, 64), have)}
		}
		if len(values[k]) > maxText {
			return &Error{File: d.file, Msg: fmt.Sprintf("the value of the argument %s has %d bytes; the limit is %d", k, len(values[k]), maxText)}
		}
		d.args[i].Value, d.args[i].Set = values[k], true
	}
	return nil
}

// errNoValue tells that a scalar has a reference to an argument with no
// value, in a Lookup.
var errNoValue = errors.New("an argument has no value")

// expand replaces the references in the values under n. In a Lookup, it
// removes each value whose argument has no value, and sets d.partial.
func (d *decoder) expand(n *yaml.Node, field string) error {
	switch n.Kind {
	case yaml.MappingNode:
		var keep []*yaml.Node
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			err := d.expand(v, join(field, k.Value))
			switch {
			case errors.Is(err, errNoValue):
				d.partial = true
				continue
			case err != nil:
				return err
			}
			keep = append(keep, k, v)
		}
		n.Content = keep
	case yaml.SequenceNode:
		var keep []*yaml.Node
		for i, v := range n.Content {
			err := d.expand(v, index(field, i))
			switch {
			case errors.Is(err, errNoValue):
				d.partial = true
				continue
			case err != nil:
				return err
			}
			keep = append(keep, v)
		}
		n.Content = keep
	case yaml.ScalarNode:
		return d.expandScalar(n, field)
	}
	return nil
}

func (d *decoder) expandScalar(n *yaml.Node, field string) error {
	if !strings.Contains(n.Value, "${args.") {
		return nil
	}
	var first error
	out := argRefRe.ReplaceAllStringFunc(n.Value, func(ref string) string {
		if strings.HasPrefix(ref, "$$") {
			return ref[1:]
		}
		name := ref[len("${args.") : len(ref)-1]
		i := slices.IndexFunc(d.args, func(a Arg) bool { return a.Name == name })
		switch {
		case first != nil:
		case i < 0:
			first = d.errAt(n, field, "the file has no argument %s; add it to args at the top of the file", quote(name, 64))
		case !d.args[i].Set && d.lookup:
			first = errNoValue
		case !d.args[i].Set:
			text := ""
			if s := d.args[i].Description; s != "" {
				text = " (" + cleanText(s, 200) + ")"
			}
			first = d.errAt(n, field, "the argument %s has no value%s; give it with --arg %s=VALUE", name, text, name)
		default:
			return d.args[i].Value
		}
		return ""
	})
	if first != nil {
		return first
	}
	if d.expanded += len(out); d.expanded > maxExpanded {
		return d.errAt(n, field, "the arguments make the file too large")
	}
	if d.raw == nil {
		d.raw = map[*yaml.Node]string{}
	}
	d.raw[n] = n.Value
	n.Value = out
	if n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) == 0 {
		// A value with no quotes gets its type from the new text, for
		// example a number for cpus.
		n.Tag = ""
	}
	return nil
}
