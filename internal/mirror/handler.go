package mirror

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// maxPathText is the longest path in an Access record.
	maxPathText = 512
	// copyBuffer is the size of each of the two buffers of a blob copy.
	copyBuffer = 32 << 10
	// apiVersion is the value of the Docker-Distribution-Api-Version
	// header.
	apiVersion = "registry/2.0"
)

// Distribution error codes that the mirror sends.
const (
	codeDenied          = "DENIED"
	codeManifestUnknown = "MANIFEST_UNKNOWN"
	codeBlobUnknown     = "BLOB_UNKNOWN"
	codeNameUnknown     = "NAME_UNKNOWN"
	codeNameInvalid     = "NAME_INVALID"
	codeUnsupported     = "UNSUPPORTED"
	codeTooMany         = "TOOMANYREQUESTS"
	codeUnavailable     = "UNAVAILABLE"
	codeRangeInvalid    = "RANGE_INVALID"
)

var (
	errMismatch = errors.New("the data does not agree with its digest")
	errTooLarge = errors.New("the blob is larger than the registry said, or larger than the limit")
	errShort    = errors.New("the blob is smaller than the registry said")
	errGuest    = errors.New("the guest closed the connection")
)

// handler serves the requests of one sandbox.
type handler struct {
	m   *Mirror
	up  http.RoundTripper
	rec func(Access)
	// sb is the state of a Handler. A SandboxHandler uses the state of its
	// name in the Mirror.
	sb *sandboxState
	// name is the sandbox of a SandboxHandler, else "".
	name string
	// local is the source of a BuilderHandler, or nil.
	local LocalImages

	mu   sync.Mutex
	auth map[string]authEntry
}

// Handler returns the HTTP handler of the mirror for one sandbox. The
// handler sends each request to a registry through up, and gives one
// Access to rec after each request of the guest (rec can be nil).
//
// up must check the policy of the sandbox for each host, and return a
// *DeniedError when the policy refuses a host. It must verify TLS. The
// mirror adds the credentials of the host user itself, so up must not
// add credentials. A nil up refuses each request.
//
// The handler holds the MaxFetches limit, the tag cache and the policy
// checks of the sandbox. Use one handler for each sandbox, or use
// SandboxHandler when a caller makes more than one handler for a sandbox.
func (m *Mirror) Handler(up http.RoundTripper, rec func(Access)) http.Handler {
	if up == nil {
		up = noUpstream{}
	}
	return &handler{m: m, up: up, rec: rec, sb: newSandboxState(), auth: map[string]authEntry{}}
}

// SandboxHandler is Handler for a named sandbox. All handlers of one
// sandbox name share the MaxFetches limit, the tag cache and the policy
// checks. Call Forget when the sandbox stops.
func (m *Mirror) SandboxHandler(sandbox string, up http.RoundTripper, rec func(Access)) http.Handler {
	if up == nil {
		up = noUpstream{}
	}
	return &handler{m: m, up: up, rec: rec, name: sandbox, auth: map[string]authEntry{}}
}

// noUpstream is the transport of a handler that got no transport: it
// refuses each request.
type noUpstream struct{}

func (noUpstream) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, &badUpstream{reason: "the mirror has no connection to registries"}
}

// state returns the shared state of the sandbox of the handler. For a
// SandboxHandler, a state that Forget or the idle pass removed comes back
// as a new state.
func (h *handler) state() *sandboxState {
	if h.name == "" {
		return h.sb
	}
	return h.m.sandbox(h.name)
}

// recorder counts the status and the body bytes of an answer.
type recorder struct {
	http.ResponseWriter
	status int
	bytes  int64
}

