//go:build (dragonfly && cgo) || (freebsd && cgo) || linux || netbsd || openbsd

package secrets

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"github.com/itbm-labs/sandpit/internal/waittest"
)

// TestProbeNoBus checks that the real probe returns at once when there is
// no session bus.
func TestProbeNoBus(t *testing.T) {
	if _, err := os.Stat(fmt.Sprintf("/run/user/%d/bus", os.Getuid())); err == nil {
		t.Skip("this host has a session bus")
	}
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	start := time.Now()
	if err := probeKeychain(); err == nil {
		t.Fatal("probe found a keychain with no bus")
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("probe took %s", d)
	}
}

// startTestBus starts a private D-Bus session bus and returns its address.
func startTestBus(t *testing.T) string {
	t.Helper()
	bin, err := exec.LookPath("dbus-daemon")
	if err != nil {
		t.Skip("dbus-daemon is not installed")
	}
	dir, err := os.MkdirTemp("", "sbus")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "bus")
	conf := `<!DOCTYPE busconfig PUBLIC "-//freedesktop//DTD D-Bus Bus Configuration 1.0//EN"
 "http://www.freedesktop.org/standards/dbus/1.0/busconfig.dtd">
<busconfig>
  <type>session</type>
  <listen>unix:path=` + sock + `</listen>
  <auth>EXTERNAL</auth>
  <policy context="default">
    <allow send_destination="*" eavesdrop="true"/>
    <allow eavesdrop="true"/>
    <allow own="*"/>
  </policy>
</busconfig>
`
	confPath := filepath.Join(dir, "session.conf")
	if err := os.WriteFile(confPath, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "--config-file="+confPath, "--nofork")
	if err := cmd.Start(); err != nil {
		t.Skipf("start dbus-daemon: %v", err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-exited })
	// dbus-daemon makes the socket file before it listens.
	waittest.Until(t, "dbus-daemon listens", func() bool {
		select {
		case <-exited:
			t.Skip("dbus-daemon does not run on this host")
		default:
		}
		c, err := net.Dial("unix", sock)
		if err != nil {
			return false
		}
		_ = c.Close()
		return true
	})
	return "unix:path=" + sock
}

func TestProbeBusWithoutSecretService(t *testing.T) {
	addr := startTestBus(t)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", addr)
	start := time.Now()
	err := probeKeychain()
	if err == nil || !strings.Contains(err.Error(), "no Secret Service") {
		t.Fatalf("probe: err = %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("probe took %s", d)
	}
}

// TestProbeBrokenSecretService checks that a Secret Service that owns its
// name but does not answer calls is not used, and that the probe ends in
// time.
func TestProbeBrokenSecretService(t *testing.T) {
	addr := startTestBus(t)
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", addr)
	conn, err := dbus.Connect(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	reply, err := conn.RequestName(secretServiceName, dbus.NameFlagDoNotQueue)
	if err != nil || reply != dbus.RequestNameReplyPrimaryOwner {
		t.Fatalf("request name: %v, %v", reply, err)
	}
	old := keychainProbeTimeout
	keychainProbeTimeout = 500 * time.Millisecond
	t.Cleanup(func() { keychainProbeTimeout = old })
	start := time.Now()
	err = probeKeychain()
	if err == nil {
		t.Fatal("probe accepted a broken Secret Service")
	}
	if strings.Contains(err.Error(), "no Secret Service") {
		t.Fatalf("probe did not see the Secret Service name: %v", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("probe took %s", d)
	}
}
