package service

import (
	"context"
	"fmt"
)

// The registry keys of the start-up entry, under HKEY_CURRENT_USER.
const (
	// startupRunKey holds the commands that Windows runs at login.
	startupRunKey = `Software\Microsoft\Windows\CurrentVersion\Run`
	// startupApprovedKey holds the entries that the user turned off in
	// the Startup apps settings or in Task Manager.
	startupApprovedKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run`
)

// startupStore reads and writes the start-up entries of the user. On
// Windows it is the registry. Tests use a fake.
type startupStore interface {
	// Get returns the value of a Run entry. ok is false when there is no
	// such entry.
	Get(name string) (value string, ok bool, err error)
	// Set writes a Run entry.
	Set(name, value string) error
	// Delete removes a Run entry. It is not an error when there is none.
	Delete(name string) error
	// Disabled tells if the user turned the entry off (StartupApproved).
	Disabled(name string) (bool, error)
	// ClearDisabled removes the StartupApproved value of the entry, so
	// that the entry runs at login again.
	ClearDisabled(name string) error
}

// startupManager manages the start-up entry in the HKCU Run key. Windows
// runs the entry at login as the user, with no administrator rights.
// There is no service manager: Start runs sandpitd in the background, and
// Stop calls Options.Stop (the shutdown call of the API).
type startupManager struct {
	o     Options
	store startupStore
	spawn spawnFunc
}

func (m *startupManager) Kind() Kind { return KindStartup }

// startupPath names the registry value, for Status.Path.
func startupPath() string { return `HKCU\` + startupRunKey + `\` + StartupValueName }

func (m *startupManager) Install(context.Context) error {
	if m.o.privileged() {
		return ErrRoot
	}
	cmd, err := StartupCommand(m.o.DaemonPath)
	if err != nil {
		return err
	}
	if err := m.store.Set(StartupValueName, cmd); err != nil {
		return fmt.Errorf("write the start-up entry: %w", err)
	}
	if err := m.store.ClearDisabled(StartupValueName); err != nil {
		return fmt.Errorf("turn on the start-up entry: %w", err)
	}
	return nil
}

func (m *startupManager) Uninstall(context.Context) error {
	if err := m.store.Delete(StartupValueName); err != nil {
		return fmt.Errorf("remove the start-up entry: %w", err)
	}
	if err := m.store.ClearDisabled(StartupValueName); err != nil {
		return fmt.Errorf("remove the start-up entry: %w", err)
	}
	return nil
}

func (m *startupManager) Start(context.Context) error {
	return startDetached(&m.o, true, m.spawn)
}

func (m *startupManager) Stop(ctx context.Context) error { return m.o.stop(ctx) }

func (m *startupManager) Status(ctx context.Context) (Status, error) {
	st := Status{Kind: KindStartup, Path: startupPath(), Running: m.o.running(ctx)}
	v, ok, err := m.store.Get(StartupValueName)
	if err != nil {
		return st, fmt.Errorf("read the start-up entry: %w", err)
	}
	if !ok {
		return st, nil
	}
	st.Installed = true
	disabled, err := m.store.Disabled(StartupValueName)
	if err != nil {
		return st, fmt.Errorf("read the start-up entry: %w", err)
	}
	st.Enabled = !disabled
	if disabled {
		st.Detail = "the start-up entry is turned off in the Windows settings"
	}
	if want, err := StartupCommand(m.o.DaemonPath); err == nil && v != want {
		st.Detail = "the start-up entry runs " + cleanText(v, 300) + ", not " + want
	}
	return st, nil
}

// startupApprovedDisabled tells if a StartupApproved value marks the entry
// as turned off. Windows writes 12 bytes: a flag word and the time of the
// change. An even first byte (2 or 6) means on, an odd one (3 or 7) off.
func startupApprovedDisabled(b []byte) bool { return len(b) > 0 && b[0]&1 == 1 }