func (r *recorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(p)
	r.bytes += int64(n)
	return n, err
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (h *handler) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	w := &recorder{ResponseWriter: rw}
	a := &Access{Method: cleanText(r.Method, 16), Path: cleanText(r.URL.Path, maxPathText), Kind: KindOther}
	defer func() {
		a.Status, a.Bytes = w.status, w.bytes
		if h.rec != nil {
			h.rec(*a)
		}
	}()
	h.state().touch(h.m.now())
	w.Header().Set("Docker-Distribution-Api-Version", apiVersion)
	req, err := ParseRequest(r.Method, r.URL.Path, r.URL.RawQuery)
	if err != nil {
		h.refuse(w, a, err)
		return
	}
	a.Kind, a.Registry, a.Repo, a.Ref = req.Kind, req.Registry, req.Repo, req.Ref
	// The images of the host have the names that the user gave.
	if req.Kind != KindPing && h.serveLocal(w, r, req, a) {
		return
	}
	if req.Kind != KindPing && h.m.opts.Upstreams != nil {
		req.Registry, req.Repo, _ = h.m.opts.Upstreams().Place(req.Registry, req.Repo)
		a.Registry, a.Repo = req.Registry, req.Repo
	}
	switch req.Kind {
	case KindPing:
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Length", "2")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			io.WriteString(w, "{}")
		}
	case KindManifest:
		h.serveManifest(w, r, req, a)
	case KindBlob:
		h.serveBlob(w, r, req, a)
	}
}

// refuse answers a request that ParseRequest refused.
func (h *handler) refuse(w http.ResponseWriter, a *Access, err error) {
	a.Error = cleanText(err.Error(), maxErrText)
	switch {
	case errors.Is(err, ErrMethod):
		w.Header().Set("Allow", "GET, HEAD")
		writeError(w, http.StatusMethodNotAllowed, codeUnsupported, "The mirror allows only GET and HEAD.")
	case errors.Is(err, ErrInvalid):
		writeError(w, http.StatusBadRequest, codeNameInvalid, cleanText(err.Error(), maxErrText))
	default:
		writeError(w, http.StatusNotFound, codeNameUnknown, "The mirror does not serve this request.")
	}
}

// fail answers a request whose upstream request failed.
func (h *handler) fail(w http.ResponseWriter, req Request, a *Access, err error) {
	a.Error = describe(err)
	h.m.log.Debug("mirror: request failed", "registry", req.Registry, "repo", req.Repo, "kind", req.Kind, "err", a.Error)
	var de *DeniedError
	if errors.As(err, &de) {
		writeError(w, http.StatusForbidden, codeDenied, de.guestText())
		return
	}
	switch s := statusOf(err); s {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		code, what := codeBlobUnknown, "blob"
		if req.Kind == KindManifest {
			code, what = codeManifestUnknown, "manifest"
		}
		writeError(w, http.StatusNotFound, code,
			fmt.Sprintf("The registry did not give this %s to the mirror (status %d).", what, s))
	case http.StatusTooManyRequests:
		writeError(w, http.StatusTooManyRequests, codeTooMany, "The registry refused the request: too many requests.")
	case http.StatusRequestedRangeNotSatisfiable:
		writeError(w, http.StatusRequestedRangeNotSatisfiable, codeRangeInvalid, "The registry refused the range of the request.")
	default:
		writeError(w, http.StatusBadGateway, codeUnavailable, "The mirror cannot get this request from the registry: "+a.Error+".")
	}
}

// writeError writes a Distribution error.
func writeError(w http.ResponseWriter, status int, code, msg string) {
	type item struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	b, _ := json.Marshal(struct {
		Errors []item `json:"errors"`
	}{[]item{{Code: code, Message: msg}}})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.WriteHeader(status)
	w.Write(b)
}

// manifestHeaders sets the headers of a manifest answer.
func manifestHeaders(w http.ResponseWriter, d desc) {
	w.Header().Set("Content-Type", d.mediaType)
	w.Header().Set("Content-Length", strconv.FormatInt(d.size, 10))
	w.Header().Set("Docker-Content-Digest", d.digest)
}

// writeManifest answers with a manifest.
func writeManifest(w http.ResponseWriter, r *http.Request, d desc, body []byte) {
	manifestHeaders(w, d)
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		w.Write(body)
	}
}

