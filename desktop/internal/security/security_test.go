package security

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

// recorder is a next handler that records the requests it gets.
type recorder struct {
	calls  int
	body   []byte
	header http.Header
	query  string
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.calls++
	r.body, _ = io.ReadAll(req.Body)
	r.header = req.Header.Clone()
	r.query = req.URL.RawQuery
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte("<!doctype html><title>t</title>"))
}

func serve(h http.Handler, method, target string, body []byte, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, bytes.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func TestHeadersOnEveryResponse(t *testing.T) {
	next := &recorder{}
	h := Middleware(next)
	for _, target := range []string{"/", "/index.html", "/assets/app.js", "/wails/runtime"} {
		rr := serve(h, http.MethodGet, target, nil, nil)
		got := rr.Result().Header
		if got.Get("Content-Security-Policy") != CSP {
			t.Errorf("%s: CSP = %q", target, got.Get("Content-Security-Policy"))
		}
		if got.Get("X-Frame-Options") != "DENY" || got.Get("X-Content-Type-Options") != "nosniff" ||
			got.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s: headers = %v", target, got)
		}
	}
}

func TestCSP(t *testing.T) {
	directives := map[string]string{}
	for _, d := range strings.Split(CSP, ";") {
		f := strings.Fields(d)
		if len(f) == 0 {
			continue
		}
		directives[f[0]] = strings.Join(f[1:], " ")
	}
	want := map[string]string{
		"default-src":     "'self'",
		"script-src":      "'self'",
		"connect-src":     "'self'",
		"frame-src":       "'none'",
		"child-src":       "'none'",
		"object-src":      "'none'",
		"base-uri":        "'none'",
		"form-action":     "'none'",
		"frame-ancestors": "'none'",
		"img-src":         "'self' data:",
		"style-src":       "'self' 'unsafe-inline'",
	}
	for k, v := range want {
		if directives[k] != v {
			t.Errorf("CSP %s = %q, want %q", k, directives[k], v)
		}
	}
	if strings.Contains(CSP, "unsafe-eval") || strings.Contains(directives["script-src"], "unsafe-inline") {
		t.Errorf("CSP allows eval or inline scripts: %s", CSP)
	}
}

func TestFrameRequestsRefused(t *testing.T) {
	for _, dest := range []string{"iframe", "frame", "embed", "object", "IFRAME", " fencedframe "} {
		next := &recorder{}
		rr := serve(Middleware(next), http.MethodGet, "/index.html", nil, map[string]string{"Sec-Fetch-Dest": dest})
		if rr.Code != http.StatusForbidden || next.calls != 0 {
			t.Errorf("Sec-Fetch-Dest %q: status %d, next called %d times", dest, rr.Code, next.calls)
		}
		if rr.Result().Header.Get("Content-Security-Policy") != CSP {
			t.Errorf("Sec-Fetch-Dest %q: the refusal has no CSP", dest)
		}
	}
	for _, dest := range []string{"", "document", "script", "style", "empty", "image"} {
		next := &recorder{}
		rr := serve(Middleware(next), http.MethodGet, "/index.html", nil, map[string]string{"Sec-Fetch-Dest": dest})
		if rr.Code != http.StatusOK || next.calls != 1 {
			t.Errorf("Sec-Fetch-Dest %q: status %d, next called %d times", dest, rr.Code, next.calls)
		}
	}
}

func TestRuntimeAllowed(t *testing.T) {
	cases := []struct {
		object, method int
		want           bool
	}{
		{objCall, 0, true},
		{objCall, 1, false},
		{objCancelCall, 0, true},
		{objSystem, 0, true},
		{objSystem, 3, true},
		{objSystem, 4, false},
		{objApplication, 2, true},
		{objApplication, 3, false},
		{objWindow, 2, true},   // Close
		{objWindow, 34, true},  // SetTitle
		{objWindow, 19, false}, // OpenDevTools
		{objWindow, 50, false}, // FilesDropped
		{objWindow, 7, false},  // Fullscreen
		{objWindow, 25, false}, // SetAlwaysOnTop
		{objBrowser, 0, false},
		{objClipboard, 0, false},
		{objClipboard, 1, false},
		{objEvents, 0, false},
		{objDialog, 0, false},
		{objContextMenu, 0, false},
		{objScreens, 0, false},
		{11, 0, false},
		{12, 0, false},
		{-1, 0, false},
		{99, 0, false},
	}
	for _, c := range cases {
		if got := RuntimeAllowed(c.object, c.method); got != c.want {
			t.Errorf("RuntimeAllowed(%d, %d) = %v, want %v", c.object, c.method, got, c.want)
		}
	}
}

