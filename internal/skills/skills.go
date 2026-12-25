// Package skills keeps the skills that the user adds to Sandpit.
//
// A skill is a folder with the file SKILL.md: instructions for an agent, and
// files that they use (https://agentskills.io). "sandpit skill add" reads a
// folder or a Git repository on the computer of the user, and sends the files
// to the daemon as a tar stream. The daemon keeps one copy of each skill in
// its store, and each start of a sandbox gives the agent the skills of its
// scope, read-only (package sandbox, agentconfig.go).
//
// A skill is text that an agent follows, and scripts that it can run. The
// store never runs anything. A name, a description and a licence come from
// the author of the skill, so they are untrusted: Check makes them safe, and
// the caller shows them only as text.
package skills

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// The limits of one skill. The copy for a sandbox has limits for all skills
// together (package agentconfig).
const (
	// MaxFiles is the largest number of files.
	MaxFiles = 2000
	// MaxFile is the largest file.
	MaxFile = 16 << 20
	// MaxBytes is the largest size of all files.
	MaxBytes = 64 << 20
	// MaxStream is the largest tar stream of a skill.
	MaxStream = MaxBytes + MaxFiles*2048 + 1<<20

	maxManifest    = 1 << 20
	maxName        = 64
	maxDescription = 1024
	maxLicense     = 200
	maxSource      = 2048
)

// Manifest is the name of the file that each skill has.
const Manifest = "SKILL.md"

// The scopes of a skill.
const (
	// ScopeUser gives the skill to each sandbox.
	ScopeUser = "user"
	// ScopeProject gives the skill to the sandboxes of one workspace folder
	// and of the folders in it.
	ScopeProject = "project"
)

// Errors of the store.
var (
	// ErrInvalid is an error with the skill or with the request.
	ErrInvalid = errors.New("the skill is not valid")
	// ErrExists means that the scope has a skill with this name.
	ErrExists = errors.New("the scope has a skill with this name")
	// ErrNotFound means that the scope has no skill with this name.
	ErrNotFound = errors.New("no such skill")
)

// Skill is one skill of the store.
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// License is the license of SKILL.md, or the name of the license file of
	// the skill. It is empty when the skill names none.
	License string `json:"license,omitempty"`
	// Source is the folder or the Git URL that the skill comes from. A folder
	// is a path on the computer that added the skill.
	Source string `json:"source"`
	// Commit is the full commit of a Git source.
	Commit string `json:"commit,omitempty"`
	// Ref is the branch, the tag or the commit that the user gave, or "" for
	// the default branch.
	Ref string `json:"ref,omitempty"`
	// Path is the folder of the skill in the repository, or "".
	Path string `json:"path,omitempty"`
	// Digest is the digest of the names, the modes and the content of the
	// files.
	Digest string `json:"digest"`
	Scope  string `json:"scope"`
	// Workspace is the folder of ScopeProject.
	Workspace string `json:"workspace,omitempty"`
	// Agents are the agents that get the skill, or none for all agents.
	Agents  []string  `json:"agents,omitempty"`
	Files   int       `json:"files"`
	Bytes   int64     `json:"bytes"`
	Added   time.Time `json:"added"`
	Updated time.Time `json:"updated"`
}

// For tells if a sandbox of the agent with the workspace gets the skill.
func (s Skill) For(agent, workspace string) bool {
	if len(s.Agents) > 0 && !slices.Contains(s.Agents, agent) {
		return false
	}
	return s.Scope == ScopeUser || workspace != "" && within(s.Workspace, workspace)
}

