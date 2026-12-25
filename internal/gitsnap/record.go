package gitsnap

import (
	"encoding/json"
	"errors"
	"io/fs"
	"path"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The description of a copy tells more than its files: the paths that Git
// ignored, the paths that the caller named, and the permission bits. A
// restore needs them so that it deletes no file that the copy never had, and
// so that a private file stays private.

const (
	// maxPathText limits the bytes of each list of paths in a description.
	maxPathText = 8 << 20
	// defaultFile and defaultFolder are the permission bits of a new file
	// and a new folder when the copy does not know them.
	defaultFile   fs.FileMode = 0o644
	defaultFolder fs.FileMode = 0o755
)

// rawPath is a path in a description. A path that is not UTF-8 text is an
// array with its bytes in base64.
type rawPath string

// MarshalJSON writes the path.
func (p rawPath) MarshalJSON() ([]byte, error) {
	if utf8.ValidString(string(p)) {
		return json.Marshal(string(p))
	}
	return json.Marshal([][]byte{[]byte(p)})
}

// UnmarshalJSON reads the path.
func (p *rawPath) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '[' {
		var raw [][]byte
		if err := json.Unmarshal(b, &raw); err != nil {
			return err
		}
		if len(raw) != 1 {
			return errors.New("a path of the copy is not valid")
		}
		*p = rawPath(raw[0])
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	*p = rawPath(s)
	return nil
}

// pathSet is a set of files and folders.
type pathSet map[string]bool

func newPathSet(list []rawPath) pathSet {
	s := make(pathSet, len(list))
	for _, p := range list {
		s[strings.TrimSuffix(string(p), "/")] = true
	}
	return s
}

// find returns the path of the set that is p or a folder of p, or "".
func (s pathSet) find(p string) string {
	if len(s) == 0 {
		return ""
	}
	for ; p != ""; p = parentOf(p) {
		if s[p] {
			return p
		}
	}
	return ""
}

// capPaths returns the first paths of list that have at most maxPathText
// bytes. more tells that there are others.
func capPaths(list []rawPath) (out []rawPath, more bool) {
	n := 0
	for i, p := range list {
		if n += len(p); n > maxPathText {
			return slices.Clip(list[:i]), true
		}
	}
	return list, false
}

// ignoredPaths makes the list of Snapshot.Ignored from the sorted output of
// "git ls-files --others --ignored --directory". Git also lists a folder
// that it does not ignore, but whose files are all ignored, and then the
// files. A new file in such a folder can be one that Git does not ignore, so
// the folder must not be in the list.
func ignoredPaths(sorted []string) []rawPath {
	var out []rawPath
	for i, p := range sorted {
		if strings.HasSuffix(p, "/") && i+1 < len(sorted) && strings.HasPrefix(sorted[i+1], p) {
			continue
		}
		out = append(out, rawPath(p))
	}
	return out
}

// isRules tells if p is a file with rules for ignored files.
func isRules(p string) bool { return path.Base(p) == ".gitignore" }

// fileModes are the permission bits of the files and the folders of a copy.
// Git keeps only one bit of them.
type fileModes struct {
	// File, Program and Folder are the most common bits of the files, of
	// the files that their owner can execute, and of the folders.
	File    fs.FileMode `json:"file"`
	Program fs.FileMode `json:"program"`
	Folder  fs.FileMode `json:"folder"`
	// Other are the paths with other bits, by the bits in octal. A folder
	// ends with "/".
	Other map[string][]rawPath `json:"other,omitempty"`
	// More tells that Other does not have all paths.
	More bool `json:"more,omitempty"`
}

// newModes makes the fileModes of the files keys and the folders dirs.
func newModes(keys map[string]fileKey, dirs map[string]fs.FileMode) *fileModes {
	if runtime.GOOS == "windows" {
		return nil
	}
	file, program, folder := map[fs.FileMode]int{}, map[fs.FileMode]int{}, map[fs.FileMode]int{}
	class := func(k fileKey) map[fs.FileMode]int {
		if k.mode&0o100 != 0 {
			return program
		}
		return file
	}
	for _, k := range keys {
		if k.mode.IsRegular() {
			class(k)[k.mode.Perm()]++
		}
	}
	for _, m := range dirs {
		folder[m.Perm()]++
	}
	fm := &fileModes{File: common(file, defaultFile), Program: common(program, defaultFolder), Folder: common(folder, defaultFolder)}
	other := map[fs.FileMode][]rawPath{}
	for p, k := range keys {
		if m := k.mode.Perm(); k.mode.IsRegular() && m != fm.File && m != fm.Program {
			other[m] = append(other[m], rawPath(p))
		}
	}
	for p, m := range dirs {
		if m = m.Perm(); m != fm.Folder {
			other[m] = append(other[m], rawPath(p+"/"))
		}
	}
	left := maxPathText
	for _, m := range sortedModes(other) {
		list := other[m]
		slices.Sort(list)
		for i, p := range list {
			if left -= len(p); left < 0 {
				list, fm.More = list[:i], true
				break
			}
		}
		if len(list) > 0 {
			if fm.Other == nil {
				fm.Other = map[string][]rawPath{}
			}
			fm.Other[strconv.FormatUint(uint64(m), 8)] = list
		}
	}
	return fm
}

func sortedModes[T any](m map[fs.FileMode]T) []fs.FileMode {
	out := make([]fs.FileMode, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// common returns the bits with the largest count, or def.
func common(count map[fs.FileMode]int, def fs.FileMode) fs.FileMode {
	best, n := def, 0
	for _, m := range sortedModes(count) {
		if count[m] > n {
			best, n = m, count[m]
		}
	}
	return best
}

// modeIndex finds the permission bits of a path. A nil modeIndex knows
// nothing.
type modeIndex struct {
	m     *fileModes
	other map[string]fs.FileMode
}

// index returns the modeIndex of fm, or nil when fm is nil.
func (fm *fileModes) index() *modeIndex {
	if fm == nil {
		return nil
	}
	x := &modeIndex{m: fm, other: map[string]fs.FileMode{}}
	for bits, list := range fm.Other {
		m, err := strconv.ParseUint(bits, 8, 9)
		if err != nil {
			m = 0o600 // Not a bit for other users.
		}
		for _, p := range list {
			x.other[string(p)] = fs.FileMode(m)
		}
	}
	return x
}

// file returns the bits of the file p, with no bit to execute.
func (x *modeIndex) file(p string, program bool) fs.FileMode {
	if x == nil {
		return defaultFile
	}
	m, ok := x.other[p]
	switch {
	case ok:
	case x.m.More:
		m = 0o600
	case program:
		m = x.m.Program
	default:
		m = x.m.File
	}
	return m & 0o666
}

// bits returns all permission bits of the file p. ok is false when the copy
// does not know them.
func (x *modeIndex) bits(p string, program bool) (m fs.FileMode, ok bool) {
	if m, ok = x.other[p]; ok {
		return m, true
	}
	if program {
		return x.m.Program, !x.m.More
	}
	return x.m.File, !x.m.More
}

// folderBits returns the permission bits of the folder p. ok is false when the
// copy does not know them.
func (x *modeIndex) folderBits(p string) (m fs.FileMode, ok bool) {
	if x == nil {
		return 0, false
	}
	if m, ok = x.other[p+"/"]; ok {
		return m, true
	}
	return x.m.Folder, !x.m.More
}

// folder returns the bits of the folder p. The owner can always write to a
// folder, because the restore does.
func (x *modeIndex) folder(p string) fs.FileMode {
	if x == nil {
		return defaultFolder
	}
	m, ok := x.other[p+"/"]
	switch {
	case ok:
	case x.m.More:
		m = 0
	default:
		m = x.m.Folder
	}
	return m&0o777 | 0o700
}

// Missing tells why a restore of the copy cannot bring back the path p, or
// "" when it can. Use it with the paths of SaveOptions.Include.
func (n *Snapshot) Missing(p string) string {
	if n.left == nil {
		n.left, n.ignored, n.included = map[string]string{}, newPathSet(n.Ignored), newPathSet(n.Included)
		for _, sk := range n.Skipped {
			n.left[sk.path()] = sk.Reason
		}
	}
	for q := p; q != ""; q = parentOf(q) {
		if r := n.left[q]; r != "" {
			return r
		}
	}
	if _, ok := n.keys[p]; ok || n.included[p] {
		return ""
	}
	switch {
	case n.IncludedMore:
		return SkipLimit
	case n.IgnoredMore, n.ignored.find(p) != "":
		return SkipIgnored
	}
	return ""
}

// path returns the bytes of the path.
func (k *Skipped) path() string {
	if k.Raw != nil {
		return string(k.Raw)
	}
	return k.Path
}
