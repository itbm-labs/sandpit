package update

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/updater"
	"github.com/wailsapp/wails/v3/pkg/updater/providers/endpoint"
)

// providerName is the name of the provider in the Wails updater.
const providerName = "sandpit"

// artifactURLKey is the key in the release metadata where the endpoint
// provider of the Wails updater keeps the URL of the artefact.
const artifactURLKey = "endpoint.artifact.url"

// maxRedirects is the largest number of redirects of one request.
const maxRedirects = 10

// provider is the update source of the Wails updater. It uses the
// endpoint provider of Wails for the manifest URL of the channel that is
// selected at the time of each check, and it refuses each release that
// does not pass these checks:
//
//   - the manifest names the channel of the check;
//   - the version is a semantic version;
//   - the artefact URL is an https URL;
//   - the artefact has a SHA-256 digest, an ed25519 signature of the
//     digest and a size of at most MaxArtifactSize;
//   - the release key of the app agrees with the signature of the digest
//     and with the statement signature (see Statement), which also binds
//     the file name that the Wails updater uses to unpack an archive.
//
// The Wails updater checks the digest and its signature again after the
// download. A download that sends more bytes than the manifest gives
// stops.
type provider struct {
	url     string
	pub     ed25519.PublicKey
	client  *http.Client
	channel func() string
	// progress gets the progress of a download.
	progress func(written, total int64)

	mu        sync.Mutex
	endpoints map[string]*endpoint.Provider
	lastErr   error
}

var _ updater.Provider = (*provider)(nil)

// Name implements updater.Provider.
func (p *provider) Name() string { return providerName }

// endpointFor returns the endpoint provider of a channel.
func (p *provider) endpointFor(channel string) (*endpoint.Provider, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if e := p.endpoints[channel]; e != nil {
		return e, nil
	}
	e, err := endpoint.New(endpoint.Config{URL: p.url, Channel: channel, HTTPClient: p.client})
	if err != nil {
		return nil, err
	}
	if p.endpoints == nil {
		p.endpoints = map[string]*endpoint.Provider{}
	}
	p.endpoints[channel] = e
	return e, nil
}

// fail records the error of the last check, so that the status shows it
// in the words of this package.
func (p *provider) fail(err error) error {
	p.mu.Lock()
	p.lastErr = err
	p.mu.Unlock()
	return err
}

// takeErr returns and forgets the error of the last check.
func (p *provider) takeErr() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	err := p.lastErr
	p.lastErr = nil
	return err
}

// Check implements updater.Provider.
func (p *provider) Check(ctx context.Context, req updater.CheckRequest) (*updater.Release, error) {
	p.takeErr()
	channel := p.channel()
	if !ValidChannel(channel) {
		return nil, p.fail(errors.New("the update channel is off"))
	}
	e, err := p.endpointFor(channel)
	if err != nil {
		return nil, p.fail(err)
	}
	rel, err := e.Check(ctx, req)
	if err != nil {
		return nil, p.fail(fetchError("the update manifest", err))
	}
	if rel == nil {
		return nil, nil
	}
	if err := checkRelease(p.pub, channel, req, rel); err != nil {
		return nil, p.fail(err)
	}
	return rel, nil
}

