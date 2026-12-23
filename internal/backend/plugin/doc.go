// Package plugin is the host side of the driver plug-ins: it gives the
// daemon a backend.Driver for each program of the drivers.plugins setting.
//
// A driver plug-in is a separate program that serves the protocol of
// package pkg/driverplugin over gRPC with hashicorp/go-plugin. New starts
// the program and keeps it running:
//
//   - It refuses a program whose SHA-256 digest is not the digest of the
//     settings.
//   - It starts the program with a clean environment: PATH has a fixed
//     value, and only HOME, TMPDIR and XDG_RUNTIME_DIR come from the
//     daemon (on Windows: the system folders, TEMP, TMP, USERPROFILE,
//     LOCALAPPDATA and ProgramData). Options.Env adds other variables.
//     go-plugin adds its own variables, for example the handshake cookie.
//   - The plug-in must serve gRPC on a Unix socket in a new folder in
//     Options.SocketDir (the PluginsDir of the daemon). The driver refuses
//     a TCP address and a socket in another folder before it connects.
//     The driver does not start the plug-in when the socket path can be
//     longer than a Unix socket address allows (107 bytes on Linux, 103
//     bytes on macOS).
//     go-plugin has no Unix sockets on Windows, so on Windows the driver
//     accepts a TCP address on the loopback interface. On all systems
//     the connection uses mutual TLS with a new certificate for each
//     start (go-plugin AutoMTLS).
//   - It sends the host information (driverplugin.Host) and reads the kind
//     and the capabilities of the plug-in.
//   - It watches the process. When the process stops, or does not answer
//     the gRPC health check 3 times, the driver sends the alert
//     driver-plugin and starts the program again. It starts the program
//     again only once in RestartWindow: when the program stops again in
//     that time, the driver sends the alert again and stays failed until
//     the daemon starts again. A call that can run twice with no harm
//     (for example Status) waits for the new process and runs again.
//   - Close stops the program. The helpers and the guests of the
//     sandboxes keep running: a plug-in must start them as separate
//     processes. On Linux, the program also gets SIGKILL when the daemon
//     stops without Close.
//
// The driver treats the plug-in as trusted code, like a built-in driver,
// but it checks all data from it. All text from the plug-in is clean (no
// control characters, a length limit) before it goes into an error, a log
// line or an event. The Endpoints of a sandbox must be sockets in the
// runtime folder of the sandbox: the driver opens each folder of the path
// with no symbolic link, and refuses a file that is not a socket. The
// socket must belong to the daemon user or to root. The helper must send
// the plug-in name as the Backend of its hello, and the ID of the
// sandbox. The disk file of a sandbox (backend.DiskMover) must be in the
// data folder of the sandbox.
//
// Driver.Backend returns the backend.Driver for the daemon. It implements
// backend.ChangeExporter, backend.ReviewReader and backend.DiskMover only
// when the plug-in has the capability. backend.DiskImager,
// backend.DeviceDiskLimit and templates.DiskBuilder follow the
// capabilities base_disk, device_disk_limit and disk_build. RemoveTree
// uses the plug-in when it has the capability tree_remove, and otherwise
// removes the folder in the daemon.
//
// The standard error of the plug-in goes to the log file <name>.log in
// Options.SocketDir (at most 1 MiB, and one older file <name>.log.1), and
// as clean lines to the daemon log. The daemon log never gets the
// arguments of the plug-in.
package plugin
