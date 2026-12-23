package mcpdef

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// Store keeps the MCP server definitions in a YAML file. A Store is safe
// for use by more than one goroutine.
//
// The reads (List, Get, Merged, ForSandbox) use a copy in memory. Each
// change reads the file again before it changes it, so that a change that
// the user made to the file by hand is not lost. Reload reads the file
// again without a change. A file that is not valid stops each change until
// the user corrects or removes it.
type Store struct {
	path string
	now  func() time.Time

	mu      sync.RWMutex
	servers []Server // sorted with lessServer
	version uint64
}

// Open reads the definitions in the file at path, usually paths.MCPFile.
// A missing file is an empty store; the Store makes the file at the first
// change. Open refuses a file that is not valid, a file that is larger
// than MaxFileSize, and, except on Windows, a file that other users can
// write.
func Open(path string) (*Store, error) {
	servers, err := readFile(path)
	if err != nil {
		return nil, err
	}
	return &Store{path: path, now: time.Now, servers: servers, version: 1}, nil
}

// Path returns the path of the file.
func (s *Store) Path() string { return s.path }

// Version returns a number that changes each time the definitions change.
func (s *Store) Version() uint64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.version
}

// Count returns the number of definitions in all scopes.
func (s *Store) Count() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.servers)
}

// Reload reads the file again. When the file is not valid, the Store keeps
// the definitions that it has and returns the error.
func (s *Store) Reload() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.refreshLocked()
	return err
}

