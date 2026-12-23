package kits

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"

	"github.com/docker/sandbox-kit-spec/v3/resolve"
	"github.com/docker/sandbox-kit-spec/v3/spec"
)

// StateVersion is the version of the KitState format.
const StateVersion = 1

// sandboxID is the form of a sandbox ID.
var sandboxID = regexp.MustCompile(`^[0-9a-f]{12}$`)

// Kit phases of a sandbox (KitState.Phase).
const (
	// PhaseInstall: the install hooks of the kits run. Only the install
	// network rules and credentials apply.
	PhaseInstall = "install"
	// PhaseRuntime: the install is complete, and the workload runs.
	PhaseRuntime = "runtime"
)

// KitState is what the daemon keeps of the kits of a sandbox, with the
// sandbox state. A restart uses it and does not select again: the lock,
// the selected declarations, the selection records and the surface stay
// the same. A recreate resolves the references again. As JSON, a KitState
// is at most MaxStateBytes. It holds argument values, so never log it.
type KitState struct {
	// Version is StateVersion.
	Version int `json:"version"`
	// Refs are the normalised references and arguments of the request.
	Refs []RefArgs `json:"refs"`
	// LockJSON is the lock of the composition (resolve.Lock as JSON). It
	// holds the argument values.
	LockJSON json.RawMessage `json:"lock"`
	// Descriptor is the composed descriptor with the selected
	// capabilities.
	Descriptor json.RawMessage `json:"descriptor"`
	// Kits are the selected contributions, in the order of the
	// dependency graph.
	Kits []StateKit `json:"kits"`
	// Selections are the selection records of each kit.
	Selections []Selection `json:"selections,omitempty"`
	// Surface is the permission surface that the grant covers
	// (SurfaceOf).
	Surface spec.Surface `json:"surface"`
	// Rejected are the capability types that the user turned off, in
	// short form.
	Rejected []string `json:"rejected,omitempty"`
	// WorkingDir is the working folder of the workload.
	WorkingDir string `json:"working_dir,omitempty"`
	// Phase is PhaseInstall, PhaseRuntime, or empty before the install
	// starts.
	Phase string `json:"phase,omitempty"`
	// SandboxID is the ID of the sandbox that has the kits (12 lower-case
	// hex digits). The daemon sets it. A recreate keeps it, because the
	// sandbox keeps its ID. Composition.State leaves it empty.
	SandboxID string `json:"sandbox_id,omitempty"`
}

