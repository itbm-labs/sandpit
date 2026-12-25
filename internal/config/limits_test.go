package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// SetKey refuses a value with which no sandbox starts, or that the daemon
// does not use.
func TestSetKeyLimits(t *testing.T) {
	for _, c := range []struct {
		key, val string
		want     string // "" when SetKey accepts the value
	}{
		{"resources.memory", "5", "resources.memory must be 0, or from 256MiB to 1024TiB, not 5 (a number with no unit is a number of bytes; write for example 8GiB)"},
		{"resources.memory", "255MiB", "resources.memory must be 0, or from 256MiB to 1024TiB, not 255MiB"},
		{"resources.memory", "2000TiB", "resources.memory must be 0"},
		{"resources.memory", "256MiB", ""},
		{"resources.memory", "0", ""},
		{"resources.disk", "1", "resources.disk must be 0, or from 1GiB to 1024TiB, not 1 (a number"},
		{"resources.disk", "1GiB", ""},
		{"resources.cpus", "100000", "resources.cpus must be from 0 to "},
		{"resources.cpus", "2", ""},
		{"mcp.helper.resources.memory", "3", "mcp.helper.resources.memory must be 0, or from 64MiB"},
		{"mcp.helper.resources.memory", "64MiB", ""},
		{"mcp.helper.resources.disk", "3", "mcp.helper.resources.disk must be 0, or from 64MiB"},
		{"mcp.helper.resources.cpus", "100000", "mcp.helper.resources.cpus must be from 0 to "},
		{"approvals.timeout", "100h", "approvals.timeout must be from 1s to 24h, not 100h"},
		{"approvals.timeout", "0", "approvals.timeout must be from 1s to 24h, not 0s"},
		{"approvals.timeout", "500ms", "approvals.timeout must be from 1s to 24h, not 500ms"},
		{"approvals.timeout", "24h", ""},
		{"approvals.timeout", "1s", ""},
	} {
		p := writeSettings(t, "backend: auto\n")
		err := SetKey(p, mustKey(t, c.key), []string{c.val})
		if c.want == "" {
			if err != nil {
				t.Errorf("SetKey(%s, %s) = %v", c.key, c.val, err)
			}
			continue
		}
		if err == nil || !strings.HasPrefix(err.Error(), c.want) {
			t.Errorf("SetKey(%s, %s) = %v, want %q", c.key, c.val, err, c.want)
		}
		if got := readText(t, p); got != "backend: auto\n" {
			t.Errorf("SetKey(%s, %s) changed the file:\n%s", c.key, c.val, got)
		}
	}
	// A value that is in the file already does not stop another change, and
	// the command can correct it.
	p := writeSettings(t, "resources:\n  memory: 5\napprovals:\n  timeout: 100h\n")
	if err := SetKey(p, mustKey(t, "docker"), []string{"false"}); err != nil {
		t.Errorf("set another key: %v", err)
	}
	if err := SetKey(p, mustKey(t, "resources.memory"), []string{"4GiB"}); err != nil {
		t.Errorf("correct the value: %v", err)
	}
	if _, err := UnsetKey(p, "approvals"); err != nil {
		t.Errorf("remove the value: %v", err)
	}
	if s, err := Load(p); err != nil || len(s.LimitErrors()) != 0 {
		t.Errorf("%v, %v", s.LimitErrors(), err)
	}
}

func TestLimitErrors(t *testing.T) {
	if errs := Defaults().LimitErrors(); len(errs) != 0 {
		t.Errorf("the defaults: %v", errs)
	}
	// The daemon starts with a file that an older version accepted.
	s, err := Load(writeSettings(t, "resources: {memory: 5, disk: 2, cpus: 99999}\napprovals: {timeout: 100h}\nmcp: {helper: {resources: {memory: 1k}}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range s.LimitErrors() {
		key, _, _ := strings.Cut(e.Error(), " ")
		got = append(got, key)
	}
	if want := []string{"approvals.timeout", "resources.cpus", "resources.memory", "resources.disk", "mcp.helper.resources.memory"}; !slices.Equal(got, want) {
		t.Errorf("errors for %v, want %v", got, want)
	}
}

func TestApprovalWait(t *testing.T) {
	for in, want := range map[time.Duration]time.Duration{
		0: 30 * time.Second, time.Millisecond: time.Second, time.Minute: time.Minute, 100 * time.Hour: 24 * time.Hour,
	} {
		if got := (Approvals{Timeout: Duration(in)}).Wait(); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

func TestCheckChange(t *testing.T) {
	for _, c := range []struct{ old, data, want string }{
		{"", "resources: {memory: 4GiB}\n", ""},
		{"", "resources: {memory: 5}\n", "resources.memory must be 0"},
		{"resources: {memory: 5}\n", "resources: {memory: 5}\ndocker: true\n", ""},
		{"resources: {memory: 5}\n", "resources: {memory: 6}\n", "resources.memory must be 0"},
		{"resources: [", "resources: {memory: 5}\n", "resources.memory must be 0"},
		{"", "backend: nope\n", "unknown backend"},
		{"", "a: [", "yaml"},
	} {
		err := CheckChange([]byte(c.old), []byte(c.data))
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("CheckChange(%q, %q) = %v, want %q", c.old, c.data, err, c.want)
		}
	}
}

func TestCheckFileProblems(t *testing.T) {
	got, err := CheckFile([]byte("resources: {memory: 5}\nnetwork: {upstream_proxxy: x}\n"))
	if err != nil || len(got) != 2 || !strings.HasPrefix(got[0], "resources.memory must be") ||
		got[1] != `line 2 has the unknown key "network.upstream_proxxy", which has no effect. Did you mean "network.upstream_proxy"?` {
		t.Errorf("%q, %v", got, err)
	}
}

// Each of many writers at the same time keeps the changes of the others.
// They have a lock file each, as two processes have.
func TestSetKeyKeepsOtherChanges(t *testing.T) {
	p := writeSettings(t, "# Keep.\nbackend: auto\n")
	const n = 16
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			if i%4 == 0 {
				// As "settings edit" does.
				old, data := []byte(nil), []byte(nil)
				for errs[i] = ErrFileChanged; errors.Is(errs[i], ErrFileChanged); {
					old = []byte(readText(t, p))
					data = append(slices.Clone(old), fmt.Sprintf("x%d: 1\n", i)...)
					errs[i] = ReplaceFile(p, old, data)
				}
				return
			}
			errs[i] = SetKey(p, mustKey(t, fmt.Sprintf("agents.a%d", i)), []string{"reg/x:1"})
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	text := readText(t, p)
	for i := range n {
		want := fmt.Sprintf("a%d: reg/x:1", i)
		if i%4 == 0 {
			want = fmt.Sprintf("x%d: 1", i)
		}
		if !strings.Contains(text, want) {
			t.Errorf("the change %q is lost:\n%s", want, text)
		}
	}
}
