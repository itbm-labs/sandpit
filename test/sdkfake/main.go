// Command sandpit-sdk-fake is a fake Sandpit daemon for the tests of the
// TypeScript and Python SDKs in sdk/typescript and sdk/python. It serves
// the daemon API with the fake daemon of package clienttest and fixed test
// data (see fixtures.go). It runs no sandbox: a command session runs
// clienttest.DefaultExec. Port 7 of each running sandbox has an echo server
// (see ports.go). make sdk-fake builds it as bin/sandpit-sdk-fake.
//
// Usage:
//
//	sandpit-sdk-fake [flags]
//	sandpit-sdk-fake ssh SSH-ARGUMENTS...
//
// The fake serves the API on a Unix socket. With --tls ADDRESS, it also
// serves the API on a loopback TCP address with mutual TLS 1.3, as the TLS
// listener of the daemon does (see tls.go). When the fake is ready, it
// writes lines of the form NAME=VALUE to stdout. SANDPIT_HOST is always the
// last line:
//
//	SANDPIT_SDK_FAKE_SOCKET=PATH  the Unix socket of the fake
//	SANDPIT_TOKEN_FILE=PATH       a file with the value of the token of the fake
//	                              (only with --require-token or --tls)
//	SANDPIT_TLS_BUNDLE=PATH       the client bundle, format sandpit-tls-client/1
//	                              (only with --tls)
//	SANDPIT_HOST=HOST             unix://PATH (npipe:////./pipe/NAME on Windows), or tcp://HOST:PORT with --tls
//
// The files are in a new private temporary folder. The fake removes the
// folder and the socket when it stops. It stops on SIGINT or SIGTERM. With
// --stop-on-eof, it also stops at the end of its stdin, so it stops when
// the test process that started it closes the pipe or exits.
//
// With --require-token or --tls, each request needs a token of the fake,
// as on the remote socket and the TLS listener of the daemon. The fake
// makes one token with the scope of --scope when it starts.
//
// In the ssh mode, the program is a fake ssh program for the tests of the
// ssh:// transport (see ssh.go). The program also runs in the ssh mode
// when its file name is ssh or ssh.exe, so a link or a copy with that name
// can be the program of SANDPIT_SSH_COMMAND.
//
// The fake is a test tool. Do not use it as a daemon.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client/clienttest"
)

// The names of the lines that the fake writes when it is ready. The ssh
// mode also reads envSocket.
const (
	envSocket    = "SANDPIT_SDK_FAKE_SOCKET"
	envTokenFile = "SANDPIT_TOKEN_FILE"
	envTLSBundle = "SANDPIT_TLS_BUNDLE"
	envHost      = "SANDPIT_HOST"
)

// maxSocketPath is the longest path of a Unix socket on all platforms
// (macOS has the smallest limit).
const maxSocketPath = 103

// The names of the files in the folder of the fake.
const (
	socketName = "d.sock"
	tokenName  = "token"
	bundleName = "bundle.json"
)

// fakeTokenName is the name of the token that the fake makes.
const fakeTokenName = "sdk-fake"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := dispatch(ctx, os.Args, os.Stdin, os.Stdout, os.Stderr, os.Getenv)
	stop()
	os.Exit(code)
}

// dispatch selects the mode from the program name and the first argument,
// and runs it. argv is the full argument list, with the program name
// first. It returns the exit code.
func dispatch(ctx context.Context, argv []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	var args []string
	if len(argv) > 1 {
		args = argv[1:]
	}
	if len(argv) > 0 && isSSHName(argv[0]) {
		return runSSH(ctx, args, stdin, stdout, stderr, getenv)
	}
	if len(args) > 0 && args[0] == "ssh" {
		return runSSH(ctx, args[1:], stdin, stdout, stderr, getenv)
	}
	return run(ctx, args, stdin, stdout, stderr)
}