// CheckName checks the name of a skill: the rule of the skill format. The
// name is the name of a folder in the sandbox.
func CheckName(name string) error {
	ok := name != "" && len(name) <= maxName && name[0] != '-' && name[len(name)-1] != '-' && !strings.Contains(name, "--")
	for _, r := range name {
		ok = ok && (r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-')
	}
	if !ok {
		return fmt.Errorf("%w: the name %q must have 1 to %d lower-case letters, digits and single hyphens", ErrInvalid, Text(name, maxName), maxName)
	}
	return nil
}

// CheckSource checks the source fields of a request. A URL has no password.
func (s *Skill) CheckSource() error {
	for _, f := range []struct {
		name, v string
		max     int
	}{{"source", s.Source, maxSource}, {"ref", s.Ref, 256}, {"path", s.Path, 512}, {"workspace", s.Workspace, 4096}} {
		if len(f.v) > f.max || !utf8.ValidString(f.v) || strings.ContainsFunc(f.v, unicode.IsControl) {
			return fmt.Errorf("%w: the %s is too long or has a control character", ErrInvalid, f.name)
		}
	}
	if s.Source == "" {
		return fmt.Errorf("%w: it has no source", ErrInvalid)
	}
	if u, err := url.Parse(s.Source); err == nil && u.User != nil {
		if _, has := u.User.Password(); has {
			return fmt.Errorf("%w: the source must not hold a password", ErrInvalid)
		}
	}
	if s.Commit != "" && !IsCommit(s.Commit) {
		return fmt.Errorf("%w: the commit must be a full commit hash", ErrInvalid)
	}
	switch s.Scope {
	case ScopeUser:
		if s.Workspace != "" {
			return fmt.Errorf("%w: a skill of the scope user has no workspace", ErrInvalid)
		}
	case ScopeProject:
		if s.Workspace == "" {
			return fmt.Errorf("%w: a skill of the scope project needs a workspace", ErrInvalid)
		}
	default:
		return fmt.Errorf("%w: the scope must be user or project", ErrInvalid)
	}
	return nil
}

// IsCommit tells if s is a full commit hash.
func IsCommit(s string) bool {
	return (len(s) == 40 || len(s) == 64) && !strings.ContainsFunc(s, func(r rune) bool { return (r < '0' || r > '9') && (r < 'a' || r > 'f') })
}

// Head is the first part of a SKILL.md: YAML between two lines "---".
type Head struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
	License     string `yaml:"license"`
}

// ParseHead reads the first part of a SKILL.md. The texts have no control
// characters and a limited length. A file with no first part gives an empty
// Head.
func ParseHead(data []byte) (Head, error) {
	var h Head
	text := strings.ReplaceAll(strings.TrimPrefix(string(data), "\ufeff"), "\r\n", "\n")
	rest, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		return h, nil
	}
	head, _, ok := strings.Cut("\n"+rest, "\n---")
	if !ok || len(head) > 64<<10 {
		return h, fmt.Errorf("%w: the first part of %s has no end, or it is too long", ErrInvalid, Manifest)
	}
	// Other keys can have each type. An alias is of no use here, and a small
	// text with aliases can become a very large one.
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(head), &doc); err != nil {
		return h, fmt.Errorf("%w: the first part of %s is not YAML", ErrInvalid, Manifest)
	}
	if len(doc.Content) == 0 {
		return h, nil
	}
	m := doc.Content[0]
	if m.Kind != yaml.MappingNode {
		return h, fmt.Errorf("%w: the first part of %s is not a list of keys", ErrInvalid, Manifest)
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i+1].Kind != yaml.ScalarNode {
			continue
		}
		switch v := m.Content[i+1].Value; m.Content[i].Value {
		case "name":
			h.Name = Text(v, 4*maxName)
		case "description":
			h.Description = Text(v, maxDescription)
		case "license":
			h.License = Text(v, maxLicense)
		}
	}
	return h, nil
}

// Text makes text of a skill safe for one line: no control characters, and at
// most limit runes.
func Text(s string, limit int) string {
	s = strings.Join(strings.FieldsFunc(strings.ToValidUTF8(s, "?"), func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	}), " ")
	if r := []rune(s); len(r) > limit {
		s = string(r[:limit]) + "..."
	}
	return s
}

// licenseFile tells if the file name in the top folder is a license file.
func licenseFile(name string) bool {
	low := strings.ToLower(name)
	return !strings.Contains(name, "/") && (strings.HasPrefix(low, "license") || strings.HasPrefix(low, "licence") || low == "copying")
}

// fileSum makes the digest of a skill. The files come in the order of their
// names.
type fileSum struct{ list []string }

func (f *fileSum) add(name string, exec bool, sum []byte) {
	mode := "-"
	if exec {
		mode = "x"
	}
	f.list = append(f.list, name+"\x00"+mode+"\x00"+hex.EncodeToString(sum))
}

func (f *fileSum) digest() string {
	slices.Sort(f.list)
	h := sha256.New()
	for _, l := range f.list {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(l)))
		h.Write(n[:])
		io.WriteString(h, l)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// readTar reads the tar stream of a skill and calls put for each file. It
