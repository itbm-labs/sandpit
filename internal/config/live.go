package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/realpath"
)

// Live holds the current settings and reloads them from the file.
//
// A reload changes the values that Get returns at once. But each part of
// the daemon reads the settings at its own time, so a change applies at
// one of these times:
//
//   - At once. The daemon reads backend each time it makes a sandbox, and
//     ssh_agent.socket each time it connects to the host SSH agent. It
//     reads templates.base_image each time it makes a sandbox with the
//     default template of an agent. It reads oauth.open_command each time
//     it opens a login URL on the host. The registry mirror reads
//     mirror.max_size and mirror.host_credentials each time it uses them.
//     The MCP gateway reads mcp.call_timeout and mcp.max_result for each
//     MCP request, and mcp.helper.idle_timeout each time it examines the
//     helper sandboxes. The daemon reads mcp.helper.resources each time it
//     makes a helper sandbox. The event sinks apply a change of
//     event_sinks at the reload. The gateway reads credentials.rate_limits
//     for each request into which it writes a credential,
//     credentials.only_injected and credentials.own_key_hosts for each
//     request to a host that they name, and
//     network.upstream_proxy_resolves for each connection. The daemon reads
//     the credential_helpers keys each time it calls a credential helper.
//     The CLI reads updates.check and detach_keys from the file for each
//     command.
//   - At the next start of a sandbox. The backend reads microvm.libkrun_path,
//     microvm.kernel_path, microvm.openvmm_path and
//     microvm.windows_appcontainer when it starts a sandbox. The daemon
//     reads file_events.enabled, file_events.max_watches,
//     oauth.browser_shim, mirror.enabled and mcp.gateway when a sandbox
//     starts. A running sandbox keeps the values of its start.
//   - At the next start of the daemon. The daemon reads its restart keys
//     (decision_hooks, network.upstream_ca_file, remote.ssh, the
//     remote.tls keys and drivers.plugins) only when it starts. The
//     daemon log tells when a reload changes one of them.
//
// SetApprovals, SetDefaults, SetMCPGateway and Change change the file and
// reload it. They keep the comments and the other keys of the file.
type Live struct {
	path string
	// wmu orders Reload and the Set methods: each holds it from
	// the read of the file to the update of cur, so that a reload cannot
	// put back the settings of a file that a writer changed since.
	wmu sync.Mutex
	// mu guards cur. Get takes only mu, so it does not wait for file I/O.
	mu  sync.RWMutex
	cur Settings
}

// NewLive loads the file at path.
func NewLive(path string) (*Live, error) {
	s, err := Load(path)
	l := &Live{path: path, cur: s}
	return l, err
}

// Get returns the current settings.
func (l *Live) Get() Settings {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.cur
}

func (l *Live) set(s Settings) {
	l.mu.Lock()
	l.cur = s
	l.mu.Unlock()
}

// Reload reads the file again. On error, the old settings stay.
func (l *Live) Reload() error {
	l.wmu.Lock()
	defer l.wmu.Unlock()
	s, err := Load(l.path)
	if err != nil {
		return err
	}
	l.set(s)
	return nil
}

// SetApprovals writes the approval settings to the file and reloads it. It
// keeps the comments and the other keys of the file. It does not change a
// file with an error: the error is a *FileError.
func (l *Live) SetApprovals(enabled bool, timeout time.Duration) error {
	return l.write(func(root *yaml.Node) error {
		v := mapValue(root, "approvals")
		if v.Kind != yaml.MappingNode {
			*v = emptyMap(v)
		}
		setScalar(v, "enabled", fmt.Sprint(enabled), "!!bool")
		setScalar(v, "timeout", timeout.String(), "!!str")
		return nil
	})
}

// SetMCPGateway writes mcp.gateway to the file and reloads it. It keeps
// the comments and the other keys of the file. It does not change a file
// with an error: the error is a *FileError. A change applies at the next
// start of a sandbox.
func (l *Live) SetMCPGateway(enabled bool) error {
	return l.write(func(root *yaml.Node) error {
		v := mapValue(root, "mcp")
		if v.Kind != yaml.MappingNode {
			*v = emptyMap(v)
		}
		setScalar(v, "gateway", fmt.Sprint(enabled), "!!bool")
		return nil
	})
}