// isSSHName tells if the program name is that of the ssh program.
func isSSHName(name string) bool {
	base := strings.ToLower(filepath.Base(name))
	return base == "ssh" || base == "ssh.exe"
}

// options are the settings of the fake daemon.
type options struct {
	socket       string
	tlsAddr      string
	requireToken bool
	scope        api.TokenScope
	events       time.Duration
	agentStates  bool
	dropEvents   int
	approval     bool
	opPolls      int
	stopOnEOF    bool
}

// usageText starts the help of the fake.
const usageText = `Usage: sandpit-sdk-fake [flags]
       sandpit-sdk-fake ssh SSH-ARGUMENTS...

A fake Sandpit daemon with test data, for the tests of the TypeScript and
Python SDKs. It serves the daemon API on a Unix socket, and with --tls also
on a loopback TCP address with mutual TLS 1.3. When it is ready, it writes
lines NAME=VALUE to stdout. The last line is SANDPIT_HOST.

The ssh mode is a fake ssh program: it connects stdin and stdout to the
socket of a fake, as "sandpit system dial-stdio" does on a server.

Flags:
`

// parseFlags reads the flags of the fake daemon. It returns the exit code
// 0 for --help, and 2 for a bad flag.
func parseFlags(args []string, stderr io.Writer) (options, int, bool) {
	var o options
	fs := flag.NewFlagSet("sandpit-sdk-fake", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.socket, "socket", "", "the path of the Unix socket, at most 103 bytes (default: d.sock in a new temporary folder)")
	fs.StringVar(&o.tlsAddr, "tls", "", "also serve with mutual TLS 1.3 on this loopback address, for example 127.0.0.1:0 (port 0 selects a free port)")
	fs.BoolVar(&o.requireToken, "require-token", false, "each request needs the token of the fake, also on the socket (--tls sets it)")
	scope := fs.String("scope", "admin", "the scope of the token of the fake: read, run or admin")
	fs.DurationVar(&o.events, "events", 0, "send a test network event at this interval, for example 1s (default: no test events)")
	fs.BoolVar(&o.agentStates, "agent-states", false, "with --events, also change the state of the agent of a sandbox each time: working, then finished")
	fs.IntVar(&o.dropEvents, "drop-events", 0, "close each event stream after this number of events, once for each stream (default: never)")
	fs.BoolVar(&o.approval, "approval", false, "add a network approval that waits, and send its event")
	fs.IntVar(&o.opPolls, "op-polls", 1, "the number of polls of an operation before it finishes")
	fs.BoolVar(&o.stopOnEOF, "stop-on-eof", false, "stop at the end of stdin")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), usageText)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return o, 0, false
		}
		return o, 2, false
	}
	fail := func(format string, a ...any) (options, int, bool) {
		fmt.Fprintf(stderr, "sandpit-sdk-fake: "+format+"\n", a...)
		return o, 2, false
	}
	switch {
	case fs.NArg() > 0:
		return fail("unknown argument %q; run sandpit-sdk-fake --help", fs.Arg(0))
	case len(o.socket) > maxSocketPath:
		return fail("the --socket path is longer than %d bytes", maxSocketPath)
	case o.events < 0:
		return fail("the --events interval must not be negative")
	case o.dropEvents < 0:
		return fail("the --drop-events number must not be negative")
	case o.opPolls < 1:
		return fail("the --op-polls number must be 1 or more")
	}
	o.scope = api.TokenScope(*scope)
	switch o.scope {
	case api.TokenScopeRead, api.TokenScopeRun, api.TokenScopeAdmin:
	default:
		return fail("the --scope must be read, run or admin")
	}
	if o.tlsAddr != "" {
		if err := checkTLSAddr(o.tlsAddr); err != nil {
			return fail("%v", err)
		}
		o.requireToken = true
	}
	return o, 0, true
}

