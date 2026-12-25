package kits

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/docker/sandbox-kit-spec/v3/assemble"
	"github.com/docker/sandbox-kit-spec/v3/fetch"
	"github.com/docker/sandbox-kit-spec/v3/resolve"
	"github.com/docker/sandbox-kit-spec/v3/spec"
)

// ComposeOptions configures Compose.
type ComposeOptions struct {
	// Source gives the kits. It is required.
	Source Source
	// Selector decides the capability requests. Nil means
	// NewSelector(nil): the claimed types, and no type turned off.
	Selector *Selector
	// Env adds or replaces environment variables of the container, after
	// the image defaults and the argument exports. The values can be
	// private: no error repeats them.
	Env map[string]string
	// WorkingDir replaces the working folder of the workload when it is
	// not empty. It must be an absolute guest path.
	WorkingDir string
	// VerifyLayers reads each layer of each kit through the Source and
	// checks the digests, the safe extraction, the limits of Inventory and
	// the file collisions between kits. Without it, Compose reads only
	// metadata: use that to show the surface before a pull completes.
	VerifyLayers bool
	// OnProgress receives the progress of the stages. It must return
	// quickly. Nil means no progress.
	OnProgress func(fetch.Progress)
}

// Composition is a resolved set of kits: the composed image, the selected
// declarations, the lock and the permission surface.
type Composition struct {
	// Refs are the normalised references and the arguments, in the order
	// of the request.
	Refs []RefArgs
	// Image is the composed image configuration and its layers. It is nil
	// in a Composition that KitState.Restore made.
	Image *assemble.Image
	// Kits are the selected contributions of the kits in the order of the
	// dependency graph: each provider before the kits that need it. Each
	// has its reference, pinned digest, image, arguments, argument
	// exports and the expanded, selected descriptor.
	Kits []*resolve.Unit
	// Descriptor is the composed descriptor with the selected
	// capabilities. The capability handlers apply it.
	Descriptor *spec.Descriptor
	// Selections are the selection records of each kit, in the order of
	// Kits. Their text comes from the kits, so it is untrusted.
	Selections []Selection
	// Lock records the kits, their digests, arguments and surfaces, with
	// the workload first. A recreate compares a new resolution with it.
	// It holds the argument values, which can be private: do not log it.
	Lock *resolve.Lock
	// LockJSON is Lock as stable JSON text. It holds the argument values
	// too.
	LockJSON []byte
	// Surface is the permission surface of Descriptor (SurfaceOf). A
	// grant covers it.
	Surface spec.Surface
	// Environment is the environment of the container: the image
	// defaults, the argument exports and ComposeOptions.Env. Nil in a
	// Composition that KitState.Restore made.
	Environment map[string]string
	// ContainerEnv are the argument exports of all kits.
	ContainerEnv map[string]string
	// WorkingDir is the working folder of the workload.
	WorkingDir string
	// Rejected are the capability types that the user turned off, in
	// short form.
	Rejected []string
	// Warnings are advisory findings, cleaned.
	Warnings []string
}

// Selection is the selection record of one kit: which capability requests
// Sandpit applies, and which it skips and why.
type Selection struct {
	// Reference is the normalised reference of the kit.
	Reference string `json:"reference"`
	// Selected are the selected entries and groups.
	Selected []spec.SelectionRecord `json:"selected,omitempty"`
	// Skipped are the optional entries and groups that Sandpit skips.
	Skipped []spec.SelectionRecord `json:"skipped,omitempty"`
	// Types are the capability types of the members of the records, in
	// short form, by the path of the member. A state of an older daemon
	// has no types.
	Types map[string]string `json:"types,omitempty"`
}

