//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func TestExecExitCodes(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, NewWorkspace(t))
	for _, code := range []int{0, 1, 3, 42, 125, 255} {
		r := d.Exec(t, sb.Name, "sh", "-c", fmt.Sprintf("exit %d", code))
		if r.Code != code {
			t.Errorf("exit %d gave exit code %d: %s", code, r.Code, r)
		}
	}
	// A command that a signal kills gives 128 + the signal number.
	if r := d.Exec(t, sb.Name, "sh", "-c", "kill -KILL $$"); r.Code != 137 {
		t.Errorf("a killed command gave exit code %d, want 137: %s", r.Code, r)
	}
	// Stdout and stderr stay apart.
	r := d.Exec(t, sb.Name, "sh", "-c", "echo out; echo err >&2; exit 2")
	if r.Code != 2 || r.Stdout != "out\n" || r.Stderr != "err\n" {
		t.Errorf("stdout and stderr: %s", r)
	}
	// Arguments arrive as they are, with no shell in between.
	r = d.Exec(t, sb.Name, "printf", "[%s]", "a b", "$HOME", "*", "")
	if r.Code != 0 || r.Stdout != "[a b][$HOME][*][]" {
		t.Errorf("arguments: %s", r)
	}
}

// TestExecCommandNotFound checks the documented exit codes of a command
// that does not start: 127 when it is not found, 126 when it cannot run.
func TestExecCommandNotFound(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, NewWorkspace(t))
	for _, tc := range []struct {
		cmd  []string
		code int
		want string
	}{
		{[]string{"no-such-command-e2e"}, 127, `exec "no-such-command-e2e": executable file not found in $PATH`},
		{[]string{"/no/such/program"}, 127, "no such file or directory"},
		{[]string{"/etc/hosts"}, 126, "permission denied"},
		{[]string{"/tmp"}, 126, "is a folder"},
	} {
		r := d.Exec(t, sb.Name, tc.cmd...)
		if r.Code != tc.code || !strings.Contains(r.Stderr, tc.want) {
			t.Errorf("exec %q: want exit code %d and %q: %s", tc.cmd, tc.code, tc.want, r)
		}
		// With -d, the guest starts the command at once.
		r = d.Run(t, append([]string{"exec", "-d", sb.Name, "--"}, tc.cmd...)...)
		if r.Code != tc.code {
			t.Errorf("exec -d %q: want exit code %d: %s", tc.cmd, tc.code, r)
		}
	}
	// A shell gives the same codes.
	if r := d.Exec(t, sb.Name, "sh", "-c", "no-such-command-e2e"); r.Code != 127 {
		t.Errorf("sh -c with an unknown command: %s", r)
	}
	// Errors of Sandpit stay 125.
	if r := d.Exec(t, "no-such-sandbox", "true"); r.Code != 125 || !strings.Contains(r.Stderr, "no sandbox") {
		t.Errorf("exec in an unknown sandbox: %s", r)
	}
	if r := d.Run(t, "exec", sb.Name); r.Code != 125 {
		t.Errorf("exec with no command: %s", r)
	}
}

func TestExecStdin(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, NewWorkspace(t))

	r := d.RunWith(t, RunOptions{Stdin: strings.NewReader("hello\n")}, "exec", "-i", sb.Name, "--", "wc", "-c")
	if r.Code != 0 || strings.TrimSpace(r.Stdout) != "6" {
		t.Errorf("exec -i wc -c: %s", r)
	}
	// Without -i, the command gets no input.
	r = d.RunWith(t, RunOptions{Stdin: strings.NewReader("ignored\n")}, "exec", sb.Name, "--", "cat")
	if r.Code != 0 || r.Stdout != "" {
		t.Errorf("exec without -i read the input: %s", r)
	}
	// A large binary input arrives intact.
	data := make([]byte, 4<<20)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	r = d.RunWith(t, RunOptions{Stdin: bytes.NewReader(data)}, "exec", "-i", sb.Name, "--", "sha256sum")
	if r.Code != 0 || !strings.HasPrefix(r.Stdout, hex.EncodeToString(sum[:])) {
		t.Errorf("4 MiB through stdin: want %x: %s", sum, r)
	}
	// The output of the command arrives intact too.
	r = d.RunWith(t, RunOptions{Stdin: bytes.NewReader(data)}, "exec", "-i", sb.Name, "--", "cat")
	if r.Code != 0 || r.Stdout != string(data) {
		t.Errorf("4 MiB through cat: got %d bytes, exit code %d, stderr %q", len(r.Stdout), r.Code, r.Stderr)
	}
}

