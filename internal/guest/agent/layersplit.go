//go:build linux

package agent

import (
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

const (
	// splitChunk is the size of one read of the stream of a disk build.
	splitChunk = 256 << 10
	// splitMemory limits the layer bytes that wait for a decompressor.
	splitMemory = 64 << 20
)

// layerSplit gives each layer of the one stream of a disk build its own
// reader, so that the guest can decompress several layers at the same time.
//
// One goroutine reads the stream and gives each byte to the queue of its
// layer. The memory of all the queues is limited: when it is full, the
// goroutine waits, and the daemon then waits too. This never blocks a
// build. The bytes of a layer come before the bytes of the layers after it.
// Thus, when the queues are full, the first layer that is not complete has
// bytes in its queue, or it has all its bytes.
type layerSplit struct {
	max int

	mu   sync.Mutex
	cond *sync.Cond // with mu: a change of the fields below
	// waiting is the number of bytes in all the queues.
	waiting int
	closed  bool
	parts   []*splitPart
}

// splitPart is the reader of one layer. Only one goroutine reads it.
type splitPart struct {
	s    *layerSplit
	size int64

	// The fields below are for layerSplit.mu.

	queue [][]byte
	// got is the number of bytes that came from the stream.
	got int64
	// read is the number of bytes that the reader took.
	read int64
	// err ends the layer before its last byte.
	err error
	// closed tells that the reader needs no more bytes.
	closed bool

	// cur is the chunk that the reader reads, and rest what it did not
	// read yet.
	cur, rest []byte
}

// errSplitClosed is the error of a read after the end of the build.
var errSplitClosed = errors.New("the disk build ended")

// newLayerSplit starts to read the layers from r. The caller must call
// close. After close, the goroutine that reads r ends at the next return
// of r.Read, and it ignores the bytes of that read. So after a build that
// failed, r is good only to be read to its end and closed.
func newLayerSplit(layers []guestproto.Layer, r io.Reader, memory int) *layerSplit {
	s := &layerSplit{max: memory}
	s.cond = sync.NewCond(&s.mu)
	for _, l := range layers {
		s.parts = append(s.parts, &splitPart{s: s, size: l.Size})
	}
	go s.run(r)
	return s
}

// run reads the stream to the last byte of the last layer.
func (s *layerSplit) run(r io.Reader) {
	for i, p := range s.parts {
		for left := p.size; left > 0; {
			buf := splitPool.Get().(*[splitChunk]byte)[:]
			// Fill the chunk: each one uses the memory of a full chunk.
			n, err := io.ReadFull(r, buf[:min(left, splitChunk)])
			if n > 0 && !s.put(p, buf[:n]) {
				return
			}
			left -= int64(n)
			if err != nil {
				s.fail(i, err)
				return
			}
		}
	}
}

// put gives a chunk to the layer p. It waits until there is memory for it.
// It returns false after close.
func (s *layerSplit) put(p *splitPart, chunk []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for !s.closed && s.waiting > 0 && s.waiting+splitChunk > s.max {
		s.cond.Wait()
	}
	if s.closed {
		return false
	}
	p.got += int64(len(chunk))
	if !p.closed {
		p.queue = append(p.queue, chunk)
		s.waiting += splitChunk
	}
	s.cond.Broadcast()
	return true
}

// fail ends the layer i, where the stream had an error, and the layers
// after it.
func (s *layerSplit) fail(i int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.parts[i:] {
		p.err = err
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			p.err = fmt.Errorf("the stream ended after %d of %d bytes", p.got, p.size)
		}
	}
	s.cond.Broadcast()
}

// close ends the reads of the layers.
func (s *layerSplit) close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.cond.Broadcast()
}

// open returns the reader of the layer i.
func (s *layerSplit) open(i int) (io.ReadCloser, error) { return s.parts[i], nil }

// unread returns the number of bytes of the layer i that its reader did
// not take.
func (s *layerSplit) unread(i int) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.parts[i].size - s.parts[i].read
}

// Read reads the bytes of the layer. It returns io.EOF only after the last
// byte of the layer.
func (p *splitPart) Read(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	if len(p.rest) == 0 {
		if err := p.fill(); err != nil {
			return 0, err
		}
	}
	n := copy(b, p.rest)
	p.rest = p.rest[n:]
	return n, nil
}

// fill gets the next chunk.
func (p *splitPart) fill() error {
	if p.cur != nil {
		splitPool.Put((*[splitChunk]byte)(p.cur[:splitChunk]))
		p.cur, p.rest = nil, nil
	}
	s := p.s
	s.mu.Lock()
	defer s.mu.Unlock()
	for len(p.queue) == 0 {
		switch {
		case p.read == p.size:
			return io.EOF
		case p.err != nil:
			return p.err
		case s.closed:
			return errSplitClosed
		}
		s.cond.Wait()
	}
	p.cur, p.queue[0] = p.queue[0], nil
	p.queue = p.queue[1:]
	p.rest = p.cur
	p.read += int64(len(p.cur))
	s.waiting -= splitChunk
	s.cond.Broadcast()
	return nil
}

// Close drops the bytes of the layer that nobody read.
func (p *splitPart) Close() error {
	s := p.s
	s.mu.Lock()
	defer s.mu.Unlock()
	p.closed = true
	s.waiting -= len(p.queue) * splitChunk
	p.queue = nil
	s.cond.Broadcast()
	return nil
}

// splitPool keeps the memory of the chunks.
var splitPool = sync.Pool{New: func() any { return new([splitChunk]byte) }}