// serveManifest serves a manifest by tag or by digest.
func (h *handler) serveManifest(w http.ResponseWriter, r *http.Request, req Request, a *Access) {
	ctx := r.Context()
	if req.Digest == "" {
		d, body, hit, err := h.resolveTag(ctx, req, acceptTypes(r.Header.Values("Accept")))
		if err != nil {
			h.fail(w, req, a, err)
			return
		}
		a.Cached = hit
		req.Digest = d.digest
		if !hit {
			// The registry said that the tag of this repository has the
			// digest: this confirms the repository for a cache entry.
			h.m.addSource(req)
		}
		if r.Method == http.MethodHead {
			manifestHeaders(w, d)
			w.WriteHeader(http.StatusOK)
			return
		}
		if body != nil {
			if h.m.maxBytes() > 0 {
				h.m.keep(req, d.mediaType, body)
			}
			writeManifest(w, r, d, body)
			return
		}
	}
	if h.m.maxBytes() > 0 {
		// An entry that the mirror kept as a blob is not a manifest for
		// the cache, also when the digest is the same: the registry must
		// give the manifest and its media type.
		if c, ok := h.m.lookup(req); ok && knownManifest(c.mediaType) {
			if err := h.authorise(ctx, req, c.fresh); err != nil {
				h.fail(w, req, a, err)
				return
			}
			if r.Method == http.MethodHead {
				a.Cached = true
				h.m.touch(req.hex())
				manifestHeaders(w, desc{digest: req.Digest, mediaType: c.mediaType, size: c.size})
				w.WriteHeader(http.StatusOK)
				return
			}
			if body, mt, ok := h.cachedManifest(req); ok {
				a.Cached = true
				writeManifest(w, r, desc{digest: req.Digest, mediaType: mt, size: int64(len(body))}, body)
				return
			}
		}
	}
	// The answer comes from the registry, also when the digest of the tag
	// came from the tag cache.
	a.Cached = false
	if r.Method == http.MethodHead {
		h.headManifest(w, r, req, a)
		return
	}
	body, mt, err := h.getManifest(ctx, req)
	if err != nil {
		h.fail(w, req, a, err)
		return
	}
	if h.m.maxBytes() > 0 {
		h.m.keep(req, mt, body)
	}
	writeManifest(w, r, desc{digest: req.Digest, mediaType: mt, size: int64(len(body))}, body)
}

// cachedManifest reads a manifest from the cache and checks its digest. It
// drops an entry whose file is bad. It does not use an entry that the
// mirror kept as a blob.
func (h *handler) cachedManifest(req Request) ([]byte, string, bool) {
	rd, c, ok := h.m.open(req.hex())
	if !ok {
		return nil, "", false
	}
	defer rd.Close()
	if !knownManifest(c.mediaType) {
		return nil, "", false
	}
	body, err := io.ReadAll(io.LimitReader(rd, MaxManifestBytes+1))
	sum := sha256.Sum256(body)
	if err != nil || int64(len(body)) != c.size || hex.EncodeToString(sum[:]) != req.hex() {
		h.m.log.Warn("mirror: dropped a bad cache entry", "digest", req.Digest)
		rd.Close()
		h.m.drop(req.hex())
		return nil, "", false
	}
	return body, c.mediaType, true
}

// headManifest answers a HEAD request for a manifest digest that is not in
// the cache, with a HEAD request to the registry.
func (h *handler) headManifest(w http.ResponseWriter, r *http.Request, req Request, a *Access) {
	hdr := http.Header{"Accept": {strings.Join(manifestTypes, ", ")}}
	resp, err := h.fetch(r.Context(), req, http.MethodHead, "manifests/"+req.Digest, hdr)
	if err != nil {
		h.fail(w, req, a, err)
		return
	}
	resp.Body.Close()
	d, ok := descFromHeaders(resp.Header, resp.ContentLength)
	if !ok || d.digest != req.Digest {
		h.fail(w, req, a, &badUpstream{reason: "the registry sent bad manifest headers"})
		return
	}
	manifestHeaders(w, d)
	w.WriteHeader(http.StatusOK)
}

// blobHeaders sets the headers of a blob answer.
func blobHeaders(w http.ResponseWriter, req Request) {
	w.Header().Set("Content-Type", blobMediaType)
	w.Header().Set("Docker-Content-Digest", req.Digest)
	w.Header().Set("Etag", `"`+req.Digest+`"`)
}

