package openvmm

import (
	"errors"
	"os"
	"os/exec"
)

// command is a program that a starter starts.
type command struct {
	// Path is the absolute path of the program.
	Path string
	// Args are the arguments after the program name.
	Args []string
	// Env is the full environment of the process, as "NAME=value" items.
	Env []string
	// Dir is the working folder.
	Dir string
	// Stdin, Stdout and Stderr are the standard streams of the process.
	// The starter does not close them; the caller closes its copies after
	// Start.
	Stdin, Stdout, Stderr *os.File
}

// process is a program that runs.
type process interface {
	// Pid returns the process ID.
	Pid() int
	// Wait waits until the process ends, and returns its exit code. The
	// error is not nil when the wait failed or when the process did not
	// end with an exit code, for example after a signal.
	Wait() (int, error)
	// Kill ends the process at once.
	Kill() error
}

// starter starts the openvmm.exe process. The helper uses execStarter.
// Tests can use another starter.
type starter interface {
	Start(c *command) (process, error)
}

// execStarter starts processes with os/exec. On Windows, the process gets
// no console (DETACHED_PROCESS): the job of the helper allows only two
// processes, and a console host process would count as a third one. The
// process is in the job of the helper, so Windows ends it when the helper
// ends.
type execStarter struct{}

func (execStarter) Start(c *command) (process, error) {
	cmd := &exec.Cmd{
		Path:        c.Path,
		Args:        append([]string{c.Path}, c.Args...),
		Env:         c.Env,
		Dir:         c.Dir,
		Stdin:       c.Stdin,
		Stdout:      c.Stdout,
		Stderr:      c.Stderr,
		SysProcAttr: sysProcAttr(),
	}
	if c.Env == nil {
		// os/exec gives a nil environment the environment of the helper.
		cmd.Env = []string{}
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &execProcess{cmd: cmd}, nil
}

// execProcess is a process of execStarter.
type execProcess struct{ cmd *exec.Cmd }

func (p *execProcess) Pid() int { return p.cmd.Process.Pid }

func (p *execProcess) Wait() (int, error) {
	err := p.cmd.Wait()
	if err == nil {
		return 0, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() >= 0 {
		return ee.ExitCode(), nil
	}
	return -1, err
}

func (p *execProcess) Kill() error { return p.cmd.Process.Kill() }

// childEnv returns the environment of openvmm.exe: OPENVMM_LOG=warn, so
// that OpenVMM writes only warnings and errors, and SystemRoot, which
// Windows needs to load system libraries. The helper has no secrets in its
// environment, but the child gets nothing else all the same.
func childEnv(getenv func(string) string) []string {
	env := []string{"OPENVMM_LOG=warn"}
	if v := getenv("SystemRoot"); v != "" {
		env = append(env, "SystemRoot="+v)
	}
	return env
}
