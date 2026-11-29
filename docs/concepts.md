# Concepts

This page explains the parts of Sandpit and how they work together: the
sandbox, the agent, the template, the workspace, the daemon, the helper,
the guest, the gateway and the published ports.

## Overview

```text
  sandpit CLI, Go SDK, curl
           |
           |  REST API over a Unix socket (same user only)
           v
+------------------ sandpitd (one for each user) ------------------+
| API, policy engine, secret store, egress proxy,                  |
| sandbox manager, audit log                                       |
+------------------------------------------------------------------+
           |  helper socket               ^  guest TCP and DNS streams
           v                              |
+--------------- sandpit-vmm (one for each sandbox) ---------------+
| user-space network stack; on Linux also a network namespace.     |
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

| Backend | Hosts | Phase |
| --- | --- | --- |
| gVisor (`gvisor`) | Linux with or without KVM | Phase 1 |
| MicroVM with libkrun (`libkrun`) | Linux with KVM | Phase 2 |
| MicroVM with Virtualization.framework (`vz`) | macOS 13 or later on Apple silicon. The releases do not contain it yet. | Phase 2 |
| MicroVM with OpenVMM | Windows | Phase 3 |

A microVM is a small virtual machine with its own Linux kernel. The guest
runs behind hardware virtualisation, so an attacker must find a bug in the
hypervisor or in the virtual machine monitor. On Linux, the libkrun backend
needs `/dev/kvm` (see
[Prepare the host for the libkrun backend](install.md#prepare-the-host-for-the-libkrun-backend)).
On macOS, the vz backend uses Virtualization.framework (see
[macOS](install.md#macos)). Each microVM starts from the read-only base
disk of its template (see [Base disks](templates.md#base-disks)).

gVisor is a user-space kernel. It receives the system calls of the sandbox,
so the sandbox does not use the host kernel directly. Sandpit uses the
systrap platform, which needs no virtualisation. The daemon runs gVisor
with no root: it makes a user namespace and a network namespace for each
sandbox.

gVisor gives a weaker boundary than a virtual machine. See
[Security](security.md).

`--backend` selects the backend of a new sandbox. The `backend` setting
gives the default. The values are `auto`, `gvisor`, `libkrun`, `vz` and
`microvm`:

- `auto`, the default, selects the first backend that works on the host:
  `libkrun`, then `vz`, then `gvisor`.
- `microvm` is the microVM backend of the host: `libkrun` on Linux and `vz`
  on macOS.
- `vz` gives an error on Linux. `gvisor` and `libkrun` give an error on
  macOS.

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
- extra environment variables.

| Agent | Program | Default template | Phase |
| --- | --- | --- | --- |
| `claude` | Claude Code | The official template `claude-code` | Phase 1 |
| `codex` | OpenAI Codex CLI | The official template `codex` | Phase 1 |
| `gemini` | Gemini CLI | The official template `gemini` | Phase 1 |
| `shell` | A login shell with no agent: Bash, or `sh` when the template has no Bash | `ghcr.io/sandpit/base:1` | Phase 1 |
| `copilot`, `opencode`, `kiro` | Copilot CLI, OpenCode, Kiro | The official templates `copilot`, `opencode` and `kiro` | Phase 2 |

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

`sandpit template ls`, `pull`, `build` and `rm` manage the templates on the
host. See [Templates](templates.md).

## Workspace

The workspace is the host folder that the agent works in.

| Mode | How it works | Phase |
| --- | --- | --- |
| `direct` | The host folder is in the sandbox at the same absolute path. Changes show at once on both sides. This is the default. | Phase 1 |
| `mountless` | No host files. The agent works in the template working folder, `/home/agent/workspace`. | Phase 1 |
| `clone` | The repository is read-only in the sandbox, at `/run/sandbox/source`. The agent works in a private clone on the sandbox disk. You get its commits with `git fetch sandpit-<name>` on the host. | Phase 2 |
| `review` | Writes go to an overlay. `sandpit diff` shows them, and `sandpit apply` copies them to the host. | Phase 3 |

The mode is fixed when you make the sandbox. See [Workspaces](workspaces.md)
and [Clone mode](workspaces.md#clone-mode).

In direct mode, the daemon watches the host folders of the sandbox. The
guest agent replays each host change in the sandbox, so that file watchers
in the sandbox see your changes. See [File watchers](workspaces.md#file-watchers).

## Daemon

`sandpitd` is the daemon. Each user runs one daemon, as that user, not as
root.

- It serves the REST API on the Unix socket
  `$XDG_RUNTIME_DIR/sandpit/sandpitd.sock`. The CLI and the SDK use only
  this API.
- It owns the policy engine, the secret store, the egress proxy and the
  sandbox manager.
- It opens the host ports of [published ports](#published-ports).
- It runs the SSH agent filter of the sandboxes with SSH agent forwarding.
  See [SSH agent forwarding](credentials.md#ssh-agent-forwarding).
- It writes the audit log of network decisions.
- It reads `policy.yaml` and `settings.yaml` again on `SIGHUP`.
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

On the microVM backends, the helper holds one microVM. The only network
card of the microVM connects to the user-space network stack of the helper.

- On Linux, the helper runs in its own network namespace with no network
  card. It loads libkrun, and locks itself down with Landlock, seccomp and
  a small set of capabilities before the microVM starts.
- On macOS, the helper applies a Seatbelt profile after the microVM
  starts. The profile refuses IP networks and new processes. The helper
  can write only in its runtime folder. In `/Users` and `/Volumes`, it can
  read only the folders of the sandbox.

The helper has no secrets and no outbound network. A crash of one helper
does not stop the daemon or the other sandboxes.

## Guest

The guest is the Linux environment in the sandbox. `sandpit-init` is
PID 1 of the guest, a static Go binary. At start, it:

- installs the Sandpit CA certificate, so that the guest trusts the proxy
  for intercepted hosts,
- gives the `agent` user the UID of your host user, so that file ownership
  stays correct in the workspace,
- writes the Git `user.name` and `user.email` of your host,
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
| `NO_PROXY`, `no_proxy` | `localhost,127.0.0.1,::1` |
| `SANDPIT` | `1` |
| `SANDPIT_SANDBOX` | The sandbox name. |
| `NODE_EXTRA_CA_CERTS` | `/.sandpit/ca.pem` |
| `SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE`, `CURL_CA_BUNDLE`, `GIT_SSL_CAINFO` | The system CA bundle, with the Sandpit CA added. |
| Credential variables, for example `ANTHROPIC_API_KEY` | A placeholder. See [Credentials](credentials.md). |
| The variables of your custom secrets | A placeholder, when the secret has a value. See [Custom secrets](credentials.md#custom-secrets). |
| `SSH_AUTH_SOCK` | `/run/sandpit-ssh/agent.sock`. Only a sandbox with SSH agent forwarding gets it. |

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

## Long operations

Create, start, stop, remove and template pull are long operations. The API
returns an operation object at once, and the work runs in the background.
The CLI waits for the operation and shows its progress.
