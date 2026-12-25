package cli

import (
	"bytes"
	"context"
	"crypto"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/spf13/cobra"

	"github.com/itbm-labs/sandpit/internal/kits"
	"github.com/itbm-labs/sandpit/internal/signing"
	"github.com/itbm-labs/sandpit/internal/signing/imagesig"
)

// sandpit kit push publishes a kit. The CLI reads the kit from an OCI layout on
// this computer, and pushes it with the registry logins of this computer. The
// daemon has no part in the push: so a client of a remote daemon does not use the
// logins of that host, and the private key of a signature stays here.

// maxSignKeyFile is the largest private key file of --key.
const maxSignKeyFile = 64 << 10

// kitPushOpts are the options of kit push.
type kitPushOpts struct {
	build kitBuildOpts
	// key is the file of the private key that signs the kit, or "".
	key string
}

// pushedKit is the result of a push, also as JSON.
type pushedKit struct {
	Ref    string `json:"ref"`
	Digest string `json:"digest"`
	// SignedBy is the fingerprint of the key of --key.
	SignedBy string `json:"signed_by,omitempty"`
}

func (a *app) kitPushCmd() *cobra.Command {
	var o kitPushOpts
	var argList []string
	cmd := &cobra.Command{
		Use:   "push [--key FILE] [--arg NAME=VALUE...] DIR|URL|oci-layout:PATH[:TAG] REF",
		Short: "Push a kit to a registry",
		Long: `Push publishes a kit as REF, for example ghcr.io/acme/lint-kit:1. Give a kit
folder or a Git URL, which push builds first (see sandpit kit build), or an
OCI layout on this computer.

Push uses the registry logins of the Docker configuration on this
computer, also when the daemon is on another host.

--key signs the kit with a private key: an OpenSSH key file or a PEM file
with no passphrase. The signature has the format of cosign, so "cosign
verify --key" accepts it. The key stays on this computer. Give the public
key to the users, for the key signatures in their settings.yaml or in the
organisation policy.`,
		Example: `  sandpit kit push ./lint ghcr.io/acme/lint-kit:1
  sandpit kit push --key ~/.ssh/kit_signing ./lint ghcr.io/acme/lint-kit:1
  sandpit kit push oci-layout:./out ghcr.io/acme/lint-kit:1`,
		Args: exactArgs(2, "a kit folder, a Git URL or an OCI layout, and a registry reference"),
		RunE: func(cmd *cobra.Command, args []string) error {
			parsed, err := parseKitBuildArgs(cmd, argList)
			if err != nil {
				return err
			}
			o.build.args = parsed
			res, err := a.pushKit(cmd, args[0], args[1], o)
			if err != nil {
				return err
			}
			switch {
			case a.jsonOut():
				return a.printJSON(res)
			case a.quiet:
				_, err = fmt.Fprintln(a.out, res.Ref+"@"+res.Digest)
				return err
			case res.SignedBy != "":
				_, err = fmt.Fprintf(a.out, "Pushed %s (%s), signed by %s.\n", res.Ref, res.Digest, res.SignedBy)
				return err
			}
			_, err = fmt.Fprintf(a.out, "Pushed %s (%s).\n", res.Ref, res.Digest)
			return err
		},
	}
	fs := cmd.Flags()
	fs.StringVar(&o.key, "key", "", "sign the kit with the private key in FILE (OpenSSH or PEM)")
	fs.StringArrayVar(&argList, "arg", nil, "build argument of the kit NAME=VALUE (repeatable)")
	fs.StringVar(&o.build.base, "base", "", baseFlagHelp)
	return cmd
}

