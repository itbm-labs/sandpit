//go:build linux

package agent

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/zstd"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

func gzipBytes(t testing.TB, data []byte) []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func zstdBytes(t testing.TB, data []byte) []byte {
	zw, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer zw.Close()
	return zw.EncodeAll(data, nil)
}

// buildAgent is an agent of a builder VM with a target folder. It does not
// run: the tests call diskBuild directly.
func buildAgent(t *testing.T) (*agent, string, *testWriter) {
	dir := t.TempDir()
	log := &testWriter{}
	a := &agent{
		opts: options{build: &buildTarget{dir: dir}},
		log:  newLogger(log),
		quit: make(chan struct{}),
	}
	return a, dir, log
}

// diskBuildCall runs one disk.build call over net.Pipe. The client writes
// body in its own goroutine, as the yamux window lets the daemon do, so
// that an early answer of the guest does not block. It returns the first
// and the second answer. net.Pipe has no close of one side only. Thus,
// when body is shorter than the layers, the client closes the pipe after
// body, and gets no second answer.
func diskBuildCall(t testing.TB, a *agent, layers []guestproto.Layer, body []byte) (first, second guestproto.Response, secondErr error) {
	var total int64
	for _, l := range layers {
		total += l.Size
	}
	short := int64(len(body)) < total
	srv, cli := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer srv.Close()
		a.diskBuild(guestproto.Request{Op: guestproto.OpDiskBuild, Layers: layers}, srv)
	}()
	defer func() {
		cli.Close()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatal("diskBuild did not return")
		}
	}()
	_ = cli.SetDeadline(time.Now().Add(30 * time.Second))
	if err := guestproto.ReadJSON(cli, &first); err != nil {
		t.Fatalf("read the first answer: %v", err)
	}
	if !first.OK {
		return first, second, nil
	}
	go func() {
		_, _ = cli.Write(body)
		if short {
			cli.Close()
		}
	}()
	secondErr = guestproto.ReadJSON(cli, &second)
	if short && secondErr == nil {
		t.Fatalf("an answer to a short stream: %+v", second)
	}
	return first, second, secondErr
}

func layersOf(mediaType string, blobs ...[]byte) []guestproto.Layer {
	var out []guestproto.Layer
	for _, b := range blobs {
		out = append(out, guestproto.Layer{MediaType: mediaType, Size: int64(len(b))})
	}
	return out
}

// The layers go into the target in sequence: a gzip, a zstd and a plain
// tar layer, with a whiteout and an opaque folder, and with the owners of
// the tar entries.
func TestDiskBuildLayers(t *testing.T) {
	a, dir, log := buildAgent(t)
	l1 := makeTarOwned(t, []tarEntry{
		{name: "etc/", typ: tar.TypeDir, mode: 0o755},
		{name: "etc/os-release", typ: tar.TypeReg, body: "ID=test\n"},
		{name: "etc/old", typ: tar.TypeReg, body: "old"},
		{name: "opt/", typ: tar.TypeDir, mode: 0o755},
		{name: "opt/a", typ: tar.TypeReg, body: "a"},
		{name: "bin/sh", typ: tar.TypeSymlink, linkname: "busybox"},
	}, 1234, 5678)
	l2 := makeTar(t, []tarEntry{
		{name: "etc/.wh.old", typ: tar.TypeReg},
		{name: "opt/.wh..wh..opq", typ: tar.TypeReg},
		{name: "opt/b", typ: tar.TypeReg, body: "b"},
	})
	l3 := makeTar(t, []tarEntry{{name: "home/agent/x", typ: tar.TypeReg, body: "plain"}})
	b1, b2 := gzipBytes(t, l1), zstdBytes(t, l2)
	layers := []guestproto.Layer{
		{MediaType: "application/vnd.oci.image.layer.v1.tar+gzip", Size: int64(len(b1))},
		{MediaType: "application/vnd.oci.image.layer.v1.tar+zstd", Size: int64(len(b2))},
		{MediaType: "application/vnd.oci.image.layer.v1.tar", Size: int64(len(l3))},
	}
	body := slices.Concat(b1, b2, l3)
	first, second, err := diskBuildCall(t, a, layers, body)
	if !first.OK || err != nil || !second.OK {
		t.Fatalf("answers %+v and %+v (%v)\n%s", first, second, err, log.String())
	}
	for p, want := range map[string]string{"etc/os-release": "ID=test\n", "opt/b": "b", "home/agent/x": "plain"} {
		if got, err := os.ReadFile(filepath.Join(dir, p)); err != nil || string(got) != want {
			t.Errorf("%s: %q, %v; want %q", p, got, err, want)
		}
	}
	for _, p := range []string{"etc/old", "opt/a"} {
		if _, err := os.Lstat(filepath.Join(dir, p)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is still there: %v", p, err)
		}
	}
	if l, err := os.Readlink(filepath.Join(dir, "bin/sh")); err != nil || l != "busybox" {
		t.Errorf("bin/sh: %q, %v", l, err)
	}
	if os.Geteuid() == 0 {
		fi, err := os.Lstat(filepath.Join(dir, "etc/os-release"))
		if err != nil {
			t.Fatal(err)
		}
		if st := fi.Sys().(*syscall.Stat_t); st.Uid != 1234 || st.Gid != 5678 {
			t.Errorf("the owner is %d:%d, want 1234:5678", st.Uid, st.Gid)
		}
	}
	// A builder VM builds one disk.
	first, _, _ = diskBuildCall(t, a, layers, body)
	if first.OK || !strings.Contains(first.Error, "already built") {
		t.Fatalf("second build: %+v", first)
	}
}

