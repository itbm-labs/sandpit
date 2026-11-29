# Security model

This page describes what Sandpit protects, how it protects it, and the
risks that stay. It also tells you what the current release does and does
not protect against. To report a vulnerability, read
[SECURITY.md](../SECURITY.md).

## Assets and attacker

Sandpit treats the agent, and all code that it runs, as hostile. This
includes the packages that the agent installs, the containers that it
starts, and the content that it reads from the network.

Sandpit protects these assets:

- the files of the host,
- the credentials of the host,
- the host network and the networks that the host can reach,
- the other sandboxes.

Sandpit does not protect the workspace from the agent in direct mode. The
agent can change workspace files by design. Use Git to review and undo the
changes. Clone mode keeps the host repository read-only, and you fetch the
commits of the agent. Review mode (phase 3) gives more recovery options.

## Threat model

The table shows the controls of the current release. Controls of later
phases have their phase.

| Threat | Controls | Residual risk |
| --- | --- | --- |
| Escape from the guest to the host | On a Linux host with KVM: a microVM with its own kernel behind hardware virtualisation (libkrun). On other Linux hosts: the gVisor user-space kernel. A jailed helper process for each sandbox, with Landlock and seccomp (also for the system calls of other architectures), in its own network namespace. As root, the gVisor helper keeps no capabilities but `CAP_KILL`. User namespaces with no root. See [gVisor and virtual machines](#gvisor-and-virtual-machines). | A bug in KVM, libkrun, gVisor or the host kernel. gVisor gives a weaker boundary than a virtual machine. With no Landlock in the kernel, only seccomp restricts a rootless helper (`helper-jail`). A daemon that runs as root gives the guest the user IDs of the host, so root in the sandbox makes root files, setuid programs included, in the workspace and the mounts (`file-ownership`). |
| Read of host files | Only the workspace and the mounts that you give are visible. | The agent can read all workspace files, `.env` files included. |
| Code that runs on the host later | Host-side checks of the Git hooks and config of each Git directory that the sandbox can write, submodules and nested repositories included. Clone mode: the host repository is read-only in the sandbox, and a fetch writes only `refs/remotes/sandpit-<name>/*`. Review mode (phase 3). | You can still run changed build scripts, for example npm scripts or a `Makefile`. Review them first. A Git directory past the search limits gets an alert, not a check. In clone mode, the commits that you fetch and merge can contain such changes. |
| Theft of credentials | Placeholders in the guest, injection on the host, removal of secrets from responses, and blocks for misuse. A custom secret goes only into HTTPS requests to its one host. For Amazon Bedrock, the gateway signs each request again with SigV4, so the guest never gets the AWS key. When two services bind one host, only one service writes its value into a request. | The agent can use a credential with its bound hosts, for example to spend API credit. HTTP path rules reduce this risk. Sandpit has no rate limit for a binding. A server that sends a value back in another encoding, for example the base64 form of an `Authorization: Basic` header, can show the value to the guest. |
| Data exfiltration | Deny-by-default egress, DNS filtering, and an audit record for each connection. | Data can leave through an allowed host. HTTP rules, for example a deny for `POST` to a paste API, reduce this risk. |
| Access to the host network | Loopback, private, link-local and metadata ranges are blocked. Host ports need a rule. | Hosts on your intranet that a rule allows. |
| Traffic of containers in the sandbox | Containers use the gateway of the sandbox. On gVisor, a source NAT rule in the guest gives their traffic the address of the guest. | The policy log cannot tell which container made a connection. |
| Attack on another sandbox | A separate helper, disk, network namespace and gateway for each sandbox. The gateway refuses the host address of each published port (`builtin:published-port`), also for a stopped sandbox. | None known in the design. |
| Use of the SSH keys of the host | SSH agent forwarding is off by default. A filter agent on the host shows the guest only the keys that you select, and refuses requests to add, remove or lock keys. By default, each signature waits for your approval. | A program in the sandbox can use an allowed signature to log in to each server that the policy allows. An approval with the scope `sandbox` allows the key until the sandbox stops. With `--ssh-confirm=false`, the guest can sign at any time. The guest supplies the purpose, the user name and the server host key in the approval. |
| Access to a published port | A published port listens on `127.0.0.1` by default. Only the API and the CLI publish ports. The guest agent connects only to the loopback address of the guest. | Other users and programs of the host can connect to a loopback port. On another host address, other computers can connect. Browsers send the cookies of other local services on the same host name to the server in the sandbox. |
| Use of the daemon API from a guest | The socket is never in a guest. The gateway has no route to it. The daemon checks the peer credentials of each connection. | Other processes of the same host user can use the API, as with the Docker socket. |
| A malicious template | A signed base template. Sandpit builds the agent templates on your computer from files in the Sandpit binaries, and the daemon never pulls an official agent template name. Kits with an approval for each capability come in phase 4. | Sandpit does not check template signatures when it pulls. A template that you choose runs with the rights of a sandbox. |
| Abuse of resources | A CPU, memory and disk limit for each sandbox. A microVM has the CPUs and the memory of the limits, and a disk of the size of the disk limit. On gVisor, a process limit also applies, and with no root a systemd user scope applies the CPU, memory and process limits. On gVisor, the daemon checks the disk use and stops a sandbox above its disk limit. | On gVisor with no root and no systemd user manager with cgroup v2, a sandbox has no CPU, memory or process limits. On the gVisor backend the sandbox disk has no fixed size: a sandbox can write more than its limit between two disk checks (at most 30 seconds apart, less near the limit) before the daemon stops it. A sandbox can load the shared host network link. |
| Manipulation of the user | Approval prompts show the exact scope, default to "once" and warn about wildcards. The daemon limits the number of prompts. | A user can approve a broad rule. |

## Rules for the code

- **Data from a guest is untrusted.** This includes network frames, guest
  agent replies, tar streams for `sandpit cp`, URLs and file paths. It also
  includes the data of published ports, the SSH agent requests and the
  process data of the guest socket, the answers to file event batches, and
  the output of `git upload-pack` in clone mode. `sandpit cp` from a
  sandbox refuses path traversal, links that point out of the target
  folder, more than one top entry, and links that the sandbox can make at
  the destination (see [Copy files](workspaces.md#copy-files)).
- **No secret in logs.** The proxy removes auth headers and known secret
  values from all logs and events. Logs record only the names of the
  headers that the proxy changed.
- **The CA key stays in the secret store.** Leaf certificates are valid for
  24 hours and stay only in memory.
- **The daemon runs as the user, not as root.** The gVisor backend uses the
  `newuidmap` and `newgidmap` helpers for user namespaces. A daemon that
  runs as root works, but the sandbox then has no user namespace: the files
  that root makes in the sandbox belong to root on the host and can have
  the setuid bit. The backend shows `file-ownership` as a limited feature
  in this mode.
- **The helper does not trust its runtime folder.** The helper can write
  to its runtime folder, so the daemon never follows a symbolic link there
  and reads only regular files from it.
- **Each parser of guest data has a fuzz test.** This includes the frame
  input, the DNS server, the HTTP and TLS sniffers, the guest agent protocol,
  the tar extraction, the port forward frames, the SSH agent filter, the
  file event batches and the output of `git upload-pack` in the Git remote
  helper.
- **Releases are reproducible and signed.** Each release has an SBOM and a
  Sigstore signature. An external security audit comes before version 1.0.
- **No telemetry.** Sandpit sends no telemetry.

## gVisor and virtual machines

The current release has two backends for Linux. The backend `auto` selects
the libkrun microVM backend when the host has KVM, and gVisor on the other
hosts. `sandpit inspect NAME` shows the backend of a sandbox.

gVisor is a user-space kernel. It receives the system calls of the sandbox
and implements them, so the sandbox does not use the host kernel directly.
gVisor itself uses a small set of host system calls, under seccomp.

A virtual machine gives a stronger boundary. The guest then has its own
kernel behind hardware virtualisation, and an attacker must find a bug in
the hypervisor or the VMM. In gVisor, a bug in gVisor or in the host system
calls that gVisor uses can be enough.

Use a microVM backend for agents that you do not fully trust. On a host
with no KVM, use the gVisor backend, but do not use it as your only
protection against a skilled attacker who targets you.

### The libkrun helper

On the libkrun backend, the helper process of each sandbox holds the
microVM:

- The helper runs in its own network namespace with no network card. The
  only network card of the guest connects to the user-space network stack
  of the helper, so all traffic goes to the gateway. The TSI network of
  libkrun, which sends guest sockets to the host network, is always off.
- Before the microVM starts, the helper applies Landlock and seccomp to
  itself. Landlock gives it access only to the libraries, the disks and the
  shared folders of the sandbox, its runtime folder and `/dev/kvm`.
- A rootless helper keeps no capabilities. Its user namespace maps only
  your user and your group. A helper of a root daemon keeps the
  capabilities that virtio-fs needs to make files with the owner that the
  guest asks for (`CAP_CHOWN`, `CAP_DAC_OVERRIDE`, `CAP_FOWNER`,
  `CAP_FSETID`, `CAP_SETGID` and `CAP_SETUID`).
- The guest unpacks the layers of a template in a builder VM. The host
  does not unpack the layers.

### The vz backend on macOS

The vz backend is in the code, but the releases do not contain it yet (see
[macOS](install.md#macos)). Its helper starts the microVM with
Virtualization.framework. Then it applies a Seatbelt profile to itself: no
new processes, no launchd jobs, no applications through LaunchServices, no
Apple events, no signals to other processes and no IP network. The helper
can write only in its runtime folder, and it cannot read in `/Users` and
`/Volumes` outside the folders of the sandbox.

- macOS has no network namespaces. Until the profile applies, the helper
  has the network of your user.
- A process of Virtualization.framework, not the helper, serves the shared
  folders. macOS can ask you for permission when a workspace is in
  Documents, Desktop, Downloads or iCloud Drive.

## Clone mode

In clone mode, the host repository is read-only in the sandbox, at
`/run/sandbox/source`. The agent works in a private clone on the sandbox
disk.

- The guest cannot write the files or the Git directory of the host
  repository.
- You get the work of the agent with `git fetch sandpit-<name>` on the
  host. The Git remote helper `git-remote-sandpit` runs on the host and
  connects only to `git upload-pack` in the sandbox. A push to the sandbox
  is refused.
- A fetch writes only `refs/remotes/sandpit-<name>/*`, and it gets no tags.
- The helper removes terminal escape sequences and control characters from
  the messages of the guest, and from the ref names.
- Git on the host does not check the objects of a fetch by default. Set
  `git config fetch.fsckObjects true`. See
  [Get the commits of the agent](workspaces.md#get-the-commits-of-the-agent).
- Sandpit does not set `protocol.sandpit.allow`. Git then allows the
  `sandpit::` transport only for the commands that you run, so a
  `.gitmodules` file cannot make Git connect to a sandbox.

Review the commits before you merge them, as for each other remote.

## SSH agent forwarding

SSH agent forwarding is off by default. To turn it on, give `--ssh-agent`
and one or more `--ssh-key` options when you make the sandbox. See
[SSH agent forwarding](credentials.md#ssh-agent-forwarding).

- The private keys stay in the agent of the host. The guest gets a socket
  to a filter agent on the host.
- The guest sees and uses only the keys that you select.
- The filter refuses the requests that add, remove or lock keys, smartcard
  requests and all extensions except `session-bind@openssh.com`.
- By default, each signature waits for your approval. The approval shows
  the key, the purpose and the guest process. The guest supplies the
  purpose, the user name and the server host key, so do not trust them
  fully.
- The daemon checks the owner of the socket of the host agent, and of the
  process that serves it, before each connection.
- No event, log line or error contains the data to sign or the signature.

## Published ports

A published port lets programs on the host, or on other computers, send
data to a server in the sandbox. See [Security of published ports](ports.md#security).

- A port listens on `127.0.0.1` by default. Other users of the host can
  connect to it.
- The guest cannot publish a port. Only the API and the CLI can.
- The connections of a published port do not go through the gateway. The
  gateway refuses a connection from a sandbox to the host address of a
  published port, so no sandbox can reach another sandbox.
- The daemon does not read or keep the data of a connection.

## File events

In direct mode, the daemon watches the host folders of a sandbox, and the
guest agent replays the changes. See [File watchers](workspaces.md#file-watchers).

- The daemon opens each folder through `/proc/self/fd` and never follows a
  symbolic link. No name of a host file outside the workspace and the
  extra folders goes to the guest.
- The daemon does not watch read-only mounts.
- The guest replays a change only as an open and a close of the file, and
  a change of the mode to the same mode. It works through a root folder
  handle, so it cannot leave the folder of a mount. The replay does not
  change the data of a file.
- The daemon reads the answer of the guest to each batch with size limits,
  and treats it as untrusted.

## Docker in the sandbox

On gVisor, `sandpit-init` turns on IP forwarding in the guest and adds a
source NAT rule, so that containers on a Docker bridge network can connect
out. The rule is only in the guest. The gateway, the policy and the policy
log treat this traffic as traffic of the sandbox. The policy log cannot
tell which container made a connection.

Containers do not trust the Sandpit CA. HTTPS from a container to a host
that the gateway decrypts fails, so the container cannot use an injected
credential.

## What Sandpit protects against

- The agent deletes or changes files outside the workspace and the mounts.
- The agent reads your SSH keys, your cloud credentials or other files in
  your home folder.
- The agent reads the real value of an API key or a token that Sandpit
  injects.
- The agent sends an injected secret, or its placeholder, to another host.
- The agent connects to a host that the policy does not allow, also from a
  container in the sandbox or with no proxy settings.
- The agent uses DNS queries to send data to a domain that the policy does
  not allow (`balanced` and `deny-all`).
- The agent connects to your router, your intranet, a cloud metadata
  service or a port on the host without a rule.
- The agent adds a Git hook in the workspace that runs on the host.
- The agent reaches the Sandpit API or another sandbox, also through a
  published port of the other sandbox.
- The agent signs with an SSH key that you did not select, or with no
  approval when the approvals are on.
- The agent changes the host repository in clone mode.

## What Sandpit does not protect against

- **Data that leaves through an allowed host.** For example, the agent can
  use the `github` secret. It can then push to each repository that your
  token can write to. Use a fine-grained token with access to one
  repository, and HTTP rules. See
  [HTTP method and path rules](network-policy.md#http-method-and-path-rules).
- **Use of a credential with its own host.** The agent can use your API key
  as much as it wants. Set spending limits with your provider.
- **A server that sends a secret back in another encoding.** The gateway
  removes the real values from responses, also with their JSON and form
  escapes. It does not remove a value in another encoding. For example, if
  a host with a binding sends back the `Authorization: Basic` header that
  the gateway wrote, the guest can decode the value.
- **Use of an allowed SSH signature.** A program in the sandbox can use a
  signature to log in to each server that the policy allows. Select only
  the keys that the sandbox needs, and keep the approvals on.
- **Other users of the host and published ports.** Each user of the host
  can connect to a published port on `127.0.0.1`. On a shared host, make
  the server in the sandbox ask for a password or a token.
- **Changes in the workspace.** The agent can change or delete all
  workspace files. It can also add code that runs when you build or test on
  the host. Review the changes before you run them.
- **Dangerous Git configuration.** The daemon sends an alert for dangerous
  Git config keys, but it does not remove them. Read the alert before you
  run Git on the host. See [Protected Git paths](workspaces.md#protected-git-paths).
- **A bug in gVisor, in the virtual machine monitor or in the host
  kernel.** See [gVisor and virtual machines](#gvisor-and-virtual-machines).
- **Changes in the commits of a clone.** In clone mode, the commits that you
  fetch and merge can change build scripts and hooks of the repository.
  Review them before you merge them.
- **CPU, memory and process use with no systemd.** On gVisor with no
  root, the limits need cgroup v2 and the systemd user manager. With no
  such host support, a gVisor sandbox has no CPU, memory or process
  limits.
- **Other programs of your user.** Each process of your host user can use
  the API socket and read the Sandpit files.
- **Secrets in the file store.** On a host with no Secret Service and no
  `systemd-creds` that works for the daemon, the secret file is not
  encrypted. It has mode 0600. A daemon with no root needs systemd 256 or
  later for `systemd-creds --user`.
- **TLS on intercepted hosts.** For hosts with a credential or an HTTP rule,
  the daemon decrypts the traffic on the host. The daemon can see the
  requests to these hosts. It does not log their headers or bodies.
- **Approvals that you give.** An approval can add a broad rule. Read the
  scope and the warning of each approval.
- **DNS rebinding through an upstream proxy.** With an upstream proxy, the
  daemon resolves each host name on the host first. It refuses the name
  when an address is private and no IP or CIDR rule allows it, or when an
  IP or CIDR deny rule matches an address. Then it sends the name to the
  proxy, and the proxy resolves the name again. A DNS answer that changes
  between the two lookups can send the connection to a private address or
  to a denied range. The rules of your proxy then apply.
- **WebSocket messages on intercepted hosts.** The daemon removes secret
  values from HTTP responses, but not from WebSocket messages after the
  upgrade.

## Recommendations

1. Use `deny-all` and explicit rules for sensitive work.
2. Give each sandbox only the secrets that it needs. Use sandbox secrets in
   place of global secrets where possible.
3. Use tokens with small scopes, for example fine-grained GitHub tokens.
4. Add HTTP rules for code hosts and for APIs that accept uploads.
5. Keep approvals off for unattended runs.
6. Watch `sandpit policy log --follow` when an agent works on sensitive
   code.
7. Review the changes of the agent before you build or run them on the
   host. Use clone mode when you want to review commits before they reach
   your repository.
8. Forward the SSH agent only when the sandbox needs it. Select only the
   keys that it needs, and keep the approval for each signature.
9. Publish ports only on `127.0.0.1`, and remove them when you do not need
   them.
10. Verify the signatures of releases and templates.
11. Update Sandpit and the templates regularly. CI builds the base template
    again each week. See
    [Security updates of the base template](templates.md#security-updates-of-the-base-template).