// pushKit pushes the kit src as the reference to. It checks the reference and
// reads the key before a build, which takes long.
func (a *app) pushKit(cmd *cobra.Command, src, to string, o kitPushOpts) (*pushedKit, error) {
	norm, err := kitBuildRef(to)
	if err == nil && strings.HasPrefix(norm, "sandpit.invalid/") {
		err = errors.New("no registry has this name")
	}
	var ref name.Reference
	if err == nil {
		ref, err = name.ParseReference(norm)
	}
	if err != nil {
		return nil, usagef(cmd, "bad reference %q: %v", clean(to), err)
	}
	ctx, cancel := a.signalContext(cmd.Context())
	defer cancel()
	var signer crypto.Signer
	var key signing.Key
	if o.key != "" {
		if signer, key, err = a.signKey(ctx, o.key); err != nil {
			return nil, err
		}
	}

	var dir, tag string
	if strings.HasPrefix(src, kitLayoutPrefix) {
		if len(o.build.args) > 0 {
			return nil, usagef(cmd, "--arg is only for a kit that push builds")
		}
		abs, err := a.layoutRef(src)
		if err != nil {
			return nil, err
		}
		r, err := kits.ParseRef(abs)
		if err != nil {
			return nil, usagef(cmd, "bad OCI layout: %v", err)
		}
		dir, tag = r.Dir, r.Tag
	} else {
		from, err := a.openKitFolder(ctx, src)
		if err != nil {
			return nil, err
		}
		defer from.clean()
		tmp, err := os.MkdirTemp("", "sandpit-kit-push-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(tmp)
		b := o.build
		b.dir, b.commit, b.cache, b.tag, b.layout = from.dir, from.commit, from.cache, norm, filepath.Join(tmp, "layout")
		b.setKeepCmd(src)
		if _, err := a.buildKit(cmd, b); err != nil {
			return nil, err
		}
		dir = b.layout
	}

	kit, err := openKitLayout(dir, tag)
	if err != nil {
		return nil, &cmdError{msg: err.Error(), hint: "Make the layout with: sandpit kit build --layout OUT DIR"}
	}
	a.infof("Pushing %s...", clean(norm))
	opts := []remote.Option{remote.WithContext(ctx), remote.WithAuthFromKeychain(authn.DefaultKeychain), remote.WithUserAgent("sandpit")}
	if err := kit.push(ref, opts); err != nil {
		return nil, pushError(ctx, "push the kit", ref, err)
	}
	res := &pushedKit{Ref: norm, Digest: kit.desc.Digest.String()}
	if signer == nil {
		return res, nil
	}
	d := ref.Context().Digest(res.Digest)
	sig, err := signing.Sign(signer, d.Context().Name(), res.Digest)
	if err != nil {
		return nil, fmt.Errorf("sign the kit: %w", err)
	}
	if err := imagesig.Push(ctx, d, *sig, opts...); err != nil {
		return nil, pushError(ctx, "push the signature of the kit", ref, err)
	}
	res.SignedBy = key.ID
	return res, nil
}

// signKey reads the private key of --key. It asks for the passphrase of an SSH
// key.
func (a *app) signKey(ctx context.Context, file string) (crypto.Signer, signing.Key, error) {
	p, err := a.hostPath(file)
	if err != nil {
		return nil, signing.Key{}, err
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, signing.Key{}, &cmdError{msg: "cannot read the private key: " + clean(err.Error())}
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxSignKeyFile+1))
	if err == nil && len(data) > maxSignKeyFile {
		err = errors.New("the file is too large for a private key")
	}
	if err != nil {
		return nil, signing.Key{}, &cmdError{msg: "cannot read the private key: " + clean(err.Error())}
	}
	ask := func() ([]byte, error) {
		if !a.canAsk() {
			return nil, errors.New("the private key has a passphrase, and push cannot ask for it here; run push in a terminal")
		}
		pw, err := a.readNoEcho(ctx, fmt.Sprintf("Passphrase for %s (no echo): ", clean(filepath.Base(p))))
		return bytes.TrimRight(pw, "\r\n"), err
	}
	s, k, err := signing.ParseSigner(data, ask)
	if err != nil {
		return nil, signing.Key{}, &cmdError{msg: clean(err.Error()), hint: "Make a key for signatures with: ssh-keygen -t ed25519 -f kit_signing"}
	}
	return s, k, nil
}

// kitLayout is a kit in an OCI layout: an image, or an index of images.
type kitLayout struct {
	index v1.ImageIndex
	desc  v1.Descriptor
}

// openKitLayout finds the kit in the OCI layout dir: the entry with the name
// tag, or the only entry. An image with no kit descriptor is an error.
func openKitLayout(dir, tag string) (*kitLayout, error) {
	ii, err := layout.ImageIndexFromPath(dir)
	if err != nil {
		return nil, fmt.Errorf("%s is not a valid OCI layout", clean(dir))
	}
	im, err := ii.IndexManifest()
	if err != nil {
		return nil, fmt.Errorf("%s is not a valid OCI layout", clean(dir))
	}
	var found []v1.Descriptor
	for _, d := range im.Manifests {
		n := d.Annotations[annotationRefName]
		if tag == "" || n == tag || strings.HasSuffix(n, ":"+tag) {
			found = append(found, d)
		}
	}
	if len(found) != 1 {
		return nil, fmt.Errorf("the OCI layout %s has %d images that match; push needs one: oci-layout:PATH:TAG", clean(dir), len(found))
	}
	k := &kitLayout{index: ii, desc: found[0]}
	if ok, err := isKitEntry(ii, k.desc); err != nil {
		return nil, fmt.Errorf("the OCI layout %s is not complete: %s", clean(dir), clean(err.Error()))
	} else if !ok {
		return nil, fmt.Errorf("the image in the OCI layout %s has no kit descriptor, so it is not a kit", clean(dir))
	}
	return k, nil
}

// isKitEntry tells if the image d of ii, or an image of the index d, has a kit
// descriptor.
func isKitEntry(ii v1.ImageIndex, d v1.Descriptor) (bool, error) {
	if !d.MediaType.IsIndex() {
		img, err := ii.Image(d.Digest)
		if err != nil {
			return false, err
		}
		m, err := img.Manifest()
		if err != nil {
			return false, err
		}
		return m.Annotations[spec.AnnotationDescriptor] != "", nil
	}
	child, err := ii.ImageIndex(d.Digest)
	if err != nil {
		return false, err
	}
	im, err := child.IndexManifest()
	if err != nil {
		return false, err
	}
	for _, c := range im.Manifests {
		if c.MediaType.IsImage() {
			if ok, err := isKitEntry(child, c); ok || err != nil {
				return ok, err
			}
		}
	}
	return false, nil
}

func (k *kitLayout) push(ref name.Reference, opts []remote.Option) error {
	if k.desc.MediaType.IsIndex() {
		child, err := k.index.ImageIndex(k.desc.Digest)
		if err != nil {
			return err
		}
		return remote.WriteIndex(ref, child, opts...)
	}
	img, err := k.index.Image(k.desc.Digest)
	if err != nil {
		return err
	}
	return remote.Write(ref, img, opts...)
}

// pushError is the error of a registry request of kit push.
func pushError(ctx context.Context, what string, ref name.Reference, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	host := clean(ref.Context().RegistryStr())
	hint := "Check the reference and the network, then try again."
	var te *transport.Error
	if errors.As(err, &te) && (te.StatusCode == http.StatusUnauthorized || te.StatusCode == http.StatusForbidden) {
		hint = "Log in to the registry with an account that can push: docker login " + host
	}
	return &cmdError{msg: fmt.Sprintf("cannot %s to %s: %s", what, host, kitLine(err.Error())), hint: hint}
}
