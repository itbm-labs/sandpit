package move

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// manifestJSON returns the JSON of m without the checks of EncodeManifest.
func manifestJSON(t testing.TB, m *Manifest) []byte {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// withField adds the field k with the raw JSON value v to the object in
// data.
func withField(t testing.TB, data []byte, k, v string) []byte {
	t.Helper()
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil {
		t.Fatal(err)
	}
	obj[k] = json.RawMessage(v)
	b, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestParseManifestRefuses(t *testing.T) {
	type change func(m *Manifest)
	cases := []struct {
		name   string
		change change
		want   error
	}{
		{"format", func(m *Manifest) { m.Format = "sandpit-move/2" }, ErrFormat},
		{"no format", func(m *Manifest) { m.Format = "" }, ErrFormat},
		{"no daemon", func(m *Manifest) { m.Source.DaemonID = "" }, ErrFormat},
		{"no version", func(m *Manifest) { m.Source.Version = "" }, ErrFormat},
		{"no os", func(m *Manifest) { m.Source.OS = "" }, ErrFormat},
		{"no arch", func(m *Manifest) { m.Source.Arch = "" }, ErrFormat},
		{"no backend", func(m *Manifest) { m.Source.Backend = "" }, ErrFormat},
		{"no name", func(m *Manifest) { m.Sandbox.Name = "" }, ErrFormat},
		{"no agent", func(m *Manifest) { m.Sandbox.Agent = "" }, ErrFormat},
		{"no mode", func(m *Manifest) { m.Sandbox.Mode = "" }, ErrFormat},
		{"no template", func(m *Manifest) { m.Sandbox.Template.Ref = "" }, ErrFormat},
		{"mode", func(m *Manifest) { m.Sandbox.Mode = "copy" }, ErrFormat},
		{"negative cpus", func(m *Manifest) { m.Sandbox.Resources.CPUs = -1 }, ErrFormat},
		{"negative memory", func(m *Manifest) { m.Sandbox.Resources.MemoryBytes = -1 }, ErrFormat},
		{"negative disk", func(m *Manifest) { m.Sandbox.Resources.DiskBytes = -1 }, ErrFormat},
		{"mount source", func(m *Manifest) { m.Sandbox.Mounts[0].Source = "" }, ErrFormat},
		{"mount destination", func(m *Manifest) { m.Sandbox.Mounts[0].Destination = "" }, ErrFormat},
		{"host port 0", func(m *Manifest) { m.Sandbox.Ports[0].HostPort = 0 }, ErrFormat},
		{"guest port 65536", func(m *Manifest) { m.Sandbox.Ports[0].GuestPort = 65536 }, ErrFormat},
		{"udp", func(m *Manifest) { m.Sandbox.Ports[0].Protocol = "udp" }, ErrFormat},
		{"decision", func(m *Manifest) { m.Rules[0].Decision = "maybe" }, ErrFormat},
		{"kind", func(m *Manifest) { m.Rules[0].Kind = "dns" }, ErrFormat},
		{"no hosts", func(m *Manifest) { m.Rules[0].Hosts = nil }, ErrFormat},
		{"no groups", func(m *Manifest) { m.Rules[0] = Rule{Decision: "allow", Kind: "group"} }, ErrFormat},
		{"groups and hosts", func(m *Manifest) {
			m.Rules[0] = Rule{Decision: "allow", Kind: "group", Groups: []string{"rust"}, Hosts: []string{"a.com"}}
		}, ErrFormat},
		{"groups in an http rule", func(m *Manifest) { m.Rules[0].Groups = []string{"rust"} }, ErrFormat},
		{"NUL in a group", func(m *Manifest) { m.Rules[0] = Rule{Decision: "allow", Kind: "group", Groups: []string{"a\x00"}} }, ErrFormat},
		{"no disk forms", func(m *Manifest) { m.Disk.Formats = nil }, ErrFormat},
		{"disk form", func(m *Manifest) { m.Disk.Formats = []string{"qcow2"} }, ErrFormat},
		{"disk form two times", func(m *Manifest) { m.Disk.Formats = []string{DiskFormatLayer, DiskFormatLayer} }, ErrFormat},
		{"prune path", func(m *Manifest) {
			m.ReviewPrune = []guestproto.ReviewPrune{{Path: "../x", Type: guestproto.ReviewWhiteout}}
		}, ErrFormat},
		{"negative layer", func(m *Manifest) { m.Disk.LayerBytes = -1 }, ErrFormat},
		{"negative image", func(m *Manifest) { m.Disk.ImageBytes = -4096 }, ErrFormat},
		{"image without size", func(m *Manifest) { m.Disk.Formats = []string{DiskFormatImage} }, ErrFormat},
		{"image not aligned", func(m *Manifest) {
			m.Disk.Formats = []string{DiskFormatImage}
			m.Disk.ImageBytes = 4097
		}, ErrFormat},
		{"image too large", func(m *Manifest) {
			m.Disk.Formats = []string{DiskFormatImage}
			m.Disk.ImageBytes = MaxDiskBytes + ExtentAlign
		}, ErrLimit},
		{"negative template", func(m *Manifest) { m.TemplateBytes = -1 }, ErrFormat},
		{"negative review", func(m *Manifest) { m.ReviewChanges = -1 }, ErrFormat},
		{"model server without a model", func(m *Manifest) {
			m.Extensions = &Extensions{Agent: &AgentExtension{Model: &ModelServer{Provider: "ollama", BaseURL: "http://localhost:1"}}}
		}, ErrFormat},
		{"NUL in the model server", func(m *Manifest) {
			m.Extensions = &Extensions{Agent: &AgentExtension{Model: &ModelServer{Provider: "ollama", Name: "a\x00", BaseURL: "http://localhost:1"}}}
		}, ErrFormat},
		{"kit without kits", func(m *Manifest) { m.Extensions = &Extensions{Kit: &KitExtension{Lock: "{}"}} }, ErrFormat},
		{"kit without ref", func(m *Manifest) {
			m.Extensions = &Extensions{Kit: &KitExtension{Refs: []KitRef{{}}, Lock: "{}"}}
		}, ErrFormat},
		{"NUL in name", func(m *Manifest) { m.Sandbox.Name = "a\x00b" }, ErrFormat},
		{"NUL in label", func(m *Manifest) { m.Sandbox.Labels["x\x00"] = "y" }, ErrFormat},
		{"NUL in env", func(m *Manifest) { m.Sandbox.Env["X"] = "\x00" }, ErrFormat},
		{"NUL in secret name", func(m *Manifest) { m.SandboxSecrets = []string{"A\x00"} }, ErrFormat},
		{"NUL in rule path", func(m *Manifest) { m.Rules[0].Paths = []string{"/\x00"} }, ErrFormat},
		{"NUL in mount", func(m *Manifest) { m.Sandbox.Mounts[0].Destination = "/x\x00" }, ErrFormat},
		{"NUL in kit argument", func(m *Manifest) {
			m.Extensions = &Extensions{Kit: &KitExtension{Refs: []KitRef{{Ref: "k:1", Args: map[string]string{"token": "s3cr3t\x00"}}}, Lock: "{}"}}
		}, ErrFormat},
		{"NUL in kit lock", func(m *Manifest) {
			m.Extensions = &Extensions{Kit: &KitExtension{Refs: []KitRef{{Ref: "k:1"}}, Lock: `{"token":"s3cr3t` + "\x00" + `"}`}}
		}, ErrFormat},
		{"NUL in kit phase", func(m *Manifest) {
			m.Extensions = &Extensions{Kit: &KitExtension{Refs: []KitRef{{Ref: "k:1"}}, Lock: "{}", Phase: "run\x00"}}
		}, ErrFormat},
		{"NUL in rejected kit type", func(m *Manifest) {
			m.Extensions = &Extensions{Kit: &KitExtension{Refs: []KitRef{{Ref: "k:1"}}, Lock: "{}", Rejected: []string{"port@1\x00"}}}
		}, ErrFormat},
		{"too many rejected kit types", func(m *Manifest) {
			m.Extensions = &Extensions{Kit: &KitExtension{Refs: []KitRef{{Ref: "k:1"}}, Lock: "{}", Rejected: make([]string, MaxKitRejected+1)}}
		}, ErrLimit},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := testManifest(DiskFormatLayer)
			c.change(m)
			_, err := ParseManifest(manifestJSON(t, m))
			if !errors.Is(err, c.want) {
				t.Fatalf("ParseManifest: %v, want %v", err, c.want)
			}
			if strings.Contains(err.Error(), "s3cr3t") {
				t.Fatalf("the error has a secret value: %v", err)
			}
			if _, err := EncodeManifest(m); !errors.Is(err, c.want) {
				t.Fatalf("EncodeManifest: %v, want %v", err, c.want)
			}
		})
	}
}

