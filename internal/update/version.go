// Package update finds a new release of Sandpit, checks its signature and
// its checksums, and replaces a tarball install with a way back.
//
// The trust in a release comes from the signature of checksums.txt, which
// covers the SHA-256 of each file. The names of the files have the version,
// so a server cannot give an old release for a new one. This package never
// installs a file with no good signature.
//
// The package sends no data about the user or the computer: a request has
// only the address of the file and the constant User-Agent "sandpit".
package update

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Version is the version of a release, for example 0.3.0-rc.1. The order is
// the order of https://semver.org.
type Version struct {
	text string
	nums [3]uint64
	pre  []string
}

// maxVersion is the largest length of a version. The version comes from the
// network and goes into addresses, file names and messages.
const maxVersion = 64

var versionPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?$`)

// ParseVersion reads a version. It can start with "v", as a Git tag does. A
// release has no build metadata ("+..."), so ParseVersion takes none.
func ParseVersion(s string) (Version, error) {
	t := strings.TrimPrefix(s, "v")
	m := versionPattern.FindStringSubmatch(t)
	if m == nil || len(t) > maxVersion {
		return Version{}, fmt.Errorf("%.80q is not a version", s)
	}
	v := Version{text: t}
	for i := range v.nums {
		n, err := strconv.ParseUint(m[i+1], 10, 64)
		if err != nil {
			return Version{}, fmt.Errorf("%.80q is not a version", s)
		}
		v.nums[i] = n
	}
	if m[4] != "" {
		v.pre = strings.Split(m[4], ".")
	}
	return v, nil
}

func (v Version) String() string { return v.text }

// Prerelease tells if v is a pre-release, for example 0.3.0-rc.1.
func (v Version) Prerelease() bool { return len(v.pre) > 0 }

// Compare returns -1, 0 or 1 when v is older than, the same as or newer
// than w.
func (v Version) Compare(w Version) int {
	if c := slices.Compare(v.nums[:], w.nums[:]); c != 0 {
		return c
	}
	switch {
	case len(v.pre) == 0 && len(w.pre) == 0:
		return 0
	case len(v.pre) == 0:
		return 1
	case len(w.pre) == 0:
		return -1
	}
	return slices.CompareFunc(v.pre, w.pre, comparePart)
}

// comparePart compares one part of two pre-releases. A number is older than
// a text, and two numbers compare by their value.
func comparePart(a, b string) int {
	an, bn := isNumber(a), isNumber(b)
	switch {
	case an && bn:
		a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
		return cmp.Or(cmp.Compare(len(a), len(b)), strings.Compare(a, b))
	case an:
		return -1
	case bn:
		return 1
	}
	return strings.Compare(a, b)
}

func isNumber(s string) bool {
	return strings.Trim(s, "0123456789") == ""
}

// development matches the version of a build that is not a release:
// "0.1.0-dev" with no Git, "0.1.0-3-g0b1cf23" after a tag, and
// "0.1.1-next" of a GoReleaser snapshot.
var development = regexp.MustCompile(`-(dev|next)$|-[0-9]+-g[0-9a-f]+$`)

// Release returns the version of a build. ok is false for a build that is
// not a release, for example a build from source.
func Release(build string) (v Version, ok bool) {
	v, err := ParseVersion(build)
	return v, err == nil && !development.MatchString(v.text)
}
