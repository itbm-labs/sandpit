package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/backend"
	"github.com/itbm-labs/sandpit/internal/move"
)

// growVM is a microVM fake whose disks can grow.
type growVM struct{ *fakeVM }

func (growVM) GrowsDisk() bool { return true }

func withGrowVM(vm *fakeVM) envOpt {
	return func(_ *testEnv, o *Options) { o.Drivers[vm.name] = growVM{vm} }
}

// TestUpdateStopped checks that an update of a stopped sandbox applies at
// once, and that the next start gives it to the driver.
func TestUpdateStopped(t *testing.T) {
	te := newTestEnv(t)
	ws, extra := workspaceDir(t, "app"), workspaceDir(t, "data")
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Env: map[string]string{"A": "1", "B": "2"}, Shadows: []string{"node_modules"}})
	got, err := te.m.Update(bg, sb.Name, UpdateRequest{
		Resources:  backend.Resources{CPUs: 1, MemoryBytes: 256 * mib, DiskBytes: 2 << 30},
		Env:        map[string]string{"C": "3"},
		RemoveEnv:  []string{"A"},
		AddMounts:  []backend.Mount{{Source: extra, Destination: "/data", ReadOnly: true}},
		AddShadows: []string{"dist"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Pending != nil {
		t.Errorf("a stopped sandbox has settings that wait: %+v", got.Pending)
	}
	te.mustOp(te.m.Start(bg, sb.ID))
	spec := te.drv.spec(sb.ID)
	if spec.Resources != (backend.Resources{CPUs: 1, MemoryBytes: 256 * mib, DiskBytes: 2 << 30}) {
		t.Errorf("resources %+v", spec.Resources)
	}
	if !slices.Contains(spec.Mounts, backend.Mount{Source: extra, Destination: "/data", ReadOnly: true}) || spec.Mounts[0].Source != ws {
		t.Errorf("mounts %+v", spec.Mounts)
	}
	// The new shadow folder sorts first, and the old one keeps its folder.
	var shadows []string
	for _, s := range spec.Shadows {
		shadows = append(shadows, filepath.Base(s.GuestPath)+" "+filepath.Base(s.HostDir)+" "+strconv.Itoa(s.Index))
	}
	if want := []string{"dist 1 1", "node_modules 0 0"}; !slices.Equal(shadows, want) {
		t.Errorf("shadow folders %q, want %q", shadows, want)
	}
	env := spec.Guest.Env
	if _, ok := env["A"]; ok || env["B"] != "2" || env["C"] != "3" {
		t.Errorf("environment of the guest: %v", env)
	}
}

// TestUpdateRunning checks that the settings of a running sandbox wait for
// the next start, and that they survive the daemon.
func TestUpdateRunning(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "app"), Env: map[string]string{"SAME": "1", "OLD": "x"}, Start: true})
	old := te.get(sb.ID)
	update := func(req UpdateRequest) *Sandbox {
		t.Helper()
		got, err := te.m.Update(bg, sb.ID, req)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := update(UpdateRequest{Resources: backend.Resources{MemoryBytes: 300 * mib}, Env: map[string]string{"NEW": "secret"}, RemoveEnv: []string{"OLD"}})
	if got.Resources != old.Resources || got.Pending == nil || got.Pending.Resources.MemoryBytes != 300*mib || got.Pending.Resources.CPUs != old.Resources.CPUs {
		t.Fatalf("resources %+v, pending %+v", got.Resources, got.Pending)
	}
	if want := []string{"NEW", "OLD"}; !slices.Equal(got.Pending.EnvNames, want) {
		t.Errorf("changed variables %q, want %q", got.Pending.EnvNames, want)
	}
	// A second update adds to the first.
	got = update(UpdateRequest{AddShadows: []string{"node_modules"}})
	if got.Pending == nil || got.Pending.Resources.MemoryBytes != 300*mib || len(got.Pending.Shadows) != 1 || len(got.Shadows) != 0 {
		t.Fatalf("pending %+v", got.Pending)
	}
	// The events and the operations do not show the values.
	if p := publicSandbox(got); p.Pending.Env != nil {
		t.Errorf("the public sandbox has the environment %v", p.Pending.Env)
	}
	te.reopen()
	if again := te.get(sb.ID); !reflect.DeepEqual(again.Pending, got.Pending) || again.State != StateRunning {
		t.Fatalf("after a restart of the daemon: %s, pending %+v, want %+v", again.State, again.Pending, got.Pending)
	}
	te.mustOp(te.m.Restart(bg, sb.ID, time.Second))
	got = te.get(sb.ID)
	if got.Pending != nil || got.Resources.MemoryBytes != 300*mib || got.Env["NEW"] != "secret" || len(got.Shadows) != 1 {
		t.Fatalf("after a restart: %+v, pending %+v", got, got.Pending)
	}
	if spec := te.drv.spec(sb.ID); spec.Resources.MemoryBytes != 300*mib || len(spec.Shadows) != 1 {
		t.Errorf("spec: resources %+v, shadow folders %+v", spec.Resources, spec.Shadows)
	}

	// The user takes a change back: nothing waits.
	update(UpdateRequest{Resources: backend.Resources{MemoryBytes: 400 * mib}})
	if got = update(UpdateRequest{Resources: backend.Resources{MemoryBytes: 300 * mib}}); got.Pending != nil {
		t.Errorf("pending %+v after the change back", got.Pending)
	}

	// The sandbox stops with no operation of the user, and the daemon
	// starts it with the new settings.
	update(UpdateRequest{Resources: backend.Resources{MemoryBytes: 500 * mib}})
	te.drv.crash(sb.ID)
	eventually(t, "the end of the sandbox", func() bool { return te.get(sb.ID).State == StateStopped })
	if got = te.get(sb.ID); got.Pending != nil || got.Resources.MemoryBytes != 500*mib {
		t.Errorf("after a crash: %+v, pending %+v", got.Resources, got.Pending)
	}
}

