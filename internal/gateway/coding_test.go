package gateway

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/audit"
)

// gzipOf returns the gzip coding of s.
func gzipOf(s string) []byte {
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	_, _ = io.WriteString(zw, s)
	_ = zw.Close()
	return b.Bytes()
}

// fileServer is a server of one file that compresses when the client asks
// for gzip, as a mirror behind nginx does. It keeps the last
// Accept-Encoding header.
func fileServer(file []byte, accept *atomic.Value) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		accept.Store(strings.Join(r.Header.Values("Accept-Encoding"), "|"))
		w.Header().Set("Content-Type", "application/octet-stream")
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			z := gzipOf(string(file))
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Etag", `W/"v1"`)
			w.Header().Set("Content-Length", strconv.Itoa(len(z)))
			_, _ = w.Write(z)
			return
		}
		w.Header().Set("Etag", `"v1"`)
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(file))
	})
}

// TestResponseUnchanged checks that a response of a host with no
// credential is the response that the server sends to the request of the
// guest: the gateway does not ask for a coding and does not decode one.
func TestResponseUnchanged(t *testing.T) {
	h := newHarness(t, testPolicy)
	file := []byte(strings.Repeat("sandpit release file\n", 5000))
	var accept atomic.Value
	h.upstreamHTTP(ipPlain, fileServer(file, &accept), "plain.example")
	h.upstreamTLS(ipRules, fileServer(file, &accept), "rules.example")
	for _, tc := range []struct {
		name, url string
		c         *http.Client
	}{
		{"plain", "http://plain.example/file", h.client(false)},
		{"proxy", "http://plain.example/file", h.proxyClient()},
		{"intercepted", "https://rules.example/file", h.client(false)},
		{"intercepted h2", "https://rules.example/file", h.client(true)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.c.Transport.(*http.Transport).DisableCompression = true
			resp, body := get(t, tc.c, "GET", tc.url, nil, nil)
			if a := accept.Load(); a != "" {
				t.Errorf("the server saw Accept-Encoding %q, the guest sent none", a)
			}
			if resp.StatusCode != 200 || body != string(file) || resp.ContentLength != int64(len(file)) ||
				resp.Header.Get("Etag") != `"v1"` || resp.Header.Get("Content-Encoding") != "" {
				t.Errorf("GET: %d, %d bytes, length %d, %v", resp.StatusCode, len(body), resp.ContentLength, resp.Header)
			}
			resp, body = get(t, tc.c, "GET", tc.url, nil, map[string]string{"Range": "bytes=21-41", "If-Range": `"v1"`})
			if resp.StatusCode != http.StatusPartialContent || body != string(file[21:42]) || resp.ContentLength != 21 ||
				resp.Header.Get("Content-Range") != fmt.Sprintf("bytes 21-41/%d", len(file)) || accept.Load() != "" {
				t.Errorf("range: %d %q length %d %v, Accept-Encoding %q", resp.StatusCode, body, resp.ContentLength, resp.Header, accept.Load())
			}
			resp, body = get(t, tc.c, "GET", tc.url, nil, map[string]string{"Accept-Encoding": "gzip"})
			z := gzipOf(string(file))
			if resp.StatusCode != 200 || body != string(z) || resp.ContentLength != int64(len(z)) ||
				resp.Header.Get("Content-Encoding") != "gzip" || resp.Header.Get("Etag") != `W/"v1"` {
				t.Errorf("gzip: %d, %d bytes, length %d, %v", resp.StatusCode, len(body), resp.ContentLength, resp.Header)
			}
		})
	}
}

