package agentlayer

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/klauspost/compress/gzip"

	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

const testHost = "files.example.com:443"

// entry is one entry of a tar stream.
type entry struct {
	name string
	mode int64
	data string
	typ  byte
	link string
}

func makeTar(t testing.TB, es ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range es {
		if e.typ == 0 {
			e.typ = tar.TypeReg
		}
		h := &tar.Header{Typeflag: e.typ, Name: e.name, Mode: e.mode, Size: int64(len(e.data)), Linkname: e.link,
			Uid: 501, Gid: 20, Uname: "someone", ModTime: time.Unix(1700000000, 0)}
		if e.typ == tar.TypeXGlobalHeader {
			h = &tar.Header{Typeflag: e.typ, Name: e.name, PAXRecords: map[string]string{"comment": "x"}}
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func compress(t testing.TB, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeTgz(t testing.TB, es ...entry) []byte { return compress(t, makeTar(t, es...)) }

func readTar(t testing.TB, b []byte) []entry {
	t.Helper()
	var out []entry
	tr := tar.NewReader(bytes.NewReader(b))
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		if h.Uid != 0 || h.Gid != 0 || h.Uname != "" || !h.ModTime.Equal(modTime) {
			t.Errorf("%s: owner %d:%d %q, time %s", h.Name, h.Uid, h.Gid, h.Uname, h.ModTime)
		}
		out = append(out, entry{name: h.Name, mode: h.Mode, data: string(data), typ: h.Typeflag, link: h.Linkname})
	}
}

// server is a web server that has each host name.
type server struct {
	*httptest.Server
	mu   sync.Mutex
	reqs []*http.Request
}

func newServer(t *testing.T, h http.HandlerFunc) (*server, *Maker) {
	t.Helper()
	s := &server{}
	s.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.reqs = append(s.reqs, r)
		s.mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(s.Close)
	addr := s.Listener.Addr().String()
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
		// The certificate of the test server is for another name.
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}
	t.Cleanup(tr.CloseIdleConnections)
	m := New(tr)
	m.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	return s, m
}

func (s *server) requests() []*http.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reqs
}

// serve serves the files by path, with the Range header.
func serve(files map[string][]byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		b, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(b))
	}
}

func sum512(b []byte) string {
	h := sha512.Sum512(b)
	return hex.EncodeToString(h[:])
}

// archiveOf is a download of a tar archive into /usr/local/lib/node_modules/x.
func archiveOf(b []byte) officialtemplates.Download {
	return officialtemplates.Download{
		Name: "x 1.0", URL: "https://files.example.com/x.tgz", Hosts: []string{testHost},
		Algorithm: "sha512", Digest: sum512(b), Format: officialtemplates.FormatTarGzip, Dir: "/usr/local/lib/node_modules/x",
	}
}

func layerOf(d ...officialtemplates.Download) *officialtemplates.Layer {
	return &officialtemplates.Layer{Downloads: d}
}

func wantReason(t *testing.T, err error, r Reason, text string) *Error {
	t.Helper()
	var e *Error
	if !errors.As(err, &e) || e.Reason != r || !strings.Contains(err.Error(), text) {
		t.Fatalf("error %v, want the reason %d and %q", err, r, text)
	}
	return e
}