// SetDefaults writes the default backend and the default resources of new
// sandboxes to the file, and reloads it. An empty backend keeps the backend
// key of the file. A nil r keeps the resources keys of the file. Else
// SetDefaults writes all three resources keys: memory and disk as sizes,
// for example "4GiB". A zero value removes its key, so the default of the
// host applies. With an empty backend and a nil r, SetDefaults only
// reloads the file.
//
// SetDefaults keeps the comments and the other keys of the file. It
// refuses an unknown backend and negative resources, and it does not
// write a file that Load would refuse. It does not change a file with an
// error: the error is a *FileError. A change applies to new sandboxes.
func (l *Live) SetDefaults(backend string, r *Resources) error {
	// The backend can be a driver plug-in of the current settings.
	if err := validateBackend(backend, l.Get().Drivers.Plugins); err != nil {
		return err
	}
	if r != nil {
		if err := validateResources(*r); err != nil {
			return err
		}
	}
	if backend == "" && r == nil {
		// Nothing to change: do not write the file again, but reload it.
		return l.Reload()
	}
	return l.write(func(root *yaml.Node) error {
		if backend != "" {
			setScalar(root, "backend", backend, "!!str")
		}
		if r == nil {
			return nil
		}
		v := mapValue(root, "resources")
		if v.Kind != yaml.MappingNode {
			*v = emptyMap(v)
		}
		// Set the keys first, and then remove the zero keys, so that the
		// comments of a removed key can move to a key that stays.
		var zero []string
		for _, f := range []struct {
			key string
			v   int64
			sz  bool
		}{{"cpus", int64(r.CPUs), false}, {"memory", int64(r.Memory), true}, {"disk", int64(r.Disk), true}} {
			switch {
			case f.v == 0:
				zero = append(zero, f.key)
			case f.sz:
				val, tag := formatSize(f.v), "!!str"
				if strings.TrimLeft(val, "0123456789") == "" {
					tag = "!!int"
				}
				setScalar(v, f.key, val, tag)
			default:
				setScalar(v, f.key, strconv.FormatInt(f.v, 10), "!!int")
			}
		}
		left := ""
		for _, k := range zero {
			left = joinComments(left, deleteKey(v, k))
		}
		if len(v.Content) > 0 {
			return nil
		}
		// No resources key stays: remove the empty map too. (The YAML
		// encoder can write "{}" after a comment on a line of its own,
		// which is not valid YAML.)
		if k := mapKey(root, "resources"); k != nil {
			k.HeadComment = joinComments(k.HeadComment, left)
		}
		if left = deleteKey(root, "resources"); left != "" {
			root.HeadComment = joinComments(root.HeadComment, left)
		}
		return nil
	})
}

// write changes the file with edit and reloads it, for the Set methods.
func (l *Live) write(edit func(root *yaml.Node) error) error {
	l.wmu.Lock()
	defer l.wmu.Unlock()
	// A file with an error stays as it is. After a write, the next load
	// would fail, and the settings in memory would not match the file.
	if _, err := Load(l.path); err != nil {
		return err
	}
	if err := updateFile(l.path, edit); err != nil {
		return err
	}
	s, err := Load(l.path)
	if err != nil {
		return err
	}
	l.set(s)
	return nil
}

// updateTries is the number of times that updateFile reads the file again
// when another program changes it at the same time.
const updateTries = 5

