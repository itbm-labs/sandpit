//go:build linux

package agent

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// The window manager of the display.
//
// Without a window manager, a window opens at the top-left corner with no
// title bar, and a dialog can hide behind another window. When the image
// has Openbox, the display supervisor starts it after the X server, as the
// agent user. Its configuration (displayWMConfig) shows a new window over
// the full screen; a dialog keeps its size.
//
// The window manager is optional: an image without it, or a window manager
// that fails, does not change the state of the display. The supervisor
// starts a window manager that exits again, at most displayWMStarts times
// for one run of the server. Thus a user can stop it and use another one.

// displayWMPaths are the paths of the window manager.
var displayWMPaths = []string{"/usr/bin/openbox", "/usr/local/bin/openbox"}

// displayWMWait is the wait before the next start of the window manager.
// Tests change it.
var displayWMWait = 2 * time.Second

const (
	// displayWMStarts is the largest number of starts of the window
	// manager for one run of the server.
	displayWMStarts = 4
	// displayWMConfigPath is the configuration file of the window
	// manager.
	displayWMConfigPath = "/run/sandpit-openbox.xml"
	// displayWMConfig is the content of displayWMConfigPath. Openbox uses
	// its defaults for the parts that are not in the file, for example the
	// mouse and the keys.
	displayWMConfig = `<?xml version="1.0" encoding="UTF-8"?>
<openbox_config xmlns="http://openbox.org/3.4/rc">
  <desktops><number>1</number><popupTime>0</popupTime></desktops>
  <applications>
    <application type="normal"><maximized>yes</maximized></application>
  </applications>
</openbox_config>
`
)

// manageWindows runs the window manager of the image until the X server
// exits or the supervisor stops. Without a window manager, it only waits.
// killAll stops the window manager.
func (d *displaySup) manageWindows(server <-chan struct{}) {
	var exited <-chan struct{}
	var again <-chan time.Time
	starts := 0
	start := func() {
		starts++
		var err error
		if exited, err = d.startWM(); err != nil {
			d.a.log.printf("display: start the window manager: %v", err)
		}
	}
	start()
	for {
		select {
		case <-server:
			return
		case <-d.stop:
			return
		case <-exited:
			exited = nil
			if starts == displayWMStarts {
				d.a.log.printf("display: the window manager stopped %d times; it does not start again", starts)
				continue
			}
			again = time.After(displayWMWait)
		case <-again:
			again = nil
			start()
		}
	}
}

// startWM starts the window manager of the image. The channel is closed
// when it exits. Without a window manager, the channel is nil.
func (d *displaySup) startWM() (<-chan struct{}, error) {
	p := d.findProgram(displayWMPaths)
	if p == "" {
		return nil, nil
	}
	if err := d.writeWMConfig(); err != nil {
		return nil, err
	}
	exited := make(chan struct{})
	pid, err := d.spawn([]string{p, "--sm-disable", "--config-file", displayWMConfigPath}, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.wmPid = 0
		close(exited)
	})
	if err != nil {
		return nil, err
	}
	d.mu.Lock()
	select {
	case <-exited:
	default:
		d.wmPid = pid
	}
	d.mu.Unlock()
	return exited, nil
}

// writeWMConfig writes the configuration file of the window manager. The
// folder /run belongs to root, so the agent user cannot change the file.
func (d *displaySup) writeWMConfig() error {
	p := d.a.sys.path(displayWMConfigPath)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	// Never write through a link.
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o644)
	if err != nil {
		return err
	}
	_, err = f.WriteString(displayWMConfig)
	if err == nil {
		// The umask must not hide the file from the agent user.
		err = f.Chmod(0o644)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
