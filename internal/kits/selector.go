package kits

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/docker/sandbox-kit-spec/v3/spec"
)

// Messages of the selection records. A record keeps the message of each
// decision, and the library adds the message of a refused required entry
// to its error.
const (
	msgUnsupported = "Sandpit does not support the capability type "
	msgRejected    = "the user turned off the capability type "
)

// Selector decides which capability requests of the kits Sandpit applies.
// Its method Select is a spec.SelectCapability. It accepts a request only
// when the type is claimed and the user did not turn it off. It applies
// nothing, because the library can still skip the group of the request.
type Selector struct {
	// Claimed holds the claimed types in full form. NewSelector copies
	// the types that Claim recorded, so that one composition sees one
	// set.
	Claimed map[string]bool
	// Reject holds the types in full form that the user turned off.
	Reject map[string]bool
}

// NewSelector returns a Selector for the claimed types, which turns off the
// types in reject (short or full form). It refuses a reject list that is
// too long or has a type that is not valid.
func NewSelector(reject []string) (*Selector, error) {
	if len(reject) > MaxRejects {
		return nil, errorf(ReasonInvalid, "%d capability types are turned off; the limit is %d", len(reject), MaxRejects)
	}
	s := &Selector{Claimed: claimedSet(), Reject: make(map[string]bool, len(reject))}
	for _, t := range reject {
		full, err := FullType(strings.TrimSpace(t))
		if err != nil {
			return nil, err
		}
		s.Reject[full] = true
	}
	return s, nil
}

// Rejected returns the types that the user turned off, in short form and
// sorted.
func (s *Selector) Rejected() []string {
	out := make([]string, 0, len(s.Reject))
	for t := range s.Reject {
		out = append(out, ShortType(t))
	}
	slices.Sort(out)
	return out
}

// Select decides one expanded capability request. It is a
// spec.SelectCapability.
func (s *Selector) Select(_ context.Context, _ spec.SelectionTarget, _ spec.Descriptor, c spec.Capability) spec.CapabilityDecision {
	switch {
	case !s.Claimed[c.Type]:
		return spec.CapabilityDecision{Message: msgUnsupported + ShortType(c.Type)}
	case s.Reject[c.Type]:
		return spec.CapabilityDecision{Message: msgRejected + ShortType(c.Type)}
	}
	return spec.CapabilityDecision{Accepted: true}
}

// refusals records the required requests that a Selector refuses during
// one composition, so that Compose can name the types in its error.
type refusals struct {
	mu          sync.Mutex
	unsupported []string
	rejected    []string
}

// wrap returns a spec.SelectCapability that calls sel and records each
// refused request that is required.
func (r *refusals) wrap(sel *Selector) spec.SelectCapability {
	return func(ctx context.Context, target spec.SelectionTarget, kit spec.Descriptor, c spec.Capability) spec.CapabilityDecision {
		d := sel.Select(ctx, target, kit, c)
		if d.Accepted || !required(kit, target.Path) {
			return d
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		if !sel.Claimed[c.Type] {
			r.unsupported = append(r.unsupported, ShortType(c.Type))
		} else {
			r.rejected = append(r.rejected, ShortType(c.Type))
		}
		return d
	}
}

// result returns the recorded types, sorted and without duplicates.
func (r *refusals) result() (unsupported, rejected []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	u := slices.Clone(r.unsupported)
	j := slices.Clone(r.rejected)
	slices.Sort(u)
	slices.Sort(j)
	return slices.Compact(u), slices.Compact(j)
}

// required reports whether the request at path (for example
// "capabilities[2]" or "capabilities[2].group.capabilities[0]") is required
// in the descriptor kit. A path that it cannot read counts as required.
func required(kit spec.Descriptor, path string) bool {
	rest, ok := strings.CutPrefix(path, "capabilities[")
	if !ok {
		return true
	}
	end := strings.IndexByte(rest, ']')
	if end < 0 {
		return true
	}
	i, err := strconv.Atoi(rest[:end])
	if err != nil || i < 0 || i >= len(kit.Capabilities) {
		return true
	}
	item := kit.Capabilities[i]
	if item.Group != nil {
		return !item.Group.Optional
	}
	return !item.Optional
}
