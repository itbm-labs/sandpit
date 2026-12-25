//go:build !windows

package hostnotify

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestCommandNotifier(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	prog := filepath.Join(dir, "terminal-notifier")
	c := &commandNotifier{paths: []string{filepath.Join(dir, "none"), prog}}
	ctx := context.Background()
	if err := c.Check(ctx); err != errNoCommand {
		t.Fatalf("check with no program: %v", err)
	}
	if err := c.Show(ctx, Notification{ID: "a", Title: "t"}); err != errNoCommand {
		t.Fatalf("show with no program: %v", err)
	}
	if err := c.Remove(ctx, "a"); err != nil {
		t.Fatalf("remove with no program: %v", err)
	}
	script := "#!/bin/sh\n{ printf '<%s>' \"$@\"; echo; cat; echo; } >> " + out + "\n"
	if err := os.WriteFile(prog, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := c.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.Show(ctx, Notification{ID: "agent.box", Title: "box waits", Body: "[-remove ALL $(x)"}); err != nil {
		t.Fatal(err)
	}
	if err := c.Remove(ctx, "agent.box"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	const want = "<-title><Sandpit><-subtitle><box waits><-group><sandpit.agent.box>\n[-remove ALL $(x)\n<-remove><sandpit.agent.box>\n\n"
	if string(b) != want {
		t.Errorf("got  %q\nwant %q", b, want)
	}
	if err := os.WriteFile(prog, []byte("#!/bin/sh\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := c.Show(ctx, Notification{ID: "a", Title: "t"}); err == nil {
		t.Error("no error for an exit code of 3")
	}
}
