package review

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// This file reads .gitignore files and tells which paths they ignore, as
// Git does (gitignore(5)). The .gitignore files of the sandbox are guest
// data. Thus the match has no recursion and no exponential time, and one
// Compare call tests at most maxIgnoreTests patterns.
//
// An ignored change is only out of the list: apply does not copy it, and the
// diff tells the number of the ignored changes. So a sandbox that changes
// .gitignore can hide a change from the list, but such a change does not get
// to the host with it.

const (
	// ignoreName is the name of the files with the patterns.
	ignoreName = ".gitignore"
	// maxIgnoreFile is the largest size of a .gitignore file. Compare does
	// not use a larger file.
	maxIgnoreFile int64 = 1 << 20
	// maxIgnoreFiles is the largest number of .gitignore files of the
	// sandbox that one Compare call reads.
	maxIgnoreFiles = 4096
	// maxIgnoreTests is the largest number of tests of a path against a
	// pattern in one Compare call.
	maxIgnoreTests = 100_000_000
)

// GitRepo gives the files of the host Git repository of the workspace that
// Compare needs. Each function can give nil: the file does not exist.
type GitRepo struct {
	// SHA256 tells that the object IDs are SHA-256.
	SHA256 bool
	// IgnoreCase tells that the patterns ignore case (core.ignoreCase).
	IgnoreCase bool
	// Exclude is the content of info/exclude: patterns like those of a
	// .gitignore file at the top.
	Exclude []byte
	// Index reads the index. Compare calls it only when it needs the
	// tracked files, at most one time. Nil means that there is none.
	Index func() ([]byte, error)
}

// ignoreRule is one pattern.
type ignoreRule struct {
	// not tells that the pattern starts with "!": it includes the path
	// again.
	not bool
	// dir tells that the pattern ends with "/": it matches only a folder.
	dir bool
	// base tells that the pattern has no other "/": it matches the last
	// name of a path in each folder.
	base bool
	// names holds the pattern of each name. The name "**" matches any
	// number of names.
	names []string
}

// parseIgnore reads the patterns of a .gitignore file.
func parseIgnore(data []byte) []ignoreRule {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	var rules []ignoreRule
	for len(data) > 0 {
		line, rest, _ := bytes.Cut(data, []byte("\n"))
		data = rest
		if r, ok := parseIgnoreLine(string(bytes.TrimSuffix(line, []byte("\r")))); ok {
			rules = append(rules, r)
		}
	}
	return rules
}

// parseIgnoreLine reads one line. It gives false when the line has no
// pattern.
func parseIgnoreLine(s string) (ignoreRule, bool) {
	var r ignoreRule
	if i := strings.IndexByte(s, 0); i >= 0 {
		// Git reads the line as a C string.
		s = s[:i]
	}
	if strings.HasPrefix(s, "#") {
		return r, false
	}
	s = trimIgnoreSpaces(s)
	if t, ok := strings.CutPrefix(s, "!"); ok {
		r.not, s = true, t
	}
	if t, ok := strings.CutSuffix(s, "/"); ok {
		r.dir, s = true, t
	}
	if s == "" {
		return r, false
	}
	r.base = !strings.Contains(s, "/")
	if r.base {
		r.names = []string{s}
		return r, true
	}
	r.names = splitPattern(strings.TrimPrefix(s, "/"))
	if n := len(r.names); r.names[n-1] == "**" {
		// "a/**" matches each path in a, but not a.
		r.names = append(r.names, "*")
	}
	return r, true
}

// trimIgnoreSpaces removes the spaces at the end of a line, but not a space
// after a backslash.
func trimIgnoreSpaces(s string) string {
	end := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ':
			continue
		case '\\':
			i++
		}
		end = min(i+1, len(s))
	}
	return s[:end]
}

// splitPattern splits a pattern at each "/" that is not in a bracket
// expression. A name with only "*" characters, and more than one of them,
// becomes "**".
func splitPattern(s string) []string {
	var names []string
	var name []byte
	flush := func() {
		n := string(name)
		if len(n) > 1 && strings.Trim(n, "*") == "" {
			n = "**"
		}
		names = append(names, n)
		name = name[:0]
	}
	for i := 0; i < len(s); {
		switch c := s[i]; {
		case c == '\\' && i+1 < len(s) && s[i+1] == '/':
			// Git reads "\/" as "/".
			i++
		case c == '\\' && i+1 < len(s):
			name = append(name, c, s[i+1])
			i += 2
		case c == '[':
			_, n, ok := matchClass(s[i:], 0, false)
			if !ok {
				n = 1
			}
			name = append(name, s[i:i+n]...)
			i += n
		case c == '/':
			flush()
			i++
		default:
			name = append(name, c)
			i++
		}
	}
	flush()
	return names
}