// The layer has the files of each download with the modes of npm, the
// files of the template and the links, and its bytes are always the same.
func TestWrite(t *testing.T) {
	long := strings.Repeat("d", 90) + "/" + strings.Repeat("e", 90) + "/file.js"
	pkg := makeTgz(t,
		entry{name: "pax_global_header", typ: tar.TypeXGlobalHeader},
		entry{name: "package/", typ: tar.TypeDir, mode: 0o700},
		entry{name: "package/package.json", mode: 0o600, data: "{}"},
		entry{name: "package/bin/x.js", mode: 0o644, data: "run"},
		entry{name: "package/bin/stub", mode: 0o644, data: "stub"},
		entry{name: "package/tool", mode: 0o4775, data: "tool"},
		entry{name: "package/" + long, mode: 0o666, data: "long"},
		entry{name: "package/LICENSE", mode: 0o444, data: "licence"},
	)
	native := makeTgz(t, entry{name: "package/x", mode: 0o755, data: "native"}, entry{name: "package/other", mode: 0o644, data: "o"})
	picked := makeTgz(t, entry{name: "dist/bin/y", mode: 0o600, data: "why"}, entry{name: "dist/big", mode: 0o600, data: "big"})
	single := []byte("binary")
	files := map[string][]byte{"/x.tgz": pkg, "/native.tgz": native, "/picked.tgz": picked, "/z": single}
	_, m := newServer(t, serve(files))

	d1 := archiveOf(pkg)
	d1.Skip, d1.Exec, d1.Need = []string{"bin/stub"}, []string{"bin/x.js"}, []string{"LICENSE"}
	d2 := archiveOf(native)
	d2.Name, d2.URL, d2.Dir = "native 1.0", "https://files.example.com/native.tgz", "/usr/local/lib/node_modules/x/node_modules/@s/native"
	d3 := archiveOf(picked)
	d3.Name, d3.URL, d3.Dir = "picked 1.0", "https://files.example.com/picked.tgz", ""
	d3.Pick = []officialtemplates.Pick{{Name: "bin/y", Target: "/usr/local/bin/y", Mode: 0o755}}
	h := sha256.Sum256(single)
	d4 := officialtemplates.Download{
		Name: "z 1.0", URL: "https://files.example.com/z", Hosts: []string{testHost}, Algorithm: "sha256", Digest: hex.EncodeToString(h[:]),
		Format: officialtemplates.FormatFile, Pick: []officialtemplates.Pick{{Target: "/usr/local/bin/z", Mode: 0o755}},
	}
	l := layerOf(d1, d2, d3, d4)
	l.Files = []officialtemplates.File{{Path: "/etc/x/settings.json", Mode: 0o644, Data: []byte("{}\n")}}
	l.Links = []officialtemplates.Link{
		{Path: "/usr/local/lib/node_modules/x/bin/stub", Target: "/usr/local/lib/node_modules/x/node_modules/@s/native/x", Hard: true},
		{Path: "/usr/local/bin/x", Target: "../lib/node_modules/x/bin/stub"},
	}

	var lines []string
	var buf bytes.Buffer
	if err := m.Write(t.Context(), l, &buf, func(s string) { lines = append(lines, s) }); err != nil {
		t.Fatal(err)
	}
	const mod = "usr/local/lib/node_modules/x/"
	want := []entry{
		{name: mod, mode: 0o755, typ: tar.TypeDir},
		{name: mod + "package.json", mode: 0o644, data: "{}", typ: tar.TypeReg},
		{name: mod + "bin/", mode: 0o755, typ: tar.TypeDir},
		{name: mod + "bin/x.js", mode: 0o755, data: "run", typ: tar.TypeReg},
		{name: mod + "tool", mode: 0o755, data: "tool", typ: tar.TypeReg},
		{name: mod + long[:91], mode: 0o755, typ: tar.TypeDir},
		{name: mod + long[:182], mode: 0o755, typ: tar.TypeDir},
		{name: mod + long, mode: 0o644, data: "long", typ: tar.TypeReg},
		{name: mod + "LICENSE", mode: 0o644, data: "licence", typ: tar.TypeReg},
		{name: mod + "node_modules/", mode: 0o755, typ: tar.TypeDir},
		{name: mod + "node_modules/@s/", mode: 0o755, typ: tar.TypeDir},
		{name: mod + "node_modules/@s/native/", mode: 0o755, typ: tar.TypeDir},
		{name: mod + "node_modules/@s/native/x", mode: 0o755, data: "native", typ: tar.TypeReg},
		{name: mod + "node_modules/@s/native/other", mode: 0o644, data: "o", typ: tar.TypeReg},
		{name: "usr/local/bin/y", mode: 0o755, data: "why", typ: tar.TypeReg},
		{name: "usr/local/bin/z", mode: 0o755, data: "binary", typ: tar.TypeReg},
		{name: "etc/x/", mode: 0o755, typ: tar.TypeDir},
		{name: "etc/x/settings.json", mode: 0o644, data: "{}\n", typ: tar.TypeReg},
		{name: mod + "bin/stub", mode: 0o755, typ: tar.TypeLink, link: mod + "node_modules/@s/native/x"},
		{name: "usr/local/bin/x", mode: 0o777, typ: tar.TypeSymlink, link: "../lib/node_modules/x/bin/stub"},
	}
	if got := readTar(t, buf.Bytes()); !reflect.DeepEqual(got, want) {
		t.Errorf("entries:\n%s\nwant:\n%s", lineEach(got), lineEach(want))
	}
	if len(lines) != 4 || lines[0] != "downloading x 1.0 ("+formatBytes(int64(len(pkg)))+")" {
		t.Errorf("progress %q", lines)
	}

	var again bytes.Buffer
	if err := m.Write(t.Context(), l, &again, nil); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf.Bytes(), again.Bytes()) {
		t.Error("the second layer has other bytes")
	}
}