// TestUpdateDisk checks the disk limit: it applies at once when the daemon
// measures the disk, and it can only grow when it is the size of a device.
func TestUpdateDisk(t *testing.T) {
	vm := newHostVM()
	te := newTestEnv(t, withGrowVM(vm))
	disk := func(sb *Sandbox, n int64) (*Sandbox, error) {
		return te.m.Update(bg, sb.ID, UpdateRequest{Resources: backend.Resources{DiskBytes: n}})
	}
	sb := te.create(CreateRequest{Name: "live", Agent: "shell", Backend: "gvisor", Workspace: workspaceDir(t, "live"), Resources: backend.Resources{DiskBytes: 100 * mib}, Start: true})
	got, err := disk(sb, 400*mib)
	if err != nil {
		t.Fatal(err)
	}
	if got.Pending != nil || got.Resources.DiskBytes != 400*mib {
		t.Fatalf("disk %d, pending %+v", got.Resources.DiskBytes, got.Pending)
	}
	te.setUsageAndWait(sb.ID, 300*mib)
	if got := te.get(sb.ID); got.State != StateRunning {
		t.Fatalf("the daemon stopped the sandbox below the new limit: %s", got.Error)
	}
	_, err = disk(sb, 200*mib)
	if e := wantCode(t, err, CodeInvalid); !strings.Contains(e.Message, "uses 300 MiB, more than the new limit of 200 MiB") {
		t.Errorf("message %q", e.Message)
	}
	te.setUsageAndWait(sb.ID, 150*mib)
	if _, err = disk(sb, 200*mib); err != nil {
		t.Fatal(err)
	}
	te.drv.setUsage(sb.ID, 201*mib)
	eventually(t, "the stop above the lower limit", func() bool { return te.get(sb.ID).State == StateStopped })
	if got := te.get(sb.ID); got.StopReason != StopReasonDiskLimit || !strings.Contains(got.Error, "sandpit update live --disk SIZE") {
		t.Errorf("stop reason %q, %q", got.StopReason, got.Error)
	}

	sb = te.create(CreateRequest{Name: "vm", Agent: "shell", Backend: vm.name, Workspace: workspaceDir(t, "vm"), Resources: backend.Resources{DiskBytes: 1 << 30}, Start: true})
	if got, err = disk(sb, 2<<30); err != nil {
		t.Fatal(err)
	}
	if got.Resources.DiskBytes != 1<<30 || got.Pending == nil || got.Pending.Resources.DiskBytes != 2<<30 {
		t.Errorf("disk %d, pending %+v", got.Resources.DiskBytes, got.Pending)
	}
	_, err = disk(sb, 512*mib)
	wantCode(t, err, CodeInvalid)
	te.mustOp(te.m.Restart(bg, sb.ID, time.Second))
	if spec := vm.spec(sb.ID); spec.Resources.DiskBytes != 2<<30 {
		t.Errorf("the driver got a disk of %d bytes", spec.Resources.DiskBytes)
	}
	_, err = disk(sb, 1<<30)
	if e := wantCode(t, err, CodeInvalid); !strings.Contains(e.Message, "cannot get smaller") {
		t.Errorf("message %q", e.Message)
	}
}

