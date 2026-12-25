package kits

import (
	"runtime"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/hosttest"
)

const testDigest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestParseRef(t *testing.T) {
	one, file := hosttest.Path("/srv/kits/one"), hosttest.Path("/home/me/kit/kit.yaml")
	for _, tc := range []struct {
		in   string
		want Ref
	}{
		{"ubuntu", Ref{Kind: RefRegistry, Raw: "ubuntu", Image: "docker.io/library/ubuntu:latest", Repository: "docker.io/library/ubuntu", Tag: "latest"}},
		{"  acme/kit:1.2.0 ", Ref{Kind: RefRegistry, Raw: "acme/kit:1.2.0", Image: "docker.io/acme/kit:1.2.0", Repository: "docker.io/acme/kit", Tag: "1.2.0"}},
		{"index.docker.io/acme/kit:1", Ref{Kind: RefRegistry, Raw: "index.docker.io/acme/kit:1", Image: "docker.io/acme/kit:1", Repository: "docker.io/acme/kit", Tag: "1"}},
		{"localhost:5000/a/b:v1", Ref{Kind: RefRegistry, Raw: "localhost:5000/a/b:v1", Image: "localhost:5000/a/b:v1", Repository: "localhost:5000/a/b", Tag: "v1"}},
		{"ghcr.io/a/b@" + testDigest, Ref{Kind: RefRegistry, Raw: "ghcr.io/a/b@" + testDigest, Image: "ghcr.io/a/b@" + testDigest, Repository: "ghcr.io/a/b", Digest: testDigest}},
		{"ghcr.io/a/b:2@" + testDigest, Ref{Kind: RefRegistry, Raw: "ghcr.io/a/b:2@" + testDigest, Image: "ghcr.io/a/b@" + testDigest, Repository: "ghcr.io/a/b", Tag: "2", Digest: testDigest}},
		{"oci-layout:" + one, Ref{Kind: RefLayout, Raw: "oci-layout:" + one, Image: "oci-layout:" + one, Dir: one}},
		{"oci-layout:" + one + " /:v2", Ref{Kind: RefLayout, Raw: "oci-layout:" + one + " /:v2", Image: "oci-layout:" + one + " :v2", Dir: one + " ", Tag: "v2"}},
		{"oci-layout:" + one + "/../one:v2", Ref{Kind: RefLayout, Raw: "oci-layout:" + one + "/../one:v2", Image: "oci-layout:" + one + ":v2", Dir: one, Tag: "v2"}},
		{"./my-kit", Ref{Kind: RefDir, Raw: "./my-kit", Dir: "my-kit"}},
		{file, Ref{Kind: RefDir, Raw: file, Dir: file}},
	} {
		got, err := ParseRef(tc.in)
		if err != nil {
			t.Errorf("ParseRef(%q): %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ParseRef(%q) = %+v, want %+v", tc.in, got, tc.want)
		}
	}
}

func TestParseRefRefused(t *testing.T) {
	for _, in := range []string{
		"",
		"   ",
		"UPPER/x",
		"a//b",
		"x:",
		"acme/kit\n:1",
		"acme/\u202ekit",
		"acme/kit@sha256:short",
		"acme/kit@sha384:" + strings.Repeat("a", 96),
		"docker-archive:/tmp/kit.tar",
		"oci-layout:relative/path",
		"oci-layout:",
		"oci-layout:/srv/kit:bad tag",
		"oci-layout:/srv/kit:",
		"oci-layout:/srv/a:b/.",
		"oci-layout:/srv/kit /",
		strings.Repeat("a", MaxRefBytes+1),
		"acme/kit:\xff",
	} {
		if r, err := ParseRef(in); err == nil {
			t.Errorf("ParseRef(%q) = %+v; want an error", in, r)
		} else {
			wantReason(t, err, ReasonInvalid)
		}
	}
}

func TestRefKindString(t *testing.T) {
	for k, want := range map[RefKind]string{RefRegistry: "registry", RefLayout: "oci-layout", RefDir: "folder", 0: "unknown"} {
		if got := k.String(); got != want {
			t.Errorf("%d.String() = %q, want %q", k, got, want)
		}
	}
}

