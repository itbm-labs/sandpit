package sandbox

import "time"

// The disk check of a running sandbox (diskLoop) visits each file on the
// disk of the sandbox, so it costs CPU time and disk reads. The functions of
// this file leave out the checks that can only find a small change: of an
// idle sandbox, and of a disk with so many files that the checks would take
// a large part of a CPU. The free space of the host, which costs nothing to
// read, shows a guest that takes much disk space.

const (
	// diskIdleCPU is the largest part of the time that an idle sandbox uses
	// a CPU: one hundredth. The guest agent and gVisor use about a quarter
	// of it. A write to the disk is work of gVisor, so the counter has it
	// also when it does not count the guest code (vmm.cpuStat).
	diskIdleCPU = 100
	// diskScanShare is the time from one scan of a busy sandbox to the next,
	// in units of the time that the scan took. So the scans take at most 2
	// percent of one CPU.
	diskScanShare = 50
	// diskMaxGrowth is the most disk space that the host can lose with no
	// new scan. An idle sandbox can also take much space, for example with
	// fallocate.
	diskMaxGrowth = 64 << 20
	// diskMaxSkip is the longest time with no scan, in disk intervals.
	// Another program can free disk space while the guest takes it, so the
	// free space of the host is not a proof.
	diskMaxSkip = 10
)

// diskScan is the last scan of the disk of a sandbox.
type diskScan struct {
	at    time.Time     // the start, or zero when there was no scan
	took  time.Duration // the duration
	bytes int64         // the result
	// before is the state before the scan.
	before diskState
}

// diskState tells how much a sandbox did. A value is 0 when it is not known.
type diskState struct {
	cpu  time.Duration // the CPU time that the sandbox used
	free int64         // the free space of the host for the disk
}

func (rt *runtime) diskState() diskState {
	var s diskState
	s.cpu = time.Duration(rt.m.helperUsage(rt.ctx, rt.e).cpu)
	if n, err := rt.m.diskFree(rt.m.paths.SandboxDataDir(rt.id)); err == nil {
		s.free = n
	}
	return s
}

// scanDisk measures the disk of the sandbox, and returns the bytes. When a
// scan can only find a small change since the last one (diskScan.skip), it
// does not measure, and scanned is false.
func (rt *runtime) scanDisk(last *diskScan, limit int64) (n int64, scanned bool) {
	m := rt.m
	now, state := time.Now(), rt.diskState()
	if last.skip(now, state, limit, m.diskInterval) {
		// The last result is still right, so Get and List do not need a new
		// one (usageTTL).
		m.mu.Lock()
		rt.e.usageAt = now
		m.mu.Unlock()
		return last.bytes, false
	}
	n = m.measure(rt.ctx, rt.e, rt.drv, rt.id)
	*last = diskScan{at: now, took: time.Since(now), bytes: n, before: state}
	return n, true
}

// skip tells if a new scan can only find a small change: the host did not
// lose much disk space since the scan, and the sandbox used almost no CPU
// time or the scan is too new for its cost. A busy sandbox in the last tenth
// of its limit gets each scan. limit is the disk limit, or 0 when there is
// none. For a sandbox that started above its limit, it is the use at which
// the run stops.
func (s *diskScan) skip(now time.Time, state diskState, limit int64, interval time.Duration) bool {
	elapsed := now.Sub(s.at)
	if s.at.IsZero() || elapsed >= diskMaxSkip*interval {
		return false
	}
	if s.before.free <= 0 || state.free <= 0 {
		return false
	}
	growth := int64(diskMaxGrowth)
	if limit > 0 {
		growth = max(min(growth, (limit-s.bytes)/4), 0)
	}
	if s.before.free-state.free > growth {
		return false
	}
	used := state.cpu - s.before.cpu
	if s.before.cpu > 0 && used >= 0 && used <= elapsed/diskIdleCPU {
		return true
	}
	return elapsed < s.took*diskScanShare && (limit <= 0 || s.bytes < limit-limit/10)
}
