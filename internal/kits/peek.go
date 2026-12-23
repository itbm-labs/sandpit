package kits

import (
	"context"

	"github.com/docker/sandbox-kit-spec/v3/spec"
)

// Workload holds the facts of the workload kit of a composition that the
// runtime part of the kit.env expansion needs (Kit Specification, SPEC-v3
// §6.1). The expansion happens in Compose, before the composed image
// exists, so PeekWorkload reads these facts first.
type Workload struct {
	// Sbx tells that a kit asks for sbx@1, as a request or as a member of
	// a group. The selection can still skip an optional request.
	Sbx bool
	// WorkingDir is the WORKDIR of the image config of the workload kit,
	// or "" when the config has none. The composed image keeps it.
	WorkingDir string
}

// PeekWorkload loads the kits of refs from src without their layers, and
// returns the facts of the workload kit. It reads only the manifests, the
// image configs and the descriptors, so it costs little. It does not check
// the composition: with no workload kit, it returns the zero Workload and
// Compose gives the error. Each error is an *Error, or the error of ctx.
func PeekWorkload(ctx context.Context, refs []RefArgs, src Source) (Workload, error) {
	var w Workload
	norm, err := NormaliseRefArgs(refs)
	if err != nil {
		return w, err
	}
	if src == nil {
		return w, errorf(ReasonInvalid, "no source of kits")
	}
	load := newLoader(src, &budget{})
	for _, r := range norm {
		if err := ctx.Err(); err != nil {
			return Workload{}, err
		}
		k, err := load(ctx, r.Ref)
		if err != nil {
			if ctx.Err() != nil {
				return Workload{}, ctx.Err()
			}
			return Workload{}, wrapError(ReasonInvalid, err, argValues(norm))
		}
		d, err := spec.Decode(k.Descriptor)
		if err != nil {
			return Workload{}, errorf(ReasonInvalid, "kit %q: the descriptor is not valid", r.Ref)
		}
		if asksFor(d.Capabilities, spec.CapabilitySbx) {
			w.Sbx = true
		}
		if d.Kind == spec.KindWorkload {
			w.WorkingDir = k.Config.Config.WorkingDir
		}
	}
	return w, nil
}

// asksFor tells if items has a request of the type t, also as a member of
// a group.
func asksFor(items []spec.Capability, t string) bool {
	for _, c := range items {
		if c.Type == t {
			return true
		}
		if c.Group != nil && asksFor(c.Group.Capabilities, t) {
			return true
		}
	}
	return false
}
