// Command agentpins updates the pinned checksums of the official agent
// templates after a change of an agent version. "make agent-pins" runs it.
//
// The pins are the build arguments with the names *_INTEGRITY* and
// *_SHA256* in templates/*/Dockerfile. For an npm package, the value is the
// integrity value of the registry. For another file, the command downloads
// the file and computes its SHA-256. The command also checks that the
// version of each dependency is the one that the package of the agent
// needs.
//
// Usage, in the root folder of the repository:
//
//	go run ./internal/templates/agentpins [-check] [TEMPLATE...]
//
// With no TEMPLATE, the command updates all the templates. With -check, it
// changes no file, and fails when a value is not current.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

const (
	registry = "https://registry.npmjs.org"
	// maxMetadata limits the answer of the npm registry.
	maxMetadata = 16 << 20
	// maxFile limits a file that is not in the npm registry.
	maxFile = 4 << 30
)

func main() {
	check := flag.Bool("check", false, "change no file, and fail when a value is not current")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	u := &updater{client: http.DefaultClient, registry: registry, root: ".", check: *check, out: os.Stdout}
	if err := u.run(ctx, flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, "agentpins: "+err.Error())
		os.Exit(1)
	}
}

type updater struct {
	client   *http.Client
	registry string
	// root is the root folder of the repository.
	root  string
	check bool
	out   io.Writer
}

func (u *updater) run(ctx context.Context, names []string) error {
	var tps []officialtemplates.Template
	for _, n := range names {
		tp, ok := officialtemplates.Lookup(n)
		if !ok {
			return fmt.Errorf("no official template %q", n)
		}
		tps = append(tps, tp)
	}
	if len(names) == 0 {
		tps = officialtemplates.All()
	}
	stale := 0
	for _, tp := range tps {
		pins, err := tp.Pins()
		if err != nil {
			return err
		}
		n, err := u.template(ctx, filepath.Join(u.root, filepath.FromSlash(tp.Dockerfile())), pins)
		if err != nil {
			return fmt.Errorf("%s: %w", tp.Name, err)
		}
		stale += n
	}
	if u.check && stale > 0 {
		return fmt.Errorf("%d values are not current: run make agent-pins", stale)
	}
	return nil
}

// template updates the Dockerfile file and returns the number of values
// that were not current.
func (u *updater) template(ctx context.Context, file string, pins []officialtemplates.Pin) (int, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return 0, err
	}
	text := string(raw)
	manifests := make([]*manifest, len(pins))
	for i, p := range pins {
		if p.Package == "" {
			continue
		}
		if manifests[i], err = u.manifest(ctx, p); err != nil {
			return 0, err
		}
	}
	if err := checkDependencies(pins, manifests); err != nil {
		return 0, err
	}
	stale := 0
	for i, p := range pins {
		want := ""
		if m := manifests[i]; m != nil {
			want = m.Dist.Integrity
		} else if want, err = u.fileSum(ctx, p.URL); err != nil {
			return 0, err
		}
		if want == p.Value {
			fmt.Fprintf(u.out, "%s is current\n", p.Arg)
			continue
		}
		stale++
		if u.check {
			fmt.Fprintf(u.out, "%s is not current: %s\n", p.Arg, want)
			continue
		}
		if text, err = setArg(text, p.Arg, want); err != nil {
			return 0, fmt.Errorf("%s: %w", file, err)
		}
		fmt.Fprintf(u.out, "%s is new: %s\n", p.Arg, want)
	}
	if u.check || stale == 0 {
		return stale, nil
	}
	return stale, os.WriteFile(file, []byte(text), 0o644)
}

// manifest is the part of the package.json of a package version in the npm
// registry that the command reads.
type manifest struct {
	Dist struct {
		Integrity string `json:"integrity"`
		Tarball   string `json:"tarball"`
	} `json:"dist"`
	Dependencies         map[string]string `json:"dependencies"`
	OptionalDependencies map[string]string `json:"optionalDependencies"`
}

func (u *updater) manifest(ctx context.Context, p officialtemplates.Pin) (*manifest, error) {
	body, err := u.get(ctx, u.registry+"/"+p.Package+"/"+p.Version)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	var m manifest
	if err := json.NewDecoder(io.LimitReader(body, maxMetadata)).Decode(&m); err != nil {
		return nil, fmt.Errorf("read the metadata of %s %s: %w", p.Package, p.Version, err)
	}
	if !integrityValue.MatchString(m.Dist.Integrity) {
		return nil, fmt.Errorf("the registry has no sha512 value for %s %s: %q", p.Package, p.Version, m.Dist.Integrity)
	}
	if m.Dist.Tarball != p.URL {
		return nil, fmt.Errorf("the registry has the archive of %s %s at %q, not at %s", p.Package, p.Version, m.Dist.Tarball, p.URL)
	}
	return &m, nil
}

