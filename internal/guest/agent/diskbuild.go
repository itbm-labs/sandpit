//go:build linux

package agent

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"sync"

	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/zstd"

	"github.com/itbm-labs/sandpit/internal/guestproto"
	"github.com/itbm-labs/sandpit/internal/templates/unpack"
)

// Limits of a disk build request.
const (
	// maxBuildLayers is the largest number of layers.
	maxBuildLayers = 256
	// maxBuildBytes is the largest sum of the layer sizes. The unpacked
	// size has the limit unpack.DefaultMaxBytes.
	maxBuildBytes int64 = 2 * unpack.DefaultMaxBytes
	// maxMediaType is the longest media type of a layer.
	maxMediaType = 255
	// zstdMaxWindow limits the memory of the zstd decoder, as the unpack
	// package does: 128 MiB, the largest window of "zstd --long".
	zstdMaxWindow = 1 << 27
)

// buildTarget is the new base disk of a builder VM. Stage 0 makes its file
// system and mounts it. With a build target, sandpit-init serves only
// hello, health, shutdown and guestproto.OpDiskBuild, and the hello answer
// lists guestproto.FeatureDiskBuild. A sandbox has no build target, so its
// hello answer does not list the feature, and it refuses the operation.
type buildTarget struct {
	// dir is the root folder of the file system of the disk.
	dir string
	// finish runs after the layers are in dir: it writes the data to the
	// disk and makes the file system read-only. Nil does nothing.
	finish func() error
	// maxBytes is the largest number of unpacked bytes of all the layers
	// together. Zero means unpack.DefaultMaxBytes.
	maxBytes int64

	mu   sync.Mutex
	used bool
}

// begin marks the target as used. It returns false when a build already
// started: a builder VM builds one disk.
func (t *buildTarget) begin() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.used {
		return false
	}
	t.used = true
	return true
}

// featureList returns the features of this guest agent for the hello and
// health answers: the registered features, and guestproto.FeatureDiskBuild
// in a builder VM, or guestproto.FeatureClock and guestproto.FeatureStats in
// the microVM of a sandbox. The disk build is not a feature of a sandbox,
// so this file does not register it. An export VM serves only the layer export, so
// it lists only guestproto.FeatureLayerExport.
func (a *agent) featureList() []string {
	if a.opts.export != nil {
		return []string{guestproto.FeatureLayerExport}
	}
	f := features()
	if a.opts.build != nil && !slices.Contains(f, guestproto.FeatureDiskBuild) {
		f = append(f, guestproto.FeatureDiskBuild)
	}
	if a.opts.vm && a.opts.build == nil {
		f = append(f, guestproto.FeatureClock, guestproto.FeatureStats)
	}
	slices.Sort(f)
	return f
}

// diskBuild handles guestproto.OpDiskBuild. In a builder VM, it unpacks
// the layers that the daemon sends into the new base disk, with the unpack
// package of the templates. Thus the parser of the untrusted layers runs
// in the VM, not on the host. The guestproto package describes the stream.
// In a sandbox, diskBuild refuses the call.
func (a *agent) diskBuild(req guestproto.Request, st net.Conn) {
	t := a.opts.build
	if t == nil {
		_ = guestproto.WriteJSON(st, notSupported(guestproto.OpDiskBuild))
		return
	}
	if err := checkBuildLayers(req.Layers); err != nil {
		_ = guestproto.WriteJSON(st, errResp("%v", err))
		return
	}
	if !t.begin() {
		_ = guestproto.WriteJSON(st, errResp("this builder VM already built its disk"))
		return
	}
	if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-a.quit:
			cancel()
		case <-ctx.Done():
		}
	}()
	a.log.printf("disk.build: unpacking %d layers", len(req.Layers))
	limit := t.maxBytes
	if limit <= 0 {
		limit = unpack.DefaultMaxBytes
	}
	err := unpackStream(ctx, req.Layers, st, t.dir, limit)
	if err == nil && t.finish != nil {
		err = t.finish()
	}
	if err != nil {
		a.log.printf("disk.build: %v", err)
		_ = guestproto.WriteJSON(st, errResp("build the disk: %v", err))
		// The daemon writes all the layer bytes before it reads the
		// answer, so read them, as files.put does.
		drain(st)
		return
	}
	a.log.printf("disk.build: the disk is ready")
	if err := guestproto.WriteJSON(st, guestproto.Response{OK: true}); err != nil {
		return
	}
	// Keep the stream open until the daemon closes it.
	if n := drain(st); n > 0 {
		a.log.printf("disk.build: ignored %d bytes that are not zero after the last layer", n)
	}
}

