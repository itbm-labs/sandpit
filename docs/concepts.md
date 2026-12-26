# Concepts

This page explains the parts of Sandpit and how they work together. The
main parts are the sandbox, the backend, the agent, the template, the
workspace, the environment file and the kit. The daemon, the helper, the
guest and the gateway run the sandboxes. The MCP gateway, the published
ports and remote access connect the sandboxes to other programs. The
clients are the CLI, the terminal dashboard, the editors, the SDKs and the
desktop app. The last parts are for administrators: the organisation
policy, event sinks, credential helpers, rate limits and driver plug-ins.

## Overview

```text
  sandpit CLI and dashboard, desktop app, SDKs, editors, curl
           |
           |  REST API over a Unix socket, or a named pipe on Windows
           |  (same user only); from other computers over SSH, TLS, or
           |  HTTP through a tunnel, with an API token
           v
+------------------ sandpitd (one for each user) ------------------+
| API, policy engine, secret store, egress proxy, registry mirror, |
| sandbox manager, OAuth logins, MCP gateway, kit store, audit log |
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
- **Checkpoints and forks.** A checkpoint is a saved state of a sandbox, so
  that you can go back to it. A fork is a new sandbox that starts from the
  state of another one. See [Checkpoints and forks](checkpoints.md).
- **Tasks.** A task runs one prompt in more than one sandbox at the same time,
  so that you can compare the results. See
  [Parallel agents and pull requests](parallel-agents.md).
- **Limits.** Each sandbox has CPU, memory and disk limits. The defaults
  come from [settings.yaml](configuration.md). `sandpit run --cpus
  --memory --disk` changes them for a new sandbox, and
  [`sandpit update`](#change-a-sandbox) changes them for a sandbox that
  exists.

The states of a sandbox are `creating`, `stopped`, `starting`, `running`,
`stopping`, `removing` and `error`.

In the state `error`, `sandpit inspect` shows the cause. Most errors need no
repair: the next `sandpit start` tries again. An operation that stopped half
way, for example because the computer lost its power, can leave a sandbox
that is not complete. Sandpit does not start such a sandbox. It tells you
how to repair it. See
[A sandbox needs a repair](troubleshooting.md#a-sandbox-needs-a-repair).

`sandpit stop NAME` ends the programs in the sandbox, and then the sandbox:

1. Each program gets `SIGTERM`. A program with a terminal also gets
   `SIGHUP`, because an interactive shell ignores `SIGTERM`.
2. The programs get up to 10 seconds to end. `--timeout` changes this time.
   With `--timeout 0`, the programs get no time.
3. The programs that still run get `SIGKILL`.

`sandpit rm -f NAME` does the same with a time of 1 second, and then removes
the disk. `sandpit restart NAME` stops a sandbox and starts it again.
`start`, `stop`, `restart`, `rm`, `prune` and `reset` work on up to 8
sandboxes at the same time. `start`, `stop`, `restart` and `rm` take `--all`
in place of names.

### Change a sandbox

`sandpit update NAME` changes the settings of a sandbox and keeps its disk:

```console
$ sandpit update claude-my-app --memory 8GiB --mount ~/src/shared:/src/shared:ro
Sandbox claude-my-app is updated (running).
Sandbox claude-my-app runs, and it gets these settings at its next start: ...
$ sandpit restart claude-my-app
```

| Setting | Options | Applies |
| --- | --- | --- |
| CPUs and memory | `--cpus`, `--memory` | At the next start. |
| Disk | `--disk` | At once on the gVisor backend. At the next start of a microVM, and the disk can only grow. |
| Environment | `--env`, `--rm-env` | At the next start. |
| Extra mounts | `--mount`, `--rm-mount` | At the next start. |
| Shadow folders and files | `--shadow`, `--rm-shadow` | At the next start. |
| Restart policy, idle timeout and automatic removal | `--restart`, `--idle-timeout`, `--rm` | At once. |

While a sandbox runs, `sandpit inspect NAME` shows the settings that wait for
the next start in the row `After a restart`.

The agent, the workspace, the mode, the template and the backend are fixed
when Sandpit makes the sandbox. `sandpit create` with the options of another
sandbox stops, and tells which options are not the same.

### Restart policy

`--restart unless-stopped` starts a sandbox when the daemon starts, for
example after a restart of the computer. The daemon starts only a sandbox
that ran before and that nobody stopped. After `sandpit stop`, and after the
idle timeout, the sandbox stays stopped. The default is `--restart no`.

The daemon must start with the computer or with your login. See
[Start the daemon](install.md#start-the-daemon). The daemon does not start a
sandbox again when the sandbox stops while the daemon runs, for example at its
memory limit.

### Idle timeout

`--idle-timeout 2h` stops a sandbox when nobody uses it for 2 hours. The
disk stays. The idle timeout is off by default. The shortest time is 1
minute.

These uses keep a sandbox running:

- A connected client: `sandpit run`, `sandpit attach`, `sandpit exec`,
  `sandpit cp`, an SSH connection of an editor, a viewer of the display, or
  an open connection to a published port.
- Work in the sandbox. Each 30 seconds, the daemon measures the sandbox. The
  sandbox works when it uses more than 10 percent of one CPU, or sends and
  receives more than 512 bytes each second, or when the agent writes more
  than 64 bytes each second to its terminal. When the daemon cannot measure
  the CPU time, it does not stop the sandbox. Restart the sandbox after an
  update of Sandpit to get a guest that tells its CPU time.

An agent that waits for your answer is not work, and a server that waits for
connections is not work. A long task that only waits, for example `sleep
3600`, is also not work: detach from the sandbox only when its idle timeout is
longer than the task.

`sandpit ls` shows the last use of each sandbox. `sandpit ls --all` shows the
state `stopped (idle timeout)` for a sandbox that the daemon stopped.

### Automatic removal

`--rm` removes a sandbox and its disk when the sandbox stops. It is for short
tasks:

```console
$ sandpit run claude --rm --mode mountless
```

The daemon removes the sandbox after `sandpit stop`, after the idle timeout,
and when the agent ends and nobody uses the sandbox. A connected client and
work in the sandbox are uses, as for the [idle timeout](#idle-timeout). So a
build that you started with `sandpit exec -d` can end first. The daemon keeps
the sandbox in these cases:

- It is in review mode and has changes that you did not apply. The daemon
  tells how many. Apply them with `sandpit apply NAME`.
- It is in clone mode and has work that is not on the host: files that are not
  committed, Git stash entries, or commits that Sandpit could not get into your
  repository. Sandpit usually gets the commits at the stop. See
  [Get the commits of the agent](workspaces.md#get-the-commits-of-the-agent).
- It stopped because of an error or a limit, or because the computer stopped.
  Its files can be useful to you. `sandpit stop` does not remove a sandbox
  that stopped before.

To remove a sandbox that the daemon kept, run `sandpit rm NAME`.

`--rm` does not work with `--restart unless-stopped`.

### Default limits

| Limit | Default |
| --- | --- |
| CPUs | Half of the host CPUs, at least 1. |
| Memory | Half of the host memory, at least 512 MiB and at most 32 GiB. On macOS, a quarter of it, but at least 4 GiB. |
| Disk | 64 GiB. |

On the gVisor backend, the daemon checks the disk use of each running
sandbox every 30 seconds, and more often when the disk grows near its
limit. It sends a `disk-usage` alert when the disk uses 80 percent and 90
percent of the limit. When the disk uses more than its limit, the daemon
sends a `disk-limit` alert and stops the sandbox. A sandbox can go above
its limit by what it writes between two checks, before the daemon stops
it. The workspace is a host folder, so its files do not count.

The disk limits together can be larger than the free space of the host. While
a sandbox runs, the daemon checks the free space each minute. It also checks
before a create and a start. When less than 10 GiB is free, it sends one
`host-disk` alert. The alert names the largest sandboxes and the commands
that free space. See
[The disk of the host is full](troubleshooting.md#the-disk-of-the-host-is-full).

You can start a sandbox above its disk limit again, to delete files or to
copy your work out. It can then write a small margin: 5 percent of the
limit, at least 64 MiB and at most 1 GiB. When the disk use is not above
the limit any more, the limit applies again. See
[A sandbox stops at its disk limit](troubleshooting.md#a-sandbox-stops-at-its-disk-limit).

On the microVM backends, the disk of the sandbox has the size of the disk
limit. When the disk is full, programs in the sandbox get the error "No
space left on device", and the sandbox continues to run. Remove files in
the sandbox to make space. The virtual machine applies the CPU and memory
limits.

When you delete files in a sandbox, the host gets the disk space back:

- On the gVisor backend, the host gets it at once.
- On the microVM backends, the host gets it in about 10 minutes, or when the
  sandbox stops. This needs a virtual machine monitor that supports the
  discard of disk blocks. libkrun supports it.

On the gVisor backend, the memory limit applies to the whole sandbox. The
daemon sends a `memory-usage` alert when the sandbox uses 90 percent of the
limit. The file cache that the kernel can free does not count. When
the sandbox needs more memory than its limit, the kernel of the host stops a
process of the sandbox:

- Most often, it stops one program. The program ends with the exit code 137,
  and the sandbox continues to run. `sandpit exec` and `sandpit inspect` tell
  the reason.
- It can also stop the sandbox with all its processes. `sandpit ls --all`
  then shows the state `stopped (memory limit)`, and `sandpit inspect` shows
  the limit and the next step.

In both cases, the daemon sends a `memory-limit` alert. For a stopped
program, the alert can come 30 seconds later, and the daemon sends at most
one alert in 10 minutes. In a microVM, the kernel of the guest stops one
process, and the sandbox continues to run. The daemon does not know about it,
so there is no alert. See
[A sandbox stops at its memory limit](troubleshooting.md#a-sandbox-stops-at-its-memory-limit).

On the gVisor backend with no root, runsc cannot use cgroups, so it does
not apply the limits.
The daemon then puts each sandbox in a systemd user scope with the CPU,
memory and process limits. This needs cgroup v2 and the systemd user
manager: run the daemon as the systemd user service `sandpitd`. If the host
does not have these, the sandbox has no CPU, memory or process limits, and
`sandpit inspect` and `sandpit doctor` show `resource-limits` as a limited
feature. See
[A rootless sandbox has no resource limits](troubleshooting.md#a-rootless-sandbox-has-no-resource-limits).

To change the limits of a sandbox that exists, see
[Change a sandbox](#change-a-sandbox).

### Resource use

`sandpit stats` shows the CPU, memory, disk and network use of the sandboxes
that run, and measures them again each 2 seconds:

```console
$ sandpit stats --no-stream
NAME            STATE     CPU              MEMORY             DISK                NET IN     NET OUT
claude-my-app   running   12.4% of 4 CPUs  1.2 GiB / 8.0 GiB  3.1 GiB / 64.0 GiB  48.0 MiB   2.1 MiB
```

- 100% in `CPU` means that the sandbox uses all its CPUs.
- `NET IN` and `NET OUT` count the data that goes through the gateway: the
  requests to the internet, DNS and the published ports. They start at 0 when
  the sandbox starts and when the daemon starts.
- A `-` is a value that the daemon cannot measure.
- `--no-stream` shows one table and ends. `--json` gives the numbers for a
  script.

`sandpit df` shows the disk use of all sandboxes and templates. With
`--verbose`, it also shows each template, the volumes of kits, and the last use
of each sandbox.

### Remove what you do not use

| Command | What it removes |
| --- | --- |
| `sandpit prune` | All stopped sandboxes, with their disks. |
| `sandpit prune --filter until=7d` | The stopped sandboxes that nobody used for 7 days. |
| `sandpit prune --filter label=KEY=VALUE` | The stopped sandboxes with a label. |
| `sandpit template prune` | The files of pulls that stopped, and the old templates that have no reference. |
| `sandpit template prune --all` | Also each template that no sandbox uses. |
| `sandpit template cache prune` | The build cache of `template build` and `kit build`. |
| `sandpit reset` | All sandboxes, the build cache, the rules of the network policy and the cache of the registry mirror. |
| `sandpit uninstall` | All data of Sandpit: also the templates, the secrets and the settings. See [Remove Sandpit](install.md#remove-sandpit). |

With `prune`, `template prune` and `uninstall`, `--dry-run` shows what goes,
and removes nothing. Each command asks before it removes a sandbox or a
template. `-f` does not ask.

## Backend

The backend gives the isolation boundary.

| Backend | Hosts | Releases |
| --- | --- | --- |
| gVisor (`gvisor`) | Linux with or without KVM | In the Linux packages. |
| MicroVM with libkrun (`libkrun`) | Linux with KVM | In the Linux packages. |
| MicroVM with Virtualization.framework (`vz`) | macOS 13 or later on an Intel Mac, or on Apple silicon as a preview | Not yet. See [macOS](install.md#macos). |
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
- The name of a [driver plug-in](#driver-plug-ins) selects the backend of
  that plug-in. `auto` never selects a plug-in.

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
- the commands that give the agent one task and that continue its last
  conversation,
- the list of your own files that you can share with the agent,
- the guest paths of the agent state, which a template save leaves out,
- for an agent with an OAuth login, the agent files that get the
  placeholder tokens of the login.

| Agent | Program | Default template |
| --- | --- | --- |
| `claude` | Claude Code | The official template `claude-code` |
| `codex` | OpenAI Codex CLI | The official template `codex` |
| `gemini` | Gemini CLI | The official template `gemini` |
| `shell` | A login shell with no agent: Bash, or `sh` when the template has no Bash | The base template `docker` |
| `copilot`, `opencode`, `kiro` | Copilot CLI, OpenCode, Kiro | The official templates `copilot`, `opencode` and `kiro` |
| `docker-agent` | Docker Agent | The official template `docker-agent` |
| `antigravity`, `cursor`, `droid`, `goose`, `grok`, `pi` | Antigravity CLI, Cursor CLI, Factory Droid, Goose, Grok Build, Pi | The official template with the name of the agent |

[Agents](agents.md) tells how to log in to each agent, and what is special
for it.

An **agent file** adds an agent of your own, or changes a built-in agent. It
is one YAML file with the values of the adapter, and the install lines that
make the template. See [Your own agents](agents.md#your-own-agents).

Claude Code, Codex and Gemini CLI can use an account in place of an API
key. With an OAuth login, the real tokens stay on the host, and the
sandbox gets only placeholder tokens. Gemini CLI needs an account with a
Gemini Code Assist Standard or Enterprise licence. See
[OAuth logins](credentials.md#oauth-logins).

The official agent templates are not published. The daemon makes the
template of an agent on your computer the first time that you use the
agent, from a published base template. See
[Agent templates on first use](templates.md#agent-templates-on-first-use).
The labels of a template can change the values of the adapter. See
[Templates](templates.md#labels).

[Agents](agents.md) shows how to start an agent, how to give it a task and
how a sandbox gets your own instructions and skills.

### The text for the agent

An agent that does not know its sandbox wastes time: it repeats a request
that the policy blocks, or it asks you for a key that the gateway already
has. At each start, Sandpit puts a short text in the instruction file of
the agent:

| Agent | File in the sandbox |
| --- | --- |
| `claude` | `~/.claude/CLAUDE.md` |
| `codex` | `~/.codex/AGENTS.md` |
| `gemini` | `~/.gemini/GEMINI.md` |
| `copilot` | `~/.copilot/copilot-instructions.md` |
| `opencode` | `~/.config/opencode/AGENTS.md` |
| `kiro` | `~/.kiro/steering/sandpit.md` |
| `antigravity` | `~/.gemini/GEMINI.md` |
| `pi` | `~/.pi/agent/AGENTS.md` |
| `goose` | `~/.config/goose/.goosehints` |
| `grok` | `~/.grok/AGENTS.md` |
| `droid` | `~/.factory/AGENTS.md` |
| `docker-agent` | `~/AGENTS.md` |

Cursor CLI reads no instruction file in the home folder, so the `cursor`
agent does not get the text. An [agent file](agents.md) with `extends` uses
the file of its built-in agent.

The text tells the agent:

- that it runs in a sandbox, and the name of the sandbox,
- how a policy block looks, and the command that you run to allow a host,
- that `ping`, UDP and HTTP/3 do not work,
- how to connect to a service on the host,
- that its keys are placeholders,
- what the [workspace mode](#workspace) means for its files and its
  commits.

The text is between two comment lines with `sandpit:kit-context`. Sandpit
replaces it at each start and keeps the other text of the file. Put your
own instructions outside the two lines. Sandpit never writes the text in
the workspace or in a folder that you mount from the host.

The text has approximately 250 tokens, and the agent sends it to its model
with each request. To turn it off, run:

```console
$ sandpit settings set agent_context false
```

The next start of each sandbox then removes the text. A sandbox with
[kits](kits.md) gets the same text in the profile files of its kits.

OpenCode reads `~/.claude/CLAUDE.md` only when
`~/.config/opencode/AGENTS.md` does not exist. If you use a custom template
with instructions for OpenCode, put them in `~/.config/opencode/AGENTS.md`.

### Agent session

The agent runs in a terminal session in the sandbox, as the user `agent`,
in the workspace folder.

- The agent keeps running when no terminal is attached, and when your
  terminal or SSH connection closes. The CLI sends no signals to a terminal
  session.
- The session keeps the last 256 KiB of output. When you attach again, you
  see this output first. Then a full-screen program draws its screen again.
- At the end of an attach, the CLI sets back the modes that the session set
  on your terminal, for example the alternate screen, the mouse and a hidden
  cursor.
- `sandpit attach NAME` attaches your terminal to the agent session. To
  detach, press Ctrl-P, then Ctrl-Q. To use other keys, change the setting
  `detach_keys` or use `--detach-keys`.
- `sandpit run AGENT` also starts the agent again when it has ended. The
  arguments after `--` belong to that run only. With `--continue`, the agent
  goes on with its last conversation. See
  [Continue the last conversation](agents.md#continue-the-last-conversation).
- `sandpit run AGENT --prompt TEXT` runs one task beside the agent session,
  with no terminal. See
  [Give an agent one task](agents.md#give-an-agent-one-task).
- When the connection to the daemon closes, for example because the daemon
  restarts, `sandpit run`, `sandpit attach` and `sandpit exec -t` connect to
  the session again. They try for up to 30 seconds. To stop, press Ctrl-C.
  What you type in this time goes to the session.
- `sandpit exec -it NAME -- bash` opens another session in the same
  sandbox.
- `sandpit run`, `sandpit attach` and `sandpit exec` start a sandbox that
  does not run. With `sandpit exec --no-start`, the command fails instead.

### Logs

`sandpit logs NAME` shows the logs of a sandbox without a connection to its
terminal:

```console
$ sandpit logs claude-my-app --tail 50
$ sandpit logs claude-my-app --follow
```

The logs have two sources:

- `agent` is the output of the agent session. The daemon makes lines of text
  from the terminal of the session. It removes the colours and the control
  characters. For a full-screen agent, the logs have the lines that stay on
  the terminal, and not each picture.
- `helper` is the log of the helper process of the sandbox. Its lines start
  with `[helper]`. It helps when a sandbox does not start.

`--source agent` and `--source helper` show only one source. `--follow` waits
for new lines until the sandbox stops.

The daemon records the logs while the sandbox runs. The logs stay after a stop,
and `sandpit rm` removes them. For each sandbox, the daemon keeps at most
12 MiB of the agent and 3 MiB of the helper. It removes the oldest lines first.
The output of `sandpit exec` and of other sessions is not in the logs.

The logs can hold private data: all that the agent shows, and what you type in
the session. The files have mode 0600. The output is untrusted data of the
sandbox. A program in the sandbox can write a line that looks like a line of
the helper. To be sure, use `--source` or `--format json`.
- Sandpit follows what the agent does in this session: it works, it waits
  for you, or it finished. `sandpit ls` shows it, and you get a
  notification when the agent needs you. See
  [Agent status and notifications](agent-status.md).
- When the sandbox stops, Sandpit copies the conversations of the agent to
  a history on the host. You can read them and continue them after you
  remove the sandbox. See [Conversation history](history.md).
- The gateway counts the tokens of the agent. `sandpit usage` shows them and
  an estimate of the cost, and you can give a sandbox a budget. See
  [Tokens, cost and budgets](usage.md).

## Template

A template is a normal OCI image with the agent and its tools. You can
build it with any OCI tool, for example Docker Buildx, Podman or Buildah.

1. The daemon pulls the template on the host. It uses the Docker credential
   helpers of the host for private registries.
2. The daemon prepares the image one time. For the gVisor backend, it
   unpacks the files. For the microVM backends, a builder VM makes a base
   disk. All sandboxes of the template share the result, read-only.
3. Each sandbox writes its changes to its own disk, over the template files.

The project publishes and signs three base templates. Each one has all that
the ones before it have:

| Name | Contents | Download |
| --- | --- | --- |
| `slim` | Git, GitHub CLI, Node.js, Python with uv | 152 MB |
| `docker` (the default) | `slim`, and Docker Engine with Buildx and Compose | 256 MB |
| `full` | `docker`, and Go, PHP, Ruby, Java, Rust, PostgreSQL, MariaDB, Valkey, SQLite, Playwright with Chromium, and a display | Less than 1.5 GB |

To select one, use `--template`, for example
`sandpit run claude --template full`. See
[Base templates](templates.md#base-templates).

The official agent templates, for example `claude-code`, are Dockerfiles in
the Sandpit binaries. Each one starts from a base template. The daemon
makes an agent template on your computer the first time that you use the
agent, once for each Sandpit version. It downloads the pinned packages of
the agent from the vendor, checks their checksums, and adds them to the base
template as one layer. It never pulls an official agent template.

`sandpit template ls`, `pull`, `build`, `save`, `rm` and `prune` manage the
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
- `sandpit.local.yaml` in the same folder has your own values. Do not add
  it to version control.
- `env up` shows a plan and asks before it applies a file that is new or
  that changed. An agent in direct mode can change the file, so examine
  the plan.
- The network rules of the file get the rule source `env`, and apply only
  to the sandbox of the entry.
- `env up` gives each sandbox the labels `io.sandpit.env.file` and
  `io.sandpit.env.key`, and finds the sandbox again by these labels.

See [Environment files](environment-files.md).

## Kit

A kit is an OCI image that describes a sandbox, or a part of a sandbox.
The descriptor of a kit follows the Docker Sandbox Kit Specification.

- A **workload kit** gives the image of the sandbox: its files, its
  environment and its command.
- A **mixin kit** adds files and capability requests to the workload kit,
  or to a built-in agent such as `claude`.
- A kit asks for **capabilities**, for example network rules, credentials,
  ports, volumes or host folders. The daemon applies only the capability
  types that it supports.
- The daemon compares the permissions of the kits with your **grant**. You
  approve each permission that the grant does not cover. With approvals
  off, the create fails.
- The hooks and the workloads of the kits run in the sandbox, never on the
  host.
- A kit can declare agent sessions. The command
  `sandpit exec NAME -- sandpit-session VERB` runs a session verb, for
  example `prompt`. The MCP tool `agent_run` of `sandpit mcp serve` uses
  the `prompt` verb in a kit sandbox.

`sandpit run --kit REF` and `sandpit create --kit REF` make a sandbox from
kits. The image comes from the workload kit. With no workload kit, it comes
from the template of the agent. The kits are fixed when you make the sandbox.
`sandpit recreate NAME` makes the sandbox again with other kits or with
new versions of the kits. See [Kits](kits.md).

## Daemon

`sandpitd` is the daemon. Each user runs one daemon, as that user, not as
root.

- On Linux and macOS, it serves the REST API on the Unix socket
  `<runtime>/sandpitd.sock`, for example
  `$XDG_RUNTIME_DIR/sandpit/sandpitd.sock`. On Windows, it serves the API
  on the named pipe `\\.\pipe\sandpitd-<SID>-<hash>` of your user. The
  CLI, the terminal dashboard, the desktop app and the SDKs use only this
  API. See [Local API](api.md).
- It serves the same API to other computers, over SSH, over TLS, and over
  HTTP through a tunnel or a reverse proxy. Each of these requests needs an
  API token. See
  [Remote daemons and tokens](#remote-daemons-and-tokens).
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
- It runs the [MCP gateway](#mcp-gateway), and it keeps the kits in its
  kit store.
- It writes the audit log of network decisions, and sends the events to
  the [event sinks](#event-sinks).
- It applies the [organisation policy](#organisation-policy), runs the
  [credential helpers](#credential-helpers) and starts the
  [driver plug-ins](#driver-plug-ins).
- It reads `policy.yaml` and `settings.yaml` again when you run
  `sandpit daemon reload`, or on the signal `SIGHUP`.
- It sends no telemetry.

The sandboxes keep running when the daemon stops or restarts. A new daemon
finds the running sandboxes again and connects to them.

A CLI command that needs the local daemon starts it when it does not run,
and shows the line `Starting the Sandpit daemon...`. It uses the installed
service, or else it runs `sandpitd` in the background.

- To turn this off, set the variable `SANDPIT_AUTOSTART=0`.
- The CLI never starts the daemon of a remote host.
- With `sudo`, the CLI does not start a daemon, because the new daemon would
  belong to `root` and would not have your sandboxes.
- `sandpit daemon`, `sandpit settings`, `sandpit doctor` and
  `sandpit version` do not start the daemon.

After an update, the old daemon runs until you restart it. When the CLI and
the local daemon have different versions, the CLI shows a warning at most
one time each day. To restart the daemon, use `sandpit daemon restart`.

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
- writes the agent files: the placeholder tokens of an OAuth login, the entry
  of the [MCP gateway](mcp.md) and the answers to the
  [first questions of the agent](configuration.md#first-start-of-an-agent),
- starts the agent in a terminal session,
- starts `dockerd` on the first use of the Docker socket.

It also runs the commands of `sandpit exec`, copies files for
`sandpit cp`, forwards the connections of published ports to the guest
ports, serves the SSH agent socket of the guest and replays host file
events. It is the SSH server for [editors](#editors), and it runs the
hooks and the workloads of [kits](#kit).

The guest gets these environment variables:

| Variable | Value |
| --- | --- |
| `HTTP_PROXY`, `HTTPS_PROXY`, `http_proxy`, `https_proxy` | `http://gateway.sandpit.internal:3128` |
| `NO_PROXY`, `no_proxy` | `localhost,127.0.0.1,::1,registry.sandpit.internal,mcp.sandpit.internal` |
| `SANDPIT` | `1` |
| `SANDPIT_SANDBOX` | The sandbox name. |
| `IS_SANDBOX` | `1` |
| `SANDBOX_NAME`, `SANDBOX_ID` | The name and the ID of the sandbox. |
| `WORKSPACE_DIR` | The folder in which the agent starts: the workspace, or the working folder of the template for a sandbox with no workspace. |
| `NODE_EXTRA_CA_CERTS` | `/.sandpit/ca.pem` |
| `SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE`, `CURL_CA_BUNDLE`, `GIT_SSL_CAINFO` | The system CA bundle, with the Sandpit CA added. |
| Credential variables, for example `ANTHROPIC_API_KEY` | A placeholder. See [Credentials](credentials.md). |
| The variables of your custom secrets | A placeholder, when the secret has a value. See [Custom secrets](credentials.md#custom-secrets). |
| `SSH_AUTH_SOCK` | `/run/sandpit-ssh/agent.sock`. Only a sandbox with SSH agent forwarding gets it. |
| `TZ` | The name of the time zone of the host, for example `Europe/London`, when the setting `host_time_zone` is on. It is on by default. A `TZ` value of `sandpit run --env` or of the template has priority. See [Time zone](configuration.md#time-zone). |
| `COLORTERM`, `TERM_PROGRAM`, `TERM_PROGRAM_VERSION` | The values of your terminal, so that a program finds its colours and features. Only a session with a terminal gets them. See below. |
| `BROWSER` | `/run/sandpit-browser/sandpit-browser`, the browser shim, when the setting `oauth.browser_shim` is on. It is on by default. A `BROWSER` value of the agent adapter, or of the `env` of the sandbox (`sandpit run --env`), has priority. See [Log in in the sandbox](credentials.md#log-in-in-the-sandbox). |

The terminal variables come from the client:

- The agent session gets the values of the client that starts the agent. The
  agent keeps them when you attach from another terminal. When a script with
  no terminal starts the agent, the agent gets the values of the last
  terminal.
- `sandpit exec --tty` and the shell of the dashboard get the values of
  their own terminal.
- A value of `sandpit run --env` or `sandpit exec --env` has priority.
- `TERM` is always `xterm-256color`, unless you give another value. The
  template can be without the data of a special terminal, for example
  `xterm-kitty`, and programs such as `vim` then fail.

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
- The gateway serves the MCP gateway of the daemon at
  `http://mcp.sandpit.internal:8811/mcp`. See [MCP gateway](#mcp-gateway).

See [Network policy](network-policy.md).

## MCP gateway

The Model Context Protocol (MCP) lets an agent call the tools of a server.
The agent of each sandbox gets one MCP server: the MCP gateway of the
daemon. The gateway sends each call to the server of the tool.

- `sandpit mcp add` adds a server. A remote server is a URL. A local
  server is a command, which runs in a helper sandbox, never on the host.
- The credential of a remote server stays on the host. The gateway adds it
  to each request. The sandbox never gets it.
- The network policy of the sandbox applies to each connection to a
  remote server. The policy log shows each call.
- The gateway uses only approved definitions. A definition that you add
  with `sandpit mcp add` is approved at once. A definition from an
  environment file waits for your approval when it is new or changed.

`sandpit mcp serve` is different. It is an MCP server on the host. An MCP
client on the host, for example an orchestrator agent, can use its tools.
With them, the client makes sandboxes and gives work to their agents. See
[MCP servers](mcp.md).

## Published ports

A published port makes a TCP server in a sandbox available on the host:

```console
$ sandpit port publish claude-my-app 8080:3000
127.0.0.1:8080 -> 3000/tcp
```

- The daemon listens on the host port, by default on `127.0.0.1`. With a
  guest port alone (`3000`), the daemon selects a free host port.
- `sandpit port ls` also shows the ports that programs in the sandbox listen
  on and that are not published.
- For each connection, the daemon opens a stream to the guest agent. The
  guest agent connects to the guest port on `127.0.0.1`, or on `::1`.
- The connections do not go through the gateway, so they need no network
  rule.
- The daemon keeps the published ports with the sandbox. It closes the host
  ports when the sandbox stops, and opens them again when it starts.

See [Published ports](ports.md).

## Docker in the sandbox

Each sandbox can run its own private Docker Engine. The template must have
it, as the default base template `docker` and the base template `full` do.
The base template `slim` does not have Docker Engine. To add it to a sandbox
of that template, see
[Docker in a sandbox of the slim template](templates.md#docker-in-a-sandbox-of-the-slim-template).

`sandpit-init` starts `dockerd` on the first use of `/var/run/docker.sock`.
Docker data stays on the sandbox disk, and sandboxes do not share images.

A container with a restart policy (`always`, `unless-stopped` or
`on-failure`) comes back after `sandpit start`, by the rules of Docker
Engine. `sandpit-init` then starts `dockerd` in the background when the
sandbox starts. A connection to a [published port](ports.md) of such a
container waits for the container for up to 25 seconds. Other containers do
not start again.

You can also install Docker Engine in a sandbox that runs, for example with
the package manager of the template. You do not have to restart the sandbox.
See [Install Docker in a sandbox](troubleshooting.md#install-docker-in-a-sandbox).

In a microVM, the guest runs the full Docker Engine with its own network
rules.

On the gVisor backend, Docker works with extra `runsc` settings, and some
builds fail. Sandpit marks this feature as limited: `sandpit inspect` shows
`docker` in the list of limited features. The `docker` setting turns Docker
off for new sandboxes. A sandbox keeps the value of the setting at its
create.

On gVisor, containers on a Docker bridge network can connect out of the
sandbox, and Compose service names resolve. `sandpit-init` uses the
`iptables-legacy` programs of the template for this. The base templates
`docker` and `full` have them. With a template that does not have them, the sandbox gets the limited
feature `docker-network`: containers on a bridge network cannot connect
out, and containers with `--network=host` still work. See
[Containers on a bridge network cannot connect out](troubleshooting.md#containers-on-a-bridge-network-cannot-connect-out).

A program in the sandbox reaches a container at a published port on
`localhost`, or directly at the address of the container. For this, the
variable `NO_PROXY` of the sandbox has the range `172.16.0.0/12` of the
Docker networks. The other connections of the sandbox to this range still
go through the policy.

The containers use the same network path as the sandbox. The policy log
shows their connections as connections of the sandbox.

The gateway decrypts HTTPS to some hosts, for example to a host with a
credential. Thus each container needs the Sandpit CA. When a container or a
`RUN` step of an image build starts, Sandpit adds these items to it:

- the read-only folder `/dev/.sandpit`, with a CA bundle
  (`ca-certificates.crt`) and the Sandpit CA (`sandpit-ca.crt`). The bundle
  has the CA certificates of the image and the Sandpit CA. For an image
  with no CA certificates, the bundle has the ones of the sandbox.
- the variables `SSL_CERT_FILE`, `CURL_CA_BUNDLE`, `GIT_SSL_CAINFO` and
  `REQUESTS_CA_BUNDLE` with the path of the bundle, and
  `NODE_EXTRA_CA_CERTS` with the path of the Sandpit CA. A variable that
  the container sets itself keeps its value. The only exception is the path
  of a system CA bundle, which some images set.

Sandpit does not change the images: an image that you build in the sandbox
has none of these items. `docker inspect` does not show them. To turn this
function off, set `docker_container_ca: false`. When a container still
gives a certificate error, see
[HTTPS fails in a container](troubleshooting.md#https-fails-in-a-container).

## Desktop app

The desktop app is a client of the daemon, as the CLI is. It uses only the
API of the daemon. It shows the sandboxes, a terminal in a sandbox, the
changes of a review sandbox, the conversation history, the usage, the
network policy, the secrets, the templates and the settings. Its tray icon shows the approvals and the
agents that wait for you.
The sandboxes keep running when you close the app.

The app opens no network port. It can start the daemon, and it can install
a per-user service that starts the daemon at login. There is no package of
the app yet: build it from source. See [The desktop app](desktop.md).

The program of the app is `sandpit-desktop`. It has these options:

| Option | What it does |
| --- | --- |
| `--host HOST` | Connects to another socket or named pipe on this computer. The default is the daemon of your user, or the value of `SANDPIT_HOST`. The app refuses a remote daemon: an `ssh://`, `tcp://`, `https://` or `http://` host, or the name of a saved host. |
| `--hidden` | Starts the app with no visible window. |
| `--version` | Shows the version, and stops. |

## Terminal dashboard

`sandpit tui` shows the daemon in the terminal. It has the tabs
Sandboxes, Approvals, Network, Secrets, Templates and System. You can
start, stop and attach to sandboxes, answer approvals, set secrets and
pull templates. In the Sandboxes tab, press `e` to open the selected
sandbox in your editor. See [The terminal dashboard](tui.md).

## Editors

VS Code and Cursor can open a sandbox over SSH. The guest agent is the SSH
server. The SSH connection goes through the daemon API, so no network port
opens on the host or in the sandbox.

- `sandpit editor open NAME` opens the sandbox in the editor. Each sandbox
  gets the host alias `NAME.sandpit` in the SSH configuration of Sandpit.
- `ssh`, `sftp` and port forwards also work with the host alias.
- The editor server and its extensions run in the sandbox. The network
  policy of the sandbox applies to them, also to the download of the
  editor server.

See [Open sandboxes in an editor](editors.md).

## SDKs

The SDKs are libraries for the daemon API:

- The Go SDK is the package `github.com/itbm-labs/sandpit/pkg/client`. See
  [Go SDK](api.md#go-sdk).
- The TypeScript SDK and the Python SDK have the name `sandpit-sdk`. The
  packages are not on npm or PyPI yet. See
  [SDKs for TypeScript and Python](sdks.md).

Each SDK can use the local socket, SSH or TLS, with a token.

## Remote daemons and tokens

The daemon can run on another computer, for example a build server. The
CLI, the terminal dashboard and the SDKs connect to it in these ways:

- **SSH.** The client runs `ssh` to the server, with the command
  `sandpit system dial-stdio`. That command connects to the remote socket
  of the daemon. The server needs no open port other than SSH.
- **TLS.** The daemon listens on a TCP port with mutual TLS 1.3. Each
  client needs a client certificate of the daemon CA. The listener is off
  until you set `remote.tls.listen`.
- **HTTP.** The daemon listens on a loopback address, and a tunnel or a
  reverse proxy on the same computer brings the requests to it. The client
  connects to an `https://` address, with extra headers when that server
  needs them. The listener is off until you set `remote.http.listen`. The
  CLI, the terminal dashboard and the Go SDK support it.

Each remote request needs an API token. A token has one of three scopes:

| Scope | What a client can do |
| --- | --- |
| `read` | List and inspect the sandboxes, the templates, the policy and the logs. |
| `run` | Also make, start, stop and remove sandboxes, run commands and copy files. |
| `admin` | Also change the policy, the secrets, the tokens and the settings, and answer approvals. |

A `run` token can use only the host folders in its roots. A request on the
local socket with no token has the `admin` scope.

- `sandpit host add NAME URL` saves a host, and `--host NAME` or
  `sandpit host use NAME` selects it.
- `sandpit token create`, `ls` and `rm` manage the tokens on the server.
- `sandpit move NAME HOST` moves a sandbox to another daemon.

The paths, the published ports and the secrets of a remote sandbox are on
the server. See [Remote daemons](remote.md) and
[API token scopes](api-scopes.md).

## Organisation policy

An administrator can put a signed organisation policy on each computer.
The daemon reads it from a fixed folder:

| System | Folder |
| --- | --- |
| Linux and other Unix systems | `/etc/sandpit/org-policy` |
| macOS | `/Library/Application Support/Sandpit/org-policy` |
| Windows | `%ProgramData%\Sandpit\org-policy` |

- The policy adds locked network rules. A user cannot change or remove
  them.
- It can limit the presets, the backends, the workspace modes, the kits,
  the credential helpers, the driver plug-ins and other features.
- It can add event sinks.
- The daemon checks the minisign signature of the policy. It reads the
  folder again when a file changes, every 30 seconds and at a reload.
- When the policy is not valid or has expired, Sandpit fails closed. It
  refuses new sandboxes and denies all network traffic.

With no policy, Sandpit works as usual. See
[Organisation policy](org-policy.md).

## Event sinks

An event sink sends a copy of the events of the daemon to another place,
also when no client is connected. The setting `event_sinks` lists the
sinks. The types are `jsonl` (a file), `syslog`, `otlp` (OpenTelemetry
logs) and `http`. A sink can send the Sandpit format or OCSF records. A
slow or failing sink does not stop the daemon or the other sinks. See
[Event sinks](event-sinks.md).

## Credential helpers

A credential helper is a program on the host that gives the value of a
secret, for example from a password manager. The secret store keeps only
the name of the helper and the key of the value. The daemon runs the
helper when it needs the value. The sandbox never runs the helper.

```console
$ sandpit secret set openai --helper 1password --key op://Work/OpenAI/credential
```

Sandpit has the helpers `1password`, `vault`, `aws`, `gcp` and `azure`.
A helper of your own is a program with the name
`sandpit-credential-NAME`. See
[Credential helpers](credentials.md#credential-helpers).

## Rate limits of credentials

A rate limit stops a sandbox from using a credential too often. Set the
limits with the setting `credentials.rate_limits`. The key is a built-in
service, a custom secret, `kit:<name>` for a kit credential,
`mcp:<server>` for an MCP server, or `"*"` for all other bindings. A limit
is `N/s`, `N/m` or `N/h`.

- Each sandbox has its own limits, in the memory of the daemon.
- A request over the limit gets HTTP 429. The policy log shows the rule
  `builtin:credential-rate-limit`. An MCP call gets the MCP error
  `-32003`.
- The event stream gets an `alert` with the kind `credential-rate`.

See [Rate limits](credentials.md#rate-limits).

## Driver plug-ins

A driver plug-in adds a backend with its own name. The setting
`drivers.plugins` gives the name, the path, the SHA-256 digest and the
arguments of each plug-in. When the daemon starts, it starts each
plug-in. It refuses a program with another digest. The daemon itself
connects to the helper and the guest of a plug-in sandbox. Thus the
network policy and the credentials apply as for a built-in backend.

A plug-in is trusted code. It runs as the daemon user. Install only
plug-ins that you trust. See [Driver plug-ins](plugins.md).

## Long operations

Create, start, stop, remove, recreate, template pull, template save,
template import, kit pull, sandbox import and an OAuth login on the host
are long operations. The OAuth login of an MCP server, a create or a restore
of a checkpoint and a fork are long operations too. The API returns an operation object at once, and the work runs in the
background. The CLI waits for the operation and shows its progress. You
can cancel a template save, a template import, a kit pull, a sandbox
import, a checkpoint, a restore, a fork or a login that has not ended. See
[Long operations](api.md#long-operations).