func lineEach(es []entry) string {
	var b strings.Builder
	for _, e := range es {
		fmt.Fprintf(&b, "%c %o %s %q -> %s\n", e.typ, e.mode, e.name, e.data, e.link)
	}
	return b.String()
}

// Each archive that is not what a vendor package has is an error, and the
// error has the name of the download.
func TestWriteBadArchive(t *testing.T) {
	ok := entry{name: "package/a", mode: 0o644, data: "a"}
	for name, c := range map[string]struct {
		body []byte
		want string
	}{
		"parent":             {makeTgz(t, entry{name: "package/../../etc/passwd", data: "x"}), "is not valid"},
		"absolute":           {makeTgz(t, entry{name: "/etc/passwd", data: "x"}), "is not valid"},
		"dot":                {makeTgz(t, entry{name: "package/./a", data: "x"}), "is not valid"},
		"backslash":          {makeTgz(t, entry{name: `package/..\a`, data: "x"}), "is not valid"},
		"control character":  {makeTgz(t, entry{name: "package/a\x1b[2J", data: "x"}), "is not valid"},
		"whiteout":           {makeTgz(t, entry{name: "package/.wh.a"}), "is not valid"},
		"opaque folder":      {makeTgz(t, entry{name: "package/a/.wh..wh..opq"}), "is not valid"},
		"long name":          {makeTgz(t, entry{name: "package/" + strings.Repeat("a/", 600) + "b", data: "x"}), "is not valid"},
		"long element":       {makeTgz(t, entry{name: "package/" + strings.Repeat("a", 256), data: "x"}), "is not valid"},
		"symbolic link":      {makeTgz(t, ok, entry{name: "package/b", typ: tar.TypeSymlink, link: "/etc"}), "is not a file or a folder"},
		"hard link":          {makeTgz(t, ok, entry{name: "package/b", typ: tar.TypeLink, link: "package/a"}), "is not a file or a folder"},
		"device":             {makeTgz(t, entry{name: "package/b", typ: tar.TypeBlock}), "is not a file or a folder"},
		"pipe":               {makeTgz(t, entry{name: "package/b", typ: tar.TypeFifo}), "is not a file or a folder"},
		"two times":          {makeTgz(t, ok, ok), "occurs two times"},
		"file and folder":    {makeTgz(t, ok, entry{name: "package/a/b", data: "x"}), "is a file and a folder"},
		"folder, then file":  {makeTgz(t, entry{name: "package/a/b", data: "x"}, ok), "occurs two times"},
		"two top folders":    {makeTgz(t, ok, entry{name: "other/b", data: "x"}), "the top folders"},
		"no top folder":      {makeTgz(t, entry{name: "a", data: "x"}), "is not in a top folder"},
		"no needed file":     {makeTgz(t, entry{name: "package/b", data: "x"}), `no file "a"`},
		"empty needed file":  {makeTgz(t, entry{name: "package/a"}), `no file "a"`},
		"not gzip":           {[]byte("<html>Sign in</html>"), "gzip"},
		"empty":              {nil, "EOF"},
		"cut":                {makeTgz(t, ok)[:40], "EOF"},
		"cut tar":            {compress(t, makeTar(t, entry{name: "package/a", data: strings.Repeat("a", 1000)})[:1000]), "EOF"},
		"bad tar":            {compress(t, bytes.Repeat([]byte("x"), 1024)), "tar"},
		"too many entries":   {makeTgz(t, many(20)...), "too many entries"},
		"too large":          {makeTgz(t, ok, entry{name: "package/b", data: strings.Repeat("b", 1<<20)}), "too large"},
		"too large at end":   {compress(t, append(makeTar(t, ok), make([]byte, 2<<20)...)), "too large"},
		"bad gzip checksum":  {badGzip(t, makeTgz(t, ok)), "gzip"},
		"garbage at the end": {append(makeTgz(t, ok), "garbage after the end"...), "gzip"},
	} {
		t.Run(name, func(t *testing.T) {
			_, m := newServer(t, serve(map[string][]byte{"/x.tgz": c.body}))
			m.maxEntries, m.maxUnpacked = 10, 1<<20
			d := archiveOf(c.body)
			d.Need = []string{"a"}
			err := m.Write(t.Context(), layerOf(d), io.Discard, nil)
			e := wantReason(t, err, ReasonContent, c.want)
			if e.Name != "x 1.0" || e.Host != "files.example.com" || !strings.HasPrefix(err.Error(), "the download of x 1.0 from files.example.com is not valid: ") {
				t.Errorf("error %v", err)
			}
		})
	}
}

