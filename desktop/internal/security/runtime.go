package security

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"sync"
	"time"
)

// RuntimePath is the path of the Wails runtime calls. The Wails runtime in
// the page sends each call as a POST request with the JSON body
// {"object": N, "method": M, "args": ...}.
const RuntimePath = "/wails/runtime"

// Limits of the runtime filter.
const (
	// MaxRuntimeBody is the largest body of one runtime call in bytes,
	// also after the filter puts the chunks of a call together. The
	// largest call of the app is an apply of review changes, which the
	// daemon limits to 8 MiB.
	MaxRuntimeBody = 16 << 20
	// maxChunkBody is the largest chunk of a chunked call. The Wails
	// runtime sends chunks of 512 KiB.
	maxChunkBody = 1 << 20
	// maxChunks is the most chunks of one call.
	maxChunks = MaxRuntimeBody / (512 << 10)
	// maxChunkSets is the most chunked calls that wait for more chunks.
	maxChunkSets = 16
	// maxChunkID is the longest chunk ID. The Wails runtime uses IDs of
	// 21 characters.
	maxChunkID = 64
	// chunkTTL is how long the chunks of a call wait for the other chunks.
	chunkTTL = 30 * time.Second
)

// The headers of a chunked runtime call. The Wails runtime splits a body
// that is larger than 512 KiB into chunks, and sends each chunk as one
// request.
const (
	chunkIDHeader    = "x-wails-chunk-id"
	chunkIndexHeader = "x-wails-chunk-index"
	chunkTotalHeader = "x-wails-chunk-total"
)

// The runtime objects of Wails v3.1.0 (objectNames in runtime.ts).
const (
	objCall        = 0
	objClipboard   = 1
	objApplication = 2
	objEvents      = 3
	objContextMenu = 4
	objDialog      = 5
	objWindow      = 6
	objScreens     = 7
	objSystem      = 8
	objBrowser     = 9
	objCancelCall  = 10
)

// allowedWindowMethods are the window methods that a page can use: the
// read-only methods, and show, hide, close, focus, minimise, maximise,
// restore, size, title, zoom and reload. Full screen, frameless, always
// on top, developer tools, print and file drops are not allowed.
var allowedWindowMethods = map[int]bool{
	0:  true, // Position
	1:  true, // Center
	2:  true, // Close
	5:  true, // Focus
	6:  true, // ForceReload
	8:  true, // GetScreen
	9:  true, // GetZoom
	10: true, // Height
	11: true, // Hide
	12: true, // IsFocused
	13: true, // IsFullscreen
	14: true, // IsMaximised
	15: true, // IsMinimised
	16: true, // Maximise
	17: true, // Minimise
	18: true, // Name
	20: true, // RelativePosition
	21: true, // Reload
	22: true, // Resizable
	23: true, // Restore
	33: true, // SetSize
	34: true, // SetTitle
	35: true, // SetZoom
	36: true, // Show
	37: true, // Size
	39: true, // ToggleMaximise
	42: true, // UnMaximise
	43: true, // UnMinimise
	44: true, // Width
	45: true, // Zoom
	46: true, // ZoomIn
	47: true, // ZoomOut
	48: true, // ZoomReset
}

// RuntimeAllowed tells if a page of the app can make the Wails runtime
// call with this object and method:
//
//   - Call (0), method 0: a call of a bound method. Each bound method
//     checks its own input.
//   - CancelCall (10): the cancel of a bound call.
//   - System (8), methods 0 to 3: dark mode, environment, capabilities and
//     flags. They only read.
//   - Application (2), methods 0 to 2: hide, show and quit.
//   - Window (6): the methods of allowedWindowMethods.
//
// All other objects are refused. Browser (9) would open any URL with no
// dialog, but AppService.OpenURL asks the user first. Clipboard (1) would
// read the clipboard. Events (3) would let a page send events that only
// the Go side sends. Dialog (5), ContextMenu (4) and Screens (7) are not
// used.
func RuntimeAllowed(object, method int) bool {
	switch object {
	case objCall:
		return method == 0
	case objCancelCall:
		return true
	case objSystem:
		return method >= 0 && method <= 3
	case objApplication:
		return method >= 0 && method <= 2
	case objWindow:
		return allowedWindowMethods[method]
	}
	return false
}

