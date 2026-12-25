package templates

import (
	"context"
	"slices"
)

// signatures runs the check of the signatures for an image of a registry.
func (s *store) signatures(ctx context.Context, ref, digest string, emit func(string)) ([]string, error) {
	if s.checkSig == nil {
		return nil, nil
	}
	signed, err := s.checkSig(ctx, ref, digest)
	if err == nil && len(signed) > 0 {
		emit("checked the signature of " + ref)
	}
	return signed, err
}

// setSigned adds the keys signed to the record of the digest, and returns the
// template t with them.
func (s *store) setSigned(t *Template, signed []string) (*Template, error) {
	if len(signed) == 0 {
		return t, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.recs[t.Digest]
	if r == nil {
		return t, nil // A removal took it.
	}
	all := append(slices.Clone(r.SignedBy), signed...)
	slices.Sort(all)
	r.SignedBy = slices.Compact(all)
	t.SignedBy = slices.Clone(r.SignedBy)
	return t, s.saveLocked()
}
