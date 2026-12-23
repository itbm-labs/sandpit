package driverplugin

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/driverplugin/internal/driverpb"
)

func TestSpecValidate(t *testing.T) {
	if err := testSpec().Validate(); err != nil {
		t.Fatalf("the test spec is not valid: %v", err)
	}
	if err := (&Spec{ID: testID, Name: "a"}).Validate(); err != nil {
		t.Errorf("a minimal spec is not valid: %v", err)
	}
	for _, tc := range []struct {
		name string
		edit func(s *Spec)
	}{
		{"nil", nil},
		{"bad ID", func(s *Spec) { s.ID = "0123456789AB" }},
		{"short ID", func(s *Spec) { s.ID = "abc" }},
		{"no name", func(s *Spec) { s.Name = "" }},
		{"bad name", func(s *Spec) { s.Name = "a b" }},
		{"long name", func(s *Spec) { s.Name = strings.Repeat("a", 64) }},
		{"ref with NUL", func(s *Spec) { s.Image.Ref = "a\x00b" }},
		{"long digest", func(s *Spec) { s.Image.Digest = strings.Repeat("a", maxRef+1) }},
		{"relative rootfs", func(s *Spec) { s.Image.RootfsDir = "rootfs" }},
		{"root base disk", func(s *Spec) { s.Image.BaseDisk = "/" }},
		{"env without =", func(s *Spec) { s.Image.Env = []string{"PATH"} }},
		{"env without key", func(s *Spec) { s.Image.Env = []string{"=x"} }},
		{"env not UTF-8", func(s *Spec) { s.Image.Env = []string{"A=\xff"} }},
		{"long env item", func(s *Spec) { s.Image.Env = []string{"A=" + strings.Repeat("v", MaxEnvItem)} }},
		{"too many env items", func(s *Spec) { s.Image.Env = make([]string, MaxImageEnv+1) }},
		{"too many mounts", func(s *Spec) { s.Mounts = make([]Mount, MaxMounts+1) }},
		{"relative mount source", func(s *Spec) { s.Mounts[1].Source = "work" }},
		{"mount source is root", func(s *Spec) { s.Mounts[1].Source = "/" }},
		{"mount on /", func(s *Spec) { s.Mounts[1].Destination = "/" }},
		{"mount not clean", func(s *Spec) { s.Mounts[1].Destination = "/data/../etc" }},
		{"mount relative", func(s *Spec) { s.Mounts[1].Destination = "data" }},
		{"review on second mount", func(s *Spec) { s.Mounts[1].Review, s.Mounts[1].ReadOnly = true, true }},
		{"review read-write", func(s *Spec) { s.Mounts[0].ReadOnly = false }},
		{"too many shadows", func(s *Spec) { s.Shadows = make([]Shadow, MaxShadows+1) }},
		{"shadow guest path", func(s *Spec) { s.Shadows[0].GuestPath = "node_modules" }},
		{"shadow host folder", func(s *Spec) { s.Shadows[0].HostDir = "" }},
		{"negative CPUs", func(s *Spec) { s.Resources.CPUs = -1 }},
		{"negative memory", func(s *Spec) { s.Resources.MemoryBytes = -1 }},
		{"negative disk", func(s *Spec) { s.Resources.DiskBytes = -1 }},
		{"guest config not JSON", func(s *Spec) { s.GuestConfigJSON = []byte("{") }},
		{"guest config array", func(s *Spec) { s.GuestConfigJSON = []byte("[]") }},
		{"guest config too large", func(s *Spec) { s.GuestConfigJSON = make([]byte, MaxGuestConfig+1) }},
		{"CA too large", func(s *Spec) { s.CACertPEM = make([]byte, MaxCACert+1) }},
		{"relative data folder", func(s *Spec) { s.DataDir = "data" }},
		{"runtime folder with NUL", func(s *Spec) { s.RuntimeDir = "/run/\x00" }},
		{"prune without review", func(s *Spec) { s.Mounts[0].Review = false }},
		{"prune without mounts", func(s *Spec) { s.Mounts = nil }},
		{"too many prune items", func(s *Spec) { s.ReviewPrune = make([]ReviewPrune, MaxReviewPrune+1) }},
		{"prune path leaves", func(s *Spec) { s.ReviewPrune[0].Path = "../x" }},
		{"prune absolute path", func(s *Spec) { s.ReviewPrune[0].Path = "/etc/passwd" }},
		{"prune bad type", func(s *Spec) { s.ReviewPrune[0].Type = "socket" }},
		{"prune bad digest", func(s *Spec) { s.ReviewPrune[0].SHA256 = "abc" }},
		{"prune link on file", func(s *Spec) { s.ReviewPrune[0].Link = "x" }},
		{"prune long link", func(s *Spec) { s.ReviewPrune[1].Link = strings.Repeat("l", MaxPath+1) }},
		{"prune path not UTF-8", func(s *Spec) { s.ReviewPrune[0].Path = "a\xff" }},
	} {
		var s *Spec
		if tc.edit != nil {
			s = testSpec()
			tc.edit(s)
		}
		err := s.Validate()
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: Validate = %v, want ErrInvalid", tc.name, err)
		}
		if _, err := specToProto(s); err == nil {
			t.Errorf("%s: specToProto takes the spec", tc.name)
		}
	}
}

func TestValidateErrorsHoldNoData(t *testing.T) {
	s := testSpec()
	s.GuestConfigJSON = []byte(`{"token":"s3cr3t-value"`)
	err := s.Validate()
	if err == nil || strings.Contains(err.Error(), "s3cr3t") {
		t.Errorf("Validate = %v", err)
	}
	s = testSpec()
	s.Image.Env = append(s.Image.Env, "TOKEN")
	s.Image.Env[0] = "\xffs3cr3t"
	if err := s.Validate(); err == nil || strings.Contains(err.Error(), "s3cr3t") {
		t.Errorf("Validate = %v", err)
	}
}

