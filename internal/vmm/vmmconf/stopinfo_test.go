package vmmconf

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStopInfo(t *testing.T) {
	dir := t.TempDir()
	for _, reason := range []string{StopMemoryLimit, StopHostMemory} {
		if err := (StopInfo{Reason: reason}).Write(dir); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(dir, StopFile))
		if err != nil {
			t.Fatal(err)
		}
		if i, err := ParseStopInfo(data); err != nil || i.Reason != reason {
			t.Errorf("ParseStopInfo(%q) = %+v, %v", data, i, err)
		}
	}
	for _, bad := range []string{"", "{}", `{"reason":"x"}`, `{"reason":["memory-limit"]}`, `{"reason":"memory-limit"} {}`,
		`{"reason":"memory-limit","pad":"` + strings.Repeat("x", MaxStopFile) + `"}`} {
		if i, err := ParseStopInfo([]byte(bad)); err == nil || i != (StopInfo{}) {
			t.Errorf("ParseStopInfo(%.60q) = %+v, %v; want an error", bad, i, err)
		}
	}
}

func FuzzParseStopInfo(f *testing.F) {
	f.Add([]byte(`{"reason":"memory-limit"}` + "\n"))
	f.Add([]byte(`{"reason":"\u001b[2J"}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		i, err := ParseStopInfo(data)
		if err != nil {
			if i != (StopInfo{}) {
				t.Fatalf("an error with the value %+v", i)
			}
			return
		}
		if i.Reason != StopMemoryLimit && i.Reason != StopHostMemory {
			t.Fatalf("unknown reason %q", i.Reason)
		}
	})
}
