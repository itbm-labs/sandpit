package sandbox

import (
	"context"
	"errors"
	"strings"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/itbm-labs/sandpit/internal/agentdef"
	"github.com/itbm-labs/sandpit/internal/signing"
	"github.com/itbm-labs/sandpit/internal/signing/imagesig"
	"github.com/itbm-labs/sandpit/internal/templates"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// The signature rules for kits and templates (package signing).
//
// The rules come from the settings (signatures) and from the organisation
// policy (signatures), and an image must obey both. The store checks the
// signatures at each pull from a registry, and keeps the IDs of the keys. A
// create compares them with the rules again: so a rule also counts for an image
// that was on the host before, and for one that a tar stream, a build or a save
// put there under the name of a signed image.
//
// The base templates of Sandpit are not in the rules: Sandpit pins them by
// digest. The daemon makes the official agent templates on the host. For a
// template on another base image, the rules count for the base image: the store
// checks it when it makes the template.

// signatureNeeds returns the signatures that the image ref needs. An official
// agent template needs none itself (checkSigned).
func (m *manager) signatureNeeds(ref string) []signing.Need {
	if _, _, ok := officialtemplates.ParseRef(ref); ok || basePin(ref) != "" {
		return nil
	}
	needs := signing.Needs(m.settings().Signatures, ref)
	if oc := m.orgConstraints(); oc != nil {
		needs = append(needs, signing.Needs(oc.Signatures, ref)...)
	}
	return needs
}

// checkPullSignature is the templates.SignatureCheck of the store.
func (m *manager) checkPullSignature(ctx context.Context, ref, digest string, known []string) ([]string, error) {
	needs := m.signatureNeeds(ref)
	if signing.Met(needs, known) {
		return nil, nil
	}
	r, err := name.ParseReference(ref)
	if err != nil {
		return nil, err
	}
	if r.Context().RegistryStr() == officialtemplates.Registry {
		return nil, errUnsigned(ref) // The host made this image. No registry has it.
	}
	opts := []remote.Option{remote.WithAuthFromKeychain(authn.DefaultKeychain), remote.WithUserAgent("sandpit")}
	if m.transport != nil {
		// The same proxy and the same certificates as the pull.
		opts = append(opts, remote.WithTransport(m.transport))
	}
	signed, err := imagesig.Check(ctx, r, digest, needs, opts...)
	if errors.Is(err, imagesig.ErrUnsigned) {
		m.log.Warn("an image has no signature of an allowed key; the pull is refused", "ref", ref, "digest", digest)
		return nil, errUnsigned(ref)
	}
	return signed, err
}

// madeHere tells if ref is a name that only the daemon gives: the template of
// an agent file (agentbuild.go), or an image with the personal setup
// (personal.go). No registry has it, and no rule can name it.
func madeHere(ref string) bool {
	_, ok := agentdef.IsBuildRef(ref)
	return ok || strings.HasPrefix(ref, personalRepo)
}

// needsSigned tells if a rule counts for the image ref, or for the base image
// of ref when it is an official agent template.
func (m *manager) needsSigned(ref string) bool {
	if _, base, ok := m.officialTemplate(ref); ok {
		ref = base
	}
	return len(m.signatureNeeds(ref)) > 0
}

// checkSigned checks the stored image t of ref against the rules of now. For an
// official agent template and an image that the daemon made (madeHere), it
// checks the base image. pullCommand is the command that pulls the image again.
func (m *manager) checkSigned(ref string, t *templates.Template, pullCommand string) *Error {
	signed := t.SignedBy
	if _, _, ok := officialtemplates.ParseRef(ref); ok {
		if ref, signed, ok = m.tpl.DerivedBase(t.Digest); !ok {
			return nil
		}
	} else if madeHere(ref) {
		if b, err := m.tpl.Get(t.Config.Labels[templates.LabelBaseDigest]); err == nil && b.Ref != "" && b.Digest != t.Digest {
			return m.checkSigned(b.Ref, b, pullCommand)
		}
	}
	if signing.Met(m.signatureNeeds(ref), signed) {
		return nil
	}
	xerr := errUnsigned(ref)
	xerr.Hint = "Pull the image again, so that Sandpit looks for a signature: " + pullCommand + " " + cleanText(ref, 256)
	return xerr
}

// errUnsigned is the error for an image that no allowed key signed.
func errUnsigned(ref string) *Error {
	return newError(CodeForbidden,
		"Ask the publisher for a signed image, or correct the key: the rules are in signatures of settings.yaml and in the organisation policy (sandpit policy org show).",
		"the signature rules need a signature for %s, and no allowed key signed it", cleanText(ref, 512))
}
