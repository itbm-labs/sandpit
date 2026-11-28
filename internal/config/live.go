package config

import (
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"
)

// Live holds the current settings and reloads them from the file.
type Live struct {
	path string
	mu   sync.RWMutex
	cur  Settings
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

// Reload reads the file again. On error, the old settings stay.
func (l *Live) Reload() error {
	s, err := Load(l.path)
	if err != nil {
		return err
	}
	l.mu.Lock()
	l.cur = s
	l.mu.Unlock()
	return nil
}

// SetApprovals writes the approval settings to the file and reloads it. It
// keeps the comments and the other keys of the file.
func (l *Live) SetApprovals(enabled bool, timeout time.Duration) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := updateApprovals(l.path, enabled, timeout); err != nil {
		return err
	}
	s, err := Load(l.path)
	if err != nil {
		return err
	}
	l.cur = s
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
			return fmt.Errorf("read %s: %w", path, err)
		}
	}
	if doc.Kind == 0 {
		doc = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode}}}
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return fmt.Errorf("read %s: top level is not a map", path)
	}
	appr := mapValue(root, "approvals")
	if appr.Kind != yaml.MappingNode {
		*appr = yaml.Node{Kind: yaml.MappingNode}
	}
	setScalar(appr, "enabled", fmt.Sprint(enabled), "!!bool")
	setScalar(appr, "timeout", timeout.String(), "!!str")
	out, err := yaml.Marshal(&doc)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, out, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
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
