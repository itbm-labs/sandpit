// Package agent is sandpit-init, the guest agent. It is PID 1 in the guest,
// a static Go binary.
//
// At boot it reads guestproto.ConfigPath, installs the Sandpit CA
// certificate, makes or changes the agent user so that it has the host UID,
// writes the Git identity, prepares lazy start of dockerd on the first use of
// /var/run/docker.sock, starts the agent in a PTY when AgentAutostart is set,
// and serves exec, PTY, file copy, process lookup and health calls on
// guestproto.ListenPath. As PID 1 it also reaps orphan processes.
package agent

// Main runs sandpit-init and returns the exit code.
func Main(args []string) int { return main(args) }