// An archive of FormatFlatTarGzip has no top folder.
func TestWriteFlatArchive(t *testing.T) {
	body := makeTgz(t, entry{name: "tool", mode: 0o755, data: "tool"}, entry{name: "share/a", mode: 0o644, data: "a"})
	_, m := newServer(t, serve(map[string][]byte{"/x.tgz": body}))
	d := archiveOf(body)
	d.Format, d.Dir = officialtemplates.FormatFlatTarGzip, ""
	d.Pick = []officialtemplates.Pick{{Name: "tool", Target: "/usr/local/bin/tool", Mode: 0o755}}
	var buf bytes.Buffer
	if err := m.Write(t.Context(), layerOf(d), &buf, nil); err != nil {
		t.Fatal(err)
	}
	if got, want := readTar(t, buf.Bytes()), []entry{{name: "usr/local/bin/tool", mode: 0o755, data: "tool", typ: tar.TypeReg}}; !reflect.DeepEqual(got, want) {
		t.Errorf("entries:\n%s\nwant:\n%s", lineEach(got), lineEach(want))
	}
	for name, e := range map[string]entry{"parent": {name: "../tool", data: "x"}, "absolute": {name: "/tool", data: "x"}, "link": {name: "tool", typ: tar.TypeSymlink, link: "/etc"}} {
		body := makeTgz(t, e)
		_, m := newServer(t, serve(map[string][]byte{"/x.tgz": body}))
		d.Digest = sum512(body)
		if err := m.Write(t.Context(), layerOf(d), io.Discard, nil); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// A download with Repeats can have the same file two times, but only with
// the same content.
func TestWriteRepeats(t *testing.T) {
	a := entry{name: "package/dist/a.js", mode: 0o644, data: "a"}
	for name, c := range map[string]struct {
		again   entry
		repeats bool
		want    string
	}{
		"same":            {a, true, ""},
		"same with a dot": {entry{name: "package/./dist/a.js", mode: 0o644, data: "a"}, true, ""},
		"other content":   {entry{name: "package/dist/a.js", mode: 0o644, data: "b"}, true, "occurs two times"},
		"other size":      {entry{name: "package/dist/a.js", mode: 0o644, data: "aa"}, true, "occurs two times"},
		"parent":          {entry{name: "package/./../a.js", mode: 0o644, data: "a"}, true, "is not valid"},
		"not permitted":   {a, false, "occurs two times"},
	} {
		t.Run(name, func(t *testing.T) {
			body := makeTgz(t, a, c.again)
			_, m := newServer(t, serve(map[string][]byte{"/x.tgz": body}))
			d := archiveOf(body)
			d.Repeats = c.repeats
			var buf bytes.Buffer
			err := m.Write(t.Context(), layerOf(d), &buf, nil)
			if c.want != "" {
				wantReason(t, err, ReasonContent, c.want)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			n := 0
			for _, e := range readTar(t, buf.Bytes()) {
				if strings.HasSuffix(e.name, "/dist/a.js") {
					n++
				}
			}
			if n != 1 {
				t.Errorf("%d files", n)
			}
		})
	}
}

func many(n int) []entry {
	var out []entry
	for i := range n {
		out = append(out, entry{name: fmt.Sprintf("package/%d", i), data: "x"})
	}
	return out
}

func badGzip(t *testing.T, b []byte) []byte {
	t.Helper()
	b = bytes.Clone(b)
	b[len(b)-8] ^= 1
	return b
}

// A wrong checksum is an error also when the archive is valid, and it comes
// before an error of the content.
func TestWriteChecksum(t *testing.T) {
	good := makeTgz(t, entry{name: "package/a", data: "a"})
	for name, body := range map[string][]byte{
		"another archive":    makeTgz(t, entry{name: "package/a", data: "b"}),
		"page of a proxy":    []byte("<html>Sign in</html>"),
		"link in an archive": makeTgz(t, entry{name: "package/a", typ: tar.TypeSymlink, link: "/etc"}),
		"more data":          append(bytes.Clone(good), 0),
	} {
		t.Run(name, func(t *testing.T) {
			_, m := newServer(t, serve(map[string][]byte{"/x.tgz": body}))
			err := m.Write(t.Context(), layerOf(archiveOf(good)), io.Discard, nil)
			wantReason(t, err, ReasonChecksum, "the download of x 1.0 from files.example.com does not have the pinned checksum: it has sha512:"+sum512(body)[:16])
		})
	}
	d := archiveOf(good)
	d.Algorithm = "md5"
	_, m := newServer(t, serve(map[string][]byte{"/x.tgz": good}))
	if err := m.Write(t.Context(), layerOf(d), io.Discard, nil); err == nil || !strings.Contains(err.Error(), "algorithm") {
		t.Errorf("md5: %v", err)
	}
}

// Two downloads cannot write the same file.
func TestWriteTwoDownloads(t *testing.T) {
	b := makeTgz(t, entry{name: "package/a", data: "a"})
	_, m := newServer(t, serve(map[string][]byte{"/x.tgz": b}))
	err := m.Write(t.Context(), layerOf(archiveOf(b), archiveOf(b)), io.Discard, nil)
	wantReason(t, err, ReasonContent, "occurs two times")
}

func TestWriteStatus(t *testing.T) {
	b := makeTgz(t, entry{name: "package/a", data: "a"})
	for _, c := range []struct {
		status, times, requests int
		ok                      bool
	}{
		{404, 100, 1, false},
		{403, 100, 1, false},
		{503, 2, 3, true},
		{429, 1, 2, true},
		{500, 100, maxAttempts, false},
	} {
		n := 0
		s, m := newServer(t, func(w http.ResponseWriter, r *http.Request) {
			if n++; n <= c.times {
				w.WriteHeader(c.status)
				return
			}
			serve(map[string][]byte{"/x.tgz": b})(w, r)
		})
		err := m.Write(t.Context(), layerOf(archiveOf(b)), io.Discard, nil)
		if got := len(s.requests()); got != c.requests {
			t.Errorf("%d: %d requests, want %d", c.status, got, c.requests)
		}
		if c.ok {
			if err != nil {
				t.Errorf("%d: %v", c.status, err)
			}
			continue
		}
		e := wantReason(t, err, ReasonStatus, fmt.Sprintf("cannot download x 1.0: files.example.com sent the HTTP status %d", c.status))
		if e.Status != c.status {
			t.Errorf("status %d, want %d", e.Status, c.status)
		}
	}
}

func TestWriteRequest(t *testing.T) {
	b := makeTgz(t, entry{name: "package/a", data: "a"})
	s, m := newServer(t, serve(map[string][]byte{"/x.tgz": b}))
	if err := m.Write(t.Context(), layerOf(archiveOf(b)), io.Discard, nil); err != nil {
		t.Fatal(err)
	}
	r := s.requests()[0]
	if r.UserAgent() != "sandpit" || r.Header.Get("Accept-Encoding") != "identity" || r.Header.Get("Range") != "" || r.Header.Get("Authorization") != "" {
		t.Errorf("headers %v", r.Header)
	}
}

func TestWriteRedirect(t *testing.T) {
	b := makeTgz(t, entry{name: "package/a", data: "a"})
	d := archiveOf(b)
	d.Hosts = []string{testHost, "assets.example.com:443"}
	for to, ok := range map[string]bool{
		"https://assets.example.com/f?token=canary":                    true,
		"https://ASSETS.example.com:443/f?token=canary":                true,
		"https://evil.example.com/f?token=canary":                      false,
		"https://assets.example.com:8443/f?token=canary":               false,
		"http://assets.example.com/f?token=canary":                     false,
		"https://user@assets.example.com/f?token=canary":               false,
		"https://files.example.com/x.tgz":                              false, // a loop
		"https://" + strings.Repeat("e", 200) + ".example.com/?canary": false,
	} {
		_, m := newServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/x.tgz" {
				http.Redirect(w, r, to, http.StatusFound)
				return
			}
			if r.Host != "assets.example.com" && !strings.EqualFold(r.Host, "assets.example.com:443") && r.Host != "ASSETS.example.com" {
				t.Errorf("a request to %s", r.Host)
			}
			_, _ = w.Write(b)
		})
		err := m.Write(t.Context(), layerOf(d), io.Discard, nil)
		if ok {
			if err != nil {
				t.Errorf("%s: %v", to, err)
			}
			continue
		}
		wantReason(t, err, ReasonRedirect, "redirect")
		if strings.Contains(err.Error(), "canary") {
			t.Errorf("the error has the URL of the redirect: %v", err)
		}
	}
	// The first URL must be in the list too.
	d.Hosts = []string{"assets.example.com:443"}
	s, m := newServer(t, serve(nil))
	wantReason(t, m.Write(t.Context(), layerOf(d), io.Discard, nil), ReasonRedirect, "not in the list")
	if len(s.requests()) != 0 {
		t.Error("a request to a host that is not in the list")
	}
}

