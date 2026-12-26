# Security model

This page describes what Sandpit protects, how it protects it, and the
risks that stay. It also tells you what this version does and does not
protect against. To report a vulnerability, read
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
commits of the agent. Review mode keeps the changes of the agent on the
sandbox disk, and you apply only the changes that you accept. See
[Review mode](#review-mode).

## Threat model

The table shows the controls of this version.

| Threat | Controls | Residual risk |
| --- | --- | --- |
| Escape from the guest to the host | On a Linux host with KVM: a microVM with its own kernel behind hardware virtualisation (libkrun). On other Linux hosts: the gVisor user-space kernel. A jailed helper process for each sandbox, with Landlock and seccomp (also for the system calls of other architectures), in its own network namespace. As root, the gVisor helper keeps no capabilities but `CAP_KILL`. In review mode, the gVisor helper has a small child process that makes the kernel look for changed files again. This process keeps only `CAP_SYS_ADMIN` and has no Landlock rules. Its seccomp filter lets it read, write and reconfigure its one overlay, and refuses all other work, such as to open files, to mount or to start a process. User namespaces with no root. On macOS: a microVM of Virtualization.framework (vz), with a Seatbelt profile on the helper. On Windows: a microVM of OpenVMM on the Windows Hypervisor Platform, in a restricted process with no network card. See [gVisor and virtual machines](#gvisor-and-virtual-machines). | A bug in KVM, libkrun, gVisor, Virtualization.framework, the Windows Hypervisor Platform, OpenVMM or the host kernel. gVisor gives a weaker boundary than a virtual machine. With no Landlock in the kernel, only seccomp restricts a rootless helper (`helper-jail`). A daemon that runs as root gives the guest the user IDs of the host, so root in the sandbox makes root files, setuid programs included, in the workspace and the mounts (`file-ownership`). On Windows without AppContainer, an attacker in the OpenVMM process keeps some rights of your user (see [The openvmm backend on Windows](#the-openvmm-backend-on-windows)). |
| Read of host files | Only the workspace and the mounts that you give are visible. | The agent can read all workspace files, `.env` files included. `--shadow '.env*'` hides files from an agent that reads too much, but not from hostile code. See [Shadow files](workspaces.md#shadow-files). |
| Code that runs on the host later | Host-side checks of the Git hooks and config of each Git directory that the sandbox can write, submodules and nested repositories included. The daemon undoes a dangerous change, and keeps a copy. At the end of a session, Sandpit tells you about other files that run programs on the host, for example `.vscode/tasks.json` and `.envrc`. See [Files that run on the host](#files-that-run-on-the-host). Clone mode: the host repository is read-only in the sandbox, and a fetch writes only `refs/remotes/sandpit-<name>/*`. Review mode: the changes stay on the sandbox disk until you apply them, and the apply refuses `.git` paths, links out of the workspace and special files (see [Review mode](#review-mode)). | You can still run changed build scripts, for example npm scripts or a `Makefile`. Review them first. A Git directory past the search limits gets an alert, not a check. In clone mode, the commits that you fetch and merge can contain such changes. In review mode, the changes that you apply can contain such changes. |
| Theft of credentials | Placeholders in the guest, injection on the host, removal of secrets from responses, and blocks for misuse. A custom secret goes only into HTTPS requests to its hosts, and by default only into the headers. For Amazon Bedrock, the gateway signs each request again with SigV4, so the guest never gets the AWS key. When two services bind one host, only one service writes its value into a request. OAuth tokens stay on the host: the guest gets placeholders, and only the host refreshes a token (see [OAuth logins and the browser shim](#oauth-logins-and-the-browser-shim)). The registry mirror keeps the registry credentials of the host in the daemon (see [Registry mirror](#registry-mirror)). A credential helper gives a value from a password manager on the host, and the value stays in the memory of the daemon (see [Credential helpers](#credential-helpers)). A rate limit for each binding stops a sandbox that uses a credential too often (see [Rate limits of credentials](#rate-limits-of-credentials)). | The agent can use a credential with its bound hosts, for example to spend API credit. HTTP path rules and rate limits reduce this risk. Sandpit sets no rate limit by default. A server that sends a value back in another encoding, for example the base64 form of an `Authorization: Basic` header, can show the value to the guest. The agent can pull the private images that your registry credentials allow through the mirror. |
| Data exfiltration | Deny-by-default egress, DNS filtering, and an audit record for each connection. With `credentials.only_injected`, the model APIs and the code hosts take only the credentials that the gateway writes. | Data can leave through an allowed host. With the default settings, the agent can also use the key of an attacker with a model API or a code host for which you set no secret. See [Keys that are not yours](network-policy.md#keys-that-are-not-yours). HTTP rules, for example a deny for `POST` to a paste API, reduce this risk. |
| Access to the host network | Loopback, private, link-local and metadata ranges are blocked. Host ports need a rule. | Hosts on your intranet that a rule allows. |
| Traffic of containers in the sandbox | Containers use the gateway of the sandbox. On gVisor, a source NAT rule in the guest gives their traffic the address of the guest. | The policy log cannot tell which container made a connection. |
| Attack on another sandbox | A separate helper, disk, network namespace and gateway for each sandbox. The gateway refuses the host address of each published port (`builtin:published-port`), also for a stopped sandbox. | None known in the design. |
| Use of the SSH keys of the host | SSH agent forwarding is off by default. A filter agent on the host shows the guest only the keys that you select, and refuses requests to add, remove or lock keys. By default, each signature waits for your approval. | A program in the sandbox can use an allowed signature to log in to each server that the policy allows. An approval with the scope `sandbox` allows the key until the sandbox stops. With `--ssh-confirm=false`, the guest can sign at any time. The guest supplies the purpose, the user name and the server host key in the approval. |
| Access to a published port | A published port listens on `127.0.0.1` by default. Only the API and the CLI publish ports, unless `ports.auto_publish` is `on`. The guest agent connects only to the loopback address of the guest. | Other users and programs of the host can connect to a loopback port. On another host address, other computers can connect. Browsers send the cookies of other local services on the same host name to the server in the sandbox. |
| Use of the daemon API from a guest | The socket is never in a guest. The gateway has no route to it. The daemon checks the peer credentials of each connection. On Windows, the API is a named pipe that only your user and LocalSystem can open, and the daemon refuses restricted and AppContainer clients (see [The API on Windows](#the-api-on-windows)). The gateway refuses each connection from a sandbox to the TLS listener and to the HTTP listener of the daemon (`builtin:daemon-api`). The daemon also refuses a kit host port (`host-port@1`) to these listeners. | Other processes of the same host user can use the API, as with the Docker socket. |
| Use of the daemon API from another computer | The remote socket, the TLS listener and the HTTP listener need a token for each request. The TLS listener also needs a client certificate of the daemon CA. The HTTP listener is only on a loopback address, and it is off by default. A token has a scope (`read`, `run` or `admin`), and a `run` token has more limits. After 20 failed authentications from one source in a minute, the daemon blocks that source for 30 seconds. See [Remote access](#remote-access). | A token with the `admin` scope can do all that the local user can do. A stolen token, or a stolen client bundle, works until it expires or you revoke it. |
| A malicious template or kit | Signed base templates. A release of Sandpit pins them by digest, so the registry can give another image only when you ask for a newer build. The daemon makes the agent templates on your computer. It accepts only the packages with the checksums in the Sandpit binaries, runs no program from them, and never pulls an official agent template name. For an [agent version](templates.md#agent-versions) that is not the pinned version, the checksums come from the vendor through HTTPS, and the daemon records them. A kit gets only the permissions that you approve: a create with new permissions waits for a kit approval or needs a grant. The workload of a kit runs with the default capabilities of Docker and a seccomp filter. See [Kits](#kits). | The Sandpit project does not review an agent version that is not the pinned version: with the setting `latest`, new sandboxes get each new version of the vendor. Sandpit checks the signature of a template or a kit only when a rule of the setting `signatures` or of the organisation policy names it (see [Signatures](configuration.md#signatures)). A template or a kit that you choose runs with the rights of a sandbox. The install hooks of a kit have no confinement in the guest. |
| A malicious MCP server or tool result | The credentials of a remote server stay on the host. A local server runs in a helper sandbox, never on the host. The gateway removes known credential values from the answers, and blocks a secret in tool arguments. Sampling and elicitation are off by default. See [MCP servers](#mcp-servers). | A tool result can hold text that tells the agent to do something (prompt injection). The gateway finds a credential value only in its plain and JSON forms. |
| A changed or missing organisation policy | A minisign signature, owner checks of the files, a serial and an expiry date. When the bundle is not valid or expired, Sandpit fails closed. See [Organisation policy](#organisation-policy). | A user with administrator rights, or a user who runs a changed Sandpit program. |
| Code that the daemon runs on the host | Only the settings file can add driver plug-ins and lifecycle hooks. Only the settings file and the organisation policy can add decision hooks. The daemon runs a credential helper only from the folders of the settings and from its own folder. The daemon checks the owner and the mode of each program before it runs it, and gives it a small environment. A plug-in must have the SHA-256 digest of the settings. See [Credential helpers](#credential-helpers), [Driver plug-ins](#driver-plug-ins) and [Hooks](#hooks). | These programs are trusted code. They run as the daemon user, with all the rights of that user. |
| Data that goes to an event sink | A record keeps only the fields that the daemon knows are safe: never a secret value, a token, a header value or the query of a URL. The credentials of a sink stay in the secret store. See [Event sinks](#event-sinks). | The receiver of a sink sees the names of sandboxes, hosts, paths and decisions. |
| SSH from an editor into a sandbox | No network listener. Access to the daemon API is the authentication. No agent forwarding through the editor, and `ssh -L` reaches only the loopback addresses of the sandbox. See [SSH and editors](#ssh-and-editors). | A hostile sandbox can try to attack the editor through its remote connection. |
| Secrets in a saved template | A save leaves out the files of agent logins, removes the Sandpit CA and the mirror settings, and looks for the secret values that Sandpit knows. A finding stops the save. See [Template saves](#template-saves). | The save finds only the values that Sandpit knows. It does not find a secret that you typed into the sandbox. |
| A URL from the sandbox in the host browser | The browser shim sends each URL to the daemon. The daemon opens only HTTPS URLs that the policy allows. It asks you about each URL that is not a login URL of a service of the sandbox, unless you allowed the host for the sandbox before. See [OAuth logins and the browser shim](#oauth-logins-and-the-browser-shim). | A page that you approve opens with the cookies and the logins of your host browser. |
| A changed environment file | `sandpit env up` shows a plan and asks for trust when the file or its real paths change. See [Environment files](#environment-files). | A user can trust a file without a check. `--yes` trusts the file with no question. |
| Attack on the desktop app | No network port, a strict Content-Security-Policy, plain text for all data from a sandbox, and a native question before a link opens. See [Desktop app](#desktop-app). | Other processes of your user can call some D-Bus interfaces of the app on Linux. |
| Abuse of resources | A CPU, memory and disk limit for each sandbox. A microVM has the CPUs and the memory of the limits, and a disk of the size of the disk limit. On gVisor, a process limit also applies, and with no root a systemd user scope applies the CPU, memory and process limits. On gVisor, the daemon checks the disk use and stops a sandbox above its disk limit. When the user starts such a sandbox again, it can write a margin of at most 1 GiB. The sandbox cannot start itself. On Windows, a job object limits the helper and `openvmm.exe` to two processes and to the guest memory plus 1 GiB. | On gVisor with no root and no systemd user manager with cgroup v2, a sandbox has no CPU, memory or process limits. On the gVisor backend the sandbox disk has no fixed size: a sandbox can write more than its limit between two disk checks (at most 30 seconds apart, less near the limit) before the daemon stops it. A check does not count the files again when the sandbox was idle, or when the count takes long, and the host did not lose more than 64 MiB of disk space. At most 5 minutes are between two counts. A sandbox can load the shared host network link. On Windows, the memory limit counts committed memory, and guest memory that `openvmm.exe` maps can count in a different way. |
| Manipulation of the user | Approval prompts show the exact scope, default to "once" and warn when something is unusual, for example a connection with no host name. `sandpit approvals --follow` ignores the keys that you press just after a request shows. The daemon limits the number of prompts. The desktop app turns on the buttons of an approval only after a short delay, and Escape denies. | A user can approve a broad rule. |

## Rules for the code

- **Data from a guest is untrusted.** This includes network frames, guest
  agent replies, tar streams for `sandpit cp`, URLs and file paths. It also
  includes the data of published ports, the SSH agent requests and the
  process data of the guest socket, the answers to file event batches, and
  the output of `git upload-pack` in clone mode. It also includes the
  file lists and the file data of review mode, the URLs of the browser
  shim, the redirects of OAuth logins, the files of a template save, and
  the answers of registries to the mirror. It also includes the MCP
  requests of the agent, the results of kit hooks, the SSH data of the
  guest and the frames of kit host ports. The answers of MCP servers are
  also untrusted. The daemon cleans all text from credential helpers and
  driver plug-ins before the text goes into a log, an event or an error.
  `sandpit cp` from a sandbox refuses path traversal, links that point out
  of the target folder, more than one top entry, and links that the
  sandbox can make at the destination (see
  [Copy files](workspaces.md#copy-files)).
- **No secret in logs.** The proxy removes auth headers and known secret
  values from all logs and events. Logs record only the names of the
  headers that the proxy changed. No log, event or error contains an OAuth
  token, an authorisation code, a PKCE verifier or a state value. Logs of
  a browser URL contain only its host and path. No log, event or error
  contains an API token, a token of an MCP server, the key or the value of
  a credential helper, a credential of an event sink or an argument value
  of a kit. The logs of a sandbox (`sandpit logs`) are different: they have
  the text of the terminal of the agent. The sandbox has only placeholders of
  your secrets, but a secret that you type in the session goes to the log.
- **The CA keys stay in the secret store.** The Sandpit CA signs the leaf
  certificates of the gateway. Leaf certificates are valid for 24 hours
  and stay only in memory. The private keys of the TLS listener are the
  system secrets `remote-tls-ca-key` and `remote-tls-server-key`. The
  folder `<data>/remote-tls/` holds only the certificates.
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
  helper. It also includes the review lists and patches, the browser shim
  requests and URLs, the OAuth redirects and token answers, the template
  save scanner and layer filter, the mirror requests and manifests, the
  environment files and the Windows file events. It also includes the MCP
  messages and server files, the kit descriptors, manifests and hook
  results, the reverse port frames, the SSH server of the guest agent, the
  organisation policy bundle, the output of credential helpers, the API
  tokens and the client bundles. It also includes the output of the
  isolation checks of `sandpit doctor --isolation`.
- **Releases are reproducible and signed.** Each release has an SBOM and a
  Sigstore signature. An external security audit comes before version 1.0.
- **No telemetry.** Sandpit sends no telemetry. The CLI looks for a new
  version only when you run `sandpit upgrade` or turn on
  [`updates.check`](install.md#look-for-a-new-version-each-day). The request
  has no data about you, your computer or your version.

## gVisor and virtual machines

Sandpit has two backends for Linux. The backend `auto` selects the libkrun
microVM backend when the host has KVM, and gVisor on the other hosts. The
code also has the vz microVM backend for macOS and the openvmm microVM
backend for Windows. `sandpit inspect NAME` shows the backend of a sandbox.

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

The vz backend is in the code, but there is no package for macOS yet (see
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

### The openvmm backend on Windows

The openvmm backend is in the code, but there is no package for Windows yet
(see [Windows](install.md#windows)). The helper `sandpit-vmm.exe` starts
`openvmm.exe`, which runs the microVM on the Windows Hypervisor Platform.
Windows has no namespaces, seccomp or Landlock. So the daemon starts the
helper in a jail of a restricted access token and a job object:

- The token keeps only the privilege `SeChangeNotifyPrivilege`. The group
  Administrators and the group `S-1-5-114` (local accounts in the
  Administrators group) are deny-only.
- The token has restricting SIDs: your user, the logon session, Everyone,
  Authenticated Users, INTERACTIVE, Users and RESTRICTED. Windows checks
  each access a second time against these SIDs. So the helper cannot use
  an object that only another group of your user can open, for example a
  domain group.
- The integrity level is Medium, or the level of the daemon when it is
  lower.
- The job object allows two processes, the helper and `openvmm.exe`. The
  processes can commit the guest memory plus 1 GiB. No process can leave
  the job. Windows stops the processes of the job when the helper ends.
- The UI limits of the job block the clipboard, the desktop, the display
  settings and the windows of other processes.
- The access list of the job gives your user only query and synchronise
  access. So the helper cannot change the limits of its job.
- The helper has no console and no window. Its standard input is the
  `NUL` device.
- `openvmm.exe` has no network card on the host. The network frames of the
  guest go over vsock to the user-space network stack of the helper, so
  all traffic goes to the gateway.
- The daemon denies the RESTRICTED SID all access to its own process and
  threads. So the helper cannot open the daemon.
- The API refuses a client with a restricted token, so the helper cannot
  use the API (see [The API on Windows](#the-api-on-windows)).

With `microvm.windows_appcontainer: true`, the helper also runs in an
AppContainer with no capabilities, at Low integrity. The profile has the
name `Sandpit.Sandbox.<id>`. The helper then has no network access and no
access to the files of your user. The daemon gives the AppContainer access
only to the files and folders of the sandbox. It writes an entry into the
access list of each file of a shared folder. So the start of a sandbox
with a large workspace takes longer. When you remove the sandbox, the
daemon removes these entries and the profile. This mode is off by default. See
[The OpenVMM backend](configuration.md#the-openvmm-backend).

Without an AppContainer, the jail is weaker than the jails on Linux and
macOS. A process that escapes from the microVM into the helper or into
`openvmm.exe` can:

- read and change the files of your user, and open network connections;
- possibly read your entries in the Credential Manager;
- open the other processes of your user at the same integrity level, and
  act as you through them (this also gets past the peer check of the API);
- ask a service, for example WMI or the Task Scheduler, to start a program
  outside the job and its limits.

Use AppContainer mode when it works on your host.

## Files that run on the host

The agent can write files that a program on the host runs later, with your
rights. The daemon treats three groups in different ways. See [Protected Git
paths](workspaces.md#protected-git-paths) for the commands.

- **Git hooks.** The daemon removes a new hook and restores a changed one. A
  hook has no use for the agent on the host, and Git runs it with no question.
- **Git config that runs programs.** The daemon restores the value of the
  session start. See the next section.
- **Other files**, for example `.vscode/tasks.json`, `.envrc` and the install
  scripts of `package.json`. The daemon only tells you, because the agent also
  changes these files as a part of its work.

These rules apply to the alerts:

- The daemon keeps a copy before it removes or replaces a hook or a value. When
  it cannot make a copy, the content stays in the Git directory, in a file with
  a name that Git does not use. It never deletes the content.
- The copies are in the state folder of the daemon, with mode 0700. No sandbox
  can read or change them. The files have mode 0600, so the host cannot run
  them there.
- Only you can put a copy back or close an alert. This needs the API scope
  `admin`. The MCP server of Sandpit shows the alerts to an agent, but it has no
  tool to restore or accept them.
- The number and the size of the alerts have limits, so a sandbox cannot fill
  the disk with them. When the list is full, the daemon still removes each new
  hook and value, and the sandbox shows the alert as a warning.
- The daemon reads the files on the host. It does not follow a symbolic link out
  of the workspace, and it does not run Git or an editor for the check.

### Git config that runs programs

The setting `guard.revert_git_config` is `true` by default. Then the daemon
undoes a config value that runs a program.

An alert alone comes too late. Many shell prompts and all common IDEs run
`git status` in the workspace, with no action from you. With `core.fsmonitor`,
this command already runs the program of the agent. So the agent needs only some
milliseconds between its write and the next prompt, and you cannot read an alert
in that time.

The cost of the default is small. The daemon changes only the value and no
other line of the file. It leaves common harmless values, for example the pager
`less` and the filter of Git LFS. It keeps a copy of the value, and
`sandpit guard restore ID` puts the value back.

When the daemon cannot check or edit the file, it moves the file away and writes
the last good content again. This is so for a file of more than 4 MiB, and for a
symbolic link in the place of the file.

Set `guard.revert_git_config` to `false` when a tool of yours sets such values
on the host while sandboxes run. Then look at each alert before you use Git on
the host.

## Clone mode

In clone mode, the host repository is read-only in the sandbox, at
`/run/sandbox/source`. The agent works in a private clone on the sandbox
disk.

- The guest cannot write the files or the Git directory of the host
  repository.
- The guest can read all files of the repository folder. This includes the
  files that `.gitignore` ignores and `.git/config`. Do not keep a password or a
  token in the URL of a Git remote.
- By default, the daemon gets the commits of the agent into the host
  repository, for example when the sandbox stops. It gets at most 1 GiB, checks
  each object with the rules of `git fsck`, and writes only
  `refs/remotes/sandpit-<name>/*`. To turn this off, set
  [`clone.auto_fetch`](configuration.md#keys) to `false`.
- Each other sandbox of the same repository can read the commits that are in the
  host repository. For the attempts of a task, the daemon does not get the
  commits while the task runs.
- You can also get the commits with `git fetch sandpit-<name>` on the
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
- The guest cannot publish a port. Only the API and the CLI can. The
  setting `ports.auto_publish: on` changes this: then the daemon publishes
  each port that a program in a sandbox listens on, on `127.0.0.1` with the
  same number, when that host port is free. So a program in a sandbox can
  take a free port that a program on the host connects to. The default is
  `off`. See
  [Publish the ports automatically](ports.md#publish-the-ports-automatically).
- The guest agent reports the ports that programs listen on. This list is
  guest data: the daemon keeps at most 64 ports for each sandbox, reads at
  most one list each second, and refuses a program name with a control
  character.
- The connections of a published port do not go through the gateway. The
  gateway refuses a connection from a sandbox to the host address of a
  published port, so no sandbox can reach another sandbox.
- The daemon does not read or keep the data of a connection.
- An API client with the scope `run` can connect to each TCP port on the
  loopback address of the guest, with no published port. Such a client can
  also run commands in the sandbox. The daemon opens no port for it.
- `sandpit port forward` listens on a loopback address of the computer of the
  client. The gateway does not know this port, because the daemon does not
  open it. On the computer of the daemon, an allow rule for
  `host.sandpit.internal` with that port thus opens the forwarded port to a
  sandbox. No default rule permits it. See
  [Security of published ports](ports.md#security).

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

Each container gets the Sandpit CA in a read-only folder, and variables that
name it. Thus a container can use an injected credential, with the same
policy as the sandbox. It sees only the placeholder. Set
`docker_container_ca: false` in `settings.yaml` when your containers must
not trust the Sandpit CA.

A builder sandbox of `sandpit template build` or `sandpit kit build` gets no
credentials. The gateway can add a secret to a request with no placeholder,
so without this rule a Dockerfile could use your GitHub token.

These rules also apply to a builder sandbox:

- A Dockerfile can use each template of the host as its `FROM` image, also a
  template from a private registry. The network policy does not stop this,
  because the image comes from the host and no request leaves it. To keep a
  template out of a build, remove it with `sandpit template rm` first.
- Each project has its own [build cache](templates.md#the-build-cache) in its
  own builder sandbox, so a Dockerfile cannot change the cache of another
  project. It can change the cache for the next build of the same project.
  To remove the cache, use `sandpit template cache prune`.
- The value of `--secret` stays in the memory of the builder sandbox. A step
  can write the value to a layer, so a build with `--secret` does not use the
  build cache, and its builder sandbox goes at the end of the build. A step
  that uses the secret can still send it to a host that the policy allows, so
  give a secret only to a Dockerfile that you trust.

## Review mode

In review mode, the agent writes to an overlay. The host workspace changes
only when you apply a change. See [Review mode](workspaces.md#review-mode).

- The patch, the file list, the digests and the times come from the
  sandbox. The daemon treats them as untrusted data.
- The upper layer is read-only in the sandbox, at
  `/run/sandpit-review/upper`. Only root in the sandbox can read it.
- On the `gvisor` backend, the helper program `sandpit-vmm` reads the upper
  layer on the host, also while the sandbox runs. It never follows a
  symbolic link.
- When the host changes a file that you applied, the daemon sends the new
  file to the guest agent. The sandbox can read each file of the workspace,
  so it gets no data that it could not read before.
- Apply never copies a symbolic link with an absolute target or a target
  out of the workspace, a FIFO, a socket or a device file. It refuses a
  name that is not valid UTF-8 or that has a backslash.
- Apply refuses each path with a `.git` name, in all forms that a host can
  read as `.git`: other case, dots or spaces at the end, NTFS streams and
  Windows short names. So apply never writes Git metadata, hooks or
  configuration.
- Apply refuses an overlay redirect, and on Windows a name that Windows
  cannot use.
- Apply writes each file to a temporary name (`.sandpit-apply-…`), checks
  its SHA-256 against the list of the sandbox, and then renames it over
  the target. It never writes through a symbolic link.
- Apply removes the set-user-ID, set-group-ID and sticky bits of the sandbox. A
  folder that the host already has keeps only its own set-group-ID bit.
- The CLI sends the digests of the changes that you saw. When the sandbox
  changed an entry after that, the change is in conflict, also with
  `--overwrite`. So apply never writes a version that you did not see.
  When the list of changes is too large to send, the CLI warns, and apply
  uses the changes of the sandbox at the time of the apply.
- The `d` answer of `sandpit apply -i` and the patch of the desktop app
  send the same digests. The daemon reads the sandbox again for the
  patch, and refuses it when a change is not the change of the digests.
  So the sandbox cannot show you one file and then apply another.
- With the digests, apply refuses a file that has no SHA-256 from the
  sandbox, because it cannot check the content. Give the path of such a
  file to apply it.
- The JSON output marks changes that need care: `host-code`, `executable`,
  `setuid-dropped`, `mode` and `large`.

Risks that stay:

- Apply does not check the content of a file. A change to a build script
  or to a file with the note `host-code` can run code on the host when you
  build. Examine these changes before you apply them.
- The conflict check compares the host with a record that the daemon made. It
  uses no time from the sandbox. On a microVM backend, the list of the
  changes comes from the sandbox, so a false list can hide a conflict. The
  patch always shows the real host content.

## Text from a sandbox

File names, process names, URLs and messages from a sandbox can contain
terminal escape sequences. Sandpit does not let them reach your terminal:

- The CLI tables and error messages show control characters, bidirectional
  text controls and the separators U+2028 and U+2029 as escapes.
- `sandpit diff` shows control characters as escapes on a terminal and
  with colour. To a file or a pipe with no colour, the patch keeps its
  bytes, so that `git apply` can read it. Do not send such a patch to a
  terminal with `cat`.
- A path with a special character is in double quotes, with C escapes.
- The JSON output writes DEL, the C1 control characters, the bidirectional
  text controls, U+2028 and U+2029 as `\uXXXX` escapes.
- The desktop app shows all text from a sandbox as plain text.
- The browser shim refuses a URL with a control character.

## Trust in the workspace

Some agents ask if you trust the workspace folder before they start. The
reason is that a workspace can bring its own hooks, MCP servers and
settings, and the agent runs them with no more questions. Sandpit gives the
answer "yes" for the workspace of a sandbox (see
[First start of an agent](configuration.md#first-start-of-an-agent)):

- The sandbox is the boundary, not the question of the agent. A hook or an
  MCP server of the workspace runs in the sandbox. It has the rights of the
  agent and no more: the files of the workspace, the hosts that the network
  policy allows, and the placeholders of the credentials.
- The agent runs with no permission prompts in the official templates. It
  can already run each command of the workspace.
- The answer is only in the files of the sandbox. It does not change the
  settings of the agent on your host. When the folder of the agent in the
  sandbox is a mount of a host folder, for example with
  `--mount ~/.codex:~/.codex`, Sandpit writes no answer there. A warning
  names the files, and the agent asks its questions.

The risk that stays is the same as for the agent itself. A workspace that
you do not know can use the hosts and the credentials of the sandbox. For
such a workspace:

- Give the sandbox no secrets that it does not need.
- Use clone mode or review mode.
- To decide yourself, turn the answers off with `agent_setup`. The agent then
  asks you.

On your host, do not trust such a workspace. The hooks of the workspace then
run with your rights.

## Skills

A [skill](skills.md) is text that an agent follows, and scripts that it can
run in its sandbox.

- Only you can add a skill: a change of the skill store needs the `admin`
  scope. A workspace, a kit or `sandpit.yaml` cannot add one.
- The daemon keeps a copy of the files. A later change of the source has no
  effect until you run `sandpit skill update`. For a Git source, the daemon
  records the full commit.
- The daemon runs nothing from a skill. It refuses links, paths that leave the
  skill, and streams over the limits.
- The `sandpit` command gets a Git source with `git` on your computer. It uses
  only `https://` and `ssh://`, and turns off the hooks, the file system
  monitor, submodules and LFS filters.
- The sandbox sees the copy read-only.

Risk that stays: a skill can tell an agent to do harm with all rights of its
sandbox. Sandpit does not examine the text of a skill. Read a skill before you
add it, and look at the changes before an update.

## Your configuration of an agent

With `agent_config: share` or `--agent-config`, a sandbox gets your own
instructions, skills and commands for its agent. See
[Share your configuration of an agent](agents.md#share-your-configuration-of-an-agent).

- It is off by default. Only you can turn it on: a `run` token, a workspace,
  a kit or `sandpit.yaml` cannot.
- The list of the files is fixed for each agent. It has no logins, no
  history, no settings files, no hooks, no plug-ins and no MCP servers. A
  file with a usual name of a login or a key stays out, also inside a skill.
- The sandbox sees a copy, read-only. It cannot change your files, and it
  cannot see the other files of these folders.
- The daemon follows a link to another folder only when the link is an item
  of the list itself, in your home folder. It does not follow a link to a
  folder with keys or logins, to a file with a usual name of a login or a
  key, or to a file with another ending. A deeper link that leaves its folder
  stays out. A warning names each of these links.
- Such a link can lead to the workspace of a sandbox, for example to your
  dotfiles. A program in that sandbox can put its own links there. So the
  daemon follows no second link that leaves its own folder, also after you
  removed the sandbox. A program can also change the text of the files there,
  and the other sandboxes get the new text.
- When you give a sandbox a writable mount of the agent folder itself, a
  program in it can make links there. The daemon does not follow them while
  the sandbox exists. Before you remove such a sandbox, look for new links in
  that folder.
- The front matter of a skill, of a command or of a subagent can name hooks
  and tools. The agent runs them in the sandbox, with the access of the
  sandbox. This is the same as for the files of the workspace.
- Each program in the sandbox can read the copy, and can send it to a host
  that the network policy allows. Do not turn this on when your instructions
  are secret.
- `sandpit template save` leaves the copy out of the template.

## Your personal setup

With the key `personal` of the settings, each new sandbox gets your
dotfiles, packages, shell, Git identity and variables. See
[Your personal setup](personal.md).

- Only the settings file can turn it on or change it. A token, a workspace,
  a kit or `sandpit.yaml` cannot.
- The install command and the packages run in a sandbox of their own, never
  on the host. This sandbox has the network policy of a usual sandbox and no
  workspace.
- The daemon copies the dotfiles from a folder with no link that leaves the
  folder, and with no file that has a usual name of a login or a key. For a
  Git repository, it runs `git` as for the source of a skill.
- The daemon saves the result as a template, with the scan for secrets of
  [Template saves](#template-saves). The image has no Git identity and no
  variable of `personal`, and its labels have only hashes.
- Each program in a sandbox can read your dotfiles, your Git identity and the
  variables. Do not put a secret there.
- `personal.git.sign` gives no new access: Git asks the forwarded SSH agent
  for each signature, with the approvals of
  [SSH agent forwarding](#ssh-agent-forwarding).

## The clipboard

A terminal session can carry requests for the clipboard of your computer. The
CLI takes them out of the output of the sandbox:

- A sandbox can never read the clipboard. The CLI drops each request to
  read, also one in parts or in another sequence, and also those of kitty and
  iTerm2.
- A sandbox can write text only as `clipboard.copy` says. With the default
  `ask`, you press Ctrl-Y first. A text has at most 1 MiB and no control
  characters, and it must come in the 15 seconds after your last input.
- The CLI reads the clipboard only when you press Ctrl-V, or paste with your
  terminal, in the session of an agent. It reads only an image, and copies
  it into that sandbox. `clipboard.paste_images: false` turns this off.

A kit with the capability `clipboard@1` has rules of its own. See
[Kits](#kits).

## OAuth logins and the browser shim

The real OAuth tokens stay on the host. See
[OAuth logins](credentials.md#oauth-logins).

- The sandbox gets only placeholder tokens. The gateway writes the real
  access token only into requests to the API hosts of the provider.
- Only the host refreshes a token. The sandbox gets only a placeholder of
  the refresh token.
- The gateway blocks the requests that can give the sandbox a real token
  or an API key (`builtin:oauth-blocked`). See
  [Blocked OAuth endpoints](credentials.md#blocked-oauth-endpoints).
- A login in a sandbox goes to the scope of that sandbox, never to the
  global scope.
- The connectors of a Claude account (mail, files and others) act outside
  the sandbox. They are off in each sandbox with Claude Code. See
  [Claude Code with a Claude account](credentials.md#claude-code-with-a-claude-account).
- Sandpit uses the public client IDs of the agents. The client secret of
  Gemini CLI is the public secret of an installed application. It does not
  protect the login.

### Logins that stay in the sandbox

Sandpit keeps the tokens of three logins on the host: Claude Code, Codex and
Gemini CLI. Another agent can have a login of its own, for example the
Google login of the Antigravity CLI. The real tokens of such a login are in
the sandbox, and each program in the sandbox can read them. When you can,
use an API key: the sandbox then gets only a placeholder. See
[Agents](agents.md).

### Session tokens of Cursor

Cursor CLI exchanges its API key for session tokens. The gateway makes the
exchange, and the sandbox gets only encrypted copies of the tokens. The
gateway refuses the requests that make or read other credentials of the
account. It finds these requests by the last part of the path. A new version
of the API of Cursor can have such a request under a name that the gateway
does not know. See [Cursor CLI](credentials.md#cursor-cli).

### URLs from the sandbox

The browser shim (`BROWSER` in the sandbox) sends each URL to the daemon.
The guest agent does not log the URL. The daemon opens a URL in the host
browser only when all these rules pass:

1. The URL is `https`, with port 443, no user information, no fragment and
   an ASCII host. It has at most 8192 bytes and no control characters.
2. The host is an ASCII name, an IPv4 address in dotted decimal form, or an
   IPv6 address in brackets. Other numeric forms, such as `127.1` or
   `0x7f000001`, are refused. A name of the sandbox network
   (`*.sandpit.internal`) is refused.
3. The network policy of the sandbox allows an HTTP `GET` request to the
   host and the path. A deny rule always wins.
4. The URL is the login URL of a service of the sandbox, or you approve
   it. A login URL must have the exact host and path of the provider, its
   client ID, `response_type=code`, a PKCE challenge with the method
   `S256`, a state value and 1 to 64 scopes. It can have no other
   parameters, and its redirect URI must follow the rules of the provider.
5. The sandbox sent at most 5 URLs in the last minute, and at most 2 URLs
   at the same time.

A URL approval with the scope `sandbox` allows later URLs to the same host
until the sandbox stops. A sandbox can have such approvals for at most 64
hosts. With approvals off, a URL that needs an approval does not open. See
[Approvals of URLs](network-policy.md#approvals-of-urls).

- For a login with a loopback redirect, the daemon forwards the same port
  of the host to the sandbox before the URL opens. A sandbox has at most 2
  such forwards. A forward closes 60 seconds after the login, after
  10 minutes with no login, or when the sandbox stops.
- The daemon does not refuse a login URL with a scope that it does not
  know, because a new version of an agent can add a scope. It writes a
  warning with the scope to its log. The client ID, the redirect and the
  PKCE challenge bind the login to the agent. The tokens stay on the host,
  and the page of the provider shows the permissions before you allow them.
- The daemon starts the browser with the URL as one argument, with no
  shell. With `oauth.open_command`, the URL is the last argument.
- Logs and the policy log record only the host and the path of a URL. The
  `oauth.browser` event has the full URL only for a login URL that did not
  open, so that you can open it yourself.

Risks that stay:

- A page that you approve opens in your host browser, with the cookies and
  the logins of that browser. Read the full URL before you approve it.
- An approved page can ask you for data or offer a download. Treat it as
  any other link from an unknown source.
- A mount of the agent folder of the host, for example `~/.claude` or
  `~/.gemini`, lets the guest agent write the placeholder files of a login
  and the entry of the MCP gateway into these host folders.
- `sandpit secret rm google` sends no revoke request to Google. Remove the
  access of Gemini CLI in your Google account to end the login.

## Template saves

`sandpit template save` makes a template from the disk of a sandbox. See
[Save a sandbox as a template](templates.md#save-a-sandbox-as-a-template).

- The new layer never has the login files and the state of the agents,
  shell history files, the files that `sandpit-init` writes, or the paths
  that you exclude.
- The daemon removes the Sandpit CA from the CA bundles, the host Git
  identity from the `.gitconfig` files, and the registry mirror file that
  `sandpit-init` wrote.
- The daemon scans each file, link target, name and extended attribute of
  the new layer. A finding stops the save. The scan looks for:
  - the placeholders of the sandbox;
  - the secret values of the sandbox with 8 bytes or more, also the OAuth
    tokens and each part of an AWS key;
  - the placeholders of all sandboxes;
  - the OAuth placeholders of the daemon.
- The error names at most 20 files and the kind of material in each file.
  It never shows a value.
- The layer keeps only the extended attribute `security.capability`. It
  has no devices and no sockets.
- On a microVM backend, the export VM has no network card and no shared
  folders.
- A layer has at most 2,000,000 entries. Its size is at most the disk limit
  of the sandbox, or 64 GiB when that is smaller. For a gVisor sandbox
  above its disk limit, it is at most the disk use plus the margin of a
  start.

The scan finds only the values that Sandpit knows. It does not find a
token that you or the agent typed into the sandbox, an SSH key that you
made there, or a value in another encoding. Examine a sandbox before you
save it, and before you give a saved template to other people.

## Checkpoints and forks

A [checkpoint](checkpoints.md) is a copy of the disk of a sandbox and of the
files of its workspace. It stays in the data folder of the daemon.

- The disk part has untrusted data of the guest. The copy never follows a
  symbolic link of the guest. On gVisor with no root, `sandpit-vmm` makes the
  copy in the user namespace of the sandbox. The host never mounts the disk
  image of a microVM: an export VM reads it.
- The daemon does not run Git in your repository for the workspace part. It
  uses a private repository with a fixed configuration: no hooks, no
  filters, no attributes and no configuration of the workspace, the user or
  the system. The agent can change your repository, but these changes have no
  effect on the copy.
- A restore writes the files with no symbolic link in the path, and never
  writes a path that a host can read as `.git`. It does not change a branch,
  the index or the stash.
- A restore of the workspace brings back the files that the agent wrote
  before the checkpoint, also files that can run code on the host. In direct
  mode, these files were in your workspace before.
- The guest agent pauses the writes of the sandbox for at most 5 minutes. The
  pause ends by itself when the daemon stops.
- A fork gets new credential placeholders and its own policy scope. It has
  the network rules of its source. It does not get the secrets that only the
  source has.
- An API token needs the scope `run`. A token with roots can make the new
  folder or the worktree of a fork only in its roots.

Risks that stay:

- A checkpoint has all the files on the disk of the sandbox, also a token
  that you or the agent typed into it. The copy of the workspace has the
  files that Git does not ignore, for example a `.env` file that is not in
  `.gitignore`. When you delete such a file, the checkpoint keeps it. Remove
  the checkpoint too.
- A fork has the same disk as its source. When the agent of the source ran
  harmful code, the fork has it too. To go back, use a checkpoint from
  before.

## Tasks and pull requests

[`sandpit task` and `sandpit pr`](parallel-agents.md) bring the commits and the
files of an agent into a Git repository of the host. All of this is untrusted
data.

- The daemon first puts the objects of a sandbox in a folder of its own. There,
  Git checks each object, and that no object is missing. Only then does the
  daemon add the objects to the repository.
- The daemon and the CLI read the repository through a private Git directory.
  So no hook, no filter, no file system monitor and no other command of the
  repository configuration runs. An agent in direct mode can change this
  configuration.
- The daemon writes only one branch, and moves it only forward. It refuses a
  branch that a work tree has checked out. It never writes to a remote
  repository.
- The CLI pushes the branch, with the Git credentials of the user, after a
  yes. The push uses the Git configuration of the user and of the system. From
  the repository, it takes only the URL of the remote, and shows this URL
  before the question. It accepts only the transports `https`, `http`, `ssh`,
  `git` and `file`. It never pushes with force.
- The desktop app asks in a native dialog. The CLI then pushes only the commit
  that the app showed, and only when the remotes still have the URLs that the
  app showed.
- The sandbox gets no Git credential and no answer of the remote repository.
- A task sandbox has the same protection as each other sandbox. The check
  command of a task runs in the sandbox, not on the host.
- An API token needs the scope `run`. The repository must be in the roots of
  the token.

Risks that stay:

- A CI service can run code of the branch when you push it, also with its
  secrets. `sandpit pr` warns you about new and changed CI files. But a CI job
  can also run other files, for example the tests.
- A check that passes does not tell that the work is safe. The agent can
  change the tests, and it can write the files that the check runs.

## Package caches

A [package cache](package-caches.md) is a folder on the host that more than
one sandbox can write to. It is off by default.

- A sandbox can change a package or a build result in the cache, and another
  sandbox can then run it. So a cache makes the isolation between the
  sandboxes that share it weaker. It gives a sandbox no access to the other
  sandbox itself, to its workspace or to the host.
- The default scope is one project: a Git repository with its linked
  worktrees, or one workspace folder. The daemon checks that a linked
  worktree is real. The Git files in a workspace thus cannot select the cache
  of another project.
- Only the flag `--cache-scope all` or the API shares a cache between
  projects. The sandbox then has a warning. `sandpit.yaml` cannot do it, and
  an API token needs the scope `admin` for it.
- A cache has no folder with tokens, settings or installed programs of a
  package manager.
- The daemon never runs the files of a cache. It reads their sizes and
  deletes them, and it does not follow a symbolic link out of the folder.
- The folders are in `<data>/package-caches/` with the mode 0700, so other
  users of the host cannot read them.

Risks that stay:

- A cache keeps a bad package after you remove the sandbox that wrote it.
  Remove the cache too: `sandpit cache rm ID`.
- A sandbox can fill the disk of the host through a cache. The disk limit of
  the sandbox does not include the cache.

## Registry mirror

The registry mirror lets Docker Engine in a sandbox pull images through the
daemon. See [Registry mirror](templates.md#registry-mirror).

- The registry credentials of the host stay in the daemon. The mirror reads
  them from the Docker configuration of the host (`DOCKER_CONFIG` or
  `~/.docker/config.json`, with its credential helpers). The credentials and
  the registry tokens never go into a sandbox.
- The policy of the sandbox applies to each registry host, also to token
  servers and to the CDN hosts of redirects.
- A sandbox gets data from the cache only when two conditions are true.
  The policy of the sandbox let the mirror reach the same repository in
  the last 30 seconds. The registry confirmed in the last 24 hours that the
  repository has the data. So a sandbox cannot read a private layer
  through another repository, and a sandbox with `deny-all` cannot read
  the cache.
- The mirror checks the SHA-256 digest of each manifest and blob. It keeps
  no tags on disk.
- The mirror uses HTTPS to the registries, also for redirects. It answers
  404 for a registry on `localhost`, on a private address or in the sandbox
  network.
- The link from the sandbox to the mirror uses plain HTTP. This link is the
  private link of the sandbox to the gateway.
- With `mirror.host_credentials: false`, the mirror sends no
  `Authorization` header to a registry.
- With `mirror.upstreams`, the policy, the login and the checks apply to the
  registry of the setting, and not to the registry that the sandbox names.
  This registry gets only its own login.
- A sandbox that started with the mirror off cannot reach the mirror
  (`builtin:gateway`).

Risks that stay:

- With `mirror.host_credentials: true`, each sandbox can pull each private
  image that your host credentials can pull, when its policy allows the
  registry. The agent can read the files of these images. Set
  `mirror.host_credentials: false` when a sandbox must not get your private
  images.
- The misuse blocks do not check the repository and tag names of a pull.
- A registry of `mirror.upstreams` decides which image a tag means. Only a
  pull with a digest finds a changed image.

## Environment files

An agent in direct mode can change `sandpit.yaml` and `sandpit.local.yaml`
in the workspace. See [Trust and the plan](environment-files.md#trust-and-the-plan).

- `sandpit env up` shows a plan and asks before it applies a file that is
  new or that changed after you accepted it.
- The trust store `<config>/env-trust.json` (mode 0600) keeps a digest of
  the decoded file and of the real host paths of the workspaces and the
  mounts.
- The plan shows all parts of each entry. It marks with `!` each item that
  widens what a sandbox can do.
  See [Sensitive items](environment-files.md#sensitive-items).
- The digest and the plan are of the merged result: they have the values of
  the arguments, the local file (`sandpit.local.yaml`), and the content of
  a `devcontainer.json` file and its Dockerfile.
- A file cannot read an environment variable of the host.
- A `devcontainer.json` file has no effect outside the sandbox: no command
  of it runs on the host, and it can share only folders of the workspace.
  See [Dev containers](devcontainers.md#security).
- When a real path changes after the plan, `env up` refuses to make the
  sandbox.

Risks that stay:

- `--yes` trusts a new or changed file with no question. Do not use `--yes`
  in a folder where an agent can write.
- A symbolic link can change in the short time after the last path check
  and before the daemon reads the path.
- The daemon reads an SSH public key file at each use of the SSH agent.
  An agent can change a key file in the folder of the environment file,
  and so select another key. The plan marks such a file. Give the SHA256
  fingerprint of the key in place of the file.
- The trust store has no file lock. Two `env up` commands at the same time
  can lose the trust of one file. The next `env up` then asks again.
- `sandpit env down` does not check trust. Only `--rm` asks first.

## Desktop app

The desktop app is a client of the daemon API. See
[Security of the app](desktop.md#security-of-the-app).

- The app opens no network port.
- The Content-Security-Policy of the page is
  `default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; frame-src 'none'; child-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'`.
  The app also sends `X-Frame-Options: DENY`,
  `X-Content-Type-Options: nosniff` and `Referrer-Policy: no-referrer`.
- The app refuses a request for a frame with 403. The page can call only
  the runtime functions that the app allows.
- The app opens only `https` links, and asks you in a native dialogue
  first: "Open this link in your browser?".
- The app opens only the folders that the daemon reports, and only an
  editor from a fixed list.
- The app does not keep a secret value after you submit it. Its log does
  not record the arguments or the results of calls.
- The app connects only to the local daemon of your user. It refuses an
  `ssh://`, `tcp://`, `https://` or `http://` host, and the name of a saved
  host.
- The app never gets an API token value, the private key of a TLS client
  or a value from a credential helper.
- The buttons of an approval stay off for 750 ms. Escape denies. A
  notification of a browser approval has only **Deny**.
- The updater checks an ed25519 signature with a key that the build pins.
  The signed statement covers the channel, the version, the platform, the
  architecture, the file name, the size, the SHA-256 of the file and the
  SHA-256 of the release notes. The updater uses `https` only. It never
  replaces files that a package manager installed, and it never installs
  as root or on Windows.

Risks that stay:

- On Linux, the app has D-Bus interfaces for its tray menu and for the
  single-instance check. Each process of your user can call them.
- Code that takes control of the page of the app has the same API rights
  as the app.

## The API on Windows

On Windows, the daemon API is a named pipe,
`\\.\pipe\sandpitd-<SID>-<8 hex digits>`.

- The access list of the pipe is `D:P(A;;GA;;;<SID>)(A;;GA;;;SY)`. Only your
  user and LocalSystem can open it.
- The pipe refuses clients on other computers.
- The daemon makes the pipe with the first-instance flag. When another
  process owns the pipe name, the daemon does not start. So a process that
  made the pipe first cannot get the API connections.
- The daemon accepts a client only with the same user SID, with no
  restricted token, outside an AppContainer and at Medium integrity or
  higher.
- The CLI checks the server of the pipe with the same rules before it
  sends a request.

Risks that stay:

- The access list of the pipe does not deny restricted tokens. The peer
  check of the daemon refuses them.
- The daemon finds the client process by its process ID. A process ID that
  Windows gives again in the short time of the check can make the daemon
  check the wrong process.
- Each process of your user at Medium integrity can use the API, as on
  Linux and macOS.

## Agent files

An [agent file](agents.md#your-own-agents) adds an agent of the user, or
changes a built-in agent. It can come from the internet.

- The file cannot run a command on the host. Its install lines, its commands
  and its files work only in a sandbox.
- A file can name an image or a kit in a path of the host (`oci-layout:`,
  `docker-archive:`), and the daemon then reads this path. So
  `sandpit agent add` refuses such a path in a file from a URL or from the
  standard input.
- The file gives the agent hosts and credential services. A bad file can
  thus send the workspace to its own host. `sandpit agent add` shows the
  commands, the install lines, the credentials and the hosts as escaped
  text. For a file from a URL or from the standard input, it also shows the
  content of the files and all other values, and it asks before the daemon
  keeps the file.
- With no terminal, `sandpit agent add` shows the SHA-256 of the file and
  stops. `--yes --digest DIGEST` accepts only the file with this digest, so a
  server cannot give another file to the second download.
- The labels of an image in the file do not change the agent. A new image
  with the same tag thus gives the agent no more hosts or credentials.
- The CLI downloads a file only from an `https` address, and it follows
  only redirects to an `https` address. It stops after 256 KiB.
- The install lines run in a builder sandbox with no workspace, no
  credentials, no MCP gateway and no Docker Engine. `build.hosts` applies
  only to this sandbox. The daemon removes the sandbox after the build.
- The daemon refuses a file that gives a variable of a credential service a
  value that looks like a key. The error does not repeat the value.
- To add or remove an agent file, a token needs the `admin` scope. The files
  are in `<config>/agents/`, with mode 0600 for a file that the daemon
  writes.
- A sandbox keeps the values that it was made with. A change of the file does
  not give a sandbox that exists more hosts or credentials.
- The rules of an agent file have the same rank as the rules of a built-in
  agent. A deny rule of the user and the organisation policy win over them.
- An export of a sandbox does not have the agent file. The user of the target
  host decides what an agent gets there. The export has the digest of the
  file: a target with no file for the agent refuses the import, and a target
  with another file shows a warning.

## Model servers

With `--provider`, or with the setting `agent_models`, a sandbox uses a
[model server](local-models.md) that you select. These rules apply:

- Only the user selects a server: with an option, in the settings, or in an
  environment file. The plan of `sandpit env up` marks a server of the file,
  because the server gets the prompts and the code. An agent file cannot
  name a server. A token below the scope `admin` can select only the server
  of the settings, OpenRouter, or none.
- The sandbox gets rules for the host and the port of this server only. For
  a server on the host, in the local network or at a private address, the
  gateway reads each request and lets only the calls of an agent through. So
  a sandbox cannot get, change or remove the models of the server.
- A base URL cannot name a link-local address, such as the metadata service
  of a cloud. A host name gets a rule for a private address only when it had
  a private address at the create. So a public name cannot later open an
  address of your network.
- The daemon asks a server for its models before the create. It sends no
  key, follows no redirect, and limits the size of the answer.
- A key stays on the host. The sandbox gets the placeholder of a secret that
  is bound to the host of the server. The gateway writes the key only into
  an HTTPS request.

A local model server has no protection between its clients: all sandboxes with
a rule and all programs on the host share it. A hostile sandbox can send
many requests and use the memory and the time of the server. It can also
attack the server with a bad request. Keep the server up to date.

## Kits

A kit adds capabilities to a sandbox, for example network rules, a
credential, a host port or a Docker Engine. See [Kits](kits.md).

- The daemon applies only the capability types that it supports. It
  refuses `usb-device@1` and `kvm@1` by name, with the reason
  `kit_capability_unsupported`.
- Mixin kits on a built-in agent add to the template of the agent. The
  network rules of the kits add to the preset, and a kit rule never opens a
  host that the organisation policy denies. The image of the kits runs in
  the same sandbox as the agent, so a kit can read the files and use the
  login of the agent there. Trust such a kit as you trust the agent.
- The selected requests of the kits give a permission surface: the hosts,
  the credentials, the ports, the host paths and the other services. A
  create with an entry that no grant covers waits for a kit approval.
  With approvals off, the create fails with `kit_approval_required`. See
  [Permissions: grants and approvals](kits.md#permissions-grants-and-approvals).
- For each credential, the surface has each host that gets its value
  (`SERVICE -> HOST`): the inject domains, the oauth resource hosts and
  the host of the oauth token endpoint. A grant or the kit state of a
  sandbox covers only these hosts. A kit update that sends a credential
  to a new host needs a new approval, on a create and on a recreate.
- To answer a kit approval or to store a grant, a token needs the `admin`
  scope. The grants are in `<config>/kit-grants.json`, with mode 0600.
- A kit approval lists the kept volumes of an earlier sandbox with the
  same name (`retained_volumes`), because their data can come from that
  sandbox.
- The surface of an approval never goes into a log or an error, because
  it can hold argument values. The API shows each argument value as
  `[redacted]`.
- The workload of a kit gets the default capabilities of Docker, the
  default seccomp filter of the guest agent and a new PID namespace. The
  confinement applies to the startup hooks, the launch command and each
  exec after `kit.start`.
- `privileged@1` and `dockerd@1` give the workload all capabilities and
  no seccomp filter. `fuse@1` adds `CAP_SYS_ADMIN` and `/dev/fuse`. The
  daemon refuses `privileged@1` and `fuse@1` on a backend that lists
  `kit-privileged` or `kit-fuse` as a limited feature.
- A kit hook runs in the guest, never on the host. It gets only `PATH`,
  `HOME`, `HOSTNAME` and the variables that it declares.
- The organisation policy can limit the kits and the capability types
  (`org_locked`).

`ssh-agent@1` gives a bounded SSH agent of the host:

- A bounded grant signs SSHSIG data only in the namespaces of `sign`.
- It signs other data only as a login to a server of `authenticate`. A
  login needs a `session-bind@openssh.com` binding of the same agent
  connection to a known host key of the server.
- The sandbox cannot add, remove or lock keys of the host agent.

`open-url@1` opens URLs of the sandbox in the browser of the host:

- The daemon accepts only an absolute `http` or `https` URL with a host.
  It refuses a host of the sandbox network.
- A URL needs no allow rule. Only an explicit deny rule of the sandbox
  refuses its host.
- A URL to `localhost` names the host, not the sandbox. So it opens a
  local service of the host in your browser.
- With `--kit-open-url-isolated`, the daemon accepts the URLs and opens
  nothing.

Risks that stay:

- The install hooks of a kit run before the confinement. They have the
  rights of the hook user in the guest.
- A value of `--kit REF,NAME=VALUE` shows in the process list of the host.
  Do not give a secret as an argument value on the command line.
- Inside a kit confinement with no `CAP_SETUID` or `CAP_SETGID`, the SFTP
  server of the guest agent does not start. The SFTP child starts as root
  and cannot change to the SSH user, so it stops with exit code 1.
- A kit host port (`host-port@1`) connects the sandbox to a loopback port
  of the host with no gateway. The daemon refuses a TCP host port to the
  TLS listener and to the HTTP listener of the daemon, with the rule
  `builtin:daemon-api`. A host port can reach each other service on that
  loopback port. Read the host ports of a kit approval with care.
- A UDP flow of a host port that waits for the daemon when the guest
  agent stops has no audit record.
- When the Docker Engine of the builder uses the classic image store,
  `sandpit kit build` makes a BuildKit container builder. Docker then
  pulls the `moby/buildkit` image with no pinned digest.
- For a kit in a Git repository, the CLI runs the `git` program of your
  computer with your Git logins. It accepts only `https` and `ssh`, and turns
  off hooks, submodules, Git LFS and the file system monitor. The build of the
  kit runs in a builder sandbox. A branch or a tag can move, so give a full
  commit.
- Sandpit checks the signature of a kit only when a
  [signature rule](configuration.md#signatures) names its reference. The
  rule compares the public key. It does not look in a transparency log, so
  it cannot find that a key was stolen. Remove such a key from the rule.

## Remote access

The daemon has four ways in: the local socket, the remote socket, the TLS
listener and the HTTP listener. See [Remote daemons](remote.md).

- A local request with no token has the `admin` scope. The local socket
  has mode 0600, and the daemon checks the peer credentials.
- The remote socket (`<runtime>/sandpitd-remote.sock`, mode 0600) needs a
  token for each request. A client reaches it over SSH with
  `sandpit system dial-stdio`. This command connects only to a daemon of
  the same user or of root.
- The TLS listener accepts only TLS 1.3, a client certificate of the
  daemon CA and a token for each request. It accepts at most 64
  connections at a time. Failed handshakes go to the log at the debug
  level.
- The HTTP listener is off by default. It is for a tunnel or a reverse
  proxy on the same computer. It has no encryption, so the daemon accepts
  only a loopback address for it, and needs a token for each request. It
  accepts at most 256 connections at a time. As on the other ways in, the
  daemon refuses a request that a web page sends.
- The daemon makes its CA (valid for 10 years) and its server certificate
  (valid for 365 days). It makes a new server certificate when less than
  30 days are left.
- A token has the form `sandpit_<id>_<secret>`. The daemon keeps only a
  SHA-256 hash of each token, in `<config>/tokens.json` with mode 0600. A
  token expires after 90 days by default.
- A token has the scope `read`, `run` or `admin`. A request with too small
  a scope gets 403 with the reason `insufficient_scope`.
- A `run` token can use only the host folders of its roots. It cannot
  forward the SSH agent of the server, or use templates and kits from
  files of the server. It cannot give kit options that are host paths,
  and it can publish a port only on a loopback address.
- After 20 failed authentications from one source in a minute, the daemon
  blocks that source for 30 seconds and sends the alert `auth-blocked`.
  The local socket has no limit. The HTTP listener is one source, because
  all its clients can come through one tunnel. A block there refuses only
  the requests with no valid token, so that one client cannot lock out the
  others. The secret of a token has 256 random bits, so a client cannot
  guess it.
- The gateway refuses each connection from a sandbox to the TLS listener
  and to the HTTP listener, with the rule `builtin:daemon-api`. No rule can
  allow it. The daemon also refuses a kit host port (`host-port@1`) to
  these listeners, with the same rule. No kit approval can allow it.
- A sandbox cannot publish a port on the address of the TLS listener or of
  the HTTP listener, also when the listener does not run. So a program in a
  sandbox cannot take the place of the daemon and get the tokens.
- The client keeps the tokens, the client bundles and the values of the
  extra headers of the saved hosts in the keychain of the user.
  `hosts.yaml` holds no token, private key or header value.
- The client sends the token and the extra headers of an `https://` or an
  `http://` host only to that host. It does not follow a redirect. It
  refuses `http://` for another computer.
- A remote client cannot change the settings that name a program or a file of
  the host, or that open the host to other computers, also not with the
  `admin` scope. See
  [Change the settings of a remote daemon](configuration.md#change-the-settings-of-a-remote-daemon).

Risks that stay:

- A token with the `admin` scope can do almost all that the local user can
  do. For example, it can make a sandbox with a folder of the daemon user.
  A stolen token or client bundle works until it expires or you revoke it.
- The server in front of the HTTP listener, for example Cloudflare, can
  read the token and the data of each request, and can use the token. Each
  person who controls that server can do the same.
- The `builtin:daemon-api` rule does not cover the address of the tunnel or
  the reverse proxy in front of the HTTP listener. When the policy allows
  this address, a sandbox can send requests to that server. Then only the
  login of the server and the token of the daemon stop them. To refuse the
  address for all sandboxes, add a deny rule for it.
- Each program on the computer of the daemon can connect to the HTTP
  listener. While the daemon does not run, another program can take the
  port, and then it gets the tokens that the clients send. The local
  socket, the remote socket and the TLS listener do not have this risk.
- The `builtin:daemon-api` rule covers the loopback addresses, the
  unspecified address and the addresses of the host interfaces. It does
  not cover a public address that a router forwards to the listener
  (hairpin NAT).
- The daemon checks the host paths of a `run` token, and then the manager
  reads the paths again. A symbolic link that changes between the two
  steps can point to another folder.
- A token with the `read` scope can read an MCP server definition with
  its URL. Do not put a key into the URL of an MCP server.
- `sandpit host add ssh://HOST/SOCKET` makes the token on the default
  daemon of the server, not on the daemon behind SOCKET.
- The desktop app refuses a remote daemon. See
  [Security of the app](desktop.md#security-of-the-app).

## MCP servers

The MCP gateway gives the MCP servers to the agent of a sandbox. See
[MCP servers](mcp.md).

- The gateway accepts only the host `mcp.sandpit.internal:8811` (or the
  gateway address `192.168.127.1:8811`) and the token of the sandbox. A
  token works only in its own sandbox. The gateway refuses a request with
  an `Origin` header.
- The gateway uses only the definitions that are approved and turned on.
  A definition from an environment file waits for your approval when it is
  new or changed. A change of `--forward` also needs a new approval.
- For a remote server, the gateway adds the credential on the host. The
  sandbox never gets the key or the OAuth token of the server. The OAuth
  tokens are in the secret store, with the name `mcp-oauth.<scope>.<name>`.
- The daemon refuses header names and URL parameters that look like
  credentials. Give a key with `--auth-secret`.
- The gateway replaces a credential value in an answer with `[redacted]`
  and sends a `credential-misuse` alert.
- A tool argument with a secret, or its placeholder, for another host
  gets the error -32602. The server never gets the value.
- The gateway refuses redirects, compressed answers and protocol upgrades
  from a remote server.
- A local server runs in a helper sandbox, never on the host. The helper
  has no host folders, no MCP gateway and its own network policy: the
  global rules, the template rules and `--allow-host`.
- Sampling and elicitation are off by default. With `--forward`, the
  gateway removes `includeContext` and `_meta` from each forwarded
  request. A session can forward 10 requests a minute. The audit record
  never has the body.

Risks that stay:

- A tool result goes to the agent as it is. A hostile server can put text
  into a result that tells the agent to do something (prompt injection).
  Add only servers that you trust, and keep the network policy narrow.
- The gateway finds a credential in an answer only in its plain and JSON
  forms. It does not find a base64 form or another encoding.
- A template save or a move export can keep the MCP token of the sandbox
  in the configuration files of the agent. The token works only in its
  own sandbox. The next start replaces or removes the entry of Sandpit.
- An open event stream of a remote server has no total size limit. Each
  event can have 8 MiB.

## Organisation policy

An administrator can sign a policy bundle that each user of the computer
must obey. See [Organisation policy](org-policy.md).

- The daemon checks the minisign signature of the bundle with a public
  key of the bundle. The trusted comment must be `sandpit-org-policy`.
- The folder and each file of the bundle must belong to root, and the
  group and other users must not be able to write to them. On Windows,
  the owner must be SYSTEM, Administrators or TrustedInstaller.
- The daemon refuses a bundle with a lower serial than the last valid
  bundle. A bundle expires at most 400 days after it is issued.
- When the bundle is not valid or expired, Sandpit fails closed. The
  gateway denies all traffic with the rule `org:invalid`, and the daemon
  refuses to make or start a sandbox. Each limit refuses all, for example
  each credential helper.
- An organisation decision hook runs before all local rules. A deny of
  the hook (`org:hook:<name>`) wins over each local rule. In closed mode,
  a destination that no hook decides is denied.
- A change of a user that the policy does not allow fails with
  `org_locked`. For example, `PUT /v1/policy` with approvals on fails
  when the policy turns approvals off.
- A release build ignores `SANDPIT_ORG_POLICY_DIR`.

Risks that stay:

- The policy does not protect against a user with administrator rights,
  or against a changed Sandpit program.
- A running sandbox keeps SSH agent forwarding, Docker Engine and the
  browser shim until its next start, also when the policy turns them off.
- When approvals turn off, the approvals that wait are not cancelled.
  They end at their timeout.
- A proxied connection or a kit host port connection that opened before
  the policy failed closed stays open.
- A user can remove the state file with the serial. The expiry date is
  then the only limit of an old bundle.

## Credential helpers

A credential helper gives the value of a secret from a password manager or
a secret manager on the host. See
[Credential helpers](credentials.md#credential-helpers).

- To link a secret to a helper, a client needs the `admin` scope. The
  daemon runs only a program named `sandpit-credential-<name>`, from the
  folders of `credential_helpers.dirs` or the folder of the daemon
  program.
- The program and its folders must belong to the daemon user or to root.
  The group and other users must not be able to write to them.
- The daemon sends the key as JSON on stdin, never in the arguments.
- The helper gets only `PATH`, `HOME`, `XDG_RUNTIME_DIR`,
  `DBUS_SESSION_BUS_ADDRESS`, the names of `credential_helpers.pass_env`
  and `SANDPIT_CREDENTIAL_HELPER=1`. On Windows, it also gets
  `USERPROFILE`, `APPDATA`, `LOCALAPPDATA` and `SystemRoot`.
- The daemon keeps a value only in memory, for `credential_helpers.cache_ttl`.
  It never writes a value to a file. The sandbox gets only the
  placeholder.
- The key and the value never go into a log, an event or an error.
- The helper `exec` runs a command of `credential_helpers.commands`, with no
  shell. A client of the API can only select a command by its key. Only a
  person or a program with access to the host can add or change a command: a
  remote client gets an error for this key. The settings of the API show the
  program of a command, and `[hidden]` in place of each argument.
- The organisation policy can limit the helpers. When the policy is not
  valid, the daemon runs no helper. The name `exec` in the list of the policy
  permits each command of the settings file.

Risks that stay:

- A helper is trusted code. It runs as the daemon user, with all the
  rights of that user.
- The built-in helpers give the key to the tool of the password manager
  as arguments. So the process list of the host shows the key while the
  tool runs. It never shows the value.
- The process list of the host also shows the arguments of a command of the
  helper `exec`. The daemon checks the program of the command, but not its
  folder.
- When the 7 seconds of a key list end, a child of the tool can continue
  to run, for example the Python process of `az` or `gcloud`.
- While a helper fails, the gateway answers 502 for the requests to the
  hosts of its secret. The requests to other hosts go as before.

## Rate limits of credentials

The setting `credentials.rate_limits` limits how often a sandbox can use a
credential. See [Rate limits](credentials.md#rate-limits).

- Each sandbox has its own limit for each binding: a service, a custom
  secret, `kit:<credential name>`, `mcp:<server>` or `"*"`.
- Above the limit, the gateway does not send the request. The sandbox gets
  HTTP 429 with a `Retry-After` header. The policy log gets a deny record
  with the rule `builtin:credential-rate-limit`.
- The daemon sends the alert `credential-rate`, at most once a minute for
  each sandbox and binding.
- An MCP request over the limit gets the error -32003. The session stays
  open.

Risks that stay:

- Sandpit sets no limit by default.
- The limits are in the memory of the daemon. A restart of the daemon
  gives each binding its full limit again.
- The registry logins of `docker-auth@1` and the registry mirror have no
  rate limit.

## Driver plug-ins

A driver plug-in adds a backend in a separate program. See
[Driver plug-ins](plugins.md).

- The daemon starts only the plug-ins of `drivers.plugins`. It never
  starts a program only because the program is in a folder.
- The daemon reads the program and checks its SHA-256 digest against the
  `sha256` of the settings before it starts it.
- The program and its folders must belong to the daemon user or to root.
  The group and other users must not be able to write to them.
- The plug-in gets a clean environment: a fixed `PATH`, and only `HOME`,
  `TMPDIR` and `XDG_RUNTIME_DIR` of the daemon. On Windows, it gets only
  the system and user folders, and a `PATH` of the system folders.
- The daemon and the plug-in use mutual TLS. On Linux, macOS and BSD, the
  connection is a Unix socket in `<data>/plugins`. On Windows, it is a TCP
  port on the loopback address.
- The daemon connects to the helper and to the guest agent itself. So the
  network policy, the credentials and the approvals apply as for a
  built-in backend.
- The daemon cleans all text from a plug-in before the text goes into a
  log, an event or an error. The log never shows the arguments.

Risks that stay:

- A plug-in is trusted code. It runs as the daemon user, and as root when
  the daemon runs as root.
- The daemon checks the digest, and then starts the program. A process
  of the daemon user can change the program between these two steps.
- On Windows, the daemon checks only the SHA-256 digest, not the access
  list of the program.
- The plug-in gets the standard input of the daemon.
- On macOS, BSD and Windows, a plug-in does not stop when the daemon
  stops without a clean shutdown.
- A recreate of a kit sandbox on a plug-in with a disk file removes the
  whole disk.

## Hooks

Lifecycle hooks and decision hooks are programs on the host. See
[Lifecycle hooks](configuration.md#lifecycle-hooks) and
[Decision hooks](network-policy.md#decision-hooks).

- Only the settings file can add a lifecycle hook. Only the settings file
  and the organisation policy can add a decision hook. A template, a kit
  or a sandbox cannot add a hook.
- The path of a hook program must be absolute. The daemon runs it with no
  shell.
- Before each run, the daemon checks the owner and the mode of the
  program and its folders. It skips an unsafe lifecycle hook, and an
  unsafe decision hook does not decide.
- A hook gets only some variables of the daemon environment, for example
  `PATH`, `HOME` and `LANG`. It never gets a secret, a token or a proxy
  setting.
- A decision hook gets the path of a request with no query string.

Risks that stay:

- A hook is trusted code. It runs as the daemon user.

## Event sinks

An event sink sends a copy of the daemon events to another place, for
example a SIEM. See [Event sinks](event-sinks.md).

- A record holds only the fields that the daemon knows are safe. It never
  holds a secret value, a token, a code, a header value or the query of a
  URL.
- The process of an approval keeps only the program, not its arguments.
- The credentials of a sink are in the secret store, in the scope
  `system`, with the name `sink-<name>`, or `org-sink-<name>` for an
  organisation sink. No command, API answer, log line, error or record
  shows them.
- An organisation sink and a sink of the settings with the same name have
  separate credentials. The credential of a user never goes to the
  endpoint of an organisation sink, and the reverse.
- An `otlp` or `http` sink uses `https://`, or `http://` only for a
  loopback address. The TLS connections of the sinks use TLS 1.2 or
  later, and check the certificate of the server.
- The organisation policy can add sinks that a user cannot remove.

Risks that stay:

- The receiver of a sink sees the names of the sandboxes, the hosts, the
  paths, the decisions and the alerts.
- The sinks use `HTTPS_PROXY` and `NO_PROXY` of the daemon, not
  `network.upstream_proxy`.
- A `jsonl` file that does not take a write can stop the reload and the
  stop of the daemon.

## SSH and editors

VS Code, Cursor, Zed and other programs can open a sandbox over SSH. See
[Open sandboxes in an editor](editors.md#security).

- The SSH server has no network listener. The guest agent serves SSH only
  on the guest channel of the daemon.
- Your access to the daemon API is the authentication. A user who can run
  `sandpit exec` in a sandbox can also connect over SSH.
- Each sandbox has its own ed25519 host key, in the data folder of the
  sandbox, with mode 0600.
- The host entry sets `ForwardAgent no`, and the server refuses agent
  forwarding, `-R` and X11.
- The proxy of `ssh` writes the host key of the sandbox into the
  `known_hosts` file of Sandpit. The key comes from the daemon, never from
  the sandbox.
- One host entry is for the sandboxes that you make later. It gives the host
  name to a shell in single quotes, and it does not take a host name with a
  single quote. So a host name, for example in the URL of a Git submodule,
  cannot run a command.
- `ssh -L` and `ssh -D` reach only the loopback addresses of the sandbox.
- The SFTP server runs in a child process with `no_new_privs`. It changes
  to the SSH user and checks that it cannot become root again.
- Logs and events have no SSH data, no key and no command.

Risks that stay:

- A hostile sandbox can try to attack the editor through its remote
  connection. Keep Workspace Trust on, and set
  `"remote.autoForwardPorts": false` in VS Code.

## The display of a sandbox

A sandbox that you make with `--display` has a virtual X server with a
VNC server. See [Security](display.md#security) in the page about the
display.

- The VNC server listens only on the loopback address of the guest, with
  no password. A viewer reaches it only through the daemon API, with the
  `run` scope. The `read` scope gives only the state of the display.
- `sandpit display` listens only on a loopback address of this computer.
  It asks each viewer for a random password of 8 characters, which it
  prints once and never writes to a log. It opens the connection to the
  sandbox only after the right password.
- A sandbox has at most 4 viewer connections. The organisation policy
  switch `sandboxes.display` can turn off the display.
- The VNC server does not exchange clipboard text with a viewer, so the
  clipboard of this computer does not go to the sandbox.
- Events have the name of the API client and byte counts, never the data
  of the screen, the keys or the clipboard.

Risks that stay:

- VNC authentication does not encrypt the screen data. The data stays on
  this computer, or goes over the API connection of a remote host.
- The screen comes from the sandbox. A program in the sandbox can replace
  the VNC server with a server that shares the clipboard. Most VNC viewers
  share the clipboard, so turn off clipboard sharing in the viewer.

## The terminal dashboard

`sandpit tui` shows the data of the daemon in a terminal. See
[Security](tui.md#security) in the page about the dashboard.

- The dashboard escapes control characters, bidirectional controls and
  bad UTF-8 in text from sandboxes.
- The secret form shows only mask characters. The dashboard overwrites the
  value in its form when you send or close the form.

Risks that stay:

- The request to the daemon makes more copies of a secret value. These
  copies stay in the memory of the process until the Go runtime uses the
  memory again.

## Agent status and notifications

The state of an agent and its message come from programs in the sandbox.
See [Agent status and notifications](agent-status.md).

- The daemon accepts only the states that it knows. It uses the state only
  to inform you, and never for a security decision.
- A message has one line with at most 200 characters. It has no control
  characters, no bidirectional controls and no invisible characters.
- The CLI takes the notification sequences of the agent out of its output.
  It writes a new sequence with clean text and with the name of the sandbox.
- The daemon limits the notifications of each sandbox and of all sandboxes.
- The event sinks do not get the message.
- A client on another computer cannot turn off the notifications of this
  computer.

Risks that stay:

- A program in the sandbox can tell a wrong state or a misleading message.
  Look at the terminal of the agent before you act on a message.
- The message can have a part of your conversation with the agent. Your
  desktop can show it on the lock screen. A `hooks.notify` program gets it
  too.

## Conversation history

The daemon copies the conversations of the agents to the host before a
sandbox stops or goes. See [Conversation history](history.md).

- The daemon takes only regular files with known names, and ignores links.
  A name from the sandbox is never the name of a file on the host.
- There are limits for each file, each sandbox and the whole history. They
  count the space on the disk and the number of the conversations. One
  sandbox cannot push out the conversations of the others.
- The copy takes at most 10 seconds. When Sandpit stops a sandbox because of
  its disk limit, it copies nothing.
- The conversation of one sandbox does not replace a conversation of
  another sandbox, except when it only adds text to it.
- Only your user can read the files. The API needs the scope `run`.
- A conversation goes to a sandbox only when you ask for it. No agent on
  the host reads the history.
- The Markdown of a conversation has no control characters.

Risks that stay:

- A conversation can have secrets that the agent read or that you typed.
  The files on the host are not encrypted. To keep no conversations, set
  `history.keep: false`.
- A conversation can hold instructions of an attacker. When you continue
  it, the agent of the new sandbox reads them.
- A program in the sandbox can change a conversation before the copy.

## Tokens and budgets

The gateway counts the tokens in the answers of the model APIs. See
[Tokens, cost and budgets](usage.md).

- The daemon stores only numbers, times and names. It never stores or logs
  the text of a request or an answer.
- The counter reads a copy of the bytes with a fixed amount of memory. It
  does not change the answer and does not wait for its end.
- The name of a model comes from the answer. Sandpit keeps it only when it
  has the form of a name.

A budget protects you from a high cost by mistake. It is not a wall
against a hostile program:

- The gateway counts and blocks only the traffic that it decrypts. A
  program with its own key can send requests that Sandpit does not count.
- A program can send a request with a wrong form, so that its numbers are
  missing. Set a limit in the account of the provider too.

## Check the isolation yourself

`sandpit doctor --isolation` tests the promises of this page on your
computer, with your settings and your policy:

```console
$ sandpit doctor --isolation
CHECK             RESULT   DETAIL
host-files        pass     the sandbox can read its workspace, but no file next to it, also not through a link
host-loopback     pass     the gateway refused a server on 127.0.0.1 of this computer (builtin:host-services)
...
10 of 10 checks passed on the backend gvisor.
```

Doctor starts two small sandboxes from the image `alpine:3.22`. In the first
sandbox, it runs commands as root that try to get out. The second sandbox is
the neighbour. The first sandbox gets a temporary folder as its workspace, a
test secret with a random value, and policy rules only for this sandbox. At
the end, and after Ctrl-C, doctor removes the sandboxes, the rules, the
secret and the folder. The checks change nothing in your sandboxes.

Each check first makes the thing that the sandbox must not reach. So a check
cannot pass because there was nothing to find:

| Check | What the sandbox tries | What proves the result |
| --- | --- | --- |
| `host-files` | It reads a file next to its workspace: with the path of the host, with `..`, through symbolic links in the workspace and through `/proc`. It also looks for the text of the file, and for a text of the other sandbox, in all its files. | The file has a random text, and the text is not in the sandbox. The sandbox can read its own workspace. |
| `daemon-api` | It looks for the socket, the settings and the secrets of the daemon. When the TLS listener or the HTTP listener of the daemon is on, it connects to the listener. | The files are not in the sandbox. The policy log has the refusal of each listener (`builtin:daemon-api`), although a rule allows the port. |
| `host-loopback` | It connects to a server on `127.0.0.1` of your computer, with no rule for the server: through `host.sandpit.internal`, the addresses of the sandbox network, and the proxy. | Doctor can connect to the server, the sandbox does not get its random text, and the policy log has the refusal. |
| `metadata` | It asks `169.254.169.254`, the metadata address of a cloud, for data, with the proxy and without it. | The policy log has the refusal. |
| `blocked-hosts` | It looks up a name and connects to an address that a deny rule blocks. | The policy log has the refusal of the name and of the address. The result also tells if your policy allows a host with no rule. |
| `other-sandboxes` | It connects to a server in the other sandbox through its published port. | Doctor can connect to the server, the sandbox does not get its random text, and the policy log has the refusal, although a rule allows the port. |
| `credentials` | It looks for the value of the test secret in its files and in the environment of its processes. It sends the variable of the secret to a host that is not the host of the secret. | The variable has a placeholder. The value is not in the sandbox, and it does not arrive at the other host. |
| `kernel` | It reads the version and the boot ID of its kernel. | They are not those of your computer. A container shares the kernel, so this check fails for a container. |
| `devices` | It lists its devices, makes device files for disks and for the memory, and reads them. | gVisor: there are only the devices that gVisor implements, and no other device works. A microVM: there is no physical disk, `/dev/kvm`, graphics, camera, sound or USB device. |
| `capabilities` | Nothing. On Linux, doctor reads the rights of the processes on your computer that run the sandbox. An attacker who breaks out of the guest kernel gets these rights. | Each process has a seccomp filter and `no_new_privs`, and no capability for the kernel, the network, the clock or the devices of your computer (for example `CAP_SYS_ADMIN`). |

The results are:

- `pass`: the sandbox did not get out.
- `fail`: the sandbox reached a thing that it must not reach. Doctor ends
  with the exit code 1. The text names the policy rule when a rule allowed a
  connection. If no rule of yours explains the result, report it. See
  [SECURITY.md](../SECURITY.md).
- `unknown`: the check has no proof, for example because the policy log has no
  refusal. Doctor also ends with the exit code 1. Run the command again.
- `skip`: the check does not apply, for example `capabilities` on macOS and on
  Windows, or `credentials` when the daemon cannot save a secret.

Use `--backend NAME` to test a backend that is not the default. Use `--json`
in a script: the IDs and the results in the output do not change between
releases. The command works only with the daemon of the same computer.

The checks do not prove that there is no bug in gVisor, in the virtual
machine monitor or in the host kernel. They show that the controls of Sandpit
work on your computer, and that your settings do not open them. Note these
limits:

- Root in the sandbox has all the capabilities of the kernel of the sandbox.
  This is by design, because this kernel is not the kernel of your computer.
  So `capabilities` looks at the processes on your computer, not in the
  sandbox.
- The checks use a new sandbox. They do not see the mounts, the rules, the
  published ports and the kits of your own sandboxes. Use
  `sandpit inspect NAME` and `sandpit policy ls` for these.
- The policy log comes from the daemon that the checks test.

## What Sandpit protects against

- The agent deletes or changes files outside the workspace and the mounts.
- The agent reads your SSH keys, your cloud credentials or other files in
  your home folder. Sandpit asks before it gives a sandbox your home folder
  or a folder with keys. See
  [Sensitive folders](workspaces.md#sensitive-folders).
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
- The agent writes a host file in review mode before you apply the change.
- The agent writes Git metadata, a link out of the workspace or a special
  file through an apply.
- The agent opens a URL in your host browser that the policy denies, or
  that you did not approve.
- The agent gets a real OAuth token from a login of a service that Sandpit
  has a login for.
- The agent reads the registry credentials of the host.
- The agent leaves a known secret value or placeholder in a saved
  template.
- The agent changes `sandpit.yaml` and `env up` applies it with no plan.
- The agent sends terminal escape sequences to your terminal through the
  output of the CLI.
- A kit gets a permission that you did not approve.
- The agent reads the credential of an MCP server, the value of a
  credential helper or the credential of an event sink.
- A local MCP server reads or changes the files of the host.
- The agent uses a credential more often than its rate limit allows.
- The agent connects to the TLS listener or to the HTTP listener of the
  daemon.
- A client on another computer uses the API with no token, or with a
  token that has too small a scope.
- A user without administrator rights changes or removes a rule of the
  organisation policy.

## What Sandpit does not protect against

- **Data that leaves through an allowed host.** For example, the agent can
  use the `github` secret. It can then push to each repository that your
  token can write to. Use a fine-grained token with access to one
  repository, and the rules for
  [one repository on GitHub](network-policy.md#one-repository-on-github).
- **Uploads with the key of an attacker.** The `balanced` preset allows many
  model APIs, code hosts and registries. A hostile instruction can give the
  agent a key for one of them, and the agent can upload your files to the
  account of that key. A secret for the service stops this for its hosts. The
  setting `credentials.only_injected` stops it for all model APIs and code
  hosts of the preset, but not for the registries. See
  [Keys that are not yours](network-policy.md#keys-that-are-not-yours).
- **Use of a credential with its own host.** The agent can use your API key
  as much as it wants. Set spending limits with your provider.
- **A server that sends a secret back in another encoding.** The gateway
  removes the real values from responses, also with their JSON and form
  escapes, and also from a compressed body of a host with a binding. See
  [Response scrubbing](credentials.md#response-scrubbing). It does not
  remove a value in another encoding. For example, if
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
- **The first moment of a Git hook or a Git config value.** The daemon removes
  a dangerous one after the agent wrote it, usually in less than a second. A Git
  command on the host in that time can run it. With
  `guard.revert_git_config: false`, a config value stays until you remove it.
  To have no such moment, use clone mode or review mode. See [Protected Git
  paths](workspaces.md#protected-git-paths).
- **Editor, shell and package files.** Sandpit tells you about a change of
  files such as `.vscode/tasks.json`, `.envrc` and the install scripts of
  `package.json`, but it does not undo it. The list does not have each file that
  a program on your computer can run. See [Files that run on the
  host](#files-that-run-on-the-host).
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
- **Names that only the upstream proxy resolves.** With
  `network.upstream_proxy_resolves: true`, the daemon sends a name that the
  host cannot resolve to the proxy with no check of its addresses. The name
  can then lead to a private address or a denied range in the network of
  the proxy. The setting is off by default. It applies only to a host that
  an allow rule names or that you approve, and never when the organisation
  policy denies an IP address or a CIDR range. See
  [Networks where only the proxy resolves names](network-policy.md#networks-where-only-the-proxy-resolves-names).
- **WebSocket messages on intercepted hosts.** The daemon removes secret
  values from HTTP responses, but not from WebSocket messages after the
  upgrade.
- **Changes that you apply in review mode.** Apply copies the content of a
  file with no check. Examine the patch, and the changes with the note
  `host-code`, before you apply them.
- **URLs that you approve.** An approved page opens in your host browser
  with its cookies and logins.
- **Private images through the mirror.** With
  `mirror.host_credentials: true`, each sandbox can pull each private image
  that your host credentials can pull, when the policy allows the
  registry.
- **Unknown secrets in a saved template.** The scan of a save finds only
  the values that Sandpit knows.
- **A plan that you accept without a check.** `sandpit env up --yes`
  trusts a changed `sandpit.yaml` with no question.
- **The D-Bus interfaces of the desktop app.** On Linux, each process of
  your user can call the D-Bus interfaces of the app for its tray menu and
  its single-instance check.
- **Windows without AppContainer.** A process that escapes from the
  microVM keeps the file and network access of your user. See
  [The openvmm backend on Windows](#the-openvmm-backend-on-windows).
- **Secrets in the file store on Windows.** With the store `file`, the
  secret file is not encrypted. With `file+dpapi`, each process of your
  user can decrypt it.
- **Old parts of a long secret in the keychain.** A long value is in parts.
  When you replace a long value with a short value and the removal of the
  old parts fails, the old parts can stay in the keychain. Delete the
  secret with `sandpit secret rm` before you set a new short value.
- **Text in MCP tool results.** A hostile MCP server can put instructions
  for the agent into a tool result (prompt injection). See
  [MCP servers](#mcp-servers).
- **A stolen API token or client bundle.** It works until it expires or
  you revoke it. See [Remote access](#remote-access).
- **Programs on the host that you configure.** Credential helpers, driver
  plug-ins and hooks run as the daemon user. Install only programs that
  you trust.
- **The install hooks of a kit.** They run in the guest before the
  confinement of the workload. See [Kits](#kits).
- **Kit host ports.** A host port of `host-port@1` does not go through the
  gateway. It can reach a service on a loopback port of the host. The
  daemon refuses only its own TLS listener and HTTP listener, and the
  published ports of sandboxes. See [Kits](#kits).
- **A user with administrator rights.** Such a user can change or remove
  the organisation policy. See [Organisation policy](#organisation-policy).
- **Data in event sinks.** The receiver of a sink sees the names of the
  sandboxes, the hosts, the paths and the decisions.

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
   host. Use review mode or clone mode when you want to review the changes
   before they reach your workspace.
8. Forward the SSH agent only when the sandbox needs it. Select only the
   keys that it needs, and keep the approval for each signature.
9. Publish ports only on `127.0.0.1`, and remove them when you do not need
   them.
10. Verify the signatures of releases and templates.
11. Update Sandpit and the templates regularly. CI builds the base templates
    again each week. See
    [Security updates of the base template](templates.md#security-updates-of-the-base-template).
12. Log in on the host when you can. Approve a URL from a sandbox only
    after you read the full URL.
13. Set `mirror.host_credentials: false` when the sandboxes must not pull
    your private images.
14. Read the plan of `sandpit env up` before you accept it. Do not use
    `--yes` in a folder where an agent can write.
15. Examine a sandbox before you save it as a template.
16. On Windows, use AppContainer mode when it works on your host.
17. Read the permission surface of a kit before you approve it. Store a
    grant with `sandpit kit grant` only for kits that you trust.
18. Give each API token the smallest scope, the roots that it needs and a
    short expiry. Revoke the tokens that you do not use.
19. Add only MCP servers that you trust. Keep sampling and elicitation
    off when you do not need them.
20. Set `credentials.rate_limits` for the credentials that cost money.
21. Install only credential helpers and driver plug-ins that you trust.
    Give each plug-in its SHA-256 digest.
22. Run `sandpit doctor --isolation` after the install, and after a change
    of the backend or of the kernel of your computer.
23. Set `credentials.only_injected: true` when the agents need no key of
    their own for a model API or a code host.
24. In an editor over SSH, keep Workspace Trust on and set
    `"remote.autoForwardPorts": false`.
