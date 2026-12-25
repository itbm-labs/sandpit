package services

import (
	"context"
	"math"
	"net/netip"
	"slices"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The size of the usage history of a sandbox.
const (
	// maxUsagePoints is the most samples that the app keeps for a sandbox:
	// 30 minutes with a sample each 5 seconds.
	maxUsagePoints = 360
	// minUsageStep is the shortest time between two samples. The CPU use
	// of a shorter time is not exact, and more than one screen can ask at
	// the same time.
	minUsageStep = 2 * time.Second
	// sampleStep is the time between two samples of SampleUsage. The
	// charts join samples that are at most 60 seconds apart.
	sampleStep = 15 * time.Second
	// sampleCall is the longest time of a list of SampleUsage.
	sampleCall = 10 * time.Second
)

// UsagePoint is one sample of the resources of a running sandbox. A value
// that the daemon could not measure is not set.
type UsagePoint struct {
	// Time is the time of the sample in milliseconds since 1970.
	Time int64 `json:"time"`
	// CPUPercent is the CPU use since the sample before, in percent of the
	// CPU limit (of all host CPUs when the sandbox has no limit).
	CPUPercent *float64 `json:"cpu_percent,omitempty"`
	// MemoryBytes is the memory use.
	MemoryBytes *int64 `json:"memory_bytes,omitempty"`
	// DiskBytes is the disk use of the sandbox on the host.
	DiskBytes *int64 `json:"disk_bytes,omitempty"`
}

// usageLog keeps the last samples of each sandbox, so that the charts of
// the Overview tab show also the time before the user opened the tab. It
// gets a sample from each List and Get of the app, and from SampleUsage
// while no screen asks: the daemon keeps no history. It is safe for
// concurrent use.
type usageLog struct {
	mu     sync.Mutex
	now    func() time.Time
	numCPU int
	m      map[string]*usageSeries
	// listed is the time of the last full list.
	listed time.Time
}

type usageSeries struct {
	points []UsagePoint
	// last is the CPU time of the last sample.
	last *cpuSample
}

func newUsageLog(now func() time.Time, numCPU int) *usageLog {
	return &usageLog{now: now, numCPU: hostCPUs(numCPU), m: map[string]*usageSeries{}}
}

// list adds a sample of each sandbox of a full list, and forgets the
// sandboxes that are not in the list any more.
func (u *usageLog) list(all []api.Sandbox) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.listed = u.now()
	seen := make(map[string]bool, len(all))
	for i := range all {
		seen[all[i].Id] = true
		u.sample(&all[i])
	}
	for id := range u.m {
		if !seen[id] {
			delete(u.m, id)
		}
	}
}

// fresh tells if a list came in the last d.
func (u *usageLog) fresh(d time.Duration) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	age := u.now().Sub(u.listed)
	return age >= 0 && age < d
}

// SampleUsage takes samples of all sandboxes until ctx ends, so that the
// charts of the Overview tab have no gaps for the time that the user spent
// on other screens, or while the window is hidden. It asks the daemon only
// when no screen listed the sandboxes in the last sampleStep. The app calls
// it when it starts. It is not a method, so the page cannot call it.
func SampleUsage(ctx context.Context, s *SandboxService) {
	sampleUsage(ctx, s, sampleStep)
}

func sampleUsage(ctx context.Context, s *SandboxService, step time.Duration) {
	t := time.NewTicker(step)
	defer t.Stop()
	for {
		if !s.usage.fresh(step / 2) {
			call, cancel := context.WithTimeout(ctx, sampleCall)
			// While the daemon does not run, there is nothing to sample.
			if all, err := s.d.Client.ListSandboxes(call, &api.ListSandboxesParams{Usage: ptr(true)}); err == nil {
				s.usage.list(all)
			}
			cancel()
		}
		select {
		case <-t.C:
		case <-ctx.Done():
			return
		}
	}
}

// add adds a sample of one sandbox.
func (u *usageLog) add(sb *api.Sandbox) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.sample(sb)
}