// checkBuildLayers checks the layers of a request.
func checkBuildLayers(layers []guestproto.Layer) error {
	if len(layers) == 0 {
		return errors.New("the request has no layers")
	}
	if len(layers) > maxBuildLayers {
		return fmt.Errorf("the request has %d layers; the limit is %d", len(layers), maxBuildLayers)
	}
	var total int64
	for i, l := range layers {
		if l.MediaType == "" || len(l.MediaType) > maxMediaType || !printableASCII(l.MediaType) {
			return fmt.Errorf("layer %d has a bad media type", i+1)
		}
		if l.Size < 0 || l.Size > maxBuildBytes-total {
			return fmt.Errorf("layer %d has a bad size, or the layers have more than %d bytes", i+1, maxBuildBytes)
		}
		total += l.Size
	}
	return nil
}

func printableASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// errBuildTooLarge tells that the unpacked layers are larger than the
// limit.
var errBuildTooLarge = errors.New("the unpacked layers are larger than the size limit")

// unpackStream reads the layers from r, each with exactly its size, and
// unpacks them into dst, in sequence. A layer is a tar, a gzip tar or a
// zstd tar. As in the unpack package, the magic bytes give the
// compression. limit is the largest number of unpacked bytes of all the
// layers together.
func unpackStream(ctx context.Context, layers []guestproto.Layer, r io.Reader, dst string, limit int64) error {
	opts := unpack.Options{}
	if os.Geteuid() == 0 {
		// Keep the owners of the tar entries. The builder VM runs as root.
		opts.Chown = func(uid, gid int) (int, int, bool) { return uid, gid, true }
	} else {
		opts.SkipDevices = true // tests with no root
	}
	// The budget counts the bytes of the tar streams, so it ends before
	// the limit of the unpack package, which counts the file bytes.
	opts.MaxBytes = limit
	b := &byteBudget{left: limit}
	buf := make([]byte, 64<<10)
	for i, l := range layers {
		lr := &io.LimitedReader{R: r, N: l.Size}
		if err := unpackLayer(ctx, lr, dst, opts, b, buf); err != nil {
			return fmt.Errorf("layer %d of %d: %w", i+1, len(layers), err)
		}
		if lr.N > 0 {
			return fmt.Errorf("layer %d of %d: the stream ended after %d of %d bytes", i+1, len(layers), l.Size-lr.N, l.Size)
		}
	}
	return nil
}

// unpackLayer unpacks one layer. It reads the whole layer, so that the
// gzip checksum is checked and the next layer starts at the right byte.
func unpackLayer(ctx context.Context, r *io.LimitedReader, dst string, opts unpack.Options, b *byteBudget, buf []byte) error {
	if b.left <= 0 {
		return errBuildTooLarge
	}
	dr, closeFn, err := decompressLayer(r)
	if err != nil {
		return err
	}
	defer closeFn()
	cr := &budgetReader{r: dr, b: b}
	if err := unpack.Tar(ctx, cr, dst, opts); err != nil {
		if errors.Is(err, errBuildTooLarge) {
			return errBuildTooLarge
		}
		return err
	}
	// Read the rest of the stream after the end of the tar. The bytes
	// count against the size limit.
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		_, err := cr.Read(buf)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read the layer: %w", err)
		}
	}
	// A decompressor reads to the end of its input, so only a stream that
	// ended early leaves layer bytes. Make sure of it.
	if r.N > 0 {
		n, err := io.CopyBuffer(io.Discard, r, buf)
		if err != nil {
			return fmt.Errorf("read the layer: %w", err)
		}
		if n > 0 {
			return fmt.Errorf("the layer has %d bytes after its compressed data", n)
		}
	}
	return nil
}

// decompressLayer returns a reader of the tar stream of a layer. The
// magic bytes give the compression.
func decompressLayer(r io.Reader) (io.Reader, func(), error) {
	br := bufio.NewReaderSize(r, 1<<20)
	magic, err := br.Peek(4)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, nil, fmt.Errorf("read the layer: %w", err)
	}
	switch {
	case bytes.HasPrefix(magic, []byte{0x1f, 0x8b}):
		zr, err := gzip.NewReader(br)
		if err != nil {
			return nil, nil, fmt.Errorf("read the gzip layer: %w", err)
		}
		return zr, func() { zr.Close() }, nil
	case bytes.HasPrefix(magic, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		zr, err := zstd.NewReader(br,
			zstd.WithDecoderConcurrency(1),
			zstd.WithDecoderLowmem(true),
			zstd.WithDecoderMaxWindow(zstdMaxWindow))
		if err != nil {
			return nil, nil, fmt.Errorf("read the zstd layer: %w", err)
		}
		return zr, zr.Close, nil
	default:
		return br, func() {}, nil
	}
}

// byteBudget is the number of unpacked bytes that the layers can still
// have.
type byteBudget struct{ left int64 }

// budgetReader counts the bytes that it reads against a budget. It gives
// errBuildTooLarge when the budget is used up.
type budgetReader struct {
	r io.Reader
	b *byteBudget
}

func (r *budgetReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	r.b.left -= int64(n)
	if r.b.left < 0 {
		return n, errBuildTooLarge
	}
	return n, err
}
