package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/internal/ownership"
)

func TestFixOwnership(t *testing.T) {
	h := newHarness(t)
	home, err := filepath.EvalSymlinks(h.env["HOME"])
	if err != nil {
		t.Fatal(err)
	}
	ws := filepath.Join(home, "src", "my app")
	for _, d := range []string{ws, filepath.Join(home, ".local", "share", "containers", "storage"), filepath.Join(h.paths.DataDir, "sandboxes")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	h.wd = ws
	type call struct {
		paths []string
		o     ownership.Options
	}
	var calls []call
	dry := ownership.Report{Given: 2, Root: 2, GivenPaths: []string{ws + "/a\x1b[2J"}}
	done := ownership.Report{Given: 2, Root: 2, GivenPaths: []string{ws + "/a"}}
	var fail error
	h.giveBack = func(_ context.Context, paths []string, o ownership.Options) (ownership.Report, error) {
		calls = append(calls, call{paths, o})
		if o.DryRun {
			return dry, fail
		}
		return done, fail
	}
	changed := func() bool {
		n := len(calls)
		c := calls[n-1]
		calls = nil
		return !c.o.DryRun
	}

	// The files of root need no question.
	h.mustRun(0, "fix-ownership")
	if out := h.out(); !strings.Contains(out, "2 files in "+ws+" changed the owner to you") {
		t.Errorf("output %q", out)
	}
	if len(calls) != 2 || calls[0].paths[0] != ws || !changed() {
		t.Error("no change")
	}
	h.mustRun(0, "fix-ownership", "--dry-run", ".")
	if out := h.out(); !strings.Contains(out, "2 files in "+ws+" would change") || strings.Contains(out, "\x1b") || changed() {
		t.Errorf("output %q", out)
	}

	// The files of a database in a container need one.
	dry.Other, dry.OtherPaths = 5, []string{ws + "/pgdata"}
	done.Given = 7
	h.mustRun(exitSandpit, "fix-ownership", ws)
	if e := h.errs(); !strings.Contains(e, "5 files in "+ws+" are of another user of a sandbox or a container, for example "+ws+"/pgdata") ||
		!strings.Contains(e, "sandpit fix-ownership --yes "+shellQuoted(ws)) || changed() {
		t.Errorf("error %q", e)
	}
	h.mustRun(0, "fix-ownership", "--yes", ws, "--format", "json")
	var res ownershipResult
	if err := json.Unmarshal([]byte(h.out()), &res); err != nil || res.Files != 7 || res.DryRun || !changed() {
		t.Errorf("result %+v %v", res, err)
	}

	// A file that stays gives an error with the command for root.
	done.Failed, done.FailedPaths, done.Error = 1, []string{ws + "/group"}, "operation not permitted"
	h.mustRun(125, "fix-ownership", "--yes")
	if e := h.errs(); !strings.Contains(e, "cannot change the owner of 1 file, for example "+ws+"/group") || !strings.Contains(e, "sudo chown -hR") {
		t.Errorf("error %q", e)
	}

	// The storage of Podman and of Sandpit keeps its owners.
	calls = nil
	for _, p := range []string{home, "/", filepath.Join(home, ".local"), filepath.Join(home, ".local/share/containers/storage"), h.paths.DataDir, filepath.Join(ws, "none")} {
		h.mustRun(125, "fix-ownership", "--yes", p)
	}
	if len(calls) != 0 {
		t.Errorf("calls %+v", calls)
	}
	// A system with no such files.
	fail = ownership.ErrUnsupported
	h.mustRun(0, "fix-ownership")
	if e := h.errs(); !strings.Contains(e, "There is nothing to do") {
		t.Errorf("output %q", e)
	}
	h.env["SANDPIT_HOST"] = "ssh://box"
	h.mustRun(125, "fix-ownership")
	if e := h.errs(); !strings.Contains(e, "only on this computer") {
		t.Errorf("error %q", e)
	}
}
