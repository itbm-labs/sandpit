package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// daemon is the part of the Sandpit Go SDK (pkg/client) that the adapter
// uses. *client.Client implements it. The tests use a fake.
//
// The adapter uses the SDK where it must know the reason of an error: the
// CLI prints the message and the hint of an error, but not its reason, and
// the reason tells a refusal (exit 2) from a failure (exit 1).
type daemon interface {
	SystemInfo(ctx context.Context) (*api.SystemInfo, error)
	GetSandbox(ctx context.Context, id string) (*api.Sandbox, error)
	CreateSandbox(ctx context.Context, req api.SandboxCreate) (*api.Operation, error)
	StartSandbox(ctx context.Context, id string) (*api.Operation, error)
	RemoveSandbox(ctx context.Context, id string, force bool) (*api.Operation, error)
	RecreateSandbox(ctx context.Context, id string, req api.SandboxRecreate) (*api.Operation, error)
	Wait(ctx context.Context, opID string, opts ...client.WaitOption) (*api.Operation, error)
	PutKitGrant(ctx context.Context, req api.KitGrantRequest) (*api.KitGrant, error)
	SandboxKit(ctx context.Context, id string) (*api.SandboxKit, error)
	ListVolumes(ctx context.Context, params *api.ListVolumesParams) ([]api.Volume, error)
	ListHostMounts(ctx context.Context, params *api.ListHostMountsParams) ([]api.HostMount, error)
	ListSecrets(ctx context.Context) ([]api.Secret, error)
	PutSecret(ctx context.Context, scope, name, value string) (*api.Secret, error)
	PutCustomSecret(ctx context.Context, scope, name, value string, spec api.CustomSecretSpec) (*api.Secret, error)
}

var _ daemon = (*client.Client)(nil)

// cli runs the sandpit CLI.
type cli interface {
	// output runs the CLI and returns its standard output. A non-zero exit
	// gives a *cliError with the standard error.
	output(ctx context.Context, args ...string) ([]byte, error)
	// stream runs the CLI with its standard output and standard error on
	// stdout and stderr, and returns its exit code.
	stream(ctx context.Context, stdout, stderr io.Writer, args ...string) (int, error)
}

// Limits of the output of a CLI command that the adapter keeps.
const (
	maxCLIOutput = 4 << 20
	maxCLIError  = 64 << 10
)

// cliError is a CLI command that exited with a code that is not zero.
type cliError struct {
	cmd    string
	code   int
	stderr string
}

func (e *cliError) Error() string {
	msg := strings.TrimSpace(e.stderr)
	if msg == "" {
		msg = "no error text"
	}
	return fmt.Sprintf("sandpit %s exited with %d: %s", e.cmd, e.code, termtext.Clean(msg, 4000))
}

// execCLI runs the sandpit program at path.
type execCLI struct {
	path string
	env  []string
}

// newExecCLI returns the CLI of SANDPIT_KIT_TCK_SANDPIT, or sandpit in the
// PATH. The environment of the CLI is the environment of the adapter
// without the secret of the suite: the adapter gives the secret to the
// daemon through the SDK, and no command line or child process gets it.
func newExecCLI(getenv func(string) string, environ []string) (*execCLI, error) {
	p := getenv(envSandpit)
	if p == "" {
		var err error
		if p, err = exec.LookPath("sandpit"); err != nil {
			return nil, fmt.Errorf("cannot find the sandpit program; set %s", envSandpit)
		}
	}
	env := make([]string, 0, len(environ))
	for _, kv := range environ {
		if strings.HasPrefix(kv, envBoundSecret+"=") {
			continue
		}
		env = append(env, kv)
	}
	return &execCLI{path: p, env: env}, nil
}

func (c *execCLI) command(ctx context.Context, args []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, c.path, args...)
	cmd.Env = c.env
	cmd.Stdin = nil
	cmd.WaitDelay = 30 * time.Second
	return cmd
}

func (c *execCLI) output(ctx context.Context, args ...string) ([]byte, error) {
	cmd := c.command(ctx, args)
	stdout := &limitedBuffer{max: maxCLIOutput}
	stderr := &limitedBuffer{max: maxCLIError}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		if stdout.over {
			return nil, fmt.Errorf("the output of sandpit %s is too large", cliName(args))
		}
		return stdout.Bytes(), nil
	case errors.As(err, &exitErr) && ctx.Err() == nil:
		return nil, &cliError{cmd: cliName(args), code: exitErr.ExitCode(), stderr: stderr.String()}
	default:
		return nil, fmt.Errorf("cannot run sandpit %s: %w", cliName(args), err)
	}
}

func (c *execCLI) stream(ctx context.Context, stdout, stderr io.Writer, args ...string) (int, error) {
	cmd := c.command(ctx, args)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &exitErr) && ctx.Err() == nil:
		return exitErr.ExitCode(), nil
	default:
		return 0, fmt.Errorf("cannot run sandpit %s: %w", cliName(args), err)
	}
}

// cliName returns the command words of args, without the global flags and
// without values: an error must not repeat an argument value.
func cliName(args []string) string {
	var words []string
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}
		words = append(words, a)
		// Only the command group kit has a second command word that
		// comes before the first flag value.
		if words[0] != "kit" || len(words) == 2 {
			break
		}
	}
	return strings.Join(words, " ")
}

// limitedBuffer keeps at most max bytes, and records that more came.
type limitedBuffer struct {
	bytes.Buffer
	max  int
	over bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if room := b.max - b.Len(); room < len(p) {
		b.over = true
		if room > 0 {
			b.Buffer.Write(p[:room])
		}
		return n, nil
	}
	b.Buffer.Write(p)
	return n, nil
}

// environ returns the environment of the adapter process.
func environ() []string { return os.Environ() }
