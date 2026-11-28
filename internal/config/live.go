package config

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"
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
//     default template of an agent.
//   - At the next start of a sandbox. The backend reads microvm.libkrun_path
//     and microvm.kernel_path when it starts a sandbox. The daemon reads
//     file_events.enabled and file_events.max_watches when a sandbox
//     starts. A running sandbox keeps the values of its start.
//   - At the next start of the daemon. The daemon reads its restart keys
//     (decision_hooks and network.upstream_ca_file) only when it starts.
type Live struct {
	path string
	// wmu orders Reload and SetApprovals: each holds it from the read of
	// the file to the update of cur, so that a reload cannot put back the
	// settings of a file that SetApprovals changed since.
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
	l.wmu.Lock()
	defer l.wmu.Unlock()
	// A file with an error stays as it is. After a write, the next load
	// would fail, and the settings in memory would not match the file.
	if _, err := Load(l.path); err != nil {
		return err
	}
	if err := updateApprovals(l.path, enabled, timeout); err != nil {
		return err
	}
	s, err := Load(l.path)
	if err != nil {
		return err
	}
	l.set(s)
	return nil
}

func updateApprovals(path string, enabled bool, timeout time.Duration) error {
	var doc yaml.Node
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if len(data) > 0 {
		if err := yaml.Unmarshal(data, &doc); err != nil {
			return &FileError{Path: path, Err: err}
		}
	}
	appr := &yaml.Node{Kind: yaml.MappingNode}
	setScalar(appr, "enabled", fmt.Sprint(enabled), "!!bool")
	setScalar(appr, "timeout", timeout.String(), "!!str")
	var out []byte
	switch {
	case doc.Kind == 0:
		// No document: the file is empty, or it has only comments, which
		// the YAML parser drops. Keep the text, and add the new keys
		// after it.
		root := &yaml.Node{Kind: yaml.MappingNode}
		*mapValue(root, "approvals") = *appr
		b, err := yaml.Marshal(root)
		if err != nil {
			return err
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
			return &FileError{Path: path, Err: errors.New("the top level is not a map")}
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
			return &FileError{Path: path, Err: errors.New("the top level is not a map")}
		}
		v := mapValue(root, "approvals")
		if v.Kind != yaml.MappingNode {
			*v = yaml.Node{Kind: yaml.MappingNode}
		}
		setScalar(v, "enabled", fmt.Sprint(enabled), "!!bool")
		setScalar(v, "timeout", timeout.String(), "!!str")
		if out, err = yaml.Marshal(&doc); err != nil {
			return err
		}
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, out, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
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

func setScalar(m *yaml.Node, key, value, tag string) {
	v := mapValue(m, key)
	*v = yaml.Node{Kind: yaml.ScalarNode, Tag: tag, Value: value}
}
