package kits

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/docker/sandbox-kit-spec/v3/spec"

	"github.com/itbm-labs/sandpit/internal/templates/imageref"
)

// checkFuzzError fails when err is not safe to show.
func checkFuzzError(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return
	}
	var e *Error
	if !errors.As(err, &e) {
		t.Fatalf("error %T is not an *Error: %v", err, err)
	}
	if !plainText(err.Error()) || len(err.Error()) > maxErrText+3 {
		t.Fatalf("error text is not clean: %q", err)
	}
	switch e.Reason {
	case ReasonInvalid, ReasonTooLarge, ReasonCapabilityUnsupported:
	default:
		t.Fatalf("unknown reason %q", e.Reason)
	}
}

func FuzzParseRef(f *testing.F) {
	for _, s := range []string{
		"example.com/kits/agent:1",
		"example.com/kits/agent@sha256:" + "a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90",
		"example.com/kits/agent:1@sha256:" + "a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90",
		"alpine",
		"index.docker.io/library/alpine:3",
		"localhost:5000/kit",
		"oci-layout:/var/kits/agent:1.0",
		"oci-layout:/var/kits/agent",
		"oci-layout:/a:b/.",
		"oci-layout:/0/0/. /",
		"oci-layout:/a /:v1",
		"oci-layout:relative",
		"/home/user/kit",
		"./kit",
		"docker-archive:/x.tar",
		"",
		"Upper/Case",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		r, err := ParseRef(s)
		if err != nil {
			checkFuzzError(t, err)
			return
		}
		switch r.Kind {
		case RefDir:
			if r.Dir == "" || r.Image != "" {
				t.Fatalf("ParseRef(%q) = %+v", s, r)
			}
			if _, err := NormaliseRefArgs([]RefArgs{{Ref: s}}); err == nil {
				t.Fatalf("NormaliseRefArgs(%q) accepts a folder", s)
			}
			return
		case RefRegistry:
			// The template store keeps the kit under the same normal
			// form.
			if n, err := imageref.Normalise(r.Raw); err != nil || n != r.Image {
				t.Fatalf("ParseRef(%q).Image = %q, but the template store gives %q (%v)", s, r.Image, n, err)
			}
		case RefLayout:
		default:
			t.Fatalf("ParseRef(%q).Kind = %v", s, r.Kind)
		}
		if r.Image == "" || !plainText(r.Image) || len(r.Image) > MaxRefBytes {
			t.Fatalf("ParseRef(%q).Image = %q", s, r.Image)
		}
		// The normalised form is a fixed point.
		again, err := ParseRef(r.Image)
		if err != nil {
			t.Fatalf("ParseRef(%q) = %q, which does not parse: %v", s, r.Image, err)
		}
		if again.Image != r.Image || again.Kind != r.Kind {
			t.Fatalf("ParseRef(%q) = %q (%v), and again %q (%v)", s, r.Image, r.Kind, again.Image, again.Kind)
		}
		if _, err := NormaliseRefArgs([]RefArgs{{Ref: s}}); err != nil {
			t.Fatalf("NormaliseRefArgs(%q): %v", s, err)
		}
	})
}

func FuzzKitDescriptor(f *testing.F) {
	withClaims(f, testClaims...)
	for _, raw := range [][]byte{
		mustJSON(f, agentKit()),
		mustJSON(f, toolsKit()),
		mustJSON(f, workload(capability("sbx@1", nil), capability("kvm@1", nil))),
		[]byte("schemaVersion: \"3\"\nkind: mixin\nprovides: [\"x@1.0.0\"]\n"),
		[]byte(`{"schemaVersion":"3","kind":"set","kits":[{"ref":"example.com/a:1"}]}`),
		[]byte(`{"schemaVersion":"3","kind":"workload","args":{"a":{"default":"x","env":"A"}},"capabilities":[{"type":"com.docker.sandbox/port@1","config":{"name":"${a}","container":80}}]}`),
		[]byte("{}"),
	} {
		f.Add(raw, "value")
	}
	f.Fuzz(func(t *testing.T, raw []byte, arg string) {
		err := CheckDescriptor(raw)
		if err != nil {
			checkFuzzError(t, err)
			return
		}
		src := newMemSource()
		src.add(t, agentRef, kitSpec{raw: raw})
		refs := []RefArgs{{Ref: agentRef}}
		// Each argument value starts with secret, so that the test sees
		// a value in an error.
		if d, err := spec.Decode(raw); err == nil && arg != "" && len(d.Args) <= MaxArgs {
			refs[0].Args = map[string]string{}
			for name := range d.Args {
				refs[0].Args[name] = secret + arg
			}
		}
		c, err := Compose(context.Background(), refs, ComposeOptions{Source: src})
		if err != nil {
			checkFuzzError(t, err)
			if strings.Contains(err.Error(), secret) && !bytes.Contains(raw, []byte(secret)) {
				t.Fatalf("the error repeats an argument value: %v", err)
			}
			return
		}
		s, err := c.State()
		if err != nil {
			checkFuzzError(t, err)
			return
		}
		data, err := s.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		back, err := ParseState(data)
		if err != nil {
			t.Fatalf("ParseState of a new state: %v", err)
		}
		r, err := back.Restore()
		if err != nil {
			t.Fatalf("Restore of a new state: %v", err)
		}
		if r.Tag() != c.Tag() {
			t.Fatalf("restored tag %s, want %s", r.Tag(), c.Tag())
		}
	})
}

func FuzzKitState(f *testing.F) {
	_, data := composeState(f)
	f.Add(data)
	f.Add([]byte(`{"version":1}`))
	f.Add([]byte(`{"version":1,"refs":[{"ref":"example.com/kits/agent:1"}],"lock":{"version":1,"kits":[]},"kits":[]}`))
	f.Add([]byte("null"))
	f.Fuzz(func(t *testing.T, data []byte) {
		s, err := ParseState(data)
		if err != nil {
			checkFuzzError(t, err)
			return
		}
		c, err := s.Restore()
		if err != nil {
			checkFuzzError(t, err)
			return
		}
		s2, err := c.State()
		if err != nil {
			checkFuzzError(t, err)
			return
		}
		s2.Phase = s.Phase
		out, err := s2.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		// One more round gives the same bytes.
		s3, err := ParseState(out)
		if err != nil {
			t.Fatalf("ParseState of a restored state: %v", err)
		}
		c3, err := s3.Restore()
		if err != nil {
			t.Fatalf("Restore of a restored state: %v", err)
		}
		if c3.Tag() != c.Tag() {
			t.Fatalf("tag %s, want %s", c3.Tag(), c.Tag())
		}
		s4, err := c3.State()
		if err != nil {
			t.Fatal(err)
		}
		s4.Phase = s.Phase
		out4, err := s4.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(out, out4) {
			t.Fatalf("state is not stable:\n%s\n%s", out, out4)
		}
	})
}
