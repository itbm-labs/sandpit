package kits

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"reflect"
	"strings"
	"testing"
)

// composeState composes the agent and tools kits and returns the
// composition and its state as JSON.
func composeState(t testing.TB) (*Composition, []byte) {
	t.Helper()
	withClaims(t, testClaims...)
	src := newMemSource()
	src.add(t, agentRef, kitSpec{desc: agentKit(), env: []string{"PATH=/usr/bin"}})
	src.add(t, toolsRef, kitSpec{desc: toolsKit()})
	sel, err := NewSelector([]string{"port@1"})
	if err != nil {
		t.Fatal(err)
	}
	c, err := Compose(context.Background(), []RefArgs{{Ref: agentRef, Args: map[string]string{"token": secret}}, {Ref: toolsRef}},
		ComposeOptions{Source: src, Selector: sel, WorkingDir: "/home/agent"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.State()
	if err != nil {
		t.Fatal(err)
	}
	data, err := s.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return c, data
}

func TestStateRoundTrip(t *testing.T) {
	c, data := composeState(t)
	s, err := ParseState(data)
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again, data) {
		t.Errorf("Marshal after ParseState differs:\n%s\n%s", again, data)
	}
	r, err := s.Restore()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(r.LockJSON, c.LockJSON) || r.Tag() != c.Tag() {
		t.Errorf("lock differs:\n%s\n%s", r.LockJSON, c.LockJSON)
	}
	if !reflect.DeepEqual(r.Surface, c.Surface) {
		t.Errorf("surface differs:\n%+v\n%+v", r.Surface, c.Surface)
	}
	if !maps.Equal(r.ContainerEnv, c.ContainerEnv) {
		t.Errorf("ContainerEnv = %v, want %v", r.ContainerEnv, c.ContainerEnv)
	}
	if r.WorkingDir != "/home/agent" || r.Image != nil || r.Environment != nil {
		t.Errorf("WorkingDir %q, Image %v, Environment %v", r.WorkingDir, r.Image, r.Environment)
	}
	if !reflect.DeepEqual(r.Rejected, []string{"port@1"}) || len(r.Selections) != 2 || len(r.Kits) != 2 {
		t.Errorf("Rejected %v, %d selections, %d kits", r.Rejected, len(r.Selections), len(r.Kits))
	}
	if len(r.Descriptor.Capabilities) != len(c.Descriptor.Capabilities) {
		t.Errorf("%d capabilities, want %d", len(r.Descriptor.Capabilities), len(c.Descriptor.Capabilities))
	}
	for i, u := range r.Kits {
		if u.Reference != c.Kits[i].Reference || u.Digest != c.Kits[i].Digest || !maps.Equal(u.Args, c.Kits[i].Args) {
			t.Errorf("kit %d: %s %s, want %s %s", i, u.Reference, u.Digest, c.Kits[i].Reference, c.Kits[i].Digest)
		}
	}
	// A restored composition gives the same state again.
	s2, err := r.State()
	if err != nil {
		t.Fatal(err)
	}
	data2, err := s2.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data2, data) {
		t.Errorf("state after Restore differs:\n%s\n%s", data2, data)
	}
}

