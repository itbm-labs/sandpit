package review

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// future is a Since value after each host change of a test, so that the
// conflict check finds no conflict.
var future = time.Now().Add(time.Hour).UnixNano()

// sha gives the hex SHA-256 of s.
func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// host is a host workspace of a test.
type host struct {
	t    testing.TB
	dir  string
	root *os.Root
}

// newHost makes an empty host workspace.
func newHost(t testing.TB) *host {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "ws")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return &host{t: t, dir: dir, root: root}
}

// file writes a host file with the mode perm.
func (h *host) file(p, data string, perm fs.FileMode) *host {
	h.t.Helper()
	full := filepath.Join(h.dir, filepath.FromSlash(p))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(data), perm); err != nil {
		h.t.Fatal(err)
	}
	if err := os.Chmod(full, perm); err != nil {
		h.t.Fatal(err)
	}
	return h
}

// mkdir makes a host folder with the mode perm.
func (h *host) mkdir(p string, perm fs.FileMode) *host {
	h.t.Helper()
	full := filepath.Join(h.dir, filepath.FromSlash(p))
	if err := os.MkdirAll(full, 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.Chmod(full, perm); err != nil {
		h.t.Fatal(err)
	}
	return h
}

// link makes a host symbolic link.
func (h *host) link(p, target string) *host {
	h.t.Helper()
	full := filepath.Join(h.dir, filepath.FromSlash(p))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		h.t.Fatal(err)
	}
	if err := os.Symlink(target, full); err != nil {
		h.t.Fatal(err)
	}
	return h
}

// upper is the upper layer of a test: the entries and the content of the
// files.
type upper struct {
	entries []guestproto.ReviewEntry
	data    map[string]string
}

// newUpper gives an empty upper layer.
func newUpper() *upper { return &upper{data: map[string]string{}} }

// file adds a file.
func (u *upper) file(p, data string, mode uint32) *upper {
	u.entries = append(u.entries, guestproto.ReviewEntry{
		Path: p, Type: guestproto.ReviewFile, Mode: mode, Size: int64(len(data)), SHA256: sha(data), Since: future,
	})
	u.data[p] = data
	return u
}

// dir adds a folder.
func (u *upper) dir(p string, mode uint32) *upper {
	u.entries = append(u.entries, guestproto.ReviewEntry{Path: p, Type: guestproto.ReviewDirectory, Mode: mode, Since: future})
	return u
}

// opaque adds an opaque folder.
func (u *upper) opaque(p string, mode uint32) *upper {
	u.entries = append(u.entries, guestproto.ReviewEntry{Path: p, Type: guestproto.ReviewDirectory, Mode: mode, Opaque: true, Since: future})
	return u
}

// link adds a symbolic link.
func (u *upper) link(p, target string) *upper {
	u.entries = append(u.entries, guestproto.ReviewEntry{Path: p, Type: guestproto.ReviewSymlink, Mode: 0o777, Link: target, Since: future})
	return u
}

// whiteout adds a whiteout.
func (u *upper) whiteout(p string) *upper {
	u.entries = append(u.entries, guestproto.ReviewEntry{Path: p, Type: guestproto.ReviewWhiteout, Since: future})
	return u
}

// add adds an entry as it is.
func (u *upper) add(e guestproto.ReviewEntry) *upper {
	u.entries = append(u.entries, e)
	return u
}

// fetcher is a Fetcher of the files of an upper layer. It writes the tar
// stream as overlay.ReviewTar does.
type fetcher struct {
	u     *upper
	mu    sync.Mutex
	calls [][]string
	// change changes the content of each sent file, when it is set.
	change func(p, data string) string
}

// Fetch implements Fetcher.
func (f *fetcher) Fetch(ctx context.Context, paths []string) (io.ReadCloser, error) {
	f.mu.Lock()
	f.calls = append(f.calls, append([]string(nil), paths...))
	f.mu.Unlock()
	byPath := map[string]guestproto.ReviewEntry{}
	for _, e := range f.u.entries {
		byPath[e.Path] = e
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, p := range paths {
		e, ok := byPath[p]
		if !ok {
			return nil, fmt.Errorf("%s is not in the upper layer", p)
		}
		if err := writeTarEntry(tw, e, f.content(p)); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return io.NopCloser(&buf), nil
}

// content gives the content of the upper file p.
func (f *fetcher) content(p string) string {
	data := f.u.data[p]
	if f.change != nil {
		data = f.change(p, data)
	}
	return data
}

// writeTarEntry writes one entry as overlay.ReviewTar does.
func writeTarEntry(tw *tar.Writer, e guestproto.ReviewEntry, data string) error {
	hdr := &tar.Header{Name: e.Path, Mode: int64(e.Mode), ModTime: time.Unix(1, 0)}
	switch e.Type {
	case guestproto.ReviewFile:
		hdr.Typeflag = tar.TypeReg
		hdr.Size = int64(len(data))
	case guestproto.ReviewDirectory:
		hdr.Typeflag = tar.TypeDir
		hdr.Name += "/"
	case guestproto.ReviewSymlink:
		hdr.Typeflag = tar.TypeSymlink
		hdr.Linkname = e.Link
	default:
		return fmt.Errorf("%s is not a file, a folder or a symbolic link", e.Path)
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err := io.WriteString(tw, data)
	return err
}

// compare runs Compare with the entries of u against the host h.
func compare(t testing.TB, h *host, u *upper, o CompareOptions) *Diff {
	t.Helper()
	o.Root = h.root
	d, err := Compare(context.Background(), u.entries, o)
	if err != nil {
		t.Fatalf("Compare: %v", err)
	}
	return d
}

// byPath gives the changes of d by path.
func byPath(d *Diff) map[string]Change {
	m := map[string]Change{}
	for _, c := range d.Changes {
		m[c.Path] = c
	}
	return m
}

// foldsCase tells if the file system of the test folders ignores case in
// names, as the file systems of macOS normally do.
func foldsCase(t testing.TB) bool {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "probe"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := os.Lstat(filepath.Join(dir, "PROBE"))
	return err == nil
}

// setCaseFold sets caseFold for one test.
func setCaseFold(t testing.TB, v bool) {
	old := caseFold
	caseFold = v
	t.Cleanup(func() { caseFold = old })
}

// needUnix skips a test on Windows, which has no Unix modes and needs
// rights for symbolic links.
func needUnix(t testing.TB) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the test needs Unix modes and symbolic links")
	}
}

// testingWindows tells if the tests run on Windows.
func testingWindows() bool { return runtime.GOOS == "windows" }
