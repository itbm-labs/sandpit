package server

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// Limits of the idempotency cache.
const (
	// idemTTL is how long the daemon keeps a first response.
	idemTTL = 24 * time.Hour
	// idemMaxEntries is the largest number of kept responses.
	idemMaxEntries = 4096
	// idemMaxBody is the largest response body that the cache keeps. The
	// cache does not keep a larger response, so a repeated request runs
	// again.
	idemMaxBody = 256 << 10
	// idemMaxBytes is the largest sum of kept response bodies.
	idemMaxBytes = 32 << 20
	// idemMaxWait is how long a repeated request waits for the first
	// request with the same key.
	idemMaxWait = 2 * time.Minute
	// maxIdemKey is the longest Idempotency-Key (see the OpenAPI file).
	maxIdemKey = 255
)

// idemEntry is one request key. It is in flight until done is closed.
type idemEntry struct {
	key string
	// fp is the SHA-256 of the query and the body of the first request.
	fp   [32]byte
	done chan struct{}

	// The fields below are set when done is closed and stored is true.
	stored  bool
	status  int
	header  http.Header
	body    []byte
	expires time.Time
	elem    *list.Element
}

// errIdemWait is the error of a wait that took longer than idemMaxWait.
var errIdemWait = errors.New("the first request with the key still runs")

// wait waits for the end of the first request with the key. The error is
// that of ctx, or errIdemWait after a value of timeout.
func (e *idemEntry) wait(ctx context.Context, timeout <-chan time.Time) error {
	select {
	case <-e.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-timeout:
		return errIdemWait
	}
}

// idemCache keeps the first response for each Idempotency-Key, method and
// path. It is safe for concurrent use.
type idemCache struct {
	now func() time.Time

	mu      sync.Mutex
	entries map[string]*idemEntry
	// order holds the stored entries, oldest first. All entries have the
	// same TTL, so the front entry expires first.
	order *list.List
	bytes int
}

func newIdemCache(now func() time.Time) *idemCache {
	return &idemCache{now: now, entries: map[string]*idemEntry{}, order: list.New()}
}

// begin returns the entry of key. owner is true when the caller made a new
// entry and must call finish.
func (c *idemCache) begin(key string, fp [32]byte) (e *idemEntry, owner bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expireLocked()
	if e := c.entries[key]; e != nil {
		return e, false
	}
	e = &idemEntry{key: key, fp: fp, done: make(chan struct{})}
	c.entries[key] = e
	return e, true
}

// finish ends an entry. With store false, the cache forgets the key, so
// that a repeated request runs again.
func (c *idemCache) finish(e *idemEntry, store bool, status int, header http.Header, body []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if store {
		e.stored = true
		e.status = status
		e.header = header
		e.body = body
		e.expires = c.now().Add(idemTTL)
		e.elem = c.order.PushBack(e)
		c.bytes += len(body)
		for c.order.Len() > idemMaxEntries || c.bytes > idemMaxBytes {
			c.removeLocked(c.order.Front().Value.(*idemEntry))
		}
	} else if c.entries[e.key] == e {
		delete(c.entries, e.key)
	}
	close(e.done)
}

// expireLocked removes the expired entries.
func (c *idemCache) expireLocked() {
	now := c.now()
	for f := c.order.Front(); f != nil; f = c.order.Front() {
		e := f.Value.(*idemEntry)
		if now.Before(e.expires) {
			return
		}
		c.removeLocked(e)
	}
}

func (c *idemCache) removeLocked(e *idemEntry) {
	if e.elem != nil {
		c.order.Remove(e.elem)
		e.elem = nil
		c.bytes -= len(e.body)
	}
	if c.entries[e.key] == e {
		delete(c.entries, e.key)
	}
}

// len returns the number of keys, for tests.
func (c *idemCache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.entries)
}

// captureWriter copies the start of an answer for the cache. With noCopy,
// it records the status only.
type captureWriter struct {
	http.ResponseWriter
	status int
	buf    bytes.Buffer
	over   bool
	noCopy bool
}

func (w *captureWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *captureWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if !w.over && !w.noCopy {
		if w.buf.Len()+len(p) > idemMaxBody {
			w.over = true
			w.buf = bytes.Buffer{}
		} else {
			w.buf.Write(p)
		}
	}
	return w.ResponseWriter.Write(p)
}

