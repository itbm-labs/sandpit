package cli

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func addStatsSandboxes(h *harness) *api.Sandbox {
	res := api.Resources{Cpus: ptr(4), MemoryBytes: ptr(int64(8 << 30)), DiskBytes: ptr(int64(64 << 30))}
	sb := h.srv.AddSandbox(api.Sandbox{Name: "box", Agent: "claude", Resources: res, MemoryUsageBytes: ptr(int64(512 << 20)),
		DiskUsageBytes: ptr(int64(3 << 30)), NetworkReceivedBytes: ptr(int64(5 << 20)), NetworkSentBytes: ptr(int64(2048)), CpuUsageNs: ptr(int64(1e9))})
	h.srv.AddSandbox(api.Sandbox{Name: "old", Agent: "claude"})
	h.srv.AddSandbox(api.Sandbox{Name: "off", Agent: "claude", State: api.SandboxStateStopped, Resources: res, DiskUsageBytes: ptr(int64(1 << 30)), MemoryUsageBytes: ptr(int64(1))})
	return sb
}

func TestStats(t *testing.T) {
	h := newHarness(t)
	addStatsSandboxes(h)

	h.mustRun(0, "stats", "--no-stream")
	lines := strings.Split(strings.TrimSpace(h.out()), "\n")
	if len(lines) != 3 || strings.Join(strings.Fields(lines[0]), " ") != "NAME STATE CPU MEMORY DISK NET IN NET OUT" {
		t.Fatalf("stats = %q", h.out())
	}
	if want := "box running 0.0% of 4 CPUs 512.0 MiB / 8.0 GiB 3.0 GiB / 64.0 GiB 5.0 MiB 2.0 KiB"; strings.Join(strings.Fields(lines[1]), " ") != want {
		t.Errorf("box = %q, want %q", lines[1], want)
	}
	// An older daemon does not measure the network.
	if want := "old running - - - - -"; strings.Join(strings.Fields(lines[2]), " ") != want {
		t.Errorf("old = %q, want %q", lines[2], want)
	}
	if q := h.srv.RequestsTo("GET", "/v1/sandboxes"); len(q) != 2 || !strings.Contains(q[0].Query, "usage=true") {
		t.Errorf("requests %+v", q)
	}

	// The names select the sandboxes, also those that do not run.
	h.mustRun(0, "stats", "off", "box", "off", "--no-stream", "--json")
	var list []sandboxStats
	if err := json.Unmarshal([]byte(h.out()), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Name != "off" || list[0].MemoryUsageBytes != nil || val(list[0].DiskUsageBytes) != 1<<30 ||
		list[1].Name != "box" || list[1].CPUPercent == nil || val(list[1].NetworkSentBytes) != 2048 {
		t.Errorf("stats --json = %s", h.out())
	}
	h.mustRun(exitSandpit, "stats", "none", "--no-stream")
	if !strings.Contains(h.errs(), `no sandbox "none"`) {
		t.Errorf("unknown name: %q", h.errs())
	}
}

func TestStatsNone(t *testing.T) {
	h := newHarness(t)
	h.mustRun(0, "stats", "--no-stream")
	if !strings.Contains(h.errs(), "No running sandboxes.") {
		t.Errorf("no sandboxes: %q", h.errs())
	}
	h.mustRun(0, "stats", "--no-stream", "--json")
	if strings.TrimSpace(h.out()) != "[]" {
		t.Errorf("no sandboxes: %q", h.out())
	}
}

// TestStatsStream checks the tables in a terminal, and the use of CPU.
func TestStatsStream(t *testing.T) {
	h := newHarness(t)
	sb := addStatsSandboxes(h)
	h.term.isTerm = true
	done := make(chan int, 1)
	go func() { done <- h.run("stats") }()
	waitUntil(t, "the first table", func() bool { return strings.Contains(h.out(), "0.0% of 4 CPUs") })
	h.srv.Lock()
	sb.CpuUsageNs = ptr(int64(1e9 + 100e9))
	h.srv.Unlock()
	waitUntil(t, "the second table", func() bool { return strings.Contains(h.out(), "100.0% of 4 CPUs") })
	waitUntil(t, "SIGINT", func() bool { return h.signal(os.Interrupt) })
	if code := <-done; code != 0 {
		t.Errorf("Ctrl+C: exit %d, %q", code, h.errs())
	}
	if out := h.out(); !strings.HasPrefix(out, clearScreen+"NAME") || strings.Count(out, clearScreen) != 1 || strings.Count(out, "\x1b[HNAME") < 1 {
		t.Errorf("tables %q", out)
	}
}

func TestCPUPercent(t *testing.T) {
	at := time.Now()
	from := cpuTime{ns: 1e9, at: at}
	for _, tt := range []struct {
		ns   int64
		wait time.Duration
		cpus int
		want float64
	}{
		{2e9, time.Second, 4, 25},
		{2e9, 2 * time.Second, 0, 50},
		{99e9, time.Second, 2, 100},
		{1e9, time.Second, 2, 0},
		{5e8, time.Second, 2, -1}, // the sandbox started again
		{2e9, 0, 2, -1},
	} {
		got := cpuPercent(from, cpuTime{ns: tt.ns, at: at.Add(tt.wait)}, tt.cpus)
		if (got == nil) != (tt.want < 0) || got != nil && *got != tt.want {
			t.Errorf("%+v: %v", tt, val(got))
		}
	}
}

// TestStatsFrame checks that a table fits in the terminal.
func TestStatsFrame(t *testing.T) {
	h := newHarness(t)
	cols, rows := 80, 24
	h.term.cols, h.term.rows = cols, rows
	a, _ := h.testApp()
	table := strings.Repeat(strings.Repeat("x", cols+20)+"\n", rows+10)
	got := a.statsFrame(table, false)
	lines := strings.Split(strings.TrimSuffix(strings.TrimPrefix(got, "\x1b[H"), "\x1b[J"), "\x1b[K\n")
	if len(lines) != rows || lines[rows-1] != "" || len(lines[0]) != cols || !strings.HasPrefix(lines[rows-2], "... and 12 more.") {
		t.Errorf("%d lines, last %q", len(lines), lines[len(lines)-2:])
	}
}
