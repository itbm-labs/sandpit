// Package sshagent is the filter agent of SSH agent forwarding. It connects
// a guest SSH client to the SSH agent of the host user, and it limits what
// the guest can do with that agent.
//
// # Host socket
//
// Discover finds the agent socket of the host user. The daemon never reads
// SSH_AUTH_SOCK from its own environment, because that value can be old or
// come from another session. Discover uses the ssh_agent.socket setting when
// it is set. Otherwise it tries a fixed list of known sockets, in this order,
// and uses the first one that passes the checks:
//
//  1. $XDG_RUNTIME_DIR/ssh-agent.socket (the ssh-agent user service of
//     systemd).
//  2. $XDG_RUNTIME_DIR/gcr/ssh (GNOME Keyring 46 and later).
//  3. $XDG_RUNTIME_DIR/keyring/ssh (older GNOME Keyring).
//  4. $XDG_RUNTIME_DIR/gnupg/S.gpg-agent.ssh (GnuPG).
//  5. ~/.1password/agent.sock (1Password).
//  6. ~/.bitwarden-ssh-agent.sock (Bitwarden).
//  7. On macOS only: the value of "launchctl getenv SSH_AUTH_SOCK".
//
// With no XDG_RUNTIME_DIR on Linux, the list uses /run/user/<uid> when that
// folder exists.
//
// Each check runs again for each connection to the host agent:
//
//   - The path is a socket, and the daemon user owns it.
//   - The folder of the socket belongs to the daemon user or to root. The
//     group and other users cannot write to it.
//   - The process that serves the socket runs as the daemon user or as root.
//     On Linux the check uses SO_PEERCRED. On macOS it uses LOCAL_PEERCRED.
//
// These checks stop a connection to a false agent that another local user
// puts in place. Root can read the keys of each user, so a root agent
// process passes.
//
// # Windows
//
// On Windows, the list starts with the named pipe of the OpenSSH agent,
// \\.\pipe\openssh-ssh-agent (OpenSSHPipe). The ssh_agent.socket setting
// can also name a pipe (\\.\pipe\NAME). Windows has no user IDs, so a
// socket path fails the checks. For each connection to a pipe, the process
// that serves the pipe must run as the daemon user, with a token that is
// not restricted, not in an AppContainer, and of Medium integrity or
// higher. The other accepted process is the ssh-agent service of
// Windows: it runs as LocalSystem, and its program is
// %SystemRoot%\System32\OpenSSH\ssh-agent.exe. When the daemon may not
// read the token of the process, the service manager must show that the
// process is the running ssh-agent service with this account and this
// program. Windows reads no public key files for a key selection, so
// select keys by fingerprint or comment.
//
// # Filter
//
// The daemon opens one connection to the host agent for each guest
// connection. A Filter wraps that connection and implements
// agent.ExtendedAgent. Serve reads the agent messages of the guest and sends
// them to the Filter:
//
//   - A list request gets only the keys that the sandbox selects. A key is
//     selected by its SHA256 fingerprint, by its exact comment, or by the
//     path of its public key file.
//   - A sign request goes to the host agent only for a selected key. A
//     Confirmer can ask the user before each signature. A "sandbox" answer
//     keeps a grant for the key in Grants, so that the next signature with
//     that key needs no question.
//   - The extension session-bind@openssh.com goes to the host agent. Before
//     that, the Filter checks the signature of the server host key in it. A
//     request with a bad signature does not reach the host agent. The Filter
//     keeps the server host key, so that the question can show the server of
//     a login.
//   - Only the RSA SHA-2 flags of a sign request go to the host agent.
//   - Requests to add, remove or lock keys, smartcard requests, protocol 1
//     requests and all other extensions get SSH_AGENT_FAILURE. They never
//     reach the host agent.
//
// Serve refuses an agent message that is larger than MaxFrame (256 KiB),
// and then stops.
//
// # Guest data
//
// All data from the guest is untrusted. ParseSignData reads the data to sign
// for display only: the user name of an SSH login, or the namespace of an
// SSHSIG signature (for example "git" for a Git commit). ParseSessionBind
// reads the data of session-bind@openssh.com. Text from the guest goes
// through cleanText and has a length limit before it goes into a SignRequest.
//
// The OnSign callback reports each sign request with the key, the purpose
// and the decision. No callback, event, log or error contains the data to
// sign or the signature.
package sshagent