// TestExecLargeOutputToSlowReader checks that a reader that is much slower
// than the command gets all the output, as with a pipe. The output is much
// larger than all the queues between them, and the first pause is longer
// than the time that the command needs to fill them.
func TestExecLargeOutputToSlowReader(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, NewWorkspace(t))
	const lines = 5_000_000 // 39 MB
	want := sha256.New()
	size := 0
	buf := make([]byte, 0, 1<<20)
	for i := int64(1); i <= lines; i++ {
		buf = append(strconv.AppendInt(buf, i, 10), '\n')
		if len(buf) > 1<<20-32 || i == lines {
			want.Write(buf)
			size += len(buf)
			buf = buf[:0]
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := d.Command(ctx, "exec", sb.Name, "--", "seq", "1", strconv.Itoa(lines))
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * time.Second)
	got := sha256.New()
	var n int64
	for {
		k, err := io.CopyN(got, out, 4<<20)
		n += k
		if err != nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	err = cmd.Wait()
	if err != nil || n != int64(size) || !bytes.Equal(got.Sum(nil), want.Sum(nil)) {
		t.Fatalf("got %d bytes, want %d; %v; stderr: %s", n, size, err, stderr.String())
	}
}

func TestExecEnvWorkdirUser(t *testing.T) {
	d := Shared(t)
	ws := NewWorkspace(t)
	sb := d.CreateShell(t, ws)

	r := d.Run(t, "exec", "-e", "E2E_A=one", "-e", "E2E_B=", "-e", "E2E_C=x=y", sb.Name, "--",
		"sh", "-c", `echo "$E2E_A|$E2E_B|${E2E_B-unset}|$E2E_C"`)
	if r.Code != 0 || r.Stdout != "one|||x=y\n" {
		t.Errorf("exec -e: %s", r)
	}
	if r := d.Run(t, "exec", "-e", "=x", sb.Name, "--", "true"); r.Code != 125 {
		t.Errorf("exec with a bad -e: %s", r)
	}
	// The guest has the Sandpit variables and the proxy.
	env := d.Sh(t, sb.Name, "env")
	for _, want := range []string{"SANDPIT=1", "SANDPIT_SANDBOX=" + sb.Name, "HTTPS_PROXY=http://gateway.sandpit.internal:3128"} {
		if !strings.Contains(env, want+"\n") {
			t.Errorf("the guest environment has no %s:\n%s", want, env)
		}
	}

	// The default working folder of a direct sandbox is the workspace.
	if out := d.Sh(t, sb.Name, "pwd"); out != ws+"\n" {
		t.Errorf("default workdir %q, want %q", out, ws)
	}
	// A relative command starts in the working folder, as ./gradlew does.
	d.Sh(t, sb.Name, `mkdir -p bin && printf '#!/bin/sh\necho "rel:$1"\n' > bin/tool && chmod 0755 bin/tool && cp bin/tool run.sh`)
	if r := d.Run(t, "exec", sb.Name, "--", "./run.sh", "x"); r.Code != 0 || r.Stdout != "rel:x\n" {
		t.Errorf("exec ./run.sh in the workspace: %s", r)
	}
	if r := d.Run(t, "exec", "-w", ws, sb.Name, "--", "bin/tool", "y"); r.Code != 0 || r.Stdout != "rel:y\n" {
		t.Errorf("exec bin/tool: %s", r)
	}
	if r := d.Run(t, "exec", "-w", "/tmp", sb.Name, "--", "./run.sh"); r.Code != 127 {
		t.Errorf("exec ./run.sh in a folder without it: %s", r)
	}
	if r := d.Run(t, "exec", "-w", "/tmp", sb.Name, "--", "pwd"); r.Code != 0 || r.Stdout != "/tmp\n" {
		t.Errorf("exec -w /tmp: %s", r)
	}
	if r := d.Run(t, "exec", "-w", "/no/such/folder", sb.Name, "--", "pwd"); r.Code != 125 || !strings.Contains(r.Stderr, "does not exist") {
		t.Errorf("exec -w with a folder that does not exist: %s", r)
	}
	if r := d.Run(t, "exec", "-w", "relative", sb.Name, "--", "pwd"); r.Code != 125 || !strings.Contains(r.Stderr, "absolute") {
		t.Errorf("exec -w with a relative path: %s", r)
	}

	// -u selects the user. The default is the agent user, who has the UID
	// of the workspace owner.
	if r := d.Run(t, "exec", "-u", "root", sb.Name, "--", "id", "-u"); r.Code != 0 || r.Stdout != "0\n" {
		t.Errorf("exec -u root: %s", r)
	}
	if r := d.Run(t, "exec", "-u", "nobody", "-w", "/", sb.Name, "--", "id", "-un"); r.Code != 0 || r.Stdout != "nobody\n" {
		t.Errorf("exec -u nobody: %s", r)
	}
	// A working folder that the user cannot enter: the command cannot run.
	d.Sh(t, sb.Name, "mkdir -m 0700 /tmp/private")
	if r := d.Run(t, "exec", "-u", "nobody", "-w", "/tmp/private", sb.Name, "--", "true"); r.Code != 126 || !strings.Contains(r.Stderr, "permission denied") {
		t.Errorf("exec -u nobody in a private folder: %s", r)
	}
	if out := d.Sh(t, sb.Name, "id -u"); strings.TrimSpace(out) != fmt.Sprint(suite.uid) {
		t.Errorf("the agent user has UID %s, want %d (the owner of the workspace)", strings.TrimSpace(out), suite.uid)
	}
	if r := d.Run(t, "exec", "-u", "no-such-user", sb.Name, "--", "true"); r.Code != 125 || !strings.Contains(r.Stderr, "unknown user") {
		t.Errorf("exec -u with an unknown user: %s", r)
	}
}

func TestExecDetach(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, NewWorkspace(t))

	r := d.MustRun(t, "exec", "-d", sb.Name, "--", "sh", "-c", "sleep 1; echo done > /tmp/e2e-detach; exit 4")
	id := strings.TrimSpace(r.Stdout)
	if !strings.HasPrefix(id, sb.Id+".") {
		t.Fatalf("exec -d printed %q, want an exec ID of sandbox %s", id, sb.Id)
	}
	Poll(t, time.Minute, "the detached command writes its file", func() error {
		r := d.Exec(t, sb.Name, "cat", "/tmp/e2e-detach")
		if r.Code != 0 || r.Stdout != "done\n" {
			return fmt.Errorf("%s", r)
		}
		return nil
	})
	// The SDK shows the exit code of the command.
	c := d.Client()
	Poll(t, time.Minute, "the detached command has exited", func() error {
		x, err := c.GetExec(Context(t), id)
		if err != nil {
			return err
		}
		if x.Running || x.ExitCode == nil {
			return fmt.Errorf("exec %s: running %v, exit code %v", id, x.Running, x.ExitCode)
		}
		if *x.ExitCode != 4 {
			t.Fatalf("exit code %d, want 4", *x.ExitCode)
		}
		return nil
	})
}

