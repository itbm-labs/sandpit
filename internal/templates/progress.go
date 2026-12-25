package templates

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// progressEvery is the time between two status lines of a download. Tests
// change it.
var progressEvery = 2 * time.Second

// byteProgress counts the bytes of several files that a pull reads at the
// same time, and shows one status line for all of them.
type byteProgress struct {
	// what starts each line, for example "downloading the base image".
	what  string
	total int64
	done  atomic.Int64
	emit  func(string)
	stop  chan struct{}
	ended sync.WaitGroup
}

// newByteProgress shows the first line, and then a line after each time
// progressEvery until close runs.
func newByteProgress(what string, total int64, emit func(string)) *byteProgress {
	p := &byteProgress{what: what, total: total, emit: emit, stop: make(chan struct{})}
	emit(fmt.Sprintf("%s (%s)", what, formatBytes(total)))
	t := time.NewTicker(progressEvery)
	p.ended.Go(func() {
		defer t.Stop()
		for {
			select {
			case <-p.stop:
				return
			case <-t.C:
				// A registry can send more bytes than it told. writeBlob
				// refuses them.
				done := min(p.done.Load(), p.total)
				emit(fmt.Sprintf("%s: %s of %s (%d%%)", what, formatBytes(done), formatBytes(total), percent(done, total)))
			}
		}
	})
	return p
}

// close ends the status lines. No line comes after it.
func (p *byteProgress) close() {
	close(p.stop)
	p.ended.Wait()
}

// reader counts the bytes that a caller reads from rc.
func (p *byteProgress) reader(rc io.ReadCloser) io.ReadCloser {
	return &countReader{ReadCloser: rc, n: &p.done}
}

type countReader struct {
	io.ReadCloser
	n *atomic.Int64
}

func (c *countReader) Read(b []byte) (int, error) {
	n, err := c.ReadCloser.Read(b)
	c.n.Add(int64(n))
	return n, err
}

// percent returns done of total in percent. The sizes of an image can be up
// to maxBlobSize for each layer, so the product fits.
func percent(done, total int64) int64 {
	if total <= 0 {
		return 100
	}
	return done * 100 / total
}

// jointProgress makes one status line of two jobs that run at the same time.
// An operation shows only its last line, so the lines of one job would hide
// the other job.
type jointProgress struct {
	emit func(string)
	mu   sync.Mutex
	// parts are the last lines of the jobs, or "" for a job that has ended.
	parts [2]string
	last  time.Time
}

// job returns the function for the status lines of job i.
func (j *jointProgress) job(i int) func(string) {
	return func(line string) {
		j.mu.Lock()
		defer j.mu.Unlock()
		first := j.parts[i] == ""
		j.parts[i] = line
		// Both jobs give a line each progressEvery. One of them is enough.
		if !first && j.parts[1-i] != "" && time.Since(j.last) < progressEvery*3/4 {
			return
		}
		j.show()
	}
}

// done ends job i. When the other job has ended too, it shows line. If not,
// the line of the other job stays: the operation still waits for that job.
func (j *jointProgress) done(i int, line string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.parts[i] = ""
	if j.parts[1-i] != "" {
		j.show()
	} else if line != "" {
		j.emit(line)
	}
}

// show sends the lines of the jobs that run. The caller holds j.mu, so that
// the lines keep their order.
func (j *jointProgress) show() {
	j.last = time.Now()
	var lines []string
	for _, p := range j.parts {
		if p != "" {
			lines = append(lines, p)
		}
	}
	j.emit(strings.Join(lines, "; "))
}
