package services

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// testClock is a clock that the test moves.
type testClock struct{ t time.Time }

func (c *testClock) now() time.Time { return c.t }

// Usage keeps the samples of List, Get and Usage, with the CPU use between
// two samples.
func TestUsage(t *testing.T) {
	clock := &testClock{t: time.UnixMilli(1_800_000_000_000)}
	e := newEnv(t, func(d *Deps) { d.Now = clock.now })
	ctx := context.Background()
	e.srv.AddSandbox(api.Sandbox{Id: "u1", Name: "busy", Agent: "claude-code", Resources: api.Resources{Cpus: ptr(2)}})
	set := func(cpu, mem, disk *int64, state api.SandboxState) {
		e.srv.Lock()
		defer e.srv.Unlock()
		sb := e.srv.Sandboxes["u1"]
		sb.CpuUsageNs, sb.MemoryUsageBytes, sb.DiskUsageBytes, sb.State = cpu, mem, disk, state
	}
	sec := func(n float64) *int64 { return ptr(int64(n * 1e9)) }

	set(sec(10), ptr(int64(100)), ptr(int64(1000)), api.SandboxStateRunning)
	p, err := e.set.Sandbox.Usage(ctx, "u1")
	if err != nil {
		t.Fatal(err)
	}
	if len(p) != 1 || p[0].CPUPercent != nil || *p[0].MemoryBytes != 100 || *p[0].DiskBytes != 1000 || p[0].Time != clock.t.UnixMilli() {
		t.Fatalf("the first sample = %+v", p)
	}

	// A call right after the first one, for example of another screen,
	// adds no sample.
	clock.t = clock.t.Add(500 * time.Millisecond)
	set(sec(10.4), ptr(int64(120)), ptr(int64(1000)), api.SandboxStateRunning)
	if _, err := e.set.Sandbox.List(ctx); err != nil {
		t.Fatal(err)
	}

	// 5 seconds after the first sample, the sandbox used 5 seconds of its
	// 2 CPUs.
	clock.t = clock.t.Add(4500 * time.Millisecond)
	set(sec(15), ptr(int64(200)), ptr(int64(2000)), api.SandboxStateRunning)
	if _, err := e.set.Sandbox.Get(ctx, "busy"); err != nil {
		t.Fatal(err)
	}
	p, err = e.set.Sandbox.Usage(ctx, "busy")
	if err != nil {
		t.Fatal(err)
	}
	if len(p) != 2 || p[1].CPUPercent == nil || *p[1].CPUPercent != 50 || *p[1].MemoryBytes != 200 || *p[1].DiskBytes != 2000 {
		t.Fatalf("the samples = %+v", p)
	}

	// The CPU time goes back after a restart: the next sample has no CPU
	// use. A backend with no numbers gives a sample with no numbers.
	clock.t = clock.t.Add(5 * time.Second)
	set(sec(1), nil, nil, api.SandboxStateRunning)
	p, _ = e.set.Sandbox.Usage(ctx, "u1")
	if len(p) != 3 || p[2].CPUPercent != nil || p[2].MemoryBytes != nil || p[2].DiskBytes != nil {
		t.Fatalf("the samples after a restart = %+v", p)
	}

	// The history has a limit.
	for range maxUsagePoints + 10 {
		clock.t = clock.t.Add(5 * time.Second)
		if p, err = e.set.Sandbox.Usage(ctx, "u1"); err != nil {
			t.Fatal(err)
		}
	}
	if len(p) != maxUsagePoints || p[len(p)-1].Time != clock.t.UnixMilli() {
		t.Fatalf("the history has %d samples, want %d", len(p), maxUsagePoints)
	}

	// A sandbox that does not run has no history, and a removed sandbox
	// leaves the log.
	set(nil, nil, nil, api.SandboxStateStopped)
	if p, err = e.set.Sandbox.Usage(ctx, "u1"); err != nil || p == nil || len(p) != 0 {
		t.Fatalf("the samples of a stopped sandbox = %+v, %v", p, err)
	}
	set(sec(1), nil, nil, api.SandboxStateRunning)
	if p, _ = e.set.Sandbox.Usage(ctx, "u1"); len(p) != 1 {
		t.Fatalf("the samples after a start = %+v", p)
	}
	e.srv.Lock()
	delete(e.srv.Sandboxes, "u1")
	e.srv.Unlock()
	if _, err := e.set.Sandbox.List(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(e.set.Sandbox.usage.m); n != 0 {
		t.Errorf("the log has %d sandboxes after a remove, want 0", n)
	}
	if _, err := e.set.Sandbox.Usage(ctx, "u1"); errCode(err) != CodeNotFound {
		t.Errorf("Usage of a removed sandbox = %v, want not_found", err)
	}
}

// The app takes samples while no screen asks for them, and none beside a
// screen that does.
func TestSampleUsage(t *testing.T) {
	e := newEnv(t)
	e.srv.AddSandbox(api.Sandbox{Id: "u1", Name: "busy", Agent: "shell", State: api.SandboxStateRunning, CpuUsageNs: ptr(int64(1)), MemoryUsageBytes: ptr(int64(7))})
	lists := func() int { return len(e.srv.RequestsTo("GET", "/v1/sandboxes")) }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		sampleUsage(ctx, e.set.Sandbox, 20*time.Millisecond)
	}()
	waitFor(t, "a sample", func() bool { return len(e.set.Sandbox.usage.points("u1")) == 1 })
	waitFor(t, "more lists", func() bool { return lists() >= 3 })
	if p := e.set.Sandbox.usage.points("u1"); *p[0].MemoryBytes != 7 {
		t.Errorf("the sample %+v", p[0])
	}
	cancel()
	<-done

	if _, err := e.set.Sandbox.List(context.Background()); err != nil {
		t.Fatal(err)
	}
	before := lists()
	ctx, cancel = context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	sampleUsage(ctx, e.set.Sandbox, time.Hour)
	if n := lists(); n != before {
		t.Errorf("%d lists beside the list of a screen", n-before)
	}
}