func TestStatePhase(t *testing.T) {
	_, data := composeState(t)
	s, err := ParseState(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, phase := range []string{PhaseInstall, PhaseRuntime, ""} {
		s.Phase = phase
		out, err := s.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		got, err := ParseState(out)
		if err != nil {
			t.Fatal(err)
		}
		if got.Phase != phase {
			t.Errorf("phase %q, want %q", got.Phase, phase)
		}
	}
	s.Phase = PhaseRuntime
	s.SandboxID = "0123456789ab"
	out, err := s.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseState(out)
	if err != nil {
		t.Fatal(err)
	}
	if got.SandboxID != s.SandboxID {
		t.Errorf("sandbox ID %q, want %q", got.SandboxID, s.SandboxID)
	}
	if _, err := got.Restore(); err != nil {
		t.Fatal(err)
	}
	s.Phase = "done"
	out, err = s.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	_, err = ParseState(out)
	wantReason(t, err, ReasonInvalid, "phase")
}

// changeState decodes data, calls fn and encodes the result.
func changeState(t *testing.T, data []byte, fn func(s *KitState)) []byte {
	t.Helper()
	var s KitState
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatal(err)
	}
	fn(&s)
	out, err := json.Marshal(&s)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestParseStateRefuses(t *testing.T) {
	_, data := composeState(t)
	tests := []struct {
		name   string
		data   func(t *testing.T) []byte
		reason string
		part   string
	}{
		{"too large", func(*testing.T) []byte { return append(bytes.Clone(data), make([]byte, MaxStateBytes)...) }, ReasonTooLarge, "limit"},
		{"not JSON", func(*testing.T) []byte { return []byte("{") }, ReasonInvalid, "not valid"},
		{"second value", func(*testing.T) []byte { return append(bytes.Clone(data), []byte(" {}")...) }, ReasonInvalid, "after"},
		{"extra brace", func(*testing.T) []byte { return append(bytes.Clone(data), '}') }, ReasonInvalid, "after"},
		{"unknown field", func(*testing.T) []byte {
			return bytes.Replace(data, []byte(`{"version"`), []byte(`{"bogus":1,"version"`), 1)
		}, ReasonInvalid, "unknown field"},
		{"version", func(t *testing.T) []byte { return changeState(t, data, func(s *KitState) { s.Version = 2 }) }, ReasonInvalid, "version"},
		{"no kits", func(t *testing.T) []byte { return changeState(t, data, func(s *KitState) { s.Kits = nil }) }, ReasonInvalid, "kits"},
		{"no refs", func(t *testing.T) []byte { return changeState(t, data, func(s *KitState) { s.Refs = nil }) }, ReasonInvalid, ""},
		{"ref not normalised", func(t *testing.T) []byte {
			return changeState(t, data, func(s *KitState) { s.Refs[1].Ref = "example.com/kits/tools:1@" + s.Kits[1].Digest })
		}, ReasonInvalid, "not normalised"},
		{"folder ref", func(t *testing.T) []byte {
			return changeState(t, data, func(s *KitState) { s.Refs[1].Ref = "/some/folder" })
		}, ReasonInvalid, "folder"},
		{"bad lock", func(t *testing.T) []byte {
			return changeState(t, data, func(s *KitState) { s.LockJSON = json.RawMessage(`{"version":99}`) })
		}, ReasonInvalid, ""},
		{"digest", func(t *testing.T) []byte {
			return changeState(t, data, func(s *KitState) { s.Kits[0].Digest = "sha256:" + strings.Repeat("0", 64) })
		}, ReasonInvalid, "does not match"},
		{"kit not in refs", func(t *testing.T) []byte {
			return changeState(t, data, func(s *KitState) { s.Kits[0].Reference = "example.com/kits/other:1" })
		}, ReasonInvalid, "does not match"},
		{"kit twice", func(t *testing.T) []byte {
			return changeState(t, data, func(s *KitState) { s.Kits[1] = s.Kits[0] })
		}, ReasonInvalid, "does not match"},
		{"more selections", func(t *testing.T) []byte {
			return changeState(t, data, func(s *KitState) { s.Selections = append(s.Selections, s.Selections...) })
		}, ReasonInvalid, "selection"},
		{"rejected type", func(t *testing.T) []byte {
			return changeState(t, data, func(s *KitState) { s.Rejected = []string{"Not A Type"} })
		}, ReasonInvalid, ""},
		{"too many rejected", func(t *testing.T) []byte {
			return changeState(t, data, func(s *KitState) {
				for len(s.Rejected) <= MaxRejects {
					s.Rejected = append(s.Rejected, "port@1")
				}
			})
		}, ReasonInvalid, "more than"},
		{"argument name", func(t *testing.T) []byte {
			return changeState(t, data, func(s *KitState) { s.Kits[0].Args = map[string]string{"bad name": "x"} })
		}, ReasonInvalid, "argument name"},
		{"no descriptor", func(t *testing.T) []byte {
			return changeState(t, data, func(s *KitState) { s.Kits[0].Descriptor = nil })
		}, ReasonInvalid, ""},
		{"sandbox ID", func(t *testing.T) []byte {
			return changeState(t, data, func(s *KitState) { s.SandboxID = "NOT-AN-ID" })
		}, ReasonInvalid, "sandbox ID"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseState(tt.data(t))
			if tt.part == "" {
				wantReason(t, err, tt.reason)
			} else {
				wantReason(t, err, tt.reason, tt.part)
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("the error repeats an argument value: %v", err)
			}
		})
	}
}

