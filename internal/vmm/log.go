package vmm

import (
	"os"
	"sync"
)

// maxLogBytes is the size limit of vmm.log. The guest init writes to it
// through runsc, so a guest could otherwise fill the runtime folder.
const maxLogBytes = 8 << 20

// cappedLog writes to a log file and empties the file when it reaches the
// limit. It never returns an error, so that a log problem cannot stop the
// helper or the guest.
type cappedLog struct {
	mu      sync.Mutex
	f       *os.File
	size    int64
	max     int64
	regular bool
}

func newCappedLog(f *os.File, max int64) *cappedLog {
	c := &cappedLog{f: f, max: max}
	if fi, err := f.Stat(); err == nil && fi.Mode().IsRegular() {
		c.regular = true
		c.size = fi.Size()
	}
	return c
}

func (c *cappedLog) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	total := len(p)
	if c.regular && c.size+int64(len(p)) > c.max {
		// The driver opens the file with O_APPEND, so writes go to the
		// new end after the truncation.
		if err := c.f.Truncate(0); err == nil {
			c.size = 0
			n, _ := c.f.WriteString("sandpit-vmm: the log reached its size limit and was emptied\n")
			c.size += int64(n)
		}
		if int64(len(p)) > c.max/2 {
			p = p[len(p)-int(c.max/2):]
		}
	}
	n, _ := c.f.Write(p)
	c.size += int64(n)
	return total, nil
}
