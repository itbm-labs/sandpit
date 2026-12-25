package services

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/itbm-labs/sandpit/desktop/internal/locate"
)

// Limits of the CLI runner.
const (
	// maxCLIOutput is the most standard output in bytes that Output keeps.
	maxCLIOutput = 4 << 20
	// maxCLIStderr is the most standard error output in bytes that Output
	// keeps: the end of the output.
	maxCLIStderr = 64 << 10
	// maxCLILine is the longest line in bytes that Start gives. It splits
	// a longer line.
	maxCLILine = 64 << 10
)

// CLIResult is the result of one run of the CLI.
type CLIResult struct {
	// Stdout is the standard output, at most 4 MiB.
	Stdout []byte
	// Stderr is the end of the standard error output, at most 64 KiB.
	Stderr string
	// Code is the exit code.
	Code int
}

// Process is a CLI process that Start started.
type Process interface {
	// Wait waits for the end of the process and of its output, and
	// returns the exit code.
	Wait() (int, error)
	// Interrupt asks the process to stop: SIGINT to its process group on
	// Linux and macOS. The CLI then removes what it made, for example the
	// builder sandbox of a template build.
	Interrupt() error
}

// CLI runs the sandpit CLI. The arguments are separate items, and the CLI
// never runs through a shell.
type CLI interface {
	// Output runs the CLI and waits for its end. The error is set only
	// when the CLI could not run; an exit code that is not 0 is in the
	// result.
	Output(ctx context.Context, args ...string) (CLIResult, error)
	// Start starts the CLI for a long job. line gets each line of the
	// standard output and of the standard error output, with no newline.
	// line must not block for long.
	Start(args []string, line func(string)) (Process, error)
}

// ExecCLI runs the sandpit binary that Locate finds.
type ExecCLI struct {
	// Locate finds the CLI. Nil: the locate package.
	Locate func(name string) (string, error)
	// Host is the daemon host for --host. Empty: the local daemon.
	Host string
}

// command makes the command of the CLI.
func (c *ExecCLI) command(args []string) (*exec.Cmd, error) {
	loc := c.Locate
	if loc == nil {
		loc = locate.Binary
	}
	bin, err := loc("sandpit")
	if err != nil {
		return nil, &Error{Code: CodeUnavailable, Message: "cannot find the sandpit command-line tool", Hint: "Install Sandpit, or put sandpit in PATH."}
	}
	full := args
	if c.Host != "" {
		full = append([]string{"--host=" + c.Host}, args...)
	}
	cmd := exec.Command(bin, full...)
	cmd.Env = append(os.Environ(), "NO_COLOR=1")
	if runtime.GOOS != "windows" {
		cmd.Env = append(cmd.Env, "PATH="+programPath(os.Getenv("PATH")))
	}
	// The app has no terminal for a question of Git or SSH, so such a question
	// must be an error or a window, and not an endless wait.
	for _, kv := range []string{"GIT_TERMINAL_PROMPT=0", "SSH_ASKPASS_REQUIRE=force"} {
		if k, _, _ := strings.Cut(kv, "="); os.Getenv(k) == "" {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Stdin = nil
	// A program that the CLI starts and that keeps the output open (for
	// example a daemon) must not block Output.
	cmd.WaitDelay = 5 * time.Second
	return cmd, nil
}

// programPath adds the usual folders of installed programs to the end of a
// PATH. An app that the user opens from the Finder or from a menu gets a short
// PATH, and the CLI must find programs such as git and gh.
func programPath(path string) string {
	dirs := filepath.SplitList(path)
	for _, d := range []string{"/usr/local/bin", "/opt/homebrew/bin", "/usr/bin", "/bin"} {
		if !slices.Contains(dirs, d) {
			dirs = append(dirs, d)
		}
	}
	return strings.Join(dirs, string(filepath.ListSeparator))
}

// Output runs the CLI. When ctx ends, Output stops the CLI.
func (c *ExecCLI) Output(ctx context.Context, args ...string) (CLIResult, error) {
	cmd, err := c.command(args)
	if err != nil {
		return CLIResult{}, err
	}
	var out headBuffer
	var errOut tailBuffer
	out.max, errOut.max = maxCLIOutput, maxCLIStderr
	cmd.Stdout, cmd.Stderr = &out, &errOut
	setGroup(cmd)
	if err := cmd.Start(); err != nil {
		return CLIResult{}, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var werr error
	select {
	case werr = <-done:
	case <-ctx.Done():
		_ = interrupt(cmd.Process)
		select {
		case werr = <-done:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			werr = <-done
		}
		return CLIResult{}, ctx.Err()
	}
	res := CLIResult{Stdout: out.b.Bytes(), Stderr: errOut.String()}
	var ee *exec.ExitError
	switch {
	case werr == nil:
	case errors.As(werr, &ee) && ee.ExitCode() >= 0:
		res.Code = ee.ExitCode()
	case errors.Is(werr, exec.ErrWaitDelay) && cmd.ProcessState != nil && cmd.ProcessState.ExitCode() >= 0:
		res.Code = cmd.ProcessState.ExitCode()
	default:
		return res, werr
	}
	return res, nil
}

// Start starts the CLI in its own process group.
func (c *ExecCLI) Start(args []string, line func(string)) (Process, error) {
	cmd, err := c.command(args)
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	setGroup(cmd)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &execProcess{cmd: cmd}
	var mu sync.Mutex
	emit := func(s string) {
		mu.Lock()
		defer mu.Unlock()
		line(s)
	}
	p.readers.Add(2)
	go p.read(stdout, emit)
	go p.read(stderr, emit)
	return p, nil
}

type execProcess struct {
	cmd     *exec.Cmd
	readers sync.WaitGroup
}

// read sends each line of r to emit. It splits lines longer than
// maxCLILine.
func (p *execProcess) read(r io.Reader, emit func(string)) {
	defer p.readers.Done()
	br := bufio.NewReaderSize(r, maxCLILine)
	for {
		b, err := br.ReadSlice('\n')
		if len(b) > 0 {
			emit(string(bytes.TrimRight(b, "\r\n")))
		}
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			return
		}
	}
}

func (p *execProcess) Wait() (int, error) {
	p.readers.Wait()
	err := p.cmd.Wait()
	var ee *exec.ExitError
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &ee):
		if ee.ExitCode() >= 0 {
			return ee.ExitCode(), nil
		}
		return -1, err
	}
	return -1, err
}

func (p *execProcess) Interrupt() error { return interrupt(p.cmd.Process) }

// headBuffer keeps the first max bytes that it gets.
type headBuffer struct {
	b   bytes.Buffer
	max int
}

func (h *headBuffer) Write(p []byte) (int, error) {
	if room := h.max - h.b.Len(); room > 0 {
		h.b.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

// tailBuffer keeps the last max bytes that it gets.
type tailBuffer struct {
	b   []byte
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = append([]byte(nil), t.b[len(t.b)-t.max:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string { return string(t.b) }
