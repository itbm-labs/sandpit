package service

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestProcessManager(t *testing.T) {
	o := testOptions(t, &fakeRunner{})
	stops := 0
	o.Stop = func(context.Context) error { stops++; return nil }
	o.Running = func(context.Context) bool { return true }
	m := &processManager{o: o, reason: "no service here", spawn: func(*exec.Cmd) error { return errors.New("no start in this test") }}
	ctx := t.Context()
	if err := m.Install(ctx); !errors.Is(err, ErrNoServiceManager) || !errors.Is(err, errors.ErrUnsupported) || !strings.Contains(err.Error(), "no service here") {
		t.Errorf("Install: %v", err)
	}
	if err := m.Uninstall(ctx); err != nil {
		t.Errorf("Uninstall: %v", err)
	}
	st, err := m.Status(ctx)
	if err != nil || st != (Status{Kind: KindProcess, Running: true, Detail: "no service here"}) {
		t.Errorf("Status: %+v, %v", st, err)
	}
	if err := m.Stop(ctx); err != nil || stops != 1 {
		t.Errorf("Stop: %v, %d calls", err, stops)
	}
	m.o.DaemonPath = "/opt/sandpitd"
	if err := m.Start(ctx); err == nil || !strings.Contains(err.Error(), "start /opt/sandpitd: no start in this test") {
		t.Errorf("Start: %v", err)
	}
	m.o.DaemonPath = "relative/sandpitd"
	if err := m.Start(ctx); err == nil {
		t.Error("Start with a relative path gives no error")
	}
}

// TestStartDetached starts a real program in the background, as the kinds
// process and startup do, and checks that it runs in a new session with
// its output in the daemon log.
func TestStartDetached(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	dir := t.TempDir()
	daemon := filepath.Join(dir, "sandpitd")
	script := "#!/bin/sh\nread -r stat < /proc/self/stat\necho \"stat $stat\"\necho \"cwd $(pwd)\"\n"
	if err := os.WriteFile(daemon, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	o := testOptions(t, &fakeRunner{})
	o.DaemonPath = daemon
	m := &processManager{o: o, reason: "test", spawn: startCmd}
	if err := m.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(o.LogDir, "sandpitd.log")
	var out string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		b, _ := os.ReadFile(log)
		if out = string(b); strings.Contains(out, "cwd ") {
			break
		}
	}
	if !strings.Contains(out, "cwd /\n") {
		t.Fatalf("log = %q", out)
	}
	if mode(t, log) != 0o600 || mode(t, o.LogDir) != 0o700 {
		t.Errorf("log mode %v, folder mode %v", mode(t, log), mode(t, o.LogDir))
	}
	// /proc/<pid>/stat: pid (comm) state ppid pgrp session ...
	_, rest, _ := strings.Cut(out, "stat ")
	pid, rest, _ := strings.Cut(rest, " ")
	_, rest, _ = strings.Cut(rest, ") ")
	f := strings.Fields(rest)
	if len(f) < 4 || f[3] != pid || f[2] != pid {
		t.Errorf("the program is not a session leader: pid %s, stat %q", pid, rest)
	}

	// A second Start appends to the log.
	if err := m.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		b, _ := os.ReadFile(log)
		if out = string(b); strings.Count(out, "cwd /") == 2 {
			break
		}
	}
	if strings.Count(out, "cwd /") != 2 {
		t.Errorf("log after two starts = %q", out)
	}
}

func TestNewFillsDefaults(t *testing.T) {
	o := Options{HomeDir: t.TempDir(), LookPath: func(string) (string, error) { return "", exec.ErrNotFound }}
	if err := o.fill(); err != nil {
		t.Fatal(err)
	}
	if o.ConfigDir != filepath.Join(o.HomeDir, ".config") || o.LogDir == "" || o.UID == 0 && os.Getuid() != 0 || o.Run == nil {
		t.Errorf("defaults: %+v", o)
	}
	m, err := New(Options{HomeDir: t.TempDir(), LogDir: "/tmp/x", LookPath: func(string) (string, error) { return "", exec.ErrNotFound }})
	if err != nil {
		t.Fatal(err)
	}
	switch runtime.GOOS {
	case "linux":
		if m.Kind() != KindProcess {
			t.Errorf("Linux with no systemctl: kind %s", m.Kind())
		}
	case "darwin":
		if m.Kind() != KindLaunchd {
			t.Errorf("macOS: kind %s", m.Kind())
		}
	case "windows":
		if m.Kind() != KindStartup {
			t.Errorf("Windows: kind %s", m.Kind())
		}
	}
}