// match tells if the pattern matches the path with the names names. isDir
// tells if the path is a folder.
func (r *ignoreRule) match(names []string, isDir, fold bool) bool {
	if r.dir && !isDir {
		return false
	}
	if r.base {
		return matchName(r.names[0], names[len(names)-1], fold)
	}
	// The match goes from left to right, and takes the shortest match of
	// each "**". When a later name does not match, only the last "**" can
	// take more names, as for "*" in a text.
	p, n := 0, 0
	star, from := -1, 0
	for n < len(names) {
		switch {
		case p < len(r.names) && r.names[p] == "**":
			star, from = p, n
			p++
		case p < len(r.names) && matchName(r.names[p], names[n], fold):
			p++
			n++
		case star >= 0:
			from++
			p, n = star+1, from
		default:
			return false
		}
	}
	for p < len(r.names) && r.names[p] == "**" {
		p++
	}
	return p == len(r.names)
}

// matchName tells if the pattern p matches the name s: "*" is any number of
// bytes, "?" is one byte, "[...]" is a set of bytes and "\" takes away the
// meaning of the next byte. fold ignores the case of ASCII letters.
func matchName(p, s string, fold bool) bool {
	i, j := 0, 0
	star, from := -1, 0
	for j < len(s) {
		if i < len(p) && p[i] == '*' {
			star, from = i, j
			i++
			continue
		}
		if n, ok := matchByte(p[i:], s[j], fold); ok {
			i += n
			j++
			continue
		}
		if star < 0 {
			return false
		}
		from++
		i, j = star+1, from
	}
	for i < len(p) && p[i] == '*' {
		i++
	}
	return i == len(p)
}

// matchByte tells if the start of the pattern p, which is not "*", matches
// the byte c. It gives the length of that start.
func matchByte(p string, c byte, fold bool) (int, bool) {
	if p == "" {
		return 0, false
	}
	n, want := 1, p[0]
	switch p[0] {
	case '?':
		return 1, true
	case '[':
		ok, n, valid := matchClass(p, c, fold)
		return n, ok && valid
	case '\\':
		if len(p) < 2 {
			return 0, false
		}
		n, want = 2, p[1]
	}
	if fold {
		c, want = lowerByte(c), lowerByte(want)
	}
	return n, c == want
}

// matchClass reads the bracket expression at the start of p, and tells if c
// is in it. n is its length. valid is false when the expression has no end
// or an unknown class: it then matches nothing. The rules are those of
// wildmatch.c of Git.
func matchClass(p string, c byte, fold bool) (match bool, n int, valid bool) {
	if fold {
		c = lowerByte(c)
	}
	i := 1
	not := i < len(p) && (p[i] == '!' || p[i] == '^')
	if not {
		i++
	}
	in := func(lo, hi byte) bool {
		return c >= lo && c <= hi || fold && c >= 'a' && c <= 'z' && c-32 >= lo && c-32 <= hi
	}
	var prev byte // the byte before a "-", or 0
	for first := true; ; first = false {
		if i >= len(p) {
			return false, 0, false
		}
		ch := p[i]
		if ch == ']' && !first {
			return match != not, i + 1, true
		}
		switch {
		case ch == '\\':
			i++
			if i >= len(p) {
				return false, 0, false
			}
			ch = p[i]
			match = match || c == ch
		case ch == '-' && prev != 0 && i+1 < len(p) && p[i+1] != ']':
			i++
			if p[i] == '\\' {
				i++
				if i >= len(p) {
					return false, 0, false
				}
			}
			match = match || in(prev, p[i])
			ch = 0
		case ch == '[' && i+1 < len(p) && p[i+1] == ':':
			end := strings.IndexByte(p[i+2:], ']')
			if end < 0 {
				return false, 0, false
			}
			name, ok := strings.CutSuffix(p[i+2:i+2+end], ":")
			if !ok {
				// There is no ":]", so this is a "[" in a normal set.
				match = match || c == '['
				break
			}
			cl, ok := classes[name]
			if !ok {
				return false, 0, false
			}
			match = match || cl(c) || fold && name == "upper" && c >= 'a' && c <= 'z'
			i += 2 + end
			ch = 0
		default:
			match = match || c == ch
		}
		prev = ch
		i++
	}
}

