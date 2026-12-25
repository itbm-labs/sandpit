package kits

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/docker/sandbox-kit-spec/v3/spec"
)

// Kit build.
//
// sandpit kit build makes a kit image from a kit folder on the computer of
// the CLI. A builder sandbox runs BuildKit with the kit frontend of the Kit
// Specification (Frontend). The frontend reads the descriptor, builds the
// content recipe, checks the result and adds the descriptor annotation.
// This file has the parts of the build that do not need a daemon: the
// pinned frontend, the search for the descriptor in a folder, a first
// read of the descriptor, the digest of the folder and the default
// reference of a build.
//
// The folder is input from the user, but a folder can come from another
// person, so each read has a limit. The frontend reads the descriptor
// again during the build, and its result is the one that counts.

// Frontend is the BuildKit frontend that builds kits: the image of the
// kit frontend of the Kit Specification version SpecVersion, pinned by
// digest. A build sets it with the build argument BUILDKIT_SYNTAX, so the
// "# syntax=" line of a descriptor does not choose the frontend.
const Frontend = "docker/sandbox-kit:3.0.0-m.14@sha256:fcd2684c83ae7b17dd4b757d8ff1ab207908453cd457e013c21cc574fd6e20cd"

// BuildRepository is the start of the reference of a kit that a build
// makes without a name. The top-level domain .invalid never resolves, so a
// pull cannot replace such a kit.
const BuildRepository = "sandpit.invalid/kit"

// Limits of a kit folder.
const (
	// MaxFolderFiles is the largest number of entries (files, folders and
	// links) in a kit folder.
	MaxFolderFiles = 20_000
	// MaxFolderBytes is the largest total size of the files in a kit
	// folder.
	MaxFolderBytes int64 = 4 << 30
	// MaxRecipeBytes is the largest Dockerfile with a "# kit:" comment
	// block that OpenFolder reads.
	MaxRecipeBytes = 4 << 20
	// maxFolderDepth is the deepest folder level in a kit folder.
	maxFolderDepth = 64
	// maxCandidates is the largest number of files that OpenFolder reads
	// when it looks for the descriptor in a folder.
	maxCandidates = 64
)

// ErrNoDescriptor tells that a folder has no kit descriptor.
var ErrNoDescriptor = errors.New("no kit descriptor")

// commentStart is the line that starts the descriptor block of a comment
// descriptor (Kit Specification §3.3).
const commentStart = "# kit:"

// buildKeyVersion changes when the input of BuildKey changes.
const buildKeyVersion = "sandpit-kit-build-1"

