# Concepts

This page explains the parts of Sandpit and how they work together. The
parts are the sandbox, the backend, the agent, the template, the workspace
and the environment file. The other parts are the daemon, the helper, the
guest, the gateway, the published ports and the desktop app.

## Overview

```text
  sandpit CLI, desktop app, Go SDK, curl
           |
           |  REST API over a Unix socket, or a named pipe on Windows
           |  (same user only)
           v
+------------------ sandpitd (one for each user) ------------------+
| API, policy engine, secret store, egress proxy, registry mirror, |
| sandbox manager, OAuth logins, audit log                         |
+------------------------------------------------------------------+
           |  helper socket               ^  guest TCP and DNS streams
           v                              |
+--------------- sandpit-vmm (one for each sandbox) ---------------+
| user-space network stack; on Linux also a network namespace,     |
| on Windows a job object with a restricted token.                 |
| No secrets, no outbound network.                                 |
|                                                                  |
|   +--------- guest: gVisor runsc, or a microVM ----------+       |
|   | sandpit-init (PID 1) -> agent, shells, dockerd       |       |
|   +------------------------------------------------------+       |
+------------------------------------------------------------------+
```

Control goes down from the clients to the guest. The only network path out
of a sandbox goes from the guest, through the helper, to the egress proxy in
the daemon. The proxy applies the policy and adds the credentials. A
[published port](#published-ports) goes the other way: from the host into
the sandbox, over the guest agent channel that `sandpit exec` also uses.

## Sandbox

A sandbox is an isolated Linux environment for one agent and one workspace.

- **Key.** Sandpit finds a sandbox by its workspace path and its agent. A
  second `sandpit run claude` in the same folder uses the same sandbox.
- **Name.** The default name is `<agent>-<workspace folder name>`, for
  example `claude-my-app`. A name has 2 to 63 letters, digits, hyphens or
  periods. If another workspace has the name already, Sandpit adds `-` and
  4 hex digits. The names `default`, `global` and `system` are reserved.
- **ID.** Each sandbox also has an ID of 12 hex digits. Commands and API
  calls accept the name or the ID.
- **Disk.** A sandbox keeps its disk until you remove it with `sandpit rm`.
  The disk holds all changes outside the workspace, for example installed
  packages and Docker images.
- **Limits.** Each sandbox has CPU, memory and disk limits. The defaults
  come from [settings.yaml](configuration.md). `sandpit run --cpus
  --memory --disk` changes them for a new sandbox.

The states of a sandbox are `creating`, `stopped`, `starting`, `running`,
`stopping`, `removing` and `error`.

### Default limits

| Limit | Default |
| --- | --- |
| CPUs | Half of the host CPUs, at least 1. |
| Memory | Half of the host memory, at least 512 MiB and at most 32 GiB. |
| Disk | 64 GiB. |

On the gVisor backend, the daemon checks the disk use of each running
sandbox every 30 seconds, and more often when the disk grows near its
limit. When the disk uses more than its limit, the daemon sends a
`disk-limit` alert and stops the sandbox. A sandbox above its disk limit
cannot start: remove it with `sandpit rm` and make a new one with a larger
`--disk`. A sandbox can go above its limit by what it writes between two
checks, before the daemon stops it. The workspace is a host folder, so its
files do not count.

On the microVM backends, the disk of the sandbox has the size of the disk
limit. When the disk is full, programs in the sandbox get the error "No
space left on device", and the sandbox continues to run. Remove files in
the sandbox to make space. The virtual machine applies the CPU and memory
limits.

On the gVisor backend with no root, runsc cannot use cgroups, so it does
not apply the limits.
The daemon then puts each sandbox in a systemd user scope with the CPU,
memory and process limits. This needs cgroup v2 and the systemd user
manager: run the daemon as the systemd user service `sandpitd`. If the host
does not have these, the sandbox has no CPU, memory or process limits, and
`sandpit inspect` and `sandpit doctor` show `resource-limits` as a limited
feature. See
[A rootless sandbox has no resource limits](troubleshooting.md#a-rootless-sandbox-has-no-resource-limits).

## Backend

The backend gives the isolation boundary.

| Backend | Hosts | Releases |
| --- | --- | --- |
| gVisor (`gvisor`) | Linux with or without KVM | In the Linux packages. |
| MicroVM with libkrun (`libkrun`) | Linux with KVM | In the Linux packages. |
| MicroVM with Virtualization.framework (`vz`) | macOS 13 or later on Apple silicon | Not yet. See [macOS](install.md#macos). |
| MicroVM with OpenVMM (`openvmm`) | Windows 10 version 2004 or later, or Windows 11, with the Windows Hypervisor Platform | Not yet. See [Windows](install.md#windows). |

A microVM is a small virtual machine with its own Linux kernel. The guest
runs behind hardware virtualisation, so an attacker must find a bug in the
hypervisor or in the virtual machine monitor. On Linux, the libkrun backend
needs `/dev/kvm` (see
[Prepare the host for the libkrun backend](install.md#prepare-the-host-for-the-libkrun-backend)).
On macOS, the vz backend uses Virtualization.framework (see
[macOS](install.md#macos)). On Windows, the openvmm backend runs OpenVMM
on the Windows Hypervisor Platform (see
[Turn on the Windows Hypervisor Platform](install.md#turn-on-the-windows-hypervisor-platform)).
Each microVM starts from the read-only base disk of its template (see
[Base disks](templates.md#base-disks)).

gVisor is a user-space kernel. It receives the system calls of the sandbox,
so the sandbox does not use the host kernel directly. Sandpit uses the
systrap platform, which needs no virtualisation. The daemon runs gVisor
with no root: it makes a user namespace and a network namespace for each
sandbox.

gVisor gives a weaker boundary than a virtual machine. See
[Security](security.md).

`--backend` selects the backend of a new sandbox. The `backend` setting
gives the default. The values are `auto`, `gvisor`, `libkrun`, `vz`,
`openvmm` and `microvm`:

- `auto`, the default, selects the first backend that works on the host:
  `libkrun`, then `vz`, then `openvmm`, then `gvisor`.
- `microvm` is the microVM backend of the host: `libkrun` on Linux, `vz`
  on macOS and `openvmm` on Windows.
- A backend of another operating system gives an error. `vz` works only
  on macOS, and `openvmm` works only on Windows. `gvisor` and `libkrun`
  work only on Linux.

A sandbox keeps the backend of its create. A change of the setting applies
only to new sandboxes. `sandpit doctor` shows the backends that work on the
host, and `sandpit inspect` shows the backend of a sandbox.

## Agent

An agent is a coding agent that runs in a sandbox. Sandpit has an adapter
for each agent. The adapter gives:

- the default template,
- the start command,
- the credential services whose placeholders the agent gets,
- the hosts that the sandbox allows by default,
- extra environment variables,
- the guest paths of the agent state, which a template save leaves out,
- for an agent with an OAuth login, the agent files that get the
  placeholder tokens of the login.

| Agent | Program | Default template |
| --- | --- | --- |
| `claude` | Claude Code | The official template `claude-code` |
| `codex` | OpenAI Codex CLI | The official template `codex` |
| `gemini` | Gemini CLI | The official template `gemini` |
| `shell` | A login shell with no agent: Bash, or `sh` when the template has no Bash | `ghcr.io/sandpit/base:1` |
| `copilot`, `opencode`, `kiro` | Copilot CLI, OpenCode, Kiro | The official templates `copilot`, `opencode` and `kiro` |
| `docker-agent` | Docker Agent | The official template `docker-agent` |

Claude Code, Codex and Gemini CLI can use an account in place of an API
key. With an OAuth login, the real tokens stay on the host, and the
sandbox gets only placeholder tokens. See
[OAuth logins](credentials.md#oauth-logins).

The official agent templates are not published. The CLI builds the
template of an agent on your computer the first time that you use the
agent, from the published base template. See
[Agent templates on first use](templates.md#agent-templates-on-first-use).
The labels of a template can change the values of the adapter. See
[Templates](templates.md#labels).

### Agent session

The agent runs in a terminal session in the sandbox, as the user `agent`,
in the workspace folder.

- The agent keeps running when no terminal is attached, and when your
  terminal or SSH connection closes. The CLI sends no signals to a terminal
  session.
- The session keeps the last 256 KiB of output. When you attach again, you
  see this output first.
- `sandpit attach NAME` attaches your terminal to the agent session. To
  detach, press Ctrl-P, then Ctrl-Q.
- `sandpit exec -it NAME -- bash` opens another session in the same
  sandbox.

## Template

A template is a normal OCI image with the agent and its tools. You can
build it with any OCI tool, for example Docker Buildx, Podman or Buildah.

1. The daemon pulls the template on the host. It uses the Docker credential
   helpers of the host for private registries.
2. The daemon prepares the image one time. For the gVisor backend, it
   unpacks the files. For the microVM backends, a builder VM makes a base
   disk. All sandboxes of the template share the result, read-only.
3. Each sandbox writes its changes to its own disk, over the template files.

The base template `ghcr.io/sandpit/base:1` is published and signed. It has
Docker Engine with Buildx and Compose, Git, GitHub CLI, Node.js, Python
with uv, Go, PHP, Ruby, Java, Rust, the database servers PostgreSQL,
MariaDB and Valkey (the BSD-licensed fork of Redis), SQLite, and Playwright
with Chromium. The Redis names `redis-server` and `redis-cli` start Valkey.
For `linux/amd64`, it is 1.47 GB compressed (the download) and 5.72 GB
unpacked. See [Contents of the base template](templates.md#contents-of-the-base-template).

The official agent templates, for example `claude-code`, are Dockerfiles in
the Sandpit binaries. Each one starts from the base template. The CLI builds
an agent template on your computer the first time that you use the agent,
once for each Sandpit version. The daemon never pulls or builds an official
agent template.

`sandpit template ls`, `pull`, `build`, `save` and `rm` manage the
templates on the host. `sandpit template save` makes a template from a
sandbox. See [Templates](templates.md) and
[Save a sandbox as a template](templates.md#save-a-sandbox-as-a-template).

The daemon can keep a cache of the images that Docker in the sandboxes
pulls. See [Registry mirror](templates.md#registry-mirror).

## Workspace

The workspace is the host folder that the agent works in.

| Mode | How it works |
| --- | --- |
| `direct` | The host folder is in the sandbox at the same absolute path. Changes show at once on both sides. This is the default. |
| `mountless` | No host files. The agent works in the template working folder, `/home/agent/workspace`. |
| `clone` | The repository is read-only in the sandbox, at `/run/sandbox/source`. The agent works in a private clone on the sandbox disk. You get its commits with `git fetch sandpit-<name>` on the host. |
| `review` | The sandbox sees the host folder at the same absolute path, through an overlay. The host folder is the read-only lower layer. The writes of the sandbox go to the upper layer on the sandbox disk. `sandpit diff` shows the changes, and `sandpit apply` copies them to the host folder. |

The mode is fixed when you make the sandbox. See [Workspaces](workspaces.md),
[Clone mode](workspaces.md#clone-mode) and
[Review mode](workspaces.md#review-mode).

On Windows, the workspace path in the sandbox is the host path in the form
`/c/Users/...`. See
[Workspaces on Windows](workspaces.md#workspaces-on-windows).

In direct mode, the daemon watches the host folders of the sandbox. The
guest agent replays each host change in the sandbox, so that file watchers
in the sandbox see your changes. See [File watchers](workspaces.md#file-watchers).

## Environment file

An environment file, `sandpit.yaml`, lists the sandboxes of a project. Put
it in the folder of the project, and add it to version control.

- `sandpit env up` makes and starts the sandboxes of the file.
  `sandpit env down` stops them.
- An entry describes one sandbox: its agent, workspace, template, network
  rules, published ports, secret names and setup commands.
- The file holds no secret values, and it cannot run a command on the
  host.
- `env up` shows a plan and asks before it applies a file that is new or
  that changed. An agent in direct mode can change the file, so examine
  the plan.
- The network rules of the file get the rule source `env`, and apply only
  to the sandbox of the entry.
- `env up` gives each sandbox the labels `io.sandpit.env.file` and
  `io.sandpit.env.key`, and finds the sandbox again by these labels.

See [Environment files](environment-files.md).

## Daemon

`sandpitd` is the daemon. Each user runs one daemon, as that user, not as
root.

- On Linux and macOS, it serves the REST API on the Unix socket
  `<runtime>/sandpitd.sock`, for example
  `$XDG_RUNTIME_DIR/sandpit/sandpitd.sock`. On Windows, it serves the API
  on the named pipe `\\.\pipe\sandpitd-<SID>-<hash>` of your user. The
  CLI, the desktop app and the SDK use only this API. See
  [Local API](api.md).
- It owns the policy engine, the secret store, the egress proxy and the
  sandbox manager.
- It opens the host ports of [published ports](#published-ports).
- It runs the SSH agent filter of the sandboxes with SSH agent forwarding.
  See [SSH agent forwarding](credentials.md#ssh-agent-forwarding).
- It runs the OAuth logins on the host, and refreshes the OAuth tokens.
  See [OAuth logins](credentials.md#oauth-logins).
- It gets the URLs that programs in a sandbox open with the browser shim.
  It opens a URL in a browser on the host only after it checks the URL and
  the network policy, or after your approval.
- It runs the [registry mirror](templates.md#registry-mirror) and keeps
  its cache.
- It writes the audit log of network decisions.
- It reads `policy.yaml` and `settings.yaml` again on `SIGHUP`. Windows has
  no `SIGHUP`, so restart the daemon there.
- It sends no telemetry.

The sandboxes keep running when the daemon stops or restarts. A new daemon
finds the running sandboxes again and connects to them.

## Helper

`sandpit-vmm` is the helper process. Each sandbox has one helper. The daemon
starts it; do not run it yourself.

On the gVisor backend, the helper:

1. Makes the network namespace of the sandbox and a TAP device in it.
2. Mounts the root file system of the sandbox: the template files with the
   sandbox disk over them.
3. Starts gVisor `runsc`.
4. Locks itself down with Landlock and seccomp. As root, it also drops its
   capabilities. With no Landlock in the kernel (before Linux 5.13), a
   rootless helper has only seccomp, and `sandpit doctor` shows
   `helper-jail` as a limited feature. A root daemon does not start a
   sandbox with no Landlock.
5. Runs the user-space network stack. The stack ends each guest TCP
   connection and sends the stream to the daemon.

On the microVM backends, the helper holds one microVM. The network of the
microVM connects only to the user-space network stack of the helper.

- On Linux, the helper runs in its own network namespace with no network
  card. It loads libkrun, and locks itself down with Landlock, seccomp and
  a small set of capabilities before the microVM starts.
- On macOS, the helper applies a Seatbelt profile after the microVM
  starts. The profile refuses IP networks and new processes. The helper
  can write only in its runtime folder. In `/Users` and `/Volumes`, it can
  read only the folders of the sandbox.
- On Windows, the daemon starts the helper in a job object with a
  restricted token. The helper runs `openvmm.exe` as a child process in
  the same job. The microVM has no network card: the guest sends its
  Ethernet frames over vsock to the network stack of the helper.

In [review mode](workspaces.md#review-mode), the helper of a gVisor
sandbox mounts the overlay of the workspace on the host before gVisor
starts. In a microVM, the guest agent mounts the overlay in the guest
kernel.

The helper has no secrets and no outbound network. A crash of one helper
does not stop the daemon or the other sandboxes.

## Guest

The guest is the Linux environment in the sandbox. `sandpit-init` is
PID 1 of the guest, a static Go binary. At start, it:

- installs the Sandpit CA certificate, so that the guest trusts the proxy
  for intercepted hosts,
- gives the `agent` user the UID of your host user, so that file ownership
  stays correct in the workspace (UID and GID 1000 on Windows),
- writes the Git `user.name` and `user.email` of your host,
- writes the agent files with the placeholder tokens of an OAuth login,
- starts the agent in a terminal session,
- starts `dockerd` on the first use of the Docker socket.

It also runs the commands of `sandpit exec`, copies files for
`sandpit cp`, forwards the connections of published ports to the guest
ports, serves the SSH agent socket of the guest and replays host file
events.

The guest gets these environment variables:

| Variable | Value |
| --- | --- |
| `HTTP_PROXY`, `HTTPS_PROXY`, `http_proxy`, `https_proxy` | `http://gateway.sandpit.internal:3128` |
| `NO_PROXY`, `no_proxy` | `localhost,127.0.0.1,::1,registry.sandpit.internal,mcp.sandpit.internal` |
| `SANDPIT` | `1` |
| `SANDPIT_SANDBOX` | The sandbox name. |
| `NODE_EXTRA_CA_CERTS` | `/.sandpit/ca.pem` |
| `SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE`, `CURL_CA_BUNDLE`, `GIT_SSL_CAINFO` | The system CA bundle, with the Sandpit CA added. |
| Credential variables, for example `ANTHROPIC_API_KEY` | A placeholder. See [Credentials](credentials.md). |
| The variables of your custom secrets | A placeholder, when the secret has a value. See [Custom secrets](credentials.md#custom-secrets). |
| `SSH_AUTH_SOCK` | `/run/sandpit-ssh/agent.sock`. Only a sandbox with SSH agent forwarding gets it. |
| `BROWSER` | `/run/sandpit-browser/sandpit-browser`, the browser shim, when the setting `oauth.browser_shim` is on. It is on by default. A `BROWSER` value of the agent adapter, or of the `env` of the sandbox (`sandpit run --env`), has priority. See [Log in in the sandbox](credentials.md#log-in-in-the-sandbox). |

## Gateway

The gateway is the network stack in the helper together with the egress
proxy in the daemon. It is the only network path out of a sandbox.

- The guest has the address `192.168.127.2`. Its default route and its DNS
  server are the gateway, `192.168.127.1` (`gateway.sandpit.internal`).
- The forward proxy listens on `gateway.sandpit.internal:3128`.
- Programs that do not use the proxy settings, and containers in the
  sandbox, use the transparent path. The gateway reads the host name from
  the TLS SNI or the HTTP `Host` header.
- Each sandbox has its own gateway. There is no route between sandboxes.
  The gateway also refuses the host addresses of published ports. See
  [Published ports of other sandboxes](network-policy.md#published-ports-of-other-sandboxes).
- The gateway serves the registry mirror of the daemon at
  `http://registry.sandpit.internal:5000`. See
  [Registry mirror](network-policy.md#registry-mirror).

See [Network policy](network-policy.md).

## Published ports

A published port makes a TCP server in a sandbox available on the host:

```console
$ sandpit port publish claude-my-app 8080:3000
127.0.0.1:8080 -> 3000/tcp
```

- The daemon listens on the host port, by default on `127.0.0.1`.
- For each connection, the daemon opens a stream to the guest agent. The
  guest agent connects to the guest port on `127.0.0.1`, or on `::1`.
- The connections do not go through the gateway, so they need no network
  rule.
- The daemon keeps the published ports with the sandbox. It closes the host
  ports when the sandbox stops, and opens them again when it starts.

See [Published ports](ports.md).

## Docker in the sandbox

Each sandbox can run its own Docker Engine. `sandpit-init` starts `dockerd`
on the first use of `/var/run/docker.sock`. Docker data stays on the sandbox
disk, and sandboxes do not share images.

In a microVM, the guest runs the full Docker Engine with its own network
rules.

On the gVisor backend, Docker works with extra `runsc` settings, and some
builds fail. Sandpit marks this feature as limited: `sandpit inspect` shows
`docker` in the list of limited features. The `docker` setting turns Docker
off for new sandboxes. A sandbox keeps the value of the setting at its
create.

On gVisor, containers on a Docker bridge network can connect out of the
sandbox, and Compose service names resolve. `sandpit-init` uses the
`iptables-legacy` programs of the template for this. The base template has
them. With a template that does not have them, the sandbox gets the limited
feature `docker-network`: containers on a bridge network cannot connect
out, and containers with `--network=host` still work. See
[Docker in the sandbox fails](troubleshooting.md#docker-in-the-sandbox-fails).

The containers use the same network path as the sandbox. The policy log
shows their connections as connections of the sandbox. The containers do
not trust the Sandpit CA, so HTTPS from a container to a host that the
gateway decrypts fails. See
[TLS errors on intercepted hosts](troubleshooting.md#tls-errors-on-intercepted-hosts).

## Desktop app

The desktop app is a client of the daemon, as the CLI is. It uses only the
API of the daemon. It shows the sandboxes, a terminal in a sandbox, the
changes of a review sandbox, the network policy, the secrets, the
templates and the settings. Its tray icon shows the approvals that wait.
The sandboxes keep running when you close the app.

The app opens no network port. It can start the daemon, and it can install
a per-user service that starts the daemon at login. The releases do not
contain the app yet. See [The desktop app](desktop.md).

The program of the app is `sandpit-desktop`. It has these options:

| Option | What it does |
| --- | --- |
| `--host HOST` | Connects to another daemon, as `sandpit --host` does. The default is the daemon of your user, or the value of `SANDPIT_HOST`. |
| `--hidden` | Starts the app with no visible window. |
| `--version` | Shows the version, and stops. |

## Long operations

Create, start, stop, remove, template pull, template save and an OAuth
login on the host are long operations. The API returns an operation object
at once, and the work runs in the background. The CLI waits for the
operation and shows its progress. You can cancel a template save or a
login that has not ended. See [Long operations](api.md#long-operations).
