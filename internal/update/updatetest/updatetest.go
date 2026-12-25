// Package updatetest has made-up releases of Sandpit for the tests of the
// update: a server in the place of GitHub, a release key and a tarball with
// programs that are shell scripts.
package updatetest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/itbm-labs/sandpit/internal/realpath"
)

// Server is a stand-in for GitHub: the API at /api, and the files at
// /releases.
type Server struct {
	*httptest.Server
	// Key signs the releases.
	Key ssh.Signer

	mu       sync.Mutex
	files    map[string][]byte // by VERSION/NAME
	latest   string
	status   map[string]int
	requests []*http.Request
}

// NewServer starts a server with no release.
func NewServer(t testing.TB) *Server {
	s := &Server{Key: NewSigner(t), files: map[string][]byte{}, status: map[string]int{}}
	s.Server = httptest.NewServer(s)
	t.Cleanup(s.Close)
	return s
}

// Base is the address of the releases, for update.NewSource.
func (s *Server) Base() string { return s.URL + "/releases" }

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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

// Set adds a file to a release. Sign must follow.
func (s *Server) Set(version, name string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files[version+"/"+name] = data
}

// Get returns a file of a release, or nil.
func (s *Server) Get(version, name string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.files[version+"/"+name])
}

// Remove removes a file from a release.
func (s *Server) Remove(version, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.files, version+"/"+name)
}

// SetStatus makes the server answer with an HTTP status for a path. 0 turns
// this off.
func (s *Server) SetStatus(path string, code int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status[path] = code
}

// Sign writes and signs checksums.txt, and makes the release the latest one.
func (s *Server) Sign(t testing.TB, version string) {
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
	s.files[version+"/checksums.txt.sig"] = Sign(t, s.Key, "sandpit-release", []byte(sums.String()))
	s.latest = version
}

// Add adds a signed release with a tarball for this computer. Each release
// also has the tarball for Linux on x86-64.
func (s *Server) Add(t testing.TB, version string) {
	t.Helper()
	s.Set(version, "sandpit_"+version+"_linux_amd64.tar.gz", []byte("the tarball for Linux"))
	s.Set(version, top(version)+".tar.gz", Tar(t, Release(version, version)))
	s.Sign(t, version)
}

// Requests are the requests that the server got.
func (s *Server) Requests() []*http.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

// Paths are the paths of Requests.
func (s *Server) Paths() []string {
	var out []string
	for _, r := range s.Requests() {
		out = append(out, r.URL.Path)
	}
	return out
}

// NewSigner makes a release key.
func NewSigner(t testing.TB) ssh.Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromSigner(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Sign signs a message as "ssh-keygen -Y sign" does.
func Sign(t testing.TB, key ssh.Signer, namespace string, message []byte) []byte {
	t.Helper()
	const magic = "SSHSIG"
	h := sha512.Sum512(message)
	sig, err := key.Sign(rand.Reader, append([]byte(magic), ssh.Marshal(struct {
		Namespace, Reserved, Hash string
		Sum                       []byte
	}{namespace, "", "sha512", h[:]})...))
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "SSH SIGNATURE", Bytes: append([]byte(magic), ssh.Marshal(struct {
		Version                   uint32
		Key                       []byte
		Namespace, Reserved, Hash string
		Signature                 []byte
	}{1, key.PublicKey().Marshal(), namespace, "", "sha512", ssh.Marshal(sig)})...)})
}

// Entry is an entry of a tarball. Text is the content of a file or the
// target of a link.
type Entry struct {
	Type       byte
	Name, Text string
	Mode       int64
}

// Tar makes a .tar.gz file.
func Tar(t testing.TB, entries []Entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	w := tar.NewWriter(gz)
	for _, e := range entries {
		h := &tar.Header{Typeflag: e.Type, Name: e.Name, Mode: e.Mode, Uid: 4242, Gid: 4242}
		if e.Type == tar.TypeReg {
			h.Size = int64(len(e.Text))
		} else {
			h.Linkname = e.Text
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if e.Type == tar.TypeReg {
			if _, err := io.WriteString(w, e.Text); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := errors.Join(w.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func top(version string) string {
	return "sandpit_" + version + "_" + runtime.GOOS + "_" + runtime.GOARCH
}

// Release returns the entries of the tarball of a release. The program
// sandpit is a shell script that has the version says.
func Release(version, says string) []Entry {
	top := top(version)
	return []Entry{
		{tar.TypeReg, top + "/LICENSE", "licence\n", 0o600},
		{tar.TypeSymlink, top + "/git-remote-sandpit", "sandpit", 0o777},
		{tar.TypeReg, top + "/sandpit", "#!/bin/sh\necho 'sandpit version " + says + " (0123456789ab)'\n", 0o4755},
		{tar.TypeReg, top + "/sandpitd", "daemon " + version, 0o755},
		{tar.TypeReg, top + "/sandpit-init", "init", 0o755},
		{tar.TypeReg, top + "/sandpit-credential-vault", "helper", 0o755},
		{tar.TypeDir, top + "/lib/sandpit/", "", 0o700},
		{tar.TypeReg, top + "/lib/sandpit/runsc", "runsc " + version, 0o755},
		{tar.TypeReg, top + "/share/man/man1/sandpit.1.gz", "man page\n", 0o644},
	}
}

// Install writes the files of a release to a folder with the name sandpit,
// as scripts/install.sh does, and returns its path. Nothing else is next to
// the folder.
func Install(t testing.TB, version string) string {
	t.Helper()
	// On macOS, the temporary folder is a link.
	base, err := realpath.Eval(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "a folder [1]", "lib", "sandpit")
	for _, e := range Release(version, version) {
		p := filepath.Join(dir, strings.TrimPrefix(e.Name, top(version)))
		var err error
		switch e.Type {
		case tar.TypeDir:
			err = os.MkdirAll(p, 0o755)
		case tar.TypeSymlink:
			err = os.Symlink(e.Text, p)
		default:
			if err = os.MkdirAll(filepath.Dir(p), 0o755); err == nil {
				err = os.WriteFile(p, []byte(e.Text), 0o755)
			}
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return dir
}
