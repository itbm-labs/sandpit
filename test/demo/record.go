package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/creack/pty"
	"go.yaml.in/yaml/v3"
)

const (
	startTimeout = 30 * time.Second
	stepTimeout  = 5 * time.Minute
)

// recording is the output of each step of a scenario.
type recording []output

// output is what a command wrote to its terminal.
type output struct {
	// before is the output up to the answer of the step, or all output.
	before []byte
	// after is the output from the answer on.
	after []byte
}

// recorder has the folders and the environment of one recording.
type recorder struct {
	sc  *scenario
	env []string
}

// record runs the scenario with the programs in bin.
func record(ctx context.Context, sc *scenario, bin string) (rec recording, err error) {
	if runtime.GOOS != "linux" {
		return nil, errors.New("only Linux can record the demo: on other systems, the daemon would use the keychain of the user")
	}
	bin, err = filepath.Abs(bin)
	if err != nil {
		return nil, err
	}
	// The path of a Unix socket must be short, so the folder is in /tmp.
	home, err := os.MkdirTemp("/tmp", "sandpit-demo-")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(home)) }()
	r := &recorder{sc: sc, env: environment(bin, home)}
	if err := writeSettings(home); err != nil {
		return nil, err
	}

	if err := os.Mkdir(sc.Folder, 0o755); err != nil {
		return nil, fmt.Errorf("make the project folder: %w. When an earlier recording left it, remove it", err)
	}
	defer func() { err = errors.Join(err, os.RemoveAll(sc.Folder)) }()
	for name, text := range sc.Files {
		p := filepath.Join(sc.Folder, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return nil, err
		}
		mode := os.FileMode(0o644)
		if strings.HasPrefix(text, "#!") {
			mode = 0o755
		}
		if err := os.WriteFile(p, []byte(text), mode); err != nil {
			return nil, err
		}
	}

	stop, err := r.startDaemon(ctx, bin, home)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, stop()) }()

	for _, line := range sc.Prepare {
		fmt.Printf("prepare: %s\n", line)
		if b, err := r.command(ctx, line).CombinedOutput(); err != nil {
			return nil, fmt.Errorf("%s: %w\n%s", line, err, b)
		}
	}
	for i, s := range sc.Steps {
		fmt.Printf("record:  %s\n", s.Run)
		out, err := r.step(ctx, s)
		if err != nil {
			return nil, fmt.Errorf("step %d: %s: %w\n%s%s", i+1, s.Run, err, out.before, out.after)
		}
		out.before = leaveOut(out.before, sc.LeaveOut)
		out.after = leaveOut(out.after, sc.LeaveOut)
		rec = append(rec, out)
	}
	return rec, checkPrivate(rec, sc.Folder, home)
}

// environment returns the environment of the commands. It has nothing of the
// user that a command could show, but it keeps the proxy of the computer.
func environment(bin, home string) []string {
	env := []string{
		"HOME=" + home,
		"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"SHELL=/bin/sh",
		"TERM=xterm-256color",
		"LANG=C.UTF-8",
		"TZ=UTC",
		// An address with no bus: the daemon must not write its keys into the
		// keychain of the user, where the keys of the real daemon are.
		"DBUS_SESSION_BUS_ADDRESS=unix:path=" + filepath.Join(home, "no-bus"),
		// The recorder starts the daemon itself. A command that starts one could
		// start the service of the user.
		"SANDPIT_AUTOSTART=0",
		"SANDPIT_CONFIG_DIR=" + filepath.Join(home, "config"),
		"SANDPIT_DATA_DIR=" + filepath.Join(home, "data"),
		"SANDPIT_STATE_DIR=" + filepath.Join(home, "state"),
		"SANDPIT_RUNTIME_DIR=" + filepath.Join(home, "run"),
	}
	for _, name := range []string{"HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "https_proxy", "http_proxy", "no_proxy", "SSL_CERT_FILE"} {
		if v, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+v)
		}
	}
	return env
}

// writeSettings writes the settings of the daemon. A proxy that makes its own
// certificates needs an entry, because the gateway does not read
// SSL_CERT_FILE.
func writeSettings(home string) error {
	for _, dir := range []string{"run", "config"} {
		if err := os.Mkdir(filepath.Join(home, dir), 0o700); err != nil {
			return err
		}
	}
	ca := os.Getenv("SSL_CERT_FILE")
	if ca == "" {
		return nil
	}
	b, err := yaml.Marshal(map[string]any{"network": map[string]any{"upstream_ca_file": ca}})
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(home, "config", "settings.yaml"), b, 0o600)
}

// command returns a command of the scenario. The project folder is its
// current folder.
func (r *recorder) command(ctx context.Context, line string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", line)
	cmd.Dir, cmd.Env = r.sc.Folder, r.env
	return cmd
}

