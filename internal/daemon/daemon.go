// Package daemon wires the parts of sandpitd together and serves the API.
//
// At start, the daemon:
//
//  1. Makes the folders (paths.Ensure) and refuses to start when another
//     daemon owns the socket (PID file and a health check).
//  2. Opens the log file, the settings, the secret store, the CA, the audit
//     log, the event bus, the policy engine, the approvals manager, the
//     template store, the backends, the gateway and the sandbox manager.
//  3. Listens on the Unix socket with mode 0600 and checks the peer
//     credentials of each connection.
//  4. Reloads the policy and the settings on SIGHUP, and stops on SIGTERM or
//     SIGINT. Sandboxes keep running when the daemon stops.
//
// A reload does not change decision_hooks and network.upstream_ca_file.
// The daemon reads these settings only at start. When a reload finds a
// change of them, the log tells you to restart the daemon.
//
// The daemon runs as the user, not as root. It sends no telemetry.
package daemon

import (
	"context"

	"github.com/itbm/sandpit/internal/paths"
)

// Options configure Run.
type Options struct {
	Paths paths.Paths
	// LogLevel is "debug", "info", "warn" or "error".
	LogLevel string
	// LogToStderr writes the log to stderr as well as to the log file.
	LogToStderr bool
}

// Run runs the daemon until ctx ends or a stop signal comes.
func Run(ctx context.Context, opts Options) error { return run(ctx, opts) }
