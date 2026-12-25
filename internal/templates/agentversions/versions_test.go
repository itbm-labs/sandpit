package agentversions

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/templates/agentlayer"
	"github.com/itbm-labs/sandpit/internal/templates/agentversions/versionstest"
	officialtemplates "github.com/itbm-labs/sandpit/templates"
)

const testBase = "example.com/base:1"

func ref(t *testing.T, tp officialtemplates.Template) string {
	t.Helper()
	r, err := tp.Ref(testBase)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// open returns the versions with the record of the file path. log gets the
// warnings.
func open(reg *versionstest.Registry, path string) (*Versions, *bytes.Buffer) {
	var log bytes.Buffer
	return Open(path, NewSource(agentlayer.New(reg)), slog.New(slog.NewTextHandler(&log, nil))), &log
}

// The record keeps the checksums of a version, so that a later use needs no
// request and gives the same template.
func TestVersions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "agent-versions.json")
	reg := versionstest.New(t)
	tp := template(t, "claude-code")
	reg.Add(tp, "99.1.2")
	reg.SetLatest(tp, "99.1.2")
	v, log := open(reg, path)
	now := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	v.now = func() time.Time { return now }
	if got, at := v.Known(tp); got != "" || !at.IsZero() {
		t.Errorf("Known() = %q, %s before the first check", got, at)
	}
	if got, err := v.Latest(t.Context(), tp); err != nil || got != "99.1.2" {
		t.Fatalf("Latest() = %q, %v", got, err)
	}
	if _, ok := v.Recorded(tp, "99.1.2"); ok {
		t.Error("a version with no checksums is in the record")
	}
	first, err := v.Template(t.Context(), tp, "99.1.2")
	if err != nil {
		t.Fatal(err)
	}
	if r, err := first.Release(); err != nil || r.Version != "99.1.2" || ref(t, first) == ref(t, tp) {
		t.Fatalf("release %v, %v, name %s", r, err, ref(t, first))
	}
	// A file of Windows has no mode.
	if fi, err := os.Stat(path); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 || !fi.Mode().IsRegular() {
		t.Fatalf("file %v, %v", fi, err)
	}

	// A new start of the daemon, with no answer of the vendor.
	reg.Requests()
	v, log2 := open(versionstest.New(t), path)
	if got, at := v.Known(tp); got != "99.1.2" || !at.Equal(now) {
		t.Errorf("Known() = %q, %s", got, at)
	}
	again, err := v.Template(t.Context(), tp, "99.1.2")
	if err != nil || ref(t, again) != ref(t, first) {
		t.Errorf("after a new start: %v, %s, want %s", err, ref(t, again), ref(t, first))
	}
	all := v.All(tp)
	if len(all) != 2 || ref(t, all[0]) != ref(t, tp) || ref(t, all[1]) != ref(t, first) {
		t.Errorf("All() has %d templates", len(all))
	}
	if s := log.String() + log2.String(); s != "" {
		t.Errorf("log %q", s)
	}
	if other := v.All(template(t, "codex")); len(other) != 1 {
		t.Errorf("codex has %d versions", len(other))
	}
}

// The pinned version needs no request. The record keeps it for a later
// Sandpit version, which has another pinned version.
func TestVersionsPinned(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v.json")
	reg := versionstest.New(t)
	v, _ := open(reg, path)
	for _, tp := range officialtemplates.All() {
		r, err := tp.Release()
		if err != nil {
			t.Fatal(err)
		}
		got, err := v.Template(t.Context(), tp, r.Version)
		if err != nil || ref(t, got) != ref(t, tp) {
			t.Errorf("%s: %v", tp.Name, err)
		}
		v, _ := open(reg, path)
		if kept, ok := v.release(tp, r.Version); !ok || !maps.Equal(kept.Args, r.Args) {
			t.Errorf("%s: the record has %v, %v", tp.Name, kept, ok)
		}
	}
	if got := reg.Requests(); len(got) != 0 {
		t.Errorf("requests %q", got)
	}
}

// A version keeps the checksums of its first use.
func TestVersionsFirstValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v.json")
	reg := versionstest.New(t)
	tp := template(t, "opencode")
	r := reg.Add(tp, "99.1.2")
	v, _ := open(reg, path)
	if err := v.record(tp, r); err != nil {
		t.Fatal(err)
	}
	other := officialtemplates.Release{Version: r.Version, Args: maps.Clone(r.Args)}
	other.Args["OPENCODE_INTEGRITY"] = "sha512-" + strings.Repeat("A", 86) + "=="
	wantReason(t, v.record(tp, other), ReasonChanged, "opencode 99.1.2")
	if kept, _ := v.release(tp, "99.1.2"); !maps.Equal(kept.Args, r.Args) {
		t.Errorf("the record changed: %v", kept)
	}
}

