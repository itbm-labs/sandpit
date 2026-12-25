package cli

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/itbm-labs/sandpit/pkg/api"
)

func TestSystemProfile(t *testing.T) {
	h := newHarness(t)
	read := func(file, want string) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(h.wd, file))
		if err != nil || string(b) != want {
			t.Errorf("%s = %q, %v; want %q", file, b, err, want)
		}
	}
	h.mustRun(0, "system", "profile")
	files, _ := filepath.Glob(filepath.Join(h.wd, "sandpit-cpu-*.pprof"))
	if len(files) != 1 {
		t.Fatalf("files = %v", files)
	}
	read(filepath.Base(files[0]), "profile cpu 30")
	if !strings.Contains(h.out(), "Wrote the cpu profile of the daemon to "+files[0]) || !strings.Contains(h.errs(), "for 30 seconds") {
		t.Errorf("stdout = %q, stderr = %q", h.out(), h.errs())
	}
	h.mustRun(0, "system", "profile", "cpu", "--seconds", "5", "-o", "c.pprof")
	read("c.pprof", "profile cpu 5")
	if fi, err := os.Stat(filepath.Join(h.wd, "c.pprof")); err != nil || fi.Mode().Perm()&0o077 != 0 && os.PathSeparator == '/' {
		t.Errorf("mode %v, %v", fi.Mode(), err)
	}
	h.mustRun(0, "--format", "json", "system", "profile", "heap", "-o", "h.pprof")
	var j profileJSON
	if err := json.Unmarshal([]byte(h.out()), &j); err != nil || j != (profileJSON{File: filepath.Join(h.wd, "h.pprof"), Kind: "heap", Bytes: 15}) {
		t.Errorf("json = %q, %v", h.out(), err)
	}
	read("h.pprof", "profile heap 30")
	h.mustRun(0, "system", "profile", "goroutine", "-o", "-")
	if h.out() != "profile goroutine 30" {
		t.Errorf("stdout = %q", h.out())
	}

	// The command never writes over a file.
	if code := h.run("system", "profile", "heap", "-o", "c.pprof"); code != exitSandpit || !strings.Contains(h.errs(), "exists") {
		t.Errorf("a file that exists: %d %q", code, h.errs())
	}
	read("c.pprof", "profile cpu 5")
	h.term.isTerm = true
	if code := h.run("system", "profile", "heap", "-o", "-"); code != exitSandpit || !strings.Contains(h.errs(), "does not write it to a terminal") {
		t.Errorf("a terminal: %d %q", code, h.errs())
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"block"}, "is not valid: use cpu, heap, goroutine"},
		{[]string{"cpu", "heap"}, "takes one kind"},
		{[]string{"--seconds", "0"}, "--seconds must be 1 to 120"},
		{[]string{"--seconds", "121"}, "--seconds must be 1 to 120"},
		{[]string{"heap", "--seconds", "5"}, "--seconds works only with a cpu profile"},
	} {
		if code := h.run(append([]string{"system", "profile"}, tc.args...)...); code != 125 || !strings.Contains(h.errs(), tc.want) {
			t.Errorf("%v: %d %q, want %q", tc.args, code, h.errs(), tc.want)
		}
	}
}

// TestSystemProfileFails checks that a profile that fails leaves no file, and
// that the error for a daemon of an earlier version tells what to do.
func TestSystemProfileFails(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		status           int
	}{
		{"old daemon", "404 page not found", "the daemon is older than this CLI and cannot record a profile", http.StatusNotFound},
		{"remote", `{"code":"forbidden","message":"a profile of the daemon is available only on its local socket"}`, "only on its local socket", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := rawDaemon(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(tc.body, "{") {
					w.Header().Set("Content-Type", "application/json")
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			h := newHarness(t)
			a := newApp(h.deps())
			cmd := a.systemProfileCmd()
			cmd.SetContext(t.Context())
			file := filepath.Join(h.wd, "p.pprof")
			_, err := a.profileFile(cmd, c, string(api.ProfileHeap), 30, file)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
			if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the file stays: %v", err)
			}
		})
	}
}
