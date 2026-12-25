package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestReadParts checks that the files with the pinned versions have each
// value that the SBOM needs.
func TestReadParts(t *testing.T) {
	parts, err := readParts(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, p := range parts {
		names = append(names, p.name)
		if p.version == "" || !strings.HasPrefix(p.download, "https://") || !strings.HasPrefix(p.purl, "pkg:") || strings.ContainsAny(p.download+p.purl, "$ ") {
			t.Errorf("%s: version %q, download %q, purl %q", p.name, p.version, p.download, p.purl)
		}
	}
	if want := []string{"gVisor runsc", "libkrun", "libkrunfw", "Linux", "e2fsprogs"}; !slices.Equal(names, want) {
		t.Errorf("the parts are %q, want %q", names, want)
	}
}

func TestReadPartsMissing(t *testing.T) {
	root := t.TempDir()
	for name, text := range map[string]string{
		"packaging/guest/VERSIONS": "# LIBKRUN_VERSION=0\nLIBKRUN_VERSION=1.0\n",
		"scripts/fetch-runsc.sh":   "PINNED_RELEASE=20260101\n",
	} {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := readParts(root); err == nil || !strings.Contains(err.Error(), "E2FSPROGS_VERSION") || strings.Contains(err.Error(), "LIBKRUN_VERSION") {
		t.Errorf("error %v; want the names of the missing values", err)
	}
}

const syftOutput = `{
 "spdxVersion": "SPDX-2.3", "SPDXID": "SPDXRef-DOCUMENT", "name": "sandpit",
 "documentNamespace": "https://anchore.com/syft/dir/RANDOM",
 "creationInfo": {"created": "NOW", "creators": ["Tool: syft"]},
 "packages": [
  {"SPDXID": "SPDXRef-Package-ORDER", "name": "b"},
  {"SPDXID": "SPDXRef-DocumentRoot", "name": "sandpit"}
 ],
 "relationships": [{"spdxElementId": "SPDXRef-DOCUMENT", "relatedSpdxElement": "SPDXRef-DocumentRoot", "relationshipType": "DESCRIBES"}]
}`

func TestFinish(t *testing.T) {
	tree := t.TempDir()
	lib := filepath.Join(tree, "usr", "lib", "sandpit")
	if err := os.MkdirAll(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lib, "runsc"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	parts, err := findParts(tree, []part{{file: "runsc", name: "gVisor runsc", version: "1"}, {file: "mke2fs", name: "e2fsprogs"}})
	if err != nil {
		t.Fatal(err)
	}
	write := func(random string) string {
		var doc map[string]any
		if err := json.Unmarshal([]byte(strings.NewReplacer("RANDOM", random, "NOW", random, "ORDER", "same").Replace(syftOutput)), &doc); err != nil {
			t.Fatal(err)
		}
		b, err := finish(doc, parts, "sandpit_1.deb", "abc", "2026-01-31T00:00:00Z")
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	a, b := write("1"), write("2")
	if a != b {
		t.Errorf("two runs of syft give two SBOMs:\n%s\n%s", a, b)
	}
	for _, want := range []string{
		`"SPDXID": "SPDXRef-Package-bundled-gvisor-runsc"`, `usr/lib/sandpit/runsc with the SHA-256 2d711642`,
		`sbom/sandpit_1.deb-abc"`, `"relationshipType": "CONTAINS"`, `"created": "2026-01-31T00:00:00Z"`,
	} {
		if !strings.Contains(a, want) {
			t.Errorf("the SBOM does not have %s:\n%s", want, a)
		}
	}
	if strings.Contains(a, "e2fsprogs") {
		t.Errorf("the SBOM has a program that is not in the release file:\n%s", a)
	}
	if _, err := finish(map[string]any{}, parts, "f", "abc", "x"); err == nil {
		t.Error("an empty document is not an error")
	}
}
