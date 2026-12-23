// Command adapter is the runtime adapter of Sandpit for the conformance
// suite of the Docker Sandbox Kit Specification (kit-tck runtime).
//
// scripts/kit-tck.sh builds the adapter as kit-tck-adapter. The suite runs
// it as "kit-tck-adapter VERB ARGS..." for each step of a check:
// capabilities, create, exec, stop, start, recreate, rm, volume-paths,
// volume-storage, volume-rm, wait-idle, status, host-mounts,
// host-mount-read, host-mount-rm, selection and selection-policy (see
// docs/spec/conformance.md of the pinned specification). The adapter does
// each step with the sandpit CLI, and with the Go SDK (pkg/client) where it
// must know the reason of an error. It exits with 0 on success, with 2
// when the daemon refused the request on purpose (a kit error, a
// capability that Sandpit does not support, a missing credential or an
// organisation lock), and with 1 for other errors. exec exits with the exit
// code of the command.
//
// The adapter makes each sandbox from kits with no workspace (mountless).
// It prints the sandbox name as the sandbox ID. A kit operand that is a kit
// folder (the suite gives its fixtures as folders) goes through
// "sandpit kit build" first. A folder NAME-vN beside a folder NAME-vM
// becomes the kit sandpit.invalid/kit/NAME:vN, so that the two folders are
// two versions of one kit.
//
// Environment:
//
//   - SANDPIT_KIT_TCK_SANDPIT: the sandpit program (default: sandpit in
//     the PATH).
//   - SANDPIT_KIT_TCK_STATE: the state folder of the adapter (default: a
//     folder in the temporary folder).
//   - SANDPIT_KIT_TCK_CLAIM: a comma-separated list of capability types.
//     When it is set, the adapter claims only these types, and turns off
//     each other type of the daemon with reject_capabilities.
//   - SANDPIT_KIT_TCK_BASE: the template of the builder sandbox of
//     "sandpit kit build" (default: the setting templates.base_image).
//   - KIT_TCK_BOUND_SECRET, KIT_TCK_SKILL_NAME: the values that the suite
//     gives. The adapter stores the secret as the global custom secret
//     kit-tck through the SDK, and never puts it on a command line, in a
//     file or in an error.
//   - SANDPIT_HOST, SANDPIT_TOKEN and the other variables of the SDK and the
//     CLI select the daemon. An isolated clipboard needs a local daemon and
//     the same SANDPIT_DATA_DIR as the daemon.
//
// The extra verb "check-report [--waivers FILE] REPORT" reads the JSON
// report of "kit-tck runtime --format json" and exits with 1 when the
// report has a failed check that the waiver file does not name. The
// scripts of Sandpit use it (scripts/kit-tck.sh).
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/itbm-labs/sandpit/internal/termtext"
	"github.com/itbm-labs/sandpit/pkg/client"
)

// The environment variables of the adapter.
const (
	envSandpit     = "SANDPIT_KIT_TCK_SANDPIT"
	envClaim       = "SANDPIT_KIT_TCK_CLAIM"
	envBase        = "SANDPIT_KIT_TCK_BASE"
	envBoundSecret = "KIT_TCK_BOUND_SECRET"
	envSkillName   = "KIT_TCK_SKILL_NAME"
)

// The exit codes of the adapter.
const (
	exitOK      = 0
	exitFailed  = 1
	exitRefused = 2
)

// prefix starts each diagnostic line of the adapter.
const prefix = "kit-tck-adapter: "

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr, os.Getenv, nil)
	stop()
	os.Exit(code)
}

// deps are the parts of the adapter that a test replaces. A nil deps, or
// a nil field, gives the real part.
type deps struct {
	daemon daemon
	cli    cli
	store  *store
	// dataDir returns the data folder of the sandbox with the ID.
	dataDir func(id string) (string, error)
}

// adapter runs the verbs.
type adapter struct {
	d       daemon
	cli     cli
	st      *store
	dataDir func(id string) (string, error)
	getenv  func(string) string
	stdout  io.Writer
	stderr  io.Writer
}

