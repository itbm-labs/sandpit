package mirror

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

const (
	// headerTimeout is the time that a registry has to send the headers of
	// an answer, including the connection and the token requests.
	headerTimeout = 2 * time.Minute
	// manifestTimeout is the time that a registry has to send a manifest.
	manifestTimeout = 2 * time.Minute
	// bodyIdleTimeout is the time that a registry has to send the next
	// part of a body. A registry that sends nothing for this time stops
	// the download, so that it does not keep an upstream slot.
	bodyIdleTimeout = 2 * time.Minute
	// drainTimeout is the longest time that the mirror reads the body of
	// an error answer.
	drainTimeout = 5 * time.Second
	// authTTL is the time for which a handler keeps a connection setup
	// (the challenge of the registry and the token) for one repository.
	authTTL = 5 * time.Minute
	// maxAuth is the number of connection setups that a handler keeps.
	maxAuth = 32
	// maxRedirects is the number of redirects that the mirror follows.
	maxRedirects = 5
	// sandboxIdle is the time after which the mirror forgets the state of a
	// sandbox that sent no request.
	sandboxIdle = 10 * time.Minute
	// maxTags is the number of tags that the state of a sandbox keeps.
	maxTags = 256
	// maxSeen is the number of repositories that the state of a sandbox
	// keeps.
	maxSeen = 256
)

// manifestTypes are the manifest media types that the mirror serves.
var manifestTypes = []string{
	"application/vnd.oci.image.index.v1+json",
	"application/vnd.oci.image.manifest.v1+json",
	"application/vnd.docker.distribution.manifest.list.v2+json",
	"application/vnd.docker.distribution.manifest.v2+json",
}

// knownManifest tells if mt is a manifest media type that the mirror
// serves.
func knownManifest(mt string) bool {
	for _, t := range manifestTypes {
		if mt == t {
			return true
		}
	}
	return false
}

// mediaTypeOf returns the media type of a Content-Type or Accept item in
// lower case, without parameters.
func mediaTypeOf(s string) string {
	s, _, _ = strings.Cut(s, ";")
	return strings.ToLower(strings.TrimSpace(s))
}

// acceptTypes returns the manifest media types of the Accept headers of a
// guest, in a fixed order. It returns all known types when the headers
// name none of them, or allow all types.
func acceptTypes(values []string) []string {
	want := make([]bool, len(manifestTypes))
	var any bool
	for _, v := range values {
		if len(v) > 4096 {
			v = v[:4096]
		}
		for _, item := range strings.Split(v, ",") {
			mt := mediaTypeOf(item)
			if mt == "*/*" || mt == "application/*" {
				return manifestTypes
			}
			for i, t := range manifestTypes {
				if mt == t {
					want[i] = true
					any = true
				}
			}
		}
	}
	if !any {
		return manifestTypes
	}
	var out []string
	for i, t := range manifestTypes {
		if want[i] {
			out = append(out, t)
		}
	}
	return out
}

