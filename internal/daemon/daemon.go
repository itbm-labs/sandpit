// Package daemon wires the parts of sandpitd together and serves the API.
//
// At start, the daemon:
//
//  1. Refuses a runtime folder with a path that is too long for the sockets
//     in it, makes the folders (paths.Ensure) and refuses to start when
//     another daemon owns the socket (PID file and a health check), or uses
//     the config, data or state folder (a lock file in each).
//  2. Opens the log file (package daemonlog, which limits its size), the
//     settings, the secret store, the custom secret definitions, the CA,
//     the audit log, the event bus, the policy engine, the approvals
//     manager, the backends, the template store, the registry of the
//     published ports, the gateway, the host file watcher and the sandbox
//     manager. The gateway, the sandbox manager and the API share one store
//     of custom secret definitions. The sandbox manager and the gateway
//     share one port registry.
//  3. Listens on the Unix socket with mode 0600 and checks the peer
//     credentials of each connection. On Windows, it listens on a named
//     pipe (paths.PipeName) that only the user and LocalSystem can open,
//     and the peer check also refuses a process of the user with a
//     restricted token, an AppContainer token or an integrity level below
//     Medium. When the pipe exists, the start fails.
//  4. Reloads the policy and the settings on SIGHUP, and stops on SIGTERM,
//     SIGINT or POST /v1/system/shutdown. Windows has no SIGTERM, so there
//     the API call is the way to stop the daemon. Sandboxes keep running
//     when the daemon stops. With systemd (Type=notify), it sends READY=1
//     when the API listens.
//
// A reload does not change decision_hooks and network.upstream_ca_file.
// The daemon reads these settings only at start. When a reload finds a
// change of them, the log tells you to restart the daemon ("sandpit daemon
// restart").
//
// The daemon runs as the user, not as root. It sends no telemetry.
package daemon

import (
	"context"
	"fmt"
	"os"

	"github.com/itbm-labs/sandpit/internal/diskspace"
	"github.com/itbm-labs/sandpit/internal/paths"
)

// Options configure Run.
type Options struct {
	Paths paths.Paths
	// LogLevel is "debug", "info", "warn" or "error".
	LogLevel string
	// LogToStderr writes the log to stderr as well as to the log file.
	LogToStderr bool
	// Signals, when set, gets SIGHUP, SIGINT and SIGTERM: the caller called
	// signal.Notify for them, as early as it could. A SIGHUP before
	// signal.Notify ends the process. Else Run calls signal.Notify itself.
	Signals <-chan os.Signal
	// NotifySocket is NOTIFY_SOCKET of systemd (Type=notify). When it is
	// set, the daemon sends READY=1 when the API listens, and STOPPING=1 at
	// a stop. The caller removes the variable from the environment, so that
	// the processes of the daemon do not get it.
	NotifySocket string
}

// Run runs the daemon until ctx ends or a stop signal comes.
func Run(ctx context.Context, opts Options) error {
	err := run(ctx, opts)
	if diskspace.IsFull(err) {
		// A daemon with its files starts with a full disk. This one could
		// not make a file that it must have, for example at its first start.
		return fmt.Errorf("%s: %w; free some disk space, then start the daemon again", diskspace.Message, err)
	}
	return err
}