// TestUpdateDiskOldDriver checks a driver with a disk device that cannot
// grow.
func TestUpdateDiskOldDriver(t *testing.T) {
	vm := newHostVM()
	te := newTestEnv(t, withVM(vm))
	sb := te.create(CreateRequest{Agent: "shell", Backend: vm.name, Workspace: workspaceDir(t, "vm"), Resources: backend.Resources{DiskBytes: 1 << 30}})
	_, err := te.m.Update(bg, sb.ID, UpdateRequest{Resources: backend.Resources{DiskBytes: 2 << 30}})
	wantCode(t, err, CodeNotImplemented)
}

// TestUpdateMounts checks the changes of the extra mounts.
func TestUpdateMounts(t *testing.T) {
	te := newTestEnv(t)
	ws, a, b := workspaceDir(t, "app"), workspaceDir(t, "a"), gitRepo(t, "b")
	sb := te.create(CreateRequest{Agent: "shell", Workspace: ws, Mounts: []backend.Mount{{Source: a, Destination: "/mnt/a", ReadOnly: true}}})
	update := func(req UpdateRequest) *Sandbox {
		t.Helper()
		got, err := te.m.Update(bg, sb.ID, req)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	refuse := func(req UpdateRequest, want string) {
		t.Helper()
		before := te.get(sb.ID)
		_, err := te.m.Update(bg, sb.ID, req)
		if e := wantCode(t, err, CodeInvalid); !strings.Contains(e.Message, want) {
			t.Errorf("got %q, want %q", e.Message, want)
		}
		if after := te.get(sb.ID); !reflect.DeepEqual(after.Mounts, before.Mounts) || !reflect.DeepEqual(after.Shadows, before.Shadows) {
			t.Errorf("a refused update changed the sandbox")
		}
	}
	// The Git folder of a new writable mount gets the guard.
	got := update(UpdateRequest{AddMounts: []backend.Mount{{Source: b, Destination: "/mnt/b"}}})
	if len(got.Mounts) != 3 || !slices.Contains(got.GitDirs, filepath.Join(b, ".git")) {
		t.Fatalf("mounts %+v, Git folders %q", got.Mounts, got.GitDirs)
	}
	// A mount at the same guest path replaces the mount.
	got = update(UpdateRequest{AddMounts: []backend.Mount{{Source: a, Destination: "/mnt/a"}}})
	if len(got.Mounts) != 3 || got.Mounts[1] != (backend.Mount{Source: a, Destination: "/mnt/a"}) {
		t.Fatalf("mounts %+v", got.Mounts)
	}
	got = update(UpdateRequest{RemoveMounts: []string{"/mnt/b/"}})
	if len(got.Mounts) != 2 || slices.Contains(got.GitDirs, filepath.Join(b, ".git")) {
		t.Fatalf("mounts %+v, Git folders %q", got.Mounts, got.GitDirs)
	}
	refuse(UpdateRequest{RemoveMounts: []string{ws}}, "is part of the workspace")
	refuse(UpdateRequest{RemoveMounts: []string{"/none"}}, "has no mount at \"/none\"")
	refuse(UpdateRequest{AddMounts: []backend.Mount{{Source: a, Destination: ws}}}, "another mount has the guest path")
	refuse(UpdateRequest{AddMounts: []backend.Mount{{Source: a, Destination: "/x"}, {Source: b, Destination: "/x"}}}, "another mount has the guest path")
	refuse(UpdateRequest{AddMounts: []backend.Mount{{Source: "/etc/none-here", Destination: "/x"}}}, "")
	refuse(UpdateRequest{RemoveShadows: []string{"dist"}}, "has no shadow folder")
	refuse(UpdateRequest{AddShadows: []string{"../out"}}, "")
	refuse(UpdateRequest{RemoveEnv: []string{"NONE"}}, "no environment variable")
	refuse(UpdateRequest{Env: map[string]string{"A B": "1"}}, "")
	refuse(UpdateRequest{Resources: backend.Resources{CPUs: -1}}, "")
}

// TestUpdateShadowFolders checks that a shadow folder never gets the data of
// another one.
func TestUpdateShadowFolders(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "app"), Shadows: []string{"a", "b"}})
	folders := func() map[string]string {
		te.mustOp(te.m.Restart(bg, sb.ID, time.Second))
		out := map[string]string{}
		for _, s := range te.drv.spec(sb.ID).Shadows {
			out[filepath.Base(s.GuestPath)] = filepath.Base(s.HostDir)
		}
		return out
	}
	step := func(add, remove []string, want map[string]string) {
		t.Helper()
		if _, err := te.m.Update(bg, sb.ID, UpdateRequest{AddShadows: add, RemoveShadows: remove}); err != nil {
			t.Fatal(err)
		}
		if got := folders(); !maps.Equal(got, want) {
			t.Errorf("folders %v, want %v", got, want)
		}
	}
	step(nil, []string{"a"}, map[string]string{"b": "1"})
	step([]string{"0"}, nil, map[string]string{"0": "2", "b": "1"})
	// The old folder comes back with its data.
	step([]string{"a"}, nil, map[string]string{"0": "2", "a": "0", "b": "1"})
}

