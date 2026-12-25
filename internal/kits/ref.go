package kits

import (
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/distribution/reference"
	"github.com/google/go-containerregistry/pkg/name"
)

// RefKind tells what a kit reference names.
type RefKind int

// The kinds of kit references.
const (
	// RefRegistry is an image reference in a registry, for example
	// "docker.io/acme/kit:1".
	RefRegistry RefKind = iota + 1
	// RefLayout is an OCI image layout on the daemon host:
	// "oci-layout:PATH[:TAG]".
	RefLayout
	// RefDir is a kit folder or a descriptor file that is not built yet.
	// It starts with "." or "/", or it is an absolute path of the host.
	// The daemon refuses it: the CLI builds it first.
	RefDir
)

// String returns the name of the kind.
func (k RefKind) String() string {
	switch k {
	case RefRegistry:
		return "registry"
	case RefLayout:
		return "oci-layout"
	case RefDir:
		return "folder"
	}
	return "unknown"
}

// PrefixLayout starts a reference to an OCI image layout.
const PrefixLayout = "oci-layout:"

// prefixArchive starts a reference to a Docker image archive. The template
// store reads such archives, but a kit cannot be one.
const prefixArchive = "docker-archive:"

// Ref is a parsed kit reference.
type Ref struct {
	// Kind tells what the reference names.
	Kind RefKind
	// Raw is the reference as given, without spaces at the start and the
	// end.
	Raw string
	// Image is the normalised reference. It is the identity of the kit in
	// locks, grants and states. RefRegistry:
	// "docker.io/acme/kit:1", or "docker.io/acme/kit@sha256:..." when the
	// reference has a digest (the tag is then dropped, as in the template
	// store). RefLayout: "oci-layout:/abs/path" or
	// "oci-layout:/abs/path:tag". RefDir: empty, because a folder has no
	// identity before the build.
	Image string
	// Repository is the repository without a tag or a digest, for example
	// "docker.io/acme/kit". Set only for RefRegistry.
	Repository string
	// Tag is the tag of a RefRegistry or a RefLayout reference, or "".
	Tag string
	// Digest is the digest of a RefRegistry reference, or "".
	Digest string
	// Dir is the folder of a RefLayout reference, or the folder or
	// descriptor file of a RefDir reference, cleaned.
	Dir string
}

var (
	// layoutTag is the OCI grammar of a tag.
	layoutTag = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	// argName is the grammar of a kit argument name (the Kit
	// Specification uses the grammar of an environment variable).
	argName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// ParseRef parses a kit reference. It reads no file and makes no network
// call. A RefRegistry reference must be valid for both the Kit
// Specification library and the template store.
func ParseRef(s string) (Ref, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return Ref{}, errorf(ReasonInvalid, "the kit reference is empty")
	}
	if len(s) > MaxRefBytes {
		return Ref{}, errorf(ReasonInvalid, "the kit reference is longer than %d bytes", MaxRefBytes)
	}
	if !plainText(s) {
		return Ref{}, errorf(ReasonInvalid, "the kit reference %q has a control character or bad UTF-8", s)
	}
	switch {
	case strings.HasPrefix(s, PrefixLayout):
		return parseLayoutRef(s)
	case strings.HasPrefix(s, prefixArchive):
		return Ref{}, errorf(ReasonInvalid, "the kit reference %q names a Docker image archive; use a registry reference or %sPATH", s, PrefixLayout)
	case strings.HasPrefix(s, ".") || strings.HasPrefix(s, "/") || filepath.IsAbs(s):
		return Ref{Kind: RefDir, Raw: s, Dir: filepath.Clean(s)}, nil
	}
	return parseRegistryRef(s)
}