func callBody(object, method int) []byte {
	return fmt.Appendf(nil, `{"object":%d,"method":%d,"args":{"call-id":"c1","methodName":"x.Y"}}`, object, method)
}

func TestRuntimeFilter(t *testing.T) {
	cases := []struct {
		name   string
		target string
		body   string
		status int
	}{
		{"call", "/wails/runtime", string(callBody(0, 0)), http.StatusOK},
		{"cancel", "/wails/runtime", `{"object":10,"method":0,"args":{"call-id":"c1"}}`, http.StatusOK},
		{"system", "/wails/runtime", `{"object":8,"method":0}`, http.StatusOK},
		{"browser", "/wails/runtime", `{"object":9,"method":0,"args":{"url":"http://example.com"}}`, http.StatusForbidden},
		{"clipboard read", "/wails/runtime", `{"object":1,"method":1}`, http.StatusForbidden},
		{"clipboard write", "/wails/runtime", `{"object":1,"method":0,"args":{"text":"x"}}`, http.StatusForbidden},
		{"events", "/wails/runtime", `{"object":3,"method":0,"args":{"name":"sandpit:events","data":{}}}`, http.StatusForbidden},
		{"dialog", "/wails/runtime", `{"object":5,"method":0}`, http.StatusForbidden},
		{"dev tools", "/wails/runtime", `{"object":6,"method":19}`, http.StatusForbidden},
		// encoding/json keeps the last of two equal keys, as in Wails.
		{"duplicate key", "/wails/runtime", `{"object":0,"method":0,"object":9}`, http.StatusForbidden},
		// encoding/json matches keys without case, as in Wails.
		{"key case", "/wails/runtime", `{"Object":9,"METHOD":0}`, http.StatusForbidden},
		// With a body, Wails ignores the query.
		{"body wins", "/wails/runtime?object=9&method=0", string(callBody(0, 0)), http.StatusOK},
		{"query fallback allowed", "/wails/runtime?object=0&method=0&args=%7B%7D", "", http.StatusOK},
		{"query fallback refused", "/wails/runtime?object=9&method=0", "", http.StatusForbidden},
		{"query fallback bad", "/wails/runtime?object=x&method=0", "", http.StatusBadRequest},
		{"no object", "/wails/runtime", `{"method":0}`, http.StatusBadRequest},
		{"no method", "/wails/runtime", `{"object":0}`, http.StatusBadRequest},
		{"bad JSON", "/wails/runtime", `{"object":0,`, http.StatusBadRequest},
		{"string object", "/wails/runtime", `{"object":"9","method":0}`, http.StatusBadRequest},
		{"empty", "/wails/runtime", "", http.StatusBadRequest},
		{"trailing slash", "/wails/runtime/", string(callBody(9, 0)), http.StatusBadRequest},
		{"double slash", "/wails//runtime", string(callBody(9, 0)), http.StatusBadRequest},
		{"dot segment", "/wails/x/../runtime", string(callBody(9, 0)), http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			next := &recorder{}
			rr := serve(Middleware(next), http.MethodPost, c.target, []byte(c.body), nil)
			if rr.Code != c.status {
				t.Fatalf("status %d (%s), want %d", rr.Code, rr.Body.String(), c.status)
			}
			if c.status == http.StatusOK {
				if next.calls != 1 || string(next.body) != c.body {
					t.Errorf("next got %d calls with body %q", next.calls, next.body)
				}
			} else if next.calls != 0 {
				t.Errorf("next was called for a refused call")
			}
		})
	}
}

func TestRuntimeFilterOtherPaths(t *testing.T) {
	for _, p := range []string{"/wails/runtime.js", "/wails/stream/poll", "/wails/eventpayload/x", "/index.html"} {
		next := &recorder{}
		rr := serve(Middleware(next), http.MethodPost, p, callBody(9, 0), nil)
		if rr.Code != http.StatusOK || next.calls != 1 {
			t.Errorf("%s: status %d, next called %d times", p, rr.Code, next.calls)
		}
	}
}

