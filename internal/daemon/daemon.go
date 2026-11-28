// Package daemon wires the parts of sandpitd together and serves the API.
//
// At start, the daemon:
//
//  1. Makes the folders (paths.Ensure) and refuses to start when another
//     daemon owns the socket (PID file and a health check), or uses the
//     config, data or state folder (a lock file in each).
//  2. Opens the log file, the settings, the secret store, the custom
//     secret definitions, the CA, the audit log, the event bus, the policy
//     engine, the approvals manager, the backends, the template store, the
//     registry of the published ports, the gateway, the host file watcher
//     and the sandbox manager. The gateway, the sandbox manager and the API
//     share one store of custom secret definitions. The sandbox manager and
//     the gateway share one port registry.
//  3. Listens on the Unix socket with mode 0600 and checks the peer
//     credentials of each connection.
//  4. Reloads the policy and the settings on SIGHUP, and stops on SIGTERM or
//     SIGINT. Sandboxes keep running when the daemon stops. With systemd
//     (Type=notify), it sends READY=1 when the API listens.
//
// A reload does not change decision_hooks and network.upstream_ca_file.
// The daemon reads these settings only at start. When a reload finds a
// change of them, the log tells you to restart the daemon.
//
// The daemon runs as the user, not as root. It sends no telemetry.
package daemon

import (
	"context"
	"os"

	"github.com/itbm/sandpit/internal/paths"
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
func Run(ctx context.Context, opts Options) error { return run(ctx, opts) }
