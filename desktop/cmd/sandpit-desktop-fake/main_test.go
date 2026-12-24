package main

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// startFake runs the command with args and returns a client of the fake.
func startFake(t *testing.T, args ...string) *client.Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "spf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	r, w := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	code := make(chan int, 1)
	go func() {
		code <- run(ctx, append([]string{"--socket", sock}, args...), w, io.Discard)
		w.Close()
	}()
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil {
		cancel()
		t.Fatalf("read the host line: %v", err)
	}
	go func() { _, _ = io.Copy(io.Discard, r) }()
	host, ok := strings.CutPrefix(strings.TrimSpace(line), "SANDPIT_HOST=")
	// On Windows, the fake has a named pipe, as the daemon does.
	want := "unix://" + sock
	if runtime.GOOS == "windows" {
		want = "npipe:////./pipe/"
	}
	if !ok || !strings.HasPrefix(host, want) {
		t.Fatalf("host line = %q", line)
	}
	t.Cleanup(func() {
		cancel()
		select {
		case c := <-code:
			if c != 0 {
				t.Errorf("exit code %d", c)
			}
		case <-time.After(5 * time.Second):
			t.Error("the fake did not stop")
		}
		if _, err := os.Stat(sock); !os.IsNotExist(err) {
			t.Errorf("the socket is still there: %v", err)
		}
	})
	c, err := client.New(host)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestFakeDemoData(t *testing.T) {
	c := startFake(t, "--approval")
	ctx := t.Context()
	usage := true
	list, err := c.ListSandboxes(ctx, &api.ListSandboxesParams{Usage: &usage})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	running := 0
	for _, sb := range list {
		names = append(names, sb.Name)
		if sb.State == api.SandboxStateRunning {
			running++
			if sb.CpuUsageNs == nil || *sb.CpuUsageNs == 0 {
				t.Errorf("%s has no CPU use", sb.Name)
			}
		}
	}
	if strings.Join(names, ",") != "claude-my-app,codex-api,gemini-docs,shell-scratch" || running != 2 {
		t.Errorf("sandboxes = %v, %d running", names, running)
	}
	approvals, err := c.ListApprovals(ctx)
	if err != nil || len(approvals) != 1 || approvals[0].Process == nil {
		t.Errorf("approvals = %+v, %v", approvals, err)
	}
	templates, err := c.ListTemplates(ctx)
	if err != nil || len(templates) != 4 {
		t.Errorf("templates = %d, %v", len(templates), err)
	}
	log, err := c.PolicyLog(ctx, nil)
	if err != nil || len(log) == 0 {
		t.Errorf("log = %d records, %v", len(log), err)
	}
	secrets, err := c.ListSecrets(ctx)
	if err != nil || len(secrets) != 2 {
		t.Errorf("secrets = %d, %v", len(secrets), err)
	}
}

func TestFakeEvents(t *testing.T) {
	c := startFake(t, "--events", "20ms")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s, err := c.Events(ctx, client.EventFilter{Types: []string{"network.decision"}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ev, err := s.Next()
	if err != nil || ev.Type != "network.decision" || ev.Data["host"] == nil {
		t.Errorf("event = %+v, %v", ev, err)
	}
}

func TestFakeTerminal(t *testing.T) {
	c := startFake(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := []string{"/bin/sh", "-c", "exec bash -l"}
	x, err := c.CreateExec(ctx, "claude-my-app", api.ExecCreate{Cmd: &cmd})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	pr, pw := io.Pipe()
	s, err := c.Attach(ctx, x.Id, client.AttachOptions{Stdin: pr, Stdout: &out, Cols: 80, Rows: 24})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _ = io.WriteString(pw, "echo hello from the fake\r")
		time.Sleep(50 * time.Millisecond)
		_, _ = io.WriteString(pw, "exit 4\r")
	}()
	code, err := s.Wait()
	pw.Close()
	if err != nil || code != 4 {
		t.Fatalf("exit %d, %v; output %q", code, err, out.String())
	}
	if !strings.Contains(out.String(), "Sandpit demo terminal") || !strings.Contains(out.String(), "\r\nhello from the fake\r\n") {
		t.Errorf("output = %q", out.String())
	}
}

func TestFakeFlags(t *testing.T) {
	var stderr bytes.Buffer
	if c := run(t.Context(), []string{"--help"}, io.Discard, &stderr); c != 0 || !strings.Contains(stderr.String(), "Usage: sandpit-desktop-fake") {
		t.Errorf("--help: exit %d, %q", c, stderr.String())
	}
	for _, args := range [][]string{{"--nope"}, {"extra"}, {"--events", "-1s"}} {
		if c := run(t.Context(), args, io.Discard, io.Discard); c != 2 {
			t.Errorf("%v: exit %d", args, c)
		}
	}
}

func TestShell(t *testing.T) {
	var out bytes.Buffer
	s := &shell{out: &out, prompt: "$ "}
	s.start(false)
	steps := []struct {
		in   string
		want string
		code int
		done bool
	}{
		{"echo  a   b\r", "echo  a   b\r\na b\r\n$ ", 0, false},
		{"lx\x7fs\r", "lx\b \bs\r\nREADME.md", 0, false},
		{"nope\r", "nope: command not found\r\n", 0, false},
		{"abc\x03", "abc^C\r\n$ ", 0, false},
		{"\x01\x1b", "", 0, false},
		{"exit 7\r", "exit 7\r\n", 7, true},
	}
	for _, st := range steps {
		out.Reset()
		code, done := s.feed([]byte(st.in))
		if !strings.Contains(out.String(), st.want) || code != st.code || done != st.done {
			t.Errorf("feed(%q) = %d, %v, output %q", st.in, code, done, out.String())
		}
	}
	out.Reset()
	if code, done := s.feed([]byte{0x04}); !done || code != 0 {
		t.Errorf("Ctrl-D = %d, %v", code, done)
	}
	if _, done := s.signal("SIGINT"); done {
		t.Errorf("SIGINT ends the shell")
	}
	if code, done := s.signal("SIGTERM"); !done || code != 143 {
		t.Errorf("SIGTERM = %d, %v", code, done)
	}
	long := strings.Repeat("a", maxLine+10)
	s.feed([]byte(long))
	if len(s.line) != maxLine {
		t.Errorf("line of %d bytes", len(s.line))
	}
}

func TestDemoExecOtherCommands(t *testing.T) {
	var out bytes.Buffer
	code := demoExec(&clienttest.ExecIO{Ctx: t.Context(), Exec: &clienttest.Exec{}, Cmd: []string{"echo", "hi"}, Stdout: &out, Stdin: strings.NewReader("")})
	if code != 0 || out.String() != "hi\n" {
		t.Errorf("echo: %d, %q", code, out.String())
	}
}
