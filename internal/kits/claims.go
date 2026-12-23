package kits

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/docker/sandbox-kit-spec/v3/spec"
)

// Namespace is the namespace of the well-known capability types of the Kit
// Specification. The short form of a type leaves it out: "volume@1" is
// "com.docker.sandbox/volume@1".
const Namespace = "com.docker.sandbox"

// capabilityType is the grammar of a full capability type
// (<namespace>/<name>@<version>), as the Kit Specification library checks
// it.
var capabilityType = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]*[a-z0-9])?/[a-z0-9]([a-z0-9-]*[a-z0-9])?@[1-9][0-9]*$`)

// maxTypeBytes is the longest capability type in full form.
const maxTypeBytes = 256

var claims = struct {
	sync.RWMutex
	types map[string]bool
}{types: map[string]bool{}}

// FullType returns the full form of a capability type: it adds Namespace
// to a type without a namespace. It returns an error for a type that is
// not valid.
func FullType(t string) (string, error) {
	full := t
	if !strings.Contains(t, "/") {
		full = Namespace + "/" + t
	}
	if len(full) > maxTypeBytes || !capabilityType.MatchString(full) {
		return "", errorf(ReasonInvalid, "%q is not a valid capability type", t)
	}
	return full, nil
}

// ShortType returns the short form of a capability type: it removes
// Namespace. The API and the CLI show types in this form.
func ShortType(t string) string {
	return strings.TrimPrefix(t, Namespace+"/")
}

// Claim records that Sandpit applies the capability type t. t can have the
// short or the full form. A capability handler calls Claim from its init
// function, and only when it can apply the type on this host. Claim panics
// when t is not a valid type, because that is a programming error.
func Claim(t string) {
	full, err := FullType(t)
	if err != nil {
		panic(fmt.Sprintf("kits: Claim: %v", err))
	}
	claims.Lock()
	defer claims.Unlock()
	claims.types[full] = true
}

// Claimed returns the claimed capability types in short form, sorted.
func Claimed() []string {
	claims.RLock()
	defer claims.RUnlock()
	out := make([]string, 0, len(claims.types))
	for t := range claims.types {
		out = append(out, ShortType(t))
	}
	slices.Sort(out)
	return out
}

// IsClaimed reports whether the capability type t is claimed. t can have
// the short or the full form.
func IsClaimed(t string) bool {
	full, err := FullType(t)
	if err != nil {
		return false
	}
	claims.RLock()
	defer claims.RUnlock()
	return claims.types[full]
}

// claimedSet returns a copy of the claimed types in full form.
func claimedSet() map[string]bool {
	claims.RLock()
	defer claims.RUnlock()
	out := make(map[string]bool, len(claims.types))
	for t := range claims.types {
		out[t] = true
	}
	return out
}

// Unsupported returns the types of required that are not claimed, in short
// form, sorted and without duplicates. A type that is not valid is
// unsupported too. Unsupported cleans and cuts such a type, because it can
// come from a kit.
func Unsupported(required []string) []string {
	var out []string
	for _, t := range required {
		if IsClaimed(t) {
			continue
		}
		if _, err := FullType(t); err != nil {
			t = cleanText(t, maxTypeBytes)
		}
		out = append(out, ShortType(t))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// RequiredTypes returns the capability types that the descriptor needs: the
// types of the entries that are not optional, and of the members of the
// groups that are not optional. They are in full form, sorted and without
// duplicates. A composition fails when one of them is not claimed or is
// turned off.
func RequiredTypes(d *spec.Descriptor) []string {
	if d == nil {
		return nil
	}
	var out []string
	for _, item := range d.Capabilities {
		if item.Group != nil {
			if item.Group.Optional {
				continue
			}
			for _, m := range item.Group.Capabilities {
				out = append(out, m.Type)
			}
			continue
		}
		if !item.Optional {
			out = append(out, item.Type)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
