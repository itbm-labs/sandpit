//go:build e2e

package e2e

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/client"
)

// TestDaemonShutdownAPI checks that sandpit daemon stop stops a daemon
// that no service manager runs through POST /v1/system/shutdown, and that
// a second stop and a second shutdown call fail cleanly.
func TestDaemonShutdownAPI(t *testing.T) {
	d := NewDaemon(t, WithoutTemplate())
	ctx := Context(t)

	info, err := d.Client().SystemInfo(ctx)
	if err != nil {
		t.Fatalf("system info: %v", err)
	}
	if want := "unix://" + d.Paths.Socket(); info.ApiAddress == nil || *info.ApiAddress != want {
		t.Errorf("api_address = %v, want %q", info.ApiAddress, want)
	}
	if info.Uid == nil || *info.Uid != os.Getuid() {
		t.Errorf("uid = %v, want %d", info.Uid, os.Getuid())
	}

	r := d.Run(t, "daemon", "stop")
	if r.Code != 0 || !strings.Contains(r.Stderr, "The daemon is stopped.") {
		t.Fatalf("daemon stop: %s", r)
	}
	// Stop waits until the process of the daemon ends, and the daemon
	// removes its PID file before it ends. So a new daemon can start at
	// once.
	if _, err := os.Stat(d.Paths.PIDFile()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the PID file %s is still there when daemon stop ends (%v)", d.Paths.PIDFile(), err)
	}
	Poll(t, daemonStopTimeout, "the daemon process exits", func() error {
		if d.Running() {
			return errors.New("sandpitd still runs")
		}
		return nil
	})
	if err := d.exitError(); err != nil {
		t.Errorf("sandpitd exited with an error after the shutdown call: %v", err)
	}
	log := d.Log()
	for _, want := range []string{`"stop requested over the API (POST /v1/system/shutdown)"`, `"cause":"api"`, `"daemon shutdown requested over the API (POST /v1/system/shutdown)"`} {
		if !strings.Contains(log, want) {
			t.Errorf("the daemon log does not have %s:\n%s", want, log)
		}
	}
	if _, err := os.Lstat(d.Paths.Socket()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the socket %s is still there after the stop (%v)", d.Paths.Socket(), err)
	}

	r = d.RunWith(t, RunOptions{Timeout: time.Minute}, "daemon", "stop")
	if r.Code != 0 || !strings.Contains(r.Stderr, "The daemon does not run.") {
		t.Errorf("second daemon stop: %s", r)
	}
	err = d.Client().ShutdownDaemon(ctx)
	if !errors.Is(err, client.ErrUnreachable) {
		t.Errorf("shutdown call to a stopped daemon: err = %v, want ErrUnreachable", err)
	}
}
