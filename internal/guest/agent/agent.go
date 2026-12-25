//go:build linux

// Package agent is sandpit-init, the guest agent. It is PID 1 in the guest,
// a static Go binary. The guest is always Linux, so the package builds only
// for Linux.
//
// # Boot
//
// In a microVM, sandpit-init first runs stage 0, because the boot share
// has guestproto.BootConfigPath (see vminit_linux.go). Stage 0 makes the
// root file system, configures the network card and listens on vsock port
// guestproto.VsockPort. Then the normal start runs, as in the gVisor
// backend:
//
//  1. Read guestproto.ConfigPath. As PID 1, set the hostname.
//  2. Prepare Docker when Config.Docker is set. Remove the state of a
//     dockerd of an earlier boot. Prepare the network of the Docker
//     containers when Config.DockerSNAT and Config.DockerLegacyIPTables
//     ask for it. Make the runc wrapper when Config.DockerContainerCA or
//     Config.DockerAnnounce asks for it. Make /var/run/docker.sock, so that
//     dockerd starts at its first use, or after the boot steps when a
//     container has a restart policy. This step runs before the agent
//     listens, so that the first hello answer has its result in
//     Response.Limited.
//  3. Listen for the connections of the daemon: they come from the helper
//     on the gVisor backend (guestproto.ConnsFDFlag), and from a vsock
//     listener in a microVM.
//  4. Run the boot steps: install the Sandpit CA certificate, make or
//     change the agent user so that it has the host UID, make the working
//     folder, write the Git identity, make the SSH agent socket
//     (guestproto.SSHAgentSocket) when Config.SSHAgent is set, start the
//     BROWSER shim (guestproto.BrowserShim) when Config.Browser is set,
//     write the seed files of Config.Seeds (seed.go), then the keys of
//     Config.TOMLKeys (tomlkeys.go) and then the agent files of
//     Config.Files (agentfiles.go), and start the display supervisor when
//     Config.Display is set (display.go).
//  5. Start the agent in a PTY when Config.AgentAutostart is set.
//
// An error in a boot step goes to the log, and the other steps still run.
// The agent answers hello, health and shutdown at once. Other calls wait
// until the boot steps of step 4 end, for at most 5 minutes.
//
// # Calls
//
// The agent serves the exec, PTY, file copy, process lookup, health and
// shutdown calls. It also serves the optional calls of package guestproto:
//
//   - OpPortForward (portfwd.go) connects to a TCP port on a loopback
//     address of the guest. Then it carries the data in forward frames.
//   - OpSSHAgentAccept (sshagent.go) gives the next guest connection to
//     the SSH agent socket to the daemon.
//   - OpBrowserAccept (browser.go) gives the next URL of the BROWSER shim
//     to the daemon, and gives the result of the daemon to the shim.
//   - OpAgentFiles (agentfiles.go) merges JSON keys into the agent files
//     in the home folder of the agent user.
//   - OpFSEvents (fsreplay.go) replays batches of host file events, so
//     that file watchers in the guest see the host changes.
//   - OpSSHServe (sshd.go) is the SSH server of the guest for one SSH
//     connection of the daemon: sessions with a shell, a command or SFTP
//     (sftp.go), and forwards to the loopback addresses of the guest.
//   - OpDisplayStatus and OpDisplayConnect (display.go) give the state of
//     the virtual display, and connect a stream to its VNC server.
//   - OpQuiesce (quiesce.go) ends all processes before a stop, while the
//     daemon counts the work that is only on the sandbox disk.
//   - OpDiskBuild (diskbuild.go) unpacks the image layers into the new
//     base disk of a template. Only a builder VM serves it, and a builder
//     VM serves no other call but hello, health and shutdown.
//
// A feature file calls registerFeature from an init function when its call
// works. The hello and health answers list the features in
// Response.Features. Only a builder VM also lists
// guestproto.FeatureDiskBuild. The answers list the features that work
// only in part in Response.Limited, for example
// guestproto.LimitedDockerNetwork.
//
// As PID 1 the agent also reaps orphan processes. In a microVM it powers
// the VM off at the end.
package agent

// Main runs sandpit-init and returns the exit code.
func Main(args []string) int { return main(args) }