// startDaemon starts the daemon and waits until it answers. stop ends the
// daemon, and removes its sandboxes and all its files.
func (r *recorder) startDaemon(ctx context.Context, bin, home string) (stop func() error, err error) {
	logFile := filepath.Join(home, "daemon.log")
	log, err := os.Create(logFile)
	if err != nil {
		return nil, err
	}
	defer log.Close()
	// The daemon gets no signal of the terminal: Ctrl-C goes to this program,
	// which first removes the sandboxes.
	daemon := exec.Command(filepath.Join(bin, "sandpitd"))
	daemon.Dir, daemon.Env, daemon.Stdout, daemon.Stderr = home, r.env, log, log
	ownGroup(daemon)
	if err := daemon.Start(); err != nil {
		return nil, fmt.Errorf("start the daemon: %w. Run make build first", err)
	}
	done := make(chan error, 1)
	go func() { done <- daemon.Wait() }()

	stop = func() error {
		// ctx can be at its end already.
		ctx, cancel := context.WithTimeout(context.Background(), startTimeout)
		defer cancel()
		// The folders of the environment tell uninstall what to remove. It also
		// removes the files of the subordinate IDs, which os.RemoveAll cannot.
		uninstall := r.command(ctx, "sandpit uninstall --force")
		ownGroup(uninstall) // A second Ctrl-C must not stop it.
		out, err := uninstall.CombinedOutput()
		if err != nil {
			err = fmt.Errorf("remove the sandboxes: %w\n%s", err, out)
		}
		_ = daemon.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-ctx.Done():
			err = errors.Join(err, errors.New("the daemon did not stop"), daemon.Process.Kill())
			<-done
		}
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	for r.command(ctx, "sandpit ls").Run() != nil {
		select {
		case err := <-done:
			b, _ := os.ReadFile(logFile)
			return nil, fmt.Errorf("the daemon ended: %w\n%s", err, b)
		case <-ctx.Done():
			return nil, errors.Join(errors.New("the daemon does not answer"), stop())
		case <-time.After(100 * time.Millisecond):
		}
	}
	return stop, nil
}

// step runs one command in a terminal of its own and returns the output.
func (r *recorder) step(ctx context.Context, s step) (output, error) {
	ctx, cancel := context.WithTimeout(ctx, stepTimeout)
	defer cancel()
	cmd := r.command(ctx, s.Run)
	tty, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: uint16(r.sc.Rows), Cols: uint16(r.sc.Columns)})
	if err != nil {
		return output{}, err
	}
	defer tty.Close()
	var out output
	buf := make([]byte, 32<<10)
	answered := s.After == ""
	cur := &out.before
	for {
		n, err := tty.Read(buf)
		*cur = append(*cur, buf[:n]...)
		if !answered && bytes.HasSuffix(*cur, []byte(s.After)) {
			answered, cur = true, &out.after
			if _, err := io.WriteString(tty, s.Type+"\r"); err != nil {
				return out, err
			}
		}
		// Linux gives EIO, and not EOF, when the last program closes the
		// terminal.
		if err != nil {
			break
		}
	}
	err = cmd.Wait()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return out, err
	}
	all := string(out.before) + string(out.after)
	switch code := cmd.ProcessState.ExitCode(); {
	case ctx.Err() != nil:
		return out, ctx.Err()
	case code != s.Exit:
		return out, fmt.Errorf("the exit code is %d, not %d", code, s.Exit)
	case !answered:
		return out, fmt.Errorf("the output has no %q", s.After)
	case !strings.Contains(all, s.Expect):
		return out, fmt.Errorf("the output has no %q", s.Expect)
	}
	return out, nil
}

// leaveOut removes the lines of b that start with prefix.
func leaveOut(b []byte, prefix string) []byte {
	if prefix == "" {
		return b
	}
	var out []byte
	for l := range bytes.Lines(b) {
		if !bytes.HasPrefix(l, []byte(prefix)) {
			out = append(out, l...)
		}
	}
	return out
}

// checkPrivate fails when the recording has a name of the computer or of the
// user, or a folder that is not the project folder.
func checkPrivate(rec recording, folder, home string) error {
	private := []string{home}
	if h, err := os.Hostname(); err == nil {
		private = append(private, h)
	}
	if h, err := os.UserHomeDir(); err == nil {
		private = append(private, h)
	}
	if wd, err := os.Getwd(); err == nil {
		private = append(private, wd)
	}
	private = append(private, os.Getenv("USER"))
	// Such a short name is also a part of other words.
	private = slices.DeleteFunc(private, func(s string) bool { return len(s) < 4 || s == "root" })
	for _, out := range rec {
		all := string(out.before) + string(out.after)
		for _, s := range private {
			if strings.Contains(strings.ReplaceAll(all, folder, ""), s) {
				return fmt.Errorf("the output has the private text %q:\n%s", s, all)
			}
		}
	}
	return nil
}