// run starts the fake daemon with the flags in args and serves until ctx
// ends, or until the end of stdin with --stop-on-eof. It returns the exit
// code.
func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	o, code, ok := parseFlags(args, stderr)
	if !ok {
		return code
	}
	d, err := start(o, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "sandpit-sdk-fake: cannot start the fake daemon: %v\n", err)
		return 1
	}
	defer d.close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if o.stopOnEOF {
		go func() {
			_, _ = io.Copy(io.Discard, stdin)
			cancel()
		}()
	}
	for _, l := range d.lines() {
		fmt.Fprintln(stdout, l)
	}
	if o.events > 0 {
		go d.tick(ctx, o.events, o.agentStates)
	}
	<-ctx.Done()
	return 0
}

// daemon is a running fake daemon.
type daemon struct {
	fake *clienttest.Server
	// dir is the private temporary folder of the fake.
	dir       string
	tokenFile string
	bundle    string
	host      string
	front     *tlsFront
	echo      io.Closer
	// n counts the test events.
	n int
}

// start starts a fake daemon with the test data. stderr gets the errors of
// the TLS listener. Call close at the end.
func start(o options, stderr io.Writer) (_ *daemon, err error) {
	dir, err := os.MkdirTemp("", "spk")
	if err != nil {
		return nil, err
	}
	d := &daemon{dir: dir}
	defer func() {
		if err != nil {
			d.close()
		}
	}()
	socket := o.socket
	if socket == "" {
		socket = filepath.Join(dir, socketName)
		if len(socket) > maxSocketPath {
			return nil, fmt.Errorf("the path of the socket in the temporary folder is longer than %d bytes; use --socket or a shorter TMPDIR", maxSocketPath)
		}
	}
	d.fake, err = clienttest.StartAt(socket)
	if err != nil {
		return nil, err
	}
	d.host = d.fake.Host()
	loadFixtures(d.fake)
	if d.echo, err = startEcho(d.fake); err != nil {
		return nil, fmt.Errorf("start the echo server: %w", err)
	}
	d.fake.Lock()
	d.fake.OpPolls = max(o.opPolls, 1)
	d.fake.DropEventsAfter = o.dropEvents
	d.fake.Unlock()
	if o.approval {
		addApproval(d.fake, time.Now())
	}
	if !o.requireToken {
		return d, nil
	}
	d.fake.SetRequireToken(true)
	tok, value, err := d.fake.AddToken(fakeTokenName, o.scope)
	if err != nil {
		return nil, fmt.Errorf("make the token: %w", err)
	}
	d.tokenFile = filepath.Join(dir, tokenName)
	if err := writePrivateFile(d.tokenFile, []byte(value+"\n")); err != nil {
		return nil, fmt.Errorf("write the token file: %w", err)
	}
	if o.tlsAddr == "" {
		return d, nil
	}
	d.front, err = startTLS(o.tlsAddr, socket, tok, value, stderr)
	if err != nil {
		return nil, err
	}
	d.host = d.front.host
	d.bundle = filepath.Join(dir, bundleName)
	if err := writePrivateFile(d.bundle, d.front.bundle); err != nil {
		return nil, fmt.Errorf("write the client bundle: %w", err)
	}
	return d, nil
}

// lines returns the lines that the fake writes when it is ready.
func (d *daemon) lines() []string {
	out := []string{envSocket + "=" + d.fake.Socket}
	if d.tokenFile != "" {
		out = append(out, envTokenFile+"="+d.tokenFile)
	}
	if d.bundle != "" {
		out = append(out, envTLSBundle+"="+d.bundle)
	}
	return append(out, envHost+"="+d.host)
}

// close stops the fake and removes its folder.
func (d *daemon) close() {
	if d.front != nil {
		d.front.close()
	}
	if d.echo != nil {
		_ = d.echo.Close()
	}
	if d.fake != nil {
		d.fake.Close()
	}
	if d.dir != "" {
		_ = os.RemoveAll(d.dir)
	}
}

// writePrivateFile writes a new file that only the owner can read.
func writePrivateFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
