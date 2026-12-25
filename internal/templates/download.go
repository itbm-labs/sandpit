package templates

import (
	"io"
	"sync"
	"time"
)

// downloadTick is the shortest time between two reports of the bytes of a
// download.
const downloadTick = 250 * time.Millisecond

// download counts the bytes of the layers that one pull downloads. The
// layers that the store has already do not count.
type download struct {
	total int64
	// report gets the bytes. It runs under mu, so that the reports have the
	// order of the bytes.
	report func(done, total int64)

	mu   sync.Mutex
	done int64
	last time.Time
}

// add counts n bytes, and reports them when the last report is old enough
// or the download is complete.
func (d *download) add(n int) {
	if n <= 0 {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	before := d.done
	// A bad registry can send more bytes than the manifest says. writeBlob
	// then fails; the count never goes over the total.
	d.done = min(d.done+int64(n), d.total)
	if d.done == before {
		return
	}
	if now := time.Now(); d.done == d.total || now.Sub(d.last) >= downloadTick {
		d.last = now
		d.report(d.done, d.total)
	}
}

// count returns the number of bytes until now.
func (d *download) count() int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.done
}

// reader returns rc with a count of the bytes that it gives.
func (d *download) reader(rc io.ReadCloser) io.ReadCloser {
	return &downloadReader{ReadCloser: rc, d: d}
}

type downloadReader struct {
	io.ReadCloser
	d *download
}

func (r *downloadReader) Read(p []byte) (int, error) {
	n, err := r.ReadCloser.Read(p)
	r.d.add(n)
	return n, err
}

// onBytes sets the function of the waiter id that gets the bytes of the
// download, and gives it the last bytes, for a caller that joins a download
// that runs.
func (c *call) onBytes(id int, fn func(done, total int64)) {
	if fn == nil {
		return
	}
	c.emitMu.Lock()
	defer c.emitMu.Unlock()
	c.mu.Lock()
	if c.bytes == nil {
		c.bytes = map[int]func(done, total int64){}
	}
	c.bytes[id] = fn
	done, total := c.doneBytes, c.totalBytes
	c.mu.Unlock()
	if total > 0 {
		fn(done, total)
	}
}

// emitBytes gives the bytes of the download to all waiters.
func (c *call) emitBytes(done, total int64) {
	c.emitMu.Lock()
	defer c.emitMu.Unlock()
	c.mu.Lock()
	c.doneBytes, c.totalBytes = done, total
	fns := make([]func(done, total int64), 0, len(c.bytes))
	for _, fn := range c.bytes {
		fns = append(fns, fn)
	}
	c.mu.Unlock()
	for _, fn := range fns {
		fn(done, total)
	}
}
