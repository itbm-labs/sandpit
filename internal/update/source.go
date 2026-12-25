package update

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const (
	// apiURL gives the latest release that is not a pre-release.
	apiURL = "https://api.github.com/repos/itbm-labs/sandpit/releases/latest"
	// releasesURL has the pages and the files of the releases.
	releasesURL = "https://github.com/itbm-labs/sandpit/releases"
	// userAgent is the same for each user and each version. The GitHub API
	// needs one.
	userAgent = "sandpit"

	maxAnswer    = 4 << 20
	maxChecksums = 1 << 20
	// stallTimeout ends a download that gets no data.
	stallTimeout = time.Minute
)

// ErrNoRelease tells that the project has no release yet, or that a mirror
// has none.
var ErrNoRelease = errors.New("there is no release of Sandpit yet")

// errNotFound is the HTTP status 404.
var errNotFound = errors.New("the server has no such file")

// errRateLimit tells that the GitHub API refuses more requests from this
// network address for some time.
var errRateLimit = errors.New("the GitHub API refuses more requests from this network for now")

// Source is the place of the releases.
type Source struct {
	// api is the address of the latest release in the GitHub API. It is
	// empty for a mirror.
	api string
	// base is the address of the releases, with no "/" at its end.
	base   string
	client *http.Client
	// stall is stallTimeout. Tests make it shorter.
	stall time.Duration
}

// NewSource returns the releases on GitHub. mirror is another address with
// the same paths, or empty: the variable SANDPIT_INSTALL_URL, which
// scripts/install.sh also reads.
func NewSource(mirror string) (*Source, error) {
	s := &Source{api: apiURL, base: releasesURL, stall: stallTimeout}
	if mirror != "" {
		u, err := url.Parse(mirror)
		if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Scheme != "https" && !(u.Scheme == "http" && loopback(u)) {
			return nil, fmt.Errorf("SANDPIT_INSTALL_URL must be an https address, for example %s", releasesURL)
		}
		s.api, s.base = "", strings.TrimRight(mirror, "/")
	}
	plain := strings.HasPrefix(s.base, "http:")
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = stallTimeout
	s.client = &http.Client{Transport: tr, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		// GitHub sends a download to another host, but never to http.
		if req.URL.Scheme != "https" && !(plain && loopback(req.URL)) {
			return fmt.Errorf("the server sends the download to an address that is not https")
		}
		if len(via) >= 10 {
			return errors.New("the server sends the download to too many addresses")
		}
		return nil
	}}
	return s, nil
}

func loopback(u *url.URL) bool {
	if u.Hostname() == "localhost" {
		return true
	}
	ip := net.ParseIP(u.Hostname())
	return ip != nil && ip.IsLoopback()
}

// Page is the address of the page with the notes of a release.
func (s *Source) Page(v Version) string { return s.base + "/tag/v" + v.String() }

// InstallCommand is the command that installs the latest release with the
// installer script.
func (s *Source) InstallCommand() string {
	return "curl -fsSL " + s.base + "/latest/download/install.sh | sh"
}

// file is the address of a file of a release.
func (s *Source) file(v Version, name string) string {
	return s.base + "/download/v" + v.String() + "/" + url.PathEscape(name)
}

// Latest returns the version of the latest release that is not a
// pre-release. It asks the GitHub API. A mirror has no API, and the API
// limits the requests of a network address: then the names in checksums.txt
// of the latest release have the version.
func (s *Source) Latest(ctx context.Context) (Version, error) {
	if s.api != "" {
		v, err := s.latestAPI(ctx)
		if !errors.Is(err, errRateLimit) {
			return v, err
		}
	}
	sums, err := s.get(ctx, s.base+"/latest/download/checksums.txt", maxChecksums)
	if errors.Is(err, errNotFound) {
		return Version{}, ErrNoRelease
	}
	if err != nil {
		return Version{}, err
	}
	return latestIn(sums)
}