// serveBlob serves a blob from the cache or from the registry.
func (h *handler) serveBlob(w http.ResponseWriter, r *http.Request, req Request, a *Access) {
	ctx := r.Context()
	rangeHdr, ranged := parseRange(r.Header.Get("Range"))
	if h.m.maxBytes() > 0 {
		if c, ok := h.m.lookup(req); ok {
			if err := h.authorise(ctx, req, c.fresh); err != nil {
				h.fail(w, req, a, err)
				return
			}
			if rd, c, ok := h.m.open(req.hex()); ok {
				defer rd.Close()
				a.Cached = true
				blobHeaders(w, req)
				if r.Method == http.MethodHead || r.Header.Get("Range") != "" {
					http.ServeContent(w, r, "", time.Time{}, rd)
					return
				}
				w.Header().Set("Content-Length", strconv.FormatInt(c.size, 10))
				w.WriteHeader(http.StatusOK)
				if _, err := copyVerified(w, rd, req, c.size, nil, nil); err != nil {
					a.Error = err.Error()
					if errors.Is(err, errMismatch) || errors.Is(err, errTooLarge) || errors.Is(err, errShort) {
						h.m.log.Warn("mirror: dropped a bad cache entry", "digest", req.Digest)
						rd.Close()
						h.m.drop(req.hex())
					}
					panic(http.ErrAbortHandler)
				}
				return
			}
		}
	}
	if r.Method == http.MethodHead {
		h.headBlob(w, r, req, a)
		return
	}
	var hdr http.Header
	if ranged {
		hdr = http.Header{"Range": {rangeHdr}}
	}
	resp, err := h.fetch(ctx, req, http.MethodGet, "blobs/"+req.Digest, hdr)
	if err != nil {
		h.fail(w, req, a, err)
		return
	}
	defer resp.Body.Close()
	size := resp.ContentLength
	if size > MaxBlobBytes {
		h.fail(w, req, a, &badUpstream{reason: "the blob is larger than the limit of the mirror"})
		return
	}
	if resp.StatusCode == http.StatusPartialContent && ranged {
		h.partialBlob(w, resp, req, a)
		return
	}
	if resp.StatusCode != http.StatusOK {
		h.fail(w, req, a, &statusError{status: resp.StatusCode})
		return
	}
	var cw *writer
	if h.m.maxBytes() > 0 {
		cw = h.m.newWriter(size)
	}
	blobHeaders(w, req)
	if size >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	}
	w.WriteHeader(http.StatusOK)
	var sink io.Writer
	var verified func(int64)
	if cw != nil {
		// Add the entry before the guest gets the last part. Then the
		// next request of the guest finds it in the cache.
		sink = cw
		verified = func(n int64) { cw.commit(req, blobMediaType, n) }
	}
	_, err = copyVerified(w, resp.Body, req, size, sink, verified)
	if err != nil {
		if cw != nil {
			cw.abort()
		}
		if errors.Is(err, errGuest) {
			a.Error = err.Error()
			return
		}
		if ctx.Err() != nil {
			// The guest closed the connection, or the gateway stops.
			a.Error = "the request was cancelled"
		} else {
			a.Error = describeCopy(err)
			h.m.log.Warn("mirror: stopped a blob download", "registry", req.Registry, "repo", req.Repo, "digest", req.Digest, "err", a.Error)
		}
		// Close the connection, so that the guest cannot take the
		// partial body as complete.
		panic(http.ErrAbortHandler)
	}
}

// describeCopy returns a short text for an error of copyVerified.
func describeCopy(err error) string {
	switch {
	case errors.Is(err, errMismatch), errors.Is(err, errTooLarge), errors.Is(err, errShort), errors.Is(err, errGuest):
		return err.Error()
	}
	return "the registry stopped the download: " + describe(err)
}

// headBlob answers a HEAD request for a blob that is not in the cache,
// with a HEAD request to the registry.
func (h *handler) headBlob(w http.ResponseWriter, r *http.Request, req Request, a *Access) {
	resp, err := h.fetch(r.Context(), req, http.MethodHead, "blobs/"+req.Digest, nil)
	if err != nil {
		h.fail(w, req, a, err)
		return
	}
	resp.Body.Close()
	if resp.ContentLength < 0 || resp.ContentLength > MaxBlobBytes {
		h.fail(w, req, a, &badUpstream{reason: "the registry sent bad blob headers"})
		return
	}
	blobHeaders(w, req)
	w.Header().Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
	w.WriteHeader(http.StatusOK)
}

