// Package agentversions finds other versions of the agents of the official
// templates. The Dockerfile of a template pins the version that the Sandpit
// project tested. This package asks the vendor of an agent for the newest
// version, and for the checksums of a version, and records them: a version
// always has the checksums of its first use.
//
// The metadata comes from the npm registry, or from the download host of
// the vendor. It is data of another party, so the package checks each
// value, and only takes files that the recipe of the template knows.
package agentversions

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/itbm-labs/sandpit/internal/templates/agentlayer"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// Documents downloads the metadata of a vendor. agentlayer.Maker is one.
type Documents interface {
	Document(ctx context.Context, name, url string, hosts []string, limit int64) ([]byte, error)
}

// Source asks the vendors of the agents for versions.
type Source struct{ docs Documents }

// NewSource returns a Source that downloads the metadata with docs.
func NewSource(docs Documents) *Source { return &Source{docs: docs} }

// Reason tells why there is no answer for a version. A failed download is
// not an Error, but an *agentlayer.Error.
type Reason int

const (
	// ReasonNotFound is a version that the vendor does not have.
	ReasonNotFound Reason = iota + 1
	// ReasonUnsupported is a version that needs other files than the
	// template of this Sandpit version.
	ReasonUnsupported
	// ReasonMetadata is an answer of the vendor that is not valid.
	ReasonMetadata
	// ReasonChanged is a version whose checksum at the vendor is not the
	// one of an earlier use.
	ReasonChanged
)

// Error is the error of a version.
type Error struct {
	Reason Reason
	// Agent is the name of the agent, for example "claude". Version is
	// the version, or empty for the newest one.
	Agent   string
	Version string
	Err     error
}

func (e *Error) Unwrap() error { return e.Err }

func (e *Error) Error() string {
	what := e.Agent
	if e.Version != "" {
		what += " " + e.Version
	}
	switch e.Reason {
	case ReasonNotFound:
		return fmt.Sprintf("the vendor has no version %s of %s: %v", e.Version, e.Agent, e.Err)
	case ReasonUnsupported:
		return fmt.Sprintf("this version of Sandpit cannot make a template with %s: %v", what, e.Err)
	case ReasonChanged:
		return fmt.Sprintf("the vendor changed the files of %s: %v", what, e.Err)
	}
	return fmt.Sprintf("the metadata of %s is not valid: %v", what, e.Err)
}

func fail(r Reason, format string, args ...any) *Error {
	return &Error{Reason: r, Err: fmt.Errorf(format, args...)}
}

// vendor knows the metadata of one kind of download host.
type vendor interface {
	// latest returns the newest version.
	latest(ctx context.Context, s *Source, tp officialtemplates.Template) (string, error)
	// release returns the build arguments that belong to version. It can
	// leave out the version itself.
	release(ctx context.Context, s *Source, tp officialtemplates.Template, version string) (map[string]string, error)
}

// vendors has the vendors of the agents that are not in the npm registry.
var vendors = map[string]vendor{
	"antigravity":  antigravity{},
	"docker-agent": dockerAgent{},
	"kiro":         kiro{},
}

func vendorOf(tp officialtemplates.Template) vendor {
	if v := vendors[tp.Name]; v != nil {
		return v
	}
	return npm{}
}

// Latest asks the vendor for the newest version of the agent of tp.
func (s *Source) Latest(ctx context.Context, tp officialtemplates.Template) (string, error) {
	if tp.Fixed {
		return "", named(errFixed(tp), tp, "")
	}
	v, err := vendorOf(tp).latest(ctx, s, tp)
	if err != nil {
		return "", named(err, tp, "")
	}
	got, err := tp.ParseVersion(v)
	if err != nil {
		return "", named(fail(ReasonMetadata, "the newest version: %w", err), tp, "")
	}
	return got, nil
}

// Release asks the vendor for the checksums of a version of the agent of
// tp. version has the form of ParseVersion. known are releases of the
// template with checksums that this computer used before: a file that is
// also in one of them must have the same checksum. The pinned release is
// always known.
func (s *Source) Release(ctx context.Context, tp officialtemplates.Template, version string, known []officialtemplates.Release) (officialtemplates.Release, error) {
	none := officialtemplates.Release{}
	tp = tp.Pinned()
	arg, err := tp.VersionArg()
	if err != nil {
		return none, err
	}
	if tp.Fixed {
		return none, named(errFixed(tp), tp, version)
	}
	args, err := vendorOf(tp).release(ctx, s, tp, version)
	if err != nil {
		return none, named(err, tp, version)
	}
	args[arg] = version
	r := officialtemplates.Release{Version: version, Args: args}
	out, err := tp.With(r)
	if err != nil {
		return none, named(fail(ReasonMetadata, "%w", err), tp, version)
	}
	if err := checkKnown(tp, out, known); err != nil {
		return none, named(err, tp, version)
	}
	return r, nil
}

// errFixed is the error for a template with only one version.
func errFixed(tp officialtemplates.Template) error {
	return fail(ReasonUnsupported, "a new version of %s comes with a new version of Sandpit", tp.Agent)
}

// checkKnown checks the checksums of out against the ones of the known
// releases of tp.
func checkKnown(tp, out officialtemplates.Template, known []officialtemplates.Release) error {
	sums := map[string]string{}
	add := func(t officialtemplates.Template) error {
		pins, err := t.Pins()
		if err != nil {
			return err
		}
		for _, p := range pins {
			sums[p.URL] = p.Value
		}
		return nil
	}
	for _, r := range known {
		// A release of an older Sandpit version can have other build
		// arguments.
		if t, err := tp.With(r); err == nil {
			if err := add(t); err != nil {
				return err
			}
		}
	}
	if err := add(tp); err != nil {
		return err
	}
	pins, err := out.Pins()
	if err != nil {
		return err
	}
	for _, p := range pins {
		if want, ok := sums[p.URL]; ok && want != p.Value {
			return fail(ReasonChanged, "%s has the checksum %q, but it was %q", p.URL, p.Value, want)
		}
	}
	return nil
}

// named adds the agent and the version to err.
func named(err error, tp officialtemplates.Template, version string) error {
	var e *Error
	if errors.As(err, &e) {
		return &Error{Reason: e.Reason, Agent: tp.Agent, Version: version, Err: e.Err}
	}
	return err
}

// status returns the HTTP status of a failed download, or 0.
func status(err error) int {
	var e *agentlayer.Error
	if errors.As(err, &e) && e.Reason == agentlayer.ReasonStatus {
		return e.Status
	}
	return 0
}

// notFound changes the error of a download into a ReasonNotFound when the
// HTTP status is one of the list.
func notFound(err error, statuses ...int) error {
	got := status(err)
	for _, st := range statuses {
		if got == st {
			return &Error{Reason: ReasonNotFound, Err: err}
		}
	}
	return err
}

// each runs f for 0 to n-1 at the same time. After an error it cancels the
// other calls, and it returns the first error.
func each(ctx context.Context, n int, f func(ctx context.Context, i int) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			if err := f(ctx, i); err != nil {
				cancel(err)
			}
		})
	}
	wg.Wait()
	return context.Cause(ctx)
}
