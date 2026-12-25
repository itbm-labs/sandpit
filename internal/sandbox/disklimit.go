package sandbox

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/internal/termtext"
)

// The disk limit of a driver that does not apply it itself, for example
// gVisor (deviceDiskLimit): the manager measures the disk of a running
// sandbox (diskLoop), and stops the sandbox above the limit.
//
// A sandbox above its limit can start again, so that the user can delete
// files or copy the work out of the sandbox. That run has a margin
// (diskMargin): it stops when the disk uses the margin more than at the
// start (Sandbox.DiskStop). A guest cannot start its sandbox, so it cannot
// take a second margin. When the disk use is not above the limit any more,
// the limit applies again.

// diskAlertLevels are the parts of the disk limit, in percent, at which the
// user gets a disk-usage alert, the largest first.
var diskAlertLevels = [...]int{90, 80}

const (
	// diskLevelBack is how far, in percent of the limit, the disk use must
	// go below an alert level before that level can send an alert again.
	diskLevelBack = 5
	// The margin of a start above the limit is 5 percent of the limit, in
	// these bounds.
	minDiskMargin = 64 << 20
	maxDiskMargin = 1 << 30
)

// diskMargin returns how much a sandbox that starts above its limit can
// write.
func diskMargin(limit int64) int64 {
	return min(max(limit/20, minDiskMargin), maxDiskMargin)
}

// diskStopFor returns the disk use above which the manager stops a run that
// starts with n bytes on the disk: the limit, or more when n is above it.
func diskStopFor(limit, n int64) int64 {
	if n <= limit {
		return limit
	}
	return n + diskMargin(limit)
}

// diskLevel returns the alert level (diskAlertLevels) of n bytes, or 0. old
// is the level before: a level ends only when the disk use goes
// diskLevelBack below it, so that a disk use that goes up and down near a
// level does not send an alert each time.
func diskLevel(old int, limit, n int64) int {
	used := float64(n) / float64(limit) * 100
	for _, l := range diskAlertLevels {
		if used >= float64(l) || (old >= l && used >= float64(l-diskLevelBack)) {
			return l
		}
	}
	return 0
}

// admitDisk measures the disk of a sandbox before a start. When the disk
// uses more than the limit, the run gets a margin (Sandbox.DiskStop), and
// the user gets an alert.
func (m *manager) admitDisk(ctx context.Context, e *entry, drv backend.Driver, sb *Sandbox) {
	limit := sb.Resources.DiskBytes
	stop := int64(0)
	if limit > 0 && !deviceDiskLimit(drv) {
		if n := m.measure(ctx, e, drv, sb.ID); n > limit {
			stop = diskStopFor(limit, n)
			m.log.Warn("a sandbox starts above its disk limit", "sandbox", sb.Name, "bytes", n, "limit", limit, "stop", stop)
			m.alertDisk(sb.Name, events.AlertDiskUsage, n, limit, fmt.Sprintf(
				"Sandbox %s starts with a disk that uses %s, more than its limit of %s. The daemon stops it above %s. Delete files in the sandbox, or copy your work out with sandpit cp.",
				sb.Name, termtext.Size(n), termtext.Size(limit), termtext.Size(stop)))
		}
	}
	if stop != sb.DiskStop {
		m.update(e, func(s *Sandbox) { s.DiskStop = stop })
	}
}

// alertDisk sends an alert about the disk of a sandbox that uses n bytes.
func (m *manager) alertDisk(name, kind string, n, limit int64, msg string) {
	m.alert(name, kind, msg, map[string]string{
		"sandbox": name,
		"bytes":   strconv.FormatInt(n, 10),
		"limit":   strconv.FormatInt(limit, 10),
		"percent": strconv.Itoa(diskPercent(limit, n)),
	})
}

// diskPercent returns n in percent of limit, rounded down.
func diskPercent(limit, n int64) int { return int(float64(n) / float64(limit) * 100) }

// noteDiskLevel sends an alert when the disk of a running sandbox reaches a
// higher level (diskLevel).
func (rt *runtime) noteDiskLevel(limit, n int64) {
	m := rt.m
	m.mu.Lock()
	old := rt.e.diskLevel
	level := diskLevel(old, limit, n)
	rt.e.diskLevel = level
	m.mu.Unlock()
	if level <= old || n > limit {
		return
	}
	m.log.Warn("a sandbox nears its disk limit", "sandbox", rt.name, "bytes", n, "limit", limit)
	m.alertDisk(rt.name, events.AlertDiskUsage, n, limit, fmt.Sprintf(
		"The disk of sandbox %s uses %s, %d percent of its limit of %s. The daemon stops the sandbox above the limit. Delete files that you do not need in the sandbox.",
		rt.name, termtext.Size(n), diskPercent(limit, n), termtext.Size(limit)))
}

