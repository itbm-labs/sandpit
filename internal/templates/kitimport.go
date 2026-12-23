package templates

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/opencontainers/go-digest"

	"github.com/itbm-labs/sandpit/internal/kits"
)

// Kit import.
//
// sandpit kit build sends the kit that it built to the daemon with a
// template import of an OCI layout. Import keeps such an image as a kit,
// not as a template, when the image has the kit descriptor annotation
// (spec.AnnotationDescriptor) on its image index or on its manifest. The
// kit then has the checks and the record of a kit pull from an OCI
// layout (PullKit), but with the references of the import in place of the
// staging folder. A Docker archive has no annotations, so it is always a
// template.

// importKit keeps the image of the OCI layout dir as a kit with the
// references names, when the image has a kit descriptor. ok is false when
// the image has no descriptor or when the layout cannot be read as a kit:
// the caller then imports a template, which reports the problems of the
// layout.
func (s *store) importKit(ctx context.Context, dir string, names []string, emit func(string)) (t *Template, ok bool, err error) {
	layoutRef := kits.PrefixLayout + dir
	st, err := kits.NewLayoutSource().Stored(ctx, layoutRef)
	if err != nil || !hasKitDescriptor(st) {
		return nil, false, nil
	}
	shown := names[0]
	emit("importing kit " + shown)
	k, err := kits.NewLoader(oneKit{st})(ctx, layoutRef)
	if err != nil {
		return nil, true, kitImportError(shown, err)
	}
	info, err := kitInfo(st.Index, st.Manifest)
	if err != nil {
		return nil, true, kitImportError(shown, err)
	}
	recDigest := st.Digest
	if st.Index != nil {
		recDigest = digest.FromBytes(st.Manifest)
	}
	rh, err := v1.NewHash(recDigest.String())
	if err != nil || !validHash(rh) {
		return nil, true, kitImportError(shown, fmt.Errorf("invalid manifest digest %q", recDigest))
	}
	unlock, err := s.lockDigest(ctx, rh.String())
	if err != nil {
		return nil, true, err
	}
	var dangling []string
	for _, name := range names {
		// The kind gives only the verb of the progress lines: the layers
		// come from a folder of this host, not from a registry.
		r := kits.Ref{Kind: kits.RefLayout, Raw: name, Image: name}
		var d []string
		t, d, err = s.storeKit(ctx, r, st, k.Manifest, info, rh, emit)
		dangling = append(dangling, d...)
		if err != nil {
			break
		}
	}
	// As in a pull: the digest lock goes first, then the records that
	// lost their last reference.
	unlock()
	s.dropDangling(dangling)
	if err != nil {
		return nil, true, kitImportError(shown, err)
	}
	emit(fmt.Sprintf("imported kit %s (%s)", shown, t.ID))
	return t, true, nil
}

// hasKitDescriptor tells if the image index or the manifest of st has the
// kit descriptor annotation.
func hasKitDescriptor(st *kits.Stored) bool {
	for _, raw := range [][]byte{st.Index, st.Manifest} {
		if len(raw) == 0 {
			continue
		}
		var v struct {
			Annotations map[string]string `json:"annotations"`
		}
		if json.Unmarshal(raw, &v) == nil && v.Annotations[spec.AnnotationDescriptor] != "" {
			return true
		}
	}
	return false
}

// kitImportError adds the reference to an error of a kit import. It keeps
// the reason of a *kits.Error, and the error of a context.
func kitImportError(ref string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var ke *kits.Error
	if errors.As(err, &ke) {
		msg := ke.Message
		if !strings.Contains(msg, ref) {
			msg = "import kit " + ref + ": " + msg
		}
		return &kits.Error{Reason: ke.Reason, Message: cleanKitText(msg, 2048), Types: ke.Types}
	}
	return fmt.Errorf("import kit %s: %w", ref, err)
}