var (
	// refComponent is the grammar of a path component of a registry
	// reference.
	refComponent = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|[-]+)[a-z0-9]+)*$`)
	// refInvalid matches the characters that a path component cannot
	// have.
	refInvalid = regexp.MustCompile(`[^a-z0-9._-]+`)
	// separators matches a run of separator characters.
	separators = regexp.MustCompile(`[._-]+`)
)

// Folder is a kit folder: the build context and the descriptor in it.
type Folder struct {
	// Dir is the build context: the kit folder, absolute and clean.
	Dir string
	// File is the descriptor file, relative to Dir, with "/" separators.
	File string
	// Stem is the name of the descriptor file without its extension, for
	// example "hello". For a file with the name Dockerfile, it is the name
	// of the folder.
	Stem string
	// Comment tells that File is a Dockerfile with a "# kit:" comment
	// block (Kit Specification §3.3).
	Comment bool
	// Descriptor is the authored descriptor. It is the input of the
	// frontend, so it can have the kind "set" and expressions such as
	// "${{ kit.args.version }}".
	Descriptor *spec.Descriptor
}

// Kind returns the kind of the authored descriptor: spec.KindWorkload,
// spec.KindMixin or spec.KindSet.
func (s *Folder) Kind() string { return s.Descriptor.Kind }

// BuildArgs returns the names of the arguments that the frontend reads at
// build (the arguments with buildArg), sorted.
func (s *Folder) BuildArgs() []string {
	var out []string
	for name, a := range s.Descriptor.Args {
		if a.BuildArg != "" {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// BuildSecrets returns the names of the arguments that the frontend reads
// as BuildKit secrets (the arguments with buildSecret), sorted.
func (s *Folder) BuildSecrets() []string {
	var out []string
	for name, a := range s.Descriptor.Args {
		if a.BuildSecret != "" {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// IsBuildArg tells if the descriptor declares the argument name with
// buildArg.
func (s *Folder) IsBuildArg(name string) bool {
	a, ok := s.Descriptor.Args[name]
	return ok && a.BuildArg != ""
}

// Pinned tells if the build result depends only on the folder and the
// arguments. It is false for a set that names a kit without a digest, or
// with an expression in its reference, because the kit behind a tag can
// change. A build cache must not keep the result of such a build.
func (s *Folder) Pinned() bool {
	for _, k := range s.Descriptor.Kits {
		if k.Digest == "" || strings.Contains(k.Ref, "${{") || strings.Contains(k.Digest, "${{") {
			return false
		}
	}
	return true
}

// OpenFolder finds and reads the kit descriptor of p. p is a kit folder or
// a descriptor file, and must be absolute.
//
// In a folder, OpenFolder looks for the descriptor in this order:
// NAME.yaml and NAME.yml, where NAME is the name of the folder; NAME.dockerfile
// with a "# kit:" comment block; the only *.yaml or *.yml file with a kit
// descriptor; the only *.dockerfile or Dockerfile with a "# kit:" comment
// block. The folder is the build context. A file p is the descriptor, and
// its folder is the build context.
//
// OpenFolder decodes the descriptor strictly (spec.Decode). The errors
// name the files, never their content.
func OpenFolder(p string) (*Folder, error) {
	if !filepath.IsAbs(p) {
		return nil, fmt.Errorf("the kit folder %s is not an absolute path", p)
	}
	p = filepath.Clean(p)
	fi, err := os.Stat(p)
	if err != nil {
		return nil, fmt.Errorf("cannot read the kit folder %s: %w", p, pathErr(err))
	}
	if fi.Mode().IsRegular() {
		s := &Folder{Dir: filepath.Dir(p), File: filepath.Base(p)}
		if err := s.read(); err != nil {
			return nil, err
		}
		return s, nil
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("%s is not a kit folder or a descriptor file", p)
	}
	return findFolder(p)
}

// findFolder finds the descriptor in the folder dir.
func findFolder(dir string) (*Folder, error) {
	name := filepath.Base(dir)
	for _, f := range []string{name + ".yaml", name + ".yml"} {
		if isRegular(filepath.Join(dir, f)) {
			s := &Folder{Dir: dir, File: f}
			return s, s.read()
		}
	}
	if f := name + ".dockerfile"; isRegular(filepath.Join(dir, f)) {
		s := &Folder{Dir: dir, File: f}
		if err := s.read(); err == nil || !errors.Is(err, ErrNoDescriptor) {
			return s, err
		}
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("cannot read the kit folder %s: %w", dir, pathErr(err))
	}
	var yamls, recipes []string
	for _, e := range ents {
		n := e.Name()
		if !e.Type().IsRegular() {
			continue
		}
		switch ext := strings.ToLower(path.Ext(n)); {
		case ext == ".yaml" || ext == ".yml":
			yamls = append(yamls, n)
		case ext == ".dockerfile" || n == "Dockerfile":
			recipes = append(recipes, n)
		}
	}
	for _, group := range [][]string{yamls, recipes} {
		var found []*Folder
		for i, f := range group {
			if i == maxCandidates {
				return nil, fmt.Errorf("the kit folder %s has more than %d candidate files; give the descriptor file", dir, maxCandidates)
			}
			s := &Folder{Dir: dir, File: f}
			if err := s.read(); err != nil {
				continue
			}
			found = append(found, s)
		}
		switch len(found) {
		case 0:
			continue
		case 1:
			return found[0], nil
		}
		names := make([]string, len(found))
		for i, s := range found {
			names[i] = s.File
		}
		return nil, fmt.Errorf("the kit folder %s has %d kit descriptors (%s); give the descriptor file", dir, len(found), strings.Join(names, ", "))
	}
	return nil, fmt.Errorf("%w in the kit folder %s; add %s.yaml, or give the descriptor file", ErrNoDescriptor, dir, name)
}

// read reads and decodes s.File, and sets Stem, Comment and Descriptor.
func (s *Folder) read() error {
	file := filepath.Join(s.Dir, s.File)
	ext := path.Ext(s.File)
	lower := strings.ToLower(ext)
	s.Stem = strings.TrimSuffix(s.File, ext)
	recipe := lower == ".dockerfile" || s.File == "Dockerfile"
	if s.File == "Dockerfile" {
		s.Stem = filepath.Base(s.Dir)
	}
	limit := int64(MaxDescriptorBytes)
	if recipe {
		limit = MaxRecipeBytes
	}
	data, err := readLimited(file, limit)
	if err != nil {
		return err
	}
	if recipe {
		block, ok, err := CommentDescriptor(data)
		switch {
		case err != nil:
			return fmt.Errorf("the kit descriptor in %s: %w", file, err)
		case !ok:
			return fmt.Errorf("%w in %s: it has no %q block", ErrNoDescriptor, file, commentStart)
		}
		data = block
		s.Comment = true
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return fmt.Errorf("the kit descriptor %s has a NUL character", file)
	}
	d, err := spec.Decode(data)
	if err != nil {
		return fmt.Errorf("the kit descriptor %s is not valid: %s", file, cleanText(err.Error(), 512))
	}
	switch d.Kind {
	case spec.KindWorkload, spec.KindMixin, spec.KindSet:
	default:
		return fmt.Errorf("the kit descriptor %s has the kind %q; use workload, mixin or set", file, cleanText(d.Kind, 64))
	}
	if len(d.Args) > MaxArgs {
		return fmt.Errorf("the kit descriptor %s declares %d arguments; the limit is %d", file, len(d.Args), MaxArgs)
	}
	if len(d.Kits) > MaxKits {
		return fmt.Errorf("the kit descriptor %s lists %d kits; the limit is %d", file, len(d.Kits), MaxKits)
	}
	s.Descriptor = d
	return nil
}

// readLimited reads the regular file p, at most limit bytes.
func readLimited(p string, limit int64) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %w", p, pathErr(err))
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a file", p)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %w", p, pathErr(err))
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", p, limit)
	}
	return data, nil
}

func isRegular(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

// pathErr returns the reason of a file error, without the path.
func pathErr(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// CommentDescriptor returns the descriptor block of a Dockerfile with a
// comment descriptor (Kit Specification §3.3), with the comment marks and
// the indent removed. ok is false when data has no "# kit:" line.
//
// The block starts after the first line "# kit:". Each next line that
// starts with "#" is part of the block when it has no text, or when its
// text has the indent of the first text line of the block or more. The
// block ends at the first other line. A "# syntax=" line after the block
// has a smaller indent, so it ends the block. The result is at most
// MaxDescriptorBytes.
func CommentDescriptor(data []byte) (block []byte, ok bool, err error) {
	lines := strings.Split(string(data), "\n")
	start := -1
	for i, l := range lines {
		if strings.TrimRight(l, " \t\r") == commentStart {
			start = i
			break
		}
	}
	if start < 0 {
		return nil, false, nil
	}
	var out []string
	indent := 0
	for _, l := range lines[start+1:] {
		l = strings.TrimSuffix(l, "\r")
		body, isComment := strings.CutPrefix(l, "#")
		if !isComment {
			break
		}
		if strings.TrimSpace(body) == "" {
			out = append(out, "")
			continue
		}
		n := len(body) - len(strings.TrimLeft(body, " "))
		if n < 2 {
			break
		}
		if indent == 0 {
			indent = n
		}
		if n < indent {
			break
		}
		out = append(out, body[indent:])
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	if len(out) == 0 {
		return nil, true, fmt.Errorf("the %q block is empty", commentStart)
	}
	b := []byte(strings.Join(out, "\n") + "\n")
	if len(b) > MaxDescriptorBytes {
		return nil, true, fmt.Errorf("the %q block is larger than %d bytes", commentStart, MaxDescriptorBytes)
	}
	return b, true, nil
}

// FolderDigest returns the SHA-256 digest of the content of the folder
// dir, as lower-case hex. It covers the path, the type and the permission
// bits of each entry, the content of each file and the target of each
// link. It does not follow links. It leaves out sockets, devices and
// pipes, as the copy into the builder sandbox does. A folder with more
// than MaxFolderFiles entries, more than MaxFolderBytes of files or more
// than 64 folder levels gives an error.
func FolderDigest(dir string) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", fmt.Errorf("cannot read the kit folder %s: %w", dir, pathErr(err))
	}
	defer root.Close()
	h := sha256.New()
	var files int
	var total int64
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		files++
		if files > MaxFolderFiles {
			return fmt.Errorf("the kit folder %s has more than %d files", dir, MaxFolderFiles)
		}
		if strings.Count(p, "/") >= maxFolderDepth {
			return fmt.Errorf("the kit folder %s has more than %d folder levels", dir, maxFolderDepth)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		mode := info.Mode()
		switch {
		case mode.IsDir():
			writeField(h, "D", p, strconv.FormatUint(uint64(mode.Perm()), 8))
		case mode&fs.ModeSymlink != 0:
			target, err := root.Readlink(p)
			if err != nil {
				return err
			}
			writeField(h, "L", p, target)
		case mode.IsRegular():
			total += info.Size()
			if total > MaxFolderBytes {
				return fmt.Errorf("the files of the kit folder %s are larger than %d GiB", dir, MaxFolderBytes>>30)
			}
			sum, err := fileDigest(root, p)
			if err != nil {
				return err
			}
			writeField(h, "F", p, strconv.FormatUint(uint64(mode.Perm()), 8), sum)
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("cannot read the kit folder %s: %w", dir, pathErr(err))
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// fileDigest returns the SHA-256 digest of the regular file p of root.
func fileDigest(root *os.Root, p string) (string, error) {
	f, err := root.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// writeField writes each value with its length, so that no two lists of
// values give the same bytes.
func writeField(w io.Writer, values ...string) {
	for _, v := range values {
		fmt.Fprintf(w, "%d:%s\x00", len(v), v)
	}
	_, _ = w.Write([]byte{'\n'})
}

// BuildKey returns the key of a kit build, as lower-case hex: the SHA-256
// digest of the folder digest (FolderDigest), the descriptor file
// (Folder.File), the build arguments and Frontend. Two builds with the
// same key give the same kit, unless the kit names other kits by tag
// (Folder.Pinned).
func BuildKey(folderDigest, file string, args map[string]string) string {
	h := sha256.New()
	writeField(h, buildKeyVersion, Frontend, folderDigest, file)
	names := make([]string, 0, len(args))
	for k := range args {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, k := range names {
		writeField(h, "A", k, args[k])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// BuildRef returns the default reference of a kit build:
// BuildRepository/NAME:TAG, where NAME comes from stem and TAG is the
// first 12 characters of key.
func BuildRef(stem, key string) string {
	if len(key) > 12 {
		key = key[:12]
	}
	return BuildRepository + "/" + refName(stem) + ":" + key
}

// GitBuildRef returns the default reference of the build of a kit from a Git
// repository: BuildRef with the first 12 characters of commit and "-" before the
// key.
func GitBuildRef(stem, commit, key string) string {
	name, tag, _ := strings.Cut(BuildRef(stem, key), ":")
	return name + ":" + gitTagStart(commit) + tag
}

// IsGitBuild tells if ref is a GitBuildRef of commit.
func IsGitBuild(ref, commit string) bool {
	rest, ok := strings.CutPrefix(ref, BuildRepository+"/")
	_, tag, _ := strings.Cut(rest, ":")
	return ok && len(commit) >= 12 && strings.HasPrefix(tag, gitTagStart(commit))
}

func gitTagStart(commit string) string { return commit[:min(12, len(commit))] + "-" }

// refName makes a path component of a registry reference from s: lower
// case, with each run of other characters replaced by "-". It returns
// "kit" when nothing is left.
func refName(s string) string {
	s = refInvalid.ReplaceAllString(strings.ToLower(s), "-")
	s = strings.TrimFunc(s, func(r rune) bool { return (r < 'a' || r > 'z') && (r < '0' || r > '9') })
	s = separators.ReplaceAllStringFunc(s, func(run string) string {
		if run == "." || run == "_" || run == "__" || strings.Trim(run, "-") == "" {
			return run
		}
		return "-"
	})
	if len(s) > 64 {
		s = strings.TrimRight(s[:64], "._-")
	}
	if !refComponent.MatchString(s) {
		return "kit"
	}
	return s
}

// CheckBuildArg checks the name of a build argument of a kit build. A name
// must have the grammar of a kit argument. The names that start with
// BUILDKIT_ are refused, because they change the build, for example the
// frontend.
func CheckBuildArg(name string) error {
	if len(name) > MaxArgName || !argName.MatchString(name) {
		return fmt.Errorf("the build argument name %q is not valid", cleanText(name, MaxArgName))
	}
	if strings.HasPrefix(strings.ToUpper(name), "BUILDKIT_") {
		return fmt.Errorf("the build argument %s is not allowed: the names that start with BUILDKIT_ change the build", name)
	}
	return nil
}