// TestUpdateRefused checks the sandboxes and the states that Update refuses.
// An update whose write of the state file fails, for example because the disk
// is full, changes nothing: the next daemon would not know the settings.
func TestUpdateWriteFails(t *testing.T) {
	var full atomic.Bool
	te := newTestEnv(t, func(te *testEnv, _ *Options) {
		te.stateWrite = func(file string, data []byte) error {
			if full.Load() {
				return errors.New("no space left on device")
			}
			return writeFileAtomic(file, data)
		}
	})
	for _, runs := range []bool{false, true} {
		sb := te.create(CreateRequest{Agent: "shell", Name: fmt.Sprintf("box-%v", runs), Env: map[string]string{"A": "1"}, Start: runs})
		if _, err := te.m.Update(bg, sb.ID, UpdateRequest{Env: map[string]string{"B": "1"}}); err != nil {
			t.Fatal(err)
		}
		old := te.get(sb.ID)
		idle, keep, remove := time.Hour, RestartUnlessStopped, false
		req := UpdateRequest{Resources: backend.Resources{MemoryBytes: 300 * mib, DiskBytes: 2 << 30}, Env: map[string]string{"A": "2"},
			IdleTimeout: &idle, RestartPolicy: &keep, AutoRemove: &remove}
		full.Store(true)
		_, err := te.m.Update(bg, sb.ID, req)
		full.Store(false)
		if e := wantCode(t, err, CodeInternal); !strings.Contains(e.Message, "no space left on device") || !strings.Contains(e.Hint, "Free some disk space") {
			t.Errorf("%s: error %+v", sb.Name, e)
		}
		got := te.get(sb.ID)
		if !reflect.DeepEqual(got.currentSettings(), old.currentSettings()) || !reflect.DeepEqual(got.Pending, old.Pending) ||
			got.IdleTimeout != 0 || got.RestartPolicy != "" {
			t.Errorf("%s: the update that failed left %+v, pending %+v", sb.Name, got, got.Pending)
		}
		if _, err := te.m.Update(bg, sb.ID, req); err != nil {
			t.Errorf("%s: with free space: %v", sb.Name, err)
		}
	}
}