// fills the fields of s that come from the files. The stream comes from a
// client, so it checks each name and size.
func readTar(r io.Reader, s *Skill, put func(name string, exec bool, r io.Reader) error) error {
	var manifest, license []byte
	var sum fileSum
	licenseName := ""
	seen := map[string]bool{}
	tr := tar.NewReader(io.LimitReader(r, MaxStream+1))
	s.Files, s.Bytes = 0, 0
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("%w: cannot read the tar stream: %v", ErrInvalid, err)
		}
		name := h.Name
		switch h.Typeflag {
		case tar.TypeDir:
			continue // A folder comes with its files.
		case tar.TypeReg:
		default:
			return fmt.Errorf("%w: %q is not a file or a folder", ErrInvalid, Text(name, 200))
		}
		if err := checkFileName(name); err != nil {
			return err
		}
		// A file system can see two names that differ only in the case as one.
		low := strings.ToLower(name)
		switch {
		case seen[low]:
			return fmt.Errorf("%w: the file %q comes two times", ErrInvalid, name)
		case h.Size < 0 || h.Size > MaxFile:
			return fmt.Errorf("%w: the file %q is larger than %d MiB", ErrInvalid, name, MaxFile>>20)
		case s.Files >= MaxFiles || s.Bytes+h.Size > MaxBytes:
			return fmt.Errorf("%w: it has more than %d files or %d MiB", ErrInvalid, MaxFiles, MaxBytes>>20)
		}
		seen[low] = true
		s.Files++
		s.Bytes += h.Size
		exec := fs.FileMode(h.Mode)&0o111 != 0
		hash := sha256.New()
		var keep *bytes.Buffer
		if name == Manifest || licenseFile(name) && licenseName == "" {
			keep = &bytes.Buffer{}
		}
		src := io.TeeReader(tr, hash)
		if keep != nil {
			src = io.TeeReader(src, &capWriter{keep, maxManifest})
		}
		if err := put(name, exec, src); err != nil {
			return err
		}
		sum.add(name, exec, hash.Sum(nil))
		switch {
		case name == Manifest:
			manifest = keep.Bytes()
			if manifest == nil {
				manifest = []byte{}
			}
		case keep != nil:
			license, licenseName = keep.Bytes(), name
		}
	}
	if manifest == nil {
		return fmt.Errorf("%w: it has no file %s in its top folder", ErrInvalid, Manifest)
	}
	h, err := ParseHead(manifest)
	if err != nil {
		return err
	}
	if s.Name == "" {
		s.Name = h.Name
	}
	s.Description, s.License = h.Description, h.License
	if s.License == "" && licenseName != "" {
		s.License = Text(licenseName, 60)
		if l := firstLine(license); l != "" {
			s.License += ": " + l
		}
	}
	s.Digest = sum.digest()
	return CheckName(s.Name)
}

// checkFileName checks the path of a file of a skill.
func checkFileName(name string) error {
	if err := guestproto.CheckAgentConfigPath(name); err != nil || strings.ContainsAny(name, `\:`) {
		return fmt.Errorf("%w: the file name %q is not allowed", ErrInvalid, Text(name, 200))
	}
	for part := range strings.SplitSeq(name, "/") {
		if strings.TrimRight(part, " .") != part {
			return fmt.Errorf("%w: the file name %q ends with a space or a dot", ErrInvalid, Text(name, 200))
		}
	}
	return nil
}

// firstLine returns the first line with text.
func firstLine(b []byte) string {
	for l := range bytes.Lines(b) {
		if t := Text(string(l), 100); t != "" {
			return t
		}
	}
	return ""
}

// capWriter keeps the first left bytes.
type capWriter struct {
	b    *bytes.Buffer
	left int
}

func (c *capWriter) Write(p []byte) (int, error) {
	n := min(len(p), c.left)
	c.b.Write(p[:n])
	c.left -= n
	return len(p), nil
}

// within tells if the folder p is dir or is in it. The paths are clean host
// paths.
func within(dir, p string) bool {
	d, q := slashes(dir), slashes(p)
	return d == q || strings.HasPrefix(q, strings.TrimSuffix(d, "/")+"/")
}

func slashes(p string) string { return path.Clean(strings.ReplaceAll(p, `\`, "/")) }
