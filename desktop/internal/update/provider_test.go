package update

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/wailsapp/wails/v3/pkg/updater"
)

// releaseOf returns the release that the endpoint provider of Wails makes
// from the Linux artefact of m.
func releaseOf(m *Manifest) *updater.Release {
	a := m.Artifacts[0]
	d, _ := decodeB64(a.Digest)
	s, _ := decodeB64(a.Signature)
	sigs := map[string]any{}
	for k, v := range m.Metadata.Signatures {
		sigs[k] = v
	}
	return &updater.Release{
		Version:  m.Version,
		Channel:  m.Channel,
		Notes:    m.Notes,
		Artifact: updater.Artifact{Filename: a.Filename, Size: a.Size, Platform: "linux", Arch: "amd64"},
		Verification: &updater.Verification{
			DigestAlgo: a.DigestAlgo, Digest: d, SignatureAlgo: a.SignatureAlgo, Signature: s,
		},
		Metadata: map[string]any{artifactURLKey: a.URL, MetadataSignatures: sigs},
	}
}

var linuxReq = updater.CheckRequest{CurrentVersion: "1.0.0", Platform: "linux", Arch: "amd64"}

func TestCheckRelease(t *testing.T) {
	pub, _ := testKey(1)
	m := signedManifest(t)
	if err := checkRelease(pub, ChannelStable, linuxReq, releaseOf(m)); err != nil {
		t.Fatalf("checkRelease: %v", err)
	}
	cases := []struct {
		name   string
		change func(r *updater.Release)
		want   string
	}{
		{"channel", func(r *updater.Release) { r.Channel = "" }, "not for the stable channel"},
		{"version", func(r *updater.Release) { r.Version = "1.4" }, "semantic version"},
		{"notes", func(r *updater.Release) { r.Notes = strings.Repeat("n", MaxNotes+1) }, "release notes"},
		{"url", func(r *updater.Release) { r.Metadata[artifactURLKey] = "http://example.com/a" }, "https"},
		{"url type", func(r *updater.Release) { r.Metadata[artifactURLKey] = 7 }, "https"},
		{"no verification", func(r *updater.Release) { r.Verification = nil }, "no sha256 digest"},
		{"digest only", func(r *updater.Release) { r.Verification.Signature = nil }, "no sha256 digest"},
		{"sha512", func(r *updater.Release) { r.Verification.DigestAlgo = "sha512" }, "no sha256 digest"},
		{"size", func(r *updater.Release) { r.Artifact.Size = 0 }, "size"},
		{"artefact signature", func(r *updater.Release) { r.Verification.Signature[0] ^= 1 }, "artefact signature"},
		{"no signatures", func(r *updater.Release) { delete(r.Metadata, MetadataSignatures) }, "no release signature"},
		{"signatures type", func(r *updater.Release) { r.Metadata[MetadataSignatures] = []any{"x"} }, "no release signature"},
		{"signature type", func(r *updater.Release) {
			r.Metadata[MetadataSignatures] = map[string]any{"linux/amd64": 5.0}
		}, "no release signature"},
		{"other platform", func(r *updater.Release) {
			sigs := r.Metadata[MetadataSignatures].(map[string]any)
			sigs["linux/amd64"] = sigs["darwin/arm64"]
		}, "release signature"},
		{"size changed", func(r *updater.Release) { r.Artifact.Size++ }, "release signature"},
		// The Wails updater unpacks a file whose name ends with .tar.gz
		// and installs another file as it is.
		{"file name changed", func(r *updater.Release) { r.Artifact.Filename = "sandpit-desktop" }, "release signature"},
		{"no file name", func(r *updater.Release) { r.Artifact.Filename = "" }, "file name"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := releaseOf(signedManifest(t))
			c.change(r)
			err := checkRelease(pub, ChannelStable, linuxReq, r)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("checkRelease: %v, want %q", err, c.want)
			}
		})
	}
	if err := checkRelease(nil, ChannelStable, linuxReq, releaseOf(m)); !errors.Is(err, ErrNoKey) {
		t.Errorf("checkRelease with no key: %v", err)
	}
	if err := checkRelease(pub, ChannelStable, updater.CheckRequest{Platform: "windows", Arch: "amd64"}, releaseOf(m)); err == nil {
		t.Error("checkRelease takes the Linux artefact for Windows")
	}
}

func TestLimitWriter(t *testing.T) {
	var b bytes.Buffer
	w := &limitWriter{w: &b, left: 5}
	if n, err := w.Write([]byte("abc")); n != 3 || err != nil {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if _, err := w.Write([]byte("def")); !errors.Is(err, errTooLarge) || !w.over {
		t.Fatalf("Write past the limit: %v", err)
	}
	if b.String() != "abc" {
		t.Errorf("written = %q", b.String())
	}
}

func FuzzCheckRelease(f *testing.F) {
	m := signedManifest(f)
	meta, err := json.Marshal(map[string]any{
		artifactURLKey:     m.Artifacts[0].URL,
		MetadataSignatures: m.Metadata.Signatures,
	})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(m.Version, m.Channel, m.Notes, m.Artifacts[0].Filename, int64(100), meta)
	f.Add("1.0.0", "beta", "", "sandpit-desktop", int64(-1), []byte(`{"sandpit.signatures":{"linux/amd64":"AA"}}`))
	f.Add("", "", "", "", int64(0), []byte(`{"endpoint.artifact.url":{},"sandpit.signatures":null}`))
	pub, _ := testKey(1)
	base := releaseOf(m)
	f.Fuzz(func(t *testing.T, version, channel, notes, filename string, size int64, metadata []byte) {
		var md map[string]any
		if json.Unmarshal(metadata, &md) != nil {
			return
		}
		r := *base
		v := *base.Verification
		r.Verification = &v
		r.Version, r.Channel, r.Notes, r.Artifact.Filename, r.Artifact.Size, r.Metadata = version, channel, notes, filename, size, md
		err := checkRelease(pub, ChannelStable, linuxReq, &r)
		if err == nil && (r.Version != m.Version || r.Channel != ChannelStable || r.Notes != m.Notes ||
			r.Artifact.Filename != m.Artifacts[0].Filename || r.Artifact.Size != 100) {
			t.Fatalf("checkRelease takes a changed release: %+v", r)
		}
	})
}