// TestResponseOfBoundHost checks the responses of a host that gets a
// credential. The gateway asks for no coding there. A server that sends one
// although cannot hide a secret value in it.
func TestResponseOfBoundHost(t *testing.T) {
	h := newHarness(t, testPolicy)
	file := []byte(strings.Repeat("sandpit release file\n", 5000))
	var accept atomic.Value
	files := fileServer(file, &accept)
	h.upstreamTLS(ipAnthropic, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		text := "your key is " + r.Header.Get("X-Api-Key")
		switch r.URL.Path {
		case "/file":
			files.ServeHTTP(w, r)
		case "/key":
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = w.Write(gzipOf(text))
		case "/same":
			z := gzipOf("no key")
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Etag", `"z"`)
			w.Header().Set("Content-Length", strconv.Itoa(len(z)))
			_, _ = w.Write(z)
		case "/br":
			w.Header().Set("Content-Encoding", "br")
			_, _ = io.WriteString(w, text)
		case "/broken":
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			z := gzipOf(strings.Repeat("no key\n", 1000))
			_, _ = w.Write(append(z[:len(z)/2], text...))
		}
	}), "api.anthropic.com")
	c := h.client(false)
	c.Transport.(*http.Transport).DisableCompression = true
	ph := placeholder(h.sb, "anthropic")
	key := map[string]string{"X-Api-Key": ph, "Accept-Encoding": "gzip, br"}

	resp, body := get(t, c, "GET", "https://api.anthropic.com/file", nil, key)
	if accept.Load() != "identity" {
		t.Errorf("the server saw Accept-Encoding %q", accept.Load())
	}
	if resp.StatusCode != 200 || body != string(file) || resp.ContentLength != int64(len(file)) || resp.Header.Get("Etag") != `"v1"` {
		t.Errorf("file: %d, %d bytes, length %d, %v", resp.StatusCode, len(body), resp.ContentLength, resp.Header)
	}
	resp, body = get(t, c, "GET", "https://api.anthropic.com/file", nil, map[string]string{"X-Api-Key": ph, "Range": "bytes=21-41"})
	if resp.StatusCode != http.StatusPartialContent || body != string(file[21:42]) || resp.ContentLength != 21 {
		t.Errorf("range: %d %q length %d", resp.StatusCode, body, resp.ContentLength)
	}

	resp, body = get(t, c, "GET", "https://api.anthropic.com/key", nil, key)
	zr, err := gzip.NewReader(strings.NewReader(body))
	if err != nil {
		t.Fatalf("key: %v %v", err, resp.Header)
	}
	if plain, err := io.ReadAll(zr); err != nil || string(plain) != "your key is "+ph || resp.Header.Get("Content-Encoding") != "gzip" {
		t.Errorf("key: %q %v %v", plain, err, resp.Header)
	}
	resp, body = get(t, c, "GET", "https://api.anthropic.com/same", nil, key)
	if body != string(gzipOf("no key")) || resp.Header.Get("Etag") != `"z"` || resp.ContentLength != int64(len(body)) {
		t.Errorf("same: %q %v", body, resp.Header)
	}

	resp, body = get(t, c, "GET", "https://api.anthropic.com/br", nil, key)
	if resp.StatusCode != http.StatusBadGateway || strings.Contains(body, realAnthropic) || !strings.Contains(body, "Sandpit gateway: ") {
		t.Errorf("br: %d %q", resp.StatusCode, body)
	}
	r := h.waitRecord("br", func(r audit.Record) bool { return r.Path == "/br" })
	if r.Decision != "allow" || r.Status != http.StatusBadGateway || !strings.Contains(r.Reason, "br") {
		t.Errorf("br record %+v", r)
	}

	req, _ := http.NewRequest("GET", "https://api.anthropic.com/broken", nil)
	req.Header.Set("X-Api-Key", ph)
	if resp, err := c.Do(req); err == nil {
		b, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if (err == nil && resp.StatusCode == 200) || strings.Contains(string(b), realAnthropic) {
			t.Errorf("broken: %d %q %v", resp.StatusCode, b, err)
		}
	}
	r = h.waitRecord("broken", func(r audit.Record) bool { return r.Path == "/broken" })
	if !strings.Contains(r.Reason, "gateway") {
		t.Errorf("broken record %+v", r)
	}
}
