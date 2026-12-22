package mirror

import (
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"
)

// target returns the cache size that an eviction leaves for a maximum
// size: EvictPercent of it, or 0 when the cache is off.
func target(limit int64) int64 {
	if limit <= 0 {
		return 0
	}
	return limit / 100 * EvictPercent
}

// makeRoom reserves n bytes for a cache write. When the cache and the
// writes that run now would grow over limit, it first evicts the least
// recently used entries, so that they fit in goal.
func (m *Mirror) makeRoom(n, limit, goal int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.usage+m.reserved+n > limit {
		m.evictLocked(goal - m.reserved - n)
	}
	m.reserved += n
}

// evictToTarget evicts entries when the cache is larger than its maximum
// size, until the cache is at EvictPercent of the maximum size. When the
// cache is off, it removes all entries.
func (m *Mirror) evictToTarget() {
	limit := m.maxBytes()
	if limit > 0 && m.Usage() <= limit {
		return
	}
	if _, err := m.evict(target(limit), false); err != nil {
		m.log.Warn("mirror: eviction failed", "err", err.Error())
	}
}

// evict removes the least recently used entries that no guest reads, until
// the cache size is at most goal. It returns the number of bytes that it
// freed. The error tells that a file could not be removed.
func (m *Mirror) evict(goal int64, clear bool) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	freed, n, err := m.evictLocked(goal)
	if n > 0 {
		if clear {
			m.log.Info("mirror: cleared the cache", "entries", n, "bytes", freed)
		} else {
			m.log.Info("mirror: removed the least recently used cache entries", "entries", n, "bytes", freed)
		}
	}
	return freed, err
}

// evictLocked is evict for a caller that holds m.mu. It removes the files
// under the lock, so that no new entry with the same digest can come
// between the index change and the removal.
func (m *Mirror) evictLocked(goal int64) (freed int64, n int, err error) {
	if goal < 0 {
		goal = 0
	}
	if m.usage <= goal {
		return 0, 0, nil
	}
	list := make([]*entry, 0, len(m.entries))
	for _, e := range m.entries {
		if e.readers == 0 {
			list = append(list, e)
		}
	}
	slices.SortFunc(list, func(a, b *entry) int {
		if c := a.lastUsed.Compare(b.lastUsed); c != 0 {
			return c
		}
		return strings.Compare(a.hex, b.hex)
	})
	var failed int
	for _, e := range list {
		if m.usage <= goal {
			break
		}
		if rerr := os.Remove(m.blobPath(e.hex)); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
			m.log.Warn("mirror: cannot remove a cache file", "digest", "sha256:"+e.hex, "err", errText(rerr))
			failed++
			continue
		}
		m.removeFile(m.metaPath(e.hex))
		delete(m.entries, e.hex)
		m.usage -= e.size
		freed += e.size
		n++
	}
	if failed > 0 {
		err = errors.New("mirror: some cache files could not be removed")
	}
	return freed, n, err
}

// evictLoop runs an eviction pass at once and then each evictInterval,
// until Close.
func (m *Mirror) evictLoop() {
	defer m.wg.Done()
	m.periodic()
	t := time.NewTicker(evictInterval)
	defer t.Stop()
	for {
		select {
		case <-m.closed:
			return
		case <-t.C:
			m.periodic()
		}
	}
}

// periodic is one pass of evictLoop: it evicts entries when the cache is
// too large, and forgets the state of the sandboxes that sent no request
// for a long time.
func (m *Mirror) periodic() {
	m.evictToTarget()
	m.pruneSandboxes()
}
