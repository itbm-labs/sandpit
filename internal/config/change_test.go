package config

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestChangeFile checks a change of more than one key in one step.
func TestChangeFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.yaml")
	const old = `# Mine.
docker: false # no Docker here
approvals: # ask me
  enabled: true
  timeout: 1m
backend: gvisor
`
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func() string {
		t.Helper()
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	write(old)
	missing, err := ChangeFile(p, []KeyValues{
		{mustKey(t, "docker"), []string{"on"}},
		{mustKey(t, "approvals.timeout"), []string{"2m"}},
		{mustKey(t, "hooks.start"), []string{absPath("/bin/a"), absPath("/bin/b")}},
	}, []string{"approvals", "backend", "remote.ssh", "agents.claude"})
	if err != nil || !slices.Equal(missing, []string{"remote.ssh", "agents.claude"}) {
		t.Fatalf("missing %v, %v", missing, err)
	}
	// The group goes first, and then the new value makes it again.
	want := `# Mine.
docker: true # no Docker here
approvals:
  timeout: 2m
hooks:
  start:
    - ` + absPath("/bin/a") + `
    - ` + absPath("/bin/b") + `
`
	if got := read(); !strings.Contains(got, "ask me") || strings.Replace(got, "# ask me\n", "", 1) != want {
		t.Errorf("the file is:\n%s\nwant:\n%s", got, want)
	}

	// One bad value: no key changes.
	write(old)
	var ve *ValueError
	for _, set := range [][]KeyValues{
		{{mustKey(t, "docker"), []string{"on"}}, {mustKey(t, "approvals.timeout"), []string{"soon"}}},
		{{mustKey(t, "docker"), []string{"on"}}, {mustKey(t, "backend"), []string{"nope"}}},
	} {
		if _, err := ChangeFile(p, set, nil); !errors.As(err, &ve) {
			t.Errorf("error %v, want a ValueError", err)
		}
	}
	var ke *KeyError
	if _, err := ChangeFile(p, nil, []string{"docker", "nope"}); !errors.As(err, &ke) {
		t.Errorf("error %v, want a KeyError", err)
	}
	if got := read(); got != old {
		t.Errorf("an error changed the file:\n%s", got)
	}

	// Nothing to remove: the file stays, with its time.
	before, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if missing, err := ChangeFile(p, nil, []string{"mcp"}); err != nil || !slices.Equal(missing, []string{"mcp"}) {
		t.Errorf("missing %v, %v", missing, err)
	}
	after, err := os.Stat(p)
	if err != nil || !os.SameFile(before, after) {
		t.Errorf("a change of nothing wrote the file: %v", err)
	}
	none := filepath.Join(t.TempDir(), "settings.yaml")
	if missing, err := ChangeFile(none, nil, []string{"docker"}); err != nil || len(missing) != 1 {
		t.Errorf("missing %v, %v", missing, err)
	}
	if _, err := os.Stat(none); !os.IsNotExist(err) {
		t.Errorf("a change of nothing made the file: %v", err)
	}
}

// TestLiveChange checks that the settings in use follow the file, and that
// a change can correct the file.
func TestLiveChange(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.yaml")
	l, err := NewLive(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.Change([]KeyValues{{mustKey(t, "docker"), []string{"false"}}}, nil); err != nil || l.Get().DockerEnabled() {
		t.Fatalf("docker %v, %v", l.Get().DockerEnabled(), err)
	}
	if err := os.WriteFile(p, []byte("docker: false\nbackend: nope\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if l.Reload() == nil {
		t.Fatal("the reload took a bad backend")
	}
	// Another key does not correct the file.
	var ve *ValueError
	if _, err := l.Change([]KeyValues{{mustKey(t, "docker"), []string{"true"}}}, nil); !errors.As(err, &ve) || !strings.Contains(err.Error(), "unknown backend") {
		t.Errorf("error %v", err)
	}
	if l.Get().DockerEnabled() {
		t.Error("an error changed the settings in use")
	}
	if missing, err := l.Change(nil, []string{"backend"}); err != nil || len(missing) != 0 || l.Get().Backend != Defaults().Backend {
		t.Errorf("backend %q, missing %v, %v", l.Get().Backend, missing, err)
	}
	// A file that is not YAML stays as it is.
	const broken = "docker: [\n"
	if err := os.WriteFile(p, []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}
	var fe *FileError
	if _, err := l.Change([]KeyValues{{mustKey(t, "docker"), []string{"true"}}}, nil); !errors.As(err, &fe) {
		t.Errorf("error %v, want a FileError", err)
	}
	if b, _ := os.ReadFile(p); string(b) != broken {
		t.Errorf("the file is %q", b)
	}
}

// TestHostOnlyKeys checks that each name in hostOnlyKeys is a key or a
// group, and that each key with a program or a file of the host is one of
// them: think about HostOnly for each new key.
func TestHostOnlyKeys(t *testing.T) {
	for _, name := range hostOnlyKeys {
		if _, err := keyOrGroup(name); err != nil {
			t.Error(err)
		}
	}
	var got []string
	for _, k := range Keys() {
		last := k.path[len(k.path)-1]
		for _, w := range []string{"path", "file", "socket", "dirs", "command", "flags", "env", "listen", "hook", "plugin"} {
			if (strings.Contains(last, w) || strings.Contains(k.path[0], w)) && !k.HostOnly && k.path[0] != "file_events" {
				got = append(got, k.Name)
				break
			}
		}
	}
	if len(got) > 0 {
		t.Errorf("a remote client can change %v", got)
	}
	if k := mustKey(t, "agents.claude"); k.HostOnly {
		t.Error("agents.claude is a host-only key")
	}
}