// checkRelease checks a release that the endpoint provider found for a
// check on a channel. rel comes from the network: each field is
// untrusted.
func checkRelease(pub ed25519.PublicKey, channel string, req updater.CheckRequest, rel *updater.Release) error {
	if len(pub) != ed25519.PublicKeySize {
		return ErrNoKey
	}
	if rel.Channel != channel {
		return fmt.Errorf("the update manifest is not for the %s channel", channel)
	}
	if !ValidVersion(rel.Version) {
		return errors.New("the version in the update manifest is not a semantic version")
	}
	if len(rel.Notes) > MaxNotes {
		return fmt.Errorf("the release notes have more than %d bytes", MaxNotes)
	}
	raw, _ := rel.Metadata[artifactURLKey].(string)
	if err := CheckArtifactURL(raw); err != nil {
		return err
	}
	v := rel.Verification
	if v == nil || v.DigestAlgo != DigestAlgo || len(v.Digest) != sha256.Size ||
		v.SignatureAlgo != SignatureAlgo || len(v.Signature) != ed25519.SignatureSize {
		return fmt.Errorf("the artefact has no %s digest or no %s signature", DigestAlgo, SignatureAlgo)
	}
	if rel.Artifact.Size <= 0 || rel.Artifact.Size > MaxArtifactSize {
		return fmt.Errorf("the size of the artefact must be from 1 byte to %d bytes", int64(MaxArtifactSize))
	}
	if !ed25519.Verify(pub, v.Digest, v.Signature) {
		return errors.New("the artefact signature does not agree with the release key of this app")
	}
	sigs, _ := rel.Metadata[MetadataSignatures].(map[string]any)
	s, _ := sigs[req.Platform+"/"+req.Arch].(string)
	sig, ok := decodeB64(s)
	if !ok || s == "" {
		return errors.New("the update manifest has no release signature for this computer")
	}
	st := Statement{
		Channel:  channel,
		Version:  rel.Version,
		Platform: req.Platform,
		Arch:     req.Arch,
		Filename: rel.Artifact.Filename,
		Size:     rel.Artifact.Size,
		SHA256:   v.Digest,
		Notes:    rel.Notes,
	}
	return st.Verify(pub, sig)
}

// Download implements updater.Provider.
func (p *provider) Download(ctx context.Context, rel *updater.Release, dst io.Writer, onProgress func(written, total int64)) error {
	if rel == nil {
		return errors.New("no release to download")
	}
	raw, _ := rel.Metadata[artifactURLKey].(string)
	if err := CheckArtifactURL(raw); err != nil {
		return err
	}
	if rel.Artifact.Size <= 0 || rel.Artifact.Size > MaxArtifactSize {
		return fmt.Errorf("the size of the artefact must be from 1 byte to %d bytes", int64(MaxArtifactSize))
	}
	e, err := p.endpointFor(rel.Channel)
	if err != nil {
		return err
	}
	lw := &limitWriter{w: dst, left: rel.Artifact.Size}
	progress := func(written, total int64) {
		onProgress(written, total)
		if p.progress != nil {
			p.progress(written, total)
		}
	}
	if err := e.Download(ctx, rel, lw, progress); err != nil {
		if lw.over {
			return errTooLarge
		}
		return fetchError("the artefact", err)
	}
	return nil
}

// errTooLarge is the error of a download that sends more bytes than the
// manifest gives.
var errTooLarge = errors.New("the server sent more bytes than the update manifest gives")

// limitWriter writes at most left bytes to w.
type limitWriter struct {
	w    io.Writer
	left int64
	over bool
}

func (l *limitWriter) Write(b []byte) (int, error) {
	if int64(len(b)) > l.left {
		l.over = true
		return 0, errTooLarge
	}
	n, err := l.w.Write(b)
	l.left -= int64(n)
	return n, err
}

// fetchError makes the error of a request to the update server. The URL
// of a request can have a query with a token, for example the signed
// URL of a redirect, so the error names only the host.
func fetchError(what string, err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		host := ""
		if u, perr := url.Parse(ue.URL); perr == nil {
			host = u.Hostname()
		}
		inner := ue.Err
		if errors.Is(inner, context.DeadlineExceeded) || ue.Timeout() {
			inner = errors.New("the server did not answer in time")
		}
		if host == "" {
			return fmt.Errorf("cannot get %s: %v", what, inner)
		}
		return fmt.Errorf("cannot get %s from %s: %v", what, host, inner)
	}
	msg := strings.TrimPrefix(err.Error(), "endpoint: ")
	return fmt.Errorf("cannot get %s: %s", what, msg)
}

// newHTTPClient returns the HTTP client of the updater. It uses the proxy
// of the environment, follows only https redirects and has no total time
// limit, so that a slow download can end. Each request has the context
// of its step as its time limit.
func newHTTPClient(base *http.Client) *http.Client {
	var c http.Client
	if base != nil {
		c = *base
	} else {
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.ResponseHeaderTimeout = 30 * time.Second
		c.Transport = t
	}
	c.CheckRedirect = httpsRedirect
	return &c
}

// httpsRedirect follows at most maxRedirects redirects, and only to https
// URLs.
func httpsRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return fmt.Errorf("stopped after %d redirects", maxRedirects)
	}
	if req.URL.Scheme != "https" {
		return errors.New("the server sent a redirect to a URL that is not https")
	}
	return nil
}
