package config

import (
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/nearest"
)

// UnknownKey is a key of the settings file that no part of Sandpit reads,
// for example a key with a wrong name. It has no effect. Load ignores it,
// so that a daemon also starts with the settings file of a newer version.
type UnknownKey struct {
	// Key is the full name, for example "resources.memroy" or
	// "event_sinks[0].pth".
	Key string
	// Line is the line in the file. The first line is 1.
	Line int
	// Near is the full name of the known key that the user probably meant,
	// or "".
	Near string
}

// String returns the text for a message, with no file name.
func (k UnknownKey) String() string {
	s := fmt.Sprintf("line %d has the unknown key %q, which has no effect", k.Line, shortText(k.Key))
	if k.Near != "" {
		s += fmt.Sprintf(". Did you mean %q?", k.Near)
	}
	return s
}

// UnknownKeys returns the unknown keys of the settings file at path, in the
// order of the file. A missing file has none.
func UnknownKeys(path string) ([]UnknownKey, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	keys, err := unknownIn(data)
	if err != nil {
		return nil, &FileError{Path: path, Err: err}
	}
	return keys, nil
}

// unknownIn returns the unknown keys of data, the text of a settings file.
func unknownIn(data []byte) ([]UnknownKey, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) == 0 {
		return nil, nil // an empty file
	}
	var out []UnknownKey
	walkKeys(reflect.TypeFor[Settings](), doc.Content[0], "", &out)
	return out, nil
}

var unmarshaler = reflect.TypeFor[yaml.Unmarshaler]()

// walkKeys appends the unknown keys of n, a value of the type t at the key
// path. It follows t, so an alias to a parent node cannot make a loop.
func walkKeys(t reflect.Type, n *yaml.Node, path string, out *[]UnknownKey) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	for n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if reflect.PointerTo(t).Implements(unmarshaler) && t != reflect.TypeFor[Agent]() {
		return // a scalar with its own syntax, for example a size
	}
	switch {
	// An Agent can also be a scalar, which has no keys.
	case t.Kind() == reflect.Struct && n.Kind == yaml.MappingNode:
		walkStruct(t, n, path, out)
	case t.Kind() == reflect.Map && n.Kind == yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			walkKeys(t.Elem(), n.Content[i+1], joinKey(path, n.Content[i].Value), out)
		}
	case t.Kind() == reflect.Slice && n.Kind == yaml.SequenceNode:
		for i, v := range n.Content {
			walkKeys(t.Elem(), v, fmt.Sprintf("%s[%d]", path, i), out)
		}
	}
}

func walkStruct(t reflect.Type, n *yaml.Node, path string, out *[]UnknownKey) {
	fields := structKeys(t)
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Tag == "!!merge" {
			// "<<: *name", or a list of names, adds the keys of other maps.
			walkMerge(t, v, path, out)
			continue
		}
		if ft, ok := fields[k.Value]; ok {
			walkKeys(ft, v, joinKey(path, k.Value), out)
			continue
		}
		u := UnknownKey{Key: joinKey(path, k.Value), Line: k.Line}
		if near := nearestKey(k.Value, fields); near != "" {
			u.Near = joinKey(path, near)
		} else {
			u.Near = otherPlace(k.Value)
		}
		*out = append(*out, u)
	}
}

func walkMerge(t reflect.Type, v *yaml.Node, path string, out *[]UnknownKey) {
	for v.Kind == yaml.AliasNode {
		v = v.Alias
	}
	list := []*yaml.Node{v}
	if v.Kind == yaml.SequenceNode {
		list = v.Content
	}
	for _, m := range list {
		for m.Kind == yaml.AliasNode {
			m = m.Alias
		}
		if m.Kind != yaml.MappingNode {
			continue
		}
		// The keys of the map itself have a check at their own place only
		// when a known key holds it, so check them here too. A merge in a
		// merged map is not checked: it could make a loop.
		for i := 0; i+1 < len(m.Content); i += 2 {
			if k := m.Content[i]; k.Tag != "!!merge" {
				walkStruct(t, &yaml.Node{Kind: yaml.MappingNode, Content: m.Content[i : i+2]}, path, out)
			}
		}
	}
}

func joinKey(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// structKeys returns the YAML keys of the struct t with their types.
func structKeys(t reflect.Type) map[string]reflect.Type {
	out := make(map[string]reflect.Type, t.NumField())
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if !f.IsExported() || name == "-" {
			continue
		}
		if name == "" {
			name = strings.ToLower(f.Name) // as package yaml does
		}
		out[name] = f.Type
	}
	return out
}

// nearestKey returns the key of fields that key probably means (package
// nearest). It returns "" when no key is near.
func nearestKey(key string, fields map[string]reflect.Type) string {
	if near := nearest.Matches(key, slices.Collect(maps.Keys(fields))); len(near) > 0 {
		return near[0]
	}
	return ""
}

// otherPlace returns the one key of the settings with the name key in
// another map, for example "resources.memory" for "memory" at the top
// level. It returns "" when there is none or more than one.
func otherPlace(key string) string {
	var found []string
	var walk func(t reflect.Type, path string)
	walk = func(t reflect.Type, path string) {
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if t.Kind() != reflect.Struct || reflect.PointerTo(t).Implements(unmarshaler) {
			return
		}
		for name, ft := range structKeys(t) {
			full := joinKey(path, name)
			if plainKey(name) == plainKey(key) || full == key {
				found = append(found, full)
			}
			walk(ft, full)
		}
	}
	walk(reflect.TypeFor[Settings](), "")
	// mcp.helper.resources has the same keys as resources, which users set
	// more often.
	found = slices.DeleteFunc(found, func(s string) bool { return strings.HasPrefix(s, "mcp.helper.resources.") })
	if len(found) != 1 {
		return ""
	}
	return found[0]
}

// plainKey removes the differences of style from a key.
func plainKey(s string) string {
	return strings.NewReplacer("_", "", "-", "", " ", "").Replace(strings.ToLower(s))
}