// diskLoop checks the disk usage of a running sandbox. It checks every
// diskInterval, and more often when the disk nears the use at which the
// sandbox stops (nextDiskCheck). A check with no news costs almost nothing
// (scanDisk). It sends a disk-usage alert near the limit.
// When the disk uses more than its limit, or more than stop for a sandbox
// that started above its limit, it sends a disk-limit alert and stops the
// sandbox, so that the guest cannot fill the host file system. An update of
// the limit (updateSettings) applies at the next check. A sandbox of a
// DeviceDiskLimit driver has no diskLoop (deviceDiskLimit).
func (rt *runtime) diskLoop() {
	m := rt.m
	floor := min(m.diskInterval, diskMinInterval)
	limit, stop := rt.diskLimits()
	m.mu.Lock()
	prev, prevAt := rt.e.usage, rt.e.usageAt
	m.mu.Unlock()
	wait := m.diskInterval
	var scan diskScan
	if stop > limit {
		// The margin is small, so do not wait a full interval.
		wait = nextDiskCheck(m.diskInterval, floor, stop, prev, 0)
	}
	for {
		select {
		case <-rt.ctx.Done():
			return
		case <-time.After(wait):
		}
		_, stopNow := rt.diskLimits()
		n, scanned := rt.scanDisk(&scan, stopNow)
		if rt.ctx.Err() != nil {
			return
		}
		now := time.Now()
		oldLimit, oldStop := limit, stop
		if limit, stop = rt.diskLimits(); limit <= 0 {
			wait = m.diskInterval
			continue
		}
		if !scanned && limit == oldLimit && stop == oldStop {
			continue
		}
		if n > stop {
			rt.overDisk(n, limit, stop)
			return
		}
		if stop > limit && n <= limit {
			m.log.Info("the disk use of a sandbox is not above its limit any more", "sandbox", rt.name, "bytes", n, "limit", limit)
			stop = limit
			m.update(rt.e, func(s *Sandbox) { s.DiskStop = 0 })
		}
		rt.noteDiskLevel(limit, n)
		var rate float64
		if !prevAt.IsZero() && now.After(prevAt) && n > prev {
			rate = float64(n-prev) / now.Sub(prevAt).Seconds()
		}
		prev, prevAt = n, now
		wait = nextDiskCheck(m.diskInterval, floor, stop, n, rate)
	}
}

// diskLimits returns the disk limit of the sandbox now, and the disk use
// above which the manager stops it.
func (rt *runtime) diskLimits() (limit, stop int64) {
	m := rt.m
	m.mu.Lock()
	defer m.mu.Unlock()
	limit = rt.e.sb.Resources.DiskBytes
	return limit, max(rt.e.sb.DiskStop, limit)
}

// overDisk alerts the user and stops the sandbox, whose disk uses n bytes,
// more than its limit or than stop.
func (rt *runtime) overDisk(n, limit, stop int64) {
	m := rt.m
	use := fmt.Sprintf("uses %s, more than its limit of %s", termtext.Size(n), termtext.Size(limit))
	if stop > limit {
		use += " and the margin of " + termtext.Size(diskMargin(limit)) + " of this start"
	}
	m.log.Warn("sandbox disk limit: stopping the sandbox", "sandbox", rt.name, "bytes", n, "limit", limit, "stop", stop)
	next := fmt.Sprintf("start it again with sandpit start %[1]s to delete files or to copy your work out (it can then write %[2]s more), or give it a larger disk with sandpit update %[1]s --disk SIZE",
		rt.name, termtext.Size(diskMargin(limit)))
	m.alertDisk(rt.name, events.AlertDiskLimit, n, limit, "The disk of sandbox "+rt.name+" "+use+". The daemon stops the sandbox. To rescue your work, "+next+".")
	msg := "the daemon stopped the sandbox because its disk " + use + "; " + next
	m.goBackground(func() { m.stopForDisk(rt.e, rt, msg) })
}

// saveMaxBytes returns the largest layer of a template save of sb. A
// sandbox above its disk limit can be saved too: a template of it is a way
// to a sandbox with a larger limit.
func (m *manager) saveMaxBytes(ctx context.Context, e *entry, sb *Sandbox, max int64) int64 {
	limit := sb.Resources.DiskBytes
	if limit <= 0 || limit >= max {
		return max
	}
	if drv := m.drivers[sb.Backend]; drv != nil && !deviceDiskLimit(drv) {
		limit = diskStopFor(limit, m.measure(ctx, e, drv, sb.ID))
	}
	return min(limit, max)
}
