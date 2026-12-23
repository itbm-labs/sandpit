//go:build linux

package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/driverplugin"
)

func TestParseFlags(t *testing.T) {
	o, err := parseFlags([]string{"-vmm", "/opt/vmm", "-init", "/opt/init", "-runsc", "/opt/runsc", "-platform", "ptrace", "-runsc-flag", "--debug", "-runsc-flag", "--strace"})
	if err != nil {
		t.Fatal(err)
	}
	s := o.settings()
	if s.Runsc.Path != "/opt/runsc" || s.Runsc.Platform != "ptrace" || strings.Join(s.Runsc.ExtraFlags, " ") != "--debug --strace" {
		t.Errorf("settings = %+v", s.Runsc)
	}
	if o.vmm != "/opt/vmm" || o.init != "/opt/init" {
		t.Errorf("options = %+v", o)
	}
	for _, args := range [][]string{
		{"-vmm", "vmm"},
		{"-runsc", "bin/runsc"},
		{"extra"},
		{"-unknown"},
	} {
		if _, err := parseFlags(args); err == nil {
			t.Errorf("parseFlags(%q) passed", args)
		}
	}
	many := make([]string, 0, 2*(maxFlags+1))
	for range maxFlags + 1 {
		many = append(many, "-runsc-flag", "--x")
	}
	if _, err := parseFlags(many); err == nil {
		t.Error("too many -runsc-flag values passed")
	}
}

func TestHostPaths(t *testing.T) {
	p, err := hostPaths(driverplugin.Host{SandboxesDir: "/d/sandboxes", RuntimeDir: "/r/sb"})
	if err != nil {
		t.Fatal(err)
	}
	if p.SandboxDataDir("0123456789ab") != "/d/sandboxes/0123456789ab" || p.SandboxRuntimeDir("0123456789ab") != "/r/sb/0123456789ab" {
		t.Errorf("paths = %+v", p)
	}
	for _, h := range []driverplugin.Host{
		{},
		{SandboxesDir: "/d/boxes", RuntimeDir: "/r/sb"},
		{SandboxesDir: "/d/sandboxes", RuntimeDir: "/r/run"},
	} {
		if _, err := hostPaths(h); err == nil {
			t.Errorf("hostPaths(%+v) passed", h)
		}
	}
}

func TestBeforeInfo(t *testing.T) {
	g := newPlugin(options{})
	ctx := context.Background()
	if c := g.Check(ctx); c.Available || c.Reason == "" {
		t.Errorf("Check before Info = %+v", c)
	}
	if _, err := g.Status(ctx, "0123456789ab"); err == nil {
		t.Error("Status before Info passed")
	}
	if _, err := g.Endpoints(ctx, "0123456789ab"); err == nil {
		t.Error("Endpoints before Info passed")
	}
	if _, err := g.Info(ctx, driverplugin.Host{Name: "gv", SandboxesDir: "/d/x", RuntimeDir: "/r/sb"}); !errors.Is(err, driverplugin.ErrInvalid) {
		t.Errorf("Info with bad folders: err = %v", err)
	}
}

func TestEndpoints(t *testing.T) {
	dir := t.TempDir()
	g := newPlugin(options{})
	ctx := context.Background()
	h := driverplugin.Host{Name: "gv", SandboxesDir: dir + "/data/sandboxes", RuntimeDir: dir + "/run/sb"}
	info, err := g.Info(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	if info.Kind != driverplugin.KindContainer {
		t.Errorf("kind = %q", info.Kind)
	}
	// No helper runs, so the sandbox does not run.
	if _, err := g.Endpoints(ctx, "0123456789ab"); !errors.Is(err, driverplugin.ErrNotRunning) {
		t.Errorf("Endpoints of a stopped sandbox: err = %v", err)
	}
	if _, err := g.Endpoints(ctx, "../x"); !errors.Is(err, driverplugin.ErrInvalid) {
		t.Errorf("Endpoints with a bad ID: err = %v", err)
	}
	st, err := g.Status(ctx, "0123456789ab")
	if err != nil || st.State != driverplugin.StateStopped {
		t.Errorf("Status = %+v, %v", st, err)
	}
}

func TestToBackendSpec(t *testing.T) {
	s := &driverplugin.Spec{
		ID:              "0123456789ab",
		Name:            "box",
		Image:           driverplugin.Image{Ref: "r", Digest: "sha256:1", RootfsDir: "/t/rootfs", Env: []string{"A=1"}, BaseDisk: "/t/base.img"},
		Mounts:          []driverplugin.Mount{{Source: "/w", Destination: "/w", ReadOnly: true, Review: true}},
		Shadows:         []driverplugin.Shadow{{GuestPath: "/w/node_modules", HostDir: "/d/x/shadow"}},
		Resources:       driverplugin.Resources{CPUs: 2, MemoryBytes: 1 << 30, DiskBytes: 1 << 31},
		GuestConfigJSON: []byte(`{"sandbox_id":"0123456789ab","hostname":"box"}`),
		CACertPEM:       []byte("pem"),
		DataDir:         "/d/x",
		RuntimeDir:      "/r/x",
		Docker:          true,
		ReviewPrune:     []driverplugin.ReviewPrune{{Path: "a", Type: "file", SHA256: "00"}},
	}
	b, err := toBackendSpec(s)
	if err != nil {
		t.Fatal(err)
	}
	if b.ID != s.ID || b.Name != s.Name || b.Image.RootfsDir != "/t/rootfs" || b.Image.BaseDisk != "" ||
		len(b.Mounts) != 1 || !b.Mounts[0].Review || len(b.Shadows) != 1 || b.Resources.CPUs != 2 ||
		!b.Docker || b.Guest.SandboxID != s.ID || b.Guest.Hostname != "box" || len(b.ReviewPrune) != 1 ||
		string(b.CACertPEM) != "pem" || b.DataDir != "/d/x" || b.RuntimeDir != "/r/x" {
		t.Errorf("spec = %+v", b)
	}
	s.GuestConfigJSON = []byte("{")
	if _, err := toBackendSpec(s); !errors.Is(err, driverplugin.ErrInvalid) {
		t.Errorf("bad guest JSON: err = %v", err)
	}
	if _, err := toBackendSpec(nil); err == nil {
		t.Error("nil spec passed")
	}
}

// FuzzToBackendSpec checks that any guest configuration gives a spec or
// an error, and that an error does not hold the configuration.
func FuzzToBackendSpec(f *testing.F) {
	f.Add([]byte(`{"sandbox_id":"0123456789ab"}`))
	f.Add([]byte(`{"files":[{"path":"/x","under":"y"}]}`))
	f.Add([]byte(`[]`))
	f.Add([]byte(`{"secret-value-123":`))
	f.Fuzz(func(t *testing.T, data []byte) {
		s := &driverplugin.Spec{ID: "0123456789ab", Name: "box", GuestConfigJSON: data}
		b, err := toBackendSpec(s)
		if err != nil {
			if len(data) > 8 && strings.Contains(err.Error(), string(data)) {
				t.Fatalf("the error holds the guest configuration: %v", err)
			}
			return
		}
		if b.ID != s.ID {
			t.Fatalf("ID = %q", b.ID)
		}
	})
}