// An update of a sandbox whose driver plug-in does not run: the guest can
// still run with the old settings, so the new ones wait.
func TestUpdatePluginDown(t *testing.T) {
	te := newTestEnv(t, func(te *testEnv, o *Options) {
		o.Drivers = map[string]backend.Driver{"gvisor": te.drv, "gvplug": te.drv}
	})
	sb := te.create(CreateRequest{Agent: "shell", Backend: "gvplug", Env: map[string]string{"A": "1"}, Start: true})
	for _, d := range []backend.Driver{downDriver{te.drv}, nil} {
		te.m.Close()
		o := te.options()
		o.Drivers = map[string]backend.Driver{"gvisor": te.drv}
		if d != nil {
			o.Drivers["gvplug"] = d
		}
		te.open(o)
		got, err := te.m.Update(bg, sb.ID, UpdateRequest{Env: map[string]string{"A": "2"}})
		if err != nil {
			t.Fatal(err)
		}
		if got.State != StateError || got.Env["A"] != "1" || got.Pending == nil {
			t.Errorf("with the plug-in down: %s, environment %v, pending %+v", got.State, got.Env, got.Pending)
		}
	}
	te.m.Close()
	o := te.options()
	o.Drivers = map[string]backend.Driver{"gvisor": te.drv, "gvplug": te.drv}
	te.open(o)
	if got := te.get(sb.ID); got.State != StateRunning || got.Env["A"] != "1" || got.Pending == nil {
		t.Errorf("the sandbox runs again: %s, environment %v, pending %+v", got.State, got.Env, got.Pending)
	}
	te.mustOp(te.m.Restart(bg, sb.ID, 0))
	if got := te.get(sb.ID); got.Env["A"] != "2" || got.Pending != nil || te.drv.spec(sb.ID).Guest.Env["A"] != "2" {
		t.Errorf("after the restart: environment %v, pending %+v", got.Env, got.Pending)
	}
}

func TestUpdateRefused(t *testing.T) {
	te := newTestEnv(t)
	_, err := te.m.Update(bg, "none", UpdateRequest{})
	wantCode(t, err, CodeNotFound)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "app")})
	e, _ := te.mi.lookup(sb.ID)
	te.mi.mu.Lock()
	e.sb.State = StateRemoving
	te.mi.mu.Unlock()
	_, err = te.m.Update(bg, sb.ID, UpdateRequest{})
	wantCode(t, err, CodeConflict)
	te.mi.mu.Lock()
	e.sb.State = StateStopped
	te.mi.mu.Unlock()
}

// TestBaseMounts checks the mounts of the workspace in the state file of an
// older daemon.
func TestBaseMounts(t *testing.T) {
	ws := backend.Mount{Source: "/w", Destination: "/w"}
	main := backend.Mount{Source: "/main/.git", Destination: "/main/.git"}
	extra := backend.Mount{Source: "/x", Destination: "/x"}
	for _, tc := range []struct {
		name string
		sb   Sandbox
		want int
	}{
		{"new", Sandbox{Mode: ModeDirect, BaseMounts: 2, Mounts: []backend.Mount{ws, extra}}, 2},
		{"no mounts", Sandbox{Mode: ModeDirect}, 0},
		{"no workspace", Sandbox{Mode: ModeMountless, Mounts: []backend.Mount{extra}}, 0},
		{"old", Sandbox{Mode: ModeDirect, Mounts: []backend.Mount{ws, extra}}, 1},
		{"old worktree", Sandbox{Mode: ModeDirect, Mounts: []backend.Mount{ws, main, extra}, GitDirs: []string{"/main/.git"}}, 2},
	} {
		if got := baseMounts(&tc.sb); got != tc.want {
			t.Errorf("%s: %d, want %d", tc.name, got, tc.want)
		}
	}
}