func makeTarOwned(t testing.TB, entries []tarEntry, uid, gid int) []byte {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		mode := e.mode
		if mode == 0 {
			mode = 0o644
		}
		hdr := &tar.Header{Name: e.name, Typeflag: e.typ, Linkname: e.linkname, Mode: mode, Size: int64(len(e.body)),
			Uid: uid, Gid: gid, ModTime: time.Unix(1700000000, 0), Format: tar.FormatPAX}
		if e.typ != tar.TypeReg {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if hdr.Size > 0 {
			if _, err := io.WriteString(tw, e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// The finish function runs after the layers, and its error is the answer.
func TestDiskBuildFinish(t *testing.T) {
	a, _, _ := buildAgent(t)
	var ran bool
	a.opts.build.finish = func() error { ran = true; return errors.New("remount failed") }
	l := makeTar(t, []tarEntry{{name: "a", typ: tar.TypeReg, body: "a"}})
	first, second, err := diskBuildCall(t, a, layersOf("application/x-tar", l), l)
	if !first.OK || err != nil || second.OK || !strings.Contains(second.Error, "remount failed") || !ran {
		t.Fatalf("answers %+v and %+v (%v), finish ran %v", first, second, err, ran)
	}
}

// Bad requests get an error in the first answer. Bad streams get an error
// in the second answer, and the guest reads the rest of the stream.
func TestDiskBuildErrors(t *testing.T) {
	good := makeTar(t, []tarEntry{{name: "a", typ: tar.TypeReg, body: strings.Repeat("x", 4096)}})
	gz := gzipBytes(t, good)
	badGzip := slices.Clone(gz)
	badGzip[len(badGzip)-5] ^= 0xff // the CRC
	for _, tc := range []struct {
		name   string
		layers []guestproto.Layer
		body   []byte
		first  string // an error of the first answer
		second string // an error of the second answer
	}{
		{name: "no layers", first: "no layers"},
		{name: "too many layers", layers: make([]guestproto.Layer, maxBuildLayers+1), first: "the limit is"},
		{name: "no media type", layers: []guestproto.Layer{{Size: 1}}, first: "media type"},
		{name: "media type with space", layers: []guestproto.Layer{{MediaType: "a b", Size: 1}}, first: "media type"},
		{name: "negative size", layers: []guestproto.Layer{{MediaType: "m", Size: -1}}, first: "bad size"},
		{name: "too large", layers: []guestproto.Layer{{MediaType: "m", Size: maxBuildBytes}, {MediaType: "m", Size: 1}}, first: "bad size"},
		{name: "short stream", layers: []guestproto.Layer{{MediaType: "m", Size: int64(len(good)) + 100}}, body: good, second: "ended after"},
		{name: "short tar", layers: []guestproto.Layer{{MediaType: "m", Size: int64(len(gz))}}, body: gz[:len(gz)/2], second: "layer 1 of 1"},
		{name: "bad gzip checksum", layers: layersOf("m", badGzip), body: badGzip, second: "layer 1 of 1"},
		{name: "bad tar", layers: layersOf("m", []byte("not a tar stream")), body: []byte("not a tar stream"), second: "layer 1 of 1"},
		{name: "unsafe name", layers: layersOf("m", makeTar(t, []tarEntry{{name: "../x", typ: tar.TypeReg, body: "x"}})),
			body: makeTar(t, []tarEntry{{name: "../x", typ: tar.TypeReg, body: "x"}}), second: `".." element`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, dir, log := buildAgent(t)
			first, second, err := diskBuildCall(t, a, tc.layers, tc.body)
			if tc.first != "" {
				if first.OK || !strings.Contains(first.Error, tc.first) {
					t.Fatalf("first answer %+v, want an error with %q", first, tc.first)
				}
				return
			}
			if !first.OK {
				t.Fatalf("first answer %+v", first)
			}
			switch {
			case err != nil:
				// A short stream gets no answer: the guest logs the error.
				if !strings.Contains(log.String(), tc.second) {
					t.Fatalf("no second answer (%v), and the log has no %q:\n%s", err, tc.second, log.String())
				}
			case second.OK || !strings.Contains(second.Error, tc.second):
				t.Fatalf("second answer %+v, want an error with %q", second, tc.second)
			}
			if _, err := os.Lstat(filepath.Join(filepath.Dir(dir), "x")); err == nil {
				t.Fatal("a file outside the target")
			}
		})
	}
}

// The unpacked size limit counts all layers together.
func TestUnpackStreamLimit(t *testing.T) {
	l := makeTar(t, []tarEntry{{name: "a", typ: tar.TypeReg, body: strings.Repeat("x", 3000)}})
	layers := layersOf("m", l, l)
	err := unpackStream(context.Background(), layers, bytes.NewReader(slices.Concat(l, l)), t.TempDir(), int64(len(l))+100)
	if !errors.Is(err, errBuildTooLarge) {
		t.Fatalf("got %v, want %v", err, errBuildTooLarge)
	}
	if err := unpackStream(context.Background(), layers, bytes.NewReader(slices.Concat(l, l)), t.TempDir(), 2*int64(len(l))); err != nil {
		t.Fatalf("at the limit: %v", err)
	}
	// An empty layer is a valid empty tar stream.
	if err := unpackStream(context.Background(), layersOf("m", nil), bytes.NewReader(nil), t.TempDir(), 1); err != nil {
		t.Fatalf("empty layer: %v", err)
	}
}

// A sandbox refuses disk.build, and its hello answer does not list the
// feature. A builder VM lists the feature and serves only the disk build.
func TestDiskBuildModes(t *testing.T) {
	g := startGuest(t, guestproto.Config{}, nil)
	if resp := g.call(guestproto.Request{Op: guestproto.OpHello}); slices.Contains(resp.Features, guestproto.FeatureDiskBuild) {
		t.Fatalf("a sandbox lists %s: %q", guestproto.FeatureDiskBuild, resp.Features)
	}
	_, err := g.client.Call(guestproto.Request{Op: guestproto.OpDiskBuild, Layers: layersOf("m", []byte("x"))})
	if err == nil || err.Error() != "disk.build is not supported by this guest agent" {
		t.Fatalf("disk.build in a sandbox: %v", err)
	}

	dir := t.TempDir()
	b := startGuest(t, guestproto.Config{}, func(o *options) {
		o.build = &buildTarget{dir: dir}
		o.configPath = filepath.Join(dir, "no-config.json") // a builder VM reads no config
	})
	for _, op := range []string{guestproto.OpHello, guestproto.OpHealth} {
		resp := b.call(guestproto.Request{Op: op})
		if !slices.Contains(resp.Features, guestproto.FeatureDiskBuild) || !slices.IsSorted(resp.Features) {
			t.Fatalf("%s of a builder VM lists %q", op, resp.Features)
		}
	}
	_, err = b.client.Call(guestproto.Request{Op: guestproto.OpExecStart, ExecID: "x", Argv: []string{"/bin/true"}})
	if err == nil || !strings.Contains(err.Error(), "a builder VM does not serve exec.start") {
		t.Fatalf("exec in a builder VM: %v", err)
	}
	// The disk build over the real protocol.
	l := gzipBytes(t, makeTar(t, []tarEntry{{name: "hello", typ: tar.TypeReg, body: "world"}}))
	st, resp, err := b.client.Stream(guestproto.Request{Op: guestproto.OpDiskBuild, Layers: layersOf("m", l)})
	if err != nil || !resp.OK {
		t.Fatalf("disk.build: %+v, %v", resp, err)
	}
	if _, err := st.Write(l); err != nil {
		t.Fatal(err)
	}
	_ = st.Close() // the yamux close is a close of the write side
	var done guestproto.Response
	if err := guestproto.ReadJSON(st, &done); err != nil || !done.OK {
		t.Fatalf("second answer %+v, %v", done, err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "hello")); string(got) != "world" {
		t.Fatalf("hello: %q", got)
	}
}

// FuzzDiskBuildFrames sends a request and a stream of layer bytes to the
// disk build of a builder VM. The guest must answer, must not panic and
// must not write outside the target folder.
func FuzzDiskBuildFrames(f *testing.F) {
	tarData := makeTar(f, []tarEntry{{name: "a/b", typ: tar.TypeReg, body: "data"}, {name: "a/.wh.c", typ: tar.TypeReg}})
	gz := gzipBytes(f, tarData)
	add := func(layers []guestproto.Layer, body []byte) {
		req, _ := json.Marshal(guestproto.Request{Op: guestproto.OpDiskBuild, Layers: layers})
		f.Add(req, body)
	}
	add(layersOf("application/vnd.oci.image.layer.v1.tar", tarData), tarData)
	add(layersOf("application/vnd.oci.image.layer.v1.tar+gzip", gz), gz)
	add(layersOf("m", tarData, gz), slices.Concat(tarData, gz))
	add(layersOf("m", zstdBytes(f, tarData)), zstdBytes(f, tarData))
	add([]guestproto.Layer{{MediaType: "m", Size: 10}}, []byte("short"))
	add(nil, nil)
	f.Fuzz(func(t *testing.T, reqJSON, body []byte) {
		var req guestproto.Request
		if json.Unmarshal(reqJSON, &req) != nil {
			return
		}
		var total int64
		for _, l := range req.Layers {
			total += l.Size
		}
		if total < 0 || total > 1<<20 {
			return // the client below writes only the body
		}
		parent := t.TempDir()
		dir := filepath.Join(parent, "target")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		// A small limit: a few bytes of zstd can give gigabytes of zeros.
		a := &agent{opts: options{build: &buildTarget{dir: dir, maxBytes: 4 << 20}}, log: newLogger(io.Discard), quit: make(chan struct{})}
		srv, cli := net.Pipe()
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer srv.Close()
			a.diskBuild(req, srv)
		}()
		_ = cli.SetDeadline(time.Now().Add(20 * time.Second))
		var first guestproto.Response
		if err := guestproto.ReadJSON(cli, &first); err != nil {
			t.Fatalf("no first answer: %v", err)
		}
		if first.OK {
			// As in diskBuildCall: net.Pipe has no close of one side.
			short := int64(len(body)) < total
			go func() {
				_, _ = cli.Write(body)
				if short {
					cli.Close()
				}
			}()
			var second guestproto.Response
			if err := guestproto.ReadJSON(cli, &second); err != nil && !short {
				t.Fatalf("no second answer: %v", err)
			}
		}
		cli.Close()
		<-done
		entries, err := os.ReadDir(parent)
		if err != nil || len(entries) != 1 {
			t.Fatalf("the parent folder changed: %v %v", entries, err)
		}
	})
}
