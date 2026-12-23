package client

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// secretText is the content of a host file outside the source folder. It
// must never appear in a stream of WriteTar.
const secretText = "PRIVATE-KEY-5f1c0a7e"

// raceTree makes <tmp>/src/build with notes.txt and the folder zzz, and
// <tmp>/outside/.ssh/id_ed25519 with the secret. It returns the build
// folder and the outside .ssh folder.
func raceTree(t *testing.T) (build, ssh string) {
	t.Helper()
	base := t.TempDir()
	build = filepath.Join(base, "src", "build")
	ssh = filepath.Join(base, "outside", ".ssh")
	for _, d := range []string{filepath.Join(build, "zzz"), ssh} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, body := range map[string]string{
		filepath.Join(build, "notes.txt"):  "notes, and some more text",
		filepath.Join(build, "zzz", "a"):   "a",
		filepath.Join(ssh, "id_ed25519"):   secretText,
		filepath.Join(ssh, "notes.txt"):    secretText,
		filepath.Join(ssh, "a"):            secretText,
		filepath.Join(build, "zzz", "b"):   "b",
		filepath.Join(build, "zzz", "c.c"): "c",
	} {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return build, ssh
}

// swapToLink replaces p with a symbolic link to target. A folder at p moves
// to p+".real".
func swapToLink(p, target string) error {
	tmp := p + ".lnk"
	_ = os.Remove(tmp)
	if err := os.Symlink(target, tmp); err != nil {
		return err
	}
	if fi, err := os.Lstat(p); err == nil && fi.IsDir() {
		if err := rename(p, p+".real"); err != nil {
			return err
		}
	}
	return rename(tmp, p)
}

// rename renames oldpath to newpath, a name in the same folder. It can
// replace a file that is open, also on Windows: os.Root uses the POSIX
// rename of Windows, and os.Rename does not.
func rename(oldpath, newpath string) error {
	root, err := os.OpenRoot(filepath.Dir(oldpath))
	if err != nil {
		return err
	}
	defer root.Close()
	return root.Rename(filepath.Base(oldpath), filepath.Base(newpath))
}

// hookWriter calls fn with each write, before it keeps the bytes.
type hookWriter struct {
	buf bytes.Buffer
	fn  func(p []byte)
}

func (h *hookWriter) Write(p []byte) (int, error) {
	h.fn(p)
	return h.buf.Write(p)
}

// hasHeader tells if p is the tar header block of the entry name.
func hasHeader(p []byte, name string) bool {
	return len(p) >= 512 && bytes.HasPrefix(p, append([]byte(name), 0))
}

// TestWriteTarSwapAfterCheck swaps an entry for a link to a host secret
// while WriteTar writes the header of the entry: after the check of the
// entry, before or while WriteTar reads it. The stream must not hold the
// secret.
func TestWriteTarSwapAfterCheck(t *testing.T) {
	for _, tc := range []struct {
		name   string
		header string // swap while the header of this entry is written
		swap   func(build, ssh string) error
	}{
		{"file", "build/notes.txt", func(build, ssh string) error {
			return swapToLink(filepath.Join(build, "notes.txt"), filepath.Join(ssh, "id_ed25519"))
		}},
		{"folder", "build/zzz/", func(build, ssh string) error {
			return swapToLink(filepath.Join(build, "zzz"), ssh)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			build, ssh := raceTree(t)
			swapped := false
			w := &hookWriter{fn: func(p []byte) {
				if !swapped && hasHeader(p, tc.header) {
					swapped = true
					if err := tc.swap(build, ssh); err != nil {
						t.Error(err)
					}
				}
			}}
			err := WriteTar(w, build, TarOptions{})
			if !swapped {
				t.Fatalf("no header %s in the stream (err %v)", tc.header, err)
			}
			if bytes.Contains(w.buf.Bytes(), []byte(secretText[:5])) {
				t.Fatalf("the stream holds the host secret (err %v): %q", err, tarSummary(w.buf.Bytes()))
			}
		})
	}
}

// TestWriteTarConcurrentSwaps keeps swapping a file and a folder of the
// source for links to a host secret, as a hostile agent can do in its
// workspace, while WriteTar runs again and again.
func TestWriteTarConcurrentSwaps(t *testing.T) {
	build, ssh := raceTree(t)
	notes, zzz := filepath.Join(build, "notes.txt"), filepath.Join(build, "zzz")
	var stop atomic.Bool
	var files, folders atomic.Int64
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for !stop.Load() {
			if swapToLink(notes, filepath.Join(ssh, "id_ed25519")) == nil {
				files.Add(1)
			}
			if swapToLink(zzz, ssh) == nil {
				folders.Add(1)
			}
			// Swap back: a real file and a real folder again.
			_ = os.WriteFile(notes+".new", []byte("notes, and some more text"), 0o600)
			_ = rename(notes+".new", notes)
			_ = os.Remove(zzz)
			_ = rename(zzz+".real", zzz)
		}
	}()
	defer func() {
		stop.Store(true)
		wg.Wait()
	}()
	deadline := time.Now().Add(2 * time.Second)
	runs, fails := 0, 0
	for ; runs < 3000 && time.Now().Before(deadline); runs++ {
		var buf bytes.Buffer
		err := WriteTar(&buf, build, TarOptions{})
		if err != nil {
			fails++
		}
		if bytes.Contains(buf.Bytes(), []byte(secretText[:5])) {
			t.Fatalf("run %d: the stream holds the host secret (err %v): %q", runs, err, tarSummary(buf.Bytes()))
		}
	}
	t.Logf("%d runs, %d stopped with an error; %d swaps of the file, %d of the folder", runs, fails, files.Load(), folders.Load())
	if files.Load() == 0 || folders.Load() == 0 {
		t.Error("no swap worked, so the test checked nothing")
	}
}

// TestWriteTarFIFOSwap checks that a FIFO that replaces a file after the
// check does not block WriteTar.
func TestWriteTarFIFOSwap(t *testing.T) {
	build, _ := raceTree(t)
	notes := filepath.Join(build, "notes.txt")
	fi, err := os.Lstat(notes)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(notes); err != nil {
		t.Fatal(err)
	}
	if err := mkfifo(notes); err != nil {
		t.Skip("no FIFO:", err)
	}
	done := make(chan error, 1)
	go func() {
		w := &tarWalker{tw: tar.NewWriter(io.Discard)}
		done <- w.top(notes, "notes.txt", fi)
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "changed while it was read") {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("WriteTar blocks on a FIFO")
	}
}

func tarSummary(data []byte) string {
	var out []string
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		b, _ := io.ReadAll(tr)
		out = append(out, h.Name+"="+string(b))
	}
	return strings.Join(out, ", ")
}