func TestSpecRoundTrip(t *testing.T) {
	s := testSpec()
	p, err := specToProto(s)
	if err != nil {
		t.Fatal(err)
	}
	back, err := specFromProto(p)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back, s) {
		t.Errorf("the round trip changed the spec:\n%+v\n%+v", back, s)
	}
	for _, bad := range []*driverpb.Spec{
		nil,
		{Id: testID, Name: "a", Mounts: []*driverpb.Mount{nil}},
		{Id: testID, Name: "a", Shadows: []*driverpb.Shadow{nil}},
		{Id: testID, Name: "a", Mounts: []*driverpb.Mount{{Source: "/a", Destination: "/b", ReadOnly: true, Review: true}}, ReviewPrune: []*driverpb.ReviewPrune{nil}},
		{Id: testID, Name: "a", Mounts: make([]*driverpb.Mount, MaxMounts+1)},
		{Id: testID, Name: "a", Resources: &driverpb.Resources{Cpus: -1}},
	} {
		if _, err := specFromProto(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("specFromProto(%v) = %v, want ErrInvalid", bad, err)
		}
	}
}

func TestExportOptionsValidate(t *testing.T) {
	for _, o := range []ExportOptions{
		{Exclude: make([]string, MaxExclude+1)},
		{Exclude: []string{"tmp"}},
		{Exclude: []string{"/"}},
		{MaxBytes: -1},
		{MaxEntries: -1},
	} {
		if err := o.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("Validate(%+v) = %v, want ErrInvalid", o, err)
		}
	}
	if _, err := exportToProto("bad", ExportOptions{}); !errors.Is(err, ErrInvalid) {
		t.Errorf("exportToProto with a bad ID = %v", err)
	}
	if _, err := exportFromProto(&driverpb.ExportChangesRequest{Exclude: make([]string, MaxExclude+1)}); !errors.Is(err, ErrInvalid) {
		t.Errorf("exportFromProto with too many paths = %v", err)
	}
}

func TestLayerChecks(t *testing.T) {
	for _, tc := range []struct {
		layers []string
		dst    string
	}{
		{nil, "/dst"},
		{make([]string, MaxLayers+1), "/dst"},
		{[]string{"blob"}, "/dst"},
		{[]string{"/blob"}, ""},
		{[]string{"/blob"}, "/"},
	} {
		if err := checkLayers(tc.layers, tc.dst); !errors.Is(err, ErrInvalid) {
			t.Errorf("checkLayers(%d layers, %q) = %v", len(tc.layers), tc.dst, err)
		}
	}
	for _, l := range [][]Layer{
		nil,
		{{Path: "rel"}},
		{{Path: "/a", Size: -1}},
		{{Path: "/a", Digest: strings.Repeat("d", maxLayerText+1)}},
		{{Path: "/a", MediaType: "a\x00"}},
	} {
		if _, err := layersToProto(l, "/disk.img"); !errors.Is(err, ErrInvalid) {
			t.Errorf("layersToProto(%+v) = %v", l, err)
		}
	}
	if _, _, err := layersFromProto(&driverpb.BuildDiskRequest{Layers: []*driverpb.Layer{nil}, Dst: "/x"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("layersFromProto with an empty layer = %v", err)
	}
	if _, _, err := layersFromProto(&driverpb.BuildDiskRequest{Layers: make([]*driverpb.Layer, MaxLayers+1), Dst: "/x"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("layersFromProto with too many layers = %v", err)
	}
	if err := checkReviewPaths(make([]string, MaxReviewPaths+1)); !errors.Is(err, ErrInvalid) {
		t.Errorf("checkReviewPaths with too many paths = %v", err)
	}
	if err := checkReviewPaths([]string{"a\x00"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("checkReviewPaths with a NUL byte = %v", err)
	}
}

func TestEndpointsChecks(t *testing.T) {
	for _, e := range []Endpoints{
		{},
		{HelperSocket: "/a"},
		{HelperSocket: "rel", GuestSocket: "/b"},
		{HelperSocket: "/a", GuestSocket: "/b\x00"},
		{HelperSocket: "/run/sb/x\n/helper.sock", GuestSocket: "/b"},
		{HelperSocket: "/a", GuestSocket: "/run/sb/\u202ekcos.tnega"},
		{HelperSocket: "/a", GuestSocket: "/run/sb/\u2028agent.sock"},
	} {
		if _, err := endpointsToProto(e); !errors.Is(err, ErrInvalid) {
			t.Errorf("endpointsToProto(%+v) = %v", e, err)
		}
		if _, err := endpointsFromProto(&driverpb.EndpointsResponse{HelperSocket: e.HelperSocket, GuestSocket: e.GuestSocket}); !errors.Is(err, ErrInvalid) {
			t.Errorf("endpointsFromProto(%+v) = %v", e, err)
		}
	}
	if _, err := endpointsFromProto(nil); !errors.Is(err, ErrInvalid) {
		t.Errorf("endpointsFromProto(nil) = %v", err)
	}
	good := Endpoints{HelperSocket: "/run/sb/0123456789ab/helper.sock", GuestSocket: "/run/sb/0123456789ab/agent sock"}
	if _, err := endpointsFromProto(&driverpb.EndpointsResponse{HelperSocket: good.HelperSocket, GuestSocket: good.GuestSocket}); err != nil {
		t.Errorf("endpointsFromProto(%+v) = %v", good, err)
	}
}
