package server

import (
	"bytes"
	"container/list"
	"crypto/sha256"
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

// captureWriter copies the start of an answer for the cache.
type captureWriter struct {
	http.ResponseWriter
	status int
	buf    bytes.Buffer
	over   bool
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
	if !w.over {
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

// idempotency gives a POST with an Idempotency-Key header the first response
// again for 24 hours. The cache key is the header, the method and the path.
// A repeated request with another query or body gets 409. A repeated
// request that comes while the first one runs waits for it. Responses with
// a 5xx status are not kept, so that a repeated request can run again.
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
		ck := key + "\x00" + r.Method + "\x00" + r.URL.EscapedPath()

		timer := time.NewTimer(idemMaxWait)
		defer timer.Stop()
		for {
			e, owner := s.idem.begin(ck, fp)
			if owner {
				s.runIdempotent(w, r, next, e)
				return
			}
			if e.fp != fp {
				s.writeError(w, r, conflict("the Idempotency-Key was used for another request").
					withHint("Use a new key for each new request."))
				return
			}
			select {
			case <-e.done:
				if e.stored {
					replay(w, e)
					return
				}
				// The first request kept no response. Run this one.
			case <-r.Context().Done():
				return
			case <-timer.C:
				s.writeError(w, r, conflict("a request with the same Idempotency-Key still runs").
					withHint("Send the request again later with the same key."))
				return
			}
		}
	})
}

// runIdempotent runs the first request of a key and keeps its response.
func (s *server) runIdempotent(w http.ResponseWriter, r *http.Request, next http.Handler, e *idemEntry) {
	cw := &captureWriter{ResponseWriter: w}
	finished := false
	defer func() {
		if !finished {
			// A panic: keep nothing.
			s.idem.finish(e, false, 0, nil, nil)
		}
	}()
	next.ServeHTTP(cw, r)
	finished = true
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
