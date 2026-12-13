//go:build desktope2e && linux

package e2e

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// startFakeDaemon starts the command sandpit-desktop-fake with its demo
// data, and returns its host. It stops at the end of the test.
func startFakeDaemon(t testing.TB, args ...string) string {
	t.Helper()
	bin := program(t, fakeDaemon)
	dir, err := os.MkdirTemp("", "spf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	cmd := exec.Command(bin, append([]string{"--socket", filepath.Join(dir, "d.sock")}, args...)...)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the fake daemon: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	})
	lines := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			if h, ok := strings.CutPrefix(sc.Text(), "SANDPIT_HOST="); ok {
				lines <- h
				break
			}
		}
		// Read the rest, so that the fake never blocks on a write.
		for sc.Scan() {
		}
	}()
	select {
	case h := <-lines:
		return h
	case <-time.After(30 * time.Second):
		t.Fatal("the fake daemon did not start in 30 s")
	}
	return ""
}

// typeJS is a script that types the text of the variable text into the
// terminal, line by line, as a user does: an input event for the text and
// the Enter key at the end of each line.
const typeJS = `
const ta = await waitFor(() => $(".xterm-helper-textarea"), 10000, "the terminal");
ta.focus();
const lines = text.split("\n");
for (let i = 0; i < lines.length; i++) {
  if (lines[i] !== "") {
    ta.dispatchEvent(new InputEvent("input", { data: lines[i], inputType: "insertText", bubbles: true }));
    await sleep(50);
  }
  if (i < lines.length - 1) {
    const ev = new KeyboardEvent("keydown", { key: "Enter", code: "Enter", bubbles: true, cancelable: true });
    Object.defineProperty(ev, "keyCode", { get: () => 13 });
    Object.defineProperty(ev, "which", { get: () => 13 });
    ta.dispatchEvent(ev);
    await sleep(150);
  }
}
return true;
`

// typeTerminal types text into the terminal of the main window. Each
// "\n" is the Enter key.
func typeTerminal(t testing.TB, a *App, text string) {
	t.Helper()
	b, _ := json.Marshal(text)
	a.Eval(t, "main", "const text = "+string(b)+";\n"+typeJS)
}

// waitTerminal waits until a line of the terminal is want, and returns
// the lines.
func waitTerminal(t testing.TB, a *App, want string) []string {
	t.Helper()
	b, _ := json.Marshal(want)
	var rows []string
	a.EvalInto(t, "main", fmt.Sprintf(`const want = %s;
await waitFor(() => rowsText().includes(want), 15000, "the line " + want);
return rowsText().filter((r) => r !== "");`, b), &rows)
	return rows
}

// TestDesktopTerminal checks the terminal of a sandbox against the fake
// daemon (the demo shell of sandpit-desktop-fake): the terminal shows the
// output of the shell, takes the input of the user, and shows the exit
// code at the end. The test build of the app also opens no network
// socket.
func TestDesktopTerminal(t *testing.T) {
	host := startFakeDaemon(t)
	a := StartApp(t, AppOptions{Host: host})
	a.Go(t, "/sandboxes/"+idClaude+"/terminal", "screen-sandbox")
	prompt := "demo@" + nameClaude + ":~$"
	waitTerminal(t, a, prompt)

	typeTerminal(t, a, "echo Hello from the desktop app\n")
	rows := waitTerminal(t, a, "Hello from the desktop app")
	if !containsLine(rows, prompt+" echo Hello from the desktop app") {
		t.Errorf("the terminal does not show the command line: %q", rows)
	}
	typeTerminal(t, a, "ls\ncolours\n")
	waitTerminal(t, a, "README.md  go.mod  main.go  internal/  web/")
	rows = waitTerminal(t, a, "colour 31 colour 32 colour 33 colour 34 colour 35 colour 36")
	t.Logf("terminal:\n%s", strings.Join(rows, "\n"))
	screenshot(t, a, "main", "terminal")

	typeTerminal(t, a, "exit 3\n")
	var status string
	a.EvalInto(t, "main", `return await waitFor(() => {
  const t = norm($('[data-testid="screen-sandbox"]').textContent);
  return t.includes("The command ended with exit code 3.") ? "exit 3" : "";
}, 15000, "the exit code");`, &status)
	if !a.Running() {
		t.Fatalf("the app stopped:\n%s", a.Log())
	}
	checkNoInetSockets(t, a.PID)
}

// containsLine tells if lines has a line that starts with prefix.
func containsLine(lines []string, prefix string) bool {
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			return true
		}
	}
	return false
}