func (s *Source) latestAPI(ctx context.Context) (Version, error) {
	data, err := s.get(ctx, s.api, maxAnswer)
	if errors.Is(err, errNotFound) {
		return Version{}, ErrNoRelease
	}
	if err != nil {
		return Version{}, err
	}
	var r struct {
		TagName string `json:"tag_name"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return Version{}, fmt.Errorf("read the answer of the GitHub API: %w", err)
	}
	v, err := ParseVersion(r.TagName)
	if err != nil {
		return Version{}, fmt.Errorf("the latest release has a tag that is not a version: %w", err)
	}
	return v, nil
}

var tarballName = regexp.MustCompile(`^sandpit_([0-9][0-9A-Za-z.-]*)_linux_amd64\.tar\.gz$`)

// latestIn finds the version in the names of checksums.txt. Each release has
// the tarball for Linux on x86-64.
func latestIn(sums []byte) (Version, error) {
	for name := range ParseChecksums(sums) {
		if m := tarballName.FindStringSubmatch(name); m != nil {
			return ParseVersion(m[1])
		}
	}
	return Version{}, errors.New("checksums.txt of the latest release has no Sandpit files")
}

// ParseChecksums reads checksums.txt: the SHA-256 of each file, by its name.
// It leaves out each line that has another format.
func ParseChecksums(data []byte) map[string]string {
	out := map[string]string{}
	for line := range strings.Lines(string(data)) {
		sum, name, ok := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
		if !ok || len(name) < 2 || name[0] != ' ' && name[0] != '*' {
			continue
		}
		if b, err := hex.DecodeString(sum); err != nil || len(b) != 32 {
			continue
		}
		if _, dup := out[name[1:]]; !dup {
			out[name[1:]] = strings.ToLower(sum)
		}
	}
	return out
}

// get downloads a small file.
func (s *Source) get(ctx context.Context, addr string, limit int64) ([]byte, error) {
	body, _, err := s.open(ctx, addr)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", addr, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("download %s: the file is too large", addr)
	}
	return data, nil
}

// open starts a download. It returns the size of the file, or -1. The body
// ends with an error when the server sends nothing for some time.
func (s *Source) open(ctx context.Context, addr string) (io.ReadCloser, int64, error) {
	ctx, cancel := context.WithCancelCause(ctx)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, addr, nil)
	if err != nil {
		cancel(nil)
		return nil, 0, err
	}
	req.Header.Set("User-Agent", userAgent)
	// Some servers call a .tar.gz file a compressed answer. With this
	// header, Go does not unpack it.
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := s.client.Do(req)
	if err != nil {
		cancel(nil)
		return nil, 0, fmt.Errorf("download %s: %w", addr, unwrapURL(err))
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		cancel(nil)
		switch {
		case resp.StatusCode == http.StatusNotFound:
			return nil, 0, fmt.Errorf("download %s: %w", addr, errNotFound)
		case addr == s.api && (resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests):
			return nil, 0, errRateLimit
		}
		return nil, 0, fmt.Errorf("download %s: the server answered with the HTTP status %d %s", addr, resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	b := &stallBody{body: resp.Body, limit: s.stall, ctx: ctx, cancel: cancel}
	b.timer = time.AfterFunc(s.stall, func() { cancel(errStall) })
	return b, resp.ContentLength, nil
}

// unwrapURL removes the text of a *url.Error, because the messages have the
// address already.
func unwrapURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

var errStall = errors.New("the server sends no more data")

// stallBody is the body of a download. Each read starts the timer again.
type stallBody struct {
	body   io.ReadCloser
	limit  time.Duration
	timer  *time.Timer
	ctx    context.Context
	cancel context.CancelCauseFunc
}

func (b *stallBody) Read(p []byte) (int, error) {
	n, err := b.body.Read(p)
	b.timer.Reset(b.limit)
	if err != nil && err != io.EOF && errors.Is(context.Cause(b.ctx), errStall) {
		err = errStall
	}
	return n, err
}

func (b *stallBody) Close() error {
	b.timer.Stop()
	b.cancel(nil)
	return b.body.Close()
}

// The names of the files of a release for this computer.

// TarballName is the name of the tarball of a release.
func TarballName(v Version) string {
	return "sandpit_" + v.String() + "_" + runtime.GOOS + "_" + runtime.GOARCH + ".tar.gz"
}

// packageNames returns the possible names of the package of a release. A
// package writes 1.2.3-rc.1 as 1.2.3~rc.1, and an .rpm package also writes
// each other "-" as "_".
func packageNames(kind Kind, v Version) []string {
	number, pre, isPre := strings.Cut(v.String(), "-")
	tilde := func(pre string) string {
		if !isPre {
			return number
		}
		return number + "~" + pre
	}
	switch kind {
	case KindDeb:
		return []string{"sandpit_" + tilde(pre) + "_" + runtime.GOARCH + ".deb", "sandpit_" + v.String() + "_" + runtime.GOARCH + ".deb"}
	case KindRPM:
		arch := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[runtime.GOARCH]
		return []string{"sandpit-" + tilde(strings.ReplaceAll(pre, "-", "_")) + "-1." + arch + ".rpm",
			"sandpit-" + v.String() + "-1." + arch + ".rpm", "sandpit_" + v.String() + "_" + runtime.GOARCH + ".rpm"}
	}
	return nil
}