// isRuntimePath tells if the request path is the runtime path, or a path
// that is the same after path.Clean. The filter refuses the second kind,
// so that no other spelling of the path can reach Wails.
func isRuntimePath(p string) bool {
	return p == RuntimePath || path.Clean("/"+p) == RuntimePath
}

// runtimeRequest is the body of a runtime call. It has the same fields
// and JSON names as the request type of the Wails HTTP transport, so that
// the filter and Wails read the same object and method from a body.
type runtimeRequest struct {
	Object *int            `json:"object"`
	Method *int            `json:"method"`
	Args   json.RawMessage `json:"args"`
}

// ParseRuntimeCall reads the object and the method of a runtime call in
// the same way as the HTTP transport of Wails v3.1.0: from the JSON body,
// or from the query parameters "object" and "method" when the body is
// empty (WebKitGTK can send the data of a POST request to a custom URL
// scheme as query parameters). It returns false when Wails would refuse
// the call.
func ParseRuntimeCall(query url.Values, body []byte) (object, method int, ok bool) {
	var req runtimeRequest
	if len(body) > 0 {
		if err := json.Unmarshal(body, &req); err != nil {
			return 0, 0, false
		}
	} else {
		if s := query.Get("object"); s != "" {
			if n, err := strconv.Atoi(s); err == nil {
				req.Object = &n
			}
		}
		if s := query.Get("method"); s != "" {
			if n, err := strconv.Atoi(s); err == nil {
				req.Method = &n
			}
		}
	}
	if req.Object == nil || req.Method == nil {
		return 0, 0, false
	}
	return *req.Object, *req.Method, true
}

// runtimeFilter checks the runtime calls. It puts the chunks of a chunked
// call together itself, so that it sees the whole body before Wails does.
// Wails then gets the call as one request with no chunk headers.
type runtimeFilter struct {
	mu   sync.Mutex
	sets map[string]*chunkSet
	now  func() time.Time
}

// chunkSet holds the chunks of one call.
type chunkSet struct {
	total   int
	chunks  map[int][]byte
	size    int
	created time.Time
}

func newRuntimeFilter() *runtimeFilter {
	return &runtimeFilter{sets: map[string]*chunkSet{}, now: time.Now}
}

var errTooLarge = errors.New("too large")

