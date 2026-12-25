package sandbox

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/helperproto"
)

func TestDiskScanSkip(t *testing.T) {
	const interval = 30 * time.Second
	start := time.Now()
	idle := diskScan{at: start, took: 10 * time.Millisecond, bytes: 1 << 30, before: diskState{cpu: time.Minute, free: 100 << 30}}
	slow := idle // a disk with many files
	slow.took = 2 * time.Second
	for _, tc := range []struct {
		name  string
		scan  diskScan
		after time.Duration
		cpu   time.Duration
		used  int64 // the disk space that the host lost
		limit int64
		want  bool
	}{
		{"idle", idle, interval, 85 * time.Millisecond, 1 << 20, 20 << 30, true},
		{"idle with no limit", idle, interval, 85 * time.Millisecond, 1 << 20, 0, true},
		{"the host has more space", idle, interval, 0, -10 << 30, 20 << 30, true},
		{"idle for some intervals", idle, 9 * interval, 800 * time.Millisecond, 0, 20 << 30, true},
		{"idle for too long", idle, 10 * interval, 0, 0, 20 << 30, false},
		{"busy", idle, interval, 400 * time.Millisecond, 0, 20 << 30, false},
		{"much space with little CPU time", idle, interval, time.Millisecond, 65 << 20, 20 << 30, false},
		{"much space with no limit", idle, interval, time.Millisecond, 65 << 20, 0, false},
		{"idle near the limit, some space", idle, interval, time.Millisecond, 2 << 20, 1<<30 + 4<<20, false},
		{"idle near the limit", idle, interval, time.Millisecond, 1 << 20, 1<<30 + 4<<20, true},
		{"above the limit", idle, interval, time.Millisecond, 1, 1 << 29, false},
		{"a new counter", idle, interval, -time.Second, 0, 20 << 30, false},
		{"many files, busy", slow, 3 * interval, time.Minute, 1 << 20, 20 << 30, true},
		{"many files, busy with no limit", slow, 3 * interval, time.Minute, 1 << 20, 0, true},
		{"many files, busy for some time", slow, 4 * interval, time.Minute, 1 << 20, 20 << 30, false},
		{"many files, busy, much space", slow, interval, time.Minute, 65 << 20, 20 << 30, false},
		{"many files, busy near the limit", slow, interval, time.Minute, 0, 1<<30 + 1<<20, false},
	} {
		state := diskState{cpu: tc.scan.before.cpu + tc.cpu, free: tc.scan.before.free - tc.used}
		if got := tc.scan.skip(start.Add(tc.after), state, tc.limit, interval); got != tc.want {
			t.Errorf("%s: skip = %t, want %t", tc.name, got, tc.want)
		}
	}
	// With no counter or no free space, each check scans the disk.
	full := diskState{cpu: time.Minute, free: 100 << 30}
	for name, s := range map[string]struct {
		scan  diskScan
		state diskState
	}{
		"no scan":        {diskScan{}, full},
		"no CPU before":  {diskScan{at: start, before: diskState{free: 100 << 30}}, full},
		"no CPU now":     {idle, diskState{free: 100 << 30}},
		"no free before": {diskScan{at: start, before: diskState{cpu: time.Minute}}, full},
		"no free now":    {idle, diskState{cpu: time.Minute}},
	} {
		if s.scan.skip(start.Add(interval), s.state, 0, interval) {
			t.Errorf("%s: skip", name)
		}
	}
}

// TestDiskLoopIdle checks that the disk of an idle sandbox gets no scan at
// each interval, and that work in the sandbox gets one.
func TestDiskLoopIdle(t *testing.T) {
	te := newTestEnv(t)
	var cpu atomic.Int64
	cpu.Store(int64(time.Minute))
	te.mi.diskInterval = 50 * time.Millisecond
	te.mi.diskFree = func(string) (int64, error) { return 100 << 30, nil }
	te.drv.mu.Lock()
	te.drv.control = func(_ string, req helperproto.ControlRequest) helperproto.ControlResponse {
		return helperproto.ControlResponse{OK: req.Op == helperproto.OpStats, CPUNanos: cpu.Load(), CPUSource: helperproto.CPUSourceProc}
	}
	te.drv.mu.Unlock()
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "d"), Start: true, Resources: backend.Resources{DiskBytes: 1 << 30}})
	eventually(t, "helper session", func() bool { return te.gw.served(sb.ID) > 0 })
	calls := te.drv.diskCalls.Load
	// The first scan with a CPU counter comes some checks after the start.
	time.Sleep(4 * te.mi.diskInterval)

	start, before := time.Now(), calls()
	time.Sleep(20 * te.mi.diskInterval)
	n, checks := calls()-before, time.Since(start)/te.mi.diskInterval
	if most := int32(checks/diskMaxSkip) + 1; n > most {
		t.Errorf("%d scans of an idle sandbox in %d intervals, want at most %d", n, checks, most)
	}

	// Work in the sandbox: each check finds more CPU time.
	before = calls()
	eventually(t, "scans of a busy sandbox", func() bool {
		cpu.Add(int64(time.Second))
		return calls()-before >= 5
	})
}