func TestExecSDK(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, NewWorkspace(t))
	c := d.Client()
	ctx := Context(t)

	cmd := []string{"sh", "-c", "read line; echo got:$line; echo warn >&2; exit 9"}
	x, err := c.CreateExec(ctx, sb.Name, api.ExecCreate{Cmd: &cmd, Stdin: ptr(true)})
	if err != nil {
		t.Fatalf("CreateExec: %v", err)
	}
	var stdout, stderr bytes.Buffer
	s, err := c.Attach(ctx, x.Id, client.AttachOptions{
		Stdin: strings.NewReader("hi\n"), CloseStdin: true, Stdout: &stdout, Stderr: &stderr,
	})
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	code, err := s.Wait()
	if err != nil || code != 9 || stdout.String() != "got:hi\n" || stderr.String() != "warn\n" {
		t.Errorf("SDK exec: code %d, err %v, stdout %q, stderr %q", code, err, stdout.String(), stderr.String())
	}
	got, err := c.GetExec(ctx, x.Id)
	if err != nil || got.Running || got.ExitCode == nil || *got.ExitCode != 9 {
		t.Errorf("GetExec: %+v, %v", got, err)
	}

	// Execs run at the same time.
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := d.run(RunOptions{}, "exec", sb.Name, "--", "sh", "-c", fmt.Sprintf("sleep 0.5; echo n%d", i))
			if r.Code != 0 || r.Stdout != fmt.Sprintf("n%d\n", i) {
				errs <- fmt.Errorf("parallel exec %d: %s", i, r)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

// TestExecSignal checks that the CLI sends Ctrl-C (SIGINT) to a command
// with no terminal.
func TestExecSignal(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, NewWorkspace(t))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := d.Command(ctx, "exec", sb.Name, "--", "sh", "-c",
		`trap 'echo got-int; exit 5' INT; echo ready; while :; do sleep 0.1; done`)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	lines := make(chan string, 16)
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	expectLine(t, lines, "ready", &stderr)
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	expectLine(t, lines, "got-int", &stderr)
	err = cmd.Wait()
	if code := cmd.ProcessState.ExitCode(); code != 5 {
		t.Errorf("exit code %d after SIGINT, want 5 (%v); stderr: %s", code, err, stderr.String())
	}
}