// readBody reads at most max bytes of r.
func readBody(r io.Reader, max int) ([]byte, error) {
	if r == nil {
		return nil, nil
	}
	b, err := io.ReadAll(io.LimitReader(r, int64(max)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > max {
		return nil, errTooLarge
	}
	return b, nil
}

// serve checks one request to the runtime path.
func (f *runtimeFilter) serve(w http.ResponseWriter, r *http.Request, next http.Handler) {
	if r.URL.Path != RuntimePath {
		refuse(w, http.StatusBadRequest, "The runtime path is not valid.")
		return
	}
	// Remove the chunk sets that wait too long at each call, so that the
	// chunks of a call that the page did not finish (for example after a
	// reload) do not stay in memory.
	f.expire()
	if r.Header.Get(chunkIDHeader) != "" {
		f.serveChunk(w, r, next)
		return
	}
	body, err := readBody(r.Body, MaxRuntimeBody)
	if err != nil {
		if errors.Is(err, errTooLarge) {
			refuse(w, http.StatusRequestEntityTooLarge, "The runtime call is too large.")
			return
		}
		refuse(w, http.StatusBadRequest, "The app cannot read the runtime call.")
		return
	}
	f.check(w, r, next, body)
}

// check refuses a call that is not allowed, and gives an allowed call to
// next with body as its body.
func (f *runtimeFilter) check(w http.ResponseWriter, r *http.Request, next http.Handler, body []byte) {
	object, method, ok := ParseRuntimeCall(r.URL.Query(), body)
	if !ok {
		refuse(w, http.StatusBadRequest, "The runtime call is not valid.")
		return
	}
	if !RuntimeAllowed(object, method) {
		refuse(w, http.StatusForbidden, "The app does not allow this runtime call.")
		return
	}
	r2 := r.Clone(r.Context())
	r2.Body = io.NopCloser(bytes.NewReader(body))
	r2.ContentLength = int64(len(body))
	r2.Header.Del(chunkIDHeader)
	r2.Header.Del(chunkIndexHeader)
	r2.Header.Del(chunkTotalHeader)
	r2.Header.Del("Content-Length")
	next.ServeHTTP(w, r2)
}

// validChunkID tells if id has the characters of a Wails chunk ID.
func validChunkID(id string) bool {
	if id == "" || len(id) > maxChunkID {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// serveChunk keeps one chunk of a chunked call. It answers 200 OK with no
// body until the last chunk comes. Then it checks the whole call.
func (f *runtimeFilter) serveChunk(w http.ResponseWriter, r *http.Request, next http.Handler) {
	id := r.Header.Get(chunkIDHeader)
	total, err1 := strconv.Atoi(r.Header.Get(chunkTotalHeader))
	index, err2 := strconv.Atoi(r.Header.Get(chunkIndexHeader))
	if !validChunkID(id) || err1 != nil || err2 != nil || total < 1 || total > maxChunks || index < 0 || index >= total {
		refuse(w, http.StatusBadRequest, "The chunk of the runtime call is not valid.")
		return
	}
	chunk, err := readBody(r.Body, maxChunkBody)
	if err != nil {
		f.drop(id)
		refuse(w, http.StatusRequestEntityTooLarge, "The chunk of the runtime call is too large.")
		return
	}
	body, done, msg := f.add(id, total, index, chunk)
	if msg != "" {
		refuse(w, http.StatusBadRequest, msg)
		return
	}
	if !done {
		w.WriteHeader(http.StatusOK)
		return
	}
	f.check(w, r, next, body)
}

// add keeps a chunk. When the set is complete, it removes the set and
// returns the whole body and true. It returns a message when the chunk
// is refused.
func (f *runtimeFilter) add(id string, total, index int, chunk []byte) ([]byte, bool, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	f.expireLocked(now)
	s, ok := f.sets[id]
	if !ok {
		if len(f.sets) >= maxChunkSets {
			return nil, false, "Too many runtime calls wait for chunks."
		}
		s = &chunkSet{total: total, chunks: map[int][]byte{}, created: now}
		f.sets[id] = s
	}
	if s.total != total {
		delete(f.sets, id)
		return nil, false, "The chunks of the runtime call do not agree."
	}
	if _, dup := s.chunks[index]; dup {
		delete(f.sets, id)
		return nil, false, "The runtime call has the same chunk twice."
	}
	if s.size+len(chunk) > MaxRuntimeBody {
		delete(f.sets, id)
		return nil, false, "The runtime call is too large."
	}
	s.chunks[index] = chunk
	s.size += len(chunk)
	if len(s.chunks) < s.total {
		return nil, false, ""
	}
	delete(f.sets, id)
	body := make([]byte, 0, s.size)
	for i := 0; i < s.total; i++ {
		body = append(body, s.chunks[i]...)
	}
	return body, true, ""
}

// expire removes the chunk sets that are older than chunkTTL.
func (f *runtimeFilter) expire() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.expireLocked(f.now())
}

// expireLocked removes the chunk sets that are older than chunkTTL at now.
// The caller holds f.mu.
func (f *runtimeFilter) expireLocked(now time.Time) {
	for k, s := range f.sets {
		if now.Sub(s.created) > chunkTTL {
			delete(f.sets, k)
		}
	}
}

// drop removes a chunk set.
func (f *runtimeFilter) drop(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.sets, id)
}

// pending returns the number of chunk sets that wait. Tests use it.
func (f *runtimeFilter) pending() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sets)
}
