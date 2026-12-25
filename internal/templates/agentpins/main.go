// Command agentpins updates the pinned checksums of the official agent
// templates after a change of an agent version. "make agent-pins" runs it.
//
// The pins are the build arguments with the names *_INTEGRITY* and
// *_SHA256* or *_SHA512* in templates/*/Dockerfile. For an npm package, the
// value is the integrity value of the registry. For another file, the
// command downloads the file and computes its checksum. The command also checks that the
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
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"

	"github.com/itbm-labs/sandpit/internal/templates/agentlayer"
	"github.com/itbm-labs/sandpit/internal/templates/agentversions"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// maxFile limits a file that is not in the npm registry.
const maxFile = 4 << 30

func main() {
	check := flag.Bool("check", false, "change no file, and fail when a value is not current")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	u := newUpdater(http.DefaultTransport, ".", *check, os.Stdout)
	if err := u.run(ctx, flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, "agentpins: "+err.Error())
		os.Exit(1)
	}
}

type updater struct {
	client *http.Client
	npm    *agentversions.Source
	// root is the root folder of the repository.
	root  string
	check bool
	out   io.Writer
}

func newUpdater(rt http.RoundTripper, root string, check bool, out io.Writer) *updater {
	return &updater{
		client: &http.Client{Transport: rt}, npm: agentversions.NewSource(agentlayer.New(rt)),
		root: root, check: check, out: out,
	}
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
	values, err := u.npm.Integrity(ctx, pins)
	if err != nil {
		var e *agentversions.Error
		if errors.As(err, &e) && e.Reason == agentversions.ReasonUnsupported {
			return 0, fmt.Errorf("%w: change the version in the Dockerfile, or change the recipe in templates/layer.go, and run the command again", e.Err)
		}
		return 0, err
	}
	stale := 0
	for _, p := range pins {
		want, ok := values[p.Arg]
		if !ok {
			// The vendor can have a checksum next to the file. The file
			// itself is the better source.
			if want, err = u.fileSum(ctx, p.URL, p.Algorithm); err != nil {
				return 0, err
			}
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

// fileSum downloads a file and returns its checksum. algorithm is "sha256" or
// "sha512".
func (u *updater) fileSum(ctx context.Context, url, algorithm string) (string, error) {
	body, err := u.get(ctx, url)
	if err != nil {
		return "", err
	}
	defer body.Close()
	h := sha256.New()
	if algorithm == "sha512" {
		h = sha512.New()
	}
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

// setArg sets the value of the build argument name in a Dockerfile.
func setArg(text, name, value string) (string, error) {
	re := regexp.MustCompile(`(?m)^ARG ` + regexp.QuoteMeta(name) + `=.*$`)
	if n := len(re.FindAllStringIndex(text, -1)); n != 1 {
		return "", fmt.Errorf("%d lines with ARG %s", n, name)
	}
	return re.ReplaceAllLiteralString(text, "ARG "+name+"="+value), nil
}
