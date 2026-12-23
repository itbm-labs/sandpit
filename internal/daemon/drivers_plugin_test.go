package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/config"
	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/pkg/api"
)

// pluginPaths returns the folders of a test daemon.
func pluginPaths(t *testing.T) paths.Paths {
	t.Helper()
	dir, err := os.MkdirTemp("", "plg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	p := paths.Paths{
		ConfigDir:  filepath.Join(dir, "c"),
		DataDir:    filepath.Join(dir, "d"),
		StateDir:   filepath.Join(dir, "s"),
		RuntimeDir: filepath.Join(dir, "r"),
	}
	if err := p.Ensure(); err != nil {
		t.Fatal(err)
	}
	return p
}

// pluginProgram writes a program file and returns its path and the
// SHA-256 digest of its content.
func pluginProgram(t *testing.T, dir string) (string, string) {
	t.Helper()
	body := []byte("#!/bin/sh\nexit 3\n")
	path := filepath.Join(dir, "plug")
	if err := os.WriteFile(path, body, 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	return path, hex.EncodeToString(sum[:])
}

// TestPluginsOff checks a daemon that starts while the organisation
// policy does not allow driver plug-ins: it does not start them, each
// backend is never available, and the list shows them as disabled.
func TestPluginsOff(t *testing.T) {
	p := pluginPaths(t)
	path, sum := pluginProgram(t, p.DataDir)
	var s config.Settings
	s.Drivers.Plugins = []config.DriverPlugin{{Name: "plga", Path: path, SHA256: sum}, {Name: "plgb", Path: path, SHA256: sum}}
	set := startPlugins(context.Background(), pluginOptions{Paths: p, Settings: s, Allowed: func() bool { return false }})
	defer set.close()
	if got := strings.Join(set.names(), ","); got != "plga,plgb" {
		t.Errorf("names %q", got)
	}
	drivers := map[string]backend.Driver{}
	set.addDrivers(drivers)
	for _, name := range []string{"plga", "plgb"} {
		d := drivers[name]
		if d == nil || d.Name() != name {
			t.Fatalf("%s: driver %v", name, d)
		}
		if c := d.Check(context.Background()); c.Available || !strings.Contains(c.Reason, "organisation policy") {
			t.Errorf("%s: check %+v", name, c)
		}
		if err := d.Start(context.Background(), &backend.Spec{}); !errors.Is(err, errPluginsOff) {
			t.Errorf("%s: start %v", name, err)
		}
		if _, err := d.Status(context.Background(), "x"); !errors.Is(err, errPluginsOff) {
			t.Errorf("%s: status %v", name, err)
		}
	}
	list := set.DriverPlugins()
	if len(list) != 2 {
		t.Fatalf("list %+v", list)
	}
	for _, it := range list {
		if it.State != api.DriverPluginStateDisabled || it.Error == nil || *it.Error != errPluginsOff.Error() || it.Path != path || it.Sha256 != sum {
			t.Errorf("item %+v", it)
		}
	}
	if _, err := os.Stat(filepath.Join(p.PluginsDir(), "plga.log")); !os.IsNotExist(err) {
		t.Errorf("the daemon prepared a plug-in that the policy does not allow: %v", err)
	}
}

// TestPluginsBadHash checks a plug-in whose program does not have the
// sha256 of the settings: the daemon does not run it, the backend is not
// available, and the list shows it as failed with the reason. A policy
// that turns plug-ins off later shows the plug-in as disabled. A driver
// that is in the map already stays.
func TestPluginsBadHash(t *testing.T) {
	p := pluginPaths(t)
	path, sum := pluginProgram(t, p.DataDir)
	bad := strings.Repeat("0", 64)
	if bad == sum {
		t.Fatal("the test digest is the digest of the program")
	}
	var allowed atomic.Bool
	allowed.Store(true)
	var s config.Settings
	s.Drivers.Plugins = []config.DriverPlugin{{Name: "plgbad", Path: path, SHA256: bad}}
	set := startPlugins(context.Background(), pluginOptions{Paths: p, Settings: s, Allowed: allowed.Load})
	defer set.close()
	drivers := map[string]backend.Driver{}
	set.addDrivers(drivers)
	if c := drivers["plgbad"].Check(context.Background()); c.Available {
		t.Errorf("check %+v", c)
	}
	list := set.DriverPlugins()
	if len(list) != 1 || list[0].State != api.DriverPluginStateFailed || list[0].Error == nil || !strings.Contains(*list[0].Error, "SHA-256") {
		t.Fatalf("list %+v", list)
	}
	if strings.Contains(*list[0].Error, sum) || strings.Contains(*list[0].Error, bad) {
		t.Errorf("the error has a digest: %s", *list[0].Error)
	}
	allowed.Store(false)
	if list := set.DriverPlugins(); list[0].State != api.DriverPluginStateDisabled || !strings.Contains(*list[0].Error, "organisation policy") {
		t.Errorf("policy off: %+v", list[0])
	}
	keep := pluginOff{name: "keep"}
	drivers = map[string]backend.Driver{"plgbad": keep}
	set.addDrivers(drivers)
	if drivers["plgbad"] != backend.Driver(keep) {
		t.Error("addDrivers replaced a driver")
	}
}

// TestPluginsNone checks a daemon with no plug-ins.
func TestPluginsNone(t *testing.T) {
	set := startPlugins(context.Background(), pluginOptions{})
	if len(set.names()) != 0 || len(set.DriverPlugins()) != 0 {
		t.Errorf("names %q", set.names())
	}
	set.close()
	var nilSet *pluginSet
	nilSet.close()
}