// checkManifest checks a manifest from a registry and returns its media
// type. The manifest must be a JSON object of at most MaxManifestBytes with
// schemaVersion 2. Its media type comes from the Content-Type of the
// answer, else from its mediaType field. Both must be a known manifest
// type, and they must agree when both are set. A Docker manifest must give
// its media type in the mediaType field, as Docker Engine requires. An
// index must have "manifests" and no "config", and an image manifest must
// have "config" and no "manifests". Thus the media type always agrees with
// the content, and a registry cannot make the cache give another media
// type for the same digest.
func checkManifest(contentType string, body []byte) (string, error) {
	if len(body) > MaxManifestBytes {
		return "", fmt.Errorf("the manifest is larger than %d bytes", MaxManifestBytes)
	}
	b := bytes.TrimLeft(body, " \t\r\n")
	if len(b) == 0 || b[0] != '{' {
		return "", errors.New("the manifest is not a JSON object")
	}
	var doc struct {
		SchemaVersion *int            `json:"schemaVersion"`
		MediaType     string          `json:"mediaType"`
		Manifests     json.RawMessage `json:"manifests"`
		Config        json.RawMessage `json:"config"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return "", errors.New("the manifest is not valid JSON")
	}
	if doc.SchemaVersion == nil || *doc.SchemaVersion != 2 {
		return "", errors.New("the manifest does not have schema version 2")
	}
	mt := mediaTypeOf(contentType)
	switch {
	case doc.MediaType != "" && !knownManifest(doc.MediaType):
		return "", errors.New("the manifest has an unknown media type")
	case knownManifest(mt):
		if doc.MediaType != "" && doc.MediaType != mt {
			return "", errors.New("the media type of the manifest does not agree with its content type")
		}
	case doc.MediaType != "":
		mt = doc.MediaType
	default:
		return "", errors.New("the manifest has an unknown media type")
	}
	if strings.HasPrefix(mt, "application/vnd.docker.") && doc.MediaType != mt {
		return "", errors.New("the Docker manifest does not give its media type")
	}
	if isIndexType(mt) != (doc.Manifests != nil) || isIndexType(mt) == (doc.Config != nil) {
		return "", errors.New("the content of the manifest does not agree with its media type")
	}
	return mt, nil
}

// isIndexType tells if mt is the media type of an index or a manifest
// list.
func isIndexType(mt string) bool {
	return mt == manifestTypes[0] || mt == manifestTypes[2]
}

// statusError tells that a registry answered with an HTTP status that the
// mirror did not expect.
type statusError struct{ status int }

func (e *statusError) Error() string { return fmt.Sprintf("the registry answered %d", e.status) }

// badUpstream tells that the answer of a registry broke a rule of the
// mirror. The reason is a fixed text of the mirror.
type badUpstream struct{ reason string }

func (e *badUpstream) Error() string { return e.reason }

var (
	errRedirect = errors.New("the registry sent too many redirects, or a redirect to a URL that is not HTTPS")
	errTimeout  = errors.New("the registry did not answer in time")
	errHTTP     = errors.New("the registry sent a URL that is not HTTPS")
)

// httpsOnly refuses each upstream request that does not use HTTPS. It also
// applies to the requests that go-containerregistry makes itself (the ping,
// the token requests and their redirects), so that a registry cannot move
// the mirror to plain HTTP.
type httpsOnly struct{ next http.RoundTripper }

func (t httpsOnly) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL == nil || r.URL.Scheme != "https" {
		if r.Body != nil {
			r.Body.Close()
		}
		return nil, errHTTP
	}
	return t.next.RoundTrip(r)
}

// statusOf returns the HTTP status that a registry answered, or 0.
func statusOf(err error) int {
	var se *statusError
	if errors.As(err, &se) {
		return se.status
	}
	var te *transport.Error
	if errors.As(err, &te) {
		return te.StatusCode
	}
	return 0
}

// describe returns a short text for an error of an upstream request. The
// text never holds a URL, a query, a header value or a text from the
// registry.
func describe(err error) string {
	var de *DeniedError
	var bu *badUpstream
	var ue *url.Error
	switch {
	case errors.As(err, &de):
		return cleanText(de.Error(), maxErrText)
	case statusOf(err) != 0:
		return fmt.Sprintf("the registry answered %d", statusOf(err))
	case errors.As(err, &bu):
		return bu.reason
	case errors.Is(err, errRedirect):
		return errRedirect.Error()
	case errors.Is(err, errHTTP):
		return errHTTP.Error()
	case errors.Is(err, errTimeout), errors.Is(err, context.DeadlineExceeded):
		return errTimeout.Error()
	case errors.Is(err, context.Canceled):
		return "the request was cancelled"
	case errors.As(err, &ue):
		if u, perr := url.Parse(ue.URL); perr == nil && u.Host != "" {
			return "the mirror cannot reach " + cleanText(u.Host, MaxRegistryLen)
		}
	}
	return "the request to the registry failed"
}

// sandboxState is the state that the handlers of one sandbox share: the
// limit of upstream requests, the tag cache and the repositories that the
// policy of the sandbox let the mirror reach.
type sandboxState struct {
	sem chan struct{}

	mu   sync.Mutex
	tags map[string]tagEntry
	seen map[string]time.Time
	used time.Time
}

// tagEntry is the answer of a registry for a tag.
type tagEntry struct {
	desc desc
	at   time.Time
}

// desc describes a manifest.
type desc struct {
	digest    string
	mediaType string
	size      int64
}

func newSandboxState() *sandboxState {
	return &sandboxState{
		sem:  make(chan struct{}, MaxFetches),
		tags: map[string]tagEntry{},
		seen: map[string]time.Time{},
	}
}

// acquire takes one of the MaxFetches upstream slots of the sandbox. It
// waits until a slot is free or ctx ends.
func (s *sandboxState) acquire(ctx context.Context) error {
	select {
	case s.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *sandboxState) release() { <-s.sem }

// touch records a request of the sandbox.
func (s *sandboxState) touch(now time.Time) {
	s.mu.Lock()
	s.used = now
	s.mu.Unlock()
}

// idle tells if the sandbox sent no request since t and has no upstream
// request now.
func (s *sandboxState) idle(t time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.used.Before(t) && len(s.sem) == 0
}

func repoKey(req Request) string { return req.Registry + "/" + req.Repo }

// markSeen records that the policy of the sandbox let the mirror reach the
// repository of the request, and that the registry answered.
func (s *sandboxState) markSeen(req Request, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.seen) >= maxSeen {
		for k, t := range s.seen {
			if now.Sub(t) >= TagTTL {
				delete(s.seen, k)
			}
		}
		if len(s.seen) >= maxSeen {
			clear(s.seen)
		}
	}
	s.seen[repoKey(req)] = now
}

// seenRecently tells if the mirror reached the repository of the request
// for the sandbox in the last TagTTL.
func (s *sandboxState) seenRecently(req Request, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.seen[repoKey(req)]
	return ok && now.Sub(t) < TagTTL && !t.After(now)
}

func (s *sandboxState) tag(key string, now time.Time) (desc, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tags[key]
	if !ok || now.Sub(t.at) >= TagTTL || t.at.After(now) {
		return desc{}, false
	}
	return t.desc, true
}

func (s *sandboxState) setTag(key string, d desc, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.tags) >= maxTags {
		for k, t := range s.tags {
			if now.Sub(t.at) >= TagTTL {
				delete(s.tags, k)
			}
		}
		if len(s.tags) >= maxTags {
			clear(s.tags)
		}
	}
	s.tags[key] = tagEntry{desc: d, at: now}
}

// sandbox returns the shared state of a sandbox, and makes it when it does
// not exist.
func (m *Mirror) sandbox(name string) *sandboxState {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.sandboxes[name]
	if !ok {
		s = newSandboxState()
		m.sandboxes[name] = s
	}
	return s
}

// Forget removes the shared state of a sandbox: its tag cache and the
// repositories that its policy let the mirror reach. Call it when the
// sandbox stops. A handler of the sandbox that still runs makes a new
// state at its next request.
func (m *Mirror) Forget(sandbox string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.sandboxes, sandbox)
}

// pruneSandboxes forgets the sandboxes that sent no request in the last
// sandboxIdle.
func (m *Mirror) pruneSandboxes() {
	t := m.now().Add(-sandboxIdle)
	m.mu.Lock()
	defer m.mu.Unlock()
	for name, s := range m.sandboxes {
		if s.idle(t) {
			delete(m.sandboxes, name)
		}
	}
}

// authEntry is a connection setup for one repository: a transport that
// adds the credentials or the token of the registry.
type authEntry struct {
	rt http.RoundTripper
	at time.Time
}

// transport returns a transport for the repository of the request. It
// pings the registry and gets a token when the registry asks for one. The
// handler keeps the transport for authTTL.
func (h *handler) transport(ctx context.Context, req Request) (http.RoundTripper, error) {
	creds := h.m.hostCredentials()
	key := repoKey(req) + "|" + strconv.FormatBool(creds)
	now := h.m.now()
	h.mu.Lock()
	if a, ok := h.auth[key]; ok && now.Sub(a.at) < authTTL && !a.at.After(now) {
		h.mu.Unlock()
		return a.rt, nil
	}
	h.mu.Unlock()
	repo, err := req.repository()
	if err != nil {
		return nil, &badUpstream{reason: "bad registry name"}
	}
	auth := authn.Anonymous
	if creds {
		a, err := authn.Resolve(ctx, h.m.kc, repo)
		if err != nil {
			// The error can hold the output of a credential helper, so
			// the log has only the registry.
			h.m.log.Warn("mirror: cannot read the host credentials; the mirror uses no credentials", "registry", req.Registry)
		} else {
			auth = a
		}
	}
	rt, err := transport.NewWithContext(ctx, repo.Registry, auth, transport.NewUserAgent(httpsOnly{h.up}, UserAgent),
		[]string{repo.Scope(transport.PullScope)})
	if err != nil {
		return nil, err
	}
	h.mu.Lock()
	if len(h.auth) >= maxAuth {
		for k, a := range h.auth {
			if now.Sub(a.at) >= authTTL {
				delete(h.auth, k)
			}
		}
		if len(h.auth) >= maxAuth {
			clear(h.auth)
		}
	}
	h.auth[key] = authEntry{rt: rt, at: now}
	h.mu.Unlock()
	return rt, nil
}

// forgetTransport removes the connection setup of the repository of the
// request, for example after the registry refused its credentials.
func (h *handler) forgetTransport(req Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, creds := range []bool{true, false} {
		delete(h.auth, repoKey(req)+"|"+strconv.FormatBool(creds))
	}
}

// checkRedirect follows at most maxRedirects redirects, and only to HTTPS
// URLs. The transport checks the policy for each new host.
func checkRedirect(r *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects || r.URL.Scheme != "https" {
		return errRedirect
	}
	return nil
}

// upstreamBody releases the upstream slot and the timer of a request when
// the caller closes the body. It stops the request when one read waits
// longer than idle for data. The time between two reads (for example a
// slow guest) does not count.
type upstreamBody struct {
	io.ReadCloser
	idle  time.Duration
	timer *time.Timer
	once  sync.Once
	done  func()
}

func (b *upstreamBody) Read(p []byte) (int, error) {
	b.timer.Reset(b.idle)
	n, err := b.ReadCloser.Read(p)
	if !b.timer.Stop() && err != nil && err != io.EOF {
		// The timer cancelled the request.
		err = errTimeout
	}
	return n, err
}

func (b *upstreamBody) Close() error {
	b.timer.Stop()
	err := b.ReadCloser.Close()
	b.once.Do(b.done)
	return err
}

// fetch sends one request to the registry of req, for the path after
// /v2/<repository>/. It holds one upstream slot of the sandbox until the
// caller closes the body of the answer. The answer has a 2xx status, or
// fetch returns a *statusError and closes the body.
func (h *handler) fetch(ctx context.Context, req Request, method, rest string, hdr http.Header) (*http.Response, error) {
	sb := h.state()
	if err := sb.acquire(ctx); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	timer := time.AfterFunc(headerTimeout, cancel)
	done := func() {
		timer.Stop()
		cancel()
		sb.release()
	}
	fail := func(err error) (*http.Response, error) {
		fired := !timer.Stop()
		done()
		if fired && contextDone(err) {
			return nil, errTimeout
		}
		return nil, err
	}
	rt, err := h.transport(ctx, req)
	if err != nil {
		return fail(err)
	}
	u := url.URL{Scheme: "https", Host: req.Registry, Path: "/v2/" + req.Repo + "/" + rest}
	hr, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
	if err != nil {
		return fail(err)
	}
	for k, v := range hdr {
		hr.Header[k] = v
	}
	client := &http.Client{Transport: rt, CheckRedirect: checkRedirect}
	resp, err := client.Do(hr)
	if err != nil {
		return fail(err)
	}
	if !timer.Stop() {
		// The timer fired after the headers came: the body is cancelled.
		resp.Body.Close()
		done()
		return nil, errTimeout
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		// Read a short error body, so that the connection can be used
		// again, but never wait long for it.
		drain := time.AfterFunc(min(drainTimeout, h.m.idle), cancel)
		io.CopyN(io.Discard, resp.Body, 4096)
		drain.Stop()
		resp.Body.Close()
		done()
		if resp.StatusCode == http.StatusUnauthorized {
			h.forgetTransport(req)
		}
		return nil, &statusError{status: resp.StatusCode}
	}
	sb.markSeen(req, h.m.now())
	idle := time.AfterFunc(h.m.idle, cancel)
	idle.Stop()
	resp.Body = &upstreamBody{ReadCloser: resp.Body, idle: h.m.idle, timer: idle, done: done}
	return resp, nil
}

// headDigest sends a HEAD request for the digest of the request, to learn
// if the repository of the request has it. A 2xx answer records the source
// for the cache.
func (h *handler) headDigest(ctx context.Context, req Request) error {
	rest := "blobs/" + req.Digest
	var hdr http.Header
	if req.Kind == KindManifest {
		rest = "manifests/" + req.Digest
		hdr = http.Header{"Accept": {strings.Join(manifestTypes, ", ")}}
	}
	resp, err := h.fetch(ctx, req, http.MethodHead, rest, hdr)
	if err != nil {
		return err
	}
	resp.Body.Close()
	h.m.addSource(req)
	return nil
}

// authorise checks that the sandbox can get the cache entry of the
// request. A registry must have confirmed the repository of the request in
// the last SourceTTL (fresh), and the policy of the sandbox must have let
// the mirror reach the repository in the last TagTTL. Else it asks the
// registry with a HEAD request.
func (h *handler) authorise(ctx context.Context, req Request, fresh bool) error {
	if fresh && h.state().seenRecently(req, h.m.now()) {
		return nil
	}
	return h.headDigest(ctx, req)
}

// resolveTag returns the manifest of a tag. It asks the registry with a
// HEAD request, or uses the answer of the last TagTTL. When the HEAD answer
// does not give the digest, it gets the manifest, and returns its body too.
func (h *handler) resolveTag(ctx context.Context, req Request, accept []string) (desc, []byte, bool, error) {
	key := repoKey(req) + ":" + req.Ref + "|" + strings.Join(accept, ",")
	sb := h.state()
	if d, ok := sb.tag(key, h.m.now()); ok {
		return d, nil, true, nil
	}
	ctx, cancel := context.WithTimeout(ctx, manifestTimeout)
	defer cancel()
	hdr := http.Header{"Accept": {strings.Join(accept, ", ")}}
	resp, err := h.fetch(ctx, req, http.MethodHead, "manifests/"+req.Ref, hdr)
	if err == nil {
		resp.Body.Close()
		if d, ok := descFromHeaders(resp.Header, resp.ContentLength); ok {
			sb.setTag(key, d, h.m.now())
			return d, nil, false, nil
		}
	} else if s := statusOf(err); s != http.StatusMethodNotAllowed && s != http.StatusNotImplemented {
		return desc{}, nil, false, err
	}
	// The registry did not give the digest: get the manifest.
	resp, err = h.fetch(ctx, req, http.MethodGet, "manifests/"+req.Ref, hdr)
	if err != nil {
		return desc{}, nil, false, err
	}
	defer resp.Body.Close()
	body, mt, err := readManifest(resp)
	if err != nil {
		return desc{}, nil, false, err
	}
	sum := sha256.Sum256(body)
	d := desc{digest: "sha256:" + hex.EncodeToString(sum[:]), mediaType: mt, size: int64(len(body))}
	sb.setTag(key, d, h.m.now())
	return d, body, false, nil
}

// descFromHeaders reads the digest, the media type and the size of a
// manifest from the headers of a HEAD answer.
func descFromHeaders(hdr http.Header, length int64) (desc, bool) {
	d := desc{
		digest:    strings.TrimSpace(hdr.Get("Docker-Content-Digest")),
		mediaType: mediaTypeOf(hdr.Get("Content-Type")),
		size:      length,
	}
	if !isDigest(d.digest) || !knownManifest(d.mediaType) || d.size <= 0 || d.size > MaxManifestBytes {
		return desc{}, false
	}
	return d, true
}

// readManifest reads and checks the manifest in an answer.
func readManifest(resp *http.Response) ([]byte, string, error) {
	if resp.ContentLength > MaxManifestBytes {
		return nil, "", &badUpstream{reason: "the manifest is too large"}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxManifestBytes+1))
	if err != nil {
		return nil, "", err
	}
	mt, err := checkManifest(resp.Header.Get("Content-Type"), body)
	if err != nil {
		return nil, "", &badUpstream{reason: err.Error()}
	}
	return body, mt, nil
}

// getManifest gets the manifest of a digest from the registry and checks
// its digest.
func (h *handler) getManifest(ctx context.Context, req Request) ([]byte, string, error) {
	ctx, cancel := context.WithTimeout(ctx, manifestTimeout)
	defer cancel()
	hdr := http.Header{"Accept": {strings.Join(manifestTypes, ", ")}}
	resp, err := h.fetch(ctx, req, http.MethodGet, "manifests/"+req.Digest, hdr)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	body, mt, err := readManifest(resp)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(body)
	if hex.EncodeToString(sum[:]) != req.hex() {
		return nil, "", &badUpstream{reason: "the manifest does not agree with its digest"}
	}
	return body, mt, nil
}
