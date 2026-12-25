package daemon

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRemoveLeftovers(t *testing.T) {
	p := testPaths(t)
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	old := now.Add(-leftoverAge - time.Minute)
	tests := []struct {
		dir, name string
		folder    bool
		time      time.Time
		stays     bool
	}{
		{dir: p.SandboxesDir(), name: ".probe-918493360", folder: true, time: old},
		{dir: p.RuntimeDir, name: ".krun-probe-1", folder: true, time: old},
		{dir: p.RuntimeDir, name: ".vz-probe-1", folder: true, time: old},
		{dir: p.RuntimeDir, name: ".ovm-1", folder: true, time: old},
		{dir: p.ConfigDir, name: ".settings.yaml.tmp-123", time: old},
		{dir: p.ConfigDir, name: ".secrets.json.tmp-123", time: old},
		{dir: p.DataDir, name: ".layout.json.tmp-123", time: old},
		{dir: p.TemplatesDir(), name: ".index.json.tmp-2950571085", time: old},
		{dir: p.StateDir, name: ".oauth-placeholders.json.tmp-123", time: old},

		// Another program can use them now.
		{dir: p.SandboxesDir(), name: ".probe-2", folder: true, time: now, stays: true},
		{dir: p.ConfigDir, name: ".settings.yaml.tmp-2", time: now, stays: true},
		// They belong to the user or to a sandbox.
		{dir: p.SandboxesDir(), name: "0a75e7e050a6", folder: true, time: old, stays: true},
		{dir: p.SandboxesDir(), name: ".probe-mine", folder: true, time: old, stays: true},
		{dir: p.SandboxesDir(), name: ".probe-3", time: old, stays: true},
		{dir: p.ConfigDir, name: "settings.yaml", time: old, stays: true},
		{dir: p.ConfigDir, name: "notes.tmp-1", time: old, stays: true},
		{dir: p.ConfigDir, name: ".notes.tmp-old", time: old, stays: true},
		{dir: p.ConfigDir, name: ".folder.tmp-1", folder: true, time: old, stays: true},
	}
	for _, tt := range tests {
		file := filepath.Join(tt.dir, tt.name)
		if tt.folder {
			// With content, as an overlay test leaves.
			if err := os.MkdirAll(filepath.Join(file, "work"), 0o700); err != nil {
				t.Fatal(err)
			}
		} else if err := os.MkdirAll(tt.dir, 0o700); err != nil {
			t.Fatal(err)
		} else if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(file, tt.time, tt.time); err != nil {
			t.Fatal(err)
		}
	}
	removeLeftovers(p, now, slog.New(slog.DiscardHandler))
	for _, tt := range tests {
		_, err := os.Lstat(filepath.Join(tt.dir, tt.name))
		if stays := err == nil; stays != tt.stays {
			t.Errorf("%s stays: %v, want %v", tt.name, stays, tt.stays)
		}
	}
}