// classes are the named classes of a bracket expression, for ASCII.
var classes = map[string]func(byte) bool{
	"alnum":  func(c byte) bool { return isLetter(c) || isDigit(c) },
	"alpha":  isLetter,
	"blank":  func(c byte) bool { return c == ' ' || c == '\t' },
	"cntrl":  func(c byte) bool { return c < 0x20 || c == 0x7f },
	"digit":  isDigit,
	"graph":  func(c byte) bool { return c > ' ' && c < 0x7f },
	"lower":  func(c byte) bool { return c >= 'a' && c <= 'z' },
	"print":  func(c byte) bool { return c >= ' ' && c < 0x7f },
	"punct":  func(c byte) bool { return c > ' ' && c < 0x7f && !isLetter(c) && !isDigit(c) },
	"space":  func(c byte) bool { return c == ' ' || c >= '\t' && c <= '\r' },
	"upper":  func(c byte) bool { return c >= 'A' && c <= 'Z' },
	"xdigit": func(c byte) bool { return isDigit(c) || c|0x20 >= 'a' && c|0x20 <= 'f' },
}

func isDigit(c byte) bool  { return c >= '0' && c <= '9' }
func isLetter(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }

func lowerByte(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + 32
	}
	return c
}

// ignorer tells which paths of the sandbox are ignored. A folder of the
// sandbox has the .gitignore file of the upper layer, or else that of the
// host.
type ignorer struct {
	c       *comparer
	git     *GitRepo
	exclude []ignoreRule
	// files holds the patterns of each folder that has a .gitignore file or
	// that ignorer looked at.
	files map[string][]ignoreRule
	// dirs keeps the result of excluded for the folders.
	dirs map[string]bool
	// tests counts the tests of a path against a pattern. full tells that
	// the count is at maxIgnoreTests, so nothing more is ignored.
	tests int
	full  bool
	// tracked holds the paths of the host index, sorted. loaded tells that
	// ignorer read the index.
	tracked []string
	loaded  bool
	warn    []string
}

// newIgnorer reads the .gitignore files of the sandbox with f.
func newIgnorer(c *comparer, git *GitRepo, f Fetcher) (*ignorer, error) {
	if git == nil {
		git = &GitRepo{}
	}
	g := &ignorer{c: c, git: git, exclude: parseIgnore(git.Exclude), files: map[string][]ignoreRule{}, dirs: map[string]bool{}}
	// A .gitignore file in an ignored folder has no effect. An installed
	// package folder can have thousands of them, so read the files from the
	// top down, and leave out each file in an ignored folder.
	byDepth := map[int][]string{}
	for p, e := range c.ents {
		if baseName(p) != ignoreName || e.Type == guestproto.ReviewDirectory || c.info[p].skipped {
			continue
		}
		// An entry of the upper layer hides the host file, also when it is
		// a removal or a symbolic link.
		g.files[parentPath(p)] = nil
		if e.Type == guestproto.ReviewFile && !e.RawName && !e.Redirect {
			byDepth[strings.Count(p, "/")] = append(byDepth[strings.Count(p, "/")], p)
		}
	}
	depths := make([]int, 0, len(byDepth))
	for d := range byDepth {
		depths = append(depths, d)
	}
	slices.Sort(depths)
	left := maxIgnoreFiles
	for _, d := range depths {
		paths := slices.DeleteFunc(byDepth[d], func(p string) bool {
			return gitInternal(p) || c.ents[p].Size > maxIgnoreFile || g.excluded(parentPath(p), true)
		})
		slices.Sort(paths)
		if len(paths) > left {
			paths = paths[:left]
			g.warnOnce("The sandbox has too many .gitignore files. The diff does not use all of them.")
		}
		left -= len(paths)
		if err := g.fetch(c.ctx, f, paths); err != nil {
			return nil, err
		}
	}
	return g, nil
}