func TestRuntimeFilterTooLarge(t *testing.T) {
	next := &recorder{}
	body := append(callBody(0, 0), bytes.Repeat([]byte(" "), MaxRuntimeBody)...)
	rr := serve(Middleware(next), http.MethodPost, "/wails/runtime", body, nil)
	if rr.Code != http.StatusRequestEntityTooLarge || next.calls != 0 {
		t.Errorf("status %d, next called %d times", rr.Code, next.calls)
	}
}

// sendChunks sends body in chunks as the Wails runtime does, in the order
// of order, and returns the last response.
func sendChunks(h http.Handler, id string, body []byte, n int, order []int) []*httptest.ResponseRecorder {
	size := (len(body) + n - 1) / n
	var out []*httptest.ResponseRecorder
	for _, i := range order {
		end := min((i+1)*size, len(body))
		part := body[min(i*size, len(body)):end]
		out = append(out, serve(h, http.MethodPost, "/wails/runtime", part, map[string]string{
			chunkIDHeader:    id,
			chunkIndexHeader: strconv.Itoa(i),
			chunkTotalHeader: strconv.Itoa(n),
		}))
	}
	return out
}

func TestRuntimeFilterChunks(t *testing.T) {
	big := strings.Repeat("a", 100)
	body := fmt.Appendf(nil, `{"object":0,"method":0,"args":{"call-id":"c1","methodName":"x.Y","args":["%s"]}}`, big)
	for _, order := range [][]int{{0, 1, 2}, {2, 0, 1}} {
		next := &recorder{}
		h := Middleware(next)
		rrs := sendChunks(h, "abcDEF012_-", body, 3, order)
		for i, rr := range rrs[:2] {
			if rr.Code != http.StatusOK || rr.Body.Len() != 0 {
				t.Errorf("order %v: chunk %d: status %d body %q", order, i, rr.Code, rr.Body.String())
			}
		}
		last := rrs[2]
		if last.Code != http.StatusOK || next.calls != 1 || !bytes.Equal(next.body, body) {
			t.Fatalf("order %v: status %d, next called %d times with %q", order, last.Code, next.calls, next.body)
		}
		for _, k := range []string{chunkIDHeader, chunkIndexHeader, chunkTotalHeader} {
			if next.header.Get(k) != "" {
				t.Errorf("order %v: next got the header %s", order, k)
			}
		}
	}
}

func TestRuntimeFilterChunksRefused(t *testing.T) {
	// The first chunk names an allowed object, and the second chunk adds
	// a second "object" key. The whole body names Browser.
	body := []byte(`{"object":0,"method":0,"args":{"call-id":"c1"},"object":9}`)
	next := &recorder{}
	rrs := sendChunks(Middleware(next), "id1", body, 2, []int{0, 1})
	if rrs[1].Code != http.StatusForbidden || next.calls != 0 {
		t.Errorf("status %d, next called %d times", rrs[1].Code, next.calls)
	}
}

func TestRuntimeFilterBadChunks(t *testing.T) {
	cases := []map[string]string{
		{chunkIDHeader: "id", chunkIndexHeader: "0", chunkTotalHeader: "0"},
		{chunkIDHeader: "id", chunkIndexHeader: "2", chunkTotalHeader: "2"},
		{chunkIDHeader: "id", chunkIndexHeader: "-1", chunkTotalHeader: "2"},
		{chunkIDHeader: "id", chunkIndexHeader: "0", chunkTotalHeader: strconv.Itoa(maxChunks + 1)},
		{chunkIDHeader: "id", chunkIndexHeader: "x", chunkTotalHeader: "2"},
		{chunkIDHeader: "a b", chunkIndexHeader: "0", chunkTotalHeader: "2"},
		{chunkIDHeader: strings.Repeat("a", maxChunkID+1), chunkIndexHeader: "0", chunkTotalHeader: "2"},
	}
	for _, hdr := range cases {
		next := &recorder{}
		rr := serve(Middleware(next), http.MethodPost, "/wails/runtime", []byte("{"), hdr)
		if rr.Code != http.StatusBadRequest || next.calls != 0 {
			t.Errorf("%v: status %d, next called %d times", hdr, rr.Code, next.calls)
		}
	}
}

