package envfile

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// The local file.
//
// A team commits sandpit.yaml. Each person can put their own changes in
// sandpit.local.yaml in the same folder, and keep that file out of version
// control. The loader merges it into sandpit.yaml:
//
//   - A mapping merges key by key.
//   - A list adds its items to the list of sandpit.yaml. An item that the
//     list has already does not come two times.
//   - Each other value replaces the value of sandpit.yaml.
//   - The tag !override replaces a mapping or a list in full:
//     "ports: !override []".
//
// The trust question covers the two files, because the trust digest is of the
// result.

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
// sandpit.local.yaml for sandpit.yaml.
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
		switch b, err := readFile(p); {
		case err == nil:
			local = &source{p, b}
		case !errors.Is(err, fs.ErrNotExist):
			return nil, err
		}
	}
	return parseFile(source{abs, data}, local, o)
}

// source is the content of a file.
type source struct {
	path string
	data []byte
}

// readFile reads an environment file or a local file.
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
	data, err := io.ReadAll(io.LimitReader(f, MaxFileSize+1))
	if err != nil {
		return nil, err
	}
	return data, nil
}

// readLocal parses the local file and marks its nodes, so that an error and
// a position name that file.
func (d *decoder) readLocal(local source) (*yaml.Node, error) {
	ld := &decoder{file: local.path, override: map[*yaml.Node]bool{}}
	root, err := ld.document(local.data)
	if err != nil {
		return nil, err
	}
	switch {
	case isNull(root):
		return nil, nil
	case root.Kind != yaml.MappingNode:
		return nil, ld.errAt(root, "", "the file must be a mapping of keys and values, as sandpit.yaml")
	}
	d.localFile, d.local, d.override = local.path, map[*yaml.Node]bool{}, ld.override
	var mark func(n *yaml.Node)
	mark = func(n *yaml.Node) {
		d.local[n] = true
		for _, c := range n.Content {
			mark(c)
		}
	}
	mark(root)
	return root, nil
}

// merge merges the node over of the local file into base and returns the
// result.
func (d *decoder) merge(base, over *yaml.Node) (*yaml.Node, error) {
	if d.override[over] || base.Kind != over.Kind {
		return over, nil
	}
	switch base.Kind {
	case yaml.MappingNode:
		seen := map[string]bool{}
		for i := 0; i+1 < len(over.Content); i += 2 {
			k, v := over.Content[i], over.Content[i+1]
			if seen[k.Value] {
				return nil, d.errAt(k, "", "the key %s is given more than once", quote(k.Value, 64))
			}
			seen[k.Value] = true
			at := -1
			for j := 0; j+1 < len(base.Content); j += 2 {
				if base.Content[j].Value == k.Value {
					at = j
					break
				}
			}
			if at < 0 {
				base.Content = append(base.Content, k, v)
				continue
			}
			m, err := d.merge(base.Content[at+1], v)
			if err != nil {
				return nil, err
			}
			base.Content[at+1] = m
		}
		return base, nil
	case yaml.SequenceNode:
		for _, item := range over.Content {
			if item.Kind == yaml.ScalarNode && slices.ContainsFunc(base.Content, func(b *yaml.Node) bool {
				return b.Kind == yaml.ScalarNode && b.Value == item.Value
			}) {
				continue
			}
			base.Content = append(base.Content, item)
		}
		return base, nil
	}
	return over, nil
}

// takeOverride removes the tag !override of n, and records it.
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

// Files returns the paths of the files that f comes from: the environment
// file, and its local file when it has one.
func (f *File) Files() []string {
	if f.Local == "" {
		return []string{f.Path}
	}
	return []string{f.Path, f.Local}
}

// Title names the file, and its local file when it has one, for a message.
func (f *File) Title() string {
	if f.Local == "" {
		return f.Path
	}
	return fmt.Sprintf("%s with %s", f.Path, filepath.Base(f.Local))
}
