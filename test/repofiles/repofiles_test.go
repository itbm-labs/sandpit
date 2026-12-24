// Package repofiles checks the files of the repository that are not code:
// the links and the lists in the documentation, the issue forms and
// CODEOWNERS. These files have no compiler, so a renamed page, test or
// folder makes them wrong with no other sign.
package repofiles

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// root is the top folder of the repository.
var root = filepath.Join("..", "..")

// skipDirs are the names of folders that walk does not read: build output,
// packages of other projects and test data.
var skipDirs = map[string]bool{
	".git": true, ".cache": true, ".venv": true, "node_modules": true, "testdata": true,
	"bin": true, "dist": true, "out": true, "bench": true, "guest-out": true,
}

// walk calls fn with the path, relative to the root and with slashes, of
// each file of the repository whose name ends with one of the suffixes.
func walk(t *testing.T, fn func(path string), suffixes ...string) {
	t.Helper()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		for _, s := range suffixes {
			if strings.HasSuffix(d.Name(), s) {
				rel, err := filepath.Rel(root, p)
				if err != nil {
					return err
				}
				fn(filepath.ToSlash(rel))
				break
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// read returns the text of a file of the repository.
func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// section returns the text below the heading, up to the next heading of the
// same level or of a higher level. The heading has its # characters.
func section(t *testing.T, path, heading string) string {
	t.Helper()
	level, _, _ := strings.Cut(heading, " ")
	next := regexp.MustCompile(`^#{1,` + string(rune('0'+len(level))) + `} `)
	var out []string
	in, fence := false, false
	for line := range strings.SplitSeq(read(t, path), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fence = !fence
		}
		if !fence && in && next.MatchString(line) {
			break
		}
		if in {
			out = append(out, line)
		}
		if line == heading {
			in = true
		}
	}
	if !in {
		t.Fatalf("%s has no heading %q", path, heading)
	}
	return strings.Join(out, "\n")
}
