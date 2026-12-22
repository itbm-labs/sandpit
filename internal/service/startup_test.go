package service

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

// fakeStore is the registry of a user for tests.
type fakeStore struct {
	run      map[string]string
	approved map[string][]byte
	err      error
}

func newFakeStore() *fakeStore {
	return &fakeStore{run: map[string]string{"OneDrive": `"C:\x\OneDrive.exe" /background`}, approved: map[string][]byte{}}
}

func (f *fakeStore) Get(name string) (string, bool, error) {
	if f.err != nil {
		return "", false, f.err
	}
	v, ok := f.run[name]
	return v, ok, nil
}

func (f *fakeStore) Set(name, value string) error {
	if f.err != nil {
		return f.err
	}
	f.run[name] = value
	return nil
}

func (f *fakeStore) Delete(name string) error { delete(f.run, name); return f.err }

func (f *fakeStore) Disabled(name string) (bool, error) {
	return startupApprovedDisabled(f.approved[name]), f.err
}

func (f *fakeStore) ClearDisabled(name string) error { delete(f.approved, name); return f.err }

const testExe = `C:\Program Files\Sandpit\sandpitd.exe`

func newFakeStartup(t *testing.T) (*startupManager, *fakeStore, *[]*exec.Cmd) {
	t.Helper()
	store := newFakeStore()
	var started []*exec.Cmd
	o := testOptions(t, &fakeRunner{})
	o.DaemonPath = testExe
	m := &startupManager{o: o, store: store, spawn: func(c *exec.Cmd) error {
		started = append(started, c)
		return nil
	}}
	return m, store, &started
}

func TestStartupLifecycle(t *testing.T) {
	asUser(t, 1000)
	m, store, started := newFakeStartup(t)
	m.o.UID = 1000
	running := false
	m.o.Running = func(context.Context) bool { return running }
	ctx := t.Context()

	st, err := m.Status(ctx)
	if err != nil || st.Kind != KindStartup || st.Installed || st.Enabled || st.Running ||
		st.Path != `HKCU\Software\Microsoft\Windows\CurrentVersion\Run\Sandpit Daemon` {
		t.Fatalf("status before Install: %+v, %v", st, err)
	}

	// The user turned an older entry off in Task Manager. Install turns it
	// on again.
	store.approved[StartupValueName] = []byte{3, 0, 0, 0, 1, 2, 3, 4, 5, 6, 7, 8}
	if err := m.Install(ctx); err != nil {
		t.Fatal(err)
	}
	if v := store.run[StartupValueName]; v != `"`+testExe+`"` {
		t.Errorf("Run value = %q", v)
	}
	if _, ok := store.approved[StartupValueName]; ok || store.run["OneDrive"] == "" {
		t.Errorf("after Install: approved %v, run %v", store.approved, store.run)
	}
	running = true
	if st, _ = m.Status(ctx); !st.Installed || !st.Enabled || !st.Running || st.Detail != "" {
		t.Errorf("status after Install: %+v", st)
	}

	store.approved[StartupValueName] = []byte{3, 0, 0, 0}
	if st, _ = m.Status(ctx); st.Enabled || !strings.Contains(st.Detail, "turned off") {
		t.Errorf("status of an entry that is off: %+v", st)
	}
	store.approved[StartupValueName] = []byte{2, 0, 0, 0}
	if st, _ = m.Status(ctx); !st.Enabled {
		t.Errorf("status of an entry that is on: %+v", st)
	}

	// The entry runs another sandpitd.
	store.run[StartupValueName] = "\"D:\\old\\sandpitd.exe\"\x1b[2J"
	if st, _ = m.Status(ctx); st.Detail != `the start-up entry runs "D:\old\sandpitd.exe" [2J, not "`+testExe+`"` {
		t.Errorf("detail = %q", st.Detail)
	}

	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if len(*started) != 1 || (*started)[0].Args[0] != testExe || (*started)[0].Stdout == nil {
		t.Errorf("Start ran %+v", *started)
	}

	// Stop uses Options.Stop.
	if err := m.Stop(ctx); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("Stop with no Options.Stop: %v", err)
	}
	stops := 0
	m.o.Stop = func(context.Context) error { stops++; return nil }
	if err := m.Stop(ctx); err != nil || stops != 1 {
		t.Errorf("Stop: %v, %d calls", err, stops)
	}

	if err := m.Uninstall(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.run[StartupValueName]; ok || store.run["OneDrive"] == "" {
		t.Errorf("after Uninstall: %v", store.run)
	}
	if err := m.Uninstall(ctx); err != nil {
		t.Errorf("second Uninstall: %v", err)
	}
}

func TestStartupRefusals(t *testing.T) {
	m, store, _ := newFakeStartup(t)
	asUser(t, 1000)
	m.o.UID = 1000
	systemAccountFn = func() bool { return true }
	if err := m.Install(t.Context()); !errors.Is(err, ErrRoot) {
		t.Errorf("Install as LocalSystem: %v", err)
	}
	systemAccountFn = func() bool { return false }
	for _, p := range []string{"sandpitd.exe", `C:\a"b\sandpitd.exe`, "", "/usr/bin/sandpitd"} {
		m.o.DaemonPath = p
		if err := m.Install(t.Context()); err == nil {
			t.Errorf("Install with %q gives no error", p)
		}
		if err := m.Start(t.Context()); err == nil {
			t.Errorf("Start with %q gives no error", p)
		}
	}
	if _, ok := store.run[StartupValueName]; ok {
		t.Error("a refused Install wrote the entry")
	}

	store.err = errors.New("access denied")
	m.o.DaemonPath = testExe
	if err := m.Install(t.Context()); err == nil || !strings.Contains(err.Error(), "write the start-up entry: access denied") {
		t.Errorf("Install with a registry error: %v", err)
	}
	if _, err := m.Status(t.Context()); err == nil {
		t.Error("Status with a registry error gives no error")
	}
}

func TestStartupApprovedDisabled(t *testing.T) {
	for _, c := range []struct {
		b    []byte
		want bool
	}{{nil, false}, {[]byte{2}, false}, {[]byte{6, 0}, false}, {[]byte{3, 0}, true}, {[]byte{7}, true}, {[]byte{1}, true}} {
		if got := startupApprovedDisabled(c.b); got != c.want {
			t.Errorf("startupApprovedDisabled(%v) = %v", c.b, got)
		}
	}
}
