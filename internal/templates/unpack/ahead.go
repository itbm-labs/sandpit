package unpack

import (
	"context"
	"errors"
	"io"
	"runtime"
	"sync"
)

const (
	// aheadChunk is the size of the pieces in which the layers wait.
	aheadChunk = 256 << 10
	// aheadOwn is what each layer can always have waiting, whatever the
	// other layers have. So the layer that the caller reads never waits
	// for a layer that comes after it.
	aheadOwn = 4 * aheadChunk
	// aheadWorkers limits the layers that a ReadAhead decompresses at the
	// same time.
	aheadWorkers = 4
	// DefaultReadAhead is the memory for the decompressed data that waits
	// for the writer in one call of Layers or Folders.
	DefaultReadAhead int64 = 64 << 20
)

// ReadAhead decompresses the layers of an image ahead of their reader. A
// layer changes the files of the layers before it, so the layers must go to
// the disk one after the other. But their decompression, which takes most
// of the time, does not depend on that order: ReadAhead decompresses the
// layer that the caller reads and the next ones at the same time.
//
// The memory of the data that waits is limited. Next and the readers that
// it returns are for one goroutine.
type ReadAhead struct {
	ctx     context.Context
	cancel  context.CancelFunc
	open    func(i int) (io.ReadCloser, error)
	workers int
	max     int64
	wg      sync.WaitGroup
	stop    func() bool

	mu   sync.Mutex
	cond *sync.Cond // with mu: a change of the fields below
	// layers are all the layers. The first started layers have a worker
	// that runs or ended, active workers run now, and the caller got the
	// first next layers.
	layers  []*aheadLayer
	started int
	active  int
	next    int
	// waiting is the memory of the chunks of all the layers.
	waiting int64
}

// aheadLayer is one layer of a ReadAhead. It is the reader that Next
// returns.
type aheadLayer struct {
	a *ReadAhead

	// The fields below are for ReadAhead.mu.

	// chunks is the data that waits for the reader.
	chunks [][]byte
	// opened tells that the layer is open and its compression is known.
	opened bool
	// err is the end of the layer: io.EOF or an error. It comes after the
	// chunks.
	err error

	// cur is the chunk that the reader reads, and rest what it did not
	// read yet.
	cur, rest []byte
}

// NewReadAhead starts to decompress n layers. open opens the blob of the
// layer i: a tar, a gzip tar or a zstd tar. ReadAhead calls open one time
// for each layer, from several goroutines, and closes the blobs. memory
// limits the decompressed data that waits; zero means DefaultReadAhead.
// The caller must call Close.
func NewReadAhead(ctx context.Context, n int, memory int64, open func(i int) (io.ReadCloser, error)) *ReadAhead {
	if memory <= 0 {
		memory = DefaultReadAhead
	}
	a := &ReadAhead{
		open:    open,
		workers: max(1, min(aheadWorkers, runtime.GOMAXPROCS(0))),
		max:     memory,
		layers:  make([]*aheadLayer, n),
	}
	a.cond = sync.NewCond(&a.mu)
	a.ctx, a.cancel = context.WithCancel(ctx)
	for i := range a.layers {
		a.layers[i] = &aheadLayer{a: a}
	}
	a.stop = context.AfterFunc(a.ctx, func() {
		// With the lock: a waiter is in Wait now, or it sees the end of
		// the context.
		a.mu.Lock()
		a.cond.Broadcast()
		a.mu.Unlock()
	})
	a.mu.Lock()
	a.startLocked()
	a.mu.Unlock()
	return a
}

// startLocked starts workers for the next layers. a.mu must be held.
func (a *ReadAhead) startLocked() {
	for a.active < a.workers && a.started < len(a.layers) && a.ctx.Err() == nil {
		i := a.started
		a.started++
		a.active++
		a.wg.Add(1)
		go a.run(i)
	}
}

// run decompresses the layer i.
func (a *ReadAhead) run(i int) {
	defer a.wg.Done()
	err := a.decompress(i)
	a.mu.Lock()
	a.layers[i].err = err
	a.active--
	a.startLocked()
	a.mu.Unlock()
	a.cond.Broadcast()
}