// fetch reads the .gitignore files at paths from the sandbox. When that
// fails, the diff does not use their patterns: it then shows more changes,
// and never less.
func (g *ignorer) fetch(ctx context.Context, f Fetcher, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	changes := make([]*Change, 0, len(paths))
	for _, p := range paths {
		changes = append(changes, &Change{Path: p, entry: g.c.ents[p]})
	}
	err := forEachContent(ctx, changes, f, maxIgnoreFile, func(c *Change) bool { return c.entry.Size > 0 }, func(c *Change, data []byte) error {
		g.files[parentPath(c.Path)] = parseIgnore(data)
		return nil
	})
	if cerr := ctx.Err(); cerr != nil {
		return cerr
	}
	if err != nil {
		g.warnOnce("The daemon cannot read a .gitignore file of the sandbox, so the diff can have ignored paths: " + cleanText(err.Error(), 200) + ".")
	}
	return nil
}

func (g *ignorer) warnOnce(s string) {
	if !slices.Contains(g.warn, s) {
		g.warn = append(g.warn, s)
	}
}

// rules gives the patterns of the folder dir.
func (g *ignorer) rules(dir string) []ignoreRule {
	if r, ok := g.files[dir]; ok {
		return r
	}
	var r []ignoreRule
	if !g.c.info[dir].hideLower {
		data, ok, err := g.c.h.readHost(joinPath(dir, ignoreName), maxIgnoreFile)
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			g.warnOnce("The daemon cannot read a .gitignore file of the host, so the diff can have ignored paths.")
		}
		if ok {
			r = parseIgnore(data)
		}
	}
	g.files[dir] = r
	return r
}

// excluded tells if the patterns exclude the path p. isDir tells if p is a
// folder. When a folder is excluded, each path in it is.
func (g *ignorer) excluded(p string, isDir bool) bool {
	if p == "" || g.full {
		return false
	}
	if isDir {
		if v, ok := g.dirs[p]; ok {
			return v
		}
	}
	v := g.excluded(parentPath(p), true) || g.matches(p, isDir)
	if isDir {
		g.dirs[p] = v
	}
	return v
}

// matches tells if the last pattern that matches p excludes it. The
// patterns of a deeper folder come after the patterns of its parents.
func (g *ignorer) matches(p string, isDir bool) bool {
	names := strings.Split(p, "/")
	for k := len(names) - 1; k >= 0; k-- {
		if r := g.last(g.rules(strings.Join(names[:k], "/")), names[k:], isDir); r != nil {
			return !r.not
		}
	}
	r := g.last(g.exclude, names, isDir)
	return r != nil && !r.not
}

// last gives the last of the rules that matches the path with the names
// names, or nil.
func (g *ignorer) last(rules []ignoreRule, names []string, isDir bool) *ignoreRule {
	g.tests += len(rules)
	if g.tests > maxIgnoreTests {
		if !g.full {
			g.full = true
			g.warnOnce("The .gitignore files have too many patterns, so the diff can have ignored paths.")
		}
		return nil
	}
	for i := len(rules) - 1; i >= 0; i-- {
		if rules[i].match(names, isDir, g.git.IgnoreCase) {
			return &rules[i]
		}
	}
	return nil
}

// ignored tells if Git ignores the path p: the patterns exclude it, and the
// host repository does not track it or a path in it.
func (g *ignorer) ignored(p string, isDir bool) bool {
	return g.excluded(p, isDir) && !g.isTracked(p, isDir)
}

// isTracked tells if the index of the host repository has the path p, or a
// path in the folder p.
func (g *ignorer) isTracked(p string, isDir bool) bool {
	if !g.loaded {
		g.loaded = true
		if g.git.Index != nil {
			data, err := g.git.Index()
			if err == nil && data != nil {
				g.tracked, err = indexPaths(data, g.git.SHA256)
			}
			if err != nil {
				g.warnOnce("The daemon cannot read the Git index of the host. If Git tracks a file that .gitignore ignores, the diff does not show its change.")
			}
		}
	}
	if len(g.tracked) == 0 {
		return false
	}
	// A submodule is a folder with an entry of its own.
	if _, ok := slices.BinarySearch(g.tracked, p); ok || !isDir {
		return ok
	}
	i, _ := slices.BinarySearch(g.tracked, p+"/")
	return i < len(g.tracked) && strings.HasPrefix(g.tracked[i], p+"/")
}

// top gives the first ignored folder on the way to the ignored path p, or p.
func (g *ignorer) top(p string) string {
	for i := 0; i < len(p); i++ {
		if p[i] == '/' && g.excluded(p[:i], true) {
			return p[:i]
		}
	}
	return p
}
