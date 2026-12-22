package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// systemdUnitShort is the unit name in the systemctl commands that the
// CLI used before this package. Keep these commands, so that scripts and
// logs see no change.
const systemdUnitShort = "sandpitd"

// systemdManager manages the systemd user unit.
type systemdManager struct {
	o Options
}

// newSystemd returns the systemd Manager, or the process Manager when
// systemctl is missing or no systemd user manager answers.
func newSystemd(o Options) Manager {
	if _, err := o.LookPath("systemctl"); err != nil {
		return &processManager{o: o, reason: "systemctl is not in PATH, so the daemon has no systemd user service", spawn: startCmd}
	}
	// "systemctl --user show" with no unit shows the properties of the
	// user manager. It fails when no user manager answers, for example in
	// a container or in a session with no user bus.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := o.Run.Run(ctx, "systemctl", "--user", "show", "--property=Version"); err != nil {
		return &processManager{o: o, reason: "no systemd user manager answers, so the daemon has no systemd user service", spawn: startCmd}
	}
	return &systemdManager{o: o}
}

func (m *systemdManager) Kind() Kind { return KindSystemd }

// unitPath is the user unit that Install writes.
func (m *systemdManager) unitPath() string {
	return filepath.Join(m.o.ConfigDir, "systemd", "user", UnitName)
}

// known tells if systemd knows the unit.
func (m *systemdManager) known(ctx context.Context) bool {
	_, err := m.o.Run.Run(ctx, "systemctl", "--user", "cat", UnitName)
	return err == nil
}

// fragment returns the unit file that systemd uses, or "".
func (m *systemdManager) fragment(ctx context.Context) string {
	out, err := m.o.Run.Run(ctx, "systemctl", "--user", "show", "--property=FragmentPath", "--value", systemdUnitShort)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(firstLine(out))
}

// ours tells if systemd uses the unit file that Install writes, and if
// that file is a unit that SystemdUnit makes. A unit that the user wrote
// or changed in the same folder (for example from docs/install.md) is not
// ours: Install does not write over it, and Uninstall does not remove it.
// When systemctl does not tell the unit file (systemd before version 230
// has no --value), the file of Install counts when it exists:
// ~/.config/systemd/user comes before the folders of the packages.
func (m *systemdManager) ours(ctx context.Context) bool {
	if f := m.fragment(ctx); f != "" && filepath.Clean(f) != filepath.Clean(m.unitPath()) {
		return false
	}
	return m.generated()
}

// generated tells if the file at unitPath is a unit that SystemdUnit
// makes. It does not follow a symbolic link.
func (m *systemdManager) generated() bool {
	data, err := readSmall(m.unitPath())
	return err == nil && isGeneratedUnit(data)
}

func (m *systemdManager) Install(ctx context.Context) error {
	if m.o.privileged() {
		return ErrRoot
	}
	known := m.known(ctx)
	// Write the unit when systemd does not know one, or update the unit
	// that Install wrote before (the daemon can move).
	if !known || (m.o.DaemonPath != "" && m.ours(ctx)) {
		if err := checkPath("daemon path", m.o.DaemonPath, false); err != nil {
			return err
		}
		if _, err := os.Lstat(m.unitPath()); err == nil && !m.generated() {
			return fmt.Errorf("the systemd user unit %s exists, but systemd does not use it and Sandpit did not write it; correct it or remove it", m.unitPath())
		}
		changed, err := writeFile(m.unitPath(), SystemdUnit(m.o.DaemonPath))
		if err != nil {
			return fmt.Errorf("write the systemd user unit: %w", err)
		}
		if changed {
			if _, err := m.o.run(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
				return err
			}
		}
	}
	_, err := m.o.run(ctx, "systemctl", "--user", "enable", systemdUnitShort)
	return err
}

func (m *systemdManager) Uninstall(ctx context.Context) error {
	if !m.known(ctx) {
		return nil
	}
	ours := m.ours(ctx)
	if _, err := m.o.run(ctx, "systemctl", "--user", "disable", "--now", systemdUnitShort); err != nil {
		return err
	}
	if !ours {
		return nil
	}
	if err := os.Remove(m.unitPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove the systemd user unit: %w", err)
	}
	_, err := m.o.run(ctx, "systemctl", "--user", "daemon-reload")
	return err
}

func (m *systemdManager) Start(ctx context.Context) error {
	_, err := m.o.run(ctx, "systemctl", "--user", "start", systemdUnitShort)
	return err
}

func (m *systemdManager) Stop(ctx context.Context) error {
	_, err := m.o.run(ctx, "systemctl", "--user", "stop", systemdUnitShort)
	return err
}

func (m *systemdManager) Status(ctx context.Context) (Status, error) {
	st := Status{Kind: KindSystemd, Path: m.unitPath()}
	if !m.known(ctx) {
		return st, nil
	}
	st.Installed = true
	if f := m.fragment(ctx); f != "" {
		st.Path = f
	}
	if out, err := m.o.Run.Run(ctx, "systemctl", "--user", "is-enabled", systemdUnitShort); err == nil {
		switch strings.TrimSpace(firstLine(out)) {
		case "enabled", "enabled-runtime":
			st.Enabled = true
		}
	}
	_, err := m.o.Run.Run(ctx, "systemctl", "--user", "is-active", "--quiet", systemdUnitShort)
	st.Running = err == nil
	return st, nil
}

// firstLine returns the first line of s.
func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}