// breaker sends n bytes of the rest of b for each request, and then breaks
// the connection. With ranges false, it ignores the Range header.
func breaker(t *testing.T, b []byte, n int, ranges bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		off := 0
		if v := r.Header.Get("Range"); v != "" && ranges {
			if _, err := fmt.Sscanf(v, "bytes=%d-", &off); err != nil {
				t.Errorf("range %q: %v", v, err)
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", off, len(b)-1, len(b)))
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(b)-off))
		if off > 0 {
			w.WriteHeader(http.StatusPartialContent)
		}
		end := min(off+n, len(b))
		_, _ = w.Write(b[off:end])
		if end < len(b) {
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
	}
}

// A broken connection continues from the last byte.
func TestWriteResume(t *testing.T) {
	data := make([]byte, 1<<20)
	for i := range data {
		data[i] = byte(i * i >> 3)
	}
	b := makeTgz(t, entry{name: "package/a", data: string(data)})
	s, m := newServer(t, breaker(t, b, len(b)/3+1, true))
	var lines []string
	var buf bytes.Buffer
	if err := m.Write(t.Context(), layerOf(archiveOf(b)), &buf, func(s string) { lines = append(lines, s) }); err != nil {
		t.Fatal(err)
	}
	if got := readTar(t, buf.Bytes()); got[len(got)-1].data != string(data) {
		t.Error("the file differs")
	}
	if n := len(s.requests()); n != 3 {
		t.Errorf("%d requests, want 3", n)
	}
	if len(lines) != 3 || !strings.Contains(lines[1], "the connection stopped after") {
		t.Errorf("progress %q", lines)
	}

	// A server that ignores the Range header sends the start again. Here
	// each connection stops at the same byte, so the download fails.
	s, m = newServer(t, breaker(t, b, len(b)/2, false))
	err := m.Write(t.Context(), layerOf(archiveOf(b)), io.Discard, nil)
	wantReason(t, err, ReasonNetwork, "the connection stopped after")
	if n := len(s.requests()); n != maxAttempts {
		t.Errorf("%d requests, want %d", n, maxAttempts)
	}

	// The second request gives the complete file with status 200.
	first := true
	_, m = newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if first {
			first = false
			breaker(t, b, len(b)/2, true)(w, r)
			return
		}
		_, _ = w.Write(b)
	})
	if err := m.Write(t.Context(), layerOf(archiveOf(b)), io.Discard, nil); err != nil {
		t.Fatal(err)
	}

	// Another part of the file is an error, not a wrong layer.
	first = true
	_, m = newServer(t, func(w http.ResponseWriter, r *http.Request) {
		if first {
			first = false
			breaker(t, b, len(b)/2, true)(w, r)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(b)-1, len(b)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(b)
	})
	wantReason(t, m.Write(t.Context(), layerOf(archiveOf(b)), io.Discard, nil), ReasonNetwork, "another part of the file")
}