// sample adds a sample. A sandbox that does not run has no history: the
// charts start again with the sandbox. The caller holds u.mu.
func (u *usageLog) sample(sb *api.Sandbox) {
	if sb.State != api.SandboxStateRunning {
		delete(u.m, sb.Id)
		return
	}
	s := u.m[sb.Id]
	if s == nil {
		s = &usageSeries{}
		u.m[sb.Id] = s
	}
	now := u.now()
	if n := len(s.points); n > 0 {
		last := &s.points[n-1]
		step := now.UnixMilli() - last.Time
		if step >= 0 && step < minUsageStep.Milliseconds() {
			// A list has no disk use. Take it from an answer that has it.
			if last.DiskBytes == nil {
				last.DiskBytes = sb.DiskUsageBytes
			}
			return
		}
		if step < 0 {
			// The clock went back.
			s.points, s.last = nil, nil
		}
	}
	p := UsagePoint{Time: now.UnixMilli(), MemoryBytes: sb.MemoryUsageBytes, DiskBytes: sb.DiskUsageBytes}
	if sb.CpuUsageNs != nil {
		cur := cpuSample{ns: *sb.CpuUsageNs, at: now}
		if s.last != nil {
			p.CPUPercent = cpuPercent(*s.last, cur, sandboxCPUs(sb, u.numCPU))
		}
		s.last = &cur
	} else {
		s.last = nil
	}
	if len(s.points) >= maxUsagePoints {
		s.points = slices.Delete(s.points, 0, len(s.points)-maxUsagePoints+1)
	}
	s.points = append(s.points, p)
}

// points returns the samples of a sandbox, oldest first.
func (u *usageLog) points(id string) []UsagePoint {
	u.mu.Lock()
	defer u.mu.Unlock()
	s := u.m[id]
	if s == nil {
		return []UsagePoint{}
	}
	return slices.Clone(s.points)
}

// Usage takes a sample of the resources of a sandbox, and returns the
// samples of the last minutes, oldest first. A sandbox that does not run
// has no samples. The history starts again when the app starts.
func (s *SandboxService) Usage(ctx context.Context, id string) ([]UsagePoint, error) {
	sb, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.usage.points(sb.Id), nil
}

// cpuPercent returns the CPU use between two samples in percent of cpus
// CPUs, or nil when the samples do not give it.
func cpuPercent(prev, cur cpuSample, cpus int) *float64 {
	d := cur.at.Sub(prev.at).Nanoseconds()
	if cur.ns < prev.ns || d <= 0 || cpus <= 0 {
		return nil
	}
	pct := float64(cur.ns-prev.ns) / float64(d) * 100 / float64(cpus)
	if math.IsNaN(pct) {
		return nil
	}
	pct = min(max(pct, 0), 100)
	return &pct
}

// sandboxCPUs returns the CPU limit of a sandbox, or the CPUs of the host.
func sandboxCPUs(sb *api.Sandbox, numCPU int) int {
	if sb.Resources.Cpus != nil && *sb.Resources.Cpus > 0 {
		return *sb.Resources.Cpus
	}
	return numCPU
}

// OpenPort opens a published port of a sandbox in the browser of the host.
// The front end gives the sandbox and the host port, never a URL. The app
// makes the URL from the port that the daemon reports: http://IP:PORT/.
// hostIP selects the address when the port is published on more than one
// address; it can be empty.
func (s *SandboxService) OpenPort(ctx context.Context, id, hostIP string, hostPort int) error {
	if err := checkID("sandbox", id); err != nil {
		return err
	}
	if hostPort < 1 || hostPort > 65535 {
		return invalidf("the host port must be from 1 to 65535")
	}
	ports, err := s.d.Client.ListPorts(ctx, id)
	if err != nil {
		return err
	}
	for _, p := range ports {
		ip := "127.0.0.1"
		if p.HostIp != nil && *p.HostIp != "" {
			ip = *p.HostIp
		}
		if p.HostPort != hostPort || (hostIP != "" && hostIP != ip) {
			continue
		}
		if p.State != nil && *p.State != api.PortStateListening {
			return &Error{Code: CodeConflict, Message: "the host port is not open",
				Hint: "Start the sandbox, and look at the state of the port. Then try again."}
		}
		addr, err := netip.ParseAddr(ip)
		if err != nil {
			return errorf(CodeInternal, "the daemon reported a host address that is not valid")
		}
		if err := s.d.Opener.Port(ctx, netip.AddrPortFrom(addr, uint16(hostPort))); err != nil {
			return &Error{Code: CodeInternal, Message: "cannot open the port in the browser",
				Hint: "Open the host address of the port in your browser."}
		}
		return nil
	}
	return &Error{Code: CodeNotFound, Message: "the sandbox does not publish this port", Hint: "Look at the list of the ports, then try again."}
}