func TestParseManifestRefusesJSON(t *testing.T) {
	good := manifestJSON(t, testManifest(DiskFormatLayer))
	noCreated := func() []byte {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(good, &obj); err != nil {
			t.Fatal(err)
		}
		var sb map[string]json.RawMessage
		if err := json.Unmarshal(obj["sandbox"], &sb); err != nil {
			t.Fatal(err)
		}
		delete(sb, "created_at")
		b, err := json.Marshal(sb)
		if err != nil {
			t.Fatal(err)
		}
		return withField(t, good, "sandbox", string(b))
	}
	cases := []struct {
		name string
		data []byte
		want error
	}{
		{"empty", nil, ErrFormat},
		{"not JSON", []byte("{"), ErrFormat},
		{"array", []byte("[]"), ErrFormat},
		{"null", []byte("null"), ErrFormat},
		{"data after", append(append([]byte{}, good...), "{}"...), ErrFormat},
		{"wrong type", withField(t, good, "format", "1"), ErrFormat},
		{"wrong type inside", withField(t, good, "disk", `{"formats":"rootfs-layer","layer_bytes":0}`), ErrFormat},
		{"extensions not an object", withField(t, good, "extensions", "[]"), ErrFormat},
		{"agent not an object", withField(t, good, "extensions", `{"agent":1}`), ErrFormat},
		{"kit not an object", withField(t, good, "extensions", `{"kit":1}`), ErrFormat},
		{"bad extension name", withField(t, good, "extensions", `{"Bad Name":{}}`), ErrFormat},
		{"long extension name", withField(t, good, "extensions", `{"`+strings.Repeat("a", 65)+`":{}}`), ErrFormat},
		{"no created_at", noCreated(), ErrFormat},
		{"bad created_at", withField(t, good, "sandbox", `{"created_at":"yesterday"}`), ErrFormat},
		{"too large", append(append([]byte{}, good[:len(good)-1]...), []byte(`,"pad":"`+strings.Repeat("x", MaxManifest)+`"}`)...), ErrLimit},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := ParseManifest(c.data)
			if !errors.Is(err, c.want) {
				t.Fatalf("ParseManifest: %v, want %v", err, c.want)
			}
			if bytes.Contains([]byte(err.Error()), []byte("claude-app")) {
				t.Fatalf("the error has data of the document: %v", err)
			}
		})
	}
}