// A server that sends nothing does not stop the download for ever.
func TestWriteIdle(t *testing.T) {
	b := makeTgz(t, entry{name: "package/a", data: "a"})
	for name, sent := range map[string]int{"no header": -1, "no data": 0, "some data": 20} {
		t.Run(name, func(t *testing.T) {
			_, m := newServer(t, func(w http.ResponseWriter, r *http.Request) {
				if sent >= 0 {
					w.Header().Set("Content-Length", fmt.Sprint(len(b)))
					_, _ = w.Write(b[:sent])
					w.(http.Flusher).Flush()
				}
				<-r.Context().Done()
			})
			m.idle = 50 * time.Millisecond
			wantReason(t, m.Write(t.Context(), layerOf(archiveOf(b)), io.Discard, nil), ReasonNetwork, "the server sent no data for 50ms")
		})
	}
}

func TestWriteCancel(t *testing.T) {
	b := makeTgz(t, entry{name: "package/a", data: "a"})
	ctx, cancel := context.WithCancel(t.Context())
	_, m := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(b)))
		_, _ = w.Write(b[:20])
		w.(http.Flusher).Flush()
		cancel()
		<-r.Context().Done()
	})
	if err := m.Write(ctx, layerOf(archiveOf(b)), io.Discard, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("error %v", err)
	}
}

