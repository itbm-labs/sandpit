package nsexec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/itbm-labs/sandpit/internal/userns"
)

// ChildEnv returns the environment of sandpit-vmm. The helper must have no
// secrets, so it gets nothing from the environment of the parent.
func ChildEnv() []string {
	return []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"}
}

// Options are the options of Start.
type Options struct {
	Args []string
	// NewNet adds new network and mount namespaces.
	NewNet bool
	// Plan.Rootless adds a new user namespace with the outer maps.
	Plan           userns.Plan
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	Setsid         bool
	// ExtraFiles are given to the child from file descriptor 4 on.
	ExtraFiles []*os.File
	// BeforeRelease runs after the child started and before it continues
	// (after the user namespace maps). An error stops the child.
	BeforeRelease func(pid int) error
	// WriteMappings writes the user namespace maps of the child. Nil means
	// Plan.WriteMappings.
	WriteMappings func(plan userns.Plan, pid int) error
}

// Start starts sandpit-vmm with the namespace protocol of EnvSync: it starts
// the child in new namespaces, writes the user namespace maps (rootless), and
// then writes one byte to the sync pipe on file descriptor 3.
func Start(vmmPath string, o Options) (*exec.Cmd, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(vmmPath, o.Args...)
	cmd.Env = append(ChildEnv(), EnvSync+"=1")
	cmd.Dir = "/"
	cmd.Stdin = o.Stdin
	cmd.Stdout = o.Stdout
	cmd.Stderr = o.Stderr
	cmd.ExtraFiles = append([]*os.File{r}, o.ExtraFiles...)
	var flags uintptr
	if o.NewNet {
		flags |= unix.CLONE_NEWNET | unix.CLONE_NEWNS
	}
	if o.Plan.Rootless {
		flags |= unix.CLONE_NEWUSER
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: o.Setsid, Cloneflags: flags}
	if err := cmd.Start(); err != nil {
		r.Close()
		w.Close()
		if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EUSERS) {
			return nil, fmt.Errorf("%w; the host does not allow new namespaces for this user", err)
		}
		return nil, err
	}
	r.Close()
	stop := func() {
		w.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
	if o.Plan.Rootless {
		write := o.WriteMappings
		if write == nil {
			write = func(plan userns.Plan, pid int) error { return plan.WriteMappings(pid) }
		}
		if err := write(o.Plan, cmd.Process.Pid); err != nil {
			stop()
			return nil, fmt.Errorf("write the user namespace maps: %w", err)
		}
	}
	if o.BeforeRelease != nil {
		if err := o.BeforeRelease(cmd.Process.Pid); err != nil {
			stop()
			return nil, err
		}
	}
	_, werr := w.Write([]byte{1})
	w.Close()
	if werr != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, fmt.Errorf("the child stopped at once: %w", werr)
	}
	return cmd, nil
}

// Limits of the output of Run.
const (
	maxStdout = 1 << 20
	maxStderr = 64 << 10
)

// Run runs a short sandpit-vmm command and returns its standard output, at
// most 1 MiB. It kills the command when ctx ends. An error of the command has
// its standard error output.
func Run(ctx context.Context, vmmPath string, o Options) ([]byte, error) {
	if len(o.Args) == 0 {
		return nil, errors.New("no sandpit-vmm command to run")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var stdout, stderr bytes.Buffer
	o.Stdout = &limitedBuffer{buf: &stdout, max: maxStdout}
	o.Stderr = &limitedBuffer{buf: &stderr, max: maxStderr}
	cmd, err := Start(vmmPath, o)
	if err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err = <-done:
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		<-done
		return nil, ctx.Err()
	}
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("sandpit-vmm %s: %w: %s", o.Args[0], err, msg)
		}
		return nil, fmt.Errorf("sandpit-vmm %s: %w", o.Args[0], err)
	}
	return stdout.Bytes(), nil
}

// limitedBuffer drops the data over its limit.
type limitedBuffer struct {
	buf *bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if n := b.max - b.buf.Len(); n > 0 {
		b.buf.Write(p[:min(n, len(p))])
	}
	return len(p), nil
}
