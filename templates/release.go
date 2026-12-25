package officialtemplates

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Each Dockerfile pins one version of its agent: the version that the
// Sandpit project tested. Template.With gives the same template with
// another version. Such a template has the files, the links and the config
// of the Dockerfile, and only the versions and the checksums of the
// downloads change.

// maxVersion is the largest length of the version of an agent.
const maxVersion = 64

// Release is one version of the agent of a template, for all platforms.
type Release struct {
	// Version is the version of the agent as its vendor writes it, for
	// example "2.1.332" or "v1.170.1".
	Version string `json:"version"`
	// Args are the values of the build arguments of the Dockerfile that
	// belong to the version: the version itself, the checksums of the
	// downloads, and the versions of the dependencies.
	Args map[string]string `json:"args"`
}

// Release returns the version of the agent that the template has: the one
// of the Dockerfile, or the one of With.
func (t Template) Release() (Release, error) {
	fl, err := t.Files()
	if err != nil {
		return Release{}, err
	}
	return t.release(fl)
}

func (t Template) release(fl map[string][]byte) (Release, error) {
	r := Release{Args: map[string]string{}}
	for _, p := range Platforms() {
		b, err := t.build(p, fl)
		if err != nil {
			return Release{}, fmt.Errorf("the %s template: %w", t.Name, err)
		}
		r.Version = b.df.args[b.versionArg]
		r.Args[b.versionArg] = r.Version
		for _, pin := range b.pins {
			r.Args[pin.Arg] = pin.Value
			if pin.VersionArg != "" {
				r.Args[pin.VersionArg] = pin.Version
			}
		}
		for _, arg := range b.numberArgs {
			r.Args[arg] = b.df.args[arg]
		}
	}
	return r, nil
}

// VersionArg returns the name of the build argument with the version of the
// agent.
func (t Template) VersionArg() (string, error) {
	fl, err := t.Files()
	if err != nil {
		return "", err
	}
	b, err := t.build(Platforms()[0], fl)
	if err != nil {
		return "", fmt.Errorf("the %s template: %w", t.Name, err)
	}
	return b.versionArg, nil
}

// With returns the template with the agent version r. It returns an error
// when r does not have a valid value for each build argument of Release, or
// when r has another build argument. The pinned Release gives a template
// with the same name (Ref) and the same layers as t.
func (t Template) With(r Release) (Template, error) {
	pinned, err := t.Pinned().Release()
	if err != nil {
		return Template{}, err
	}
	bad := func(format string, args ...any) (Template, error) {
		return Template{}, fmt.Errorf("version %q of the %s template: %w", clipText(r.Version), t.Name, fmt.Errorf(format, args...))
	}
	if v, err := t.ParseVersion(r.Version); err != nil || v != r.Version {
		return bad("the version is not valid")
	}
	for k := range pinned.Args {
		if _, ok := r.Args[k]; !ok {
			return bad("no value for the build argument %s", k)
		}
	}
	for k := range r.Args {
		if _, ok := pinned.Args[k]; !ok {
			return bad("the template does not know the build argument %q", clipText(k))
		}
	}
	out := t.withArgs(r.Args)
	pins, err := out.Pins()
	if err != nil {
		return bad("%w", err)
	}
	for _, p := range pins {
		if p.err != nil {
			return bad("the build argument %s: %w", p.Arg, p.err)
		}
		if p.VersionArg != "" && !versionText.MatchString(p.Version) {
			return bad("the build argument %s is not a version", p.VersionArg)
		}
	}
	got, err := out.Release()
	if err != nil || got.Version != r.Version {
		return bad("the build arguments have another version")
	}
	if err := out.checkNumbers(); err != nil {
		return bad("%w", err)
	}
	return out, nil
}

// checkNumbers checks the build arguments that are a number.
func (t Template) checkNumbers() error {
	fl, err := t.Files()
	if err != nil {
		return err
	}
	b, err := t.build(Platforms()[0], fl)
	if err != nil {
		return err
	}
	for _, arg := range b.numberArgs {
		if !numberText.MatchString(b.df.args[arg]) {
			return fmt.Errorf("the build argument %s is not a number", arg)
		}
	}
	return nil
}

// PinsWith returns the pins of the template with args in place of the
// values of these build arguments. It does not check args: a tool uses it
// to find the files of a new version, before it knows their checksums.
func (t Template) PinsWith(args map[string]string) ([]Pin, error) {
	return t.withArgs(args).Pins()
}

// Pinned returns the template with the version of its Dockerfile.
func (t Template) Pinned() Template {
	t.args = nil
	return t
}

func (t Template) withArgs(args map[string]string) Template {
	m := maps.Clone(t.args)
	if m == nil {
		m = map[string]string{}
	}
	maps.Copy(m, args)
	t.args = m
	return t
}