// parseLayoutRef parses "oci-layout:PATH[:TAG]". A colon in the last path
// element starts the tag.
func parseLayoutRef(s string) (Ref, error) {
	p := strings.TrimPrefix(s, PrefixLayout)
	tag := ""
	sep := strings.LastIndex(p, "/")
	if runtime.GOOS == "windows" {
		sep = max(sep, strings.LastIndex(p, `\`))
	}
	if i := strings.LastIndex(p, ":"); i > sep {
		p, tag = p[:i], p[i+1:]
		if !layoutTag.MatchString(tag) {
			return Ref{}, errorf(ReasonInvalid, "the kit reference %q has an invalid tag", s)
		}
	}
	if p == "" || !filepath.IsAbs(p) {
		return Ref{}, errorf(ReasonInvalid, "the kit reference %q must give an absolute path after %s", s, PrefixLayout)
	}
	clean := filepath.Clean(p)
	if strings.Contains(filepath.Base(clean), ":") {
		return Ref{}, errorf(ReasonInvalid, "the kit reference %q has a colon in the last folder name; rename the folder", s)
	}
	// Image is parsed again later, and ParseRef removes spaces at the end.
	// Then it would name a different folder.
	if tag == "" && strings.TrimSpace(clean) != clean {
		return Ref{}, errorf(ReasonInvalid, "the kit reference %q has a folder name with a space at the end; rename the folder", s)
	}
	r := Ref{Kind: RefLayout, Raw: s, Dir: clean, Tag: tag}
	r.Image = PrefixLayout + r.Dir
	if tag != "" {
		r.Image += ":" + tag
	}
	return r, nil
}

// parseRegistryRef parses and normalises a registry reference.
func parseRegistryRef(s string) (Ref, error) {
	named, err := reference.ParseNormalizedNamed(s)
	if err != nil {
		return Ref{}, errorf(ReasonInvalid, "the kit reference %q is not valid: %v", s, err)
	}
	if _, err := name.ParseReference(s); err != nil {
		return Ref{}, errorf(ReasonInvalid, "the kit reference %q is not valid", s)
	}
	named = reference.TagNameOnly(named)
	r := Ref{Kind: RefRegistry, Raw: s, Repository: reference.TrimNamed(named).String()}
	if t, ok := named.(reference.Tagged); ok {
		r.Tag = t.Tag()
	}
	if c, ok := named.(reference.Canonical); ok {
		d := c.Digest()
		if alg := d.Algorithm().String(); alg != "sha256" && alg != "sha512" {
			return Ref{}, errorf(ReasonInvalid, "the kit reference %q has a %s digest; use sha256 or sha512", s, alg)
		}
		r.Digest = d.String()
		r.Image = r.Repository + "@" + r.Digest
	} else {
		r.Image = r.Repository + ":" + r.Tag
	}
	return r, nil
}

// IsKitRef reports whether the agent value of "sandpit run AGENT" is a kit
// reference and not the name of a built-in agent. A kit reference has a
// "/", ":" or "@", starts with ".", or is an absolute path.
func IsKitRef(agent string) bool {
	return strings.ContainsAny(agent, "/:@") || strings.HasPrefix(agent, ".") || filepath.IsAbs(agent)
}

// RefArgs is a kit reference with the create arguments of that kit. The
// first RefArgs of a composition is usually the workload kit.
type RefArgs struct {
	// Ref is the kit reference.
	Ref string `json:"ref"`
	// Args are the create arguments of the kit, by the names that the kit
	// declares. A value can be private, so no error repeats it.
	Args map[string]string `json:"args,omitempty"`
}

// ValidateRefArgs checks the number of kits, each reference and the
// arguments. It accepts each kind of reference.
func ValidateRefArgs(refs []RefArgs) error {
	if len(refs) == 0 {
		return errorf(ReasonInvalid, "no kit is given")
	}
	if len(refs) > MaxKits {
		return errorf(ReasonInvalid, "%d kits are given; the limit is %d", len(refs), MaxKits)
	}
	for _, r := range refs {
		if _, err := ParseRef(r.Ref); err != nil {
			return err
		}
		if err := checkArgs(r.Ref, r.Args); err != nil {
			return err
		}
	}
	return nil
}

// checkArgs checks the arguments of one kit. No message repeats a value.
func checkArgs(ref string, args map[string]string) error {
	if len(args) > MaxArgs {
		return errorf(ReasonInvalid, "kit %q has %d arguments; the limit is %d", ref, len(args), MaxArgs)
	}
	for k, v := range args {
		if len(k) > MaxArgName || !argName.MatchString(k) {
			return errorf(ReasonInvalid, "kit %q has an invalid argument name %q", ref, k)
		}
		if len(v) > MaxArgValue {
			return errorf(ReasonInvalid, "the argument %q of kit %q is longer than %d bytes", k, ref, MaxArgValue)
		}
		if strings.ContainsRune(v, 0) || !utf8.ValidString(v) {
			return errorf(ReasonInvalid, "the argument %q of kit %q has a NUL character or bad UTF-8", k, ref)
		}
	}
	return nil
}

// NormaliseRefArgs checks refs and returns a copy in which each reference
// is the normalised reference (Ref.Image). It refuses a RefDir reference
// and a kit that is given two times. The daemon calls it before it
// composes or stores kits.
func NormaliseRefArgs(refs []RefArgs) ([]RefArgs, error) {
	if err := ValidateRefArgs(refs); err != nil {
		return nil, err
	}
	out := make([]RefArgs, 0, len(refs))
	seen := make(map[string]bool, len(refs))
	for _, ra := range refs {
		r, err := ParseRef(ra.Ref)
		if err != nil {
			return nil, err
		}
		if r.Kind == RefDir {
			return nil, errorf(ReasonInvalid, "the kit %q is a folder; build it first with: sandpit kit build %s", r.Raw, r.Raw)
		}
		if seen[r.Image] {
			return nil, errorf(ReasonInvalid, "the kit %q is given more than once", r.Image)
		}
		seen[r.Image] = true
		var args map[string]string
		if len(ra.Args) > 0 {
			args = make(map[string]string, len(ra.Args))
			for k, v := range ra.Args {
				args[k] = v
			}
		}
		out = append(out, RefArgs{Ref: r.Image, Args: args})
	}
	return out, nil
}

// argValues returns the argument values of refs, so that errors can
// remove them.
func argValues(refs []RefArgs) []string {
	var out []string
	for _, r := range refs {
		for _, v := range r.Args {
			out = append(out, v)
		}
	}
	return out
}

// plainText reports whether s is valid UTF-8 with no control character.
func plainText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029' {
			return false
		}
	}
	return true
}
