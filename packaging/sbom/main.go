// Command sbom writes the SBOM (SPDX JSON) of a release file: a tarball, a
// .deb package or an .rpm package. GoReleaser runs it (.goreleaser.yaml).
//
// syft reads only the metadata of a .deb or .rpm file. So the command
// unpacks the file, and syft reads the programs in it with their Go modules.
// syft does not know the programs that Sandpit gets from other projects:
// gVisor runsc, libkrun, libkrunfw, the Linux kernel of the guest and
// mke2fs. The command adds them, with the versions of
// packaging/guest/VERSIONS and scripts/fetch-runsc.sh.
//
// The same release file gives the same SBOM: the time is
// SOURCE_DATE_EPOCH, and the name of the document has the SHA-256 of the
// file.
//
// Usage:
//
//	sbom -root REPOSITORY -version VERSION -o OUTPUT FILE
//
// The command needs syft and bsdtar (libarchive-tools).
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

func main() {
	root := flag.String("root", ".", "the top folder of the repository")
	version := flag.String("version", "", "the version of the release")
	out := flag.String("o", "", "the SBOM file to write")
	flag.Parse()
	if flag.NArg() != 1 || *out == "" || *version == "" {
		fmt.Fprintln(os.Stderr, "usage: sbom -root REPOSITORY -version VERSION -o OUTPUT FILE")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, *root, *version, *out, flag.Arg(0)); err != nil {
		fmt.Fprintln(os.Stderr, "sbom:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, root, version, out, file string) error {
	created, err := createdTime(os.Getenv("SOURCE_DATE_EPOCH"))
	if err != nil {
		return err
	}
	parts, err := readParts(root)
	if err != nil {
		return err
	}
	sum, err := fileSHA256(file)
	if err != nil {
		return err
	}
	tree, err := os.MkdirTemp("", "sandpit-sbom-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tree)
	if err := unpack(ctx, file, tree); err != nil {
		return fmt.Errorf("unpack %s: %w", file, err)
	}
	doc, err := scan(ctx, tree, version)
	if err != nil {
		return err
	}
	bundled, err := findParts(tree, parts)
	if err != nil {
		return err
	}
	b, err := finish(doc, bundled, filepath.Base(file), sum, created)
	if err != nil {
		return err
	}
	return os.WriteFile(out, b, 0o644)
}

// createdTime returns the time of the document in the form of SPDX.
func createdTime(epoch string) (string, error) {
	t := time.Now()
	if epoch != "" {
		n, err := strconv.ParseInt(epoch, 10, 64)
		if err != nil {
			return "", fmt.Errorf("SOURCE_DATE_EPOCH is not a number: %w", err)
		}
		t = time.Unix(n, 0)
	}
	return t.UTC().Format(time.RFC3339), nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// unpack writes the files of a release file into dir. bsdtar reads the
// tarballs and the .rpm packages. A .deb package is an ar archive with the
// files in data.tar.*, and bsdtar reads both.
func unpack(ctx context.Context, file, dir string) error {
	bsdtar := func(stdin io.Reader, stdout io.Writer, args ...string) error {
		var errOut bytes.Buffer
		cmd := exec.CommandContext(ctx, "bsdtar", args...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, &errOut
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("bsdtar: %w: %s", err, strings.TrimSpace(errOut.String()))
		}
		return nil
	}
	if filepath.Ext(file) != ".deb" {
		return bsdtar(nil, nil, "-x", "-f", file, "-C", dir)
	}
	data := filepath.Join(dir, ".data.tar")
	f, err := os.Create(data)
	if err != nil {
		return err
	}
	err = errors.Join(bsdtar(nil, f, "-x", "-O", "-f", file, "data.tar*"), f.Close())
	if err == nil {
		err = bsdtar(nil, nil, "-x", "-f", data, "-C", dir)
	}
	return errors.Join(err, os.Remove(data))
}

// scan runs syft on the unpacked files.
func scan(ctx context.Context, tree, version string) (map[string]any, error) {
	var out, errOut bytes.Buffer
	cmd := exec.CommandContext(ctx, "syft", "scan", "dir:"+tree, "--quiet", "--output", "spdx-json",
		"--source-name", "sandpit", "--source-version", version)
	cmd.Env = append(os.Environ(), "SYFT_CHECK_FOR_APP_UPDATE=false")
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("syft: %w: %s", err, strings.TrimSpace(errOut.String()))
	}
	var doc map[string]any
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		return nil, fmt.Errorf("the output of syft: %w", err)
	}
	return doc, nil
}

// part is a program of another project that a release file can contain.
type part struct {
	// file is the name of the program in the release file.
	file     string
	name     string
	version  string
	licence  string
	download string
	purl     string
	supplier string
}

// readParts reads the pinned versions of the repository.
func readParts(root string) ([]part, error) {
	v, err := readAssignments(filepath.Join(root, "packaging", "guest", "VERSIONS"))
	if err != nil {
		return nil, err
	}
	r, err := readAssignments(filepath.Join(root, "scripts", "fetch-runsc.sh"))
	if err != nil {
		return nil, err
	}
	maps.Copy(v, r)
	var missing []string
	get := func(name string) string {
		if v[name] == "" {
			missing = append(missing, name)
		}
		return v[name]
	}
	github := func(prefix string) (download, purl string) {
		repo, tag := get(prefix+"_REPO"), get(prefix+"_TAG")
		return "https://github.com/" + repo + "/archive/refs/tags/" + tag + ".tar.gz", "pkg:github/" + strings.ToLower(repo) + "@" + tag
	}
	gvisor := get("PINNED_RELEASE")
	parts := []part{{
		file: "runsc", name: "gVisor runsc", version: gvisor, licence: "Apache-2.0", supplier: "Organization: The gVisor Authors",
		download: get("BUCKET") + "/" + gvisor, purl: "pkg:github/google/gvisor@release-" + gvisor + ".0",
	}}
	for _, p := range []struct{ prefix, file, name, licence, supplier string }{
		{"LIBKRUN", "libkrun.so.1", "libkrun", "Apache-2.0", "Organization: The libkrun Authors"},
		{"LIBKRUNFW", "libkrunfw.so.5", "libkrunfw", "LGPL-2.1-only AND GPL-2.0-only", "Organization: The libkrun Authors"},
		{"KERNEL", "libkrunfw.so.5", "Linux", "GPL-2.0-only WITH Linux-syscall-note", "NOASSERTION"},
	} {
		download, purl := github(p.prefix)
		parts = append(parts, part{
			file: p.file, name: p.name, version: get(p.prefix + "_VERSION"), licence: p.licence, supplier: p.supplier,
			download: download, purl: purl,
		})
	}
	e2fs := get("E2FSPROGS_VERSION")
	parts = append(parts, part{
		file: "mke2fs", name: "e2fsprogs", version: e2fs, licence: "GPL-2.0-only", supplier: "NOASSERTION",
		download: get("E2FSPROGS_URL"), purl: "pkg:generic/e2fsprogs@" + e2fs,
	})
	if len(missing) > 0 {
		return nil, fmt.Errorf("packaging/guest/VERSIONS or scripts/fetch-runsc.sh has no value for %s", strings.Join(missing, ", "))
	}
	return parts, nil
}

// readAssignments returns the lines NAME=VALUE of a file.
func readAssignments(path string) (map[string]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for line := range strings.Lines(string(b)) {
		name, value, ok := strings.Cut(strings.TrimRight(line, "\r\n"), "=")
		if ok && name != "" && strings.Trim(name, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_") == "" {
			out[name] = value
		}
	}
	return out, nil
}

// found is a part that is in a release file.
type found struct {
	part
	path, sum string
}

// findParts returns the parts that the unpacked files have, one time each.
func findParts(tree string, parts []part) ([]found, error) {
	var out []found
	seen := map[string]bool{}
	err := filepath.WalkDir(tree, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		for _, pt := range parts {
			if d.Name() != pt.file || seen[pt.name] {
				continue
			}
			seen[pt.name] = true
			sum, err := fileSHA256(p)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(tree, p)
			if err != nil {
				return err
			}
			out = append(out, found{part: pt, path: filepath.ToSlash(rel), sum: sum})
		}
		return nil
	})
	return out, err
}

// finish adds the parts to the document of syft, and makes the values that
// change with each run of syft depend only on the release file.
func finish(doc map[string]any, parts []found, file, sum, created string) ([]byte, error) {
	packages, _ := doc["packages"].([]any)
	relations, _ := doc["relationships"].([]any)
	root := ""
	for _, r := range relations {
		if m, _ := r.(map[string]any); m["relationshipType"] == "DESCRIBES" {
			root, _ = m["relatedSpdxElement"].(string)
		}
	}
	info, _ := doc["creationInfo"].(map[string]any)
	if len(packages) == 0 || root == "" || info == nil {
		return nil, errors.New("the output of syft is not an SPDX document with packages")
	}
	doc["name"] = file
	doc["documentNamespace"] = "https://github.com/itbm-labs/sandpit/sbom/" + file + "-" + sum
	info["created"] = created
	for _, p := range parts {
		id := "SPDXRef-Package-bundled-" + strings.ToLower(strings.Map(spdxChar, p.name))
		packages = append(packages, map[string]any{
			"SPDXID":           id,
			"name":             p.name,
			"versionInfo":      p.version,
			"supplier":         p.supplier,
			"downloadLocation": p.download,
			"filesAnalyzed":    false,
			"licenseConcluded": "NOASSERTION",
			"licenseDeclared":  p.licence,
			"copyrightText":    "NOASSERTION",
			"sourceInfo":       "in the file " + p.path + " with the SHA-256 " + p.sum,
			"externalRefs": []any{map[string]any{
				"referenceCategory": "PACKAGE-MANAGER",
				"referenceType":     "purl",
				"referenceLocator":  p.purl,
			}},
		})
		relations = append(relations, map[string]any{
			"spdxElementId":      root,
			"relationshipType":   "CONTAINS",
			"relatedSpdxElement": id,
		})
	}
	doc["packages"], doc["relationships"] = sorted(packages, "SPDXID"), sorted(relations, "spdxElementId", "relationshipType", "relatedSpdxElement")
	return json.MarshalIndent(doc, "", " ")
}

// spdxChar changes a character that an SPDX ID cannot have to "-".
func spdxChar(r rune) rune {
	if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' {
		return r
	}
	return '-'
}

// sorted sorts the objects by the values of the keys, because syft has no
// fixed order.
func sorted(list []any, keys ...string) []any {
	key := func(v any) string {
		m, _ := v.(map[string]any)
		var b strings.Builder
		for _, k := range keys {
			s, _ := m[k].(string)
			b.WriteString(s + "\x00")
		}
		return b.String()
	}
	slices.SortStableFunc(list, func(a, b any) int { return strings.Compare(key(a), key(b)) })
	return list
}