// The clock of the host can go back. The history then starts again.
func TestUsageClockGoesBack(t *testing.T) {
	clock := &testClock{t: time.UnixMilli(1_800_000_000_000)}
	u := newUsageLog(clock.now, 4)
	sb := &api.Sandbox{Id: "a", State: api.SandboxStateRunning, CpuUsageNs: ptr(int64(1))}
	u.add(sb)
	clock.t = clock.t.Add(-time.Hour)
	u.add(sb)
	if p := u.points("a"); len(p) != 1 || p[0].Time != clock.t.UnixMilli() || p[0].CPUPercent != nil {
		t.Fatalf("points = %+v", p)
	}
}

// OpenPort opens only a port that the daemon reports for the sandbox.
func TestOpenPort(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.srv.AddSandbox(api.Sandbox{Id: "p1", Name: "web", Agent: "claude-code"})
	e.srv.AddSandbox(api.Sandbox{Id: "p2", Name: "other", Agent: "claude-code"})
	for _, p := range []api.Port{
		{HostPort: 18080, GuestPort: 8080},
		{HostPort: 18081, GuestPort: 8081, HostIp: ptr("0.0.0.0")},
		{HostPort: 18082, GuestPort: 8082, HostIp: ptr("::1")},
	} {
		if _, err := e.set.Sandbox.PublishPort(ctx, "p1", p); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		id, ip string
		port   int
		want   string
	}{
		{"p1", "", 18080, "http://127.0.0.1:18080/"},
		{"p1", "127.0.0.1", 18080, "http://127.0.0.1:18080/"},
		{"p1", "0.0.0.0", 18081, "http://127.0.0.1:18081/"},
		{"p1", "::1", 18082, "http://[::1]:18082/"},
	} {
		if err := e.set.Sandbox.OpenPort(ctx, c.id, c.ip, c.port); err != nil {
			t.Fatalf("OpenPort(%q, %d) = %v", c.ip, c.port, err)
		}
		if u := e.openedURLs(); u[len(u)-1] != c.want {
			t.Errorf("OpenPort(%q, %d) opened %q, want %q", c.ip, c.port, u[len(u)-1], c.want)
		}
	}
	n := len(e.openedURLs())
	for _, c := range []struct {
		id, ip string
		port   int
		code   string
	}{
		{"", "", 18080, CodeInvalid},
		{"p1", "", 0, CodeInvalid},
		{"p1", "", 70000, CodeInvalid},
		{"p1", "", 22, CodeNotFound},
		{"p1", "192.0.2.1", 18080, CodeNotFound},
		{"p1", "evil.example", 18080, CodeNotFound},
		{"p2", "", 18080, CodeNotFound},
		{"nope", "", 18080, CodeNotFound},
	} {
		if err := e.set.Sandbox.OpenPort(ctx, c.id, c.ip, c.port); errCode(err) != c.code {
			t.Errorf("OpenPort(%q, %q, %d) = %v, want %s", c.id, c.ip, c.port, err, c.code)
		}
	}
	// The port of a stopped sandbox is not open.
	op, err := e.set.Sandbox.Stop(ctx, "p1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.set.Sandbox.Wait(ctx, op.Id); err != nil {
		t.Fatal(err)
	}
	ports, err := e.set.Sandbox.Ports(ctx, "p1")
	if err != nil || len(ports) == 0 {
		t.Fatal(ports, err)
	}
	if ports[0].State != nil && *ports[0].State != api.PortStateListening {
		if err := e.set.Sandbox.OpenPort(ctx, "p1", "", 18080); errCode(err) != CodeConflict || !strings.Contains(AsError(err).Hint, "Start") {
			t.Errorf("OpenPort of a stopped sandbox = %v, want conflict", err)
		}
	}
	if u := e.openedURLs(); len(u) != n {
		t.Errorf("refused calls opened %q", u[n:])
	}
}