func TestIsKitRef(t *testing.T) {
	for in, want := range map[string]bool{
		"shell":             false,
		"my-agent":          false,
		"docker-agent":      false,
		"acme/kit":          true,
		"kit:1":             true,
		"kit@" + testDigest: true,
		"./kit":             true,
		".kit":              true,
		"/abs/kit":          true,
		"oci-layout:/x":     true,
	} {
		if got := IsKitRef(in); got != want {
			t.Errorf("IsKitRef(%q) = %v, want %v", in, got, want)
		}
	}
	if runtime.GOOS == "windows" && !IsKitRef(`C:\kits\one`) {
		t.Error(`IsKitRef(C:\kits\one) = false`)
	}
}

func TestValidateRefArgs(t *testing.T) {
	ok := []RefArgs{{Ref: "acme/kit:1", Args: map[string]string{"model": "big", "_x9": ""}}}
	if err := ValidateRefArgs(ok); err != nil {
		t.Fatalf("ValidateRefArgs: %v", err)
	}
	many := map[string]string{}
	for i := range MaxArgs + 1 {
		many["a"+strings.Repeat("b", i)] = "v"
	}
	refs := make([]RefArgs, MaxKits+1)
	for i := range refs {
		refs[i] = RefArgs{Ref: "acme/kit:1"}
	}
	secret := "s3cr3t-value-123"
	for name, tc := range map[string]struct {
		refs []RefArgs
		hide string
	}{
		"none":        {refs: nil},
		"too many":    {refs: refs},
		"bad ref":     {refs: []RefArgs{{Ref: "UPPER/x"}}},
		"many args":   {refs: []RefArgs{{Ref: "acme/kit:1", Args: many}}},
		"bad name":    {refs: []RefArgs{{Ref: "acme/kit:1", Args: map[string]string{"9x": secret}}}, hide: secret},
		"dash name":   {refs: []RefArgs{{Ref: "acme/kit:1", Args: map[string]string{"a-b": secret}}}, hide: secret},
		"long value":  {refs: []RefArgs{{Ref: "acme/kit:1", Args: map[string]string{"x": strings.Repeat(secret, 300)}}}, hide: secret},
		"NUL value":   {refs: []RefArgs{{Ref: "acme/kit:1", Args: map[string]string{"x": secret + "\x00"}}}, hide: secret},
		"bad UTF-8":   {refs: []RefArgs{{Ref: "acme/kit:1", Args: map[string]string{"x": secret + "\xff"}}}, hide: secret},
		"long name":   {refs: []RefArgs{{Ref: "acme/kit:1", Args: map[string]string{strings.Repeat("a", MaxArgName+1): "v"}}}},
		"dir allowed": {refs: []RefArgs{{Ref: "./kit"}}},
	} {
		err := ValidateRefArgs(tc.refs)
		if name == "dir allowed" {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		wantReason(t, err, ReasonInvalid)
		if tc.hide != "" && strings.Contains(err.Error(), tc.hide) {
			t.Errorf("%s: the error repeats the value: %v", name, err)
		}
	}
}

func TestNormaliseRefArgs(t *testing.T) {
	in := []RefArgs{{Ref: "acme/agent:1", Args: map[string]string{"a": "1"}}, {Ref: "oci-layout:" + hosttest.Path("/srv/x") + "/../tool:v1"}}
	got, err := NormaliseRefArgs(in)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Ref != "docker.io/acme/agent:1" || got[1].Ref != "oci-layout:"+hosttest.Path("/srv/tool")+":v1" || got[0].Args["a"] != "1" || got[1].Args != nil {
		t.Fatalf("NormaliseRefArgs = %+v", got)
	}
	got[0].Args["a"] = "changed"
	if in[0].Args["a"] != "1" {
		t.Fatal("NormaliseRefArgs shares the argument map")
	}
	_, err = NormaliseRefArgs([]RefArgs{{Ref: "acme/agent:1"}, {Ref: "docker.io/acme/agent:1"}})
	wantReason(t, err, ReasonInvalid, "more than once")
	_, err = NormaliseRefArgs([]RefArgs{{Ref: "./kit"}})
	wantReason(t, err, ReasonInvalid, "sandpit kit build")
}