// TestSettingsState checks the settings in the state file.
func TestSettingsState(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Workspace: workspaceDir(t, "app"), IdleTimeout: time.Hour, RestartPolicy: RestartUnlessStopped, Start: true})
	if _, err := te.m.Update(bg, sb.ID, UpdateRequest{Env: map[string]string{"A": "1"}}); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(te.paths.SandboxDataDir(sb.ID), stateFileName)
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	change := func(f func(m map[string]any)) (*Sandbox, error) {
		var m map[string]any
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatal(err)
		}
		s, _ := m["sandbox"].(map[string]any)
		if s == nil {
			s = m
		}
		f(s)
		out, _ := json.Marshal(m)
		got, _, err := parseState(out, sb.ID)
		return got, err
	}
	got, err := change(func(map[string]any) {})
	if err != nil || got.Pending == nil || got.IdleTimeout != time.Hour || got.RestartPolicy != RestartUnlessStopped || !got.KeepRunning {
		t.Fatalf("%v, %+v", err, got)
	}
	if _, err := change(func(m map[string]any) {
		m["pending"].(map[string]any)["mounts"] = []any{map[string]any{"source": "x", "destination": "/x"}}
	}); err == nil {
		t.Error("no error for a relative mount in the settings for the next start")
	}
	got, err = change(func(m map[string]any) { m["idle_timeout"], m["restart_policy"] = 5, "always" })
	if err != nil || got.IdleTimeout != 0 || got.RestartPolicy != "" {
		t.Errorf("bad lifecycle settings: %v, %+v", err, got)
	}
}

// TestMoveShadowDirs checks that a disk image keeps the data of each shadow
// folder in a move to another workspace.
func TestMoveShadowDirs(t *testing.T) {
	src := move.Sandbox{Workdir: "/a", Shadows: []string{"/a/0", "/a/b"}, ShadowDirs: []string{"/a/gone", "/a/b", "/a/0"}}
	if xerr := checkMovedShadowDirs(src); xerr != nil {
		t.Fatal(xerr)
	}
	mv := &moveCreate{shadowDirs: []string{"gone", "b", "/x/0", "0"}}
	sb := &Sandbox{Workspace: "/w", Shadows: []string{"/w/0", "/w/b"}}
	mv.moveShadowDirs(sb)
	if want := []string{"/w/gone", "/w/b", "/x/0", "/w/0"}; !slices.Equal(sb.ShadowDirs, want) {
		t.Errorf("folders %q, want %q", sb.ShadowDirs, want)
	}
	if err := sb.currentSettings().check(); err != nil {
		t.Error(err)
	}
	for _, bad := range [][]string{{"/a/0"}, {"/a/0", "/a/b", "/a/b"}, {"/a/0", "/a/b", "x"}, {"/a/0", "/a/b", "/a/../c"}} {
		src.ShadowDirs = bad
		if checkMovedShadowDirs(src) == nil {
			t.Errorf("%q: no error", bad)
		}
	}
	var none *moveCreate
	none.moveShadowDirs(sb)
}

// TestUpdateLabels checks that an update changes the labels at once, also of
// a sandbox that runs, and that it keeps the other labels.
func TestUpdateLabels(t *testing.T) {
	te := newTestEnv(t)
	sb := te.create(CreateRequest{Agent: "shell", Mode: ModeMountless, Labels: map[string]string{"a": "1", "b": "2"}, Start: true})
	got, err := te.m.Update(bg, sb.ID, UpdateRequest{Labels: map[string]string{"b": "3", "c": "4"}, RemoveLabels: []string{"a", "none"}})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"b": "3", "c": "4"}
	if !maps.Equal(got.Labels, want) || got.Pending != nil {
		t.Fatalf("labels %v with the pending settings %+v, want %v", got.Labels, got.Pending, want)
	}
	for _, bad := range []UpdateRequest{
		{Labels: map[string]string{"Bad": "1"}},
		{Labels: map[string]string{"x": "a\nb"}},
		{Labels: map[string]string{"b": "1"}, RemoveLabels: []string{"b"}},
		{Labels: map[string]string{LabelMCPParent: "x"}},
		{RemoveLabels: []string{LabelPersonal}},
	} {
		_, err := te.m.Update(bg, sb.ID, bad)
		wantCode(t, err, CodeInvalid)
	}
	if got := te.get(sb.ID); !maps.Equal(got.Labels, want) {
		t.Errorf("a refused update changed the labels: %v", got.Labels)
	}
}
