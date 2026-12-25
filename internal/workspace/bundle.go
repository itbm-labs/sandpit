package workspace

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits of a bundle header. The bundle of a clone in a sandbox is
// untrusted.
const (
	// maxBundleLine is the part of a header line that ReadBundle keeps. A
	// prerequisite line has the subject of the commit after its ID, so a
	// line can be longer.
	maxBundleLine = 4 << 10
	// maxBundleHeader is the largest header.
	maxBundleHeader = 16 << 20
	// maxBundleRefs is the largest number of refs, and of prerequisites.
	maxBundleRefs = 100000
)

// Ref is a ref of a Git repository and the ID of its object.
type Ref struct {
	Name   string
	Object string
	// Symbolic tells that the ref names another ref, for example
	// refs/remotes/origin/HEAD.
	Symbolic bool
}

// Bundle is the header of a Git bundle (gitformat-bundle). The pack comes
// after it.
type Bundle struct {
	// Refs are the refs that the bundle gives, in its sequence.
	Refs []Ref
	// Prerequisites are the commits that the receiver must have.
	Prerequisites []string
	// SHA256 tells that the object IDs are SHA-256 and not SHA-1.
	SHA256 bool
}

// ReadBundle reads the header of a Git bundle of version 2 or 3 from r. The
// next byte of r is then the first byte of the pack. It refuses a bundle
// with a filter, because such a bundle does not have all objects. The
// header is untrusted: ReadBundle checks the object IDs and that each ref
// name has no control character and no space, but not that Git accepts the
// name (see ValidBranch).
func ReadBundle(r *bufio.Reader) (*Bundle, error) {
	total := 0
	line := func() (string, error) {
		var b []byte
		for {
			part, err := r.ReadSlice('\n')
			total += len(part)
			if room := maxBundleLine - len(b); room > 0 {
				b = append(b, part[:min(room, len(part))]...)
			}
			switch {
			case total > maxBundleHeader:
				return "", errors.New("the header of the bundle is too long")
			case errors.Is(err, bufio.ErrBufferFull):
				continue
			case errors.Is(err, io.EOF):
				return "", io.ErrUnexpectedEOF
			case err != nil:
				return "", err
			}
			return strings.TrimSuffix(string(b), "\n"), nil
		}
	}
	first, err := line()
	if err != nil {
		return nil, err
	}
	version3 := false
	switch first {
	case "# v2 git bundle":
	case "# v3 git bundle":
		version3 = true
	default:
		return nil, errors.New("the data is not a Git bundle")
	}
	out := &Bundle{}
	for {
		l, err := line()
		if err != nil {
			return nil, err
		}
		if l == "" {
			return out, nil
		}
		if c, ok := strings.CutPrefix(l, "@"); ok {
			if !version3 || len(out.Refs)+len(out.Prerequisites) > 0 {
				return nil, errors.New("the bundle has a capability in a wrong place")
			}
			switch c {
			case "object-format=sha1":
			case "object-format=sha256":
				out.SHA256 = true
			default:
				return nil, fmt.Errorf("the bundle has the capability %q, which Sandpit does not support", cut(c, 80))
			}
			continue
		}
		p, prereq := strings.CutPrefix(l, "-")
		id, rest, _ := strings.Cut(p, " ")
		if !ValidObjectID(id) || (len(id) == 64) != out.SHA256 {
			return nil, errors.New("the bundle has a bad object ID")
		}
		if prereq {
			if len(out.Prerequisites) >= maxBundleRefs {
				return nil, errors.New("the bundle has too many prerequisites")
			}
			out.Prerequisites = append(out.Prerequisites, id)
			continue
		}
		if rest == "" || len(l) >= maxBundleLine || !utf8.ValidString(rest) || strings.ContainsFunc(rest, notInRef) {
			return nil, errors.New("the bundle has a bad ref name")
		}
		if len(out.Refs) >= maxBundleRefs {
			return nil, errors.New("the bundle has too many refs")
		}
		out.Refs = append(out.Refs, Ref{Name: rest, Object: id})
	}
}

// cut returns at most n bytes of s.
func cut(s string, n int) string {
	if len(s) > n {
		return strings.ToValidUTF8(s[:n], "") + "..."
	}
	return s
}

// notInRef tells if r cannot be in a ref name: a control character, a
// character that is not visible, or a space.
func notInRef(r rune) bool {
	return unicode.IsControl(r) || unicode.IsSpace(r) || !unicode.IsPrint(r)
}

// ValidObjectID tells if s is a full object ID of Git: 40 (SHA-1) or 64
// (SHA-256) lowercase hexadecimal digits, and not all zeros.
func ValidObjectID(s string) bool {
	return (len(s) == 40 || len(s) == 64) && strings.Trim(s, "0123456789abcdef") == "" && strings.Trim(s, "0") != ""
}

// maxBranchName is the longest branch name of a clone that Sandpit fetches.
// A loose ref is a file, and most file systems accept names of up to 255
// bytes.
const maxBranchName = 200

// ValidBranch tells if name is a valid short branch name for git
// check-ref-format, for example "feature/x". It also refuses a name that
// has more than maxBranchName bytes, that is not UTF-8, or that has a
// character that is not visible: Sandpit shows the name.
func ValidBranch(name string) bool {
	if name == "" || len(name) > maxBranchName || name == "HEAD" || name == "@" || strings.HasPrefix(name, "-") ||
		!utf8.ValidString(name) || strings.ContainsFunc(name, notInRef) ||
		strings.ContainsAny(name, `~^:?*[\`) || strings.Contains(name, "..") || strings.Contains(name, "@{") || strings.HasSuffix(name, ".") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}