func TestWriteConnection(t *testing.T) {
	m := New(&http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("no route to host")
	}})
	n := 0
	m.sleep = func(context.Context, time.Duration) error { n++; return nil }
	err := m.Write(t.Context(), layerOf(archiveOf(nil)), io.Discard, nil)
	wantReason(t, err, ReasonNetwork, "cannot download x 1.0 from files.example.com: no route to host")
	if n != maxAttempts-1 {
		t.Errorf("%d waits, want %d", n, maxAttempts-1)
	}

	// The caller can find a certificate that this computer does not trust.
	s, m := newServer(t, serve(nil))
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	m.transport.(*http.Transport).TLSClientConfig = nil
	err = m.Write(t.Context(), layerOf(archiveOf(nil)), io.Discard, nil)
	wantReason(t, err, ReasonNetwork, "certificate")
	if ce := (*tls.CertificateVerificationError)(nil); !errors.As(err, &ce) {
		t.Errorf("error %v has no certificate error", err)
	}
}

func TestWriteLimits(t *testing.T) {
	b := makeTgz(t, entry{name: "package/a", data: "a"})
	_, m := newServer(t, serve(map[string][]byte{"/x.tgz": b}))
	m.maxDownload = int64(len(b)) - 1
	wantReason(t, m.Write(t.Context(), layerOf(archiveOf(b)), io.Discard, nil), ReasonNetwork, "more than the limit")
	// The server does not send the size.
	_, m = newServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.(http.Flusher).Flush()
		_, _ = w.Write(b)
	})
	m.maxDownload = int64(len(b)) - 1
	wantReason(t, m.Write(t.Context(), layerOf(archiveOf(b)), io.Discard, nil), ReasonNetwork, "larger than the limit")
	m.maxDownload = maxDownload
	d := archiveOf(b)
	d.Format, d.Dir, d.Pick = officialtemplates.FormatFile, "", []officialtemplates.Pick{{Target: "/usr/local/bin/x", Mode: 0o755}}
	wantReason(t, m.Write(t.Context(), layerOf(d), io.Discard, nil), ReasonNetwork, "did not send the size")
}

