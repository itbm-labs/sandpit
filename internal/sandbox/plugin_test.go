package sandbox

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// TestWarnPluginGuest checks the warning of a sandbox on a driver plug-in
// whose guest agent does not have guestproto.FeatureAgentFiles2: the log
// gets one line with no MCP token, and a new guest agent or a built-in
// backend gets no line.
func TestWarnPluginGuest(t *testing.T) {
	const warn = "the guest agent of the driver plug-in is too old"
	var buf syncBuffer
	te := newTestEnv(t, func(te *testEnv, o *Options) {
		o.Logger = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		o.Drivers = map[string]backend.Driver{"gvisor": te.drv, "gvplug": te.drv}
	})
	start := func(name, backendName string, features ...string) *Sandbox {
		t.Helper()
		sb := te.create(CreateRequest{Agent: "claude", Workspace: workspaceDir(t, name), Backend: backendName})
		te.drv.guest(sb.ID).setForward(features, nil)
		te.mustOp(te.m.Start(bg, sb.Name))
		return te.get(sb.Name)
	}
	// warned tells if the log has the warning for a sandbox.
	warned := func(name string) bool {
		for _, l := range strings.Split(buf.String(), "\n") {
			if strings.Contains(l, warn) && strings.Contains(l, "sandbox="+name+" ") {
				return true
			}
		}
		return false
	}

	old := start("old", "gvplug", guestproto.FeaturePortForward)
	deadline := time.Now().Add(5 * time.Second)
	for !warned(old.Name) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !warned(old.Name) {
		t.Fatalf("no warning for an old guest agent:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "backend=gvplug files=1") {
		t.Errorf("log:\n%s", buf.String())
	}
	if strings.Contains(buf.String(), old.MCPToken) {
		t.Error("the log has the MCP token")
	}

	// A new guest agent on the plug-in and an old guest agent on a
	// built-in backend get no warning. The check runs in the background,
	// so the test waits a short time before it reads the log.
	newer := start("newer", "gvplug", guestproto.FeaturePortForward, guestproto.FeatureAgentFiles, guestproto.FeatureAgentFiles2)
	builtin := start("builtin", "gvisor", guestproto.FeaturePortForward)
	time.Sleep(200 * time.Millisecond)
	for _, sb := range []*Sandbox{newer, builtin} {
		if warned(sb.Name) {
			t.Errorf("%s: a warning:\n%s", sb.Name, buf.String())
		}
	}
	if n := strings.Count(buf.String(), warn); n != 1 {
		t.Errorf("%d warnings, want 1:\n%s", n, buf.String())
	}
}

// downDriver is a driver plug-in that does not run: Status fails.
type downDriver struct{ backend.Driver }

func (downDriver) Status(context.Context, string) (backend.Status, error) {
	return backend.Status{}, errors.New("the driver plug-in gvplug stopped")
}

// TestRecoverPluginDown checks a daemon that starts while the driver
// plug-in of a running sandbox does not run. The daemon cannot tell if the
// sandbox stopped, so the sandbox gets the state error and its Git
// baseline stays. When the plug-in runs again, the next daemon finds the
// sandbox that still runs.
func TestRecoverPluginDown(t *testing.T) {
	te := newTestEnv(t, func(te *testEnv, o *Options) {
		o.Drivers = map[string]backend.Driver{"gvisor": te.drv, "gvplug": te.drv}
	})
	ws, _ := makeFakeRepo(t, "plugdown")
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Backend: "gvplug", Start: true})
	eventually(t, "session", func() bool { return te.drv.sessions(sb.ID) == 1 })
	te.m.Close()

	o := te.options()
	o.Drivers = map[string]backend.Driver{"gvisor": te.drv, "gvplug": downDriver{te.drv}}
	te.open(o)
	got := te.get(sb.ID)
	if got.State != StateError || !strings.Contains(got.Error, "gvplug is not available") || !strings.Contains(got.Error, "stopped") {
		t.Fatalf("state %s error %q", got.State, got.Error)
	}
	if _, err := os.Stat(te.mi.baselinePath(sb.ID)); err != nil {
		t.Fatalf("the Git baseline is gone while the sandbox can still run: %v", err)
	}
	te.m.Close()

	o.Drivers = map[string]backend.Driver{"gvisor": te.drv, "gvplug": te.drv}
	te.open(o)
	if got := te.get(sb.ID); got.State != StateRunning {
		t.Fatalf("state %s error %q", got.State, got.Error)
	}
	eventually(t, "a new helper session", func() bool { return te.drv.sessions(sb.ID) == 2 })
	te.mustOp(te.m.Stop(bg, sb.ID, time.Second))
}

// treeDriver records the calls of RemoveTree.
type treeDriver struct {
	backend.Driver
	name  string
	calls *[]string
}

func (d treeDriver) RemoveTree(_ context.Context, dir string) error {
	*d.calls = append(*d.calls, d.name)
	return os.RemoveAll(dir)
}

// TestRemoveStorageTreeBuiltin checks that a built-in backend removes a
// storage folder, also when the name of a driver plug-in sorts first.
func TestRemoveStorageTreeBuiltin(t *testing.T) {
	for _, tc := range []struct {
		drivers []string
		want    string
	}{
		{[]string{"aplug", "gvisor", "zplug"}, "gvisor"},
		{[]string{"docker", "libkrun"}, "libkrun"},
		{[]string{"zplug", "aplug"}, "aplug"},
	} {
		var calls []string
		m := &manager{drivers: map[string]backend.Driver{}}
		for _, n := range tc.drivers {
			m.drivers[n] = treeDriver{name: n, calls: &calls}
		}
		dir := filepath.Join(t.TempDir(), "vol")
		if err := os.MkdirAll(filepath.Join(dir, "a"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := m.removeStorageTree(bg, dir); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(calls, []string{tc.want}) {
			t.Errorf("%q: calls %q, want %q", tc.drivers, calls, tc.want)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("%q: the folder stays: %v", tc.drivers, err)
		}
	}
}
