package guestproto

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestValidateSeeds(t *testing.T) {
	good := []SeedFile{
		{Path: ".qwen/settings.json", Content: "{}\n"},
		{Path: ".config/agent/config.toml", Content: "", Mode: 0o644, Overwrite: true},
	}
	if err := ValidateSeeds(good); err != nil {
		t.Fatalf("ValidateSeeds = %v", err)
	}
	if err := ValidateSeeds(nil); err != nil {
		t.Fatalf("ValidateSeeds(nil) = %v", err)
	}
	var many []SeedFile
	for i := range MaxSeedFiles + 1 {
		many = append(many, SeedFile{Path: fmt.Sprintf("f%d", i)})
	}
	for name, c := range map[string]struct {
		files []SeedFile
		want  string
	}{
		"too many":      {many, "the limit is 32"},
		"no path":       {[]SeedFile{{}}, "the path is empty"},
		"absolute":      {[]SeedFile{{Path: "/etc/passwd"}}, "not relative to the home folder"},
		"parent":        {[]SeedFile{{Path: "../x"}}, `".." name`},
		"not clean":     {[]SeedFile{{Path: "a//b"}}, "not clean"},
		"control":       {[]SeedFile{{Path: "a\nb"}}, "not valid text"},
		"NUL":           {[]SeedFile{{Path: "a", Content: "x\x00"}}, "not UTF-8 text"},
		"bad UTF-8":     {[]SeedFile{{Path: "a", Content: "\xff"}}, "not UTF-8 text"},
		"mode":          {[]SeedFile{{Path: "a", Mode: 0o4755}}, "permission bits"},
		"same path":     {[]SeedFile{{Path: "a"}, {Path: "a"}}, "the same path"},
		"large":         {[]SeedFile{{Path: "a", Content: strings.Repeat("x", MaxSeedBytes)}, {Path: "b", Content: "y"}}, "256 KiB"},
		"private value": {[]SeedFile{{Path: "a", Content: "private\x00"}}, "not UTF-8 text"},
	} {
		err := ValidateSeeds(c.files)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: ValidateSeeds = %v, want an error with %q", name, err, c.want)
		}
		if err != nil && strings.Contains(err.Error(), "private") {
			t.Errorf("%s: the error has the content: %v", name, err)
		}
	}
}

// FuzzValidateSeeds reads seed files from JSON, as the guest agent reads
// Config.Seeds. ValidateSeeds must not panic, and the files that it takes
// must stay in the home folder and in the limits.
func FuzzValidateSeeds(f *testing.F) {
	f.Add([]byte(`[{"path":".qwen/settings.json","content":"{}","mode":420}]`))
	f.Add([]byte(`[{"path":"../x"},{"path":"/etc/passwd"}]`))
	f.Add([]byte(`null`))
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > MaxFrame {
			return
		}
		var files []SeedFile
		if json.Unmarshal(b, &files) != nil || ValidateSeeds(files) != nil {
			return
		}
		if len(files) > MaxSeedFiles {
			t.Fatalf("ValidateSeeds took %d files", len(files))
		}
		size := 0
		for _, sf := range files {
			size += len(sf.Content)
			if sf.Path == "" || strings.HasPrefix(sf.Path, "/") || sf.Path == ".." || strings.HasPrefix(sf.Path, "../") || strings.Contains(sf.Path, "/../") {
				t.Fatalf("ValidateSeeds took the path %q", sf.Path)
			}
		}
		if size > MaxSeedBytes {
			t.Fatalf("ValidateSeeds took %d bytes", size)
		}
	})
}
