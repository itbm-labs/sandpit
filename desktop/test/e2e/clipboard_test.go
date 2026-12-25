//go:build desktope2e && linux

package e2e

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestDesktopTerminalClipboard copies and pastes in the terminal with the
// keys of the user, in the web view of the app and not in a browser of a
// front-end test: Ctrl+Shift+C writes the selected text to the clipboard
// of the computer, and Ctrl+Shift+V sends the text of the clipboard to the
// sandbox with no control characters. It needs xdotool and xclip.
func TestDesktopTerminalClipboard(t *testing.T) {
	for _, tool := range []string{"xdotool", "xclip"} {
		if _, err := exec.LookPath(tool); err != nil {
			missing(t, "%s is not installed", tool)
		}
	}
	host := startFakeDaemon(t)
	a := StartApp(t, AppOptions{Host: host})
	a.Go(t, "/sandboxes/"+idClaude+"/terminal", "screen-sandbox")
	prompt := "demo@" + nameClaude + ":~$"
	waitTerminal(t, a, prompt)
	typeTerminal(t, a, "echo copythisword\n")
	waitTerminal(t, a, "copythisword")

	// No window manager runs, so the test gives the keyboard focus to the
	// window. Two clicks on a word select it.
	x := &xTools{display: needDisplay(t)}
	ids := strings.Fields(x.run(t, "", "xdotool", "search", "--onlyvisible", "--name", "Sandpit"))
	if len(ids) == 0 {
		t.Fatal("xdotool does not find the window of the app")
	}
	x.run(t, "", "xdotool", "windowfocus", "--sync", ids[0])
	var at struct{ X, Y float64 }
	a.EvalInto(t, "main", `const row = $$(".xterm-rows > div").find((r) => r.textContent.startsWith("copythisword"));
const range = document.createRange();
range.selectNodeContents(row.firstElementChild || row);
const b = range.getBoundingClientRect();
return { X: b.left + 20, Y: b.top + b.height / 2 };`, &at)
	x.run(t, "", "xdotool", "mousemove", "--window", ids[0], strconv.Itoa(int(at.X)), strconv.Itoa(int(at.Y)))
	x.run(t, "", "xdotool", "click", "--repeat", "2", "--delay", "60", "1")
	time.Sleep(200 * time.Millisecond)
	x.run(t, "", "xdotool", "key", "--clearmodifiers", "ctrl+shift+c")
	poll(t, 10*time.Second, "the clipboard has the selected word", func() error {
		if got := x.clipboard(); got != "copythisword" {
			return errors.New("the clipboard has " + strconv.Quote(got))
		}
		return nil
	})

	x.setClipboard(t, "echo pasted\x1b[201~text")
	x.run(t, "", "xdotool", "key", "--clearmodifiers", "ctrl+shift+v")
	waitTerminal(t, a, prompt+" echo pasted[201~text")
}

// xTools runs the programs that use the X server of the tests.
type xTools struct{ display string }

// command returns the command of a program with the display of the tests.
func (x *xTools) command(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "DISPLAY="+x.display)
	return cmd
}

// run runs a program with an input, and returns its output.
func (x *xTools) run(t testing.TB, input, name string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := x.command(ctx, name, args...)
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s %s: %v", name, strings.Join(args, " "), err)
	}
	return string(out)
}

// clipboard returns the text of the clipboard, or "" when it has no text.
func (x *xTools) clipboard() string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, _ := x.command(ctx, "xclip", "-selection", "clipboard", "-o").Output()
	return string(out)
}

// setClipboard gives the clipboard a text. xclip has the text until the
// end of the test.
func (x *xTools) setClipboard(t testing.TB, text string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := x.command(ctx, "xclip", "-selection", "clipboard", "-i", "-quiet")
	cmd.Stdin = strings.NewReader(text)
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})
	poll(t, 10*time.Second, "xclip has the clipboard", func() error {
		if x.clipboard() != text {
			return errors.New("the clipboard has another text")
		}
		return nil
	})
}
