// Command basedigests prints the digests of the published base templates,
// for the pin of a release build. "make base-digests" runs it.
//
// The output is one line, the value of the variable defaultBaseDigests of
// the package templates: a comma-separated list of NAME/ARCH=DIGEST, with
// the digest of the image for each platform. release.yml checks the
// signatures of these images, and gives the line to each build with
// -ldflags -X.
//
// Usage:
//
//	go run ./internal/templates/basedigests [-allow-missing]
//
// With -allow-missing, a base template that the registry does not have is
// not an error: the command writes a warning, and prints an empty line. A
// build with no digests has no pins, so it uses the images that the tags
// name.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"

	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// timeout is the limit for all the requests. The command reads only
// manifests and image configurations.
const timeout = 5 * time.Minute

// archs are the architectures that a release pins.
var archs = []string{"amd64", "arm64"}

// errMissing says that the registry does not have a base template.
var errMissing = errors.New("the registry does not have the image")

func main() {
	allowMissing := flag.Bool("allow-missing", false, "print an empty line when the registry does not have a base template")
	flag.Parse()
	if flag.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "basedigests: the command has no arguments")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, *allowMissing, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "basedigests: "+err.Error())
		os.Exit(1)
	}
}

func run(ctx context.Context, allowMissing bool, out, warn io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	v, err := digests(ctx, officialtemplates.Bases())
	if errors.Is(err, errMissing) && allowMissing {
		fmt.Fprintf(warn, "basedigests: warning: %v: the build gets no pinned base templates\n", err)
		v, err = "", nil
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, v)
	return err
}

// digests returns the digests of the base templates bases, in the format of
// defaultBaseDigests.
func digests(ctx context.Context, bases []officialtemplates.BaseTemplate) (string, error) {
	var out []string
	// lower has the layers of the base template before, by architecture.
	lower := map[string][]v1.Hash{}
	for _, b := range bases {
		idx, err := index(ctx, b.Ref)
		if err != nil {
			return "", fmt.Errorf("%s: %w", b.Ref, err)
		}
		for _, arch := range archs {
			d, layers, err := platformImage(idx, arch, b.Name)
			if err != nil {
				return "", fmt.Errorf("%s: %w", b.Ref, err)
			}
			// Images of two builds do not share their layers. A user who
			// changes from one base template to another one then downloads
			// all of it.
			if low := lower[arch]; len(layers) < len(low) || !slices.Equal(low, layers[:len(low)]) {
				return "", fmt.Errorf("%s for linux/%s does not have the layers of the base template before it: the images are not from one build; run the workflow templates.yml again", b.Ref, arch)
			}
			lower[arch] = layers
			out = append(out, b.Name+"/"+arch+"="+d.String())
		}
	}
	return strings.Join(out, ","), nil
}

func index(ctx context.Context, ref string) (v1.ImageIndex, error) {
	r, err := name.ParseReference(ref)
	if err != nil {
		return nil, err
	}
	idx, err := remote.Index(r, remote.WithContext(ctx), remote.WithAuthFromKeychain(authn.DefaultKeychain), remote.WithUserAgent("sandpit"))
	var te *transport.Error
	if errors.As(err, &te) && te.StatusCode == http.StatusNotFound {
		return nil, errMissing
	}
	return idx, err
}

// platformImage returns the digest and the layers of the image for
// linux/arch in idx. The image must have the label of the base template base.
func platformImage(idx v1.ImageIndex, arch, base string) (v1.Hash, []v1.Hash, error) {
	im, err := idx.IndexManifest()
	if err != nil {
		return v1.Hash{}, nil, err
	}
	i := slices.IndexFunc(im.Manifests, func(d v1.Descriptor) bool {
		return d.Platform != nil && d.Platform.OS == "linux" && d.Platform.Architecture == arch
	})
	if i < 0 {
		return v1.Hash{}, nil, fmt.Errorf("the index has no image for linux/%s", arch)
	}
	d := im.Manifests[i].Digest
	img, err := idx.Image(d)
	if err != nil {
		return v1.Hash{}, nil, err
	}
	cfg, err := img.ConfigFile()
	if err != nil {
		return v1.Hash{}, nil, err
	}
	if got := cfg.Config.Labels[officialtemplates.LabelBase]; got != base {
		return v1.Hash{}, nil, fmt.Errorf("the image for linux/%s has the label %s=%q, not %q", arch, officialtemplates.LabelBase, got, base)
	}
	m, err := img.Manifest()
	if err != nil {
		return v1.Hash{}, nil, err
	}
	layers := make([]v1.Hash, len(m.Layers))
	for i, l := range m.Layers {
		layers[i] = l.Digest
	}
	return d, layers, nil
}