// versionText is a version with three numbers and an optional pre-release,
// as npm accepts it. A version goes into a URL, so it has no other
// characters.
var versionText = regexp.MustCompile(`^v?(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)

// numberText is the number of a build of a vendor.
var numberText = regexp.MustCompile(`^[0-9]{1,32}$`)

// ParseVersion checks a version of the agent, and returns it as the vendor
// writes it: with a "v" at the start only when the version of the
// Dockerfile has one.
func (t Template) ParseVersion(s string) (string, error) {
	if len(s) > maxVersion || !versionText.MatchString(s) {
		return "", fmt.Errorf("%q is not a version, for example 1.2.3", clipText(s))
	}
	pinned, err := t.Pinned().Release()
	if err != nil {
		return "", err
	}
	s = strings.TrimPrefix(s, "v")
	if strings.HasPrefix(pinned.Version, "v") {
		s = "v" + s
	}
	if t.Fixed && s != pinned.Version {
		return "", fmt.Errorf("Sandpit has only the version %s of %s; a new version comes with a new version of Sandpit", pinned.Version, t.Agent)
	}
	return s, nil
}

// CompareVersions returns -1, 0 or 1 when the version a is lower than, the
// same as or higher than b, with the order of semantic versions. A text
// that is not a version is lower than each version.
func CompareVersions(a, b string) int {
	av, aok := splitVersion(a)
	bv, bok := splitVersion(b)
	switch {
	case !aok || !bok:
		return cmp.Compare(boolInt(aok), boolInt(bok))
	case av.core != bv.core:
		return slices.Compare(av.core[:], bv.core[:])
	case (av.pre == nil) != (bv.pre == nil):
		// A pre-release comes before its version.
		return cmp.Compare(boolInt(av.pre == nil), boolInt(bv.pre == nil))
	}
	return slices.CompareFunc(av.pre, bv.pre, func(x, y string) int {
		xn, xerr := strconv.ParseUint(x, 10, 64)
		yn, yerr := strconv.ParseUint(y, 10, 64)
		if xerr == nil && yerr == nil {
			return cmp.Compare(xn, yn)
		}
		if (xerr == nil) != (yerr == nil) {
			// A number is lower than a word.
			return cmp.Compare(boolInt(yerr == nil), boolInt(xerr == nil))
		}
		return cmp.Compare(x, y)
	})
}

type parsedVersion struct {
	core [3]uint64
	pre  []string
}

func splitVersion(s string) (v parsedVersion, ok bool) {
	if len(s) > maxVersion || !versionText.MatchString(s) {
		return v, false
	}
	core, pre, found := strings.Cut(strings.TrimPrefix(s, "v"), "-")
	if found {
		v.pre = strings.Split(pre, ".")
	}
	for i, n := range strings.SplitN(core, ".", 3) {
		x, err := strconv.ParseUint(n, 10, 64)
		if err != nil {
			return v, false
		}
		v.core[i] = x
	}
	return v, true
}

// errRange is the error of a version range that Satisfies does not know.
var errRange = errors.New("this version range is not known")

// Satisfies tells if version is in the npm version range need. It knows an
// exact version, and "^" or "~" with a complete version.
func Satisfies(version, need string) (bool, error) {
	if version == need {
		return true, nil
	}
	op := ""
	if strings.HasPrefix(need, "^") || strings.HasPrefix(need, "~") {
		op, need = need[:1], need[1:]
	}
	want, ok := splitVersion(need)
	if !ok || strings.HasPrefix(need, "v") {
		return false, errRange
	}
	have, ok := splitVersion(version)
	if op == "" || !ok || have.pre != nil || want.pre != nil {
		// A pre-release is only in a range that names it.
		return false, nil
	}
	// The numbers that a change must keep: up to the first one that is not
	// zero for "^", and the first two for "~".
	keep := 2
	if op == "^" {
		for keep = 1; keep < 3 && want.core[keep-1] == 0; {
			keep++
		}
	}
	for i := range want.core {
		if have.core[i] != want.core[i] {
			return i >= keep && have.core[i] > want.core[i], nil
		}
	}
	return true, nil
}

// LowestVersion returns the lowest version of a range that Satisfies
// knows.
func LowestVersion(need string) (string, error) {
	v := strings.TrimLeft(need, "^~")
	if len(need)-len(v) > 1 || !versionText.MatchString(v) || strings.HasPrefix(v, "v") {
		return "", errRange
	}
	return v, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// clipText shortens a text for a message.
func clipText(s string) string {
	if len(s) > maxVersion {
		return s[:maxVersion] + "..."
	}
	return s
}
