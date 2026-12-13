package update

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"testing"
)

// signedManifest returns a manifest with a Linux and a macOS artefact,
// signed with the key of seed 1.
func signedManifest(t testing.TB) *Manifest {
	t.Helper()
	_, priv := testKey(1)
	m := &Manifest{SchemaVersion: SchemaVersion, Version: "1.4.0", Channel: ChannelStable, Notes: "Fixes.", PublishedAt: "2026-12-01T10:00:00Z"}
	for _, a := range []Artifact{
		{URL: "https://example.com/dl/sandpit-desktop_1.4.0_linux_amd64.tar.gz", Filename: "sandpit-desktop_1.4.0_linux_amd64.tar.gz", Size: 100, Platform: "linux", Arch: "amd64"},
		{URL: "https://example.com/dl/Sandpit_1.4.0_darwin_arm64.app.zip", Filename: "Sandpit_1.4.0_darwin_arm64.app.zip", Size: 200, Platform: "darwin", Arch: "arm64"},
	} {
		sum := sha256.Sum256([]byte(a.URL))
		if err := m.SignArtifact(priv, &a, sum[:]); err != nil {
			t.Fatal(err)
		}
		m.Artifacts = append(m.Artifacts, a)
	}
	return m
}

func TestManifestRoundTrip(t *testing.T) {
	pub, _ := testKey(1)
	m := signedManifest(t)
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte(`"sandpit.signatures":{"darwin/arm64":`)) || !bytes.Contains(data, []byte(`"schemaVersion":1`)) {
		t.Errorf("manifest JSON = %s", data)
	}
	got, err := ParseManifest(data)
	if err != nil {
		t.Fatalf("ParseManifest: %v", err)
	}
	if err := got.Verify(pub); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	other, _ := testKey(2)
	if err := got.Verify(other); err == nil {
		t.Error("Verify takes another key")
	}
	if err := got.Verify(nil); err != ErrNoKey {
		t.Errorf("Verify with no key: %v", err)
	}
}

func TestManifestCheck(t *testing.T) {
	cases := []struct {
		name   string
		change func(m *Manifest)
		want   string
	}{
		{"schema", func(m *Manifest) { m.SchemaVersion = 2 }, "schema version"},
		{"version", func(m *Manifest) { m.Version = "v1.4.0" }, "semantic version"},
		{"channel", func(m *Manifest) { m.Channel = "" }, "channel"},
		{"notes", func(m *Manifest) { m.Notes = strings.Repeat("x", MaxNotes+1) }, "release notes"},
		{"time", func(m *Manifest) { m.PublishedAt = "yesterday" }, "RFC 3339"},
		{"no artefacts", func(m *Manifest) { m.Artifacts = nil }, "from 1 to"},
		{"platform", func(m *Manifest) { m.Artifacts[0].Platform = "macos" }, "platform"},
		{"arch", func(m *Manifest) { m.Artifacts[0].Arch = "x86_64" }, "architecture"},
		{"http", func(m *Manifest) { m.Artifacts[0].URL = "http://example.com/a" }, "https"},
		{"user", func(m *Manifest) { m.Artifacts[0].URL = "https://u:p@example.com/a" }, "https"},
		{"long url", func(m *Manifest) { m.Artifacts[0].URL = "https://example.com/" + strings.Repeat("a", MaxURL) }, "bytes"},
		{"no file name", func(m *Manifest) { m.Artifacts[0].Filename = "" }, "file name"},
		{"file name with a folder", func(m *Manifest) { m.Artifacts[0].Filename = "../sandpit-desktop" }, "file name"},
		{"size", func(m *Manifest) { m.Artifacts[0].Size = 0 }, "size"},
		{"large", func(m *Manifest) { m.Artifacts[0].Size = MaxArtifactSize + 1 }, "size"},
		{"algo", func(m *Manifest) { m.Artifacts[0].DigestAlgo = "sha512" }, "algorithms"},
		{"digest", func(m *Manifest) { m.Artifacts[0].Digest = "AAAA" }, "digest"},
		{"signature", func(m *Manifest) { m.Artifacts[0].Signature = "!!" }, "signature"},
		{"twice", func(m *Manifest) { m.Artifacts[1] = m.Artifacts[0] }, "two artefacts"},
		{"no statement", func(m *Manifest) { delete(m.Metadata.Signatures, "linux/amd64") }, "no release signature"},
		{"extra statement", func(m *Manifest) { m.Metadata.Signatures["windows/amd64"] = m.Metadata.Signatures["linux/amd64"] }, "does not have"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := signedManifest(t)
			c.change(m)
			data, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			_, err = ParseManifest(data)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("ParseManifest: %v, want %q", err, c.want)
			}
		})
	}
	for _, data := range []string{"", "[]", "{} {}", "nul", strings.Repeat(" ", MaxManifest+1)} {
		if _, err := ParseManifest([]byte(data)); err == nil {
			t.Errorf("ParseManifest(%.20q) takes it", data)
		}
	}
}

func TestManifestVerifyChanges(t *testing.T) {
	pub, _ := testKey(1)
	changes := []func(m *Manifest){
		func(m *Manifest) { m.Version = "1.4.1" },
		func(m *Manifest) { m.Channel = ChannelBeta },
		func(m *Manifest) { m.Notes = "Other notes." },
		func(m *Manifest) { m.Artifacts[0].Size = 101 },
		func(m *Manifest) { m.Artifacts[0].Filename = "sandpit-desktop" },
		func(m *Manifest) {
			m.Artifacts[0].Digest, m.Artifacts[1].Digest = m.Artifacts[1].Digest, m.Artifacts[0].Digest
		},
		func(m *Manifest) { m.Artifacts[0].Platform, m.Artifacts[1].Platform = "darwin", "linux" },
	}
	for i, ch := range changes {
		m := signedManifest(t)
		ch(m)
		if err := m.Verify(pub); err == nil {
			t.Errorf("change %d: Verify takes the changed manifest", i)
		}
	}
	// The URL is not signed: a mirror can serve the same files.
	m := signedManifest(t)
	m.Artifacts[0].URL = "https://mirror.example.org/a.tar.gz"
	if err := m.Verify(pub); err != nil {
		t.Errorf("Verify with another URL: %v", err)
	}
}

func FuzzParseManifest(f *testing.F) {
	data, err := json.Marshal(signedManifest(f))
	if err != nil {
		f.Fatal(err)
	}
	f.Add(data)
	f.Add([]byte(`{"schemaVersion":1,"version":"1.0.0","channel":"beta","artifacts":[{}],"metadata":{}}`))
	f.Add([]byte(`{"metadata":{"sandpit.signatures":{"linux/amd64":7}}}`))
	f.Add([]byte(`null`))
	pub, _ := testKey(1)
	f.Fuzz(func(t *testing.T, data []byte) {
		m, err := ParseManifest(data)
		if err != nil {
			return
		}
		_ = m.Verify(pub)
		// A manifest that passes the checks passes them again after a
		// round trip.
		again, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ParseManifest(again); err != nil {
			t.Fatalf("the round trip of a good manifest fails: %v\n%s", err, again)
		}
	})
}
