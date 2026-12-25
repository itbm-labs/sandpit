package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// server is a stand-in for GitHub: the API at /api, and the files at
// /releases.
type server struct {
	*httptest.Server
	key ssh.Signer

	mu       sync.Mutex
	files    map[string][]byte // by VERSION/NAME
	latest   string
	status   map[string]int
	requests []*http.Request
}

func newServer(t *testing.T) *server {
	s := &server{key: newSigner(t), files: map[string][]byte{}, status: map[string]int{}}
	s.Server = httptest.NewServer(s)
	t.Cleanup(s.Close)
	return s
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, r)
	if code := s.status[r.URL.Path]; code != 0 {
		http.Error(w, "made-up error", code)
		return
	}
	if r.URL.Path == "/api" {
		if s.latest == "" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"tag_name":"v%s","name":"a release"}`, s.latest)
		return
	}
	if name, ok := strings.CutPrefix(r.URL.Path, "/releases/latest/download/"); ok && s.latest != "" {
		http.Redirect(w, r, "/releases/download/v"+s.latest+"/"+name, http.StatusFound)
		return
	}
	data, ok := s.files[strings.TrimPrefix(r.URL.Path, "/releases/download/v")]
	if !ok {
		http.NotFound(w, r)
		return
	}
	_, _ = w.Write(data)
}

func (s *server) set(version, name string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files[version+"/"+name] = data
}

func (s *server) setStatus(path string, code int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status[path] = code
}

// sign writes and signs checksums.txt, and makes the release the latest one.
func (s *server) sign(t *testing.T, version string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var sums strings.Builder
	for _, key := range slices.Sorted(maps.Keys(s.files)) {
		if name, ok := strings.CutPrefix(key, version+"/"); ok && !strings.HasPrefix(name, "checksums.txt") {
			h := sha256.Sum256(s.files[key])
			fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(h[:]), name)
		}
	}
	s.files[version+"/checksums.txt"] = []byte(sums.String())
	s.files[version+"/checksums.txt.sig"] = sshSign(t, s.key, Signer, []byte(sums.String()))
	s.latest = version
}

func (s *server) paths() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, r := range s.requests {
		out = append(out, r.URL.Path)
	}
	return out
}

// source is the source of the server, with the API.
func (s *server) source(t *testing.T) *Source {
	t.Helper()
	src, err := NewSource(s.URL + "/releases")
	if err != nil {
		t.Fatal(err)
	}
	src.api = s.URL + "/api"
	return src
}

func (s *server) updater(t *testing.T) *Updater {
	return &Updater{Source: s.source(t), Keys: []ssh.PublicKey{s.key.PublicKey()}}
}

func mustVersion(t *testing.T, s string) Version {
	t.Helper()
	v, err := ParseVersion(s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestLatest(t *testing.T) {
	s := newServer(t)
	src := s.source(t)
	ctx := t.Context()
	if _, err := src.Latest(ctx); !errors.Is(err, ErrNoRelease) {
		t.Errorf("with no release: %v", err)
	}
	s.set("0.2.0", "sandpit_0.2.0_linux_amd64.tar.gz", []byte("x"))
	s.set("0.2.0", "sandpit-desktop_9.9.9_linux_amd64.tar.gz", []byte("x"))
	s.sign(t, "0.2.0")
	if v, err := src.Latest(ctx); err != nil || v.String() != "0.2.0" {
		t.Errorf("Latest: %v, %v", v, err)
	}

	// The API limits the requests of an address, for example of an office.
	s.setStatus("/api", http.StatusForbidden)
	if v, err := src.Latest(ctx); err != nil || v.String() != "0.2.0" {
		t.Errorf("Latest with a rate limit: %v, %v", v, err)
	}
	s.setStatus("/api", http.StatusBadGateway)
	if _, err := src.Latest(ctx); err == nil || !strings.Contains(err.Error(), "502 Bad Gateway") {
		t.Errorf("Latest with an error: %v", err)
	}

	// A mirror has no API.
	mirror, err := NewSource(s.URL + "/releases/")
	if err != nil {
		t.Fatal(err)
	}
	n := len(s.paths())
	if v, err := mirror.Latest(ctx); err != nil || v.String() != "0.2.0" {
		t.Errorf("Latest of a mirror: %v, %v", v, err)
	}
	if slices.Contains(s.paths()[n:], "/api") {
		t.Error("a mirror asks the API")
	}
	s.set("0.2.0", "checksums.txt", []byte("<html>"))
	if v, err := mirror.Latest(ctx); err == nil {
		t.Errorf("Latest with a page: %v", v)
	}
}

// TestPrivacy checks what a request tells about the user: nothing.
func TestPrivacy(t *testing.T) {
	s := newServer(t)
	s.set("0.2.0", "sandpit_0.2.0_linux_amd64.tar.gz", []byte("x"))
	s.sign(t, "0.2.0")
	if _, err := s.source(t).Latest(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(s.requests) != 1 {
		t.Fatalf("%d requests", len(s.requests))
	}
	r := s.requests[0]
	want := http.Header{"User-Agent": {"sandpit"}, "Accept-Encoding": {"identity"}}
	if r.Method != http.MethodGet || r.URL.RawQuery != "" || r.ContentLength != 0 || !maps.EqualFunc(r.Header, want, slices.Equal) {
		t.Errorf("the request has more: %s %s %v", r.Method, r.URL, r.Header)
	}
}

func TestNewSource(t *testing.T) {
	src, err := NewSource("")
	if err != nil || src.api != apiURL || src.base != releasesURL {
		t.Errorf("the default source: %+v, %v", src, err)
	}
	if got := src.InstallCommand(); got != "curl -fsSL https://github.com/itbm-labs/sandpit/releases/latest/download/install.sh | sh" {
		t.Errorf("InstallCommand: %s", got)
	}
	for _, ok := range []string{"https://mirror.example.com/sandpit", "http://127.0.0.1:8080/releases", "http://[::1]:80/r", "http://localhost:1/"} {
		if _, err := NewSource(ok); err != nil {
			t.Errorf("NewSource(%q): %v", ok, err)
		}
	}
	for _, bad := range []string{"http://example.com/releases", "http://127.0.0.1:80@example.com/", "http://127.0.0.1.example.com/", "ftp://example.com/",
		"https://", "/releases", "https://user:secret@example.com/", "https://example.com/?a=b", "://"} {
		if _, err := NewSource(bad); err == nil {
			t.Errorf("NewSource takes %q", bad)
		}
	}
}

// TestRedirect checks that a download never goes to an address with no
// encryption.
func TestRedirect(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "plain") }))
	defer plain.Close()
	https := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL, http.StatusFound)
	}))
	defer https.Close()
	src, err := NewSource(https.URL + "/releases")
	if err != nil {
		t.Fatal(err)
	}
	src.client.Transport = https.Client().Transport
	if data, err := src.get(t.Context(), https.URL, 100); err == nil || !strings.Contains(err.Error(), "not https") {
		t.Errorf("get: %q, %v", data, err)
	}
}

func TestStall(t *testing.T) {
	done := make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "part")
		w.(http.Flusher).Flush()
		<-done
	}))
	defer s.Close()
	defer close(done)
	src, err := NewSource(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	src.stall = 50 * time.Millisecond
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if _, err := src.get(ctx, s.URL, 100); !errors.Is(err, errStall) {
		t.Errorf("get: %v", err)
	}
}

func TestLimit(t *testing.T) {
	s := newServer(t)
	s.set("1.0.0", "x", []byte("12345"))
	src := s.source(t)
	addr := src.file(mustVersion(t, "1.0.0"), "x")
	if data, err := src.get(t.Context(), addr, 5); err != nil || string(data) != "12345" {
		t.Errorf("get: %q, %v", data, err)
	}
	if _, err := src.get(t.Context(), addr, 4); err == nil {
		t.Error("get takes a file over the limit")
	}
}

func TestParseChecksums(t *testing.T) {
	a, b := strings.Repeat("a", 64), strings.Repeat("0B", 32)
	got := ParseChecksums([]byte(a + "  one\n" + b + " *two words\r\n" + a + "  dup\n" + b + "  dup\nshort  x\n" + a + " x\n" + a + "\n" +
		strings.Repeat("g", 64) + "  bad\n" + a + "  "))
	want := map[string]string{"one": a, "two words": strings.ToLower(b), "dup": a}
	if !maps.Equal(got, want) {
		t.Errorf("ParseChecksums: %q, want %q", got, want)
	}
}

func FuzzParseChecksums(f *testing.F) {
	f.Add([]byte(strings.Repeat("a", 64) + "  sandpit_1.2.3_linux_amd64.tar.gz\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		for name, sum := range ParseChecksums(data) {
			if name == "" || len(sum) != 64 || strings.Trim(sum, "0123456789abcdef") != "" {
				t.Errorf("%q: %q", name, sum)
			}
		}
		if v, err := latestIn(data); err == nil && v.String() == "" {
			t.Error("latestIn gives an empty version")
		}
	})
}

func TestState(t *testing.T) {
	file := StateFile(t.TempDir() + "/state")
	if s := LoadState(file); s != (State{}) {
		t.Errorf("with no file: %+v", s)
	}
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	s := State{Checked: now, Latest: "0.2.0", Hinted: now.Add(-25 * time.Hour)}
	if err := s.Save(file); err != nil {
		t.Fatal(err)
	}
	if got := LoadState(file); got != s {
		t.Errorf("LoadState: %+v, want %+v", got, s)
	}
	if s.CheckDue(now.Add(23*time.Hour)) || !s.CheckDue(now.Add(24*time.Hour)) || !s.CheckDue(now.Add(-time.Hour)) || !(State{}).CheckDue(now) {
		t.Error("CheckDue is wrong")
	}
	if v, ok := s.Hint(mustVersion(t, "0.1.0"), now); !ok || v.String() != "0.2.0" {
		t.Errorf("Hint: %v, %v", v, ok)
	}
	if _, ok := s.Hint(mustVersion(t, "0.2.0"), now); ok {
		t.Error("a hint for the same version")
	}
	s.Hinted = now.Add(-time.Hour)
	if _, ok := s.Hint(mustVersion(t, "0.1.0"), now); ok {
		t.Error("a second hint on the same day")
	}
	// A damaged file, and a version with control characters.
	for _, text := range []string{"{", `{"latest":"\u001b[2J"}`, "[]"} {
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if s := LoadState(file); s != (State{}) {
			t.Errorf("LoadState of %q: %+v", text, s)
		}
	}
}
