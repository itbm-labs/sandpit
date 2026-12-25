package templates

import (
	"context"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/itbm-labs/sandpit/internal/registrymap"
)

// place returns the reference that a pull of ref goes to, and the options of
// its registry calls. It is ref when mirror.upstreams has no entry for the
// registry. The credentials are for the registry of the returned reference.
func (s *store) place(ctx context.Context, ref name.Reference) (name.Reference, []remote.Option, error) {
	opts := s.remoteOptions(ctx)
	if s.upstreams == nil || ref == nil {
		return ref, opts, nil
	}
	to, ok, err := s.upstreams().Reference(ref)
	if err != nil || !ok {
		return ref, opts, err
	}
	next := s.transport
	if next == nil {
		next = remote.DefaultTransport
	}
	return to, append(opts, remote.WithTransport(registrymap.HTTPS(to.Context().RegistryStr(), next))), nil
}

// placeText names the registry that gave an error, when it is not the one of
// the name that the user gave.
func placeText(from, to name.Reference) string {
	if from == nil || to == nil || from.Name() == to.Name() {
		return ""
	}
	return " from " + to.Name() + " (the setting mirror.upstreams)"
}
