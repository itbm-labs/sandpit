package templates

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/docker/sandbox-kit-spec/v3/spec"
	"github.com/opencontainers/go-digest"
	specs "github.com/opencontainers/image-spec/specs-go"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/itbm-labs/sandpit/internal/kits"
)

// safeKitText reports whether s has no control character, no bidi control,
// no line or paragraph separator and no bad UTF-8.
func safeKitText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029' {
			return false
		}
	}
	return true
}

// FuzzKitManifest fuzzes kitInfo, which reads the kit data of a manifest
// and an image index from a registry or a layout. The input is untrusted:
// kitInfo must not panic, it must give a *kits.Error for a bad input, and
// each text that it gives must be clean and within its limit.
func FuzzKitManifest(f *testing.F) {
	desc := func(name string, caps ...spec.Capability) string {
		b, _ := json.Marshal(&spec.Descriptor{SchemaVersion: spec.SchemaVersion, Kind: spec.KindWorkload, DisplayName: name,
			Description: "Fuzz\x00seed\u202e", Licenses: []string{"MIT", "\x1b"}, Provides: []string{"fuzz@1.0.0"}, Capabilities: caps})
		return string(b)
	}
	manifest := func(ann string, sizes ...int64) []byte {
		m := ocispec.Manifest{
			Versioned: specs.Versioned{SchemaVersion: 2},
			MediaType: ocispec.MediaTypeImageManifest,
			Config:    ocispec.Descriptor{MediaType: ocispec.MediaTypeImageConfig, Digest: digest.FromString("c"), Size: 2},
		}
		for _, n := range sizes {
			m.Layers = append(m.Layers, ocispec.Descriptor{MediaType: ocispec.MediaTypeImageLayerGzip, Digest: digest.FromString("l"), Size: n})
		}
		if ann != "" {
			m.Annotations = map[string]string{spec.AnnotationDescriptor: ann}
		}
		b, _ := json.Marshal(m)
		return b
	}
	index := func(ann string) []byte {
		idx := ocispec.Index{Versioned: specs.Versioned{SchemaVersion: 2}, MediaType: ocispec.MediaTypeImageIndex}
		if ann != "" {
			idx.Annotations = map[string]string{spec.AnnotationDescriptor: ann}
		}
		b, _ := json.Marshal(idx)
		return b
	}
	opt := spec.Capability{Type: kits.Namespace + "/port@1", Optional: true, Config: map[string]any{"name": "http", "container": 8080}}
	grp := spec.Capability{Group: &spec.CapabilityGroup{Name: "g", Optional: true, Capabilities: []spec.Capability{{Type: kits.Namespace + "/sbx@1"}}}}
	f.Add([]byte(nil), manifest(desc("Seed"), 10, 20))
	f.Add([]byte(nil), manifest(desc("Caps", opt, grp), 1))
	f.Add(index(desc("Index")), manifest(desc("Manifest"), 5))
	f.Add(index(""), manifest(desc("Manifest only"), 5))
	f.Add([]byte(nil), manifest("", 1))
	f.Add([]byte(nil), manifest(`{"schemaVersion":"3","kind":"set"}`, 1))
	f.Add([]byte(nil), manifest(desc("Big"), 1<<62, 1<<62))
	f.Add([]byte(nil), manifest(desc("Negative"), -1))
	f.Add([]byte("{"), manifest(desc("Bad index"), 1))
	f.Add([]byte("null"), []byte("null"))
	f.Add([]byte(nil), []byte(`{"annotations":{"vnd.docker.sandbox.kit.descriptor":"{\"kind\":\"mixin\"}"}}`))

	f.Fuzz(func(t *testing.T, idx, mf []byte) {
		if len(idx) == 0 {
			idx = nil
		}
		info, err := kitInfo(idx, mf)
		if err != nil {
			var ke *kits.Error
			if !errors.As(err, &ke) {
				t.Fatalf("error %v (%T) is not a *kits.Error", err, err)
			}
			if ke.Reason != kits.ReasonInvalid && ke.Reason != kits.ReasonTooLarge {
				t.Fatalf("reason %q", ke.Reason)
			}
			if !utf8.ValidString(err.Error()) {
				t.Fatalf("error %q is not valid UTF-8", err)
			}
			return
		}
		if info.Kind != spec.KindWorkload && info.Kind != spec.KindMixin {
			t.Fatalf("kind %q", info.Kind)
		}
		if info.LayerBytes < 0 {
			t.Fatalf("LayerBytes = %d", info.LayerBytes)
		}
		texts := map[string]int{
			info.DisplayName: maxKitName, info.Version: maxKitName, info.Author: maxKitName,
			info.Description: maxKitText, info.SourceURL: maxKitURL,
		}
		for _, l := range info.Licenses {
			texts[l] = maxKitName
		}
		for _, c := range info.Capabilities {
			texts[c] = maxKitName
		}
		for s, limit := range texts {
			if !safeKitText(s) {
				t.Fatalf("text %q is not clean", s)
			}
			if len(s) > limit+len("...") {
				t.Fatalf("text of %d bytes; the limit is %d", len(s), limit)
			}
			if s != strings.TrimSpace(s) {
				t.Fatalf("text %q has spaces at an end", s)
			}
		}
		if len(info.Licenses) > maxKitList || len(info.Capabilities) > maxKitTypes {
			t.Fatalf("%d licences, %d capabilities", len(info.Licenses), len(info.Capabilities))
		}
		if info.Composed || len(info.Sources) != 0 || len(info.Indexes) != 0 {
			t.Fatalf("kitInfo set store fields: %+v", info)
		}
	})
}
