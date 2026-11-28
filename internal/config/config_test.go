package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseByteSize(t *testing.T) {
	for in, want := range map[string]int64{"1024": 1024, "512m": 512 << 20, "4GiB": 4 << 30, "8g": 8 << 30, "1.5k": 1536} {
		got, err := ParseByteSize(in)
		if err != nil || got != want {
			t.Errorf("ParseByteSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	if _, err := ParseByteSize("lots"); err == nil {
		t.Error("want error for bad size")
	}
}

func TestLoad(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.yaml")
	os.WriteFile(p, []byte("resources:\n  memory: 2g\napprovals:\n  enabled: true\n  timeout: 10s\n"), 0o600)
	s, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if s.Resources.Memory != 2<<30 || !s.Approvals.Enabled || s.Approvals.Timeout.D() != 10*time.Second {
		t.Fatalf("bad settings %+v", s)
	}
	if s.Resources.Disk != 64<<30 {
		t.Fatalf("default disk lost: %d", s.Resources.Disk)
	}
	os.WriteFile(p, []byte("backend: libkrun\n"), 0o600)
	if _, err := Load(p); err == nil {
		t.Fatal("want error for a later-phase backend")
	}
}

func TestSetApprovalsKeepsComments(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.yaml")
	os.WriteFile(p, []byte("# my settings\nbackend: gvisor # pinned\n"), 0o600)
	l, err := NewLive(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.SetApprovals(true, 45*time.Second); err != nil {
		t.Fatal(err)
	}
	got := l.Get()
	if !got.Approvals.Enabled || got.Approvals.Timeout.D() != 45*time.Second || got.Backend != "gvisor" {
		t.Fatalf("bad settings %+v", got)
	}
	data, _ := os.ReadFile(p)
	if !strings.Contains(string(data), "# my settings") || !strings.Contains(string(data), "# pinned") {
		t.Fatalf("comments lost:\n%s", data)
	}
}