func TestRuntimeFilterChunkRules(t *testing.T) {
	f := newRuntimeFilter()
	next := &recorder{}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.serve(w, r, next) })
	chunk := func(id string, index, total int, body string) int {
		return serve(h, http.MethodPost, "/wails/runtime", []byte(body), map[string]string{
			chunkIDHeader: id, chunkIndexHeader: strconv.Itoa(index), chunkTotalHeader: strconv.Itoa(total),
		}).Code
	}
	// The same chunk twice.
	if c := chunk("dup", 0, 3, "a"); c != http.StatusOK {
		t.Fatalf("first chunk: %d", c)
	}
	if c := chunk("dup", 0, 3, "a"); c != http.StatusBadRequest || f.pending() != 0 {
		t.Errorf("duplicate chunk: %d, %d sets wait", c, f.pending())
	}
	// Totals that do not agree.
	chunk("tot", 0, 3, "a")
	if c := chunk("tot", 1, 4, "a"); c != http.StatusBadRequest || f.pending() != 0 {
		t.Errorf("other total: %d, %d sets wait", c, f.pending())
	}
	// A chunk that is too large drops its set.
	chunk("big", 0, 3, "a")
	if c := chunk("big", 1, 3, strings.Repeat("a", maxChunkBody+1)); c != http.StatusRequestEntityTooLarge || f.pending() != 0 {
		t.Errorf("large chunk: %d, %d sets wait", c, f.pending())
	}
	// At most maxChunkSets sets wait.
	for i := range maxChunkSets {
		if c := chunk(fmt.Sprintf("s%d", i), 0, 2, "a"); c != http.StatusOK {
			t.Fatalf("set %d: %d", i, c)
		}
	}
	if c := chunk("one-more", 0, 2, "a"); c != http.StatusBadRequest {
		t.Errorf("set over the limit: %d", c)
	}
	// Old sets expire, also at a runtime call that has no chunks.
	f.now = func() time.Time { return time.Now().Add(chunkTTL + time.Second) }
	if c := serve(h, http.MethodPost, "/wails/runtime", callBody(objBrowser, 0), nil).Code; c != http.StatusForbidden || f.pending() != 0 {
		t.Errorf("a call after the TTL: %d, %d sets wait", c, f.pending())
	}
	if c := chunk("late", 0, 2, "a"); c != http.StatusOK || f.pending() != 1 {
		t.Errorf("after the TTL: %d, %d sets wait", c, f.pending())
	}
	if next.calls != 0 {
		t.Errorf("next was called")
	}
}

func TestParseRuntimeCallLikeWails(t *testing.T) {
	// The query is used only when the body is empty.
	q := url.Values{"object": {"9"}, "method": {"0"}}
	if o, _, ok := ParseRuntimeCall(q, callBody(0, 0)); !ok || o != 0 {
		t.Errorf("body: object %d, ok %v", o, ok)
	}
	if o, _, ok := ParseRuntimeCall(q, nil); !ok || o != 9 {
		t.Errorf("query: object %d, ok %v", o, ok)
	}
	if _, _, ok := ParseRuntimeCall(url.Values{"object": {"0"}}, nil); ok {
		t.Errorf("query with no method is accepted")
	}
}

// FuzzParseRuntimeCall checks that the filter reads the same object and
// method as a plain decode of the Wails request type.
func FuzzParseRuntimeCall(f *testing.F) {
	f.Add([]byte(`{"object":0,"method":0,"args":{}}`), "")
	f.Add([]byte(`{"object":0,"method":0,"object":9}`), "")
	f.Add([]byte(``), "object=9&method=0")
	f.Add([]byte(`{"OBJECT":1,"Method":1}`), "object=0&method=0")
	f.Fuzz(func(t *testing.T, body []byte, query string) {
		q, err := url.ParseQuery(query)
		if err != nil {
			return
		}
		object, method, ok := ParseRuntimeCall(q, body)
		if len(body) == 0 {
			return
		}
		var ref struct {
			Object *int            `json:"object"`
			Method *int            `json:"method"`
			Args   json.RawMessage `json:"args"`
		}
		err = json.Unmarshal(body, &ref)
		refOK := err == nil && ref.Object != nil && ref.Method != nil
		if ok != refOK {
			t.Fatalf("ok = %v, reference ok = %v", ok, refOK)
		}
		if ok && (object != *ref.Object || method != *ref.Method) {
			t.Fatalf("got %d.%d, reference %d.%d", object, method, *ref.Object, *ref.Method)
		}
	})
}
