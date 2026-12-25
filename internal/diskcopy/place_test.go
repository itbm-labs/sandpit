package diskcopy

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestPlaceAfterStop stops Place after each of its renames, and checks that
// the same call then completes the work.
func TestPlaceAfterStop(t *testing.T) {
	names := []string{"upper", "review/upper", "docker"}
	for stop := range 6 {
		dir := t.TempDir()
		live, staged, old := filepath.Join(dir, "live"), filepath.Join(dir, "staged"), filepath.Join(dir, "old")
		for _, n := range names {
			put(t, filepath.Join(live, n, "f"), "live")
			if n != "docker" {
				put(t, filepath.Join(staged, n, "f"), "staged")
			}
		}
		put(t, filepath.Join(old, "note"), "")
		// The state after some renames.
		steps := [][2]string{
			{filepath.Join(live, "upper"), filepath.Join(old, "upper")},
			{filepath.Join(staged, "upper"), filepath.Join(live, "upper")},
			{filepath.Join(live, "review/upper"), filepath.Join(old, "review/upper")},
			{filepath.Join(staged, "review/upper"), filepath.Join(live, "review/upper")},
		}
		for _, s := range steps[:min(stop, len(steps))] {
			if err := os.MkdirAll(filepath.Dir(s[1]), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(s[0], s[1]); err != nil {
				t.Fatal(err)
			}
		}
		if err := Place(live, staged, old, names); err != nil {
			t.Fatalf("after %d renames: %v", stop, err)
		}
		for p, want := range map[string]string{
			"live/upper/f": "staged", "live/review/upper/f": "staged", "live/docker/f": "live",
			"old/upper/f": "live", "old/review/upper/f": "live", "old/docker/f": "", "staged/upper/f": "",
		} {
			data, err := os.ReadFile(filepath.Join(dir, p))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if string(data) != want {
				t.Errorf("after %d renames: %s has %q, want %q", stop, p, data, want)
			}
		}
	}
}

func TestPlaceErrors(t *testing.T) {
	dir := t.TempDir()
	live, staged := filepath.Join(dir, "live"), filepath.Join(dir, "staged")
	put(t, filepath.Join(live, "disk.img"), "live")
	put(t, filepath.Join(staged, "disk.img"), "staged")
	if err := Place(live, staged, "", []string{"disk.img"}); err == nil {
		t.Error("Place over a disk with no old folder gives no error")
	}
	if err := Place(live, staged, "", []string{"../live/disk.img"}); err == nil {
		t.Error("a name outside the folder gives no error")
	}
	if data, _ := os.ReadFile(filepath.Join(live, "disk.img")); string(data) != "live" {
		t.Errorf("the disk has %q", data)
	}
	if err := Place(filepath.Join(dir, "new"), staged, "", []string{"disk.img"}); err != nil {
		t.Error(err)
	}
}

func put(t *testing.T, p, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}