type failWriter struct{ n int }

func (f *failWriter) Write(p []byte) (int, error) {
	if f.n -= len(p); f.n < 0 {
		return 0, errDisk
	}
	return len(p), nil
}

var errDisk = errors.New("no space left on device")

// An error of the target is not an error of the download.
func TestWriteTarget(t *testing.T) {
	b := makeTgz(t, entry{name: "package/a", data: strings.Repeat("a", 1<<20)})
	_, m := newServer(t, serve(map[string][]byte{"/x.tgz": b}))
	for _, n := range []int{0, 1000, 600 << 10} {
		err := m.Write(t.Context(), layerOf(archiveOf(b)), &failWriter{n: n}, nil)
		var e *Error
		if !errors.Is(err, errDisk) || errors.As(err, &e) {
			t.Errorf("after %d bytes: error %v", n, err)
		}
	}
}

func TestWriteLinkErrors(t *testing.T) {
	m := New(nil)
	for _, k := range []officialtemplates.Link{
		{Path: "usr/local/bin/x", Target: "y"},
		{Path: "/usr/local/bin/../x", Target: "y"},
		{Path: "/usr/local/bin/x", Target: "/usr/local/bin/none", Hard: true},
		{Path: "/usr/local/bin/x", Target: "/usr/local/bin/x", Hard: true},
		{Path: "/usr/local/bin", Target: "y"},
	} {
		if err := m.Write(t.Context(), &officialtemplates.Layer{Links: []officialtemplates.Link{k}}, io.Discard, nil); err == nil {
			t.Errorf("%+v: no error", k)
		}
	}
}

// A document has the rules of a download, but no checksum.
func TestDocument(t *testing.T) {
	const limit = 16
	get := func(m *Maker, path string) ([]byte, error) {
		return m.Document(t.Context(), "the metadata of x", "https://files.example.com"+path, []string{testHost}, limit)
	}
	s, m := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			_, _ = io.WriteString(w, strings.Repeat("a", limit))
		case "/large":
			_, _ = io.WriteString(w, strings.Repeat("a", limit+1))
		case "/away":
			http.Redirect(w, r, "https://evil.example.com/ok", http.StatusFound)
		case "/down":
			w.WriteHeader(http.StatusBadGateway)
		default:
			http.NotFound(w, r)
		}
	})
	b, err := get(m, "/ok")
	if err != nil || string(b) != strings.Repeat("a", limit) {
		t.Fatalf("got %q, %v", b, err)
	}
	_, err = get(m, "/large")
	wantReason(t, err, ReasonContent, "the download of the metadata of x from files.example.com is not valid: it has more than the limit")
	_, err = get(m, "/away")
	wantReason(t, err, ReasonRedirect, "evil.example.com")
	_, err = get(m, "/none")
	if e := wantReason(t, err, ReasonStatus, "cannot download the metadata of x"); e.Status != http.StatusNotFound {
		t.Errorf("status %d", e.Status)
	}
	before := len(s.requests())
	_, err = get(m, "/down")
	wantReason(t, err, ReasonStatus, "502")
	if n := len(s.requests()) - before; n != documentAttempts {
		t.Errorf("%d requests, want %d", n, documentAttempts)
	}
	if _, err := m.Document(t.Context(), "x", "http://files.example.com/ok", []string{testHost}, limit); err == nil {
		t.Error("an http URL gives no error")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := m.Document(ctx, "x", "https://files.example.com/ok", []string{testHost}, limit); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled request: %v", err)
	}
}
