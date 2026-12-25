package templates

import (
	"context"
	"fmt"
	"slices"
)

// signatures runs the check of the signatures for an image of a registry.
// known are the keys of an earlier check (SignatureCheck).
func (s *store) signatures(ctx context.Context, ref, digest string, known []string, emit func(string)) ([]string, error) {
	if s.checkSig == nil {
		return nil, nil
	}
	signed, err := s.checkSig(ctx, ref, digest, known)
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
	r.SignedBy = joinKeys(r.SignedBy, signed)
	t.SignedBy = slices.Clone(r.SignedBy)
	return t, s.saveLocked()
}

// joinKeys returns the keys of a and b, sorted and each one time.
func joinKeys(a, b []string) []string {
	all := slices.Concat(a, b)
	slices.Sort(all)
	return slices.Compact(all)
}

// DerivedBase returns the base image of the template with the digest when
// Derive made the template: the normalised reference, and the keys whose
// signatures of the base image the checks found.
func (s *Store) DerivedBase(digest string) (ref string, signedBy []string, ok bool) {
	return s.impl.derivedBase(digest)
}

func (s *store) derivedBase(digest string) (string, []string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.recs[digest]
	if r == nil || r.Derived == nil {
		return "", nil, false
	}
	return r.Derived.Base, s.baseKeysLocked(r.Derived.BaseDigest), true
}

// baseKeysLocked returns the keys whose signatures of the image with the
// digest the checks found, for a template or for the base image of one.
func (s *store) baseKeysLocked(digest string) []string {
	var keys []string
	for _, r := range s.recs {
		if r.Digest == digest {
			keys = joinKeys(keys, r.SignedBy)
		}
		if d := r.Derived; d != nil && d.BaseDigest == digest {
			keys = joinKeys(keys, d.BaseSignedBy)
		}
	}
	return keys
}

// checkBase checks the signatures of the base image ref with the digest, and
// returns the keys that signed it. The digest pin needs no signature, as in a
// pull.
func (s *store) checkBase(ctx context.Context, ref, digest, pin string, emit func(string)) ([]string, error) {
	s.mu.Lock()
	known := s.baseKeysLocked(digest)
	s.mu.Unlock()
	if digest == pin {
		return known, nil
	}
	signed, err := s.signatures(ctx, ref, digest, known, emit)
	if err != nil {
		return nil, fmt.Errorf("the base image %s: %w", ref, err)
	}
	return joinKeys(known, signed), nil
}

// setBaseSigned adds the keys signed to the base image in the record of the
// derived template with the digest.
func (s *store) setBaseSigned(digest string, signed []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.recs[digest]
	if r == nil || r.Derived == nil {
		return nil // A removal took it.
	}
	all := joinKeys(r.Derived.BaseSignedBy, signed)
	if len(all) == len(r.Derived.BaseSignedBy) {
		return nil
	}
	// A reader can have the old one (storedLayer).
	d := *r.Derived
	d.BaseSignedBy = all
	r.Derived = &d
	return s.saveLocked()
}
