// Package imagesig finds the signatures of a container image in its registry,
// and adds one. The rules and the keys are in package signing. The two packages
// are separate, so that a program that only reads the settings does not need the
// client of the registry.
package imagesig

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"

	"github.com/itbm-labs/sandpit/internal/signing"
)

// simpleType is the media type of the payload of a cosign signature.
const simpleType types.MediaType = "application/vnd.dev.cosign.simplesigning.v1+json"

const signatureAnnotation = "dev.cosignproject.cosign/signature"

// ErrUnsigned means that the image has no signature that the rules need.
var ErrUnsigned = errors.New("the image has no signature of an allowed key")

// Check looks in the registry for the signatures that needs asks for. ref is the
// reference of the user and digest is the image that it gave. The digest of an
// image index also counts when the index has the image: cosign signs the index
// of an image for more than one platform. Check returns the IDs of the keys that
// signed. It returns an error that matches ErrUnsigned when they are not
// enough, and another error when it cannot read the signatures.
func Check(ctx context.Context, ref name.Reference, digest string, needs []signing.Need, opts ...remote.Option) ([]string, error) {
	var keys []signing.Key
	for _, n := range needs {
		for _, k := range n {
			if !slices.ContainsFunc(keys, func(o signing.Key) bool { return o.ID == k.ID }) {
				keys = append(keys, k)
			}
		}
	}
	if len(needs) == 0 {
		return nil, nil
	}
	opts = append(slices.Clone(opts), remote.WithContext(ctx))
	repo := ref.Context()
	digests := []string{digest}
	if d, err := indexOf(ref, digest, opts); err != nil {
		return nil, err
	} else if d != "" {
		digests = append(digests, d)
	}
	var signed []string
	for _, d := range digests {
		for _, find := range []func(name.Digest, []signing.Key, []remote.Option) ([]string, error){simpleSignatures, bundleSignatures} {
			ids, err := find(repo.Digest(d), keys, opts)
			if err != nil {
				return nil, fmt.Errorf("cannot read the signatures of %s: %w", ref, err)
			}
			signed = append(signed, ids...)
			slices.Sort(signed)
			if signed = slices.Compact(signed); signing.Met(needs, signed) {
				return signed, nil
			}
		}
	}
	return nil, fmt.Errorf("%w: %s (%s)", ErrUnsigned, ref, digest)
}

// indexOf returns the digest of the image index that ref names, when the index
// has the image digest. It returns "" when ref names the image itself.
func indexOf(ref name.Reference, digest string, opts []remote.Option) (string, error) {
	hd, err := remote.Head(ref, opts...)
	if err == nil && (hd.Digest.String() == digest || !hd.MediaType.IsIndex()) {
		return "", nil
	}
	if err == nil && hd.Size > 4<<20 {
		return "", errors.New("the image index is too large")
	}
	desc, err := remote.Get(ref, opts...)
	if err != nil {
		return "", err
	}
	if desc.Digest.String() == digest || !desc.MediaType.IsIndex() {
		return "", nil
	}
	idx, err := v1.ParseIndexManifest(bytes.NewReader(desc.Manifest))
	if err != nil {
		return "", errors.New("the image index is not valid")
	}
	if !slices.ContainsFunc(idx.Manifests, func(d v1.Descriptor) bool { return d.Digest.String() == digest }) {
		// The tag moved between the pull and this call.
		return "", nil
	}
	return desc.Digest.String(), nil
}

// signatureTag returns the tag that cosign gives the signatures of an image.
func signatureTag(d name.Digest) name.Tag {
	return d.Context().Tag(strings.Replace(d.DigestStr(), ":", "-", 1) + ".sig")
}

func notFound(err error) bool {
	var te *transport.Error
	return errors.As(err, &te) && te.StatusCode == http.StatusNotFound
}

// simpleSignatures reads the signatures at the tag of cosign.
func simpleSignatures(d name.Digest, keys []signing.Key, opts []remote.Option) ([]string, error) {
	img, err := remote.Image(signatureTag(d), opts...)
	if notFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	m, err := img.Manifest()
	if err != nil {
		return nil, err
	}
	var ids []string
	for i, l := range m.Layers {
		if i == signing.MaxSignatures {
			break
		}
		if l.MediaType != simpleType || l.Size > signing.MaxPayload {
			continue
		}
		payload, err := readLayer(img, l)
		if err != nil {
			return nil, err
		}
		ids = append(ids, signing.VerifySimple(payload, l.Annotations[signatureAnnotation], d.DigestStr(), keys)...)
	}
	return ids, nil
}

// bundleSignatures reads the Sigstore bundles that refer to the image.
func bundleSignatures(d name.Digest, keys []signing.Key, opts []remote.Option) ([]string, error) {
	idx, err := remote.Referrers(d, opts...)
	if notFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	im, err := idx.IndexManifest()
	if err != nil {
		return nil, err
	}
	var ids []string
	n := 0
	for _, r := range im.Manifests {
		if !strings.HasPrefix(r.ArtifactType, signing.BundleType) {
			continue
		}
		if n++; n > signing.MaxSignatures {
			break
		}
		img, err := remote.Image(d.Context().Digest(r.Digest.String()), opts...)
		if err != nil {
			return nil, err
		}
		m, err := img.Manifest()
		if err != nil {
			return nil, err
		}
		if len(m.Layers) != 1 || m.Layers[0].Size > signing.MaxPayload || !strings.HasPrefix(string(m.Layers[0].MediaType), signing.BundleType) {
			continue
		}
		data, err := readLayer(img, m.Layers[0])
		if err != nil {
			return nil, err
		}
		ids = append(ids, signing.VerifyBundle(data, d.DigestStr(), keys)...)
	}
	return ids, nil
}

// readLayer reads a small layer. The library checks its digest.
func readLayer(img v1.Image, d v1.Descriptor) ([]byte, error) {
	l, err := img.LayerByDigest(d.Digest)
	if err != nil {
		return nil, err
	}
	rc, err := l.Compressed()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, signing.MaxPayload+1))
	if err == nil && len(b) > signing.MaxPayload {
		err = errors.New("a signature is too large")
	}
	return b, err
}

// Push adds the signature s of the image d to its repository, at the tag that
// cosign uses. The other signatures of the image stay.
func Push(ctx context.Context, d name.Digest, s signing.Signature, opts ...remote.Option) error {
	opts = append(slices.Clone(opts), remote.WithContext(ctx))
	tag := signatureTag(d)
	img, err := remote.Image(tag, opts...)
	switch {
	case notFound(err):
		img = mutate.ConfigMediaType(mutate.MediaType(empty.Image, types.OCIManifestSchema1), types.OCIConfigJSON)
	case err != nil:
		return fmt.Errorf("cannot read the signatures of %s: %w", d, err)
	}
	sig := base64.StdEncoding.EncodeToString(s.Sig)
	if m, err := img.Manifest(); err == nil && slices.ContainsFunc(m.Layers, func(l v1.Descriptor) bool { return l.Annotations[signatureAnnotation] == sig }) {
		return nil
	}
	img, err = mutate.Append(img, mutate.Addendum{Layer: static.NewLayer(s.Payload, simpleType), Annotations: map[string]string{signatureAnnotation: sig}})
	if err != nil {
		return err
	}
	return remote.Write(tag, img, opts...)
}
