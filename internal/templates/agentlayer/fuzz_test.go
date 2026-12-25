package agentlayer

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"path"
	"strings"
	"testing"

	"github.com/klauspost/compress/gzip"

	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

// FuzzArchive reads any archive. The layer never has an entry outside the
// folder of the download, a link, a whiteout or the owner of the archive,
// and it never gets larger than the limits.
func FuzzArchive(f *testing.F) {
	for _, es := range [][]entry{
		{{name: "package/a", mode: 0o755, data: "a"}, {name: "package/b/c", mode: 0o600, data: "c"}},
		{{name: "package/../../etc/passwd", data: "x"}},
		{{name: "package/.wh.a"}},
		{{name: "package/a", typ: tar.TypeSymlink, link: "/etc"}, {name: "package/a/b", data: "x"}},
		{{name: "package/a", typ: tar.TypeLink, link: "/etc/passwd"}},
		{{name: "pax_global_header", typ: tar.TypeXGlobalHeader}, {name: "package/", typ: tar.TypeDir}, {name: "package/" + strings.Repeat("n", 120), data: "x"}},
	} {
		f.Add(makeTar(f, es...), false)
		f.Add(makeTgz(f, es...), true)
	}
	f.Fuzz(func(t *testing.T, b []byte, zipped bool) {
		if !zipped {
			// The fuzzer finds a valid tar stream much faster than a valid
			// gzip stream.
			b = compress(t, b)
		}
		const limit = 1 << 20
		var buf bytes.Buffer
		w := newLayerWriter(&buf, limit, 1000)
		d := &officialtemplates.Download{Dir: "/usr/local/lib/node_modules/x"}
		if err := w.archive(d, bytes.NewReader(b)); err != nil {
			var c *contentError
			if !errors.As(err, &c) {
				t.Fatalf("error %v is not an error of the content", err)
			}
			return
		}
		if err := w.tw.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := gzip.NewReader(bytes.NewReader(b)); err != nil {
			t.Fatalf("no error for a file that is not gzip: %v", err)
		}
		tr := tar.NewReader(&buf)
		seen := map[string]bool{}
		var total int64
		for {
			h, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			n := strings.TrimSuffix(h.Name, "/")
			if n != "usr/local/lib/node_modules/x" && !strings.HasPrefix(n, "usr/local/lib/node_modules/x/") || path.Clean(n) != n || strings.HasPrefix(path.Base(n), ".wh.") {
				t.Fatalf("the layer has the name %q", h.Name)
			}
			if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir || h.Uid != 0 || h.Gid != 0 || h.Mode&^0o755 != 0 || len(h.PAXRecords) > 1 {
				t.Fatalf("the layer has the entry %+v", h)
			}
			if seen[n] || n != "usr/local/lib/node_modules/x" && !seen[path.Dir(n)] {
				t.Fatalf("the entry %q comes two times or before its folder", n)
			}
			seen[n] = true
			total += h.Size
		}
		if total > limit {
			t.Fatalf("the layer has %d bytes", total)
		}
	})
}