// MemberTypes returns the capability types of the members of the record
// rec, in the order of the members and each type one time. It returns
// none for a state of an older daemon.
func (s Selection) MemberTypes(rec spec.SelectionRecord) []string {
	var out []string
	for _, m := range rec.Members {
		if t := s.Types[m]; t != "" && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}

// Tag returns the local tag of the composed image. It comes from the lock,
// so two sandboxes with the same lock share one image.
func (c *Composition) Tag() string {
	return assemble.Tag(c.LockJSON)
}

// Compose loads the kits of refs from o.Source, selects their capability
// requests with o.Selector, and composes the image and the descriptor. It
// refuses a kit folder, a published set, a required capability type that
// is not claimed (ReasonCapabilityUnsupported, with the types), a required
// type that the user turned off, and each kit that breaks a limit. Each
// error is an *Error, or the error of ctx when ctx ends.
func Compose(ctx context.Context, refs []RefArgs, o ComposeOptions) (*Composition, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	norm, err := NormaliseRefArgs(refs)
	if err != nil {
		return nil, err
	}
	if o.Source == nil {
		return nil, errorf(ReasonInvalid, "no source of kits")
	}
	sel := o.Selector
	if sel == nil {
		if sel, err = NewSelector(nil); err != nil {
			return nil, err
		}
	}
	private := argValues(norm)
	for _, v := range o.Env {
		private = append(private, v)
	}
	requests := make([]fetch.Request, len(norm))
	for i, r := range norm {
		requests[i] = fetch.Request{Reference: r.Ref, Args: maps.Clone(r.Args)}
	}
	var wd *string
	if o.WorkingDir != "" {
		w := o.WorkingDir
		wd = &w
	}
	var refused refusals
	opts := fetch.Options{
		Loader:             newLoader(o.Source, &budget{}),
		CapabilitySelector: refused.wrap(sel),
		Overrides:          fetch.Overrides{Env: maps.Clone(o.Env), WorkingDir: wd},
		OnProgress:         o.OnProgress,
	}
	if o.VerifyLayers {
		opts.LayerValidator = fetch.LayerValidatorWithLimits(Inventory)
	}
	result, err := fetch.Assemble(ctx, requests, opts)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, composeError(err, &refused, private)
	}
	c, err := newComposition(norm, result, sel, refused.memberTypes())
	if err != nil {
		return nil, wrapError(ReasonInvalid, err, private)
	}
	if err := checkLifecycle(c.Descriptor); err != nil {
		return nil, wrapError(ReasonInvalid, err, private)
	}
	return c, nil
}

// checkLifecycle checks the lifecycle@1 requests of the composed
// descriptor d against MaxHooks, MaxFiles and MaxFileBytes, so that a
// composition that the guest cannot apply fails here with
// ReasonTooLarge.
func checkLifecycle(d *spec.Descriptor) error {
	if d == nil {
		return nil
	}
	hooks, files := 0, 0
	var check func(caps []spec.Capability) error
	check = func(caps []spec.Capability) error {
		for _, c := range caps {
			if c.Group != nil {
				if err := check(c.Group.Capabilities); err != nil {
					return err
				}
				continue
			}
			if c.Type != spec.CapabilityLifecycle {
				continue
			}
			var l spec.Lifecycle
			if err := spec.DecodeCapabilityConfig(c, &l); err != nil {
				return err
			}
			hooks += len(l.Install) + len(l.Startup)
			files += len(l.Files)
			for _, f := range l.Files {
				if len(f.Content) > MaxFileBytes {
					// The path can hold an argument value: leave it out.
					return errorf(ReasonTooLarge, "a lifecycle file of the kits has %d bytes; the limit is %d", len(f.Content), MaxFileBytes)
				}
			}
		}
		return nil
	}
	if err := check(d.Capabilities); err != nil {
		return err
	}
	if hooks > MaxHooks {
		return errorf(ReasonTooLarge, "the kits have %d install and startup hooks; the limit is %d", hooks, MaxHooks)
	}
	if files > MaxFiles {
		return errorf(ReasonTooLarge, "the kits have %d lifecycle files; the limit is %d", files, MaxFiles)
	}
	return nil
}

// composeError turns an error of the library into an *Error.
func composeError(err error, refused *refusals, private []string) error {
	unsupported, rejected := refused.result()
	var argErr *spec.ArgValueError
	switch {
	case len(unsupported) > 0:
		return &Error{
			Reason:  ReasonCapabilityUnsupported,
			Message: cleanText(fmt.Sprintf("the kits need capability types that Sandpit does not support: %s", refused.places(true, unsupported)), maxErrText),
			Types:   unsupported,
			err:     err,
		}
	case len(rejected) > 0:
		return &Error{
			Reason:  ReasonInvalid,
			Message: cleanText(fmt.Sprintf("the kits need these capability types, so you cannot turn them off: %s", refused.places(false, rejected)), maxErrText),
			err:     err,
		}
	case errors.As(err, &argErr):
		// The library repeats the value. Make a new message without it.
		return &Error{
			Reason:  ReasonInvalid,
			Message: cleanText(fmt.Sprintf("the value of the kit argument %q is not one that the kit accepts (see its enum or pattern)", argErr.Name), maxErrText),
			err:     err,
		}
	case errors.Is(err, spec.ErrDescriptorTooLarge):
		return wrapError(ReasonTooLarge, err, private)
	case strings.Contains(err.Error(), "assembly inventory exceeds"):
		return wrapError(ReasonTooLarge, err, private)
	}
	return wrapError(ReasonInvalid, err, private)
}