// integrityValue is an integrity value with one SHA-512.
var integrityValue = regexp.MustCompile(`^sha512-[A-Za-z0-9+/]{86}==$`)

// fileSum downloads a file and returns its SHA-256.
func (u *updater) fileSum(ctx context.Context, url string) (string, error) {
	body, err := u.get(ctx, url)
	if err != nil {
		return "", err
	}
	defer body.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(body, maxFile+1))
	if err != nil {
		return "", fmt.Errorf("download %s: %w", url, err)
	}
	if n > maxFile {
		return "", fmt.Errorf("the file %s is too large", url)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (u *updater) get(ctx context.Context, url string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := u.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("GET %s: HTTP status %d", url, resp.StatusCode)
	}
	return resp.Body, nil
}

// checkDependencies checks that each dependency in pins has a version that
// the other packages of the template need, and that at least one of them
// needs it. npm puts the dependencies of a dependency next to it, so each
// package counts. manifests[i] is the manifest of pins[i], or nil.
func checkDependencies(pins []officialtemplates.Pin, manifests []*manifest) error {
	for i, p := range pins {
		if p.Parent == "" {
			continue
		}
		needed := false
		for j, m := range manifests {
			if m == nil || j == i {
				continue
			}
			need, ok := m.OptionalDependencies[p.Dependency]
			if !ok {
				if need, ok = m.Dependencies[p.Dependency]; !ok {
					continue
				}
			}
			needed = true
			if err := checkVersion(p, need); err != nil {
				return fmt.Errorf("%s %s needs %s %s: %w", pins[j].Package, pins[j].Version, p.Dependency, need, err)
			}
		}
		if !needed {
			return fmt.Errorf("no package needs %s any more: change the recipe in templates/layer.go", p.Dependency)
		}
	}
	return nil
}

// checkVersion checks that p is a package that the version need of a
// package.json accepts.
func checkVersion(p officialtemplates.Pin, need string) error {
	// An alias: "npm:@openai/codex@1.2.3-linux-x64".
	if a, ok := strings.CutPrefix(need, "npm:"); ok {
		i := strings.LastIndexByte(a, '@')
		if i <= 0 || a[:i] != p.Package {
			return fmt.Errorf("the template has the package %s: change the recipe in templates/layer.go", p.Package)
		}
		need = a[i+1:]
	}
	ok, err := satisfies(p.Version, need)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("the Dockerfile has the version %s: change it, then run the command again", p.Version)
	}
	return nil
}

// satisfies tells if version is in the npm version range need. It knows an
// exact version, and "^" or "~" with a complete version.
func satisfies(version, need string) (bool, error) {
	if version == need {
		return true, nil
	}
	op := ""
	if strings.HasPrefix(need, "^") || strings.HasPrefix(need, "~") {
		op, need = need[:1], need[1:]
	}
	want, err := parseVersion(need)
	if err != nil {
		return false, errors.New("the command does not know this version range")
	}
	have, err := parseVersion(version)
	if op == "" || err != nil {
		return false, nil
	}
	// The digits that a change must keep: up to the first one that is not
	// zero for "^", and the first two for "~".
	keep := 2
	if op == "^" {
		for keep = 1; keep < 3 && want[keep-1] == 0; {
			keep++
		}
	}
	for i := range want {
		if have[i] != want[i] {
			return i >= keep && have[i] > want[i], nil
		}
	}
	return true, nil
}

// parseVersion parses "1.2.3".
func parseVersion(s string) (v [3]int, err error) {
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return v, fmt.Errorf("bad version %q", s)
	}
	for i, p := range parts {
		if v[i], err = strconv.Atoi(p); err != nil || v[i] < 0 {
			return v, fmt.Errorf("bad version %q", s)
		}
	}
	return v, nil
}

// setArg sets the value of the build argument name in a Dockerfile.
func setArg(text, name, value string) (string, error) {
	re := regexp.MustCompile(`(?m)^ARG ` + regexp.QuoteMeta(name) + `=.*$`)
	if n := len(re.FindAllStringIndex(text, -1)); n != 1 {
		return "", fmt.Errorf("%d lines with ARG %s", n, name)
	}
	return re.ReplaceAllLiteralString(text, "ARG "+name+"="+value), nil
}