// partialBlob passes a partial answer (206) of the registry to the guest.
// The mirror cannot check the digest of a part, and does not keep it.
func (h *handler) partialBlob(w http.ResponseWriter, resp *http.Response, req Request, a *Access) {
	cr := resp.Header.Get("Content-Range")
	if !isContentRange(cr) || resp.ContentLength < 0 {
		h.fail(w, req, a, &badUpstream{reason: "the registry sent a bad partial answer"})
		return
	}
	blobHeaders(w, req)
	w.Header().Set("Content-Range", cr)
	w.Header().Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
	w.WriteHeader(http.StatusPartialContent)
	n, err := io.Copy(w, io.LimitReader(resp.Body, resp.ContentLength))
	if err == nil && n != resp.ContentLength {
		err = errShort
	}
	if err != nil {
		a.Error = describeCopy(err)
		panic(http.ErrAbortHandler)
	}
}

// copyVerified copies a blob of the given size (-1 when not known) from src
// to the guest and to sink. It hashes the data, and holds back the last
// part until it checked the size and the digest, so that the guest never
// gets a complete body with bad data. Errors of sink never stop the copy.
// When verified is not nil, copyVerified calls it after the check and
// before it sends the last part.
func copyVerified(dst io.Writer, src io.Reader, req Request, size int64, sink io.Writer, verified func(n int64)) (int64, error) {
	hs := sha256.New()
	bufs := [2][]byte{make([]byte, copyBuffer), make([]byte, copyBuffer)}
	var held []byte
	var n int64
	cur := 0
	for {
		k, rerr := src.Read(bufs[cur])
		if k > 0 {
			n += int64(k)
			if n > MaxBlobBytes || size >= 0 && n > size {
				return n, errTooLarge
			}
			hs.Write(bufs[cur][:k])
			if sink != nil {
				sink.Write(bufs[cur][:k])
			}
			if len(held) > 0 {
				if _, err := dst.Write(held); err != nil {
					return n, errGuest
				}
			}
			held = bufs[cur][:k]
			cur = 1 - cur
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return n, rerr
		}
	}
	if size >= 0 && n != size {
		return n, errShort
	}
	if hex.EncodeToString(hs.Sum(nil)) != req.hex() {
		return n, errMismatch
	}
	if verified != nil {
		verified(n)
	}
	if len(held) > 0 {
		if _, err := dst.Write(held); err != nil {
			return n, errGuest
		}
	}
	return n, nil
}

// parseRange checks a Range header of a guest. The mirror passes only one
// byte range ("bytes=START-" or "bytes=START-END") to a registry. It
// returns false for no header and for any other form.
func parseRange(s string) (string, bool) {
	spec, ok := strings.CutPrefix(s, "bytes=")
	if !ok {
		return "", false
	}
	first, last, ok := strings.Cut(spec, "-")
	if !ok || !isDecimal(first) || last != "" && !isDecimal(last) {
		return "", false
	}
	start, err1 := strconv.ParseInt(first, 10, 64)
	if err1 != nil {
		return "", false
	}
	if last != "" {
		end, err := strconv.ParseInt(last, 10, 64)
		if err != nil || end < start {
			return "", false
		}
	}
	return "bytes=" + first + "-" + last, true
}

// isContentRange tells if s is "bytes START-END/SIZE" or
// "bytes START-END/*".
func isContentRange(s string) bool {
	spec, ok := strings.CutPrefix(s, "bytes ")
	if !ok {
		return false
	}
	rng, total, ok := strings.Cut(spec, "/")
	if !ok || total != "*" && !isDecimal(total) {
		return false
	}
	first, last, ok := strings.Cut(rng, "-")
	return ok && isDecimal(first) && isDecimal(last)
}

// isDecimal tells if s is 1 to 19 decimal digits.
func isDecimal(s string) bool {
	if s == "" || len(s) > 19 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