// decompress reads the layer i to its end into its chunks. It returns
// io.EOF, or the error that ended the layer.
func (a *ReadAhead) decompress(i int) error {
	rc, err := a.open(i)
	if err != nil {
		return err
	}
	defer rc.Close()
	r, closeFn, err := decompress(rc, func() error { return a.waitTurn(i) })
	if err != nil {
		return err
	}
	defer closeFn()
	l := a.layers[i]
	a.mu.Lock()
	l.opened = true
	a.mu.Unlock()
	a.cond.Broadcast()
	for {
		buf := chunkPool.Get().(*[aheadChunk]byte)[:]
		n, err := 0, error(nil)
		for n < len(buf) && err == nil {
			var m int
			m, err = r.Read(buf[n:])
			n += m
		}
		if n > 0 {
			if perr := a.put(l, buf[:n]); perr != nil {
				return perr
			}
		}
		if err != nil {
			return err
		}
	}
}

// waitTurn waits until the caller reads the layer i.
func (a *ReadAhead) waitTurn(i int) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	for a.next <= i {
		if err := a.ctx.Err(); err != nil {
			return err
		}
		a.cond.Wait()
	}
	return nil
}

// put gives a chunk to the reader of l. It waits until there is memory for
// it.
func (a *ReadAhead) put(l *aheadLayer, chunk []byte) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	for a.waiting+aheadChunk > a.max && len(l.chunks)*aheadChunk >= aheadOwn {
		if err := a.ctx.Err(); err != nil {
			return err
		}
		a.cond.Wait()
	}
	if err := a.ctx.Err(); err != nil {
		return err
	}
	l.chunks = append(l.chunks, chunk)
	a.waiting += aheadChunk
	a.cond.Broadcast()
	return nil
}

// Next returns the reader of the tar stream of the next layer. It waits
// until the layer is open. The caller must read a layer to its end before
// it calls Next again. After the last layer, Next returns io.EOF.
func (a *ReadAhead) Next() (io.Reader, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.ctx.Err(); err != nil {
		return nil, err
	}
	if a.next == len(a.layers) {
		return nil, io.EOF
	}
	l := a.layers[a.next]
	a.next++
	a.cond.Broadcast()
	for !l.opened && l.err == nil {
		if err := a.ctx.Err(); err != nil {
			return nil, err
		}
		a.cond.Wait()
	}
	if !l.opened {
		if errors.Is(l.err, io.EOF) {
			// open gave io.EOF as its error. It is not the end of a layer.
			return nil, io.ErrUnexpectedEOF
		}
		return nil, l.err
	}
	return l, nil
}

// Read reads the tar stream of the layer.
func (l *aheadLayer) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if len(l.rest) == 0 {
		if err := l.fill(); err != nil {
			return 0, err
		}
	}
	n := copy(p, l.rest)
	l.rest = l.rest[n:]
	return n, nil
}

// fill gets the next chunk.
func (l *aheadLayer) fill() error {
	a := l.a
	if l.cur != nil {
		chunkPool.Put((*[aheadChunk]byte)(l.cur[:aheadChunk]))
		l.cur, l.rest = nil, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for len(l.chunks) == 0 && l.err == nil {
		if err := a.ctx.Err(); err != nil {
			return err
		}
		a.cond.Wait()
	}
	if len(l.chunks) == 0 {
		return l.err
	}
	l.cur, l.chunks[0] = l.chunks[0], nil
	l.chunks = l.chunks[1:]
	l.rest = l.cur
	a.waiting -= aheadChunk
	a.cond.Broadcast()
	return nil
}

// Close stops the workers and waits for them. A blob whose Read waits must
// get an error first, for example from the close of its connection.
func (a *ReadAhead) Close() {
	a.cancel()
	a.wg.Wait()
	a.stop()
}

// chunkPool keeps the memory of the chunks.
var chunkPool = sync.Pool{New: func() any { return new([aheadChunk]byte) }}