// StateKit is one selected contribution of a KitState.
type StateKit struct {
	Reference  string            `json:"reference"`
	Digest     string            `json:"digest"`
	Image      string            `json:"image,omitempty"`
	Args       map[string]string `json:"args,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	Descriptor json.RawMessage   `json:"descriptor"`
}

// State returns the KitState of the composition, with an empty phase. It
// fails with ReasonTooLarge when the state is larger than MaxStateBytes.
func (c *Composition) State() (*KitState, error) {
	desc, err := json.Marshal(c.Descriptor)
	if err != nil {
		return nil, errorf(ReasonInvalid, "cannot encode the composed descriptor")
	}
	s := &KitState{
		Version:    StateVersion,
		Refs:       slices.Clone(c.Refs),
		LockJSON:   bytes.Clone(c.LockJSON),
		Descriptor: desc,
		Selections: slices.Clone(c.Selections),
		Surface:    c.Surface,
		Rejected:   slices.Clone(c.Rejected),
		WorkingDir: c.WorkingDir,
	}
	for _, u := range c.Kits {
		d, err := json.Marshal(u.Descriptor)
		if err != nil {
			return nil, errorf(ReasonInvalid, "cannot encode the descriptor of kit %q", u.Reference)
		}
		s.Kits = append(s.Kits, StateKit{Reference: u.Reference, Digest: u.Digest, Image: u.Image, Args: u.Args, Env: u.Env, Descriptor: d})
	}
	if _, err := s.Marshal(); err != nil {
		return nil, err
	}
	return s, nil
}

// Marshal returns the state as JSON. It fails with ReasonTooLarge when the
// JSON is larger than MaxStateBytes.
func (s *KitState) Marshal() ([]byte, error) {
	data, err := json.Marshal(s)
	if err != nil {
		return nil, errorf(ReasonInvalid, "cannot encode the kit state")
	}
	if len(data) > MaxStateBytes {
		return nil, errorf(ReasonTooLarge, "the kit state is %d bytes; the limit is %d", len(data), MaxStateBytes)
	}
	return data, nil
}

// ParseState reads a KitState from JSON and checks it: the size, the
// version, the references, the lock, the phase, and that the kits match
// the lock. Restore decodes the descriptors.
func ParseState(data []byte) (*KitState, error) {
	if len(data) > MaxStateBytes {
		return nil, errorf(ReasonTooLarge, "the kit state is %d bytes; the limit is %d", len(data), MaxStateBytes)
	}
	var s KitState
	if err := decodeStrict(data, &s); err != nil {
		return nil, errorf(ReasonInvalid, "the kit state: %v", err)
	}
	if err := s.check(); err != nil {
		return nil, err
	}
	return &s, nil
}

// check checks the fields that do not need a decode of a descriptor.
func (s *KitState) check() error {
	if s.Version != StateVersion {
		return errorf(ReasonInvalid, "the kit state has version %d; this daemon reads version %d", s.Version, StateVersion)
	}
	switch s.Phase {
	case "", PhaseInstall, PhaseRuntime:
	default:
		return errorf(ReasonInvalid, "the kit state has an unknown phase %q", s.Phase)
	}
	if s.SandboxID != "" && !sandboxID.MatchString(s.SandboxID) {
		return errorf(ReasonInvalid, "the kit state has an invalid sandbox ID %q", s.SandboxID)
	}
	norm, err := NormaliseRefArgs(s.Refs)
	if err != nil {
		return err
	}
	for i := range norm {
		if norm[i].Ref != s.Refs[i].Ref {
			return errorf(ReasonInvalid, "the kit state has a reference that is not normalised: %q", s.Refs[i].Ref)
		}
	}
	lock, err := resolve.ParseLock(s.LockJSON)
	if err != nil {
		return wrapError(ReasonInvalid, err, nil)
	}
	if len(s.Kits) == 0 || len(s.Kits) > MaxKits || len(s.Kits) != len(lock.Kits) || len(s.Kits) != len(s.Refs) {
		return errorf(ReasonInvalid, "the kit state has %d kits, its lock %d and its references %d", len(s.Kits), len(lock.Kits), len(s.Refs))
	}
	if len(s.Selections) > len(s.Kits) {
		return errorf(ReasonInvalid, "the kit state has more selection records than kits")
	}
	if len(s.Rejected) > MaxRejects {
		return errorf(ReasonInvalid, "the kit state turns off more than %d capability types", MaxRejects)
	}
	for _, t := range s.Rejected {
		if _, err := FullType(t); err != nil {
			return err
		}
	}
	refs := make(map[string]bool, len(s.Refs))
	for _, r := range s.Refs {
		refs[r.Ref] = true
	}
	locked := make(map[string]string, len(lock.Kits))
	for _, k := range lock.Kits {
		locked[k.Reference] = k.Digest
	}
	seen := make(map[string]bool, len(s.Kits))
	for _, k := range s.Kits {
		d, ok := locked[k.Reference]
		if !ok || !refs[k.Reference] || seen[k.Reference] || d != k.Digest {
			return errorf(ReasonInvalid, "the kit %q of the kit state does not match its lock", k.Reference)
		}
		seen[k.Reference] = true
		if err := checkArgs(k.Reference, k.Args); err != nil {
			return err
		}
		if noJSON(k.Descriptor) {
			return errorf(ReasonInvalid, "the kit %q of the kit state has no descriptor", k.Reference)
		}
	}
	if noJSON(s.Descriptor) {
		return errorf(ReasonInvalid, "the kit state has no composed descriptor")
	}
	return nil
}

// Restore makes a Composition from the state, without a load and without a
// new selection. The Composition has no Image and no Environment. Restore
// checks that the descriptors are valid and that the kits give the lock
// again: the same references, digests, order and arguments. It also checks
// that no descriptor asks for more than the lock and the surface grant.
func (s *KitState) Restore() (*Composition, error) {
	if err := s.check(); err != nil {
		return nil, err
	}
	// The descriptors hold the expanded argument values, and a library
	// error can repeat them.
	private := s.privateValues()
	merged, err := decodeStored(s.Descriptor)
	if err != nil {
		return nil, errorf(ReasonInvalid, "the composed descriptor of the kit state: %v", err)
	}
	if _, err := spec.ValidateEffective(s.Descriptor, merged); err != nil {
		return nil, wrapError(ReasonInvalid, fmt.Errorf("the composed descriptor of the kit state: %w", err), private)
	}
	units := make([]*resolve.Unit, 0, len(s.Kits))
	env := map[string]string{}
	for _, k := range s.Kits {
		d, err := decodeStored(k.Descriptor)
		if err != nil {
			return nil, errorf(ReasonInvalid, "the descriptor of kit %q in the kit state: %v", k.Reference, err)
		}
		for name, v := range k.Env {
			if old, ok := env[name]; ok && old != v {
				return nil, errorf(ReasonInvalid, "two kits of the kit state export different values for %s", name)
			}
			env[name] = v
		}
		units = append(units, &resolve.Unit{
			Reference:  k.Reference,
			Digest:     k.Digest,
			Image:      k.Image,
			Descriptor: d,
			Args:       maps.Clone(k.Args),
			Env:        maps.Clone(k.Env),
		})
	}
	resolution, err := resolve.Resolve(units)
	if err != nil {
		return nil, wrapError(ReasonInvalid, err, private)
	}
	lock, err := resolve.ParseLock(s.LockJSON)
	if err != nil {
		return nil, wrapError(ReasonInvalid, err, private)
	}
	if err := lock.VerifyRecreate(resolution); err != nil {
		return nil, wrapError(ReasonInvalid, err, private)
	}
	for i, k := range resolution.Ordered() {
		if !maps.Equal(k.Args, lock.Kits[i].Args) {
			return nil, errorf(ReasonInvalid, "the arguments of kit %q in the kit state do not match its lock", k.Reference)
		}
	}
	if w := lock.Gate(resolution); len(w) > 0 {
		return nil, errorf(ReasonInvalid, "the kits of the kit state ask for %d permissions that their lock does not record", len(w))
	}
	if err := checkLifecycle(merged); err != nil {
		return nil, wrapError(ReasonInvalid, err, private)
	}
	if w := spec.DiffWidenings(s.Surface, SurfaceOf(merged)); len(w) > 0 {
		return nil, errorf(ReasonInvalid, "the composed descriptor of the kit state asks for %d permissions that its surface does not record", len(w))
	}
	lockJSON, err := lock.Marshal()
	if err != nil {
		return nil, errorf(ReasonInvalid, "cannot encode the lock of the kit state")
	}
	if len(env) == 0 {
		env = nil
	}
	return &Composition{
		Refs:         slices.Clone(s.Refs),
		Kits:         units,
		Descriptor:   merged,
		Selections:   slices.Clone(s.Selections),
		Lock:         lock,
		LockJSON:     lockJSON,
		Surface:      s.Surface,
		ContainerEnv: env,
		WorkingDir:   s.WorkingDir,
		Rejected:     slices.Clone(s.Rejected),
	}, nil
}

// privateValues returns the argument values and the argument exports of
// the state, so that errors can remove them.
func (s *KitState) privateValues() []string {
	out := argValues(s.Refs)
	for _, k := range s.Kits {
		for _, v := range k.Args {
			out = append(out, v)
		}
		for _, v := range k.Env {
			out = append(out, v)
		}
	}
	return out
}

// decodeStored decodes a descriptor that Sandpit encoded. Unknown fields
// are errors, as in spec.Decode.
func decodeStored(raw []byte) (*spec.Descriptor, error) {
	if len(raw) > MaxStateBytes {
		return nil, errors.New("the descriptor is too large")
	}
	var d spec.Descriptor
	if err := decodeStrict(raw, &d); err != nil {
		return nil, err
	}
	if d.SchemaVersion != spec.SchemaVersion {
		return nil, fmt.Errorf("the descriptor has schemaVersion %q", d.SchemaVersion)
	}
	if d.Kind != spec.KindWorkload && d.Kind != spec.KindMixin {
		return nil, fmt.Errorf("the descriptor has the kind %q", d.Kind)
	}
	return &d, nil
}

// decodeStrict decodes one JSON value from data into v. Unknown fields and
// data after the value are errors. The error does not repeat the data.
func decodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return errors.New("the JSON is not valid or has an unknown field")
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("there is data after the JSON value")
	}
	return nil
}

// noJSON reports whether raw is empty or the JSON value null.
func noJSON(raw json.RawMessage) bool {
	return len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null"
}