func TestParseManifestErrorsDoNotQuoteKeys(t *testing.T) {
	good := manifestJSON(t, testManifest(DiskFormatLayer))
	sb := `{"name":"a","agent":"b","mode":"direct","template":{"ref":"x"},"resources":{},` +
		`"created_at":"2026-01-01T00:00:00Z","%s":{"TOPSECRET":1}}`
	for _, data := range [][]byte{
		withField(t, good, "sandbox", fmt.Sprintf(sb, "env")),
		withField(t, good, "sandbox", fmt.Sprintf(sb, "labels")),
		withField(t, good, "extensions", `{"kit":{"refs":[{"ref":"x","args":{"TOPSECRET":1}}],"lock":"{}"}}`),
	} {
		_, err := ParseManifest(data)
		if !errors.Is(err, ErrFormat) || strings.Contains(err.Error(), "TOPSECRET") {
			t.Fatalf("ParseManifest: %v", err)
		}
	}
}

func TestParseManifestIgnoresUnknownFields(t *testing.T) {
	m := testManifest(DiskFormatLayer, DiskFormatImage)
	data := withField(t, manifestJSON(t, m), "future", `{"x":[1,2,3]}`)
	got, err := ParseManifest(data)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := EncodeManifest(m)
	enc, err := EncodeManifest(got)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(enc, want) {
		t.Fatalf("manifest = %s, want %s", enc, want)
	}
}

