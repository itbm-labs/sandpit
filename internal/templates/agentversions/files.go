package agentversions

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// The agents in this file are not in the npm registry. Their vendors have
// the SHA-256 of each file next to it.

// maxFileMetadata limits the metadata of a download host. A release of
// GitHub with 100 files has less than 300 KiB.
const maxFileMetadata = 4 << 20

var sha256Value = regexp.MustCompile(`^[0-9a-f]{64}$`)

// kiro finds the versions of Kiro CLI on its download host.
type kiro struct{}

func (kiro) latest(ctx context.Context, s *Source, tp officialtemplates.Template) (string, error) {
	b, err := s.docs.Document(ctx, "the version list of "+tp.Agent, "https://prod.download.cli.kiro.dev/stable/latest/manifest.json", tp.Hosts, maxFileMetadata)
	if err != nil {
		return "", err
	}
	var m struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return "", fail(ReasonMetadata, "read the version list: %w", err)
	}
	return m.Version, nil
}

func (kiro) release(ctx context.Context, s *Source, tp officialtemplates.Template, version string) (map[string]string, error) {
	pins, err := versionPins(tp, version)
	if err != nil {
		return nil, err
	}
	sums := make([]string, len(pins))
	err = each(ctx, len(pins), func(ctx context.Context, i int) error {
		b, err := s.docs.Document(ctx, "the checksum of "+tp.Agent+" "+version, pins[i].URL+".sha256", tp.Hosts, 4<<10)
		if err != nil {
			// The host gives the status 403 for a file that does not exist.
			return notFound(err, http.StatusNotFound, http.StatusForbidden)
		}
		sums[i], err = parseChecksum(b)
		return err
	})
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for i, p := range pins {
		out[p.Arg] = sums[i]
	}
	return out, nil
}

// parseChecksum reads a file of the command sha256sum: the checksum, and
// maybe the name of the file.
func parseChecksum(b []byte) (string, error) {
	f := strings.Fields(string(b))
	if len(f) == 0 || !sha256Value.MatchString(f[0]) {
		return "", fail(ReasonMetadata, "the checksum file has no SHA-256 value")
	}
	return f[0], nil
}

// dockerAgent finds the versions of Docker Agent in its GitHub releases.
type dockerAgent struct{}

const (
	dockerAgentReleases = "https://api.github.com/repos/docker/docker-agent/releases/"
	githubAPIHost       = "api.github.com:443"
)

// githubRelease is the part of a release of the GitHub API that this
// package reads.
type githubRelease struct {
	TagName string `json:"tag_name"`
	Assets  []struct {
		URL string `json:"browser_download_url"`
		// Digest is "sha256:" and the value. It is null for an old file.
		Digest string `json:"digest"`
	} `json:"assets"`
}

func (dockerAgent) latest(ctx context.Context, s *Source, tp officialtemplates.Template) (string, error) {
	r, err := s.githubRelease(ctx, tp, "latest")
	if err != nil {
		return "", err
	}
	return r.TagName, nil
}

func (dockerAgent) release(ctx context.Context, s *Source, tp officialtemplates.Template, version string) (map[string]string, error) {
	pins, err := versionPins(tp, version)
	if err != nil {
		return nil, err
	}
	r, err := s.githubRelease(ctx, tp, "tags/"+version)
	if err != nil {
		return nil, notFound(err, http.StatusNotFound)
	}
	if r.TagName != version {
		return nil, fail(ReasonMetadata, "the release has the tag %q", clip(r.TagName))
	}
	return r.sums(pins)
}

// githubRelease gets a release: "latest", or "tags/" and a tag.
func (s *Source) githubRelease(ctx context.Context, tp officialtemplates.Template, name string) (*githubRelease, error) {
	b, err := s.docs.Document(ctx, "the release of "+tp.Agent, dockerAgentReleases+name, []string{githubAPIHost}, maxFileMetadata)
	if err != nil {
		return nil, err
	}
	var r githubRelease
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fail(ReasonMetadata, "read the release: %w", err)
	}
	return &r, nil
}

// sums returns the SHA-256 of each file of pins.
func (r *githubRelease) sums(pins []officialtemplates.Pin) (map[string]string, error) {
	byURL := map[string]string{}
	for _, a := range r.Assets {
		byURL[a.URL] = a.Digest
	}
	out := map[string]string{}
	for _, p := range pins {
		d, ok := byURL[p.URL]
		if !ok {
			return nil, fail(ReasonUnsupported, "the release has no file %s", p.URL)
		}
		v, ok := strings.CutPrefix(d, "sha256:")
		if !ok || !sha256Value.MatchString(v) {
			return nil, fail(ReasonUnsupported, "GitHub has no SHA-256 value for %s", p.URL)
		}
		out[p.Arg] = v
	}
	return out, nil
}

// versionPins returns the pins of tp for version. All of them are files
// with no npm package.
func versionPins(tp officialtemplates.Template, version string) ([]officialtemplates.Pin, error) {
	arg, err := tp.VersionArg()
	if err != nil {
		return nil, err
	}
	pins, err := tp.PinsWith(map[string]string{arg: version})
	if err != nil {
		return nil, err
	}
	for _, p := range pins {
		if p.Package != "" {
			return nil, fmt.Errorf("the %s template has an npm package", tp.Name)
		}
	}
	return pins, nil
}