// newComposition makes a Composition from the result of fetch.Assemble.
// types are the capability types of the requests of each kit, by the
// reference and the path (refusals.memberTypes).
func newComposition(refs []RefArgs, result *fetch.Result, sel *Selector, types map[string]map[string]string) (*Composition, error) {
	res := result.Resolved
	if res == nil || res.Descriptor == nil {
		return nil, errors.New("the library gave no composed descriptor")
	}
	resolution, err := resolve.Resolve(res.Kits)
	if err != nil {
		return nil, err
	}
	lock := resolve.LockFrom(resolution)
	lockJSON, err := lock.Marshal()
	if err != nil {
		return nil, err
	}
	c := &Composition{
		Refs:         refs,
		Image:        result.Image,
		Kits:         res.Kits,
		Descriptor:   res.Descriptor,
		Lock:         lock,
		LockJSON:     lockJSON,
		Surface:      SurfaceOf(res.Descriptor),
		Environment:  result.Environment,
		ContainerEnv: res.ContainerEnv,
		WorkingDir:   result.WorkingDir,
		Rejected:     sel.Rejected(),
	}
	for _, s := range res.Selections {
		c.Selections = append(c.Selections, Selection{Reference: s.Reference, Selected: s.Selection.Selected, Skipped: s.Selection.Skipped, Types: types[s.Reference]})
		if n := len(s.PublishedBytes); n > WarnDescriptorBytes {
			c.Warnings = append(c.Warnings, cleanText(fmt.Sprintf("the descriptor of kit %q is %d bytes; the advisory limit is %d", s.Reference, n, WarnDescriptorBytes), maxErrText))
		}
	}
	for _, w := range res.Warnings {
		c.Warnings = append(c.Warnings, cleanText(w, maxErrText))
	}
	return c, nil
}

// CredentialTargetSeparator separates the service and the host of a
// credential target in a permission surface: "SERVICE -> HOST".
const CredentialTargetSeparator = " -> "

// SurfaceOf returns the permission surface of the descriptor d: the
// surface of the library (spec.SurfaceOf), and the targets of each
// credential@1 request (CredentialTargets) in the credential list of each
// phase of the request.
//
// The surface of the library has only the service of a credential. A
// kit could then send an approved secret to a new host with no new
// approval: a new inject domain, resource host or token endpoint would
// not be a widening. With the targets, a grant or a kit state covers a
// credential only with the hosts that get its value.
func SurfaceOf(d *spec.Descriptor) spec.Surface {
	s := spec.SurfaceOf(d)
	for _, n := range spec.DeclaredCapabilities(d.Capabilities) {
		if n.Type != spec.CapabilityCredential {
			continue
		}
		var c spec.Credential
		if err := spec.DecodeCapabilityConfig(n, &c); err != nil {
			// The library surface has the request as a service entry
			// with the digest of its config.
			continue
		}
		targets := CredentialTargets(c)
		for _, ph := range c.Phase {
			// The library puts each phase other than install into the
			// runtime list.
			if ph == PhaseInstall {
				s.CredentialsInstall = append(s.CredentialsInstall, targets...)
			} else {
				s.CredentialsRuntime = append(s.CredentialsRuntime, targets...)
			}
		}
	}
	s.CredentialsInstall = sortedSet(s.CredentialsInstall)
	s.CredentialsRuntime = sortedSet(s.CredentialsRuntime)
	return s
}

// CredentialTargets returns the targets of the credential c: one entry
// "SERVICE -> HOST" for each host that the gateway sends the value of the
// credential to. These are the inject domains of the apiKey, the resource
// hosts of the oauth form and the host of its token endpoint, in lower
// case, sorted and each one time. A credential that sends its value to no
// host has no target.
func CredentialTargets(c spec.Credential) []string {
	var hosts []string
	if k := c.APIKey; k != nil {
		for _, inj := range k.Inject {
			hosts = append(hosts, inj.Domain)
		}
	}
	if o := c.OAuth; o != nil {
		hosts = append(hosts, o.ResourceHosts...)
		if o.TokenEndpoint != nil {
			hosts = append(hosts, o.TokenEndpoint.Host)
		}
	}
	out := make([]string, 0, len(hosts))
	for _, h := range hosts {
		out = append(out, c.Service+CredentialTargetSeparator+strings.ToLower(h))
	}
	return sortedSet(out)
}

// sortedSet sorts l and removes the duplicates. An empty list is nil, as
// in a surface of the library.
func sortedSet(l []string) []string {
	if len(l) == 0 {
		return nil
	}
	slices.Sort(l)
	return slices.Compact(l)
}