// run runs one command line and returns the exit code.
func run(ctx context.Context, argv []string, stdout, stderr io.Writer, getenv func(string) string, dp *deps) int {
	inv, err := parseArgs(argv)
	if err != nil {
		fmt.Fprintln(stderr, prefix+err.Error())
		return exitFailed
	}
	if inv.Verb == verbCheckReport {
		return checkReport(inv, stdout, stderr)
	}
	a, err := newAdapter(getenv, stdout, stderr, dp)
	if err != nil {
		fmt.Fprintln(stderr, prefix+termtext.Clean(err.Error(), 4000))
		return exitFailed
	}
	return a.exit(a.dispatch(ctx, inv))
}

// newAdapter makes the adapter with the parts of dp, or the real parts.
func newAdapter(getenv func(string) string, stdout, stderr io.Writer, dp *deps) (*adapter, error) {
	if dp == nil {
		dp = &deps{}
	}
	a := &adapter{d: dp.daemon, cli: dp.cli, st: dp.store, dataDir: dp.dataDir, getenv: getenv, stdout: stdout, stderr: stderr}
	var err error
	if a.d == nil {
		if a.d, err = client.NewFromEnv(); err != nil {
			return nil, err
		}
	}
	if a.cli == nil {
		if a.cli, err = newExecCLI(getenv, environ()); err != nil {
			return nil, err
		}
	}
	if a.st == nil {
		if a.st, err = openStore(getenv); err != nil {
			return nil, err
		}
	}
	if a.dataDir == nil {
		a.dataDir = localDataDir(getenv)
	}
	return a, nil
}

// dispatch runs the verb of inv.
func (a *adapter) dispatch(ctx context.Context, inv *invocation) error {
	switch inv.Verb {
	case verbCapabilities:
		return a.capabilities(ctx)
	case verbCreate:
		return a.create(ctx, inv)
	case verbExec:
		return a.exec(ctx, inv)
	case verbStop:
		return a.simple(ctx, "stop", inv.ID)
	case verbStart:
		return a.simple(ctx, "start", inv.ID)
	case verbRecreate:
		return a.recreate(ctx, inv)
	case verbRm:
		return a.rm(ctx, inv.ID)
	case verbVolumePaths, verbVolumeStorage:
		return a.volumePaths(ctx, inv.ID)
	case verbVolumeRm:
		return a.volumeRm(ctx, inv.ID, inv.Path)
	case verbWaitIdle:
		return a.waitIdle(ctx, inv.ID)
	case verbStatus:
		return a.status(ctx, inv.ID)
	case verbHostMounts:
		return a.hostMounts(ctx, inv.ID)
	case verbHostMountRead:
		return a.hostMountRead(ctx, inv.ID, inv.Path)
	case verbHostMountRm:
		return a.hostMountRm(ctx, inv.ID)
	case verbSelection:
		return a.selection(ctx, inv.ID)
	case verbSelectionPolicy:
		return a.selectionPolicy(inv.ID, inv.Rejects)
	}
	return usagef("unknown verb %s", inv.Verb)
}

// exitCode is the exit code of a command of exec.
type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("exit code %d", int(e)) }

// refusalReasons are the reasons of API errors that are a refusal: the
// daemon understood the request and declined it on purpose.
var refusalReasons = map[string]bool{
	client.ReasonKitInvalid:               true,
	client.ReasonKitTooLarge:              true,
	client.ReasonKitCapabilityUnsupported: true,
	client.ReasonKitApprovalRequired:      true,
	client.ReasonKitCredentialMissing:     true,
	client.ReasonOrgLocked:                true,
	client.ReasonOrgPolicyInvalid:         true,
}

// isRefusal tells if err is a refusal of the daemon or of the adapter.
func isRefusal(err error) bool {
	var r *refusedError
	if errors.As(err, &r) {
		return true
	}
	var ce *client.Error
	return errors.As(err, &ce) && refusalReasons[ce.Reason]
}

// exit writes the error and returns the exit code.
func (a *adapter) exit(err error) int {
	if err == nil {
		return exitOK
	}
	var code exitCode
	if errors.As(err, &code) {
		return int(code)
	}
	var r *refusedError
	if errors.As(err, &r) {
		// The suite can compare this text exactly, for example
		// "unsupported workspace mode: host".
		fmt.Fprintln(a.stderr, r.msg)
		return exitRefused
	}
	fmt.Fprintln(a.stderr, prefix+termtext.Clean(err.Error(), 4000))
	if isRefusal(err) {
		return exitRefused
	}
	return exitFailed
}
