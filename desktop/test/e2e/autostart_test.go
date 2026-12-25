//go:build desktope2e && linux

package e2e

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/internal/paths"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// TestDesktopStartsDaemon starts the app on a computer with no daemon. The
// app starts a real sandpitd with the CLI. After the user stops the daemon,
// the app does not start it again by itself: a screen then tells that the
// daemon does not run, and its button starts the daemon. The daemon makes
// no sandbox, so the test needs no gVisor.
func TestDesktopStartsDaemon(t *testing.T) {
	if os.Geteuid() == 0 && os.Getenv(rootEnv) != "1" {
		t.Skipf("the app never runs as root: run this test as a user that is not root, or set %s=1", rootEnv)
	}
	bin := daemonPrograms(t)
	base, err := os.MkdirTemp("/tmp", "spa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	p := paths.Paths{
		ConfigDir:  filepath.Join(base, "config"),
		DataDir:    filepath.Join(base, "data"),
		StateDir:   filepath.Join(base, "state"),
		RuntimeDir: filepath.Join(base, "run"),
	}
	for _, dir := range []string{p.ConfigDir, p.DataDir, p.StateDir, p.RuntimeDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env := []string{
		"PATH=" + bin + string(filepath.ListSeparator) + os.Getenv("PATH"),
		"HOME=" + base,
		"SANDPIT_CONFIG_DIR=" + p.ConfigDir,
		"SANDPIT_DATA_DIR=" + p.DataDir,
		"SANDPIT_STATE_DIR=" + p.StateDir,
		"SANDPIT_RUNTIME_DIR=" + p.RuntimeDir,
	}
	stop := func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, filepath.Join(bin, "sandpit"), "daemon", "stop")
		cmd.Env = env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("stop the daemon: %v\n%s", err, out)
		}
	}
	c, err := client.New("unix://"+p.Socket(), client.WithUserAgent("sandpit-desktop-e2e"))
	if err != nil {
		t.Fatal(err)
	}
	up := func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := c.Health(ctx)
		return err == nil
	}
	t.Cleanup(func() {
		if up() {
			stop()
		}
	})

	a := StartApp(t, AppOptions{Env: env})
	const connected = `await waitFor(() => norm(($('[data-testid="daemon-status"]') || {}).textContent).includes("Daemon connected"), 60000, "the app connects to the daemon");`
	a.EvalWait(t, "main", connected+` return true;`, 90*time.Second)
	if !up() {
		t.Fatal("the app shows a daemon that does not answer")
	}
	// The first screen of a new user is the guide.
	a.EvalWait(t, "main", `await waitFor(() => $('[data-testid="setup"]'), 30000, "the guide to the first sandbox"); return true;`, time.Minute)

	stop()
	a.EvalWait(t, "main", `await waitFor(() => $('[data-testid="daemon-banner"]') || $('[data-testid="no-daemon"]'), 60000, "the app sees that the daemon stopped"); return true;`, 90*time.Second)
	time.Sleep(3 * time.Second)
	if up() {
		t.Fatal("the app started the daemon that the user stopped")
	}
	a.EvalWait(t, "main", `location.hash = "#/secrets";
const page = await waitFor(() => $('[data-testid="no-daemon"]'), 30000, "the page about the daemon");
if (page.dataset.state !== "down") fail("the page has the state " + page.dataset.state);
click(byText("button", "Start the daemon", page));
`+connected+`
await waitFor(() => $('[data-testid="screen-secrets"]'), 30000, "the screen after the start");
return true;`, 2*time.Minute)
	if !up() {
		t.Error("the daemon does not answer after the start from the page")
	}
}