func TestVersionsSameTime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v.json")
	reg := versionstest.New(t)
	v, log := open(reg, path)
	var wg sync.WaitGroup
	for _, tp := range officialtemplates.All() {
		if tp.Fixed {
			continue
		}
		version := newVersion(t, tp)
		reg.Add(tp, version)
		reg.SetLatest(tp, version)
		for range 3 {
			wg.Go(func() {
				if _, err := v.Latest(t.Context(), tp); err != nil {
					t.Error(err)
				}
				if _, err := v.Template(t.Context(), tp, version); err != nil {
					t.Error(err)
				}
				v.Known(tp)
				v.All(tp)
			})
		}
	}
	wg.Wait()
	v, _ = open(reg, path)
	for _, tp := range officialtemplates.All() {
		want := 2
		if tp.Fixed {
			want = 1
		}
		if n := len(v.All(tp)); n != want {
			t.Errorf("%s: %d versions", tp.Name, n)
		}
	}
	if log.Len() != 0 {
		t.Errorf("log %q", log)
	}
}

// The record keeps the last releases only.
func TestVersionsLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v.json")
	reg := versionstest.New(t)
	tp := template(t, "kiro")
	v, _ := open(reg, path)
	for i := range maxReleases + 2 {
		if err := v.record(tp, reg.Add(tp, fmt.Sprintf("99.0.%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	v, _ = open(reg, path)
	if n := len(v.All(tp)); n != maxReleases+1 {
		t.Errorf("%d versions, want %d", n, maxReleases+1)
	}
	if _, ok := v.Recorded(tp, "99.0.1"); ok {
		t.Error("the record has the version 99.0.1")
	}
	if _, ok := v.Recorded(tp, "99.0.2"); !ok {
		t.Error("the record does not have the version 99.0.2")
	}
}

// A release of an older Sandpit version can have other build arguments.
// Sandpit then gets the version again.
func TestVersionsOldRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v.json")
	reg := versionstest.New(t)
	tp := template(t, "kiro")
	want := reg.Add(tp, "99.1.2")
	old := recordFile{Version: recordVersion, Agents: map[string]*agentRecord{
		"kiro":  {Latest: "99.1.2\n", CheckedAt: time.Now(), Releases: []recordedRelease{{Release: officialtemplates.Release{Version: "99.1.2", Args: map[string]string{"OLD": "x"}}}}},
		"other": {Latest: "1.0.0"},
		"codex": nil,
	}}
	b, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	v, log := open(reg, path)
	if got, _ := v.Known(tp); got != "" {
		t.Errorf("Known() = %q", got)
	}
	if n := len(v.All(tp)); n != 1 {
		t.Errorf("%d versions", n)
	}
	if _, err := v.Template(t.Context(), tp, "99.1.2"); err != nil {
		t.Fatal(err)
	}
	if r, _ := v.release(tp, "99.1.2"); !reflect.DeepEqual(r, want) || len(v.agents["kiro"].Releases) != 1 {
		t.Errorf("release %v", r)
	}
	if log.Len() != 0 {
		t.Errorf("log %q", log)
	}
}

func TestVersionsBadFile(t *testing.T) {
	for name, text := range map[string]string{
		"empty":         "",
		"no JSON":       "x",
		"a new version": `{"version":2,"agents":{}}`,
		"two values":    `{"version":1}{"version":1}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "v.json")
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
			reg := versionstest.New(t)
			tp := template(t, "kiro")
			reg.Add(tp, "99.1.2")
			v, log := open(reg, path)
			if !strings.Contains(log.String(), "is not valid") {
				t.Errorf("log %q", log)
			}
			if b, err := os.ReadFile(path + ".bad"); err != nil || string(b) != text {
				t.Errorf("the old file: %q, %v", b, err)
			}
			if _, err := v.Template(t.Context(), tp, "99.1.2"); err != nil {
				t.Error(err)
			}
			if _, err := readRecord(path); err != nil {
				t.Error(err)
			}
		})
	}
}

// Sandpit does not use a new version when it cannot record its checksums.
func TestVersionsNoWrite(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	reg := versionstest.New(t)
	tp := template(t, "kiro")
	reg.Add(tp, "99.1.2")
	reg.SetLatest(tp, "99.1.2")
	var log bytes.Buffer
	v := &Versions{src: NewSource(agentlayer.New(reg)), path: filepath.Join(dir, "file", "v.json"), log: slog.New(slog.NewTextHandler(&log, nil)), now: time.Now, agents: map[string]*agentRecord{}}
	if _, err := v.Template(t.Context(), tp, "99.1.2"); err == nil || !strings.Contains(err.Error(), "cannot record the version 99.1.2 of kiro") {
		t.Errorf("error %v", err)
	}
	if len(v.All(tp)) != 1 {
		t.Error("the version is in the record")
	}
	// The newest version and the pinned version work.
	if got, err := v.Latest(t.Context(), tp); err != nil || got != "99.1.2" {
		t.Errorf("Latest() = %q, %v", got, err)
	}
	r, _ := tp.Release()
	if _, err := v.Template(t.Context(), tp, r.Version); err != nil {
		t.Error(err)
	}
	if !strings.Contains(log.String(), "cannot write the record") {
		t.Errorf("log %q", log.String())
	}
	if _, err := os.Stat(v.path); err == nil || os.IsPermission(err) && err != fs.ErrPermission {
		t.Errorf("stat: %v", err)
	}
}
