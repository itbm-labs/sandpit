//go:build e2e

package e2e

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// statsTimeout limits the wait for a memory value.
const statsTimeout = 30 * time.Second

// TestStats checks memory_usage_bytes of a sandbox: the daemon reports the
// memory of a running sandbox on the host, the value grows when the guest
// uses memory, and a stopped sandbox has no value. With root and the CPU
// and memory limits, the gVisor helper measures the cgroup of the sandbox.
func TestStats(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, "")
	memory := func() (int64, error) {
		got := d.Inspect(t, sb.Name)
		if got.MemoryUsageBytes == nil {
			return 0, errors.New("the sandbox has no memory_usage_bytes")
		}
		return *got.MemoryUsageBytes, nil
	}
	var before int64
	Poll(t, statsTimeout, "the daemon reports the memory of the running sandbox", func() error {
		var err error
		before, err = memory()
		return err
	})
	if before < 1<<20 || before > 64<<30 {
		t.Fatalf("memory_usage_bytes %d of an idle sandbox", before)
	}
	source := helperMemorySource(d, sb.Id)
	t.Logf("memory_usage_bytes %d; %s", before, source)
	if Backend() == backendGVisor {
		limited := strList(d.Inspect(t, sb.Name).Limited)
		switch {
		case !strings.Contains(source, "memory measurement"):
			t.Errorf("the helper log does not tell how the helper measures the memory: %s", source)
		case IsRoot() && !slices.Contains(limited, "resource-limits") && !strings.Contains(source, "source=cgroup"):
			t.Errorf("a sandbox with limits does not use the memory counter of its cgroup: %s", source)
		}
	}

	// 128 MiB in /dev/shm, a tmpfs in the memory of the guest.
	d.Sh(t, sb.Name, "dd if=/dev/zero of=/dev/shm/sandpit-stats bs=1M count=128 2>/dev/null")
	Poll(t, statsTimeout, "the memory grows by 64 MiB or more", func() error {
		after, err := memory()
		if err != nil {
			return err
		}
		if after < before+64<<20 {
			return fmt.Errorf("memory_usage_bytes %d, %d before the guest used 128 MiB", after, before)
		}
		return nil
	})
	d.Sh(t, sb.Name, "rm /dev/shm/sandpit-stats")

	// The list does not ask the helpers.
	if sb := findSandbox(listJSON(t, d), sb.Name); sb == nil || sb.MemoryUsageBytes != nil {
		t.Errorf("ls --format json: %+v", sb)
	}

	d.MustRun(t, "stop", "-t", "1", sb.Name)
	if got := d.WaitState(t, sb.Name, api.SandboxStateStopped, stateTimeout); got.MemoryUsageBytes != nil {
		t.Errorf("memory_usage_bytes %d of a stopped sandbox", *got.MemoryUsageBytes)
	}
}

// helperMemorySource returns the line of the helper log that tells how the
// helper measures the memory, or why there is no such line.
func helperMemorySource(d *Daemon, id string) string {
	data, err := os.ReadFile(filepath.Join(d.Paths.SandboxRuntimeDir(id), "vmm.log"))
	if err != nil {
		return "no helper log: " + err.Error()
	}
	for line := range strings.Lines(string(data)) {
		if strings.Contains(line, "memory measurement") || strings.Contains(line, "cannot measure the memory") {
			return strings.TrimSpace(line)
		}
	}
	return "the helper log has no line about the memory measurement"
}