// List returns the definitions of a scope, or of all scopes when scope is
// "". The global scope comes first, then the sandbox scopes by name, then
// the names in each scope. A scope that is not valid has no definitions.
func (s *Store) List(scope string) []Server {
	if scope != "" {
		var err error
		if scope, err = NormaliseScope(scope); err != nil {
			return nil
		}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Server
	for _, srv := range s.servers {
		if scope == "" || srv.Scope == scope {
			out = append(out, srv.Clone())
		}
	}
	return out
}

// Get returns one definition. The error wraps ErrNotFound when the
// definition does not exist, and ErrInvalid when the scope or the name is
// not valid.
func (s *Store) Get(scope, name string) (Server, error) {
	scope, err := checkKey(scope, name)
	if err != nil {
		return Server{}, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if i := find(s.servers, scope, name); i >= 0 {
		return s.servers[i].Clone(), nil
	}
	return Server{}, notFound(scope, name)
}

// Merged returns the definitions that a sandbox can use, in all states: the
// global definitions and the definitions of the sandbox scope. A sandbox
// definition replaces a global definition that has the same name. The list
// is sorted by name. An empty sandbox gives the global definitions.
func (s *Store) Merged(sandbox string) []Server {
	scope := ""
	if sandbox != "" {
		if sc, err := NormaliseScope(sandbox); err == nil && sc != ScopeGlobal {
			scope = sc
		}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	byName := map[string]int{}
	var out []Server
	for _, srv := range s.servers {
		if srv.Scope != ScopeGlobal && srv.Scope != scope {
			continue
		}
		if i, ok := byName[srv.Name]; ok {
			// s.servers has the global scope first, so a later one with
			// the same name is from the sandbox scope.
			out[i] = srv.Clone()
			continue
		}
		byName[srv.Name] = len(out)
		out = append(out, srv.Clone())
	}
	slices.SortFunc(out, func(a, b Server) int { return strings.Compare(a.Name, b.Name) })
	return out
}

// ForSandbox returns the definitions that the gateway serves to an agent in
// a sandbox: the definitions of Merged that are approved and enabled, and
// whose Agents is empty or has agent. An empty agent skips the agent
// check.
func (s *Store) ForSandbox(sandbox, agent string) []Server {
	var out []Server
	for _, srv := range s.Merged(sandbox) {
		if !srv.Approved || !srv.Enabled {
			continue
		}
		if agent != "" && len(srv.Agents) > 0 && !slices.Contains(srv.Agents, agent) {
			continue
		}
		out = append(out, srv)
	}
	return out
}

// Put adds a definition, or replaces the definition with the same scope and
// name. It checks the definition with Validate and changes it to its
// normal form. Put sets Approved with the rules of the package
// documentation, and sets CreatedAt when it adds the definition. It does
// not read these two fields of srv. Put returns the definition as the
// Store keeps it. A definition that is the same as the one in the Store
// does not change the file.
func (s *Store) Put(srv Server) (Server, error) {
	srv = normalise(srv)
	if err := Validate(srv); err != nil {
		return Server{}, err
	}
	var out Server
	err := s.update(func(list []Server) ([]Server, bool, error) {
		next := srv
		i := find(list, srv.Scope, srv.Name)
		var old *Server
		if i >= 0 {
			old = &list[i]
		}
		next.Approved = approvedAfterPut(old, next)
		if old != nil && !old.CreatedAt.IsZero() {
			next.CreatedAt = old.CreatedAt
		} else {
			next.CreatedAt = s.now().UTC().Truncate(time.Second)
		}
		if old != nil && sameServer(*old, next) {
			out = old.Clone()
			return list, false, nil
		}
		if old == nil {
			if countScope(list, next.Scope) >= MaxServersPerScope {
				return nil, false, fmt.Errorf("%w: the scope %s has %d MCP servers; remove one first", ErrLimit, next.Scope, MaxServersPerScope)
			}
			list = append(list, next)
		} else {
			list[i] = next
		}
		out = next.Clone()
		return list, true, nil
	})
	if err != nil {
		return Server{}, err
	}
	return out, nil
}

// Approve approves a definition. The error wraps ErrNotFound when the
// definition does not exist.
func (s *Store) Approve(scope, name string) (Server, error) {
	scope, err := checkKey(scope, name)
	if err != nil {
		return Server{}, err
	}
	var out Server
	err = s.update(func(list []Server) ([]Server, bool, error) {
		i := find(list, scope, name)
		if i < 0 {
			return nil, false, notFound(scope, name)
		}
		if list[i].Approved {
			out = list[i].Clone()
			return list, false, nil
		}
		list[i].Approved = true
		out = list[i].Clone()
		return list, true, nil
	})
	if err != nil {
		return Server{}, err
	}
	return out, nil
}

// Remove removes a definition and returns it. The error wraps ErrNotFound
// when the definition does not exist.
func (s *Store) Remove(scope, name string) (Server, error) {
	scope, err := checkKey(scope, name)
	if err != nil {
		return Server{}, err
	}
	var out Server
	err = s.update(func(list []Server) ([]Server, bool, error) {
		i := find(list, scope, name)
		if i < 0 {
			return nil, false, notFound(scope, name)
		}
		out = list[i]
		return slices.Delete(list, i, i+1), true, nil
	})
	if err != nil {
		return Server{}, err
	}
	return out, nil
}

// RemoveScope removes all definitions of the scope of a sandbox, for
// example when the sandbox is removed. It returns the definitions that it
// removed. The global scope is not allowed.
func (s *Store) RemoveScope(sandbox string) ([]Server, error) {
	scope, err := NormaliseScope(sandbox)
	if err != nil {
		return nil, err
	}
	if scope == ScopeGlobal {
		return nil, fieldErr("scope", "give the name of a sandbox, not global")
	}
	return s.removeIf(func(srv Server) bool { return srv.Scope == scope })
}

// RemoveSource removes the definitions of a scope that come from src, for
// example the SourceEnv definitions of a sandbox at sandpit env down. It
// returns the definitions that it removed.
func (s *Store) RemoveSource(scope string, src Source) ([]Server, error) {
	scope, err := NormaliseScope(scope)
	if err != nil {
		return nil, err
	}
	return s.removeIf(func(srv Server) bool { return srv.Scope == scope && srv.Source == src })
}

func (s *Store) removeIf(match func(Server) bool) ([]Server, error) {
	var removed []Server
	err := s.update(func(list []Server) ([]Server, bool, error) {
		next := list[:0]
		for _, srv := range list {
			if match(srv) {
				removed = append(removed, srv)
			} else {
				next = append(next, srv)
			}
		}
		return next, len(removed) > 0, nil
	})
	if err != nil {
		return nil, err
	}
	return removed, nil
}

// update reads the file again, calls fn with a copy of the definitions,
// and writes the list that fn returns when fn reports a change. The copy
// in memory changes only when the write works.
func (s *Store) update(fn func(list []Server) ([]Server, bool, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, err := s.refreshLocked()
	if err != nil {
		return err
	}
	list := make([]Server, len(cur))
	for i, srv := range cur {
		list[i] = srv.Clone()
	}
	next, changed, err := fn(list)
	if err != nil || !changed {
		return err
	}
	slices.SortFunc(next, lessServer)
	data, err := formatFile(next)
	if err != nil {
		return err
	}
	if len(data) > MaxFileSize {
		return fmt.Errorf("%w: the MCP server file would be larger than %d bytes; remove some servers first", ErrLimit, MaxFileSize)
	}
	if err := writeFileAtomic(s.path, data, 0o600); err != nil {
		return fmt.Errorf("write the MCP server file: %w", err)
	}
	s.servers = next
	s.version++
	return nil
}

// refreshLocked reads the file and replaces the copy in memory when the
// file has other definitions. It returns the definitions.
func (s *Store) refreshLocked() ([]Server, error) {
	list, err := readFile(s.path)
	if err != nil {
		return nil, err
	}
	if !slices.EqualFunc(list, s.servers, sameServer) {
		s.servers = list
		s.version++
	}
	return s.servers, nil
}

func checkKey(scope, name string) (string, error) {
	scope, err := NormaliseScope(scope)
	if err != nil {
		return "", err
	}
	if msg := checkName(name); msg != "" {
		return "", &FieldError{Field: "name", Msg: msg}
	}
	return scope, nil
}

func notFound(scope, name string) error {
	return fmt.Errorf("%w: %s/%s", ErrNotFound, scope, name)
}

func find(list []Server, scope, name string) int {
	for i, srv := range list {
		if srv.Scope == scope && srv.Name == name {
			return i
		}
	}
	return -1
}

func countScope(list []Server, scope string) int {
	n := 0
	for _, srv := range list {
		if srv.Scope == scope {
			n++
		}
	}
	return n
}

// readFile reads and parses the file at path. A missing file has no
// definitions.
func readFile(path string) ([]Server, error) {
	// Check the type before the open: the open of a named pipe waits until
	// a program writes to it.
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("the MCP server file %s is not a regular file", path)
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err = f.Stat(); err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("the MCP server file %s is not a regular file", path)
	}
	// Other users must not be able to add or approve a server.
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("other users can write the MCP server file %s: set its mode to 0600", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxFileSize {
		return nil, fmt.Errorf("the MCP server file %s is larger than %d bytes", path, MaxFileSize)
	}
	servers, err := ParseFile(data)
	if err != nil {
		return nil, fmt.Errorf("the MCP server file %s is not valid: %w; correct the file or remove it", path, err)
	}
	return servers, nil
}

// fileDoc is the format of the file.
type fileDoc struct {
	Version int          `yaml:"version"`
	Servers []fileServer `yaml:"servers"`
}

// fileServer is a definition in the file. The keys are the field names of
// McpServer in the API.
type fileServer struct {
	Name           string            `yaml:"name"`
	Scope          string            `yaml:"scope"`
	Source         string            `yaml:"source,omitempty"`
	Approved       bool              `yaml:"approved"`
	CreatedAt      time.Time         `yaml:"created_at,omitempty"`
	Transport      string            `yaml:"transport"`
	URL            string            `yaml:"url,omitempty"`
	Headers        map[string]string `yaml:"headers,omitempty"`
	Auth           *fileAuth         `yaml:"auth,omitempty"`
	Command        []string          `yaml:"command,omitempty"`
	Image          string            `yaml:"image,omitempty"`
	Env            map[string]string `yaml:"env,omitempty"`
	Secrets        map[string]string `yaml:"secrets,omitempty"`
	NetworkAllow   []string          `yaml:"network_allow,omitempty"`
	Resources      *fileResources    `yaml:"resources,omitempty"`
	ToolsAllow     []string          `yaml:"tools_allow,omitempty"`
	ToolsDeny      []string          `yaml:"tools_deny,omitempty"`
	ToolPrefix     string            `yaml:"tool_prefix,omitempty"`
	TimeoutSeconds int64             `yaml:"timeout_seconds,omitempty"`
	Agents         []string          `yaml:"agents,omitempty"`
	Enabled        *bool             `yaml:"enabled,omitempty"`
	Forward        []string          `yaml:"forward,omitempty"`
}

type fileAuth struct {
	Secret   string   `yaml:"secret,omitempty"`
	Kind     string   `yaml:"kind,omitempty"`
	Header   string   `yaml:"header,omitempty"`
	OAuth    bool     `yaml:"oauth,omitempty"`
	ClientID string   `yaml:"client_id,omitempty"`
	Scopes   []string `yaml:"scopes,omitempty"`
}

type fileResources struct {
	CPUs        int   `yaml:"cpus,omitempty"`
	MemoryBytes int64 `yaml:"memory_bytes,omitempty"`
	DiskBytes   int64 `yaml:"disk_bytes,omitempty"`
}

// Keys of each mapping of the file.
var (
	docKeys      = []string{"version", "servers"}
	serverKeys   = []string{"name", "scope", "source", "approved", "created_at", "transport", "url", "headers", "auth", "command", "image", "env", "secrets", "network_allow", "resources", "tools_allow", "tools_deny", "tool_prefix", "timeout_seconds", "agents", "enabled", "forward"}
	authKeys     = []string{"secret", "kind", "header", "oauth", "client_id", "scopes"}
	resourceKeys = []string{"cpus", "memory_bytes", "disk_bytes"}
)

// fileHeader starts the file.
const fileHeader = "# The MCP server definitions of Sandpit. Change them with sandpit mcp.\n" +
	"# The daemon writes this file. It holds no secret values.\n"

// ParseFile decodes and checks the content of an MCP server file. It
// returns the definitions in their normal form, sorted with the global
// scope first. A definition with no source is SourceUser, a definition
// with no scope is ScopeGlobal, and a definition with no enabled key is
// enabled. The error wraps ErrInvalid. It never holds the value of a
// header, an environment variable or a command argument.
func ParseFile(data []byte) ([]Server, error) {
	if len(data) > MaxFileSize {
		return nil, invalidFile("the file is larger than %d bytes", MaxFileSize)
	}
	if !utf8.Valid(data) {
		return nil, invalidFile("the file is not UTF-8 text")
	}
	root, err := decodeOneDocument(data)
	if err != nil {
		return nil, err
	}
	if root == nil {
		return nil, nil
	}
	if err := checkNode(root, 0); err != nil {
		return nil, err
	}
	if err := checkSchema(root); err != nil {
		return nil, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var doc fileDoc
	if err := dec.Decode(&doc); err != nil {
		return nil, syntaxError(err)
	}
	if doc.Version != 0 && doc.Version != FileVersion {
		return nil, invalidFile("version %d is not supported; use version %d", doc.Version, FileVersion)
	}
	servers := make([]Server, 0, len(doc.Servers))
	seen := map[string]int{}
	perScope := map[string]int{}
	for i, f := range doc.Servers {
		where := fmt.Sprintf("server %d", i+1)
		if checkName(f.Name) == "" {
			where += " (" + f.Name + ")"
		}
		srv, err := f.server()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", where, err)
		}
		srv = normalise(srv)
		if err := Validate(srv); err != nil {
			return nil, fmt.Errorf("%s: %w", where, err)
		}
		if j, dup := seen[srv.Key()]; dup {
			return nil, invalidFile("%s has the same scope and name as server %d", where, j+1)
		}
		seen[srv.Key()] = i
		if perScope[srv.Scope]++; perScope[srv.Scope] > MaxServersPerScope {
			return nil, invalidFile("the scope %s has more than %d servers", srv.Scope, MaxServersPerScope)
		}
		servers = append(servers, srv)
	}
	slices.SortFunc(servers, lessServer)
	if len(servers) == 0 {
		return nil, nil
	}
	return servers, nil
}

func invalidFile(format string, args ...any) error {
	return &FieldError{Msg: fmt.Sprintf(format, args...)}
}

// server converts a definition of the file.
func (f fileServer) server() (Server, error) {
	if f.TimeoutSeconds < 0 || f.TimeoutSeconds > int64(MaxTimeout/time.Second) {
		return Server{}, fieldErr("timeout_seconds", "use a whole number of seconds from 0 to %d", int(MaxTimeout/time.Second))
	}
	s := Server{
		Name:         f.Name,
		Scope:        f.Scope,
		Source:       Source(f.Source),
		Approved:     f.Approved,
		CreatedAt:    f.CreatedAt,
		Transport:    Transport(f.Transport),
		URL:          f.URL,
		Headers:      f.Headers,
		Command:      f.Command,
		Image:        f.Image,
		Env:          f.Env,
		Secrets:      f.Secrets,
		NetworkAllow: f.NetworkAllow,
		Tools:        ToolFilter{Allow: f.ToolsAllow, Deny: f.ToolsDeny},
		ToolPrefix:   f.ToolPrefix,
		Timeout:      time.Duration(f.TimeoutSeconds) * time.Second,
		Agents:       f.Agents,
		Enabled:      f.Enabled == nil || *f.Enabled,
		Forward:      f.Forward,
	}
	if s.Source == "" {
		s.Source = SourceUser
	}
	if f.Auth != nil {
		s.Auth = Auth{Secret: f.Auth.Secret, Kind: AuthKind(f.Auth.Kind), Header: f.Auth.Header,
			OAuth: f.Auth.OAuth, ClientID: f.Auth.ClientID, Scopes: f.Auth.Scopes}
	}
	if f.Resources != nil {
		s.Resources = Resources{CPUs: f.Resources.CPUs, MemoryBytes: f.Resources.MemoryBytes, DiskBytes: f.Resources.DiskBytes}
	}
	return s, nil
}

// toFile converts a definition for the file.
func toFile(s Server) fileServer {
	f := fileServer{
		Name:           s.Name,
		Scope:          s.Scope,
		Source:         string(s.Source),
		Approved:       s.Approved,
		CreatedAt:      s.CreatedAt,
		Transport:      string(s.Transport),
		URL:            s.URL,
		Headers:        s.Headers,
		Command:        s.Command,
		Image:          s.Image,
		Env:            s.Env,
		Secrets:        s.Secrets,
		NetworkAllow:   s.NetworkAllow,
		ToolsAllow:     s.Tools.Allow,
		ToolsDeny:      s.Tools.Deny,
		ToolPrefix:     s.ToolPrefix,
		TimeoutSeconds: int64(s.Timeout / time.Second),
		Agents:         s.Agents,
		Forward:        s.Forward,
	}
	if !s.Enabled {
		f.Enabled = new(bool)
	}
	if !s.Auth.IsZero() {
		f.Auth = &fileAuth{Secret: s.Auth.Secret, Kind: string(s.Auth.Kind), Header: s.Auth.Header,
			OAuth: s.Auth.OAuth, ClientID: s.Auth.ClientID, Scopes: s.Auth.Scopes}
	}
	if s.Resources != (Resources{}) {
		f.Resources = &fileResources{CPUs: s.Resources.CPUs, MemoryBytes: s.Resources.MemoryBytes, DiskBytes: s.Resources.DiskBytes}
	}
	return f
}

// formatFile encodes definitions for the file.
func formatFile(servers []Server) ([]byte, error) {
	doc := fileDoc{Version: FileVersion, Servers: make([]fileServer, len(servers))}
	for i, s := range servers {
		doc.Servers[i] = toFile(s)
	}
	var buf bytes.Buffer
	buf.WriteString(fileHeader)
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, fmt.Errorf("encode the MCP server file: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("encode the MCP server file: %w", err)
	}
	return buf.Bytes(), nil
}

// decodeOneDocument decodes data into one YAML node. It returns nil for an
// empty document.
func decodeOneDocument(data []byte) (*yaml.Node, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		return nil, syntaxError(err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, syntaxError(err)
		}
		return nil, invalidFile("the file must hold only one YAML document")
	}
	root := &doc
	if root.Kind == yaml.DocumentNode {
		if len(root.Content) == 0 {
			return nil, nil
		}
		root = root.Content[0]
	}
	if isNull(root) {
		return nil, nil
	}
	return root, nil
}

// maxDepth is the deepest nesting of YAML nodes that the file can have.
// The format needs 5 levels.
const maxDepth = 16

// allowedTags are the YAML tags that the file can have.
var allowedTags = map[string]bool{
	"!!str": true, "!!int": true, "!!float": true, "!!bool": true, "!!null": true,
	"!!timestamp": true, "!!map": true, "!!seq": true,
}

// checkNode refuses YAML aliases, tags that the format does not use, keys
// that are not text, keys that are given twice and deep nesting, before
// the decode.
func checkNode(n *yaml.Node, depth int) error {
	if depth > maxDepth {
		return nodeErr(n, "the YAML nesting is too deep")
	}
	if n.Kind == yaml.AliasNode {
		return nodeErr(n, "YAML aliases are not supported; write the value in full")
	}
	if n.Kind != yaml.DocumentNode && !allowedTags[n.ShortTag()] {
		return nodeErr(n, "the YAML tag %s is not supported", quote(n.Tag, 64))
	}
	// The parser puts the value into the error when a value does not
	// match its tag, so allow only the tag that every value matches.
	if n.Kind == yaml.ScalarNode && n.Style&yaml.TaggedStyle != 0 && n.ShortTag() != "!!str" {
		return nodeErr(n, "the YAML tag %s is not supported on a value; remove it", quote(n.Tag, 64))
	}
	if n.Kind == yaml.MappingNode {
		seen := map[string]bool{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode || isNull(k) {
				return nodeErr(k, "a key must be text")
			}
			if seen[k.Value] {
				return nodeErr(k, "the key %s is given more than once", quote(k.Value, 64))
			}
			seen[k.Value] = true
		}
	}
	for _, c := range n.Content {
		if err := checkNode(c, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// checkSchema refuses unknown keys, with a clear message, before the
// strict decode.
func checkSchema(root *yaml.Node) error {
	if root.Kind != yaml.MappingNode {
		return nodeErr(root, "the file must be a mapping with the keys version and servers")
	}
	values, err := checkKeys(root, docKeys, "")
	if err != nil {
		return err
	}
	if err := checkInt(values["version"], "version"); err != nil {
		return err
	}
	list := values["servers"]
	if list == nil || isNull(list) {
		return nil
	}
	if list.Kind != yaml.SequenceNode {
		return nodeErr(list, "servers must be a list")
	}
	for i, item := range list.Content {
		where := fmt.Sprintf("server %d", i+1)
		if item.Kind != yaml.MappingNode {
			return nodeErr(item, "%s must be a mapping, for example {name: fetch, transport: stdio, command: [uvx, mcp-server-fetch]}", where)
		}
		values, err := checkKeys(item, serverKeys, where)
		if err != nil {
			return err
		}
		if err := checkInt(values["timeout_seconds"], where+": timeout_seconds"); err != nil {
			return err
		}
		// The decoder gives a value that is not a YAML timestamp to
		// time.Time.UnmarshalText. Its error holds the value, so do the
		// same check here first.
		if c := values["created_at"]; c != nil && c.Kind == yaml.ScalarNode && !isNull(c) && c.ShortTag() != "!!timestamp" {
			var t time.Time
			if err := t.UnmarshalText([]byte(c.Value)); err != nil {
				return nodeErr(c, "%s: created_at: use a time, for example 2026-01-02T15:04:05Z", where)
			}
		}
		if a := values["auth"]; a != nil && a.Kind == yaml.MappingNode {
			if _, err := checkKeys(a, authKeys, where+": auth"); err != nil {
				return err
			}
		}
		if r := values["resources"]; r != nil && r.Kind == yaml.MappingNode {
			rv, err := checkKeys(r, resourceKeys, where+": resources")
			if err != nil {
				return err
			}
			for _, k := range resourceKeys {
				if err := checkInt(rv[k], where+": resources: "+k); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// checkInt refuses a scalar value of a whole-number key that is not a YAML
// integer. The decoder cuts a number with a fraction, for example 1.5, to
// a whole number, so a strict file must refuse it here. A null value and a
// value that is not a scalar go to the decoder.
func checkInt(n *yaml.Node, where string) error {
	if n == nil || n.Kind != yaml.ScalarNode || isNull(n) || n.ShortTag() == "!!int" {
		return nil
	}
	return nodeErr(n, "%s: the value must be a whole number", where)
}

// checkKeys refuses a key of the mapping n that is not in known. It returns
// the values by key.
func checkKeys(n *yaml.Node, known []string, where string) (map[string]*yaml.Node, error) {
	values := map[string]*yaml.Node{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := n.Content[i]
		if !slices.Contains(known, k.Value) {
			msg := fmt.Sprintf("unknown key %s; the keys are %s", quote(k.Value, 64), strings.Join(known, ", "))
			if where != "" {
				msg = where + ": " + msg
			}
			return nil, nodeErr(k, "%s", msg)
		}
		values[k.Value] = n.Content[i+1]
	}
	return values, nil
}

func isNull(n *yaml.Node) bool {
	return n == nil || n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null"
}

func nodeErr(n *yaml.Node, format string, args ...any) error {
	msg := fmt.Sprintf(format, args...)
	if n != nil && n.Line > 0 {
		msg = "line " + strconv.Itoa(n.Line) + ": " + msg
	}
	return &FieldError{Msg: msg}
}

// yamlTypeWords gives a description of each Go type of the file structs,
// for a decode error.
var yamlTypeWords = map[string]string{
	"int":                  "a whole number",
	"int64":                "a whole number",
	"bool":                 "true or false",
	"*bool":                "true or false",
	"string":               "text",
	"time.Time":            "a time, for example 2026-01-02T15:04:05Z",
	"map[string]string":    "a mapping of text values",
	"[]string":             "a list of text values",
	"[]mcpdef.fileServer":  "a list of servers",
	"mcpdef.fileDoc":       "a mapping",
	"mcpdef.fileServer":    "a mapping",
	"mcpdef.fileAuth":      "a mapping",
	"mcpdef.fileResources": "a mapping",
}

// typeErrorRE matches one message of a yaml.TypeError. Group 1 is the line
// and group 2 is the Go type. The parser puts up to 10 characters of the
// value between them. The value can be part of a header value, so the
// message that syntaxError makes leaves it out.
var typeErrorRE = regexp.MustCompile(`(?s)^line (\d+): cannot unmarshal .* into (\S+)$`)

// syntaxError converts an error of the YAML parser. It never holds a part
// of a value from the file.
func syntaxError(err error) error {
	var te *yaml.TypeError
	if errors.As(err, &te) {
		msgs := make([]string, 0, len(te.Errors))
		for _, e := range te.Errors {
			msgs = append(msgs, typeErrorText(e))
		}
		return &FieldError{Msg: cleanText(strings.Join(msgs, "; "), 256)}
	}
	// Most other errors of the parser are fixed texts with a line number.
	// An error from the decode of a value, for example of a time, can hold
	// the value. A message with a quote can also hold a part of the file.
	// Give no part of these.
	msg, ok := strings.CutPrefix(err.Error(), "yaml: ")
	if !ok || strings.ContainsAny(msg, "`'\"") || strings.Contains(msg, "mcpdef.") {
		msg = linePrefix(msg) + "the YAML is not valid"
	}
	return &FieldError{Msg: cleanText(msg, 256)}
}

// linePrefix returns the "line N: " start of a parser message, or "".
func linePrefix(msg string) string {
	rest, ok := strings.CutPrefix(msg, "line ")
	if !ok {
		return ""
	}
	n, _, ok := strings.Cut(rest, ":")
	if !ok || n == "" || strings.Trim(n, "0123456789") != "" {
		return ""
	}
	return "line " + n + ": "
}

// typeErrorText converts one message of a yaml.TypeError.
func typeErrorText(e string) string {
	m := typeErrorRE.FindStringSubmatch(e)
	if m == nil {
		// checkNode and checkSchema find the other kinds of type error
		// first. Give no part of a text that is not known.
		return linePrefix(e) + "the value is not valid here"
	}
	want, ok := yamlTypeWords[m[2]]
	if !ok {
		return "line " + m[1] + ": the value has the wrong type"
	}
	return "line " + m[1] + ": the value must be " + want
}

// writeFileAtomic writes data to path through a temporary file in the same
// folder and a rename. It makes the folder with mode 0700 if necessary. The
// file gets the mode perm whatever the umask is.
func writeFileAtomic(path string, data []byte, perm os.FileMode) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("make folder %s: %w", dir, err)
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	// Set the final mode before the data goes in, so that a wider mode
	// never shows the data.
	if err := f.Chmod(perm); err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
