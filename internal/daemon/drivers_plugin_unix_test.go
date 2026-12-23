//go:build unix

package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/events"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// TestCheckPluginProgram checks the owner and the mode of a plug-in
// program and of its folders.
func TestCheckPluginProgram(t *testing.T) {
	// The check names the real folder of the program.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mk := func(t *testing.T, dirMode, fileMode os.FileMode) string {
		t.Helper()
		d := filepath.Join(dir, strings.ReplaceAll(t.Name(), "/", "_"))
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(d, "plug")
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		// Chmod, because the umask changes the mode of a new file.
		if err := os.Chmod(path, fileMode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(d, dirMode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	t.Run("good", func(t *testing.T) {
		if err := checkPluginProgram(mk(t, 0o755, 0o755)); err != nil {
			t.Error(err)
		}
	})
	t.Run("program", func(t *testing.T) {
		err := checkPluginProgram(mk(t, 0o755, 0o757))
		if err == nil || !strings.Contains(err.Error(), "can write to the plug-in program") || !strings.Contains(err.Error(), "chmod go-w") {
			t.Errorf("err %v", err)
		}
	})
	t.Run("folder", func(t *testing.T) {
		err := checkPluginProgram(mk(t, 0o777, 0o755))
		if err == nil || !strings.Contains(err.Error(), "can write to the folder of the plug-in program") {
			t.Errorf("err %v", err)
		}
	})
	t.Run("sticky", func(t *testing.T) {
		// The check is strict: it refuses a folder that all users can
		// write to, also when the folder has the sticky bit.
		err := checkPluginProgram(mk(t, 0o1777, 0o755))
		if err == nil || !strings.Contains(err.Error(), "folder") {
			t.Errorf("err %v", err)
		}
	})
	t.Run("link", func(t *testing.T) {
		// A link in a safe folder to a program in an unsafe folder.
		target := mk(t, 0o777, 0o755)
		safe := filepath.Join(dir, "safe")
		if err := os.Mkdir(safe, 0o755); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(safe, "plug")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		err := checkPluginProgram(link)
		if err == nil || !strings.Contains(err.Error(), filepath.Dir(target)) {
			t.Errorf("err %v", err)
		}
	})
	t.Run("folder program", func(t *testing.T) {
		d := mk(t, 0o755, 0o755)
		if err := checkPluginProgram(filepath.Dir(d)); err == nil || !strings.Contains(err.Error(), "not a regular file") {
			t.Errorf("err %v", err)
		}
	})
	t.Run("missing", func(t *testing.T) {
		path := filepath.Join(dir, "missing", "plug")
		err := checkPluginProgram(path)
		if err == nil || !strings.Contains(err.Error(), "cannot examine") || strings.Count(err.Error(), path) > 1 {
			t.Errorf("err %v", err)
		}
	})
	t.Run("owner", func(t *testing.T) {
		if os.Getuid() != 0 {
			t.Skip("needs root to change the owner of a file")
		}
		path := mk(t, 0o755, 0o755)
		if err := os.Chown(path, 12345, -1); err != nil {
			t.Fatal(err)
		}
		if err := checkPluginProgram(path); err == nil || !strings.Contains(err.Error(), "belongs to user 12345") {
			t.Errorf("err %v", err)
		}
	})
}

// TestPluginsUnsafeProgram checks a plug-in whose program other users can
// change: the daemon does not run it, sends an alert, the backend is not
// available, and the list shows it as failed with the reason.
func TestPluginsUnsafeProgram(t *testing.T) {
	p := pluginPaths(t)
	path, sum := pluginProgram(t, p.DataDir)
	if err := os.Chmod(path, 0o777); err != nil {
		t.Fatal(err)
	}
	bus := events.NewBus(16)
	ch, stop := bus.Subscribe(events.Filter{Types: []string{events.TypeAlert}})
	defer stop()
	var s config.Settings
	s.Drivers.Plugins = []config.DriverPlugin{{Name: "plgunsafe", Path: path, SHA256: sum}}
	set := startPlugins(context.Background(), pluginOptions{Paths: p, Settings: s, Bus: bus})
	defer set.close()
	drivers := map[string]backend.Driver{}
	set.addDrivers(drivers)
	if c := drivers["plgunsafe"].Check(context.Background()); c.Available || !strings.Contains(c.Reason, "can write") {
		t.Errorf("check %+v", c)
	}
	if _, err := drivers["plgunsafe"].Status(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "can write") {
		t.Errorf("status %v", err)
	}
	list := set.DriverPlugins()
	if len(list) != 1 || list[0].State != api.DriverPluginStateFailed || list[0].Error == nil || !strings.Contains(*list[0].Error, "can write") {
		t.Fatalf("list %+v", list)
	}
	if _, err := os.Stat(filepath.Join(p.PluginsDir(), "plgunsafe.log")); !os.IsNotExist(err) {
		t.Errorf("the daemon prepared a plug-in with an unsafe program: %v", err)
	}
	select {
	case ev := <-ch:
		a, ok := ev.Data.(events.Alert)
		if !ok || a.Kind != events.AlertDriverPlugin || a.Details["plugin"] != "plgunsafe" || !strings.Contains(a.Message, "did not start") {
			t.Errorf("alert %+v", ev.Data)
		}
	case <-time.After(5 * time.Second):
		t.Error("no alert")
	}
}