func TestManifestUnknownExtensions(t *testing.T) {
	m := testManifest(DiskFormatLayer)
	data := withField(t, manifestJSON(t, m), "extensions",
		`{"zeta":{"a":1},"kit":{"refs":[{"ref":"k:1","args":{"x":"y"}}],"lock":"{}"},"alpha.v2":null}`)
	got, err := ParseManifest(data)
	if err != nil {
		t.Fatal(err)
	}
	e := got.Extensions
	if e == nil || e.Kit == nil || len(e.Kit.Refs) != 1 || e.Kit.Refs[0].Args["x"] != "y" {
		t.Fatalf("extensions = %+v", e)
	}
	if want := []string{"alpha.v2", "zeta"}; !reflect.DeepEqual(e.Unknown, want) {
		t.Fatalf("unknown = %q, want %q", e.Unknown, want)
	}
	if _, err := EncodeManifest(got); !errors.Is(err, ErrFormat) {
		t.Fatalf("EncodeManifest with unknown extensions: %v", err)
	}
	e.Unknown = nil
	if _, err := EncodeManifest(got); err != nil {
		t.Fatal(err)
	}
}

func TestManifestDefaults(t *testing.T) {
	m := testManifest(DiskFormatLayer)
	m.Sandbox.SSHAgent.Confirm = nil
	got, err := ParseManifest(manifestJSON(t, m))
	if err != nil {
		t.Fatal(err)
	}
	if got.Sandbox.SSHAgent.Confirm != nil {
		t.Fatal("confirm is set, want nil")
	}
	if !got.Disk.Has(DiskFormatLayer) || got.Disk.Has(DiskFormatImage) {
		t.Fatalf("disk forms = %q", got.Disk.Formats)
	}
	if got.Extensions != nil {
		t.Fatalf("extensions = %+v, want nil", got.Extensions)
	}
}

func TestEncodeManifestLimit(t *testing.T) {
	m := testManifest(DiskFormatLayer)
	m.Sandbox.Env["BIG"] = strings.Repeat("x", MaxManifest)
	if _, err := EncodeManifest(m); !errors.Is(err, ErrLimit) {
		t.Fatalf("EncodeManifest: %v, want ErrLimit", err)
	}
}

// TestManifestAPICompatible checks that the JSON of a manifest is the
// schema SandboxBundleManifest of the API, so that the CLI can send it as
// it is.
func TestManifestAPICompatible(t *testing.T) {
	m := testManifest(DiskFormatLayer, DiskFormatImage)
	m.Sandbox.Workspace = "/home/u/app"
	m.Sandbox.Mounts = append(m.Sandbox.Mounts, Mount{Source: "/src", Destination: "/src", ReadOnly: true, Review: true})
	m.TemplateBytes = 1234
	m.DockerData = true
	m.ReviewChanges = 3
	m.Extensions = &Extensions{Kit: &KitExtension{
		Refs:          []KitRef{{Ref: "docker.io/acme/kit:1", Args: map[string]string{"a": "b"}}},
		Lock:          `{"kits":[]}`,
		SurfaceSHA256: strings.Repeat("c", 64),
		Rejected:      []string{"port@1"},
		Phase:         "runtime",
	}, Agent: &AgentExtension{Model: &ModelServer{Provider: "ollama", Name: "coder:30b", BaseURL: "http://localhost:11434", ContextWindow: 65536}, Ask: true, FileSHA256: "0123abcd"}}
	data, err := EncodeManifest(m)
	if err != nil {
		t.Fatal(err)
	}
	var am api.SandboxBundleManifest
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&am); err != nil {
		t.Fatalf("the manifest is not a SandboxBundleManifest: %v", err)
	}
	back, err := json.Marshal(am)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseManifest(back)
	if err != nil {
		t.Fatal(err)
	}
	enc, err := EncodeManifest(got)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(enc, data) {
		t.Fatalf("after the API types:\n%s\nwant\n%s", enc, data)
	}
}