// widen adds a volume at another path to a descriptor.
func widen(raw json.RawMessage) json.RawMessage {
	var d map[string]any
	if err := json.Unmarshal(raw, &d); err != nil {
		panic(err)
	}
	caps, _ := d["capabilities"].([]any)
	d["capabilities"] = append(caps, map[string]any{
		"type":   Namespace + "/volume@1",
		"config": map[string]any{"path": "/other", "size": "1g"},
	})
	out, err := json.Marshal(d)
	if err != nil {
		panic(err)
	}
	return out
}

func TestRestoreNarrower(t *testing.T) {
	_, data := composeState(t)
	// A kit that asks for less than its lock is not a widening.
	s, err := ParseState(changeState(t, data, func(s *KitState) {
		var d map[string]any
		if err := json.Unmarshal(s.Kits[1].Descriptor, &d); err != nil {
			t.Fatal(err)
		}
		delete(d, "capabilities")
		raw, err := json.Marshal(d)
		if err != nil {
			t.Fatal(err)
		}
		s.Kits[1].Descriptor = raw
	}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Restore(); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreRefuses(t *testing.T) {
	_, data := composeState(t)
	tests := []struct {
		name   string
		change func(s *KitState)
		part   string
	}{
		{"composed descriptor", func(s *KitState) { s.Descriptor = json.RawMessage(`{}`) }, "composed descriptor"},
		{"composed descriptor field", func(s *KitState) {
			s.Descriptor = json.RawMessage(`{"schemaVersion":"3","kind":"workload","bogus":true}`)
		}, "composed descriptor"},
		{"composed descriptor not valid", func(s *KitState) {
			s.Descriptor = json.RawMessage(`{"schemaVersion":"3","kind":"workload","capabilities":[{"type":"Not A Type"}]}`)
		}, "composed descriptor"},
		{"kit descriptor", func(s *KitState) { s.Kits[1].Descriptor = json.RawMessage(`[]`) }, "descriptor of kit"},
		{"kit kind", func(s *KitState) {
			s.Kits[1].Descriptor = json.RawMessage(`{"schemaVersion":"3","kind":"set"}`)
		}, "kind"},
		{"export conflict", func(s *KitState) {
			s.Kits[0].Env = map[string]string{"SAME": "a"}
			s.Kits[1].Env = map[string]string{"SAME": "b"}
		}, "different values"},
		{"kit asks for more than the lock", func(s *KitState) {
			s.Kits[1].Descriptor = widen(s.Kits[1].Descriptor)
		}, "lock does not record"},
		{"composed descriptor asks for more", func(s *KitState) {
			s.Descriptor = widen(s.Descriptor)
		}, "surface does not record"},
		{"arguments", func(s *KitState) {
			s.Kits[0].Args = map[string]string{"token": "other"}
		}, "arguments"},
		{"descriptor repeats an argument value", func(s *KitState) {
			s.Descriptor = json.RawMessage(`{"schemaVersion":"3","kind":"workload","provides":["agent@1.0.0"],` +
				`"capabilities":[{"type":"com.docker.sandbox/volume@1","config":{"path":"` + secret + `","size":"1g"}}]}`)
		}, "<value>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := ParseState(changeState(t, data, tt.change))
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.Restore()
			if tt.part == "" {
				wantReason(t, err, ReasonInvalid)
			} else {
				wantReason(t, err, ReasonInvalid, tt.part)
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("the error repeats an argument value: %v", err)
			}
		})
	}
}

func TestStateTooLarge(t *testing.T) {
	_, data := composeState(t)
	var s KitState
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatal(err)
	}
	args := map[string]string{}
	for i := range MaxArgs {
		args["a"+strings.Repeat("x", i%100)+string(rune('a'+i%26))+string(rune('a'+i/26))] = strings.Repeat("v", MaxArgValue)
	}
	s.Refs[1].Args = args
	s.Kits[1].Args = args
	_, err := s.Marshal()
	wantReason(t, err, ReasonTooLarge, "limit")

	c, _ := composeState(t)
	c.Refs = append([]RefArgs(nil), c.Refs...)
	c.Refs[1] = RefArgs{Ref: c.Refs[1].Ref, Args: args}
	c.Rejected = append(c.Rejected, strings.Repeat("y", MaxStateBytes))
	_, err = c.State()
	wantReason(t, err, ReasonTooLarge, "limit")
}
