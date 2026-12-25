package cli

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
)

// The work for the names runs at the same time, but not for more than
// maxParallel names, and the output has the sequence of the names.
func TestEachParallel(t *testing.T) {
	var out, errOut bytes.Buffer
	a := newApp(Deps{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errOut, Terminal: &fakeTerm{}})
	var names []string
	for i := range 3 * maxParallel {
		names = append(names, fmt.Sprintf("x%02d", i))
	}
	var now, top atomic.Int32
	full := make(chan struct{})
	err := eachParallel(a, append(slices.Clone(names), "x00"), func(name string) (string, error) {
		n := now.Add(1)
		defer now.Add(-1)
		for {
			old := top.Load()
			if n <= old || top.CompareAndSwap(old, n) {
				break
			}
		}
		// The first names wait until maxParallel names run. The first of
		// them ends last.
		if name < names[maxParallel] {
			if n == maxParallel {
				close(full)
			}
			select {
			case <-full:
			case <-time.After(20 * time.Second):
				return "", errors.New("the names do not run at the same time")
			}
			if name == "x00" {
				time.Sleep(50 * time.Millisecond)
			}
		}
		a.infof("work %s", name)
		if name == "x01" {
			return "", &cmdError{msg: "no such luck", hint: "Try again."}
		}
		return name + "!", nil
	}, func(name, v string) {
		fmt.Fprintln(a.out, name, v)
	})
	var ee *exitError
	if !errors.As(err, &ee) || ee.code != exitSandpit {
		t.Errorf("error %v, want exit code 125", err)
	}
	if n := top.Load(); n != maxParallel {
		t.Errorf("%d names at the same time, want %d", n, maxParallel)
	}
	var want strings.Builder
	for _, n := range names {
		if n != "x01" {
			fmt.Fprintf(&want, "%s %s!\n", n, n)
		}
	}
	if out.String() != want.String() {
		t.Errorf("output:\n%s\nwant:\n%s", out.String(), want.String())
	}
	if n := strings.Count(errOut.String(), "work "); n != len(names) {
		t.Errorf("%d work lines, want %d", n, len(names))
	}
	if !strings.Contains(errOut.String(), "Error: x01: no such luck\nHint: Try again.\n") {
		t.Errorf("stderr = %q", errOut.String())
	}
	if a.out != &out || a.errOut != &errOut {
		t.Error("eachParallel did not put the writers back")
	}
	// With one name, the error comes back as it is.
	bad := errors.New("bad")
	if err := eachParallel(a, []string{"a", "a"}, func(string) (int, error) { return 0, bad }, func(string, int) {}); err != bad {
		t.Errorf("error %v, want %v", err, bad)
	}
}

func TestManyNames(t *testing.T) {
	h := newHarness(t)
	for _, n := range []string{"a", "b", "c"} {
		h.srv.AddSandbox(api.Sandbox{Name: n, Agent: "claude"})
	}
	// A script gets no progress line.
	h.mustRun(0, "stop", "c", "a", "b", "a")
	if h.out() != "c\na\nb\n" || strings.Contains(h.errs(), "Stopping") {
		t.Errorf("stop: output %q, stderr %q", h.out(), h.errs())
	}
	if n := len(h.srv.RequestsTo("POST", "/v1/sandboxes/a/stop")); n != 1 {
		t.Errorf("%d stop requests for a", n)
	}
	h.mustRun(125, "start", "a", "nope", "b")
	if h.out() != "a\nb\n" || !strings.Contains(h.errs(), "Error: nope: ") {
		t.Errorf("start: output %q, stderr %q", h.out(), h.errs())
	}
	h.term.isTerm = true
	h.mustRun(0, "stop", "a", "-t", "0")
	if !strings.HasPrefix(h.errs(), "Stopping a...\n") {
		t.Errorf("stderr = %q", h.errs())
	}
	if q := h.srv.RequestsTo("POST", "/v1/sandboxes/a/stop")[1].Query; q != "timeout=0" {
		t.Errorf("stop query = %q", q)
	}
	h.mustRun(0, "stop", "a", "b", "--quiet")
	if h.errs() != "" {
		t.Errorf("stderr = %q", h.errs())
	}
	h.mustRun(0, "rm", "-f", "c", "b", "a")
	if h.out() != "c\nb\na\n" || !strings.HasPrefix(h.errs(), "Removing 3 sandboxes...\n") {
		t.Errorf("rm: output %q, stderr %q", h.out(), h.errs())
	}
}
