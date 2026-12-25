//go:build linux

package agent

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/guestproto"
)

// fakeOpenbox puts a window manager into the image. It writes one line
// with its arguments, its DISPLAY and its PID for each start to the file
// that fakeOpenbox returns, and then runs the shell command body.
func fakeOpenbox(t *testing.T, root string, body string) string {
	t.Helper()
	record := filepath.Join(t.TempDir(), "openbox")
	writeTestFile(t, filepath.Join(root, "usr/bin/openbox"),
		"#!/bin/sh\necho \"$* $DISPLAY $$\" >> '"+record+"'\n"+body+"\n", 0o755)
	return record
}

// waitLines waits until the file p has n lines, and returns them.
func waitLines(t *testing.T, p string, n int) []string {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		b, _ := os.ReadFile(p)
		lines := strings.Split(strings.TrimSpace(string(b)), "\n")
		if len(b) > 0 && len(lines) >= n {
			return lines
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d lines in %s, want %d:\n%s", len(lines), p, n, b)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// displayWMGuest starts a guest with a display, the fake Xvnc and a window
// manager with the shell command body.
func displayWMGuest(t *testing.T, body string) (*testGuest, string) {
	t.Helper()
	old := displayWMWait
	displayWMWait = 20 * time.Millisecond
	t.Cleanup(func() { displayWMWait = old })
	var record string
	hook := displayImage
	displayImage = func(root string) { record = fakeOpenbox(t, root, body) }
	t.Cleanup(func() { displayImage = hook })
	g, _ := displayGuest(t, true, "")
	return g, record
}

// TestDisplayWindowManager checks that the window manager of the image
// starts after the server with the configuration of Sandpit, and that it
// stops with the display.
func TestDisplayWindowManager(t *testing.T) {
	g, record := displayWMGuest(t, "exec sleep 600")
	g.waitDisplay(guestproto.DisplayReady)
	line := waitLines(t, record, 1)[0]
	if !strings.HasPrefix(line, "--sm-disable --config-file /run/sandpit-openbox.xml :99 ") {
		t.Errorf("the window manager has the arguments %q", line)
	}
	p := g.agent.sys.path(displayWMConfigPath)
	var doc struct {
		XMLName      xml.Name `xml:"http://openbox.org/3.4/rc openbox_config"`
		Applications []struct {
			Type      string `xml:"type,attr"`
			Maximized string `xml:"maximized"`
		} `xml:"applications>application"`
	}
	if err := xml.Unmarshal([]byte(readTestFile(t, p)), &doc); err != nil {
		t.Fatalf("the configuration is not valid XML: %v", err)
	}
	if len(doc.Applications) != 1 || doc.Applications[0].Type != "normal" || doc.Applications[0].Maximized != "yes" {
		t.Errorf("the configuration is %+v", doc)
	}
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("the configuration has the mode %v, %v", fi.Mode(), err)
	}
	pid := line[strings.LastIndex(line, " ")+1:]
	d := g.agent.displaySupervisor()
	<-d.terminate()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat("/proc/" + pid); err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the window manager runs after the end of the display")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestDisplayWindowManagerFails checks a window manager that stops: it
// starts again a few times only, and the display stays ready.
func TestDisplayWindowManagerFails(t *testing.T) {
	g, record := displayWMGuest(t, "exit 1")
	waitLines(t, record, displayWMStarts)
	time.Sleep(10 * displayWMWait)
	if n := len(waitLines(t, record, 1)); n != displayWMStarts {
		t.Errorf("%d starts, want %d", n, displayWMStarts)
	}
	if s := g.displayStatus(); s.State != guestproto.DisplayReady || s.Restarts != 0 {
		t.Errorf("status %+v", s)
	}
	if n := strings.Count(g.log.String(), "it does not start again"); n != 1 {
		t.Errorf("the end is in the log %d times:\n%s", n, g.log.String())
	}
}

// TestDisplayWMConfigLink checks that the configuration file never goes
// through a link.
func TestDisplayWMConfigLink(t *testing.T) {
	a := newTestAgent(t.TempDir())
	d := newDisplaySup(a, guestproto.DisplayConfig{Width: 800, Height: 600})
	target := filepath.Join(t.TempDir(), "target")
	writeTestFile(t, target, "keep", 0o644)
	if err := os.MkdirAll(a.sys.path("/run"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, a.sys.path(displayWMConfigPath)); err != nil {
		t.Fatal(err)
	}
	if err := d.writeWMConfig(); err != nil {
		t.Fatal(err)
	}
	if got := readTestFile(t, target); got != "keep" {
		t.Errorf("the target of the link has %q", got)
	}
	if got := readTestFile(t, a.sys.path(displayWMConfigPath)); got != displayWMConfig {
		t.Errorf("the configuration is %q", got)
	}
}