func (w *captureWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// validIdemKey tells if an Idempotency-Key is printable ASCII.
func validIdemKey(k string) bool {
	if len(k) > maxIdemKey {
		return false
	}
	for i := 0; i < len(k); i++ {
		if k[i] < 0x21 || k[i] > 0x7e {
			return false
		}
	}
	return true
}

// idemSecretAnswer is the error of a repeated key for a route whose answer
// holds a secret.
type idemSecretAnswer struct {
	message string
	hint    string
}

// idemSecretRoutes are the routes whose answer holds a secret: the value of
// a new token, or the private key of a client bundle. The cache never
// keeps such an answer. A repeated key after a 2xx answer gets 409, so
// that a retry does not make a second token or bundle.
var idemSecretRoutes = map[string]idemSecretAnswer{
	"POST /v1/tokens": {
		message: "the token was made; list the tokens",
		hint:    "The daemon gives the token value only once. Run: sandpit token ls. Revoke the token if you do not have its value.",
	},
	"POST /v1/system/remote/tls-clients": {
		message: "the client bundle was made; make a new bundle, because the daemon does not keep the private key",
		hint:    "Make a new bundle with another name: sandpit system tls client create NAME",
	},
}

// idemStreamRoutes are the routes with a tar stream as the body. The cache
// does not read their body and does not keep their answer, so that the
// body can be larger than the limit of the cache.
var idemStreamRoutes = map[string]bool{
	"POST /v1/templates/import": true,
	"POST /v1/skills":           true,
	"POST /v1/sandboxes/import": true,
}

// idemPrincipal returns the part of the cache key that names the caller of
// r: the token ID, or "local" for a local request with no token. A kept
// answer goes only to the caller that made it.
func idemPrincipal(r *http.Request) string {
	if p, ok := principalOf(r); ok && p.token {
		return "token:" + p.tokenID
	}
	return "local"
}

// idemSecretMarker is the status that the cache keeps for the answer of a
// route of idemSecretRoutes. The cache keeps no body for it.
const idemSecretMarker = -1

// idempotency gives a POST with an Idempotency-Key header the first response
// again for 24 hours. The cache key is the caller (its token ID), the
// header, the method and the path. A repeated request with another query
// or body gets 409. A repeated request that comes while the first one runs
// waits for it. Responses with a 5xx status are not kept, so that a
// repeated request can run again. The routes of idemStreamRoutes are not
// cached, and the answers of idemSecretRoutes are not kept (see there).
// The middleware runs after authenticate, so each request in it has a
// principal.
func (s *server) idempotency(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Idempotency-Key")
		if r.Method != http.MethodPost || key == "" {
			next.ServeHTTP(w, r)
			return
		}
		if !validIdemKey(key) {
			s.writeError(w, r, invalid("the Idempotency-Key header must be 1 to %d printable ASCII characters", maxIdemKey))
			return
		}
		route := s.routeOf(r)
		if idemStreamRoutes[route] {
			next.ServeHTTP(w, r)
			return
		}
		secret, isSecret := idemSecretRoutes[route]
		body, err := readBody(w, r, bodyLimit(r))
		if err != nil {
			s.writeError(w, r, err)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		h := sha256.New()
		h.Write([]byte(r.URL.RawQuery))
		h.Write([]byte{0})
		h.Write(body)
		var fp [32]byte
		h.Sum(fp[:0])
		ck := idemPrincipal(r) + "\x00" + key + "\x00" + r.Method + "\x00" + r.URL.EscapedPath()

		timer := time.NewTimer(idemMaxWait)
		defer timer.Stop()
		for {
			e, owner := s.idem.begin(ck, fp)
			if owner {
				s.runIdempotent(w, r, next, e, isSecret)
				return
			}
			if e.fp != fp {
				s.writeError(w, r, conflict("the Idempotency-Key was used for another request").
					withHint("Use a new key for each new request."))
				return
			}
			switch err := e.wait(r.Context(), timer.C); {
			case errors.Is(err, errIdemWait):
				s.writeError(w, r, conflict("a request with the same Idempotency-Key still runs").
					withHint("Send the request again later with the same key."))
				return
			case err != nil:
				return // the client is gone
			case e.stored && e.status == idemSecretMarker:
				s.writeError(w, r, conflict("%s", secret.message).withHint(secret.hint))
				return
			case e.stored:
				replay(w, e)
				return
			}
			// The first request kept no response. Run this one.
		}
	})
}

// runIdempotent runs the first request of a key and keeps its response.
// With secret, it keeps only a marker after a 2xx answer, never the
// answer.
func (s *server) runIdempotent(w http.ResponseWriter, r *http.Request, next http.Handler, e *idemEntry, secret bool) {
	cw := &captureWriter{ResponseWriter: w, noCopy: secret}
	finished := false
	defer func() {
		if !finished {
			// A panic: keep nothing.
			s.idem.finish(e, false, 0, nil, nil)
		}
	}()
	next.ServeHTTP(cw, r)
	finished = true
	if secret {
		if cw.status >= 200 && cw.status < 300 {
			s.idem.finish(e, true, idemSecretMarker, nil, nil)
		} else {
			// An error answer has no secret. Forget the key, so that
			// the caller can correct the request and send it again.
			s.idem.finish(e, false, 0, nil, nil)
		}
		return
	}
	store := cw.status != 0 && cw.status < 500 && !cw.over
	var hdr http.Header
	if store {
		hdr = http.Header{}
		for _, k := range []string{"Content-Type", "Location"} {
			if v := w.Header().Get(k); v != "" {
				hdr.Set(k, v)
			}
		}
	}
	s.idem.finish(e, store, cw.status, hdr, bytes.Clone(cw.buf.Bytes()))
}

// replay writes a kept response.
func replay(w http.ResponseWriter, e *idemEntry) {
	h := w.Header()
	for k, v := range e.header {
		h[k] = append([]string(nil), v...)
	}
	h.Set("Cache-Control", "no-store")
	h.Set("Idempotent-Replayed", "true")
	h.Set("Content-Length", strconv.Itoa(len(e.body)))
	w.WriteHeader(e.status)
	_, _ = w.Write(e.body)
}

// routeOf returns the pattern of the route of r, as the router registers
// it (for example "POST /v1/tokens"), or "".
func (s *server) routeOf(r *http.Request) string {
	if s.mux == nil {
		return ""
	}
	_, pattern := s.mux.Handler(r)
	return pattern
}
