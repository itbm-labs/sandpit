package opener

import (
	"context"
	"os/exec"
)

// ExecRunner starts programs with os/exec. The program gets no standard
// input and its output goes nowhere. The program runs in its own session
// (Unix), so it keeps running when the app stops.
type ExecRunner struct{}

// Start starts the program and returns at once. A goroutine waits for the
// end of the program. The context does not stop the program.
func (ExecRunner) Start(_ context.Context, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
