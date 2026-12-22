//go:build e2e

package e2e

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// kitTCKTimeout is the longest run of one suite when the test has no
// deadline. The runtime suite builds each fixture kit of the suite in a
// builder sandbox, so it takes hours.
const kitTCKTimeout = 10 * time.Hour

// TestKitTCK runs the conformance suites of the Kit Specification with
// scripts/kit-tck.sh against a daemon of the harness:
//
//   - runtime: "kit-tck runtime" with the adapter of test/kittck/adapter.
//     The test passes when each failed check has a waiver in
//     test/kittck/adapter/waivers.txt.
//   - validate: "kit-tck validate" on kits that "sandpit kit build
//     --layout" makes.
//
// The suites need the network: the builder sandboxes pull the kit
// frontend and the base images of the kits, and the checks of
// network-policy@1 reach example.com. The run takes hours, so the test
// runs only with SANDPIT_E2E_KIT_TCK=1 (make kit-tck and make
// kit-tck-validate set it). SANDPIT_E2E_KIT_TCK_OUT keeps the reports and
// the binaries in that folder. The variables of scripts/kit-tck.sh
// (KIT_TCK_VERSION, KIT_TCK_KITS, KIT_TCK_EXAMPLES, KIT_TCK_WAIVERS and
// others) go to the script.
func TestKitTCK(t *testing.T) {
	if os.Getenv("SANDPIT_E2E_KIT_TCK") != "1" {
		t.Skip("set SANDPIT_E2E_KIT_TCK=1 to run the kit conformance suites (they take hours)")
	}
	requireSuite(t)
	// The host of the test has no desktop, so no program of the host can
	// open a web page. open-url@1 needs one, so the daemon gets a program
	// that records the URLs (open-url@1/guest-helper).
	opener, _ := recordingOpener(t)
	d := NewDaemon(t, WithSettings(map[string]any{"oauth": map[string]any{"open_command": []string{opener}}}))
	builder := DockerTemplate()
	d.PullTemplateRef(t, builder)

	out := os.Getenv("SANDPIT_E2E_KIT_TCK_OUT")
	if out == "" {
		out = t.TempDir()
	} else if !filepath.IsAbs(out) {
		t.Fatalf("SANDPIT_E2E_KIT_TCK_OUT must be an absolute path, not %q", out)
	}
	script := filepath.Join(packageDir(), "..", "..", "scripts", "kit-tck.sh")
	goCaches := kitTCKGoEnv(t)

	for _, mode := range []string{"runtime", "validate"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := kitTCKContext(t)
			defer cancel()
			cmd := exec.CommandContext(ctx, "sh", script, "-o", filepath.Join(out, mode), mode)
			cmd.Dir = filepath.Dir(script)
			cmd.Env = append(d.Env(),
				"SANDPIT="+filepath.Join(suite.binDir, programFile("sandpit")),
				"SANDPIT_KIT_TCK_BASE="+builder,
			)
			cmd.Env = append(cmd.Env, goCaches...)
			// The variables of the script and of the adapter come from
			// the test environment. d.Env drops each SANDPIT_ variable.
			for _, kv := range os.Environ() {
				if strings.HasPrefix(kv, "KIT_TCK_") || strings.HasPrefix(kv, "SANDPIT_KIT_TCK_CLAIM=") {
					cmd.Env = append(cmd.Env, kv)
				}
			}
			cmd.WaitDelay = time.Minute
			b, err := cmd.CombinedOutput()
			t.Logf("scripts/kit-tck.sh %s:\n%s", mode, tail(string(b), 64<<10))
			if err != nil {
				t.Fatalf("scripts/kit-tck.sh %s: %v (the reports are in %s)", mode, err, out)
			}
		})
	}
}

// kitTCKGoEnv returns the cache folders of the go command of the test as
// NAME=VALUE pairs. d.Env sets another HOME, and with no pairs the script
// builds the adapter and kit-tck with new, empty caches.
func kitTCKGoEnv(t *testing.T) []string {
	t.Helper()
	goCmd := os.Getenv("GO")
	if goCmd == "" {
		goCmd = "go"
	}
	names := []string{"GOCACHE", "GOMODCACHE", "GOPATH"}
	out, err := exec.Command(goCmd, append([]string{"env"}, names...)...).Output()
	if err != nil {
		t.Fatalf("%s env: %v", goCmd, err)
	}
	values := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	if len(values) != len(names) {
		t.Fatalf("%s env: got %d lines, want %d", goCmd, len(values), len(names))
	}
	var env []string
	for i, name := range names {
		if values[i] != "" {
			env = append(env, name+"="+values[i])
		}
	}
	return env
}

// kitTCKContext returns a context that ends one minute before the
// deadline of the test, or after kitTCKTimeout.
func kitTCKContext(t *testing.T) (context.Context, context.CancelFunc) {
	if dl, ok := t.Deadline(); ok {
		return context.WithDeadline(context.Background(), dl.Add(-time.Minute))
	}
	return context.WithTimeout(context.Background(), kitTCKTimeout)
}

// tail returns at most the last n bytes of s.
func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "...\n" + s[len(s)-n:]
}