// TestExecSignalAfterUnreadInput checks that a signal reaches a command
// that does not read its input, after more input than a pipe holds.
func TestExecSignalAfterUnreadInput(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, NewWorkspace(t))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := d.Command(ctx, "exec", "-i", sb.Name, "--", "sh", "-c",
		`trap 'echo got-int; exit 5' INT; echo ready; while :; do sleep 0.1; done`)
	cmd.Stdin = bytes.NewReader(make([]byte, 512<<10))
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	lines := make(chan string, 16)
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			lines <- sc.Text()
		}
		close(lines)
	}()
	expectLine(t, lines, "ready", &stderr)
	time.Sleep(time.Second) // the input reaches the guest
	if err := cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	expectLine(t, lines, "got-int", &stderr)
	err = cmd.Wait()
	if code := cmd.ProcessState.ExitCode(); code != 5 {
		t.Errorf("exit code %d after SIGINT, want 5 (%v); stderr: %s", code, err, stderr.String())
	}
}

func expectLine(t *testing.T, lines <-chan string, want string, stderr *bytes.Buffer) {
	t.Helper()
	timeout := time.After(time.Minute)
	for {
		select {
		case l, ok := <-lines:
			if !ok {
				t.Fatalf("the output ended before %q; stderr: %s", want, stderr.String())
			}
			if l == want {
				return
			}
		case <-timeout:
			t.Fatalf("no line %q; stderr: %s", want, stderr.String())
		}
	}
}

// TestExecTTY runs an interactive shell with exec -it in a terminal.
func TestExecTTY(t *testing.T) {
	d := Shared(t)
	sb := d.CreateShell(t, NewWorkspace(t))
	tm := d.StartTerm(t, "exec", "-it", sb.Name, "--", "sh")
	tm.Send("tty; echo tty-$((40 + 2))\r")
	tm.Expect("/dev/pts/", 30*time.Second)
	tm.Expect("tty-42", 30*time.Second)
	// The terminal size of the CLI reaches the guest.
	tm.Send("stty size\r")
	tm.Expect("40 120", 30*time.Second)
	tm.Send("exit 7\r")
	if code := tm.Wait(time.Minute); code != 7 {
		t.Errorf("exec -it exit code %d, want 7; output:\n%q", code, tm.Output())
	}
	// Without a terminal, -it is a usage error.
	if r := d.Run(t, "exec", "-it", sb.Name, "--", "sh"); r.Code != 125 || !strings.Contains(r.Stderr, "not a terminal") {
		t.Errorf("exec -it with no terminal: %s", r)
	}
}

func ptr[T any](v T) *T { return &v }