// updateFile changes the YAML file at path with edit. The root that edit
// gets is the top-level map of the file. updateFile keeps the comments and
// the other keys of the file. It writes the new file only when Load
// accepts its content. The daemon and the CLI can both change the file, so
// updateFile holds the lock of the file from the read to the write. An
// editor of the user has no lock: updateFile calls edit again when the file
// changed since it read it. An error in the old file is a *FileError, and an
// error in the new file is a *ValueError.
func updateFile(path string, edit func(root *yaml.Node) error) error {
	unlock, err := lockSettings(path)
	if err != nil {
		return err
	}
	defer unlock()
	for try := 1; ; try++ {
		data, err := os.ReadFile(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		out, err := editSettings(path, data, edit)
		if err != nil {
			return err
		}
		// Do not write a file that the daemon cannot read: the next start
		// of the daemon would fail.
		if _, err := CheckFile(out); err != nil {
			return &ValueError{fmt.Errorf("the new settings file is not valid: %w", err)}
		}
		if err := replaceFile(path, data, out); !errors.Is(err, ErrFileChanged) || try == updateTries {
			return err
		}
	}
}

// ErrFileChanged is the error of ReplaceFile for a file that another
// program changed.
var ErrFileChanged = errors.New("another program changed the settings file at the same time")

// ReplaceFile writes data to the settings file at path when its content is
// still old. A missing file has no content. It writes a temporary file in
// the same folder first, and then it renames that file. When path is a
// symbolic link, for example to a folder of dotfiles, it replaces the
// target and keeps the link, also when the target does not exist yet.
// ReplaceFile does not check data: use CheckFile.
func ReplaceFile(path string, old, data []byte) error {
	unlock, err := lockSettings(path)
	if err != nil {
		return err
	}
	defer unlock()
	return replaceFile(path, old, data)
}

// replaceFile is ReplaceFile for a caller with the lock of the file.
func replaceFile(path string, old, data []byte) error {
	path, err := linkTarget(path)
	if err != nil {
		return err
	}
	// The mode of the temporary file is 0600: the file can hold the
	// password of a proxy.
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // After the rename, it is not there.
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	cur, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if !bytes.Equal(cur, old) {
		return ErrFileChanged
	}
	return os.Rename(f.Name(), path)
}

// maxLinks is the largest number of links that linkTarget follows.
const maxLinks = 40

// linkTarget returns the path of the file that a write to path changes: the
// target of a symbolic link, or path itself.
func linkTarget(path string) (string, error) {
	for range maxLinks {
		p, err := realpath.Eval(path)
		if err == nil {
			return p, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		fi, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return path, nil
		}
		if err != nil {
			return "", err
		}
		if !realpath.MayLink(fi.Mode()) {
			continue // Another program made the file in this moment.
		}
		target, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(target) {
			dir, err := realpath.Eval(filepath.Dir(path))
			if err != nil {
				return "", err
			}
			target = filepath.Join(dir, target)
		}
		if _, err := os.Stat(filepath.Dir(target)); err != nil {
			return "", fmt.Errorf("%s is a link to %s, and the folder of that file does not exist; make the folder, or remove the link", path, target)
		}
		path = target
	}
	return "", fmt.Errorf("%s has too many links", path)
}

// editSettings returns data, the content of the settings file at path,
// with the changes of edit.
func editSettings(path string, data []byte, edit func(root *yaml.Node) error) ([]byte, error) {
	var doc yaml.Node
	if len(data) > 0 {
		if err := yaml.Unmarshal(data, &doc); err != nil {
			return nil, &FileError{Path: path, Err: err}
		}
	}
	var out []byte
	switch {
	case doc.Kind == 0:
		// No document: the file is empty, or it has only comments, which
		// the YAML parser drops. Keep the text, and add the new keys
		// after it.
		root := &yaml.Node{Kind: yaml.MappingNode}
		if err := edit(root); err != nil {
			return nil, err
		}
		b, err := marshalYAML(root)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(string(data)) != "" {
			out = append(out, data...)
			if !strings.HasSuffix(string(out), "\n") {
				out = append(out, '\n')
			}
		}
		out = append(out, b...)
	default:
		if doc.Kind != yaml.DocumentNode {
			return nil, &FileError{Path: path, Err: errors.New("the top level is not a map")}
		}
		if len(doc.Content) == 0 || isNull(doc.Content[0]) {
			// An empty document ("---" or "~") has no keys yet. Make the
			// map, and keep the comments.
			root := &yaml.Node{Kind: yaml.MappingNode}
			if len(doc.Content) > 0 {
				n := doc.Content[0]
				root.HeadComment, root.LineComment, root.FootComment = n.HeadComment, n.LineComment, n.FootComment
				if n.Value == "" && root.HeadComment == "" {
					// The parser keeps the comments of a document with
					// no value as the foot of the document. They come
					// before the new keys.
					root.HeadComment, doc.FootComment = doc.FootComment, ""
				}
				doc.Content[0] = root
			} else {
				doc.Content = []*yaml.Node{root}
			}
		}
		root := doc.Content[0]
		if root.Kind != yaml.MappingNode {
			return nil, &FileError{Path: path, Err: errors.New("the top level is not a map")}
		}
		if err := edit(root); err != nil {
			return nil, err
		}
		b, err := marshalYAML(&doc)
		if err != nil {
			return nil, err
		}
		out = b
	}
	return out, nil
}

// isNull tells if n is a null scalar: "", "~" or "null".
func isNull(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.Tag == "!!null"
}

// mapValue returns the value node of key in m, and adds the key if needed.
func mapValue(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	k := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}
	v := &yaml.Node{Kind: yaml.MappingNode}
	m.Content = append(m.Content, k, v)
	return v
}

// setScalar sets key in m to a scalar value, and keeps the comments of the
// old value.
func setScalar(m *yaml.Node, key, value, tag string) {
	v := mapValue(m, key)
	*v = yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value, HeadComment: v.HeadComment, LineComment: v.LineComment, FootComment: v.FootComment}
}

// emptyMap returns an empty map with the comments of n.
func emptyMap(n *yaml.Node) yaml.Node {
	return yaml.Node{Kind: yaml.MappingNode, HeadComment: n.HeadComment, LineComment: n.LineComment, FootComment: n.FootComment}
}

// mapKey returns the key node of key in m, or nil.
func mapKey(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i]
		}
	}
	return nil
}

// deleteKey removes key from the map m. The comments of the removed entry
// move to the next key of m, or to the key before it when it was the last
// key. When m has no other key, deleteKey returns the comments.
func deleteKey(m *yaml.Node, key string) string {
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, v := m.Content[i], m.Content[i+1]
		if k.Value != key {
			continue
		}
		c := joinComments(k.HeadComment, k.LineComment, v.HeadComment, v.LineComment, v.FootComment, k.FootComment)
		m.Content = append(m.Content[:i:i], m.Content[i+2:]...)
		switch {
		case c == "":
		case i < len(m.Content):
			m.Content[i].HeadComment = joinComments(c, m.Content[i].HeadComment)
		case i > 0:
			m.Content[i-2].HeadComment = joinComments(m.Content[i-2].HeadComment, c)
		default:
			return c
		}
		return ""
	}
	return ""
}

// joinComments joins comment texts of the YAML parser, one after the
// other.
func joinComments(c ...string) string {
	var out []string
	for _, s := range c {
		if s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, "\n")
}

// marshalYAML writes a YAML node with an indent of two spaces, as in the
// examples of the documentation.
func marshalYAML(n *yaml.Node) ([]byte, error) {
	var b bytes.Buffer
	e := yaml.NewEncoder(&b)
	e.SetIndent(2)
	if err := e.Encode(n); err != nil {
		return nil, err
	}
	if err := e.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
