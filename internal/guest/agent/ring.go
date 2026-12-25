//go:build linux

package agent

// ringSize is the output that an exec keeps for a later attach.
const ringSize = 256 << 10

// maxChunk is the largest chunk in the ring and in one output frame.
const maxChunk = 32 << 10

// outChunk is output of one stream (guestproto.FrameStdout or FrameStderr).
type outChunk struct {
	typ  byte
	data []byte
}

// outputRing keeps the last max bytes of output, with the stream of each
// byte, in order. It is not safe for concurrent use.
type outputRing struct {
	// dropped, when it is not nil, gets the output that leaves the ring, in
	// order. It must not keep p.
	dropped func(p []byte)
	// lost tells that output left the ring.
	lost bool

	max    int
	size   int
	chunks []outChunk // the oldest first; chunks[head:] are in use
	head   int
}

func newOutputRing(max int) *outputRing { return &outputRing{max: max} }

// write adds a copy of p.
func (r *outputRing) write(typ byte, p []byte) {
	if len(p) == 0 || r.max <= 0 {
		return
	}
	if r.size+len(p) > r.max {
		r.lost = true
	}
	if len(p) >= r.max {
		if r.dropped != nil {
			for _, c := range r.chunks[r.head:] {
				r.dropped(c.data)
			}
			r.dropped(p[:len(p)-r.max])
		}
		r.chunks, r.head, r.size = r.chunks[:0], 0, 0
		p = p[len(p)-r.max:]
	}
	for len(p) > 0 {
		// Add to the last chunk when it has the same stream and space.
		if n := len(r.chunks); n > r.head {
			last := &r.chunks[n-1]
			if last.typ == typ && len(last.data) < maxChunk {
				k := min(maxChunk-len(last.data), len(p))
				last.data = append(last.data, p[:k]...)
				r.size += k
				p = p[k:]
				continue
			}
		}
		k := min(maxChunk, len(p))
		c := make([]byte, k, min(maxChunk, max(k, 4096)))
		copy(c, p[:k])
		r.chunks = append(r.chunks, outChunk{typ: typ, data: c})
		r.size += k
		p = p[k:]
	}
	r.trim()
}

func (r *outputRing) trim() {
	for r.size > r.max {
		c := &r.chunks[r.head]
		excess := r.size - r.max
		if r.dropped != nil {
			r.dropped(c.data[:min(excess, len(c.data))])
		}
		if len(c.data) <= excess {
			r.size -= len(c.data)
			r.chunks[r.head] = outChunk{}
			r.head++
			continue
		}
		// Copy the rest, so that the dropped bytes can be freed.
		rest := make([]byte, len(c.data)-excess, cap(c.data))
		copy(rest, c.data[excess:])
		c.data = rest
		r.size -= excess
	}
	// Compact the slice when the dropped part is large.
	if r.head > 64 && r.head*2 > len(r.chunks) {
		n := copy(r.chunks, r.chunks[r.head:])
		clear(r.chunks[n:])
		r.chunks = r.chunks[:n]
		r.head = 0
	}
}

// snapshot returns a copy of the content, the oldest first.
func (r *outputRing) snapshot() []outChunk {
	out := make([]outChunk, 0, len(r.chunks)-r.head)
	for _, c := range r.chunks[r.head:] {
		out = append(out, outChunk{typ: c.typ, data: append([]byte(nil), c.data...)})
	}
	return out
}

// len returns the number of bytes in the ring.
func (r *outputRing) len() int { return r.size }
