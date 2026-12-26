# Sandpit internals

This document is for contributors. It records the decisions that connect the
packages. The package documentation in each `doc` comment is the contract of
that package. The user documentation is in the other files of `docs/`.

## The parts and their sections

This page is long. Search in it, or start with the section of the part
that you change:

| Part | Sections |
| --- | --- |
| Backends | [gVisor](#oci-spec), [microVMs](#microvm-backend), [Windows](#windows), [driver plug-ins](#driver-plug-ins) |
| Docker Engine in a sandbox | [Docker Engine on gVisor](#docker-engine-on-gvisor), [registry mirror](#registry-mirror) |
| Workspaces | [File event replay](#file-event-replay), [clone mode](#clone-mode), [review mode](#review-mode) |
| Agents, templates and kits | [Agent files](#agent-files), [official agent templates](#official-agent-templates), [template save](#template-save), [kits](#kits) |
| Network | [Published ports](#published-ports), [organisation policy and hooks](#organisation-policy-and-hooks) |
| Credentials | [Credential services](#credential-services), [session tokens](#session-tokens), [rate limits](#rate-limits-of-bindings), [OAuth logins](#oauth-logins), [credential helpers](#credential-helpers), [SSH agent forwarding](#ssh-agent-forwarding) |
| MCP | [MCP gateway](#mcp-gateway), [MCP server](#mcp-server) |
| Other computers | [API tokens and scopes](#api-tokens-and-scopes), [remote daemons](#remote-daemons), [move](#move) |
| Clients | [Desktop app](#desktop-app), [terminal dashboard and SDKs](#terminal-dashboard-and-sdks), [SSH endpoint and editors](#ssh-endpoint-and-editors), [display](#display) |
| Administration | [Environment files and labels](#environment-files-and-labels), [daemon settings](#daemon-settings-cpu-use-and-stop), [event sinks and OCSF](#event-sinks-and-ocsf) |

The gateway enforces HTTP method and path rules, because the proxy already
decrypts TLS for the bound hosts.

The backend `auto` selects libkrun on Linux and `openvmm` on Windows when
it works on the host. On Linux, it else selects gVisor.

## Features that this version does not have

A command or an API call for a feature that this version does not have
gives a clear error: API code `not_implemented` (HTTP 501), CLI exit code
125, and the message "<feature> is not available in this version of
Sandpit." (see [Errors](#errors)).

[ROADMAP.md](../../ROADMAP.md) lists the planned work. These parts are
missing for a technical reason, so read this list before you add one:

- **The fallbacks of the Windows spike:** WSL 2 with gVisor, the Host
  Compute Service (HCS), and an OpenVMM `stream:` network endpoint. The
  [fallback rule](#the-windows-spike-and-the-fallback-rule) tells when
  they are necessary.
- **The diff and apply of a stopped microVM sandbox.** The upper layer is
  in the disk of the VM. The error tells the user to start the sandbox.
- **The copy of Git commits out of a review sandbox.** Apply never writes
  `.git`. Use clone mode for commits.
- **A Task Scheduler start-up task on Windows.** The service of the daemon
  on Windows is a value in the Run key of the user.
- **The released GTK 3 (WebKit2GTK 4.1) build** of the desktop app.
- **The kit types `usb-device@1` and `kvm@1`.** Sandpit does not claim
  them, so a required request of these types stops the create with the
  reason `kit_capability_unsupported`.
- **Kit workloads in a macOS guest.** Each guest is Linux.
- **Driver plug-ins for other microVM monitors.** The repository has the
  SDK (`pkg/driverplugin`) and a test plug-in (`gvisorplug`).
- **A desktop app for a remote daemon.** The app uses the local socket
  only. It shows the remote access state of the local daemon.
- **The move of kit volumes, kit host-mount folders, MCP definitions of
  the sandbox scope and MCP helper sandboxes.** `sandpit move` refuses a
  helper sandbox.

The release jobs for macOS, Windows, the desktop app and the SDK packages
are in `release.yml`, but they are off. See
[Release Sandpit](../dev/releasing.md).

## Tests that need a special host

A usual development container has no `/dev/kvm`. Only a CI job, a
self-hosted runner or a person on a real host tests these parts:

| Part | Test |
| --- | --- |
| The libkrun backend, which needs `/dev/kvm` | The `kvm-smoke` job of `guest.yml` boots the guest kernel with a test init. It also runs `TestKVMReviewOverlay` and `TestKVMExportVM`. The `e2e-libkrun` job of `ci.yml` runs the whole end-to-end suite. |
| The vz backend | The `macos` job of `ci.yml` builds it, signs and probes the helper, and runs the unit tests of the macOS code. `e2e-vz.yml` boots vz VMs on the Intel macOS runners of GitHub. The Apple silicon runners have no nested virtualisation, so Apple silicon needs a self-hosted Mac. |
| The openvmm backend, which needs the Windows Hypervisor Platform | The `windows` job of `ci.yml` runs the unit tests of the Windows code on GitHub runners, which have no WHP. `e2e-openvmm.yml` boots the backend on a self-hosted runner. |
| Kits, MCP helpers and the move of a disk image on a microVM backend | The end-to-end jobs above run `TestKit*`, `TestMove*` and `TestMCPGatewayStdio`. The `kit-tck-microvm` job of `kits.yml` runs the kit conformance suite on a self-hosted KVM runner. |
| The Windows parts: the remote named pipe, the owner checks of the organisation folder with access lists, the plug-in transport over TCP, and the named pipe transports of the SDKs | The `windows` job of `ci.yml`. |
| The macOS parts: the keychain, the keychain service of the host credentials, the owner checks, the launchd agent, `Sandpit.app` and the tray | The `macos` job of `ci.yml` and the `desktop-macos` job of `desktop.yml`. |
| The trays of GNOME and KDE, and the systemd user service | The jobs `desktop-linux` and `service-linux` of `desktop.yml`. |
| The real OAuth providers, and the real agents after a login and with the MCP gateway | The `TestAgentOAuth` smoke test, `agents-latest.yml` with `scripts/oauth-drift.sh`, and a check by a maintainer before a release. |
| A real OAuth MCP server, OpenTelemetry collectors, SIEM tools, password managers and cloud secret managers | `ocsf-drift.yml`, `helpers-latest.yml`, and a check by a maintainer before a release. |
| VS Code and Cursor over SSH, remote access between two hosts, and an organisation bundle from device management | A check by a maintainer before a release. |
| The install and the rollback of an update of the desktop app | A check by a maintainer on the first beta release. |
| The publish of the SDK packages | The `sdk-npm` and `sdk-pypi` jobs of `release.yml`, which are off. |

## Processes

| Process | Binary | Runs as | Job |
| --- | --- | --- | --- |
| Daemon | `sandpitd` | the user | API, policy, secrets, egress proxy, sandbox manager, port forwarder, SSH agent filter, host file watcher |
| Helper | `sandpit-vmm` | root in the user namespace of the sandbox (rootless), or root | network namespace, TAP device, overlay root file system, `runsc`, user-space network stack |
| Guest | `runsc` + `sandpit-init`, or a microVM kernel + `sandpit-init` | gVisor, or the microVM | the guest; `sandpit-init` is PID 1 |
| CLI | `sandpit` | the user | thin API client; it also runs the builds of `sandpit template build` and `sandpit kit build` |
| Git remote helper | `git-remote-sandpit` (a link to `sandpit`) | the user | `git fetch` from a sandbox in clone mode |
| MicroVM helper (Linux) | `sandpit-vmm krun` | the user (rootless) or root | libkrun with one microVM, user-space network stack |
| MicroVM helper (macOS) | `sandpit-vmm vz` | the user of the daemon | one Virtualization.framework microVM, user-space network stack; a process of Virtualization.framework runs the VM |
| MicroVM helper (Windows) | `sandpit-vmm openvmm` and its child `openvmm.exe` | the user, with a restricted token in a job object | one OpenVMM microVM on WHP, user-space network stack (see [Windows](#windows)) |
| Builder VM | `sandpit-vmm krun`, `vz` or `openvmm` | the user (rootless) or root | one VM that makes the base disk of a template; it stops with the daemon |
| Export VM | the same as a builder VM | the same as a builder VM | one VM that reads the upper layer of a stopped microVM sandbox for a template save (see [Template save](#template-save)) |
| Review and export readers (gVisor, rootless) | `sandpit-vmm review-list`, `review-get` and `export` | root in the outer user namespace of the sandbox | read the upper layer of a sandbox (for an export, only a stopped one); one short process for each call |
| Shadow keeper (gVisor, a sandbox with a shadow) | `sandpit-vmm shadow-keep` | as the helper, with only `CAP_SYS_ADMIN` and `CAP_DAC_READ_SEARCH` | a child of the helper that keeps the shadows over their paths (see [Shadows](#shadows)) |
| Checkpoint copier (gVisor, rootless) | `sandpit-vmm disk-copy` and `disk-place` | root in the outer user namespace of the sandbox | copy the disk of a sandbox for a checkpoint, and put a copy in its place (see [Checkpoints and forks](#checkpoints-and-forks)) |
| Review refresher (gVisor, review mode) | `sandpit-vmm review-refresh` | as the helper, with only `CAP_SYS_ADMIN` | a child of the helper that refreshes the review overlay (see [File event replay](#file-event-replay)) |
| Desktop app | `sandpit-desktop` | the user | Wails app; an API client of the daemon, like the CLI (see [Desktop app](#desktop-app)) |
| Driver plug-in | the program of `drivers.plugins` | the user of the daemon | a backend over gRPC; it starts a helper for each sandbox (see [Driver plug-ins](#driver-plug-ins)) |
| Credential helper | `sandpit-credential-<name>` | the user of the daemon | one short process for each `get`, `list` or `version` call (see [Credential helpers](#credential-helpers)) |
| MCP helper sandbox | a sandbox: a helper and a guest, as above | as a sandbox | runs a local MCP server for its parent sandbox (see [Helper sandboxes](#helper-sandboxes)) |
| Builder sandbox | a sandbox from `--base` | as a sandbox | builds an image with Docker for `sandpit template build` and `sandpit kit build`; the daemon stops it at the end of the build and keeps its disk (see [Builder sandboxes](#builder-sandboxes)) |
| Agent state command | `sandpit-init` with the program name `sandpit-agent-state` | the guest, as the user of the agent program | one short process for each hook of an agent program (see [Agent status and notifications](#agent-status-and-notifications)) |
| SFTP server | `sandpit-init` with the program name `sandpit-sftp-server` | the guest, as the SSH user | the SFTP subsystem of one SSH session (see [SSH endpoint and editors](#ssh-endpoint-and-editors)) |
| Remote bridge | `sandpit system dial-stdio` | the user of the daemon; `sshd` starts it | connects an SSH session to the remote socket (see [Remote daemons](#remote-daemons)) |
| MCP server | `sandpit mcp serve` | the user | an MCP server for an MCP client on the host; an API client of the daemon (see [MCP server](#mcp-server)) |
| Terminal dashboard | `sandpit tui` | the user | an API client of the daemon (see [Terminal dashboard and SDKs](#terminal-dashboard-and-sdks)) |
| Editor proxy | `sandpit editor proxy NAME` | the user; `ssh` starts it | the `ProxyCommand` of an editor: copies one SSH connection to the SSH endpoint of the API |

One helper and one guest run for each sandbox. They keep running when the
daemon stops, and when the process of a driver plug-in stops. A new daemon
finds them again. A builder VM and an export VM do not: on Linux, the kernel kills them when the daemon ends
(`Pdeathsig`); on macOS, they get `SANDPIT_VMM_EXIT_WITH_PARENT=1` and stop
when their parent process ends; on Windows, the daemon keeps the handle of
their job object, and Windows ends the job when the daemon ends.

## Folders

`paths.Paths` gives the base folders (XDG). For each sandbox:

```
<config>/
  custom-secrets.json   custom secret definitions with no values, mode 0600
  env-trust.json        accepted environment files and plan digests, mode 0600
  .settings.yaml.lock   lock of settings.yaml for each change by the daemon or the CLI
  desktop.yaml          desktop app settings; the daemon does not read them
  tokens.json           API tokens: ID, name, scope and SHA-256 hash, no value, mode 0600
  agents/<name>.yaml    agent files of the user (package agentdef), mode 0600
  mcp.yaml              MCP server definitions with no secret values, mode 0600
  kit-grants.json       kit grants (trust data), mode 0600
  secret-helpers.json   helper and key of each helper secret, no values, mode 0600
  helpers/              default folder of the credential helpers
  hosts.yaml            remote hosts of the CLI; no token, private key or header value
  ssh/                  config, known_hosts and .lock of `sandpit editor` (CLI)
<state>/
  oauth-placeholders.json
                        placeholders of OAuth logins (no tokens), mode 0600
  org-policy.json       digest and serial of the last valid organisation bundle
  notifications.json    states of the agents with a notification in the last minute,
                        with no text, mode 0600 (package notifier)
<data>/history/<id>/     a kept conversation of an agent: entry.json and numbered files,
                        mode 0600 (package history)
<data>/usage/           tokens of the agents: YYYY-MM-DD.json with one row for each hour,
                        sandbox and model, and budgets.json, mode 0600 (package usage)
  agent-builds/<name>.log
                        output of the last build of an agent file (at most 8 MiB)
  guard/                alerts of the workspace guards (package guardstore), mode 0700:
                        index.json, <alert>/copy and <alert>/new
<data>/mirror/          cache of the registry mirror, by digest
<data>/remote-tls/      ca.pem and server.pem of the TLS listener; no private key, mode 0700
<data>/import/          staging folders of template and sandbox imports
<data>/builds/          image archives of the CLI between a build and the import
<data>/daemon-id        ID of the daemon; it stays after a restart
<data>/layout.json      layout version of the data folder, and the version of the
                        last daemon that used it
<data>/volumes/  <data>/host-mounts/
                        kit volumes and host-mount folders; they stay when the sandbox goes
<data>/package-caches/<key>/<name>/
                        shared caches of package managers, with <name>.json
                        next to each one; the key is a hash of the scope and
                        the project; they stay when the sandboxes go
<data>/plugins/         sockets of the driver plug-ins, <name>.log and <name>.log.1
<data>/agent-versions.json
                        versions and checksums of the agents that are not
                        pinned, and the last checks for new versions, mode 0600
<data>/kit-builds.json  index of the kit build cache of the CLI, mode 0600
<data>/sandboxes/<id>/
  sandbox.json          sandbox state (manager), with ports, ssh_agent,
                        file_events, clone, labels, mirror and the review summary
  review-state.json     applied and discarded changes and base records of review
                        mode (manager)
  review-base/          content of base files of review mode, by digest (manager),
                        mode 0700
  gitguard.json         hooks and config values of the start of the session (manager)
  hostfiles.json        files that run on the host, at the start of the session (manager)
  branches.json         branches that `sandpit pr` made from the sandbox (manager)
  kit.json              kit state with the argument values (kit sandbox), mode 0600
  ssh_host_ed25519_key  host key of the SSH endpoint, mode 0600
  upper/  work/         overlay upper and work folders (the sandbox disk)
  review/upper/  review/work/
                        upper and work folders of the review overlay (gVisor)
  docker/               /var/lib/docker of the guest (Docker on)
  shadow/<n>            shadow folders and shadow files
  stage/<i>/            mount point of the stage of mount i (gVisor, only in
                        the mount namespace of the helper)
  helper.lock           lock and process ID of the running helper (not on Windows)
  guest-files/          config.json, ca.pem, resolv.conf, hosts and
                        review-prune.json (driver writes)
<data>/checkpoints/<id>/
  cp-<hex>/             one checkpoint: checkpoint.json (written last), disk/ (the
                        copy of the driver) and review-state.json
  workspace.git/        private bare Git repository with the copies of the workspace
  restore.json          journal of a restore that did not finish
  .new-*  .del-*  .restore/
                        parts of an operation; the next start of the daemon removes them
<data>/checkpoints/.fork-<id>/
                        copy of a disk for a new fork
<data>/tasks/<id>/      one task: task.json, and for the attempt N the files N.log,
                        N.check.log, N.pack (the Git objects) and N.patch
<state>/sandboxes/<id>/
  agent.log             output of the agent session as lines of text, mode 0600
                        (at most 4 MiB, with two old files; internal/termlog)
  helper.log            copy of vmm.log (at most 1 MiB, with two old files)
  state.json            the place in both sources up to which the logs go
<runtime>/sb/<id>/
  vmm.json              helper configuration (driver writes, package vmm/vmmconf)
  vmm.log               helper stdout and stderr (at most 8 MiB)
  helper.pid            helper process ID
  guest.pid             runsc sandbox process ID
  helper.sock           helper socket (helperproto)
  guest/                guest/agent.sock is the guest agent. The helper empties the folder
                        at start, and listens there. The guest does not see it, mode 0700.
  runsc/                runsc --root
  bundle/config.json    OCI spec (helper writes)
  rootfs/               overlay mount point, in the mount namespace of the helper
  review/               mount point of the review overlay (gVisor), in the
                        mount namespace of the helper
<data>/templates/
  layout/               OCI image layout with all blobs
  index.json            templates
  layers/<id>/          unpacked files of one layer or of a group of layers, shared
                        read-only; <id> is a hash of the layer digests up to this one
  rootfs/<digest hex>/  unpacked root file system in one folder, shared read-only
  disks/<digest hex>.ext4
                        base disk of the microVM backends with all the layers of a
                        template, shared read-only (mode 0444)
  disks/<id>.ext4       base disk that templates share, or layers disk of a template
<runtime>/template-build-<hex>.lock
                        lock of the CLI for the build of one official agent template
<runtime>/sandpitd-remote.sock
                        remote socket for SSH (remote.ssh), mode 0600
```

The organisation policy is in a system folder that an administrator owns
(`paths.OrgPolicyDir()`, see
[Organisation policy and hooks](#organisation-policy-and-hooks)).

The microVM driver uses other names in the data folder of a sandbox:
`disk.img` is the read-write disk, and `guest-files/` is the boot share (see
[MicroVM backend](#microvm-backend)). Its builder VMs and export VMs use
`<runtime>/build/<id>/`. The upper and work folders of its review overlay
are `review/upper` and `review/work` on the read-write disk.

On Windows, the four base folders are in `%LOCALAPPDATA%\sandpit` (see
[Windows](#windows)).

The sandbox ID is 12 lower-case hex digits from crypto/rand. Unix socket
paths must stay shorter than 108 bytes (104 on macOS); this is why the
runtime folder of a sandbox is `<runtime>/sb/<id>`. The daemon and `sandpit
daemon start` refuse a runtime folder with a path that is too long for the
sockets in it (`paths.CheckRuntimeDirLength`).

One daemon owns these folders. At start, `daemon.acquireInstance` takes a
`flock` on `<runtime>/sandpitd.pid` (it opens the path again when a stopping
daemon removed the file between the open and the lock) and on
`sandpitd.lock` in the config, data and state folders. A runtime folder of
another `XDG_RUNTIME_DIR` does not hide a second daemon: the lock of the
data folder stops it. The start and the stop of the daemon in the CLI
(`app.startDaemon` and `app.stopDaemon`) read the lock file of the data
folder to find such a daemon (`internal/cli/daemon_other.go`). A stop ends it
only when its runtime folder was the default of an earlier version
(`paths.Paths.Earlier`). `paths.CheckRuntimeDir` refuses a runtime
folder that is a symbolic link, belongs to another user or that others can
write to; the daemon (`Ensure`) and the SDK (for the local daemon) call it.
The SDK also reads `SO_PEERCRED` of the socket and refuses a server of
another user (root passes).

Each command of the CLI that needs the local daemon starts it when no
process listens on the socket (`app.readyLocal`). `app.startDaemon` holds
`<state>/daemon-start.lock` during the start, so that commands that run at
the same time start one daemon. It uses the installed service
(`internal/service`), or else it starts `sandpitd` as a process of its own
session. A daemon that has the socket, but does not answer in 5 seconds,
gives an error and not a second daemon.

`internal/daemonlog` holds the log file `<state>/sandpitd.log`. The daemon
rotates it at 10 MiB, after it has the locks above. A rotation copies the
file to `sandpitd.log.1` and then empties it. It does not rename the file,
because stderr of the daemon can be the same open file (a start by the CLI or
by launchd).

The daemon starts with a full disk, because the user frees space with it
(`ls`, `df`, `rm`, `prune` and `template rm`). The rules for a file write at
the start:

- A start with no change writes no file that must have a new block, except
  the PID file. The PID file can stay empty: the lock holds, and `sandpit
  daemon stop` uses the API.
- The template store writes its index only when the content changed. A write
  error is a warning (`templates.Store.OpenErr`). `deleteLocked` tries the
  index again after it removed the files.
- The manager keeps the state of a sandbox in memory when it cannot write
  the state file, and logs a warning.
- A new install must make its CA key and its folders, so there a full disk
  stops the daemon with a clear error.

`internal/diskspace` has the free space of a folder, the test for the error
of a full disk (`IsFull`: `ENOSPC`, `EDQUOT` and the Windows errors) and the
text for the user. The error of a helper process is only text, and other
limits of the host also give `ENOSPC`. So for such an error the manager and
the gVisor check also look at the free space.

The helper can write to `<runtime>/sb/<id>`, so the daemon and the helper do
not trust its entries. They work in an `os.Root` of that folder
(`vmmconf.MakeDir`, `ClearDir`, `CreateLog`), so they never follow a symbolic
link out of it, and they replace an entry that is not a real folder. The
daemon makes `vmm.log` again with `O_EXCL` at each start. It opens
`helper.pid`, `guest.pid` and `vmm.log` with `O_NOFOLLOW|O_NONBLOCK`, and
reads only a regular file (package `backend/helperproc`). The helper reads
the runsc state in the same way.

One helper owns the disk of a sandbox. At start, the helper takes a `flock`
on `helper.lock` in the data folder and writes its process ID to it
(`vmmconf.LockData`); a second helper waits for 3 seconds, and then it
stops. When a helper ends by itself, it clears the process ID first and then
removes `helper.pid`. On a file system with no `flock`, the helper logs a
warning and runs with the process ID only. Before a start or a removal, the
driver waits until no process has the lock (`vmmconf.WaitUnlocked`). When
the lock stays, the error `vmmconf.LockedError` names the process.

The driver finds the running helper with `helperproc.Search`. It reads
`helper.pid`, `helper.lock` and the PID files in the runtime folders of
earlier versions (`paths.Paths.Earlier`), and compares each process ID with
the command line of the process. There are two special cases:

- The helper has another runtime folder than the daemon, because
  `XDG_RUNTIME_DIR` changed or because an update changed the default
  folder. The driver reads the folder from the command line of the helper
  and uses the sockets there. The sandbox keeps running. The driver does not
  use a folder that another user can change.
- The runtime files are gone, for example because the system cleaned
  `/tmp`. The driver sets `Status.Unreachable`. The sockets are gone too, so
  no new daemon can connect to that helper. The manager stops it, and the
  next start works (`stopUnreachable`). At the start of the daemon, this
  occurs in the background (`recoverUnreachable`): the API does not wait for
  it.

## Names and scopes

- A sandbox name is 2 to 63 ASCII letters, digits, hyphens or periods. Each
  dot-separated part starts and ends with a letter or a digit. `default`,
  `global` and `system` are reserved. The default name is
  `<agent>-<workspace base name>`, changed to a valid name. For a worktree of
  `--worktree`, the whole branch name is in place of the base name, so that
  `feat/y` and `fix/y` give other names (`workspace.WorktreeName`). If the
  name is taken by a sandbox for another workspace, the manager adds `-` and
  4 hex digits.
- Policy rules, secrets, audit records and events use the sandbox name as the
  scope, because the user types names. API paths accept an ID or a name.
- The secret scope is `global`, a sandbox name or `account_<name>`. A
  sandbox secret wins over a global secret. The same rule applies to custom
  secret definitions and to MCP server definitions. A sandbox name cannot
  have `_`, so an account scope is never the scope of a sandbox. When a
  sandbox has an account for a service, `secrets.LookupScopes` gives the
  sandbox scope and the account scope, and never the global scope. Only a
  built-in service can have an account. For an MCP definition,
  `sandbox:<name>` is another form of the scope `<name>`.
- The name of an MCP helper sandbox is `<parent>-mcp-<server>`. A kit
  grant has an ID of 12 hex digits. An API token has an ID of 16
  lower-case base32 characters.

## Startup of a gVisor sandbox

1. The manager resolves the template (pull if needed), and writes
   `sandbox.json`.
2. `Driver.Prepare` makes the data folders.
3. `Driver.Start`:
   1. Writes `guest-files/` (Config as JSON, CA PEM, `resolv.conf` with
      `nameserver 192.168.127.1`, `hosts` with the gateway, the host service
      name and the sandbox name) and `vmm.json`.
   2. Starts `sandpit-vmm gvisor --config <runtime>/sb/<id>/vmm.json` with
      `Setsid`, stdout and stderr to `vmm.log`, a sync pipe on fd 3, and clone
      flags: `CLONE_NEWUSER|CLONE_NEWNET|CLONE_NEWNS` (rootless) or
      `CLONE_NEWNET|CLONE_NEWNS` (root).
   3. Rootless: runs `newuidmap` and `newgidmap` with `userns.Plan` outer maps
      (`0 <uid> 1`, `1 <subuid start> <count>`). Then writes one byte to the
      pipe. The helper waits for this byte, then executes itself again. The
      second process is root in the namespace with full capabilities. (The
      first process lost its capabilities at execve, because its UID was not
      mapped then.)
   4. Waits until `helper.sock` answers with a `Hello`, and the guest agent
      answers `OpHello`. The timeout is 60 seconds.
   5. Of the `internal/vmm` packages, the driver imports only
      `internal/vmm/vmmconf` (the `vmm.json` format) and
      `internal/vmm/diskusage`, so the daemon does not link the network
      stack.
4. `Driver.DialGuest` connects to `guest/agent.sock`, the socket of the
   helper. The helper sends each connection to the guest agent as a file
   descriptor (package `connpass`). In a sandbox of an older helper, the
   guest agent made this socket, so with no root it belongs to a
   subordinate ID. Then the driver runs `sandpit-vmm connect` in a new user
   namespace with the outer maps. That process connects to the socket and
   sends the connected socket back over a socket pair.
   In the same way, `Driver.DiskUsage` runs `sandpit-vmm du` and removals
   run `sandpit-vmm rm`: the guest can make folders that the host user
   cannot read or remove (a folder of guest root with mode 0700, or a
   folder of the agent with mode 0).
5. The helper:
   1. Brings up `lo`, makes the TAP device `eth0` (`IFF_TAP|IFF_NO_PI`), sets
      `192.168.127.2/30` and the default route through `192.168.127.1`.
   2. Mounts overlayfs at `rootfs/` with `nodev` and `nosuid`: the lower
      folders are those of the template (`Image.RootfsDir`, or
      `Image.RootfsDirs` with a folder for each layer), upper and work are
      the sandbox disk. Rootless adds the
      `userxattr` option. The guest does not need devices or setuid bits
      there: gVisor implements its devices itself and refuses device nodes on
      this mount, and with `--allow-suid` it applies setuid bits in the guest
      itself (for `sudo`).
   3. Writes `bundle/config.json` (see "OCI spec") with the network namespace
      path `/proc/<helper pid>/ns/net`. runsc makes a new network namespace if
      the spec has none, so the path is necessary.
   4. Listens on `helper.sock` and on `guest/agent.sock`, starts `runsc run`,
      jails itself (`applyJail`), and runs the network stack on the TAP
      device. runsc gives one end of a socket pair to the guest agent
      (`--pass-fd=3:3`). The helper sends the connections of
      `guest/agent.sock` over the other end. The jail, on all threads:
      - Landlock: read and write, and make folders and regular files, in the
        runtime folder of the sandbox only. No devices, FIFOs, sockets or
        links, and no execution. With no Landlock (Linux before 5.13), a
        rootless helper goes on with seccomp only, and `Check` adds
        `helper-jail` to the limited features; a helper of a root daemon
        does not start.
      - Capabilities (root): all are dropped from the bounding, ambient,
        effective, permitted and inheritable sets, except `CAP_KILL`, which
        stops the runsc processes (they run as `nobody`).
      - seccomp: the filter first denies each system call of another
        architecture (for example i386 `int 0x80` on amd64) with `EPERM`.
        Then it denies the calls that the helper does not need: `execve`,
        `ptrace`, mounts, namespaces, new processes (`clone` without
        `CLONE_THREAD`, `fork`), `mknod`, links, new sockets and
        connections (`socket`, `socketpair`, `connect`, `bind`, `listen`),
        System V and POSIX message IPC, and signals or scheduling changes
        for other processes (`kill` to another PID). The helper signals the
        runsc processes through pidfds that it opened before the jail.
      - `sandpit-vmm` is a cgo build, so the jail uses libpsx to apply the
        changes on all threads. Landlock thus also allows to read the
        folder `/proc/<pid>/task`: libpsx lists the threads there. The
        helper holds that folder open until the jail is complete. Else the
        kernel can drop it from its cache, and the Landlock rule does not
        hold for the new inode of the folder.
   5. Exits when runsc exits, and removes the runsc state.
6. After the start, the manager opens the sessions with the helper and the
   guest (see "Sessions with the helper and the guest"). Then it opens the
   published ports, the SSH agent loop and the file event loop of the
   sandbox, when they apply.

## Crash recovery

The daemon can stop at each point of an operation: a crash, `kill -9`, or a
loss of power. The state file of a sandbox (`sandbox.json`) must always tell
the next daemon what to do. The rules are:

- Each sandbox is in the list. No operation leaves a folder that the user
  cannot see.
- A sandbox that is not complete does not start.
- A retry of the command that stopped works.
- An operation leaves no data after its retry, or after a remove.

The state file goes to the disk with `internal/atomicfile`: a new file, an
fsync, a rename, and an fsync of the folder. So a crash leaves the old state
or the new state, never a part.

### The repair marker

`Sandbox.Repair` tells what a sandbox needs before it can start
(`internal/sandbox/repair.go`). An operation writes the marker before its
first step that it cannot take back, and removes it at its end. A stop
between these points leaves the marker. When the manager loads a sandbox
with a marker, it gives the sandbox the state `error`.

The operation fails when it cannot write the state file with no marker, for
example because the disk is full (`dropMarker`). The next daemon trusts the
file, and it would remove a complete import. So an import never reports
success before the file is right, and a move keeps the source sandbox.

| Marker | Written by | The way out |
| --- | --- | --- |
| `create` | A create, with the first state file. | The next create with the same key, or with the same name, makes the sandbox complete (`runRepair`). It removes the parts of the root disk and the kit data of the first create, and keeps the ID and the name. |
| `recreate` | A recreate, before the reset of the root disk. | Another recreate. When the marker cannot go to the disk, the recreate stops, and the root disk does not change. |
| `remove` | A remove, before it removes the policy rules; and an import, with the first state file. | Another remove. The manager removes an import that did not end by itself, because its bundle is gone. |
| `state-file` | Never on the disk: the manager cannot read the state file. | `sandpit rm -f ID`. |

`checkRepair` refuses a start, a restart, a save, an export and a create of a
sandbox with a marker. It also refuses an update, but not with the marker
`recreate`: the recreate uses the settings of the sandbox. When the manager
finds a sandbox in the state `creating` with a template digest, only the last
step of the create is open. The manager then ends the create itself, in the
background.

`Sandbox.StartAgain` marks a sandbox that a save (`--stop`), a recreate or a
restart stopped. The next daemon starts it again, one time. With the restart
policy `unless-stopped`, it is not only one time. When the sandbox runs
already, the next daemon removes the mark. When the helper runs with no
runtime files, the next daemon stops the helper first (`recoverUnreachable`).
When a normal stop of the daemon ends the start of such an operation, the
sandbox keeps the mark (`endStartAgain`).

### Updates

An update (`updateSettings`) is one write of the state file, so a crash
leaves all of the update or nothing. When the write fails, the update fails
and changes nothing. The new settings of a sandbox whose guest can run wait
in `Sandbox.Pending` until the sandbox stops. The guest can also run while
the sandbox has the state `error`, for example when its driver plug-in does
not run (`keepsSettings`). So `Sandbox` always shows the settings that the
guest has.

### The load of the sandboxes

The API of the daemon answers after the manager loaded each sandbox. So the
load must not wait for a guest, a pull or a stop: one guest that hangs would
stop each command of the user. The manager opens the sessions of a running
sandbox with no wait (`openRuntime`). Then it waits for the guests and the
published ports of all sandboxes together, for at most 1 second
(`loadWait`). The end of a create, the end of a start (`resumeStart`) and
the end of a stop (`resumeStop`) run in the background, under the operation
lock of the sandbox.

A sandbox with the state `stopping` whose helper still runs does not go back
to `running`: its guest can have the shutdown request already. The manager
finishes the stop. The sandbox keeps the reason of the stop, for example the
idle timeout. The manager does not check the work of the agent again, so the
state of the clone or of the review stays `unchecked`, and a remove asks
first. With automatic removal, the sandbox goes after the stop, but not when
it can have work that is not on the host.

### Faults in the daemon

A panic in an operation does not end the daemon, because the daemon carries
the network of all sandboxes. `callOp` writes the stack to the daemon log and
fails the operation. When the operation left its sandbox between two states,
the sandbox gets the state `error`, with a repair marker when it needs one.
An operation gives its operation lock free with a `defer`, so the next
operation works. When the panic left a lock of the manager held, the daemon
cannot go on. Then the panic ends the daemon, and the next daemon recovers
the sandboxes.

### State files that cannot be read

The manager lists a sandbox whose state file it cannot read
(`internal/sandbox/unreadable.go`). It never writes that file, because a
newer version or a person can still read it. It keeps the templates while it
does not know which template such a sandbox uses, and it refuses the command
`sandpit template prune`. It reads the name also from a file that is damaged
or cut (`readLoose`), because the policy rules and the secrets have that name. When
it finds no name, a forced remove gives a warning with the names that have
rules or secrets, but no sandbox. A folder with no state file whose helper
runs is in the list too. A folder with no state file and no helper is left
over, and the manager removes it.

### Left-over files

At its start, the daemon removes the files that a killed daemon left and that
belong to no sandbox (`internal/daemon/leftovers.go`): the test folders of
the backend checks, and the temporary files of atomic writes in the config,
data, state and template folders. A file goes only when it is older than 10
minutes, because the CLI writes files in the same folders. The template
store, the registry mirror and the imports remove the temporary files of
their downloads.

### The data folder of a newer version

A user can install an earlier version of Sandpit again. The daemon must then
not damage the data of the newer version.

- Each state file has a version. A daemon does not start with a store (for
  example the secrets, the tokens or the template index) that has a newer
  version. It lists a sandbox with a newer state file, and does not change
  the file.
- `<data>/layout.json` has the version of the layout of the whole folder
  (`dataLayout` in `internal/daemon/datalayout.go`). A daemon does not start
  when the layout is newer than the layout that it knows. The error names
  the version of the last daemon that used the folder. Increase
  `dataLayout` only when a change would make an earlier daemon damage the
  folder.

The lock files of the folders (`sandpitd.lock`) use `flock`, so the kernel
frees the locks when the daemon ends, also after `kill -9`. A lock file that
stays is no error, and nobody must remove it.

### The crash tests

`internal/sandbox/crash_test.go` checks the rules at each point of a create,
a start, a stop, a restart, an update, a recreate, a remove, a save with
`--stop` and an import, and of the cancel of a create. A recorder copies the
folders of the daemon after each write of a state file
(`manager.stateWrite`), after each change of a secret, before and after each
driver call, and in the kit phases. Each copy is what a kill of the daemon at
that point leaves. The test opens a new manager on each copy, checks the
rules, and gives the command again. It does the same for each point of the
recovery. For a create, an import and a recreate, it also lets the last write
of the state file fail. When you add a step to an operation, these tests
check it with no change. When you add an operation that changes a sandbox,
add a `crashTest` for it.

### The clock of the host

The clock of the host can jump: the computer sleeps, or it gets the time
from the network after the daemon starts. The rules are:

- A time limit, a rate limit and the age of an operation use the monotonic
  clock of Go. Do not call `UTC()` before such a comparison: it removes the
  monotonic reading.
- The end of an OAuth token, of a certificate and of an organisation policy
  uses the clock of the host, because another computer gives the time.
- A clock before `clockFloor` (`internal/ca`) is wrong for sure. The daemon
  then does not replace a CA certificate that is not valid yet, and it makes
  a new certificate that is valid also after the clock is right.
- The CA certificate cache makes a new leaf certificate when the clock went
  back to a time before the start of the old one.

## OCI spec

- Process: `/.sandpit/bin/sandpit-init -conns-fd=3` as UID 0, cwd `/`, the image
  environment plus `PATH` if the image has none. No terminal.
- Hostname: the sandbox name.
- Root: `rootfs/`, read-write. runsc flag `--overlay2=none`, so that writes go
  to the overlay and persist.
- Namespaces: pid, ipc, uts, mount, network (with path), and, rootless, user
  with the keep-id inner mappings of `userns.Plan.InnerMappings`.
- Mounts, after the runsc defaults (`/proc`, `/dev`, `/sys`, ...):
  - `/sys/fs/cgroup`, read-only, or read-write when Docker is on.
  - `/.sandpit` from `guest-files/`, read-only.
  - `/.sandpit/bin/sandpit-init` from the host `sandpit-init` binary, read-only.
  - `/run/sandpit-ssh`: a tmpfs of 64 KiB (`nosuid`, `nodev`, `noexec`, mode
    700), also with no SSH agent forwarding. A mount of the user cannot
    cover this path.
  - `/run/sandpit-browser`: a tmpfs of 64 KiB (`nosuid`, `nodev`,
    `noexec`, mode 755) for the socket and the link of the BROWSER shim,
    for the same reason (see [OAuth logins](#oauth-logins)). Its folder
    `state` has the socket and the command of the agent state (see
    [Agent status and notifications](#agent-status-and-notifications)).
  - `/etc/resolv.conf` and `/etc/hosts` from `guest-files/`, read-only.
  - In review mode: `/run/sandpit-review`, a tmpfs of 64 KiB with mode
    700; `review/upper` of the data folder, read-only at
    `/run/sandpit-review/upper`; and the merged view of the review overlay
    in the runtime folder at the workspace path, in the place of the
    workspace mount (see [Review mode](#review-mode)). The merged view has
    the option `dcache=0`, so that runsc keeps no file that the guest does
    not use.
  - The workspace and the extra mounts, at their destinations (`rbind`). In
    clone mode, the workspace is read-only at `/run/sandbox/source` (see
    [Clone mode](#clone-mode)).
    A mount that has a shadow in it comes from its stage, not from the host
    folder (see [Shadows](#shadows)).
  - The shadow folders and files, after the workspace.
  - `/var/lib/docker` from `docker/`, when Docker is on.
- runsc flags: `--root=<runtime>/sb/<id>/runsc --platform=<settings> --network=sandbox --host-uds=none --overlay2=none --allow-suid`, plus `--ignore-cgroups` when rootless or when runsc cannot write to the cgroup file system, `--net-raw --allow-packet-socket-write --in-sandbox-cgroup=v2` when Docker is on, and the settings `extra_flags`. runsc has no flag for the total memory of the guest.
- `--host-uds=none` keeps the Unix sockets of the guest in the memory of
  gVisor. With `--host-uds=create`, each Unix socket of the guest is a
  socket file on the host. runsc then binds it with its full host path, and
  a path of 108 bytes or more gives `EINVAL` (gVisor issue 1003). A path in
  a container below `/var/lib/docker` is about 90 bytes longer on the host,
  so PostgreSQL and MariaDB did not start. The sockets were also visible to
  host programs in the workspace.
- Resources: `linux.resources` has the memory limit, the CPU quota
  (`cpus * 100000` over a period of 100000) and a PID limit of 4096
  (`vmmconf.PidsLimit`). With root, runsc applies them in the cgroup
  `/sandpit/<id>`. runsc does not remove that cgroup when it is killed, and
  does not take over a cgroup that exists when it starts, so the driver
  removes the empty cgroups `/sandpit/<id>` (with `rmdir` only) before a
  start, after a stop and at removal. With `--ignore-cgroups`, runsc does
  not apply them.
  Rootless, the driver asks the systemd user manager for a transient scope
  `sandpit-<id>-<helper pid>.scope` (busctl `StartTransientUnit` with
  `PIDs`, `MemoryMax`, `CPUQuotaPerSecUSec`, `TasksMax` and
  `CollectMode=inactive-or-failed`). It does this after `launch` writes the
  user namespace maps and before the sync byte, so the helper, runsc and all
  guest processes start in the scope. Then it reads `memory.max`, `cpu.max`
  and `pids.max` of the scope to check the limits. A failure is logged, the
  sandbox starts with no limits, and the manager adds `resource-limits` to
  the limited features of that sandbox (from `backend.Status.LimitsApplied`
  after the start). `Check` also asks the user manager for a D-Bus `Ping`
  of `org.freedesktop.systemd1`. When the host cannot apply the limits,
  `Check` adds `resource-limits` to the limited features, and `sandpit
  doctor` shows a `resource limits` warning. The disk limit is checked by
  the manager (`diskLoop`) every 30 seconds, and more often near the limit:
  at most half the time that the disk needs to reach the limit at its last
  growth rate, at most 7.5 seconds in the last tenth of the limit, and at
  least 2 seconds. At 80 and 90 percent it sends a `disk-usage` alert. The
  same level sends no second alert before the disk use went 5 percent below
  it. Above the limit it sends a `disk-limit` alert and stops the sandbox
  with a stop timeout of 1 second. The overlay upper folder has no size of
  its own, so the guest can go above the limit by what it writes before the
  stop.
  A scan visits each file on the disk (`DiskUsage`): 150,000 files take
  about 0.25 seconds of a CPU. So `scanDisk` leaves out a scan when the
  sandbox used less than 1 percent of a CPU since the last one, or when the
  last one took more than 2 percent of the time since then. It never leaves
  out a scan when the host lost more than 64 MiB of free disk space (or a
  quarter of the space up to the limit), when the last scan is more than
  5 minutes old, or for a busy sandbox in the last tenth of its limit. For
  a sandbox that started above its limit, the limit here is the use at
  which the run stops.
- Start above the disk limit: the start works, so that the user can rescue
  the data (`admitDisk`). The run stops when the disk uses more than the
  use at the start plus a margin: 5 percent of the limit, at least 64 MiB
  and at most 1 GiB. `Sandbox.DiskStop` (`disk_stop_bytes` in the API) has
  that value, so a daemon that adopts the sandbox keeps it. It becomes 0
  when the disk use is not above the limit any more. The margin is safe,
  because only a start by the user gives it: the guest cannot start its own
  sandbox.
- Free space of the host: `hostDiskLoop` of the manager reads the free space
  of the data folder each minute while a sandbox runs, and a create and a
  start read it first (`checkHostDisk`). Below `diskspace.LowBytes` (10 GiB)
  the manager sends one `host-disk` alert. It is ready again at 11 GiB. The
  alert never stops an operation.
- CPU: `OpStats` of the gVisor helper also reports `CPUNanos` with the
  source `cgroup` (`usage_usec` of `cpu.stat`, or `cpuacct.usage` on
  cgroup v1, of the same cgroup as the memory), else `proc` (the user and
  system times of the sandbox processes in `/proc`). See
  [Daemon settings, CPU use and stop](#daemon-settings-cpu-use-and-stop).
- Memory limit: the kernel of the host kills the sandbox process of runsc
  (SIGKILL) when the sandbox needs more than its limit, so the sandbox
  cannot tell the reason. runsc then removes the cgroup, about 50 ms later.
  Before its jail, the helper opens `memory.events` (cgroup v2), or
  `memory.oom_control` and `memory.failcnt` (cgroup v1). It waits for the
  end of the sandbox process with its pidfd, and reads the counters at once
  (`watchOOM`). When `oom_kill` is larger than at the start, and the last
  increase is less than 5 seconds old, it writes
  `stopped.json` in the runtime folder: the reason `memory-limit` when the
  cgroup reached its own limit, else `host-memory`. It writes nothing when
  the helper killed the sandbox itself. The daemon does not trust this file:
  it reads at most 4 KiB and accepts only the reasons that it knows
  (`backend.Status.StopReason`). The driver removes the file at a start and
  at a stop. The manager sets `Sandbox.StopReason` and the error text, also
  for a sandbox that stopped while the daemon was off, and sends one
  `memory-limit` alert.
- Processes at the memory limit: with systrap, runsc runs the programs of the
  sandbox in subprocesses that map their memory, so the kernel often kills
  one of these. The program in the sandbox then ends with SIGKILL, and the
  sandbox continues to run. `OpStats` gives the number of the kills since the start
  (`memory_kills`), the reason and the time of the last one. The helper gets
  a poll event when `memory.events` changes. With cgroup v1, it reads the
  counters each second, so the time can be one second late. The manager
  gives the values in `Sandbox.MemoryKill` (`memory_kill` in the API) and
  sends a `memory-limit` alert from its use loop, at most one in 10 minutes
  for each run. The CLI shows a warning when a command ends with the exit
  code 137 and the last kill is not older than the command.
- Memory near the limit: `OpStats` of the gVisor helper reports
  `MemoryWorkingSet`: the memory counter of the cgroup less the inactive file
  cache, which the kernel frees before it kills a process. The cache is
  `inactive_file` of `memory.stat`, or `total_inactive_file` on cgroup v1. The
  helper opens the file before its jail. The use loop of the manager sends a
  `memory-usage` alert at 90 percent of the limit. The next one needs a use
  below 80 percent first. There is no value with the PSS source, on the
  microVM backends and from an older helper, so there is no alert then.
- Memory: `OpStats` of the gVisor helper reports `MemoryBytes`. Before its
  jail, the helper opens the memory counter of the cgroup of the sandbox:
  `memory.current` on cgroup v2, `memory.usage_in_bytes` on cgroup v1. It
  uses only a cgroup that belongs to this sandbox alone: `/sandpit/<id>`
  (root), or the scope `sandpit-<id>-<helper pid>.scope` (rootless). The
  source is then `cgroup`. Else it adds the PSS of the runsc sandbox and
  gofer processes from `smaps_rollup`, with the source `pss`. This value is
  lower. `GET /v1/sandboxes/{id}` asks the helper on its current session,
  at the same time as the agent status call, and waits at most 2 seconds.
  The manager accepts only the sources `cgroup`, `pss` and `rss`, and a
  value above 0 and not above 1 PiB. The list does not ask the helpers.
  See [benchmark.md](benchmark.md#memory-measurement).

## Network addresses

See `internal/gateway/netconf`. The guest has `192.168.127.2/30`, the gateway
is `192.168.127.1` (`gateway.sandpit.internal`), and `host.sandpit.internal`
is the virtual address `192.168.127.254`. The forward proxy is
`gateway.sandpit.internal:3128`. `netconf.HostAliases` are other names of
`host.sandpit.internal`. The gateway, the policy engine and the credential
bindings change an alias to that name at once (`netconf.Canonical`), so no
other code sees one. The upstream `Host` header keeps the alias.

## Guest environment

The manager builds `guestproto.Config.Env`:

- `HTTP_PROXY`, `HTTPS_PROXY`, `http_proxy`, `https_proxy`: `netconf.ProxyURL`.
- `NO_PROXY`, `no_proxy`: `netconf.NoProxy`. It has the loopback names and
  `registry.sandpit.internal`, so that Docker Engine reaches the registry
  mirror directly. With Docker on, it is `netconf.NoProxyDocker`, which also
  has `172.16.0.0/12`. A client in the sandbox then connects directly to the
  address of a container, because the gateway cannot reach the container.
- `TZ`: the name of the time zone of the host (`internal/hosttz`), when the
  setting `host_time_zone` is on and the template has no `TZ`. The manager
  reads it at each start. The user environment can change it.
- `BROWSER=/run/sandpit-browser/sandpit-browser`, only when the setting
  `oauth.browser_shim` is on. It comes before the adapter and the user
  environment, so the user environment can change it.
- The credential placeholders: `credentials.Sandbox.EnvWith`. It gives the
  variables of the built-in services and of the custom secrets. A custom
  secret variable wins over a variable of a built-in service.
- The adapter environment, then the user environment (`--env` and
  `--env-file`). The user environment wins over a placeholder. So the CLI
  refuses a credential variable that it would copy from the shell or from a
  file (`checkCopiedEnv`): only a value that the user types can replace a
  placeholder.
- `SANDPIT=1`, `SANDPIT_SANDBOX=<name>`.
- `IS_SANDBOX=1`, `SANDBOX_NAME=<name>`, `SANDBOX_ID=<id>` and
  `WORKSPACE_DIR=<workdir>` (`markerEnv`). Other sandbox products have the
  same names. The user environment cannot change them. A kit with `sbx@1`
  sets them again in the guest.
- `SSH_AUTH_SOCK=/run/sandpit-ssh/agent.sock`, only when the sandbox
  forwards the SSH agent. The user environment cannot change it.

The variables of the terminal (`internal/termenv`: `COLORTERM`,
`TERM_PROGRAM`, `TERM_PROGRAM_VERSION`) are not in `Config.Env`:

- The client sends them in the `Sandpit-Terminal` header, not in the body.
  The daemon refuses a body with an unknown field, but it ignores an unknown
  header. So a new client works with an old daemon.
- The daemon puts them in `Request.Terminal` of a TTY session. For the agent,
  which starts at boot before a client attaches, it also puts them in
  `Config.Terminal`. The manager keeps the terminal of the last client in
  memory for this. A client whose terminal has no variables sends `none`,
  and this removes the values of an earlier client.
- `buildEnv` in the guest agent puts them above the image environment and
  below `Config.Env` and `Request.Env`, so a value of the user wins. An old
  guest agent ignores the fields.

`sandpit-init` adds `NODE_EXTRA_CA_CERTS=/.sandpit/ca.pem`, and sets
`SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE`, `CURL_CA_BUNDLE` and `GIT_SSL_CAINFO`
to the system bundle after it adds the Sandpit CA to that bundle. It does not
replace a value that the Config already has.

`sandpit-init` adds the CA to the trust store itself (`ca.go`). It does not
run the tools of the distribution before the guest is ready, because
`update-ca-certificates` starts hundreds of processes and can take minutes
on a busy host. The boot step writes these files:

- The local CA of the distribution:
  `/usr/local/share/ca-certificates/sandpit.crt` (Debian, Ubuntu, Alpine),
  or `sandpit.pem` in the anchor folder of `update-ca-trust` (Fedora, Arch
  Linux). A later run of the tool thus keeps the CA.
- Each CA bundle that exists. With no bundle, it makes
  `/etc/ssl/certs/ca-certificates.crt` with only the CA.
- `/etc/ssl/certs/sandpit.pem`, and the link `<subject hash>.<n>` to it for
  each CA that has no link yet. OpenSSL finds a CA in a folder (`CApath`)
  by this link. `subjectHash` (`cahash.go`) computes the hash as
  `openssl x509 -subject_hash` does.

A background job (`trustJob`) starts after the guest is ready. It does only
the work that needs a program of the template, for example the key store of
Java:

- Debian, Ubuntu and Alpine: the job runs the hooks in
  `/etc/ca-certificates/update.d`, with the CA as the input. It does not run
  `update-ca-certificates`, so nothing else writes `ca-certificates.crt`.
- Fedora and Arch Linux: the job runs `update-ca-trust extract`. After the
  tool ends, the job makes sure that the CA is still in the bundles.

The job writes `/var/lib/sandpit/ca-hooks` at its end, and the next start
does not run it again for the same CA and the same programs. A program that
fails runs again at the next start. The install hooks of the kits wait for
the job, because the hooks and `apt-get` use the lock of `dpkg`.

## Context of the agent

- `agents.Agent.ContextFile` names the instruction file of each adapter.
  `manager.contextFiles` makes `guestproto.Config.Context` for each start:
  one item with the text for the file of the agent, and one item with no
  text for the file of each other adapter. An item with no text removes the
  section. Thus a template that a user saved from a sandbox of another
  agent does not keep a section with an old sandbox name.
- The daemon leaves out each file that is in the workspace or in a mount
  of the host. The guest agent writes only when the home folder of the
  agent user is `Config.AgentHome`, because the daemon checked the mounts
  with that folder.
- The boot step `writeContext` uses the functions and the markers of the
  kit profiles, so a file never has two sections. It follows no symbolic
  link and changes no file of another user. An error goes to the log of the
  guest, and the sandbox starts.
- A guest agent of an earlier version ignores the field.
- The text has no value from the guest or from a repository. The workspace
  path goes in the text only when it has no control character and no
  backquote.

## Start folder and network rules of a create

`SandboxCreate.workdir` gives the start folder of the agent, of an exec with
no folder and of an SSH session. The state file has it as `start_dir`, and
the API gives it as `workdir`. `Sandbox.Workdir` stays the workspace or the
clone, because the shadow folders, the clone and a move start from it.

- The manager checks a folder in a mount through an `os.Root` of the mount
  source, so a link in the workspace cannot lead the check out of it.
- `guestproto.Config.MakeStartDir` tells the guest to make the folder. It is
  false for a folder in a mount or in the clone: the guest must not make a
  folder on the host, and `git clone` needs an empty target.
- When the folder does not exist, the guest agent uses `Workdir`.

`allow_network` and `deny_network` become user rules with the scope of the
sandbox. The manager adds them before the create operation starts, so a bad
rule fails the request, and the first connection of the sandbox obeys them.
When the create fails, the manager removes only the rules that it added.

## Sessions with the helper and the guest

- After `Driver.Start`, and for each running sandbox at daemon start, the
  manager dials the helper (`Driver.DialHelper`), starts a
  `helperproto.Client` session and runs `gateway.Serve` in a goroutine. When
  the session ends and the sandbox still runs, the manager connects again
  with a backoff of 0.2 s to 5 s.
- The `Hello` and the `HelloAck` name the features of each side. A session
  uses a feature only when both sides name it, so that a daemon and a
  helper of other versions still work together. The `Hello` of a microVM
  helper also has the feature `vm` and the `Backend` `"libkrun"`, `"vz"`
  or `"openvmm"`. The microVM driver refuses a helper of another
  `Backend`.
- With the feature `half-close`, a yamux close of a stream is a half-close
  with no time limit (no `StreamCloseTimeout`): the side that closed can
  still read. The gateway closes a stream when its handler ends, and then
  reads and drops the data of the stream until the helper ends it. The
  helper ends a guest connection after the daemon closed its side when the
  guest closes it, when one write to the daemon waits for 1 minute, or when
  the guest sends nothing for 5 minutes. For each session, the gateway keeps
  at most 1024 streams that it handles and 1024 streams that it closed and
  that the helper has not ended. With no free place, it accepts no stream
  until one ends, and yamux resets the new streams over its accept backlog
  (1024). With a peer that has no such feature, yamux resets a stream 5
  minutes after its first close.
- Buffers of the daemon for one guest stream: the yamux receive window (at
  most 1 MiB), and for requests through an upstream HTTP/2 connection, a
  receive window of 1 MiB for each stream and 2 MiB for each connection
  (`http.HTTP2Config`; the defaults are 4 MiB and 1 GiB). A response, or a
  spliced connection that the guest half-closed, ends when one write to the
  guest waits for 5 minutes, and the gateway then cancels the upstream
  request. So a guest that takes no data cannot make the daemon keep more,
  or keep it longer.
- The manager keeps one `guestproto.Client` for each running sandbox, and
  makes a new one when the old one is done. For published ports, a running
  sandbox can have a second guest session, the forward session (see
  [Published ports](#published-ports)).
- Each time the sessions of a running sandbox start (a start, and a
  reconnect after a daemon restart), the manager reads the limited features
  of the guest with a health call. A start waits up to 2 s for the answer.
  Each answer replaces the guest features of the last one.
- At the same time, the manager sends one `exec.status` call. The guest
  agent, also an older one, answers it only after its boot steps, so the
  answer tells that the guest is ready (`runtime.ready`).
- A start, a create and a recreate end when the guest is ready. They wait
  after they release the operation lock, so a stop does not wait for a guest
  that hangs. After 1 s, the progress text of the operation gives the boot
  step from the health answer, for example "waiting for the guest: install
  the Sandpit CA". After the start limit (60 s), the operation ends with no
  error, because the sandbox runs.
- An exec, an attach, a copy and an SSH connection wait for the same moment,
  for at most the start limit. The daemon sends no command to a guest that
  is not ready, so a client that goes away leaves no command behind.

## The guest agent

`sandpit-init` (package `guest/agent`) is PID 1 of the guest. Its start:

1. In a microVM only: stage 0 (see [MicroVM backend](#microvm-backend)).
2. Read the Config. As PID 1, set the hostname.
3. Prepare Docker when it is on (see
   [Docker Engine on gVisor](#docker-engine-on-gvisor)). This step runs
   before the agent listens, so that the first hello answer has its limited
   features.
4. Listen for the connections of the daemon: on the file descriptor of
   `-conns-fd` (gVisor, see [Startup of a gVisor
   sandbox](#startup-of-a-gvisor-sandbox)) or on vsock port 1024 (microVM).
5. Run the boot steps: the Sandpit CA (see
   [Guest environment](#guest-environment)), the agent user, the working
   folder, the Git identity, the SSH agent socket, the BROWSER shim and the
   agent files (for example the OAuth credential file of the agent). An
   error in a step goes to the log, and the other steps still run.
6. Start the agent session when `AgentAutostart` is set.

The agent answers `hello`, `health` and `shutdown` at once. While a boot step
runs, `Response.Boot` of a hello or health answer has its name. Other calls
wait until the boot steps end, for at most 5 minutes. In this time, the agent
reads the stream of each call that waits. When the daemon closes the stream,
or when the connection ends, the agent drops the call, so that the command of
a client that has gone does not run later. The daemon closes the stream of a
call when the client goes away or the time limit of the call passes. The
daemon sends `exec.start` for the exec ID `agent` before it attaches to it.

### Protocol

The guest protocol version stays 1. The microVM backends, published ports,
SSH agent forwarding and the file event replay add four optional calls:

| Call | Feature | Use |
| --- | --- | --- |
| `port.forward` | `port-forward` | One forwarded TCP connection of a published port. |
| `ssh-agent.accept` | `ssh-agent` | One guest connection to the SSH agent socket. |
| `fs.events` | `fs-events` | A stream of batches of host file events for the replay. |
| `disk.build` | `disk-build` | Only a builder VM: the layers of a new base disk. |

Review mode, OAuth logins, credentials, the agent and template save add
nine more optional calls:

| Call | Feature | Use |
| --- | --- | --- |
| `review.list` | `review` | The entries of the upper layer of the review overlay, as `ReviewBatch` frames. With `no_hash` (feature `review-scan`), the entries have no SHA-256. |
| `review.boot` | `review-scan` | The entries that the upper layer had at the start of the sandbox, after the prune, in the same frames. |
| `review.get` | `review` | A tar stream of the named entries of the upper layer. |
| `review.sync` | `review-sync` | The host versions of applied files (`ReviewSync`), in batches, with one answer for each file (`ReviewSynced`). |
| `browser.accept` | `browser` | One URL of the BROWSER shim (`BrowserOpen`), and the answer of the daemon. |
| `agent.files` | `agent-files` | New agent files for a running sandbox, for example after a login. |
| `agent.env` | `agent-env` | Changes the credential variables of a running sandbox for the sessions that start later. |
| `agent.conversation` | `agent-conversation-1` | Tells if the agent has an earlier conversation: the daemon gives forms of file names and texts, and the answer is only yes or no. |
| `layer.export` | `layer-export` | Only an export VM: the upper layer of the root overlay as a tar stream. |

Kits, the SSH endpoint and the display add six more optional calls:

| Call | Feature | Use |
| --- | --- | --- |
| `kit.install` | `kit` | Runs the install hooks of the kits. |
| `kit.start` | `kit` | Writes the kit files, runs the startup hooks and starts the workload. |
| `port.reverse` | `port-reverse` | One guest connection to a service on the host loopback address (`host-port@1`). |
| `ssh-server.serve` | `ssh-server` | One SSH connection. The guest agent is the SSH server. |
| `display.status` | `display` | The state of the virtual display (`DisplayStatus`). |
| `display.connect` | `display` | One RFB connection to the VNC server of the guest. |

Checkpoints add one more optional call:

| Call | Feature | Use |
| --- | --- | --- |
| `disk.freeze` | `disk-freeze` | Stops the writes of the guest to its disk for the last step of a copy. |

The listening ports add one more optional call:

| Call | Feature | Use |
| --- | --- | --- |
| `port.watch` | `port-watch` | A stream of the TCP ports that programs of the guest listen on (`PortList`). |

The stop of a sandbox in clone mode or in review mode adds one more optional
call:

| Call | Feature | Use |
| --- | --- | --- |
| `quiesce` | `quiesce` | Ends all processes and keeps the guest agent (see [The check at a stop](#the-check-at-a-stop)). |

The agent status adds one optional call:

| Call | Feature | Use |
| --- | --- | --- |
| `agent.state` | `agent-state` | A stream with the state of the agent session: the state now, then one frame for each change. |

Other features have no call. Each one tells that the guest agent applies
a field of the configuration: `kit-confine`, `kit-dockerd`,
`kit-git-identity`, `kit-ssh-agent`, `kit-open-url`, `kit-docker-auth`,
`kit-clipboard`, `kit-context`, `kit-sessions`, `agent-files-2`,
`agent-files-3` and `agent-config-1`. The
daemon checks the feature before it uses the field (see [Kits](#kits)).

The hello and health answers list the features in `features`, and the
features that work only in part in `limited` (today only `docker-network`).
A feature file in `internal/guest/agent` calls `registerFeature` from
`init()` only when its call works. `disk-build` has no such call: only the
hello and health answers of a builder VM list it. A boot step reports a
partial feature with `a.limited.add(name)`. A guest agent with no such
feature answers "<op> is not supported by this guest agent". An older
guest agent answers "unknown operation".

The hello and health answers also have the CPU time of the guest since its
boot (`cpu_nanos`, from `/proc/stat`). The daemon uses it for the idle
timeout and the automatic removal when the helper cannot measure the CPU
time on the host (the vz and openvmm backends), and the `stats` call of the
guest does not tell it.

The daemon uses an optional call only when hello lists its feature. It
also treats "unknown operation" as an old guest. For an old guest, the hint
is the same for all features: "Restart the sandbox to use <feature>."

The other constants of the protocol are in `internal/guestproto`:

- Forward frames: type 16 (data, 0 to 64 KiB) and type 17 (close write).
- The SSH agent socket `/run/sandpit-ssh/agent.sock`.
- File event batches: at most 1024 events (`MaxFSBatch`), a path of at most
  4096 bytes (`MaxFSPath`), at most 256 roots (`MaxFSRoots`), and a frame of
  at most 1 MiB (`MaxFrame`). The kinds are `create`, `write`, `remove`,
  `rename`, `attrib` and `overflow`.
- MicroVM: vsock port 1024 (`VsockPort`), the boot configuration
  `/vm.json` (`BootConfigPath`), the disk serials `sandpit-base` and
  `sandpit-rw`, and the boot modes `sandbox`, `build` and `export`.
- The guest network over vsock (openvmm): vsock port 1025
  (`NetVsockPort`), and frames of a 2-byte big-endian length and one
  Ethernet frame of 14 to 1514 bytes (`ReadNetFrame`, `WriteNetFrame`).
- Review mode: the guest folder `/run/sandpit-review` (`ReviewDir`), the
  read-only upper layer at `/run/sandpit-review/upper`, and the prune list
  `review-prune.json` (`ReviewPruneName`) in the guest files or the boot
  share.
- The BROWSER shim: `/run/sandpit-browser/browser.sock` and the shim
  `/run/sandpit-browser/sandpit-browser`.
- Kits: the URL opener `/run/sandpit-browser/bin/xdg-open` of
  `open-url@1`, the clipboard programs in `/run/sandpit-browser/clipboard`
  with the guest loopback port 27410, the kit registry on the guest
  loopback port 27411, and the exec command `sandpit-session` of the
  session verbs.

## Limited features

`Sandbox.limited` is the union of three sources (`internal/sandbox/limited.go`):

- the `Check` of the backend (gVisor: `docker`, and `resource-limits`
  when the host cannot apply the limits; gVisor and libkrun:
  `file-ownership` with a root daemon and `helper-jail` with no Landlock;
  vz: none; openvmm: `helper-jail` with no AppContainer, which is the
  default), and the start of the backend (`resource-limits`, gVisor
  only);
- the guest agent, in its hello and health answers (`docker-network`);
- the daemon (`file-events`, when the file event watch gets to its cap).

## Docker Engine on gVisor

The netstack of gVisor has no full netfilter. Thus the gVisor driver sets
the Docker flags, and `sandpit-init` sets none of its own. The guest config
of a Docker sandbox has:

- `docker_args`: `--iptables=false`, `--ip6tables=false` and `--mtu=1500`
  (the guest link has a larger MTU);
- `docker_snat`: true;
- `docker_legacy_iptables`: true;
- `docker_announce`: true.

A microVM driver sets none of them, so the guest runs the full `dockerd`
with its own netfilter rules. The daemon sets `docker_container_ca` for all
backends, from the setting with the same name.

Before it listens, `sandpit-init`:

1. Removes `/run/docker.pid`, `/run/docker` and `/run/containerd`, and the
   same names in `/var/run` when it is a real folder. It works through
   `os.Root`, does not follow links and keeps mount points. A stale PID
   file from an earlier boot stops the next `dockerd`.
2. With `docker_snat`: writes 1 to `/proc/sys/net/ipv4/ip_forward`. Then it
   runs `iptables-legacy -t nat -A POSTROUTING -o eth0 -p tcp -j SNAT
   --to-source 192.168.127.2`, and the same with `-p udp`. It runs each
   program with arguments, never through a shell. ICMP gets no source NAT.
3. With `docker_legacy_iptables`: makes the links `iptables`,
   `iptables-save`, `iptables-restore`, `ip6tables`, `ip6tables-save` and
   `ip6tables-restore` to the `-legacy` programs of the template, in
   `/var/lib/sandpit/docker-bin`. That folder comes first in the `PATH` of
   `dockerd`. The DNS server of `dockerd` for user-defined networks
   (Compose service names) needs these programs on gVisor. The folder is on
   the sandbox disk.
4. With `docker_announce` or `docker_container_ca`: makes the link `runc` to
   `sandpit-init` in the same folder (see [The runc wrapper](#the-runc-wrapper)),
   and empties `/var/lib/sandpit/container-ca`.
5. Makes `/var/run/docker.sock`. `dockerd` starts at the first connection.
   `sandpit-init` also reads `hostconfig.json` and `config.v2.json` of each
   container in the data folder of `dockerd`. When `dockerd` would start one
   of them again by its restart policy, `dockerd` starts after the boot
   steps with no connection, and again when it stops. After 5 short runs in
   sequence, only a connection starts it.

When the template has no `iptables-legacy`, or a step fails, the guest
reports `docker-network` in `limited`. Containers with `--network=host`
still work.

When the template has no `dockerd` or no `iptables-legacy`, `sandpit-init`
watches the program folders with inotify. After an installation, it does the
missing steps. The Docker socket then belongs to the group of the agent
user, because the processes of the sandbox are not in the new group
`docker`. `dockerd` looks for the iptables programs only at its start. Thus,
when `iptables-legacy` comes later and no container runs, `sandpit-init`
stops `dockerd`, which starts again at its next use.

A port forward to a port with no listener waits when `dockerd` is about to
start a container that publishes this port. The wait ends when the port
opens, when `dockerd` sends `READY=1` to `NOTIFY_SOCKET` (it then has
started all the containers), or after 25 seconds.

The source NAT makes the traffic of the containers leave the guest with the
guest address. The gateway, the policy and the policy log treat it as
traffic of the sandbox. The rules are only in the guest kernel.

### The runc wrapper

`dockerd`, the containerd shim and BuildKit run `runc` from the `PATH` of
`dockerd`. There they find `sandpit-init` with the name `runc` (package
`internal/guest/runcwrap`). The wrapper does its work for the command, then
it executes the `runc` of the template with the same arguments. It changes
only the OCI bundle, which the Docker Engine makes again at each start of a
container. An error in the wrapper gives a line in the log of `dockerd`, and
`runc` runs as without the wrapper.

- `create` and `run`, with `docker_container_ca`: the wrapper reads the CA
  bundles in the root file system of the container and in the volumes over
  it. It follows symbolic links as the container does, and never out of the
  root file system. It writes the CA files to
  `/var/lib/sandpit/container-ca/<hash>/`, and adds a read-only bind mount
  at `/dev/.sandpit` and the CA variables to `config.json`. `/dev` is a
  tmpfs, so the mount point does not go into a layer of an image.
- `exec`, with `docker_container_ca`: adds the variables to the process
  file, when the state of the container has the mount.
- `start`, with `docker_announce`: in the network namespace of the
  container, sends an empty UDP datagram to each neighbour: the addresses
  of the sandbox and of the other containers on its networks. The neighbour
  table of the container is empty, so the kernel first sends an ARP request
  to the neighbour. From this request, the netstack of gVisor learns the
  new link address of the container. It ignores the gratuitous ARP requests
  of Docker Engine. Without the datagrams, a connection to a container that
  started again waited for 20 to 30 seconds.

## Guest clock

The clock of a microVM stops while the host sleeps. A guest agent with the
feature `clock` takes the call `clock.set` with the time of the host. The
manager sends it after the guest connects, once each minute, and in 5 seconds
after a jump of the host clock (`internal/sandbox/clock.go`). The guest agent
sets its clock only when the difference is more than one second. On gVisor
the guest uses the clock of the host, so its agent does not have the feature.

## Published ports

A published port forwards a host address and port to a TCP port of the
guest. The data goes over the guest agent channel (`port.forward`), not
through the gateway. This works the same over a Unix socket and over vsock.

Package `portfwd` has no code of a backend:

- `Mapping` is a host address, a host port, a guest port and the protocol
  `tcp`. `Mapping.Validate` gives the normal form: an IP literal (default
  `127.0.0.1`), no zone, an IPv4-mapped address changed to IPv4, ports from
  1 to 65535.
- `ParseSpec` is the only parser of a port spec. The CLI (`port publish`
  and `-p`) and the environment file use it. It gives one `Spec` for each
  port of a range. `Spec.HostPort` 0 means a free host port. `localhost` is
  `127.0.0.1`: the parser never asks a resolver.
- `Registry.ReserveFree` selects and reserves a free host port in one step.
  It tries the number of the guest port first, when that number is 1024 or
  higher. Then it asks the system for a port, at most 32 times. A mapping of
  the same guest port on the same host address wins: the answer is that
  mapping, so a publish that is sent again gives the same port.
- `Mapping.Overlaps`: an unspecified address overlaps its family, and `::`
  also overlaps IPv4 (dual stack).
- The daemon has one `Registry` for the mappings of all sandboxes, running
  and stopped. A host address and port belongs to one sandbox only.
- Each running sandbox has one `Forwarder`. `Open` binds the listener at
  once, so that the caller gets the bind error. Each accepted connection
  gets one guest stream through a `Dialer`.
- Limits: 32 mappings and 256 open connections for each sandbox, and 30 s
  to open a guest stream. There is no idle time limit.
- Errors: `EADDRINUSE` gives a conflict (409). `EACCES` and `EPERM` give
  forbidden (403). `EADDRNOTAVAIL` and `EAFNOSUPPORT` give invalid (400).

A create request can have ports (`CreateRequest.Ports`). The manager checks
them and reserves them before the operation starts, so that a host port in
use fails the create before the pull of the template. The reservation goes
when the create fails. For a sandbox that exists, the create publishes the
ports that are missing.

The sandbox manager keeps `Sandbox.Ports` in `sandbox.json`. A free host
port is in the record as its number, so it stays the same over a restart. A
publish to a running sandbox binds at once. A publish to a stopped sandbox stores the
port, and the next start binds it. A bind failure at a start gives the port
the state `failed`, and the start continues. Stop closes the listeners, a
daemon restart opens them again, and remove releases the addresses. Each
change sends a `port.state` event. A lock of the entry (`portsMu`) orders
the changes, not the operation lock, because a start can hold the
operation lock for minutes.

The forward session is a second `guestproto.Client` for each running
sandbox, with a stream window of 256 KiB
(`guestproto.NewClientWithConfig`). Bulk data and its failures thus stay
away from the calls of the main session. The runtime makes it at the first
use, or at the start when the sandbox has ports.

A forward stream carries data frames and one close-write frame in each
direction, after the Response frame. The close-write frame is the
half-close. A yamux half-close is not used, because yamux resets a
half-closed stream after 5 minutes. A stream that ends with no close-write
frame, an unknown frame or an oversize frame is an abort
(`guestproto.ErrForwardAborted`). An abort resets the TCP connection on the
other side.

The guest agent connects only to `127.0.0.1`, then to `[::1]` on
`ECONNREFUSED` or `EADDRNOTAVAIL`. It never connects to an address that the
guest or the request chooses. The connect timeout is 5 s, and the guest
agent allows at most 1024 forwards.

To keep the sandboxes apart, the gateway refuses a guest connection to the
host address of a published port with the rule ID
`builtin:published-port` (`gateway.Options.PublishedPorts`). An allow rule
cannot open it. The check runs at dial time, after the policy decision, so
`sandpit policy check` does not show it. It uses the port records of all
sandboxes, also of stopped ones. The daemon gives one `portfwd.Registry`
to the manager (`sandbox.Options.PortRegistry`) and to the gateway, through
the small interface `gateway.PortLookup`. This interface avoids an import
cycle.

### Listening ports

The runtime of each sandbox keeps one `port.watch` stream open
(`internal/sandbox/portwatch.go`). The guest agent reads the listening
sockets from `/proc/net/tcp` and `/proc/net/tcp6` and sends the full list
again when it changes, with at most 64 ports. It looks each 2 seconds after
an exec, an attach or data of a session, and each 10 seconds when nothing
occurred for one minute. New activity ends the long wait. When a read of the
tables is slow, it waits at least 100 times the time of the read. It looks
for the program of a socket in `/proc/*/fd` only when a new socket is in the
list, and then waits at least 10 times the time of this lookup. So a sandbox
in which nothing changes has almost no cost. With no open stream, the guest
agent looks at nothing.

In Linux, `/proc/net/tcp` has only the sockets of one network namespace. In
gVisor, it has the sockets of all namespaces, also of the containers. So the
guest agent compares `/proc/PID/ns/net` of the programs of a socket with its
own, and leaves out a port that is only in a container.

The daemon trusts nothing in a list. `guestproto.ReadPortList` limits the
frame to 32 KiB, the list to 64 sorted ports and a program name to 32 bytes
with no control character. The runtime reads at most one list each second.
A bad list ends the stream, and the daemon opens a new one with a backoff of
at most one minute. The runtime keeps the last list for the API
(`Sandbox.Listening`), and sends a `port.listen` event for each port that
opens or closes.

`ListenPort.Agent` marks a port of the process group of the agent session.
The CLI does not show such a port, because it is, for example, the redirect
port of a login, which has its own forward.

With `ports.auto_publish: on`, the runtime publishes each port of a list on
`127.0.0.1` with the same number. The mapping has `Mapping.Auto`. The
runtime removes it when the port leaves the list, and when the sandbox
stops. A daemon that starts drops the auto ports of `sandbox.json`, because
the guest reports the ports again. A publish of the user clears `Auto`. The
runtime has at most 16 auto ports, so that a guest cannot use the 32
mappings of the user. The value `ask` has no effect in the daemon: the CLI
asks at the end of an attach.

A transient mapping is a mapping that the daemon does not save: the
redirect forward of an OAuth login in the guest (see
[OAuth logins](#oauth-logins)). `Registry.ReserveTransient` records it, and
`Forwarder.OpenTransient` binds it. A sandbox can have `MaxTransient` (4)
transient mappings in addition to its 32 mappings. A transient mapping
never joins another mapping, and it does not show in the published ports.
`Registry.Lookup` finds it, so the gateway refuses a guest connection to
it.

A client can also connect to a guest port with no mapping (`GET
/v1/sandboxes/{id}/guest-ports/{port}/connect`, a WebSocket, scope `run`).
`Manager.DialPort` opens one `port.forward` stream for each connection, at
most `MaxPortConns` (128) for each running sandbox. Package `wsstream`
carries the bytes on both sides. An empty binary message is the half-close,
because a WebSocket has none. Only a normal closure after the end of both
directions is a full end. Each other end gives an error to the reader, so a
cut transfer never looks complete. `sandpit port forward` runs a
`portfwd.Forwarder` in the CLI, with `client.DialPort` as its `Dialer`. The
daemon does not know the local port of the client.

## Credential services

### Availability

`agents.Agent.Available()` and `credentials.Service.Available()` decide if
Sandpit supports an entry. An unexported flag in the built-in tables backs
them. A feature package turns on its own entries in
`internal/agents/builtin.go` or `internal/credentials/services.go`. An
unavailable service gets no binding, no guest variable, no TLS decryption
and no injection. Its placeholder still counts as a value that must not
leave the sandbox. All built-in agents and services are available in this
version.

### Order of the request changes

`Values.prepare` changes a request in this order:

1. `findMisuse`: a placeholder or real value to a host outside its binding
   blocks the request. A placeholder of a built-in service for another host
   of the same provider sets `Misuse.SameProvider`. The gateway then writes
   a usual deny record (`builtin:credential-host`) and no alert.
2. `selectOwner`: one owner when two built-in services bind the host.
3. `onlyInjected`: with `credentials.only_injected`, the credentials of the
   guest go away (see [Only injected credentials](#only-injected-credentials)).
4. Header and query injection of the owners.
5. The replacement of custom secret placeholders.
6. `wrapRequestBody`: the misuse check of the body as a stream.
7. SigV4 signing, last, because the signature covers the final body.

### Only injected credentials

With the setting `credentials.only_injected`, a guest cannot use the account
of an attacker at a host that can store data
(`internal/credentials/onlyinjected.go`).

`Injector.HostKeys` puts each host in one of three groups:

| Group | Hosts | What the gateway does |
| --- | --- | --- |
| `KeysInjected` | The model APIs of the built-in services. | Removes the credentials of the guest. Blocks the request when no secret of the sandbox writes a credential. |
| `KeysNotOwn` | The code hosts and the OAuth token hosts. | Removes the credentials of the guest. A request with no credential goes, so that public repositories work. |
| `KeysAny` | All other hosts, and the hosts of `credentials.own_key_hosts`. | Nothing. |

- Only the proxy of the gateway uses `Values.PrepareGuest`, which applies the
  setting. The components of the daemon use `Values.Prepare`: they write
  their own credentials.
- `needsIntercept` decrypts each host that is not in `KeysAny`, also with no
  secret. Else the gateway could not see the credential.
- The injector reads the setting for each request. A change has an effect at
  the next request.
- A login in a sandbox gives the guest an account that you did not select, so
  `internal/oauth` refuses it while the setting is on.

### Refused credentials

`Values.Answered` looks at each response to a request with an injected value.
HTTP 401 marks the secret as refused (`rejected.go`). Some services answer
400 or 403 for a bad key: then the mark needs a known error type or a known
text in the error body. The mark has the SHA-256 digest of the value, never
the value, so a new value removes the mark. The marks are in memory only.

A Git read (`info/refs` for `git-upload-pack`, or `git-upload-pack`) with a
refused token goes one more time with no token (`GitReadRetry`). A write
never does.

### Bedrock and SigV4

The `aws` service binds `bedrock-runtime.<region>.amazonaws.com` and
`bedrock-runtime-fips.<region>.amazonaws.com`. It does not bind the control
plane `bedrock.<region>.amazonaws.com`. The secret is JSON in the
`credential_process` format (`ParseAWSSecret`). The guest gets
`AWS_ACCESS_KEY_ID=AKIASANDPIT<random>` and
`AWS_SECRET_ACCESS_KEY=sandpit-aws-<random>`, and no session token. The
gateway adds the session token.

The gateway removes the auth headers and the query-auth parameters of the
guest, and signs the request again with the real key. The region comes only
from the host name, and the signing name is `bedrock`. The signed headers
are `content-type` (when the request has one), `host`, `x-amz-date` and
`x-amz-security-token` (when the key has a session token). The
path is escaped twice (the rule for services other than S3). The signer
reads the whole body: at most 32 MiB for one request and 128 MiB for one
sandbox at a time, else 413. An event stream body gets 501, because Bedrock
bidirectional streaming is not supported.

`internal/credentials/testdata/sigv4/gen_vectors.py` makes the Bedrock test
vectors with botocore. Run it by hand, and commit the JSON files.

### Custom secrets

A custom secret is a value of the user for one or more hosts. Its definition
(`credentials.Custom`: scope, name, hosts, places, variables, prefix) is in
`custom-secrets.json` with no value. The value stays in the secret store.
One `CustomStore` serves the gateway, the sandbox manager and the API, so
that a change has an effect at once. `EnsureCustom` gives a sandbox a
binding for each custom secret at create, at start and after a change of a
custom secret.

For a TLS request to a host of the secret, the proxy replaces the placeholder
in the places of the definition (`InjectReplace`). The places are the header
values (also in decoded Basic credentials), the query and the body. The
default is only the header values. When the placeholder is only in another
place, the proxy blocks the request (`PlaceError`, the rule
`builtin:credential-place`). A definition with no `places` comes from an older
version, and has all three places. It does not change the path, the header
names, the trailers or a compressed body. A body of known length up to 1 MiB is read
into memory and keeps an exact `Content-Length`; these bodies count against
32 MiB for each sandbox. A larger body is changed as a stream.

### Copilot, Kiro and owner selection

The `copilot` service binds `api.github.com`, `**.githubcopilot.com` and
`copilot-proxy.githubusercontent.com`. The `kiro` service binds the `q`,
`runtime` and `management` hosts of `us-east-1` and `eu-central-1`. Both
use bearer injection.

`github` and `copilot` both bind `api.github.com`. `selectOwner` then picks
one owner:

1. The first binding whose placeholder is in one of its owned headers (also
   in decoded Basic credentials) or in the query parameter of its rule.
2. Else, the first binding with a secret.

A binding that its placeholder selects never gets the secret of the other
binding, also when it has no secret of its own. Custom secret owners always
stay, because each one replaces only its own placeholder.

### Session tokens

Cursor CLI sends its API key only one time, to an exchange endpoint that
gives session tokens. A service with such an endpoint has a `Session`
(`SessionExchange`), and its rule has the kind `InjectSession`. The code is
in `internal/credentials/session.go`.

1. Only a `POST` to exactly the exchange path gets the API key. The proxy
   compares the path with no cleaning, so another endpoint never gets the
   key.
2. `sealResponse` makes a new answer. It has only the fields of
   `SessionExchange.Tokens`, with a placeholder in each one. An answer that
   the proxy cannot read, or that has more than 64 KiB, becomes the status
   502, because it can hold a token.
3. `openSession` reads the placeholder in the `Authorization` header of
   another request, and the proxy writes the real token. Another
   `Authorization` header stays as it is.
4. A request whose last path segment has a text of
   `SessionExchange.Blocked` gets the status 403. Its answer would give a
   real credential to the guest.

The placeholder holds the token, sealed with AES-256-GCM. The key comes from
the API key (HKDF-SHA-256), and the guest does not have the API key. So the
daemon keeps no state: a placeholder works after a restart, and it stops
to work when the API key changes. For a JSON Web Token, only the signature is
sealed. The header and the claims stay readable, because the agent reads the
expiry time. The proxy also looks for the real token and its signature in
the answers, as it does for an API key.

### Services with only the API key

`agents.Agent.KeyOnly` lists the services whose OAuth login the agent cannot
use. The Antigravity CLI is the only one: it has its own Google login, with
another OAuth client than Gemini CLI. `credentials.Sandbox.SetKeyOnly` sets
`Binding.KeyOnly` at create and at start. For such a binding:

- The sandbox gets no value of an OAuth login, and `POST /v1/sandboxes` adds
  a warning.
- The gateway does not change a request to the login and token hosts of the
  OAuth provider. A login that the agent makes itself then works, and it
  never gets the token of the host.
- The `BROWSER` shim does not start a login on the host for the service.

## SSH agent forwarding

Package `sshagent` is the filter agent. Package `approvals` imports it for
the `Confirmer` adapter, and `sshagent` never imports `approvals`.

- `Discover` finds the agent socket of the host user: the `ssh_agent.socket`
  setting, else a fixed list (systemd, GNOME Keyring, GnuPG, 1Password,
  Bitwarden, and `launchctl getenv SSH_AUTH_SOCK` on macOS). The daemon
  never reads `SSH_AUTH_SOCK` from its own environment.
- At each connection, the socket must belong to the daemon user, its folder
  must not be writable by the group or other users, and the peer process
  must run as the daemon user or root (`SO_PEERCRED`).
- A `Filter` wraps one connection to the host agent. The guest sees only
  the selected keys. A sign request for a selected key goes to the host
  agent after the `Confirmer`. Add, remove, lock, smartcard and protocol 1
  requests get `SSH_AGENT_FAILURE`. Only the extension
  `session-bind@openssh.com` passes, after the filter checks its host key
  signature. A guest message over 256 KiB closes the connection.
- `Grants` keeps the `sandbox` answers for each key fingerprint.

The daemon side (`internal/sandbox/sshagent.go`):

1. The SSH agent settings are fixed at create. Forwarding needs at least
   one key, and `confirm` defaults to true.
2. The guest gets `Config.SSHAgent`. The guest agent then makes
   `/run/sandpit-ssh` (mode 0700) and `agent.sock` (mode 0600) for the agent
   user. At most 8 guest connections wait in its queue.
3. The `sshLoop` of the runtime keeps one `ssh-agent.accept` call open. The
   guest agent answers OK at once. When a guest program connects, it
   writes one `SSHAgentConn` frame (PID, command and user from
   `SO_PEERCRED`). Then the stream carries the raw bytes of the SSH agent
   protocol. The daemon writes nothing on the stream before it reads that
   frame.
4. For each guest connection, the daemon connects to the host agent again,
   and serves the guest with a new `Filter`. It serves at most 8 guest
   connections at the same time.
5. The `Confirmer` is `approvals.Manager.SignConfirmer(name)`. A signature
   approval has the kind `ssh-sign`. It is never joined with another
   request, and it counts in the limit of 5 waiting approvals for each
   sandbox. The scopes are `once` and `sandbox`; `always` is not valid, and
   no policy rule is added. A timeout is a deny. `AskSignature` does not
   read the `approvals.enabled` setting: the `confirm` setting of the
   sandbox decides if the daemon asks. `SSHSign.ServerHostKeyVerified` is
   not in the API or in the event data. Only the warning text of the
   approval shows it.
6. One `Grants` belongs to each runtime, so a `sandbox` answer stays in
   memory until the sandbox stops. The end of the runtime cancels the
   context of each `Filter`.
7. Each sign request sends an `ssh.signature` event with the keys
   `sandbox`, `fingerprint`, `comment`, `purpose`, `decision` and `scope`.
   No event, log or error contains the data to sign or the signature.

`GET /v1/system/info` has `ssh_agent` with the result of `sshagent.Probe`
(a timeout of 2 s). There is no separate SSH agent endpoint.

## File event replay

gVisor and virtio-fs give a guest program no inotify event when a host
program changes a file in a mount. Thus the daemon watches the host folders
and the guest agent replays the events. The pipeline:

1. `fsevents.Source`: one inotify instance for the daemon on Linux,
   because the host default of `fs.inotify.max_user_instances` is 128. On
   macOS, one FSEvents stream for each watch (see below).
2. `fsevents.Watch` for each sandbox: 50 ms coalescing, one event for each
   path in a batch, at most 4096 waiting paths, then one `overflow` event.
   When 128 events or more wait, the time doubles, up to 1 s. 1024 waiting
   events end the wait. Fewer events set the time back. A batch has at most
   256 events, so that the guest needs less than 2 s for it.
3. The `fsLoop` of the runtime calls `Watch.Replayed` before it writes a
   batch, and `Watch.Acked` after the ack. For 2 s after each call, the watch
   then drops a host `IN_ATTRIB` on each replayed path and its parent folder
   (the echo of the replay).
4. `guestproto.WriteFSBatch` writes the batch on one `fs.events` stream.
5. The guest replays the batch and writes one `FSAck`. The daemon reads it
   with `guestproto.ReadFSAck`. The ack is untrusted guest data.
6. Before each batch, the guest agent looks in `/proc/*/fd` for an inotify or
   fanotify instance (`fswatchers.go`). With none, it does no operation on the
   files. It still looks up the names of FUSE roots again. In a Linux guest, it
   also reads the watches in `fdinfo`, and an instance with no watch on the
   device of a root does not count. gVisor does not show the watches. A found
   instance counts for 5 s.
7. While a program watches files, the guest agent has an inotify instance of its
   own on the folders of the roots (`fsseen.go`), at most 1024 folders. For each
   event of the guest, it keeps the state of the path: the inode, the mode, the
   size and the times. When a host event comes and the path still has this
   state, the change came from the guest, and there is no replay. The state after
   a replay counts too, so a late echo makes no loop. An event for the attributes
   does not cover a host event for the data. A missing or different state gives
   a replay.

A 30 s deadline covers the write of a batch and the read of its ack. A
failed stream opens again with a backoff of 0.2 s to 30 s. A confirmed
batch and the end of the guest connection set the backoff back to 0.2 s.
The watch and the batch that the guest did not confirm stay.

The replay runs in direct mode, and in review mode on a microVM backend
(see below). In review mode on the gVisor backend, the daemon watches the
workspace too, but it asks the helper for a refresh of the overlay.
`file_events.enabled` must be on at the start of the sandbox. For the
replay, the guest agent must list `fs-events`. In direct mode, the roots are the folder mounts that the guest can write, in the order of
`Sandbox.Mounts` (the workspace first), at most 256. Each root excludes the
shadow folders and the guest paths of the other mounts under it. The
watcher does not watch `.git/objects`. A sandbox keeps the
`file_events` settings of its start in `sandbox.json`.

No link can move a watch out of a root. The watcher opens each folder in its
parent with `O_DIRECTORY|O_NOFOLLOW`. It gives `/proc/self/fd/N` to inotify
with `IN_ONLYDIR` and without `IN_DONT_FOLLOW`: with `IN_DONT_FOLLOW`, the
kernel watches the `/proc` link itself.

The guest replay changes no content, mode or modification time. For a file
it opens the file, changes the mode to the same mode with `fchmod`, and
closes the file. The guest kernel then sends `IN_OPEN`, `IN_ATTRIB` and
`IN_CLOSE_WRITE` (or `IN_CLOSE_NOWRITE`) to the guest program. The replay
opens a program (an execute bit, and `#!` or the ELF magic number at the
start) only for reading, because the kernel cannot start a file that is open
for writing (`ETXTBSY`). For a folder
it changes the mode of the folder or of its parent. The replay does not use
`fallocate`, because that changes the host file and makes an echo loop. It
works in one `os.Root` for each root. It skips links, paths that are not
`filepath.IsLocal`, missing paths, read-only mounts (`EROFS`) and
running programs that have no such start (`ETXTBSY`).

In a microVM, the guest kernel keeps the inode of a name in a virtio-fs
share for 5 s (the entry time of libkrun, which has no setting). After a
rename over a file, the name leads to the old file for this time. So on a
FUSE root, the replay first makes the kernel look up the name again. It
calls `linkat` with `/proc/version` as the source and the name as the
target. The kernel looks up the target of a link with no use of its cache,
and then the call always fails, because the target exists or is on another
file system. The host gets only the lookup. The attribute time is 0
(`KRUN_SEMANTICS_LINUX_SIMPLIFIED`), so a host write needs no replay.

In review mode on a microVM backend, the root is the lower layer of the
overlay, `guestproto.ReviewLowerDir`. The guest gets no inotify event.
overlayfs keeps the inode of each lower name, and also each name that it did
not find, with no time limit. After a batch with a create, a rename, a
remove or an overflow, the replay thus remounts the overlay with the same
options. After an overflow, it also remounts the lower layer, because it
does not know which names changed. A remount drops all names that no
program uses. A program can use a name during the remount, for example to
read the file. So the replay does the remount one more time, 2 s after the
last such batch.

In review mode on the gVisor backend, the host kernel has the overlay, with
the same problem: the guest sees the old file. The guest agent gets no
events. After such a batch, the daemon sends the control request
`review-refresh` to the helper. It also sends one when the watch starts, and
one 2 s after the last such batch, because a name that the guest uses during the
refresh stays. A helper that refuses the request gets no more requests from
this runtime.

Two parts are necessary:

- The kernel must drop the names of the overlay. A reconfiguration of the
  overlay with no new option does this. It changes no option and no mount
  flag, and the open files, the whiteouts and the upper layer stay. The jail
  of the helper does not allow it: Landlock refuses each remount. So before
  its jail, the helper opens a configuration context of the overlay with
  `fspick`, and starts the refresher, `sandpit-vmm review-refresh`, with this
  context and two pipes. The refresher keeps only `CAP_SYS_ADMIN`. Its
  seccomp filter allows the calls of the Go runtime, `read`, `write`, and
  `fsconfig` only with `FSCONFIG_CMD_RECONFIGURE` on the context. It cannot
  open files, mount, or start a process, and it gets only one byte for each
  refresh. It has no Landlock rules, because Landlock would refuse the
  reconfiguration. It stops with the helper. Rootless, it is root only in the
  user namespace of the sandbox, which owns the overlay.
- runsc must not hold the names. It keeps up to 1000 files of each mount open
  after their last use, and a file that is open keeps its name in the
  overlay. With the mount option `dcache=0`, runsc closes a file after its
  last use. The cost is a new lookup on the host for each use: a repeated
  `stat` takes about twice the time, and a read of many files about the same
  time as before.

gVisor keeps its host file open and can close it much later. Thus the host
watcher uses `IN_MODIFY`, not `IN_CLOSE_WRITE`, to find writes.

On macOS, the source (`fsevents_darwin.go`) needs cgo. A `sandpitd` built
with `CGO_ENABLED=0` gets `ErrUnsupported`, and its sandboxes get no
replay. Each watch has one FSEvents stream for all its roots and their
subfolders, so the watch cap does not apply and `file-events` is never
limited. The stream gives absolute paths and merged flags:

- The source uses a path only under a prefix of a root: the path of the
  open root (`F_GETPATH`), its path with no links, and the path of the
  options. Each prefix must name the open root.
- The flags of a path can also tell older changes. Thus the source looks
  at the path through the `os.Root` of the root: a missing path gives
  `remove`, else the flags give the kind.
- A folder that comes later gives a `create` for each entry under it, at
  most `MaxPending`.
- Lost events, a changed root, and a mount or unmount in a root give
  `overflow`.
- An event with changed metadata in the echo window is an echo when the
  modification time of the path is not after the `Replayed` call. On a
  file system with one-second times (HFS+), a host write in the same
  second as a replay can look like an echo.

The mapping of the stream events has no cgo, so its tests and
`FuzzStreamEvent` also run on Linux.

## Workspace guards

Three parts look for code that a sandbox leaves for the host:

- `workspace.GitGuard` watches the hooks and the config of each Git directory
  that the sandbox can write.
- `workspace.ScanHostFiles` and `CompareHostFile` compare the other files that
  run programs on the host (`hostRules` in `hostrun.go`). The manager takes a
  baseline at the start of the sandbox (`hostfiles.json`), and compares at the
  end of an agent session, at a stop and at `POST .../guard/check`. There is no
  watcher: a scan reads only the names of the rules in the top folder of each
  writable mount, at most 512 files. It keeps at most 256 KiB of each file and
  8 MiB of all.
- `guardstore.Store` keeps the alerts and the copies in the state folder. It is
  not in the data folder of the sandbox, so a removal of the sandbox does not
  delete a hook of the user.

Rules:

- The guard first renames a hook to `sandpit-quarantine-<name>-<time>` in the
  Git directory, then gives the content to `GuardConfig.Keep`, and removes the
  renamed file only when `Keep` has the copy. A stop of the daemon between two
  steps leaves the file under the new name.
- The search compares names as the file system does. When a folder has no `.git`,
  but an entry that differs only in the letter case or that has a character
  outside ASCII, `gitEntry` asks the file system for `.git`. It does the same for
  `HEAD`, `objects` and `refs` of a bare repository. The guard opens all other
  names through the file system, and compares the names of file events with no
  regard to the letter case.
- The guard edits a config file only with `editGitConfig`. It reads its own
  result again, and gives up when a variable is not as it must be. It writes a
  temporary file and renames it.
- A dangerous value never stays because of the limits of the store or of the
  guard. When `Keep` fails, the value goes to a `sandpit-quarantine-config-…`
  file. When the guard cannot read or edit the file, it renames the file and
  writes the content of its last check. After an error it does not note the file
  as checked, so it tries again at each check. The alert for the error goes out
  one time, and `Verified` is false.
- The baseline of a session (`gitguard.json`) has the content of the config
  files (at most 1 MiB for each file, and 8 MiB for all), so that the guard can
  do the same after an outage of the daemon.
- When the store has no room, the manager puts the alert into the warnings of the
  sandbox (`noteUnkept`), with a limit. `guard/check` returns it one time with
  no ID.
- A restore first tells each guard of a running sandbox (`Trust`) and each
  saved baseline that the hook or the value is good. `Hold` stops the guards
  while the manager writes the file.
- The same change again counts up the alert, and makes no new one. An event
  for the stream goes out each time.
- `guard/check` marks the alerts that it returns as seen. So `run`, `attach`
  and `stop` tell each alert one time.

## Files of guest root

On gVisor with no root, a file of guest root has a subordinate ID on the host.
`sandpit-vmm give-back` runs in the outer user namespace, where the user is ID 0
and can change the owner of each file with a mapped ID (package `ownership`):

- The walk opens each entry relative to its folder, with `openat2` and
  `RESOLVE_BENEATH` and `RESOLVE_NO_XDEV`. It reads the owner from the open
  entry and changes the owner of the open entry (`fchownat` with
  `AT_EMPTY_PATH`). So a running sandbox cannot make it change another file. A
  symbolic link gets a new owner itself, and the walk never follows it.
- The kernel removes the set-user-ID and set-group-ID bits of a file at a change
  of the owner.
- The kernel shows an ID with no mapping as 65534, and refuses a change of it.
  The walk skips such a file.
- The driver implements `backend.OwnerFixer` with this command. The manager calls
  it after a stop, after a sandbox ended by itself, and before a remove. It
  selects only the ID of guest root, and only files whose time of birth is not
  before the creation of the first sandbox with the folder. The subordinate
  range is not only for Sandpit: rootless Podman uses it too.
- A walk at a stop ends after 15 seconds, and a walk before a remove after 30
  seconds. The remove of a worktree takes all IDs, because the folder goes.
- `sandpit fix-ownership` runs the same command with no daemon. Both use package
  `nsexec` to start `sandpit-vmm` in the namespace.

## Shadows

A shadow is a mount of `shadow/<n>` over a path in the workspace. It is a
folder or a file (`backend.Shadow.File`). `resolveShadows` in
`internal/sandbox/shadow.go` finds the type at the create, and the state file
keeps it (`shadow_files`). A pattern such as `.env*` becomes paths at the
create (`addMatches`), after a new worktree has its files. The state file has
only the paths.

An update adds and removes shadows in the same way (`newShadows` in
`internal/sandbox/update.go`). Each path keeps its number `<n>`
(`shadow_dirs`), also when the shadow goes, so its data comes back with the
shadow. When the type of the path changed, the shadow gets a new number, and
the old data stays on the disk with no path. The new mounts apply at the next
start.

The Linux kernel removes a mount when a program in another mount namespace
deletes its mount point, or renames another file over it. Many editors save a
file in this way. Then the sandbox would see the file of the host. So a
keeper (`internal/cover`) looks at each path and mounts the shadow again when
another file or folder is there. It never makes a path that the host deleted,
and it follows no symbolic link. For each shadow, it holds a copy of the
mount that is not in the mount tree (`open_tree`), and puts it on the new
file with `move_mount`.

On gVisor, the keeper is the process `sandpit-vmm shadow-keep`:

1. The helper binds each mount that has a shadow in it at `stage/<i>` of the
   data folder and shares this mount. The stage is not in the runtime
   folder, because the jail of the helper keeps the access to that folder.
2. The helper starts the keeper. The keeper mounts all shadows on the stages,
   drops its capabilities but `CAP_SYS_ADMIN` and `CAP_DAC_READ_SEARCH`, and
   loads a seccomp filter with no sockets and no processes. When a shadow
   file cannot cover its path, the start of the sandbox fails.
3. runsc binds the stage at the path of the workspace. The mounts in the
   namespace of the gofer are slaves of the stage, so each new mount on the
   stage comes to them. runsc also binds each shadow at its own path. This
   second mount makes gVisor refuse to delete or replace the path (`EBUSY`).
   Without it, a rename in the sandbox would replace the file of the host.
4. The keeper waits for an inotify event of a folder on a path, or for a
   change of its mount tree (`/proc/self/mountinfo`), and looks again.

In review mode, the merged view needs no keeper on gVisor: an overlay keeps a
file while a mount is on it, also when the host replaces the lower file.

In a microVM, the keeper is in the guest agent
(`internal/guest/agent/shadowkeep_linux.go`). virtio-fs gives no event for a
change of the host. The kernel finds the new file only at the first look-up
after the lifetime of the name (5 s in libkrun), and then removes the mount.
So the keeper asks for each name one time each second. A look-up with
`LOOKUP_EXCL` always goes to the host and starts the lifetime again, so the
keeper is the first to see the new file. In review mode, the overlay keeps the
old name, and each access gives `ESTALE`. The keeper then removes its mount,
drops the names of the overlay with a remount, and mounts the shadow again.

There is a short time between the change of the host and the new mount. See
[Shadow files](../workspaces.md#shadow-files) for the limits that the user
must know.

## Clone mode

In clone mode, the guest works on its own clone, and the host repository
stays read-only for the guest:

1. The workspace must be the top folder of a Git repository: a normal
   repository, or a linked worktree. It must not be in `/tmp` or `/run`,
   which have a tmpfs in the guest. Shadow folders and `--worktree` are
   refused.
2. The guest gets the workspace read-only at `/run/sandbox/source`. For a
   linked worktree, it also gets the main Git folder read-only at its own
   path. The Git guard does not watch these folders.
3. The create adds the remote `sandpit-<name>` with the URL
   `sandpit::<name>` to the host repository: `git remote add --no-tags`
   (`workspace.AddRemote`). A remote with that name and another URL gives a
   conflict. After the daemon changes the config of a host repository, the
   Git guards of the running sandboxes take the sums of that config again.
4. The first start runs `git clone` in the guest as the agent user, from
   `/run/sandbox/source` to the workspace path on the sandbox disk, before
   the agent starts (at most 10 minutes). Then `clone.ready` is true. A
   failed clone gives the state `error`. A stop during the clone gives the
   state `stopped`, and the next start tries again.
5. Between the clone and `clone.ready`, `setupClone` adds the remote `origin`
   and the files that Git does not give (see below). It can run two times,
   because the daemon can stop in it.
6. Remove removes the remote only when its URL is still `sandpit::<name>`
   (`workspace.RemoveRemote`). A remote that the user changed stays. The
   branches `refs/remotes/sandpit-<name>/*` with commits that no other ref
   has stay too. A create with the same name moves them to
   `sandpit-<name>_<N>` (`workspace.KeepRemoteRefs`).

The commits of the agent are only on the sandbox disk. The manager checks the
clone at a stop, before a forced remove of a running sandbox, and at
`POST /v1/sandboxes/{id}/clone/check`, which the CLI calls after an attach
(`internal/sandbox/clonesync.go`):

1. A shell script in the guest gives the branches, the HEAD, the tags, the
   number of new commits, the number of stash entries and the entries of
   `git status`. The manager parses this answer with limits (`probeParser`).
2. When the clone has a tag that the host does not have, a second script gives
   the commits that no branch, no remote and no commit of the host has
   (`internal/sandbox/clonetags.go`). Such a tag, and a detached HEAD, get the
   name of an extra branch: `tags/<tag>` and `detached-HEAD`.
3. When the host lacks a commit and `clone.auto_fetch` is on, and the sandbox is
   not an attempt of a task that runs (`Manager.SetCloneHold`), one more script
   writes a bundle into the Git folder of the clone. The script waits for a
   line on stdin, because the guest drops the output of a command that nobody
   reads. The bundle goes through a file and not through stdout, because an
   exec stream has no back pressure.
4. The manager reads the bundle header (`workspace.ReadBundle`), and gives
   the pack, at most 1 GiB, to `git unpack-objects --strict` when it is
   small, else to `git index-pack --strict --fix-thin`.
5. The manager checks that the new commits are complete, and writes
   `refs/remotes/sandpit-<name>/*` with `git update-ref`.
6. The manager counts the commits that no ref of the host has
   (`unfetched_commits`) and the commits that only the refs of the remote
   have (`unmerged_commits`), and writes the numbers to `sandbox.json`.

The agent can change the config of a host repository that another sandbox has
in direct mode, so the manager does not trust the config. The commands on
objects run with a private Git directory that has only the plain keys of the
config (`workspace.ObjectStore`). A check that fails never stops the stop or
the remove: `clone.unchecked` stays true, and the remove gives a warning. Get
and List count the commits on the host again when the refs changed
(`workspace.RefsFingerprint`), so a merge changes the numbers at once.

The remote `origin` (`internal/sandbox/cloneorigin.go`) has the URL of the
host's `origin`, after `workspace.PublicRemoteURL` removed the credentials,
the query and the fragment. A path of the host, a `file` URL and the URL of a
remote helper give no `origin`. A script in the guest writes the config, gets
the refs `refs/remotes/origin/*` from `/run/sandbox/source`, and sets
`remote.pushDefault` and the upstream of the branch. An `origin` that does not
work gives a warning, and the sandbox starts.

The files that Git does not give (`internal/sandbox/includes.go` and
`internal/workspace/hostfiles.go`) go to a clone and to a new worktree:

- `git status` and `git ls-files` find them, with a private Git directory, so
  no filter, hook or monitor of the repository runs. Git reads the index of
  the repository and does not write it. `.worktreeinclude`
  selects only ignored files. `--include` selects files that Git does not
  track. `--include-uncommitted` adds the changed files and the new files, and
  deletes the deleted ones.
- `workspace.FileSet` reads and writes the files through `os.Root`, with a
  limit for the number and the size. It skips a link that leads out of the
  repository. For a clone, the files go as a tar stream to `OpFilesPut`.
- With no `--include-uncommitted`, a clone gets a warning with the names of the
  files that are not committed.
- After the copy into a clone, a script in the guest keeps an index of all files
  in `.git/sandpit-copied`, and the list of the files that differ from the commit
  in `.git/sandpit-copied.list`. A later check compares the files with this
  index, and does not count a file of the list that did not change.

A diff of a clone (`internal/sandbox/clonediff.go`) runs one script in the
guest. The base is the merge base of the `HEAD` of the clone and the refs of
the host, but not the refs of `sandpit-<name>`. The script copies the index of
the agent, adds the new files with `git add --intent-to-add`, and writes the
output of `git diff` to a file in the Git folder of the clone. The manager reads
the file with a size limit, and parses the list with `review.ParseGitDiff`. For
a stopped sandbox, git on the host compares the commits of the last check
(`workspace.ObjectStore.Diff`).

`git-remote-sandpit` is the `sandpit` binary with another program name
(`cli.IsGitRemoteHelper`). It connects only to `git-upload-pack`. It refuses
push and `git archive --remote`. For a stopped sandbox whose commits are all
on the host, it answers `fallback` to `connect`, and then gives the branches
of the last check with the `list` command. The objects are in the repository
already. For a fetch from a running sandbox, it checks with
`GET /v1/sandboxes/NAME` that the sandbox is in clone mode, runs and has a
ready clone. Then it runs `git upload-pack --strict --timeout=600
<clone.path>/.git` through the exec API, as the agent user and with no TTY.
`--strict` needs the Git folder, so the clone must be a normal clone, not a
bare clone. The helper passes `GIT_PROTOCOL` only for `version=0`, `1` or
`2`. It removes escape sequences and control characters from the guest
stderr and from the pkt-lines of upload-pack that are not pack data.

Sandpit does not set `protocol.sandpit.allow`. Git then allows the
`sandpit::` transport only for commands that the user runs, so a
`.gitmodules` URL cannot use it. The Git guard reports `remote.<name>.vcs`
as a dangerous config key, because it selects a remote helper.

## The check at a stop

In clone mode and in review mode, the work of the agent is only on the sandbox
disk until the user takes it. Before each stop and before a forced remove, the
manager counts this work (`internal/sandbox/stopcheck.go`):

1. The state changes to `stopping`, and the manager sends `quiesce` with the
   timeout of the stop. The guest agent sends SIGTERM to all processes, waits,
   and then sends SIGKILL. After that, it starts only the scripts of the daemon
   whose exec ID starts with `sandpit-clone-`.
2. The manager checks the clone, or lists the upper layer. No process can make
   a commit or write a file after this count.
3. The manager stops the guest.

The count is not the last word in these cases: the guest agent is older and has
no `quiesce`, a process did not end, the count did not work, or the stop has the
timeout 0. Then `clone.unchecked` or `review.unchecked` stays true, and a remove
asks also when it knows no lost work. A start sets the field to true.

## Worktrees

`workspace.CreateWorktree` makes the worktree of `--worktree` in
`<main work tree>.worktrees/<branch>`, also when the workspace is a linked
worktree. When a later step of the create fails, `Worktree.Undo` removes the
worktree and the branch that the create made. The state file has the main work
tree, the branch and whether Sandpit made the branch (`WorktreeState`).

`RemoveWithWorktree` removes the sandbox and then its worktree. The agent can
write to the worktree until the stop, so the manager checks it two times:
before the remove, so that a refusal keeps the sandbox, and after it. The check
(`workspace.InspectWorktree`) refuses files that are not committed, commits
that only the branch of the worktree or its detached `HEAD` has, submodules and
a locked worktree. It also looks for Git repositories in the ignored folders, and
refuses one with commits that no remote of it has. The manager refuses a folder that another sandbox mounts. A
worktree that stays after the remove gives a warning in the operation.

## Agent files

The daemon gives the guest agent files for the home folder of the agent
user (`guestproto.AgentFile`): in `Config.Files` at each start, and with
`agent.files` while the sandbox runs. The guest agent merges each file, so
that the values of the user stay. Package `agents` makes the files, and
`startFiles` puts them together:

1. The files of an OAuth login (`agents.OAuth`). An object value has the
   marker `sandpit_placeholders`. A value with no marker belongs to the
   user, and then the file stays.
2. The MCP gateway entry (`agents.MCPAdapter`), or a file that removes it.
3. The answers to the first questions of the agent (`agents.Setup`), when
   the setting `agent_setup` is on for the agent.

The fields of a file tell how the guest agent merges it:

- `rule: defaults` writes only the values that the file does not have. It
  merges the objects of a JSON file at each depth, adds missing items to an
  array, and adds missing tables to a TOML file. An item stays out of an array
  when another array of the same object has it: Claude Code keeps the
  approved and the rejected API keys in two such arrays.
- `rule: create` writes the file only when it does not exist. The guest agent
  does not read the old file, so the file can be YAML.
- `owned` holds text values that Sandpit wrote before, for example the
  placeholder of the API key. The guest agent replaces such a value.

An older guest agent ignores `rule`, so a driver plug-in gets these files
only after the guest agent reports `agent-files-3`. A file of the user can
have at most 4 MiB, because Claude Code keeps its own data in
`~/.claude.json`.

The versions of the agents that Sandpit tests are in the comments of
`internal/agents/setup.go`. A new version of an agent can have a new
question. Then the user sees this question and answers it.

## Configuration of the user for the agent

With the setting `agent_config`, or with `agent_config` of a create, a
sandbox gets the user's own instructions, skills and commands for its agent:

1. `agents.UserConfig` is the fixed list of these files for each agent. The
   table in [Agents](../agents.md#the-files-that-a-sandbox-gets) has the same
   files.
2. At each start, package `agentconfig` copies the files of the list from
   the home folder of the user of the daemon to the folder `agent-config` of
   the sandbox. It reads the files through `os.Root`, with limits, and it
   gives a note for each item that stays out.
3. The guest sees the folder read-only at `/run/sandpit-config`
   (`guestproto.AgentConfigDir`).
4. The guest agent applies `Config.AgentConfig` before the agent starts. It
   puts the instructions between two marker lines in the instruction file of
   the agent, and makes a link for each skill and each file. It does not
   touch an item that the sandbox has already, or a file in the workspace or
   in a mount.

The guest agent gets the list of the folders also with the setting off, so
that it removes the section and the links of an earlier start. A template
save leaves them out. An error never stops the start: the sandbox gets a
warning that starts with "Your configuration of the agent:". The CLI shows
each of these warnings one time.

## The personal setup

With the key `personal` of the settings, each new sandbox gets the dotfiles,
the packages, the shell, the Git identity and the variables of the user
(`internal/sandbox/personal.go`, package `personal`):

1. A create finds the image that gets the setup: the base image of the
   official agent template, or the template of the user.
2. The key of the setup is a hash of the scripts, the packages, the shell,
   the install command, the files or the commit of the dotfiles, the digest of
   the image and the agent user. When the template store has an image with
   this key, the create uses it.
3. Else the daemon makes a setup sandbox (`Sandbox.Setup`): a mountless
   sandbox with the network policy of a usual sandbox and no hooks. It copies
   the dotfiles, runs the scripts, and saves the result as a layer
   (`sandpit.invalid/personal/<name>`). The labels have only hashes. Then it
   removes the setup sandbox, and the older images for the same base image and
   user.
4. The agent layer goes on top of the image, as on a base image of the user.
   So a new version of an agent needs no new setup.

An error gives a warning, and the create goes on without the image. After a
crash, the daemon removes the setup sandbox at its next start. The Git
identity and the variables are not in the image: they apply at each start.
Sandboxes with a workload kit, helper sandboxes, setup sandboxes and
sandboxes with `Sandbox.NoPersonal` get nothing.

## New credentials in running sandboxes

A process gets its variables at its start, and an agent reads its credential
files at its start. So a new value of a secret needs nothing in the guest,
but a new secret does. After each change of a secret, the API server calls
`Manager.PushCredential`. The manager finds the running sandboxes that use
the secret, and does these steps for each of them:

1. It makes a binding for a new custom secret (`EnsureCustom`), and gives the
   bindings to the gateway (`gateway.Sandbox.SetCreds`). A connection that is
   open keeps its bindings until it ends.
2. It sends the credential variables with `agent.env`. The guest agent
   changes the environment of the sessions that start later. The variables of
   the user (`--env`) win, as at a start. When the store or a helper gives an
   error, the daemon does not take a variable away.
3. It sends the credential files of the agent with `agent.files`, when the
   secret belongs to the login adapter of the agent.

The result for each sandbox tells what the user must do: `none`, `agent` (the
agent session runs since before the change) or `sandbox` (an older guest
agent with no `agent-env`, or a sandbox that did not answer). A secret `PUT`
waits at most 10 seconds for the sandboxes. The work then goes on in the
background for at most 2 minutes. The files and the variables hold only
placeholders, as at a start.

## Official agent templates

The project publishes only the base images. The daemon makes each official
agent template on the host at its first use: a create
(`POST /v1/sandboxes`) or a pull of the official name
(`POST /v1/templates/pull`, the call of `sandpit template build
--official`). So the CLI, the desktop app and the SDKs get the same
function. `SystemInfo.features` has `official-templates`, so that a client
can find an old daemon.

### Names

- The name is `sandpit.invalid/<template>:<12 hex digits>`
  (package `officialtemplates` in `templates/`). The tag is the start of a
  SHA-256 over a version string, the template name, the normalised base
  image reference, the pinned digests of the base template, the `Layer`
  values of the template for all platforms, the bake file and each file of
  the template folder but `README.md`. The digest of a base image with no pin
  is not an input. A Sandpit version that changes an input thus gives a new
  name, and the next use makes the template again.
- The host `sandpit.invalid` never resolves (RFC 6761), and the daemon
  never pulls an official name. The daemon makes only the names of its own
  version, for the base images of `baseImages`: its `templates.base_image`
  and the base templates. A create with another official name that the store
  does not have gives `not_found` with a hint (`officialStale`).

### The base templates

`templates/base/Dockerfile` has one stage for each base template: `slim`,
`docker` and `full`. Each stage starts from the one before it, so the images
share their lower layers. `docker-bake.hcl` has a target for each stage, and
`templates/base/publish.hcl` adds the tags, the attestations and the zstd
compression of the published images.

- `Bases`, `LookupBase` and `BaseByRef` in `templates/base.go` give the short
  names and the references. The reference of `full` is the variable
  `defaultBaseImage`. The other ones add `-slim` and `-docker` to its tag.
- `DefaultBase` in `templates/base.go` is the default, `docker`, so that each
  sandbox has a Docker Engine with no option. The agent Dockerfiles and
  `docker-bake.hcl` name the same base template, and a test compares them.
  `BuilderImage` gives the template of the builder sandbox. It is the base
  image of the settings, except for `slim`: then it is `docker`.
- The create request, `agents.<name>.template` and `templates.base_image`
  accept a short name. The daemon resolves it, so a client needs no list of
  references. The feature `base-templates` tells a client that the daemon
  does this.
- `selectBase` gives a sandbox with a display the base template `full`, when
  the request does not select one.
- The label `io.sandpit.template.base` tells the base template of an image.
  The daemon keeps it with the sandbox (`TemplateRef.Base`). `BaseCovers`
  compares it with the short name of a later request for the same sandbox.
- A release build pins the digest of each image for each platform in
  `defaultBaseDigests`. A create then gets the image by its digest
  (`PullOptions.Digest`, `DeriveOptions.BaseDigest`). A refresh or an explicit
  pull uses the tag.
- With no pin, `baseFallback` uses `full` in the place of an image that the
  registry does not have. A create uses the image or the agent template that
  the store has. When the store has none, the daemon downloads or makes it,
  and the sandbox has a warning with the reason. A pinned build has no
  fallback, so that a registry cannot select another image.
- `docker` in the image `slim` is a script that tells how to get Docker.
  `sandpit-add-docker` installs the packages. The build of the stage `docker`
  runs the same script.

### The layer of an agent

`Template.Layer(platform)` describes the layer: the downloads with their
URL, hosts, checksum and target, the files of the template folder, the
links, and the changes of the image config. Two parts give these values:

- The Dockerfile is the only place for the versions, the checksums, the
  labels, the files of `COPY`, the user and the working folder.
  `parseDockerfile` accepts only the forms that the agent templates use,
  and gives an error for each other form.
- `templates/layer.go` has the recipe of each template: which packages it
  has, and which links npm or the Dockerfile makes. A test makes sure that
  each recipe uses each pin of its Dockerfile.

`agentlayer.Maker` writes the layer as a tar stream:

- It downloads each file with the proxy of the daemon environment. It
  accepts redirects only to the hosts of the download, needs HTTPS, and
  stops when the server sends no data for some time.
- It computes the pinned SHA-256 or SHA-512 while it reads. The layer
  becomes part of the store only when each checksum is correct.
- It reads the archive as not trusted: it has limits for the size, the
  number of files and the paths, and refuses links and special files.
- It never runs a file of the archive. npm would run install scripts; the
  recipes make their result with links.
- The owner is root, the modes are 0755 or 0644, the time is a fixed time,
  and the files have a fixed order. So the same input gives the same
  digest.

`TestDockerfileImage` compares the layer with an image that Docker made from
the Dockerfile: each path, type, mode, owner, link and content, and the
image config. The job "Smoke test" of `templates.yml` runs it for each
template. `make agent-pins` updates and checks the pins (see
[Upgrade an agent](../dev/ci.md#upgrade-an-agent)).

### Other versions of an agent

The setting `agents.<name>.version` is `pinned`, `latest` or a number
(`config.Agent`). `Template.Release` gives the version, the versions of the
dependencies and the checksums of a template, and `Template.With` gives a
copy with other ones. The copy has another `Layer`, so it has another name.

Package `internal/templates/agentversions` finds a release:

- `Source` reads the metadata of the vendor: the npm manifests with
  `dist.integrity`, the manifest and the checksum files of Kiro, or the
  release data of GitHub. `agentlayer.Maker.Document` downloads them with a
  size limit and the host rules of the files. `Source` checks that the
  release has the packages that the recipe of the template needs, and no
  other platform package. If not, the error has the reason `Unsupported`,
  because this Sandpit version cannot make the version.
- `Versions` keeps the releases and the times of the checks in
  `<data>/agent-versions.json`. A recorded release never changes: another
  checksum for the same version is the error `Changed`. The record keeps
  the last 50 releases of each agent.
- The metadata is not trusted. The versions must match the pattern of the
  Dockerfile, the checksums must be SHA-256 or SHA-512, and the URLs come
  from the recipe and never from the metadata. `make agent-pins` uses the
  same code for the pinned versions.

A create resolves the version in its operation (`resolveVersion`):

- `pinned` and a recorded number need no request.
- `latest` uses the answer of the last check for 24 hours. When the vendor
  does not answer, `fallbackVersion` selects the highest version whose
  template is in the store, else the highest version of the record. The
  sandbox then has a warning.
- A number that is not in the record needs the vendor, and an error stops
  the create.

`agent.update` makes the template first, and then writes the setting with
`Live.SetAgentVersion`. The state of a sandbox has the reference and the
digest of its template, so a new setting never changes it.

### The template in the store

`templates.Store.Derive` makes the image from the base image and the layer:

- It downloads the missing blobs of the base image and makes the layer at
  the same time. It keeps the layers of the base as they are, so two agent
  templates share them.
- It adds the layer as `tar+zstd`, a history entry and the config changes to
  the manifest and the config of the base image. The `created` time is the
  time of the base image.
- The record in `index.json` has the reference and the digest of the base
  image and the key of the layer. A second agent finds the base image of the
  store there, and does not connect to its registry. A template with the
  same layer key uses the layer again, for example on a new base image.
- A pull (`Refresh`) looks for a new base image first. A create does not.
- An operation shows only its last status line. So `jointProgress` puts the
  amounts of the two downloads in one line, and the line of the agent goes
  when its layer is ready.
- Concurrent calls for one template share one run. The run stops when all
  callers stop. So the cancel of one create does not stop another create that
  waits for the same template.
- `CancelOperation` can cancel a create until the driver prepared the sandbox
  (`keepCreate`). The rollback then removes the sandbox. A cancel in the
  start would leave a sandbox in the state `error`, so it gives a conflict.

### Shared layers in the template store

Templates with the same lower layers share their prepared files. The code is
in `internal/templates/layers.go` (folders) and `diskparts.go` (disks). The
same rules apply to both:

- The name of a shared folder or disk is a hash of the digests of its layers
  and of the layers below it (`layersID`). The store checked each blob, so
  the name tells the content. An image can never get the files of other
  layers.
- The records in `index.json` name the folders (`parts`) and the disks
  (`disks`) of each template. A removal and the clean-up delete only a file
  that no record names.
- A removal first moves a file to a `.trash-` name, and then writes
  `index.json`. The clean-up at the start of the daemon removes the trash,
  unfinished `.tmp` files, and files that no record names. `load` drops the
  parts of a record when one of them does not exist.
- A pull holds `blobMu`, so no removal runs before the record names its
  folders. A disk build does not hold it: `diskHolds` counts the builds that
  use a disk.
- A lock for each folder and each disk (`lockDigest`) makes concurrent pulls
  prepare a base image one time.

The folders, for the gVisor backend:

- The gVisor driver is a `templates.StackUnpacker`. `sandpit-vmm
  unpack-stack` unpacks each layer into its own folder, above a kernel
  overlay mount of the folders below it. So hard links, opaque folders and
  the owners of parent folders are as in one folder, and the kernel writes
  the whiteouts and the overlay attributes.
- Each of the lowest 24 layers has a folder. The layers above them have a
  folder for each group of 16.
- Without this mount, for example on a host that refuses overlayfs in a user
  namespace, the store unpacks all layers into `rootfs/<digest hex>/`, as
  the earlier versions did. A driver that is no `backend.RootfsStacker`, for
  example a plug-in, also gets this folder (`EnsureRootfsDir`).
- `vmm.json` gives the folders to the helper as `lower_dirs`. The helper
  also reads `lower_dir`, the one folder of an earlier version: after an
  update, the old daemon starts the new helper until the user starts the
  daemon again.
- `rootfs/<digest hex>/` of a base image is also the lowest folder of new
  templates. So a data folder of an earlier version needs no new download
  and no new unpack of the base image.

[Base disks in the template store](#base-disks-in-the-template-store) has the
rules for the disks.

The user gets the advice for a full disk (`isDiskFull`) from each step. A
`sandpit-vmm` command ends with its own exit code for that error
(`vmmconf.ExitDiskFull`). A builder VM sees only an input/output error, so
the microVM driver looks at the free disk space of the host when a build
fails.

`Store.Space` gives the disk space of each template and its shares: one share
for each group of templates that use the same files. The sum of the own parts
and of each share is the disk space of all templates.

An earlier version of Sandpit ignores the new fields of `index.json`. It
drops a template that has only shared files and deletes the disks that it
does not know, so the user must pull such a template again after a downgrade.

### Builds from the Dockerfile

`sandpit template build --official` with `--build-arg`, `-t`, `--keep` or
another `--base` builds the Dockerfile in a builder sandbox from the base
image, as for `sandpit template build`:

- The CLI copies the base image from the template store into the builder
  sandbox, and gives it to the bake file as the build context
  `sandpit-base`. The builder runs the target of the template in the
  embedded bake file, as CI does. The CLI checks that the image archive has
  only the tag of the build, and imports it.
- The CLI checks that the network policy allows the hosts of the build. It
  does not change the policy.
- The CLI copies the image archive to `<data>/builds`, not to `/tmp`, which
  is in memory on many Linux systems. It checks the free disk space before
  the build and before the copy.
- With an official name (`--keep`), a lock file
  `<runtime>/template-build-<hex>.lock` makes a second command wait while
  the first one builds the same template.

### Docker Agent

`docker-agent` (Docker Agent) has no MCP adapter, because its
configuration file is also its agent file. Its template has
`/etc/docker-agent/sandpit.yaml` with the toolset `mcp-gateway`, which
reads `MCP_GATEWAY_URL` and `MCP_SENTINEL_TOKEN_NAME` when the agent runs.
The file holds no token. The Dockerfile compares it with the default agent
of the pinned version.

## Agent files

Package `agentdef` reads the agent files of the user, and its package
documentation gives the format. `Definition.Adapter` makes an
`agents.Agent`, so the rest of the daemon does not know where an agent comes
from.

- `Manager.resolveAgent` finds the agent of a create: the agent file wins
  over the built-in agent. It reads the file for each create. The state of
  the sandbox has a copy (`Sandbox.Definition`), and each start uses the
  copy (`Sandbox.adapter`).
- The files of the definition go to the guest in `guestproto.Config.Seeds`,
  at each start. The guest writes a file that does not exist, as the user of
  the agent, and it follows no symbolic link. An older guest ignores the
  field.
- With `build`, the template has the name
  `sandpit.invalid/agent/<name>:<12 hex digits>`. The tag is the start of a
  SHA-256 over the base image reference and the install lines. The create
  that does not find the name in the store makes the template: a helper
  sandbox of the kind `build` starts from the base image, runs each line with
  `sh -ec`, and stops. A template save of its disk gives the template.
- Two creates that need the same template make it one time
  (`lockHelperKey`). The builder has a time limit of one hour, with the pull
  of the base image. A cancel or a forced remove of the sandbox stops the
  build.
- The daemon removes the old templates of an agent file after a build, a
  change and a removal. A template that a sandbox uses stays.
- The base of an agent file can be an official agent template, for example
  with `extends`. When the host does not have it, the same create makes it
  first, with the version of the settings of the built-in agent.

## Review mode

A sandbox in the mode `review` cannot write to the host workspace. The
host workspace is the lower layer of an overlay, and the writes of the
sandbox go to the upper layer. `sandpit diff` shows the changes, and
`sandpit apply` copies them to the host (see
[Workspaces](../workspaces.md)). Package `overlay` reads the upper layer,
and package `review` compares it with the host workspace.

### The layers

- The create makes the workspace the first mount (`Mounts[0]`), with
  `Review` set. The mount is read-only. An extra mount must also be
  read-only (`checkReviewMounts`), because only apply writes to the host.
  For a linked worktree, the main Git directory is read-only at its own
  path. `git status` and `git diff` then work in the guest. `git commit`
  fails, and a warning of the create tells the user to commit on the
  host.
- `overlay.MountOptions` gives the options of the overlay:
  `lowerdir=/proc/self/fd/<fd>`, `upperdir`, `workdir`,
  `redirect_dir=nofollow`, `metacopy=off` and `index=off`, and
  `userxattr` for a mount in a user namespace. The lower layer is an open
  file descriptor, so the workspace path can have any character. With no
  redirect and no metacopy, each upper entry holds all of its data. A
  rename of a lower folder then fails with `EXDEV`, and programs copy the
  folder.
- gVisor: the driver takes the review mount out of the mounts of
  `vmm.json` and puts it in the review section (`vmmconf.Review`). The
  helper mounts the overlay on the host, with `review/upper` and
  `review/work` of the data folder. `runsc` binds the merged view at the
  workspace path of the guest. The overlay always uses the
  `user.overlay.` attributes, also as root.
- MicroVM: the virtio-fs share of the workspace is read-only on the host
  side too. Stage 0 of `sandpit-init` mounts the share at
  `/run/sandpit-review/lower` (`ReviewLowerDir`). Then it mounts the
  overlay at the workspace path, with `review/upper` and `review/work` on
  the read-write disk (`BootReview`). The overlay uses the
  `trusted.overlay.` attributes.
- In both backends, the guest sees the upper layer read-only at
  `/run/sandpit-review/upper`, and only root can read it. The guest agent
  reads it for the calls `review.list` and `review.get` (feature
  `review`).

### Diff, patch and apply

- A diff, a patch and an apply open a review run (`openReview`): the
  upper layer and an `os.Root` of the host workspace. The upper layer
  comes from the driver (`backend.ReviewReader`), or from the guest agent of
  a running sandbox when the driver cannot read it on the host.
- `review.Compare` compares each upper entry with the host entry, and
  gives a `Diff`. An upper entry that is the same as the host entry is not
  a change (`Diff.Hidden`). A change is in conflict when the host entry is
  not the base record of the path (see [The base records](#the-base-records)).
- Compare only counts the changes in `.git` folders (`Diff.Git`) and of
  ignored paths (`Diff.Ignored`), unless the request asks for them. So a
  patch, an apply, the pending count and a move leave them out. The rules of
  the ignored paths are in `internal/review/ignore.go`. They are those of
  Git, with no Git command: a `.gitignore` file of the sandbox is guest
  data, so the match has a limit of tests, and the daemon reads each file
  with a limit of size. The host index tells the tracked files
  (`internal/review/gitread.go`). `CountCommits` reads the loose commit
  objects of the upper layer, and follows the parents from the branches and
  `HEAD` of the sandbox to a commit that is not in the upper layer.
- Compare refuses a symbolic link that points out of the workspace, an
  entry that is not a file, a folder or a link, an entry with an overlay
  redirect or metacopy attribute, a name that is not valid UTF-8, a name
  that Windows does not allow (on a Windows host), and each path with a
  `.git` name. Apply never copies a refused change. Thus apply never writes
  Git metadata, hooks or configuration.
- `review.WritePatch` writes the diff in the format of `git diff`. A file
  of more than 8 MiB (`DefaultMaxFileBytes`) shows as a binary file. Each
  part has an `index` line with the full Git object IDs, because `git
  apply` drops a binary file with no such line and gives no error. With
  `binary`, a part has the content of both sides of the file
  (`internal/review/gitblob.go`), up to 64 MiB for a file. The
  line diff is a copy of the diff package of Go (`internal/review/udiff.go`,
  see `NOTICE`).
- `review.Apply` works in two passes. The first pass plans each item and
  changes nothing. When a change is in conflict and the request has no
  `overwrite`, apply writes nothing. The second pass removes entries, makes
  folders, and writes each file to a temporary name with `O_EXCL`. It
  checks the SHA-256 of the file against the list of the sandbox, and
  renames the file over the target. Apply never writes through a symbolic
  link. When the daemon runs as root, the new entries get the owner of the
  workspace folder.
- A merge (`merge` in the request) is a part of the first pass. For each text
  file in conflict, apply reads the host file and the sandbox file, and
  `mergeText` (`internal/review/merge3.go`) merges them from the content of
  the base record. It is Go code with the rules of `git merge-file`, so it
  needs no Git on the host. A limit of work stops a slow diff of guest data:
  the merge then only finds more conflicts. The second pass writes the merged
  file as the other files, when the host file is still the file of the first
  pass.
- `skip_conflicts` leaves out each change in conflict. A removed folder that
  keeps an entry, and an entry in a folder that apply does not make, get the
  status `skipped` too.
- A discard records the selected upper entries, and copies nothing.

### The base records

The conflict check needs the version of each host entry that the sandbox
started from. The upper layer does not tell it. The birth time of an upper
file is not the time of the first write, because a program that saves a
file with a new file and a rename makes a new upper file each time.

- `review.State.Base` has one record (`review.Base`) for each path: the
  type, the digest, the mode, the size and the change time of the host entry
  when a list first had the path. Later lists do not change the record. A
  path under a folder that the sandbox made has no record of its own.
- The runtime of a sandbox in review mode scans the upper layer
  (`reviewLoop` in `internal/sandbox/reviewbase.go`). A scan is a list with
  no SHA-256. The time between two scans is 3 seconds, and up to 10 seconds
  while nothing new shows. It is at least 20 times the duration of a scan. A
  host file event gives a scan after 100 milliseconds. A diff, a patch, an
  apply and a stop also record their list first. The daemon makes one more
  scan of each running sandbox when it stops, for at most 2 seconds.
- An apply writes the host files into a running sandbox (`review.sync`). Then
  a list of before does not agree with the upper layer. A diff waits for these
  writes, and makes its list again when they changed the sandbox after the list.
- `State.ScannedAt` is the start of the last complete scan. When a new path
  shows and its host entry changed after that time, nobody knows the order
  of the two changes. The record then has `Changed`, and the change is in
  conflict. The state file keeps `ScannedAt`, so the rule also covers the
  time when no daemon ran.
- A rename of a host folder does not change the times of the files in it. So
  `Changed` is also set when the change time of a folder above the path is
  after `ScannedAt`. For the entries of a folder that the sandbox removed, only
  a folder whose change time is after its modification time counts: a rename
  gives these times, and a new file in the folder does not.
- A scan drops the records of the paths that are not in the list any more.
  Under a removed or opaque folder, it keeps the records of the paths that the
  host has or had, because the removal is a change of these paths.
- The records of one sandbox have at most 128 MiB in the state file. After
  that, a new path gets no record, and `State.Unrecorded` keeps the time. A
  change with no record is in conflict when the host changed the file after
  that time. A diff shows a warning until a scan has room for all paths. The
  manager does not write a state file above 256 MiB, because it could not read
  it.
- After a start, the manager first reads the list of that start
  (`State.Boot`, `review.boot`). It drops the records of the paths that the
  prune removed. Without this step, a new edit of an applied file would be
  in conflict with the host edits that the sandbox saw. A guest agent with
  no such list keeps the old records, so it can show a conflict that is
  none.
- When the host and the sandbox have the same entry again, that entry is the
  new base (`State.Observe`). An apply also sets the base.
- The content of a text file of at most 1 MiB goes to the folder
  `review-base` in the data folder, under its SHA-256: at most 128 MiB for
  one sandbox. The merge of an apply needs it.
- After a merge, the host file (`Base.Digest`) has more than the sandbox file.
  The record then has the digest of that sandbox file in `Base.Guest`. While
  both files stay the same, there is no change. A new version of the sandbox
  is always in conflict, and its merge starts from the content of
  `Base.Guest`.
- A state file of an earlier version has no records. The first scan then
  uses the create time of the sandbox as `ScannedAt`.

### The host versions of applied files

An applied entry stays in the upper layer until the next start, and it hides
the host file. A later host change of the file would thus not show in the
running sandbox. Nobody can remove the entry from the upper layer below a
mounted overlay: the kernel does not define the result. So the guest agent
writes the host version in the merged view, as a program of the sandbox does.

- After each scan, `reviewRun.syncHost` looks for applied files whose host
  version is not the version of the sandbox (`State.HostVersions`). It sends
  at most 256 files and 32 MiB in one round, and no file of more than 8 MiB.
- The files go in batches of at most 64 files and 16 MiB, so that the guest
  agent looks for the writers of the files only two times for each batch.
- Each item has the SHA-256 of the file that the sandbox must still have. The
  guest agent changes nothing when the sandbox has another file, when the
  file has two hard links, or when a process has the file open for writing.
  A read lease of the kernel (`F_SETLEASE`) tells that. gVisor has no leases,
  so the guest agent then reads the open files of all processes in `/proc`.
  It compares the inode number, and also the name with the size and the time:
  after apply writes the host file, the overlay of gVisor gives the name a
  new number, but not the files that are open.
- A round has at most 20 seconds, because it holds the review lock. After a
  slow round, the next one waits at least four times the duration.
- The guest agent writes a temporary file in the same folder and renames it
  over the file. It keeps the old file under a second name. After the changes
  of the batch, it looks for writers again. When a process opened the old file
  in the meantime, the process gets its file back.
- For each file that the sandbox took, `State.TakeHost` sets the applied
  record and the base record to the host version. The next start then removes
  the entry from the upper layer, as before.
- The daemon removes a file in the sandbox only while the host still has the
  folder of the file, and while the workspace is not empty. An empty
  workspace can be the mount point of a volume that is not there.

### The review state and the prune list

- `review-state.json` in the data folder keeps the upper entries that
  apply copied (`Applied`) and that the user discarded (`Discarded`), and
  the base records (`Base`). The manager writes it before the state file.
  `sandbox.json` keeps only a summary.
- At each start, the driver writes the prune list `review-prune.json`
  (`Spec.ReviewPrune`) to the guest files (gVisor) or to the boot share
  (microVM). Before the helper or stage 0 mounts the overlay, it removes
  these upper entries (`overlay.Prune`). So an applied change leaves the
  upper layer, and the guest then reads the host file.

### Where the daemon reads the upper layer

- gVisor: the upper layer is on the host, so the driver reads it there,
  also while the sandbox runs (`backend.LiveReviewReader`). This is much
  faster than a read through the guest. As root, the driver reads it in
  the daemon process. With no root, `sandpit-vmm review-list` and
  `sandpit-vmm review-get` read it in the outer user namespace of the
  sandbox. There they have the rights of root over the files of all the
  IDs of the sandbox.
- A read of a running gVisor sandbox is complete: a write that returned in
  the guest is in the upper layer. `runsc` keeps no written data of the
  merged view, and overlayfs writes to the inode of the upper file. The
  sandbox can change the upper layer during the read. The driver never
  follows a symbolic link, opens each name from the file descriptor of its
  parent folder, and checks the inode after the open. Thus a name that the
  sandbox swaps gives another entry of the upper layer or an error, and
  never a file of the host. The daemon checks the content of a file
  against the SHA-256 of the list.
- For a stopped sandbox, the driver holds the lock of the sandbox while it
  reads. The review run holds the operation lock of the sandbox, so no
  start changes the upper layer during the run. A read of a running
  sandbox holds no lock, so a stop does not wait for it.
- MicroVM: the upper layer is in `disk.img`, so the host cannot read it.
  The guest agent of a running sandbox reads it. The driver does not
  implement `backend.ReviewReader`. A diff of a stopped microVM sandbox
  fails, and the error tells the user to start the sandbox.
- At each start, after the prune and before the mount, the helper (gVisor)
  or stage 0 (microVM) writes the list of the entries to `boot.list`, with
  no SHA-256. The list has the format of `review.list`. The sandbox cannot
  change it. The daemon reads it from the data folder, or with
  `review.boot`.

### Limits of review mode

- A list has at most 200,000 entries (`MaxReviewEntries`). The guest agent
  then sets `Truncated`. A path has at most 4,096 bytes, and a name at most
  255 bytes. The guest agent hashes at most 16 GiB of files for one list.
- A `review.get` request names at most 4,096 paths. The manager splits a
  longer fetch into more requests, and joins their tar streams.
- An apply request names at most 100,000 paths, and at most as many
  expect items. The server reads at most 8 MiB of its body. One apply
  copies at most 64 GiB of file data.
- All data of the upper layer comes from the guest, so it is untrusted.
  The server never logs a path, a link target or the content of a patch.

## OAuth logins

The daemon keeps the tokens of an OAuth login on the host (package
`oauth`). The guest gets only placeholders. The providers are `anthropic`
(Claude Code), `openai` (Codex) and `google` (Gemini CLI). The user guide is
[Credentials](../credentials.md), and the package documentation of `oauth`
has the details.

- The daemon makes one `oauth.Manager`. The sandbox manager gets it as its
  OAuth hooks. The credential injector gets `Manager.InjectorHooks`, and
  the gateway gets `Manager.Proxy` (`gateway.Options.OAuth`). The API
  server starts the logins on the host (`POST
  /v1/secrets/{scope}/{name}/login`) for `sandpit secret login` and the
  desktop app.
- The secret store keeps the record of a login (`oauth.Token`) in the
  global scope or in the scope of a sandbox. Its JSON has the marker
  `"sandpit_oauth": 1`. The file `oauth-placeholders.json` in the state
  folder (`oauth.State`) keeps the placeholders that each sandbox got: the
  current generation and the 2 earlier generations for each sandbox and
  service. It holds no real token.
- At each start, the manager asks for the placeholders of the OAuth
  service of the agent adapter (`agents.Agent.OAuth`), when the sandbox
  binds that service. The adapter makes the credential files of the agent
  from the placeholders, and the files go into `guestproto.Config.Files`.
  After a login in the guest, the call `agent.files` sends the new files
  to the running sandbox.
- The injector puts the real access token into each request to the API
  host of the provider.
- The proxy handles the token endpoints of the providers in the gateway.
  A code exchange goes to the provider. The proxy keeps the real tokens in
  the scope of the sandbox, and gives the guest new placeholders. The host
  answers a refresh with a refresh placeholder, so a guest refresh token
  never goes to the provider. A token exchange and a blocked endpoint get
  the rule ID `builtin:oauth-blocked`. The proxy reads at most 64 KiB of a
  request and 1 MiB of an answer.
- The refresher refreshes a record shortly before its access token
  expires. For each record, it makes at most one upstream refresh at a
  time, and at most one in each 30 seconds. It writes the new record only
  when the stored record still has the refresh token that it sent. When
  the provider refuses the refresh token, the refresher marks the record
  with `NeedsLogin` and sends an alert.

### The BROWSER shim

- When the setting `oauth.browser_shim` is on, a sandbox that starts gets
  `guestproto.Config.Browser` and the variable
  `BROWSER=/run/sandpit-browser/sandpit-browser`. The shim is
  `sandpit-init`: a symbolic link in the gVisor backend, and a copy with
  mode 0755 in a microVM. It writes the URL to the socket
  `/run/sandpit-browser/browser.sock` of the guest agent, and waits at
  most 3 minutes for the answer.
- The runtime keeps one `browser.accept` call open on the guest session
  (feature `browser`). The guest agent sends each URL on that call. The
  daemon handles at most 2 URLs of one sandbox at the same time. The guest
  agent keeps the other URLs in its queue.
- `Manager.HandleBrowser` runs `oauth.Decide`: only an `https` URL on port
  443 with an ASCII host, a rate limit, the network policy of the sandbox
  as for an HTTP GET request, and the earlier answers of browser
  approvals. A URL that needs an approval opens only when the user allows
  it. An allow with the scope `sandbox` allows later URLs to the same host
  until the sandbox stops.
- `Provider.MatchAuthorize` accepts a scope that the provider table does
  not list, and the manager logs it. `Provider.GuestScopes` has the scopes
  that only a login in the sandbox asks for.
  `scripts/oauth-drift.sh` finds a new scope in the package of an agent.
- For a login page that does not open, the message to the guest ends with
  the command `sandpit secret login`. The shim writes the message to
  stderr. When stderr of the shim is not a terminal, the guest agent also
  writes a notice to the terminal of the program (`notice.go`). On the main
  screen, the notice goes below the cursor. On the alternate screen, it
  covers the first lines for 30 seconds, and then the program draws its
  screen again.
- Package `hostopen` opens the canonical URL. It tries the command of
  `oauth.open_command`, then the `BROWSER` variable of the daemon, then the
  program of the system (`xdg-open`, `/usr/bin/open` or `rundll32`). It
  never runs a shell, and on Windows it runs only a `.exe` or `.com`
  program.
- Each URL publishes an `oauth.browser` event. The event has the full URL
  only for a login URL that did not open, so that the desktop app can open
  it. The log has only the host and the path of the URL.

### Logins in the guest and on the host

- An agent in the guest can start a login itself. It listens on a
  loopback port of the guest, and its authorize URL has a redirect to
  that port. Before the daemon opens such a URL, it opens a redirect
  forward: the same port on the host goes to the guest port, on
  `127.0.0.1`, and also on `[::1]` for a redirect to `localhost` or
  `[::1]`. The forward is a transient mapping (see
  [Published ports](#published-ports)). When the host port is in use, the
  daemon opens no browser.
- A sandbox has at most 2 redirect forwards (`MaxGuestLogins`). A forward
  closes 60 seconds after the code exchange, 10 minutes after the URL
  opened when no login comes, and when the sandbox stops.
- A login on the host (`StartHostLogin`, `SubmitCode` and `Cancel`) has
  three methods. A browser login listens on a loopback port of the host
  for the redirect. In a manual login, the user copies a code from the
  browser. In a device login, the user types a code on a page of the
  provider. The manager exchanges the code on the host, and saves the
  record in the global scope or in the scope of a sandbox.
- No log line, event or error contains a token, a code, a PKCE verifier,
  a state value or a placeholder.

## Template save

`sandpit template save` (`POST /v1/templates/save`,
`Manager.SaveTemplate`) makes a new template from a stopped sandbox: the
template of the sandbox, plus one layer with the changes of the sandbox to
its root file system. The user guide is
[Templates](../templates.md).

- A running sandbox gives a conflict. With `--stop`, the manager stops the
  sandbox first, and starts it again after the save. A failed restart is a
  warning; the new template stays. When the daemon stops during the save,
  the next daemon starts the sandbox again (see "Crash recovery").
- The driver writes the layer (`backend.ChangeExporter`). The gVisor
  driver reads the upper layer of the root overlay on the host
  (`overlay.WriteLayer`): as root in the daemon process with the
  `trusted.overlay.` attributes, and with no root with
  `sandpit-vmm export` in the outer user namespace with the
  `user.overlay.` attributes.
- The microVM driver starts an export VM, because the upper layer is in
  `disk.img`. The export VM is a builder VM with 1 vCPU, 512 MiB, no
  network card and no shares. It boots in the mode `export`, and its one
  disk is the disk of the sandbox. Stage 0 mounts the disk read-only. The
  guest agent writes the upper layer as a tar stream (`layer.export`,
  feature `layer-export`). The export has a time limit of 2 hours, and the
  guest stops at 2,000,000 entries.
- The layer never holds the files that Sandpit writes in the guest, the
  shell history files, the mounts, the shadow folders, the state paths of
  the agent (`agents.Agent.StatePaths`), and the paths of the label
  `io.sandpit.save.exclude` and of the request. In mountless and clone
  mode, the workspace is left out too, unless the request includes it. In
  review mode, the changes that wait for a review are on the upper layer
  of the review overlay, so they are never in the template.
- Three steps run at the same time, with pipes between them: the export,
  `savelayer.Filter` and `templates.Store.Commit`. The filter checks each
  entry and applies limits. It removes the Sandpit CA, the Git identity of
  the host user and the hosts file of the registry mirror. Then it scans
  each name, link target, extended attribute and file for the
  placeholders and the secret values of the sandbox, for the placeholders
  of all sandboxes and for the OAuth placeholders of the daemon. A finding
  stops the save with a conflict. The error names at most 20 paths and the
  kind of each finding, never a value.
- The store records the template only when the export and the filter
  succeeded. With an error, it removes the part of the layer that it
  wrote. A free space of less than the disk usage of the sandbox plus
  1 GiB in the templates folder gives `unavailable`.

## Checkpoints and forks

A checkpoint is a copy of the disk of a sandbox and of the files of its host
workspace (`internal/sandbox/checkpoint.go`). A fork is a new sandbox from
such a copy (`fork.go`). The user guide is
[Checkpoints and forks](../checkpoints.md).

### The copy of the disk

- The driver makes the copy (`backend.Snapshotter`). The form of the copy is
  private to the driver. On gVisor, it has the folders `upper`,
  `review/upper`, `docker` and `shadow`. On a microVM backend, it has
  `disk.img`. A driver plug-in has no snapshots.
- `internal/diskcopy` copies a disk image (`CopyImage`) or folders
  (`CopyTrees`). It uses `FICLONE` on Linux and `clonefile` on macOS where
  the file system can. Else it reads the data and keeps the holes of sparse
  files.
- The copy of a running sandbox has two passes. The first pass copies the
  disk while the guest writes. Then the guest agent stops the writes
  (`disk.freeze`), and the second pass copies only what changed: the changed
  blocks of an image, and the entries with a new change time of a folder.
- In a microVM, the guest agent calls `FIFREEZE` on the file system of
  `disk.img`. gVisor has no such call, and keeps written data in its memory.
  There, the guest agent stops all processes with `SIGSTOP`, the parents
  before the children, and calls `sync`. The pause ends when the daemon
  sends a byte, when the stream ends, or after at most 5 minutes. So a daemon
  that stops cannot leave a guest that waits.
- With a clone on the host, the manager checks no free space. Else it needs
  the size of the disk and 1 GiB (`checkpointSpace`).

### The copy of the workspace

- `internal/gitsnap` saves the workspace as one commit with no parent in
  `workspace.git`, under the ref `refs/checkpoints/<checkpoint ID>`. Equal
  files use the space of one file.
- No Git command uses the repository of the workspace. Go code reads and
  writes the files of the workspace with `os.Root`. It only reads a copy of
  the index of the user, so that a file that Git tracks and `.gitignore`
  names is in the copy too.
- A cache of the last copy has the state of each file (size, times and
  inode). The next copy reads only the files with another state.
- A restore compares the copy with a copy of now, and changes only the files
  that differ. It writes a temporary file and renames it. It changes a file
  only when the file is still the file of the copy of now, so no change of
  the user is lost.
- The commit message is the description of the copy. It has the paths that
  Git ignored, the paths that the copy left out, and the permission bits. A
  restore never deletes a file at such a path, because the copy cannot bring
  it back. The copy of now leaves out the files that the target of the
  restore ignored (`SaveOptions.With`).
- The checkpoint before an apply also has the ignored files that the apply
  can change (`SaveOptions.Include`). The copy of now has the same paths, so
  that a restore can write and delete them.

### The restore

1. The manager copies the disk of the checkpoint to `.restore/disk`. Then it
   stops the sandbox. When the daemon stops here, the next daemon gives the
   folder a `.del-` name before it accepts a request, and deletes it in the
   background. So a new restore can use the name `.restore`.
2. It starts a safety checkpoint with the state of now, and writes the
   journal `restore.json`. Until here, a cancel or an error changes nothing.
3. The driver moves the disk of the sandbox to the safety checkpoint, and the
   copy to its place (`PlaceSnapshot`). Each move is a rename, and a second
   call completes the first one. The manager also sets the review state, the
   clone and the kit phase of the checkpoint.
4. It restores the workspace, removes the journal, and starts the sandbox
   again when it ran.

A daemon that finds a journal at its start completes step 3. For step 4, it
sets an error with the two commands that complete the restore or go back,
because the user can have changed files since then. A sandbox with a journal
of step 3 refuses each operation that uses its disk, except a start, a
checkpoint operation and a remove.

After a restore of the workspace in review mode, `review.State.Undo` makes
the applied changes wait for a review again, when the workspace does not have
them any more.

### Locks

An operation takes the locks in this order: the operation lock of the
sandbox, the checkpoint lock (`entry.cpLock`), the review lock, and the mutex
of the manager. A removal and a comparison take only the checkpoint lock. A
forced remove of the sandbox cancels a copy, and then waits for the lock.

### Automatic checkpoints

- `checkpoints.before_run` makes a checkpoint in a start of the sandbox, and
  before the agent of a running sandbox starts again. An error gives a
  warning.
- `checkpoints.before_apply` makes a checkpoint of the workspace in an apply,
  for at most 30 seconds. After an error, the apply goes on, and its result
  has a warning. An apply that changes nothing removes its checkpoint.
- After each automatic checkpoint, `pruneCheckpoints` keeps the newest
  `checkpoints.keep` of them. It never removes a checkpoint with the reason
  `manual`.

### The fork

A fork uses the code of an import (`createWith` with `moveCreate`), with the
settings of the source in the place of a manifest:

1. It copies the disk to `.fork-<id>`, as a checkpoint does. For a fork with
   its own folder, it also copies the workspace to the repository of the
   source.
2. It makes the sandbox, its worktree or its folder, its rules and its kits.
3. `runCreate` moves the disk to its place, before it records the template.
   So a sandbox with no error always has its disk.

An error removes the new sandbox and the new folder. A worktree stays,
because it has a branch. A stop of the daemon in step 1 leaves only the
staging folder. After a stop in step 2 or 3, the next daemon removes the new
sandbox, as it does for an import. The new folder or worktree stays.

## Tasks and branches

The user guide is [Parallel agents and pull requests](../parallel-agents.md).

### The work of a sandbox

`Manager.CollectWork` (`internal/sandbox/work.go`) reads the work of a sandbox
as Git commits. It writes the objects to a scratch store
(`workspace.OpenScratch`): a private Git directory with a folder of its own for
new objects, which reads the objects of the host repository as alternates.

- Clone mode: a script in the guest writes a pack with the commits that the
  host does not have. It makes one more commit from the files that are not in
  a commit, with a private index, so the index and the branch of the agent do
  not change. `parseWorkAnswer` checks the format and the limits of its
  answer, and Git checks each object (`--strict`).
- Review mode: the host makes one commit from the changes of `compareReview`,
  on top of `HEAD`.
- Direct mode: the host makes one commit from the files that are not in a
  commit.

`workBase` finds the commit that the work starts from. The user can make a
branch with the work in it, so the local branches cannot tell the base. The
base is the newest commit that the work has in common with these commits: the
commit that the clone started from (`CloneState.Start`), and the default
branches of the remotes.

A commit does not have the files of a submodule or of another repository, and
it has only a pointer to the content of a Git LFS file. `ObjectStore.Outside`
finds these paths in the new commits, and `Tree.ChangedRepos` finds the changed
submodules of a host workspace. In clone mode, the script in the guest names
the changed submodules. `Work.Warnings` has the messages for the user, also
when there is no other work.

`Manager.MakeBranch` then checks that no object is missing
(`CheckConnected`), adds the pack to the repository, and changes one ref with
`git update-ref` and the old value. It refuses a branch that a work tree uses,
and a branch that does not go forward. `branches.json` has the branches of a
sandbox, so that the next call can add a commit to them.

### The task service

`internal/tasks` runs the tasks. It uses the manager only through an
interface. Each attempt has one goroutine with these steps: make the sandbox
with no agent session (`sandbox.WithoutAgent`), run the prompt command of the
agent as an exec, collect the work, run the check, stop the sandbox.

- `task.json` has the state after each step. The next daemon goes on with the
  step that did not end. The exec runs on in the guest, and the service
  attaches to it again and continues the log. The guest gives the last part of
  the output again (`ringSize`), and `logFile.settle` leaves out the part that
  the log has. A command that ended while no daemon ran keeps its exit code: the
  time limit is only for a command that runs.
- The result is a pack and a patch in the folder of the task. So a pick and a
  diff need no sandbox.
- The label `io.sandpit.task` on a sandbox has the ID of its task. A fork, a
  move and an import remove it, so that `task rm` removes only the sandboxes
  of the task.

### The push

`sandpit pr` does the push in the CLI (`workspace.ObjectStore.Push`), as the
user. Git runs in a private Git directory with no hooks, so it reads the
configuration of the user and of the system, but not the one of the
repository. `ListRemotes` reads the URLs of the remotes from the configuration
of the repository as data, and tells which keys the push ignores.

## Builder sandboxes

`sandpit template build` and `sandpit kit build` run Docker in a builder
sandbox (package `sandbox`, `builder.go`). It is a mountless sandbox of the
agent `shell` with no agent session, no credentials and no MCP gateway.

- **Lease.** The create request has a random lease ID and a lease time of 60
  seconds. The CLI renews the lease each 15 seconds (`builderBox` in package
  `cli`). When the lease ends, the daemon ends the build. A connection of the
  CLI would not be enough: a build has many requests, and a remote CLI can
  lose one connection. The state file has the lease, so the lease goes on when
  the daemon starts again.
- **Cache key.** A builder with a cache key stops at the release, and its disk
  stays. The next create with the same key, template digest and backend gets
  it. The CLI uses `docker`, and `docker-native` for kit sets, because a
  Docker data folder belongs to one storage driver. This works in the same
  way on gVisor and on the microVM backends, so there is no shared volume that
  two Docker Engines could open.
- **Parallel builds.** A build that finds the builder in use gets a temporary
  builder with no cache key.
- **Size.** Before the release, the CLI prunes the BuildKit cache to 60% of
  `templates.build_cache_size`, because the content store of Docker needs
  space too. After each release, the daemon removes complete builders, the one
  with the oldest use first, until all together are not larger than the limit.
- **FROM images of the host.** With `local_images`, the registry mirror looks
  in the template store before it asks a registry. An image from the store has
  no policy decision, because no request leaves the host. The policy log has a
  record for each request, and the reason says that the image came from the
  template store. The Docker Engine in the builder checks each digest. The
  store has one platform, so the CLI does not ask for `local_images` when a
  `FROM` names a platform.
- **Archive.** With the containerd image store, BuildKit writes the image
  archive itself. This needs no `docker save` and no second copy of the
  layers in the engine.
- **Secrets.** The CLI puts the values of `--secret` in `/dev/shm` of the
  builder, hides them in the output, and scans the image archive before the
  import.
- **Old daemon.** A daemon that does not know the field `builder` gets the
  request of an earlier CLI: an ordinary sandbox that the CLI removes.

## Registry mirror

The daemon has one pull-through registry mirror for Docker Engine in the
guests (package `mirror`). Its cache is `<data>/mirror/`. The user guide
is [Templates](../templates.md).

- The daemon opens the mirror and gives it to the gateway, to the sandbox
  manager (`sandbox.Options.Mirror`) and to the API server. The gateway
  serves it at `http://registry.sandpit.internal:5000`
  (`netconf.MirrorURL`) on the private link of each sandbox.
- When the setting `mirror.enabled` is on at a start, the guest gets
  `guestproto.Config.RegistryMirror`. The sandbox keeps this choice until
  its next start (`Sandbox.Mirror`), also after a restart of the daemon.
  For a sandbox that started with no mirror, the gateway denies
  connections to the mirror (`gateway.Sandbox.NoMirror`).
- `sandpit-init` writes `/etc/docker/certs.d/_default/hosts.toml` with a
  marker line, so Docker Engine sends the pulls of all registries to the
  mirror first. It adds `--registry-mirror` and `--insecure-registry`,
  unless the configuration file of `dockerd` sets them. With no mirror, it
  removes a file with the marker. `NO_PROXY` in the guest has
  `registry.sandpit.internal`.
- Package `registrymap` has the targets of `mirror.upstreams`. The mirror
  replaces the registry and the repository right after it reads the request,
  so the policy, the login, the cache and the records use the target. The
  pulls of templates and kits replace only the place of the pull, and keep
  the name of the image (`templates.Store.SetUpstreams`).
- The mirror serves only `GET` and `HEAD` of manifests and blobs, from
  HTTPS registries only. It answers 404 for other paths and for a
  registry on a local or private address, so that Docker Engine pulls from
  the registry itself through the policy of the gateway.
- The cache is keyed by digest, and the mirror checks the SHA-256 of each
  manifest and blob. A sandbox gets an entry of the cache only when the
  registry recently confirmed that the repository of the request has it,
  and when the policy of the sandbox recently let the mirror reach that
  repository. Each request of the mirror to a registry goes through the
  policy of the sandbox. A denied host gives 403 `DENIED`.
- The gateway writes one audit record for each guest request. A request
  that the mirror answered with no request to a registry has the rule ID
  `builtin:mirror`. No log, error or record of the mirror holds a header
  value, a credential, a token or a query string.

## Environment files and labels

- Package `envfile` runs on the client side: `sandpit env up` and
  `sandpit env down` use it, and it imports no CLI code. It reads
  `sandpit.yaml` with a strict decode, and makes a plan against the
  daemon. The file cannot run a command on the host or hold a secret
  value. The user guide is
  [Environment files](../environment-files.md).
- `sandpit.local.yaml` next to the file has the values of one person.
  `envfile.ParseWithLocal` merges the YAML trees of the two files before
  the strict decode. So each check, the plan and the digest are of the
  merged file, and each error has the position in the file with the bad
  value. The tag `!override` replaces a list or a map in full, and
  `--no-local` ignores the local file. The CLI asks Git if it tracks the
  local file, with the hooks, the file system monitor and each transport
  off.
- An agent can change the file in a direct-mode sandbox. So the CLI shows
  the plan and asks the user before the first apply of a file, and each
  time the file changes. `env-trust.json` in the config folder keeps the
  digest of each plan that the user accepted. The digest covers the
  normalised file and the real host paths of the workspaces and mount
  sources.
- `env up` finds the sandboxes of a file by the labels
  `io.sandpit.env.file` and `io.sandpit.env.key`. The label
  `io.sandpit.env.vars` has 16 bits of the digest of `env`, so that `env up`
  finds a change. It is too short to confirm a guess of a value.
  `io.sandpit.env.kit-args` has the same for the `args` of the kits.
  `io.sandpit.env.ports` has a short digest of each port that `env up`
  published, with the time of the publish. So `env up` removes only its own
  ports. A sandbox can have at most 32 labels. The create sets them, and
  `PATCH /v1/sandboxes/{id}` changes them.
  `GET /v1/sandboxes?label=key=value` returns only the sandboxes with all
  the labels of the request.
- The network rules of a file are policy rules with the source `env`. Such
  a rule must have the scope of one sandbox. When two rules match with the
  same specificity, the rank of the rule decides: a sandbox rule gets 8
  more, then the sources user (4), env (3), approval (2), template (1) and
  preset (0).
- A rule of the kind `group` keeps only the names of its groups in
  `policy.yaml`. The engine expands them to host rules when it loads the
  file. The hosts are in `internal/policy/groups/groups.yaml`. For a host
  where each person can have a bucket, a group has `downloads`: the engine
  then makes a network rule and a `GET` and `HEAD` rule for the named
  paths.

## Daemon settings, CPU use and stop

- `GET /v1/system/settings` gives the default backend and the default
  resources of new sandboxes. `PUT` changes them in `settings.yaml`
  through `config.Live`, so the comments and the other keys of the file
  stay. A change applies to the sandboxes that are made after it. A value
  of 0 removes the key, and the default of the host applies. The server
  refuses more than 256 CPUs, a memory of less than 256 MiB and a disk of
  less than 1 GiB.
- `sandpit settings` changes the same file. The package `config` has a table
  of all keys (`config.Keys`) with the time when a change applies. A test
  compares the table with the struct and with `docs/configuration.md`. A
  change edits the YAML nodes, checks the result with the parser of the
  daemon, and replaces the file by rename. It starts again when another
  program changed the file in the meantime (`config.ChangeFile`).
- For the local daemon, the CLI reads and writes the file itself, so that it
  can repair the settings of a daemon that does not start. For another
  daemon, it uses `/v1/system/settings/keys`. The package `settings` makes
  the list for both. `settings.Effective` adds the values of the environment
  and of the organisation policy, and `settings.Hide` removes the passwords
  and the tokens from an answer of the API (package `scrub`).
- `Key.HostOnly` marks the keys that only a client on the local socket can
  change: the daemon runs their programs, reads their files or opens their
  listeners. Think about it for each new key. A test looks for names such as
  `path` and `command`.
- `POST /v1/system/reload` and `SIGHUP` run the same code. Each part (the
  settings, the policy, the organisation policy, the event sinks, the MCP
  servers) reloads on its own, so an error in one part does not stop the
  others. The answer has the error of each part, and the changed keys that
  need a restart. The API answers 200 also when a part has an error.
- `PUT /v1/system/log-level` changes the `slog.LevelVar` of the daemon log.
  The settings have no log level: the flag `-log-level` of `sandpitd` gives
  the first level.
- `POST /v1/system/shutdown` stops the daemon as `SIGTERM` does. The
  server answers 202, then the daemon closes the API. The sandboxes keep
  running. Windows has no `SIGTERM`, so `sandpit daemon stop` uses this
  call there. On Linux and macOS, it uses this call when no systemd or
  launchd service runs the daemon.
- `GET /v1/system/profile` gives a CPU, heap or goroutine profile of the
  daemon (`runtime/pprof`). It is not `net/http/pprof`: that handler also
  gives the command line, and stacks with arguments. Only `TransportLocal`
  has it. The daemon keeps the profile in memory until its end, and stops a
  CPU profile when the client goes away.
- The helper reports the CPU time of a sandbox in its stats
  (`helperproto.ControlResponse.CPUNanos`), and the API gives it as
  `cpu_usage_ns`. The source (`CPUSource`) is `cgroup` (`usage_usec` of
  `cpu.stat`, or `cpuacct.usage` of cgroup v1), `proc` (the sandbox
  processes in `/proc`) or `rusage` (the libkrun helper, which runs the
  virtual CPUs). The vz and openvmm helpers report no
  CPU time and no memory, and the manager asks the guest agent.
- Package `service` installs and controls the daemon as a service of the
  user: the systemd user unit `sandpitd.service` on Linux, the launchd
  agent `io.github.itbm-labs.sandpit.sandpitd` on macOS, and the value
  `Sandpit Daemon` in the Run key of the user (HKCU) on Windows. The unit
  has `KillMode=process`, and the agent has `AbandonProcessGroup`, so a
  stop of the service never stops the sandboxes. On a Mac where the user
  has no graphical session, for example over SSH, the agent gets the
  session type `Background` and the launchd domain `user/<uid>`. The kinds `startup`
  (Windows) and `process` (no service manager) cannot stop the daemon, so
  their stop uses the shutdown call. Package `service` never installs the
  service for root.

## Desktop app

The desktop app is the nested Go module `desktop/`, with Wails v3.1.0 and
a React front end in `desktop/frontend`. The user guide is
[Desktop app](../desktop.md).

- The app talks to the daemon only through the Go SDK (`pkg/client`) on
  the socket or named pipe of the API. It opens no network port. The
  test `TestDesktopNoSockets` checks this.
- Package `app` wires Wails: the bound services, the windows, the tray
  (package `tray`), the approval window (package `approvalui`), the
  notifications, the start at login and the updater. With package `main`,
  it is the only package that imports Wails, so the tests of the other
  packages need no GTK. Each service has the function
  `services.MarshalError` in its own Wails options. Wails does not use the
  function of the application for the errors of a service, and a service
  with no function shows generic error texts.
- Package `services` has the bound services. A page of the app can call
  each exported method, so the front end is not a trust boundary. Each
  method checks its own input. `OpenURL` opens only `https` URLs, after a
  native dialogue. `OpenFolder` and `OpenInEditor` take a sandbox ID, not
  a path. A secret value goes to the daemon only.
- `HistoryService` (`services/history.go`) reads the original files of a
  conversation, not the Markdown, and gives the page a list of messages and
  tool calls with limits. The page gets no path. An export goes to the path
  that the user selects in a native dialogue. The app writes a copy to the
  clipboard itself, because WebKit lets a page write the clipboard only
  during a click, and the text comes later.
- `SystemService.ChangeSettings` (`services/settingkeys.go`) changes only the
  keys of a fixed list. Do not add a key that names a program, a file or a
  host, because a page can call the method.
- `JobService` (`services/job.go`) runs the long work of the app as jobs:
  make a sandbox, build an official agent template, and pull a template.
  A job runs in the app, not in a page, so it goes on when the user opens
  another screen. Each change of a job goes to the pages as the event
  `sandpit:job`, with a revision number that grows. The daemon does the
  work: it makes an official agent template in the operation of the create
  or of the pull (see
  [Official agent templates](#official-agent-templates)).
  A job follows this operation:
  - A create job sends the create request first. A request that is not
    valid fails here, before a long download. The page keeps the form.
  - A folder with private data gives `sensitive_folder`. The app then asks
    in a native dialogue, and sends the request again with
    `allow_sensitive_folders`. A page cannot set this field.
  - The phases of a job (download, build and create) come from the
    template that the sandbox needs (`agents.go`), and from the bytes and
    the progress text of the operation. A phase never goes back.
    `agents.go` uses `officialtemplates.Choose` and `GET /v1/agents`, which
    tells the versions of the agents.
  - A cancel stops the pull (`DELETE /v1/operations/{id}`), or removes the
    sandbox, which stops its create. It never removes a sandbox that the
    daemon had before the job.
- `TemplateService.Agents` tells which agents have their template on the
  host. The agent picker shows this.
- The app starts the daemon at its own start (`AutoStartDaemon`), one
  time, unless the preference `start_daemon` is off or the app uses
  another socket. The event `sandpit:daemon-start` tells the pages that a
  start runs, or why it failed. `clierror.go` finds the message and the
  hint in the output of the CLI.
- In the front end, `lib/jobs.ts` keeps the jobs for all screens, and
  `lib/toasts.ts` keeps the messages in the corner of the window.
  `<JobWatch>` shows the end of a job on each screen, but not on the page
  of the job.
- Package `bridge` sends the event stream of the daemon to the page in
  batches, and serves the attach stream of a terminal. It accepts only the
  frames of the attach protocol, only the sessions that the app opened,
  and a limited number of streams.
- Package `security` wraps the asset server. It sets the
  Content-Security-Policy (only `'self'`, no frames, no plugins, no
  forms), refuses frame requests, and lets through only the Wails runtime
  calls that the app uses. Its log filter drops the Wails records that
  hold the arguments and the results of bound calls.
- Package `prefs` keeps the preferences in `desktop.yaml` in the config
  folder. The daemon does not read this file.
- Package `update` looks for new versions in a signed manifest
  (ed25519). With no public key in the build, the app never looks for
  updates. The app replaces only files that the user can write: the app
  bundle on macOS or a Linux tarball.
- Only a build with the tag `desktope2e` has the test hook of the
  end-to-end tests (`e2ehook.go`): a Unix socket that the variable
  `SANDPIT_DESKTOP_E2E_SOCKET` names. `make desktop-check-release`
  refuses such a build.

## MicroVM backend

Each microVM sandbox is one virtual machine with its own guest kernel. One
driver (package `backend/microvm`) serves three VMMs: libkrun on KVM on
Linux (the backend `libkrun`), Virtualization.framework on macOS (the
backend `vz`), and OpenVMM on the Windows Hypervisor Platform (the backend
`openvmm`, see [Windows](#windows)). Only the helper, the process code and
the `Check` differ.

### Backend selection and wiring in the daemon

- The Linux daemon makes the drivers `gvisor` and `libkrun`
  (`internal/daemon/drivers_linux.go`), also on a host with no `/dev/kvm`.
  The macOS daemon makes only `vz` (`drivers_darwin.go`). The Windows
  daemon makes only `openvmm` (`drivers_windows.go`). Other systems get no
  driver, and a create gives the error of `sandbox.NoBackendError`:
  "Sandpit has no sandbox backend for <os>", with the hint "Use Linux,
  macOS or Windows."
- `auto` selects the first of `libkrun`, `vz`, `openvmm` and `gvisor` that
  the daemon has and whose check passes. The manager keeps a check for 10
  minutes when the backend works, and for 15 seconds when it does not.
  When no backend passes, `auto` selects `gvisor` (on macOS `vz`, on Windows
  `openvmm`), so that the create error tells why it does not work.
- `microvm` is `libkrun` on Linux, `vz` on macOS and `openvmm` on
  Windows. A create request and `--backend` also accept `krun` for
  `libkrun`; the setting does not.
- `vz` on Linux or Windows gives `unavailable` (exit code 125): "the vz
  backend (Virtualization.framework) needs macOS". `gvisor` or `libkrun`
  on macOS or Windows give "the <name> backend needs Linux". `openvmm` on
  Linux or macOS gives "the openvmm backend needs Windows". The hint names the
  backends of the host, for example "On Windows, use the backend auto or
  openvmm."
- A sandbox keeps the backend of its create. `GET /v1/system/info` gives
  `default_backend` (`Manager.DefaultBackend`) and `BackendInfo.kind`:
  `microvm` for `libkrun`, `vz` and `openvmm`, `gvisor` for `gvisor`.
- The template store gets the gVisor driver as its unpacker (or the
  first driver that is not a `backend.DiskImager`). A `backend.DiskImager`
  never unpacks layers on the host.
- A pull for a sandbox of a `DiskImager` driver makes only the base disk
  (`PullWith` with `NoRootfs` and `Disk`), with the driver as the
  `templates.DiskBuilder`. `sandpit template pull` makes the artefact of
  the default backend. A start makes the artefact that the template does
  not have yet: the base disk (`EnsureDisk`, progress "building the base
  disk") or the root file system (`EnsureRootfs`, progress "unpacking N
  layers"). A forced remove stops that step. The spec of the start gets
  `Image.BaseDisk`, and `Image.LayersDisk` for a template with two disks.
- A `backend.DiskStacker` tells if a sandbox with N mounts can have the
  layers disk. The manager asks two times: before the pull with the mounts
  of the sandbox, and before the start with the mounts of the kits also.
  When the answer is no, `EnsureOneDisk` makes a base disk with all the
  layers. The template keeps its other disks, because a running sandbox can
  use them.
- A `backend.DeviceDiskLimit` driver gets no `diskLoop` and no disk check
  at start. The guest gets `ENOSPC` at the limit, and the manager sends no
  `disk-limit` or `disk-usage` alert: the disk file does not get smaller
  when the guest removes files, so its size does not show how full the disk
  is. The manager measures the disk use on demand and keeps it for up to 60
  seconds (`usageTTL`).
- With Docker on, a create of a new microVM sandbox refuses a mount or a
  shadow folder at or over `/var/lib/docker` (`invalid_argument`),
  because stage 0 binds the Docker folder of the read-write disk there.
  A create that returns an existing sandbox is not refused.
- `Template.base_disk_bytes` is the allocated space of the base disk and the
  layers disk, only for a template with a base disk. `size_bytes` counts only
  the root file system, so it is 0 for a template with only a base disk.
  `disk_bytes` is the complete disk space, with the blobs.

### VM description and libkrun binding

Package `vmm/vmspec` describes one VM for libkrun and for
Virtualization.framework: the boot folder, the guest init, disks (with the
virtio-blk serial as the ID), virtio-fs shares, the vsock port of the agent,
an optional network card on a `SOCK_DGRAM` socket, and an optional console.
It has no setting for a network path that does not go through the gateway.

Package `vmm/krun` is the only package that calls libkrun:

- A C shim loads libkrunfw, then libkrun, only by absolute path with
  `dlopen`. It never searches `LD_LIBRARY_PATH`. It refuses a libkrunfw
  whose soname is not `libkrunfw.so.5`, and a libkrun whose soname is not
  `libkrun.so.1`.
- TSI is always off: `krun_disable_implicit_vsock`, then
  `krun_add_vsock(ctx, 0)`, then `krun_add_vsock_port2` for the agent port.
  The builder VM gets the same calls.
- Disks are always raw. The boot folder is always read-only.
- The guest console is a serial port on a descriptor, not a virtio console.
- libkrun calls `exit()` when the guest powers off, and panics when it
  cannot open `/dev/kvm`. Thus each VM runs in its own helper process, and
  the helper checks `/dev/kvm` first.
- A build without cgo returns `krun.ErrUnsupported`.

### The libkrun helper and its jail

`sandpit-vmm krun --config vmm.json` holds one microVM. `vmm.json` has the
kind `libkrun` and a `vm` section. The driver starts the helper with
`vmmconf.KrunSysProcAttr`: a new session and a new network namespace with
only `lo`. A rootless daemon also gives it a user namespace that maps only
the user and the group of the daemon, so the helper needs no `newuidmap`.

The helper makes a `SOCK_DGRAM` socket pair. libkrun gets one end
(`krun_add_net_unixgram`, no offloads), and the user-space network stack
gets the other end. libkrun listens on `guest/agent.sock` in the runtime
folder, and sends each connection to vsock port 1024 of the guest. The
console and the libkrun log go to `vmm.log`, cleaned and cut at 1024 bytes
for each line.

The helper makes all libkrun calls but the start. Then it applies the jail
and calls `krun_start_enter` on the locked main thread:

- Landlock: read and execute the two libraries; read the read-only disks
  and the boot folder and read-only shares; read and write the read-write
  disk; make files, folders, links, FIFOs and sockets (no devices) in the
  read-write shares; files and the agent socket in the runtime folder;
  `/dev/kvm`. No TCP or UDP. A root helper needs Landlock.
- Capabilities: a root helper keeps `CAP_CHOWN`, `CAP_DAC_OVERRIDE`,
  `CAP_FOWNER`, `CAP_FSETID`, `CAP_SETGID` and `CAP_SETUID`, because
  virtio-fs makes guest files with the owner that the guest asks for. A
  rootless helper keeps none.
- seccomp: the policy of the gVisor helper, with `symlinkat`, `linkat`,
  `bind` and `listen` allowed, `socket` only for `AF_UNIX` sockets that
  are not datagram sockets, and `mknod` only for other files than devices.
  `connect` and `socketpair` stay denied. A log mode (`vm.seccomp_log`)
  logs the calls that the filter would refuse.

`OpStats` of a libkrun helper reports `MemoryBytes` from `VmRSS`. libkrun on
Linux has no call that stops the VM from the host. Thus `OpShutdown` only
waits for the guest to power off, and then ends the helper. The driver must
stop the guest through the guest agent first.

### Datagram link of the network stack

`netstack.Options.Link` selects the guest link: `LinkFDBased` (a TAP device,
the default on Linux) or `LinkDgram` (one Ethernet frame in each datagram,
with no virtio-net header). The datagram link has read and write pumps on
a copy of the descriptor, and builds on all Unix systems. It drops frames
that are too short or too long, and counts them in `Stats.LinkDropped`. The
filter, the DNS and the TCP paths do not change. `LinkStream` reads and
writes frames with a length of 2 bytes on a stream, for the network over
vsock of OpenVMM.

All links share the TCP settings of `stack.build`. A closed connection has
no `TIME_WAIT` time, because gVisor drops a new SYN on such a port when the
stack has a forwarder and no listener. With the 60 s of gVisor, a guest that
used a source port again waited for up to 63 s. The guest link is IPv4 only,
so there is no second path to set.

The TAP device does not wait for the guest. It drops the frames that do not
fit in the receive buffer of the packet socket of runsc. In rootless mode,
`net.core.rmem_max` of the host limits that buffer. Three settings make such
a loss cheap:

- The send buffer of a connection has at most 256 KiB. One download thus fits
  in the buffer, and loses nothing.
- RACK is off, so gVisor uses the recovery of RFC 6675. The RACK recovery of
  gVisor sent about two segments for each retransmission timeout after the
  loss of a burst. A download of 64 MiB then stood still for 5 s to 33 s.
- The shortest retransmission timeout is 50 ms, not 200 ms. The guest is on
  the same host.

`TestTCPBurstLoss` loses the same bursts of frames of a download each time,
and counts the retransmission timeouts. The count does not depend on the speed
of the test machine.

The MTU of the guest link depends on the backend:

| Backend | MTU | Reason |
| --- | --- | --- |
| gVisor | 65520 (`netconf.TAPMTU`) | The TAP device joins only the guest and the helper. A TAP device takes at most 65521. |
| libkrun | 1500 (`netconf.MTU`) | The network card has no `VIRTIO_NET_F_MTU` and no mergeable receive buffers. The Linux driver then has receive buffers for 1500 bytes, and drops a larger frame. |
| vz | 1500 | Not tested with more. Virtualization.framework can give a card up to 65535. |
| OpenVMM | 1500 | A frame on the vsock link has at most `guestproto.MaxNetFrame` bytes. |

A path MTU to the internet does not matter: the helper ends each connection
of the guest, and the gateway makes a new one. A Docker network in the guest
keeps an MTU of 1500 on all backends. A container tells the size of its
segments when it connects, so it gets no larger packet. The helper sends DNS
answers over UDP without the "don't fragment" flag, so the guest can split a
large answer for a container.

### Stage 0 in the guest

In a microVM, the kernel starts `sandpit-init` on the boot share: a
read-only virtio-fs folder with `vm.json`, `config.json`, `ca.pem`,
`resolv.conf`, `hosts`, `bin/mke2fs` and empty `dev`, `proc`, `sys` and `mnt`
folders. Stage 0:

1. Finds the base disk, the layers disk (when `vm.json` names one) and the
   read-write disk by their serial.
2. Formats the read-write disk with ext4 when its first 64 KiB are zero.
3. Mounts an overlay: the base disk is the lower folder, and `upper/` and
   `work/` of the read-write disk are the upper and work folders. The folder
   `upper/` of the layers disk is a lower folder above the base disk. Stage 0
   makes the overlay the root file system.
4. Mounts `/proc`, `/sys`, `/dev` and cgroup2 (no cgroup v1).
5. Mounts the `/run` tmpfs first. Then it binds `docker/` of the read-write
   disk on the Docker folder, mounts the shares in path-depth order
   (`/run/sandbox/source`, then the workspace), and binds the shadow folders
   and files of the read-write disk. A mount point in a share must not be a
   link or be under one. A share with `agent_owner` (vz) gets the mount
   options `uid` and `gid` of the agent user (see
   [The vz helper](#the-vz-helper-and-its-seatbelt-profile)).
6. Copies the boot files into a read-only tmpfs on `/.sandpit`.
7. Configures `eth0` as `192.168.127.2/30` through rtnetlink, and listens on
   vsock port 1024. With OpenVMM, the network goes over vsock:
   `sandpit-init` makes the TAP device `eth0` and sends its frames over
   vsock port 1025 (see [Windows](#windows)).

In review mode, the review overlay takes the place of the workspace share
in step 5 (see [Review mode](#review-mode)). A bad prune list or a failed
prune does not stop the boot: stage 0 logs the problem, and the upper
layer keeps its entries.

A builder VM makes an ext4 file system on its one disk and serves only
`disk.build`. The guest unpacks the layers, so the host never parses the
tar streams of an image. The layers come in one stream. The guest gives the
bytes of each layer to a queue of its own (`layersplit.go`), so that it
decompresses the next layers while one goes to the disk. The queues have at
most 64 MiB, and the decompressed data that waits at most 128 MiB.

For a layers disk, the builder VM also gets the base disk, read-only. Stage 0
mounts an overlay with the base disk as the lower folder and `upper/` of the
new disk as the upper folder, and the guest unpacks the layers into this
mount. So the kernel makes the whiteouts, the opaque folders and the copies
of the files that a layer changes. The overlay has the options
`redirect_dir=nofollow`, `metacopy=off` and `index=off`: the files of the
layers disk then do not refer to the inodes of the base disk, and each base
disk with the same layers fits.

An export VM (boot mode `export`) mounts the disk of a sandbox read-only and
serves only `layer.export`. The VM powers off after the shutdown call, and
after an error of stage 0.

### Base disks in the template store

The template store keeps the disks in `<data>/templates/disks/`, mode 0444. A
template has a base disk with all its layers (`<digest hex>.ext4`), or a base
disk that it shares and a layers disk. `planDisksLocked` selects:

1. A disk with all the layers exists, also of another template: the template
   uses it.
2. Another template has a disk with the lowest layers: it is the base disk.
   The compressed layers of this disk must have 64 MiB or more, unless they
   have all the layers of the base image of a derived template.
3. `Derive` made the template: the layers of its base image go on a new base
   disk.
4. Another template has the same lowest layers, with 64 MiB or more, but no
   disk of them: they go on a new base disk, for this template and the next
   ones.
5. Else, the template gets one disk with all its layers.

A template has at most two disks, because each disk is a device of the VM.
When the build of the layers disk fails, the store makes one disk with all
the layers and tells the reason in the progress.

A disk is a sparse file of 2 GiB plus 4 times the bytes of all compressed
layers of the template. The store writes a temporary file, gives it to a
`templates.DiskBuilder`, checks that the builder did not replace it or change
its length, and renames it into place. The store never mounts, parses or
reads a disk image.

`Store.EnsureDisk` makes the disk when a caller asks for it. Concurrent
calls share one build. A lease keeps the template while the build runs.
`Store.EnsureRootfs` unpacks the root file system later for a template that
has only a disk. `PullWith` with `NoRootfs` and `Disk` pulls with the disk
only; `Pull` still unpacks the root file system. GC, `Remove` and
`PruneDangling` delete both artefacts (see
[Shared layers in the template store](#shared-layers-in-the-template-store)).

### The microVM driver

`microvm.New` returns the driver with the name `libkrun` on Linux, `vz`
on macOS and `openvmm` on Windows. It implements `backend.Driver`,
`backend.DiskImager`, `backend.DiskStacker`, `backend.DeviceDiskLimit`,
`backend.ChangeExporter` (with an export VM, see
[Template save](#template-save)), `templates.DiskBuilder` and
`templates.LayersDiskBuilder`. It does not implement `backend.ReviewReader`.

- `Options.LibDir` is the folder of the files of the release. The daemon
  gives the folder of `sandpitd`, `lib/sandpit` in it or `../lib/sandpit`:
  the first one that has `libkrun.so.1` (Linux), or on macOS the kernel:
  `Image` on Apple silicon or `bzImage` on an Intel Mac. Without one, the
  driver uses `/usr/lib/sandpit`. On Windows, the folder is `..\lib`,
  `lib` or the folder of `sandpitd.exe` (see [Windows](#windows)).
- On Linux, it finds libkrun at `microvm.libkrun_path`, else
  `LibDir/libkrun.so.1`, and the guest kernel at `microvm.kernel_path`,
  else `LibDir/libkrunfw.so.5`. On macOS, the guest kernel is
  `microvm.kernel_path`, else `LibDir/Image` on Apple silicon or
  `LibDir/bzImage` on an Intel Mac. `mke2fs` is
  `LibDir/guest/<arch>/mke2fs`. It finds `sandpit-vmm` and `sandpit-init`
  next to the daemon, then in `PATH`, then in `LibDir`. On Windows, the
  guest kernel is `microvm.kernel_path`, else
  `LibDir\guest\<arch>\vmlinux` (x64) or `Image` (Arm64).
- `Prepare` makes `disk.img` as a sparse file of the disk limit. The guest
  makes its file system. The size of the device is the disk limit, so the
  guest gets `ENOSPC` and the sandbox continues to run. `DiskUsage` is
  `st_blocks × 512`. A bigger limit does not grow an existing `disk.img`.
- `sandpit-init` gives the space of deleted files back to the host
  (`trim.go`). It calls `FITRIM` on the read-write disk 2 minutes after the
  boot, each 10 minutes, and for at most 1 second at a stop. The VMM then
  makes a hole in `disk.img`: libkrun offers `VIRTIO_BLK_F_DISCARD`. A disk
  that refuses the call (`EOPNOTSUPP`) gets no more calls. The mount does not
  use the option `discard`, because it makes each large delete slow.
- `Start` writes the boot share and `vm.json`. Mount `i` of the spec is the
  share with the tag `m<i>`, and shadow `i` is the folder or the file
  `shadow/<i>` on the read-write disk. A mount source must be a folder. It sets no Docker
  flags. It refuses a helper whose `Hello.Backend` is not the name of the
  driver.
- `Stop` sends `shutdown` to the guest agent and waits for the VM to power
  off. When the VM does not power off, it kills the helper process.
- `BuildDisk` runs a builder VM: up to 4 vCPUs (not more than the host has),
  1 GiB, no network card, TSI off, one disk with the serial `sandpit-rw`, and
  a work folder `<runtime>/build/<id>`. It needs the guest feature
  `disk-build`. The builder VM stops with the daemon (see
  [Processes](#processes)). `BuildLayersDisk` is the same with the base disk
  as a second, read-only disk (serial `sandpit-base`).
- The layers disk of a sandbox has the serial `sandpit-layers`. libkrun on
  x86-64 has 11 virtio devices, and a sandbox with a layers disk uses 9 of
  them, so `StacksDisks` permits 2 mounts there. It sets no limit for the other
  VMMs.
- `ExportChanges` runs an export VM for a template save: a builder VM
  with the disk of the sandbox and the boot mode `export`. The driver
  holds the lock of the sandbox during the export, and refuses a running
  sandbox.
- In review mode, the share of the workspace is read-only, and stage 0
  mounts the review overlay (see [Review mode](#review-mode)).
- `Check` on Linux reports the kernel, KVM, the binaries, the libraries,
  the probe (`sandpit-vmm probe --krun`) and the Landlock ABI. Its limited
  features are `file-ownership` and `helper-jail`.
- `Check` on macOS checks macOS 13 or later, the binaries, that
  `sandpit-init` and `mke2fs` are Linux programs for the architecture of
  the Mac, and the format of the kernel (`Image` or `bzImage`). Then it runs
  `sandpit-vmm vz --probe --dir <dir> --kernel <file>`. The probe checks
  the entitlement, validates a test VM and applies the Seatbelt profile to
  itself. Each problem of the reason tells the user what to do.
- `Check` on Windows checks the architecture, the binaries, the kernel and
  the guest tools. Then it runs `sandpit-vmm openvmm --probe` in the jail
  of a helper (see [Windows](#windows)). Its limited feature is
  `helper-jail` when the helper has no AppContainer.
- The VM applies the CPU and memory limits, and the guest runs the full
  `dockerd`. Thus `Check` never reports `docker` or `resource-limits`.

### The vz helper and its Seatbelt profile

`sandpit-vmm vz --config vmm.json` (package `vmm/vz`, kind `vz`) holds one
Virtualization.framework microVM. It uses Code-Hex/vz v3.8.0. The VMM runs
in a process of Virtualization.framework that macOS starts for the
helper. `sandpit-vmm` needs the entitlement
`com.apple.security.virtualization` (`packaging/macos/vz.entitlements`).
An ad hoc signature works.

- The VM gets the disks, the boot share and the shares (virtio-fs), a
  file-handle network card on a `SOCK_DGRAM` socket pair for the
  user-space network stack (`netstack.LinkDgram`), the `hvc0` console,
  vsock, entropy and a memory balloon. The guest kernel is `Image` on
  Apple silicon and `bzImage` on Intel, and the helper copies
  `sandpit-init` into the boot share. The disks use the cache mode
  `Cached`: with the automatic mode, a guest on Apple silicon can get a
  damaged file system.
- The helper listens on the agent socket itself, and sends each
  connection to the vsock port of the guest agent.
- After the VM starts, the helper applies a Seatbelt profile
  (`sandbox_init`): no exec, no fork, no launchd jobs, no LaunchServices,
  no Apple events, no signals to other processes, no IP network, writes
  only in the runtime folder, and no reads in `/Users` and `/Volumes` out
  of the folders of the sandbox. Only then does it serve the daemon, the
  agent socket and the network stack. Before the profile, the helper has
  the network of the user, because macOS has no network namespaces.
- The virtio-fs server of Virtualization.framework reports the calling user
  as the owner of each file: root sees files of root, and the agent sees
  files of the agent. The kernel keeps the first answer, so the owner of a
  file was a matter of chance. The kernel patch
  `packaging/guest/patches/0001-virtiofs-add-uid-and-gid-mount-options.patch`
  adds the mount options `uid` and `gid`, and stage 0 gives them the IDs of
  the agent user. With an `sbx@1` kit, stage 0 gives them the IDs of the
  image user, which it finds in `/etc/passwd` of the new root. With an older
  kernel, stage 0 mounts the share with no options.
- The process of Virtualization.framework serves the virtio-fs shares.
  macOS can ask for permission (TCC) for a workspace in Documents,
  Desktop, Downloads or iCloud Drive.
- `OpStats` reports no memory and no CPU time: the guest is in the process
  of Virtualization.framework. The manager then asks the guest agent
  (`guestproto.OpStats`, `internal/sandbox/guest_stats.go`). `OpShutdown`
  and `SIGTERM` stop the VM from the host.
- `helperproc` finds a helper with `kern.procargs2` (`IsHelper`), and
  dials its socket with a check of `LOCAL_PEERCRED`
  (`DialUnixNoFollow`). `peercred` uses `LOCAL_PEERCRED` and
  `LOCAL_PEERPID`.
- In a macOS virtual machine, the backend works only when the host gives
  nested virtualisation.

The binding to Virtualization.framework has the build constraint
`darwin && cgo`. The rest of the helper is portable Unix code, so its
tests run on Linux with a fake VMM. `sandpit-init` and the guest agent
build only for Linux (`GOOS=linux` with the architecture of the Mac), so
that `GOOS=darwin go vet ./...` passes.

### Guest artefacts

`packaging/guest` builds libkrun 1.19.8, libkrunfw 5.6.4 with the Sandpit
guest kernel (Linux 6.12.115 with the libkrunfw patches), the uncompressed
kernel for Virtualization.framework and OpenVMM (`Image` on arm64,
`vmlinux` on amd64), and a static `mke2fs` (e2fsprogs 1.47.4, musl).
`VERSIONS` pins each source with a SHA-256, also OpenVMM 0.5.0 and
`protoc` for `openvmm.exe`. The kernel has no modules. `sandpit.config`
adds virtio-blk, virtio-fs, virtio-net, virtio-vsock, ext4, overlayfs,
cgroup v2 only, the Docker netfilter options, `BRIDGE_NETFILTER`, the
balloon with `PAGE_REPORTING`, hw_random and the serial consoles. It also
adds `TUN` for the network over vsock of OpenVMM, and turns off the
overlay options `REDIRECT_DIR` and `METACOPY`, so that review mode and a
template save can read each upper layer. `build-kernel.sh` stops when Moby
`check-config.sh` reports a missing option in "Generally Necessary".

`.github/workflows/guest.yml` builds the artefacts for each architecture
and caches them by a hash of the inputs. Its `kvm-smoke` job boots the
guest kernel in the libkrun helper with a test init
(`internal/vmm/testdata/smokeinit`). The Linux release ships
`libkrun.so.1`, `libkrunfw.so.5` and `guest/<arch>/mke2fs` in
`/usr/lib/sandpit`, with the GPL source archive of
`packaging/guest/build-source.sh`.

The macOS layout puts `sandpit`, `sandpitd`, `sandpit-vmm`,
`sandpit-init`, the credential helpers and `git-remote-sandpit` in one
folder, the kernel in `lib/sandpit` (`Image` on Apple silicon, `bzImage` on
Intel) and `mke2fs` in `lib/sandpit/guest/<arch>/mke2fs`.
`packaging/macos/build-tarball.sh` makes this layout and the tarball.
`e2e-vz.yml` tests the same files. The `darwin` job of `release.yml` is off
(repository variable `SANDPIT_RELEASE_DARWIN`) until `e2e-vz.yml` passes.
The script builds `sandpitd` and `sandpit-vmm` with cgo, so the release has
the FSEvents source. `NOTICE` lists Code-Hex/vz and Code-Hex/go-infinity-channel (both
MIT), which the darwin build of `sandpit-vmm` links.

`packaging/windows/build-openvmm.ps1` builds `openvmm.exe` from the pinned
source of OpenVMM, with the feature `virt_whp`. The `openvmm` job of
`release.yml` runs it, and the `windows` job makes the MSI with the
programs, `openvmm.exe` and the guest files (see [Windows](#windows)).
Both jobs are off (repository variable `SANDPIT_RELEASE_WINDOWS`) until
the openvmm backend is ready.

## Windows

On Windows, the daemon, the CLI and the SDK are the same Go code as on
Linux and macOS. The only backend is `openvmm`: the microVM driver with
OpenVMM on the Windows Hypervisor Platform (WHP). The user guide is
[Install](../install.md#windows).

### Folders and the API pipe

- The folders are `config`, `data`, `state` and `run` in
  `%LOCALAPPDATA%\sandpit`. The XDG variables do not apply. The sockets of
  a sandbox are AF_UNIX sockets in `<runtime>\sb\<id>`, and an AF_UNIX
  path on Windows has at most 107 bytes. When these paths would be too
  long, the runtime folder is `%LOCALAPPDATA%\sp`.
- The API is the named pipe
  `\\.\pipe\sandpitd-<sid>-<the first 8 hex digits of SHA-256(runtime folder)>`
  (`paths.PipeName`). The runtime folder goes into the hash in lower case.
  The access list gives access only to the user and to LocalSystem. The
  pipe refuses clients on other computers (`PIPE_REJECT_REMOTE_CLIENTS`),
  and its first instance needs a new name, so a second daemon cannot
  listen on it.
- The peer check of each connection (`winsec.Info.CheckSameUser`) refuses
  a restricted token, an AppContainer token and a token below the Medium
  integrity level. So a jailed helper of the same user cannot use the API.
  The daemon also denies all access to its process and its threads to
  the SID `RESTRICTED`, which the token of each helper has.
- A workspace path `C:\Users\me\src\app` is `/c/Users/me/src/app` in the
  guest (`workspace.GuestPathFor`). A UNC path, a device path and a path
  with a data stream are refused.

### The helper and its jail

- The driver starts `sandpit-vmm openvmm --config vmm.json` (package
  `vmm/openvmm`) with `winjail.Start`. The token of the helper is a
  restricted copy of the token of the daemon, with no privileges except
  `SeChangeNotifyPrivilege`, and with the Administrators group as
  deny-only.
- The helper is in a new job object. The job lets 2 processes run (the
  helper and `openvmm.exe`), limits the memory to the guest memory plus
  1 GiB, and ends all its processes when its last handle closes. The helper
  of a sandbox gets the only handle to its job, so the sandbox runs on when
  the daemon stops. The daemon keeps the job of a builder VM or an export
  VM, so such a VM ends with the daemon.
- The helper gets only `SYSTEMROOT` and the value of its job handle from
  the environment.
- With the setting `microvm.windows_appcontainer` (off by default), the
  helper also runs in an AppContainer with no capabilities. With no
  AppContainer, the helper keeps the file access of the user, and
  `Check` reports the limited feature `helper-jail`.

### OpenVMM and the guest

- The helper starts `openvmm.exe` with the environment `OPENVMM_LOG=warn`
  and `SystemRoot`, no console window, and a pipe as its standard input.
  `openvmm.exe` stops the VM when its standard input ends. The exit code
  0 is a power off, 3 is a guest reset and 4 is a guest crash.
- The command line never has a network card, a management socket
  (`--rpc`), a display or Hyper-V enlightenments. The helper makes no
  listener for vsock connections that the guest starts.
- Each connection to the agent socket goes to vsock port 1024 through the
  hybrid vsock socket of `openvmm.exe` (`CONNECT 1024`).
- OpenVMM has no network card that sends all frames to one peer on the
  host. So `sandpit-init` makes the TAP device `eth0`, and sends its
  Ethernet frames over vsock port 1025 (`NetVsockPort`). Each frame has a
  length of 2 bytes (big-endian) and 14 to 1,514 bytes of data
  (`ReadNetFrame` and `WriteNetFrame`). The helper gives the connection to
  its network stack (`netstack.LinkStream`), and connects again when the
  connection ends.
- The guest kernel is `<LibDir>\guest\<arch>\vmlinux` on x64, or `Image`
  on Arm64. The setting `microvm.kernel_path` can name another file.
  `openvmm.exe` comes from `microvm.openvmm_path`, else the folder of the
  daemon, `PATH` and `LibDir`. The daemon gives as `LibDir` the first of
  `..\lib`, `lib` and the folder of `sandpitd.exe` that has the kernel.
- `Check` checks the architecture, the binaries, the kernel, the guest
  tools and the folders. Then it runs `sandpit-vmm openvmm --probe` in the
  jail of a helper. The probe checks WHP and `openvmm.exe`, boots a test VM
  and checks its own jail.

### Other parts of the host

- File events: one folder handle for each root, with
  `ReadDirectoryChangesW`. A full buffer (64 KiB) gives an overflow, and
  the guest replays the root.
- SSH agent: the default agent is the named pipe
  `\\.\pipe\openssh-ssh-agent`. The setting `ssh_agent.socket` can name
  another pipe.
- System proxy: when `network.upstream_proxy` and the proxy variables are
  empty, the gateway uses the proxy settings of the user
  (`WinHttpGetIEProxyConfigForCurrentUser`). It does not run a proxy
  script (PAC). On macOS, the daemon reads the output of `scutil --proxy`
  (`internal/daemon/macproxy.go`).
- Secrets: Credential Manager keeps the secrets. A value of more than
  1,800 bytes goes in more items, and the main item holds a header with
  the SHA-256 of the value. When Credential Manager does not work, for
  example in an OpenSSH logon, the file store is encrypted with DPAPI
  (`file+dpapi`).
- Service: the value `Sandpit Daemon` in the Run key of the user starts
  the daemon at login (see
  [Daemon settings, CPU use and stop](#daemon-settings-cpu-use-and-stop)).
- Installer: the MSI (`packaging/windows/sandpit.wxs`) installs into
  `%ProgramFiles%\Sandpit`: the programs and `openvmm.exe` in `bin`, the
  guest files in `lib\guest\<arch>`, and the licences in `licenses`. The
  feature `WHP` turns on the Windows feature `HypervisorPlatform`. The
  Restart Manager does not stop running helpers, because a stop ends the
  sandboxes.

### The Windows spike and the fallback rule

The spike (`scripts/windows/spike.ps1`, see
[Windows spike](windows-spike.md)) checks OpenVMM on a real Windows host
before the backend can ship. It has not run yet, so its results are "not
run". The backend follows this rule when a check fails:

| Result of the spike | Decision |
| --- | --- |
| S2 or S6 fails because virtio-fs does not work | Boot from an initrd. Use `--virtio-9p` for the shares. |
| S3 fails because virtio-vsock does not work | Use `--hv --vmbus-vsock-path`. The guest kernel then needs `CONFIG_HYPERV` and `CONFIG_HYPERV_VSOCKETS`. |
| S4 is too slow | Add a `stream:` network endpoint to OpenVMM, and offer the change upstream. |
| S1 or S3 fails and has no fix, or OpenVMM crashes | Use WSL 2 with gVisor: a Linux daemon in the WSL distribution `sandpit`. The CLI marks the backend as limited, because all sandboxes share one VM. The Host Compute Service (HCS) is the second fallback. |
| S7 (a) fails | The openvmm backend cannot ship. Keep the Windows release jobs off. |
| S7 (b) passes, and only the control sees the probe credential | `microvm.windows_appcontainer` can be on. |
| S7 (b) fails | Keep `microvm.windows_appcontainer` off. |
| S9 fails on Arm64 with `--device-tree` | Try `-Acpi`. When no mode works, Windows on Arm64 has no microVM backend. |

Sandpit does not build a fallback until the rule selects it.
`docs/design/windows-spike.md` is the source of the rule and of the
results.

## Kits

Package `kits` reads and composes kits of the Kit Specification v3. It
uses the library of the specification (`github.com/docker/sandbox-kit-spec/v3`,
the version `kits.SpecVersion`) for the grammar, the resolution, the
assembly and the fetch. Sandpit has no kit grammar of its own. All kit
data is untrusted: each read has a limit, and each error is clean.

### Store and composition

- A kit is an OCI image with a descriptor in the manifest annotation
  `vnd.docker.sandbox.kit.descriptor`. The template store keeps the pulled
  kits. The daemon accepts a registry reference or an `oci-layout:`
  reference, and refuses a kit folder. The CLI builds a kit folder first,
  in a builder sandbox (`sandpit kit build`).
- A create with kits checks the references, the arguments and the kits
  that the organisation policy allows. Then it pulls each kit that the
  store does not have, and composes the kits (`kits.Compose`). The
  workload kit gives the image, and the mixin kits add to it.
- The composition holds the composed image, the selected declarations, a
  deterministic lock and the permission surface. The template store
  records the composed image (`CommitAssembled`). That image is the
  template of the sandbox.
- The daemon keeps the kit state (`kits.KitState`) in `kit.json` in the
  data folder of the sandbox, with mode 0600. Each start restores the
  composition from the kit state, and selects nothing again. A restart
  keeps the lock. A recreate (`sandpit recreate`) resolves the references
  again, asks only for the widenings, and makes the root disk again. The
  sandbox keeps its ID, its name, its workspace, its volumes and its
  Docker data.

### Handlers

- Each capability type has a handler (`kitHandler` in
  `internal/sandbox/kits.go`). Each file `kit_<name>.go` registers its
  handler in an `init` function. A handler claims its types (`kits.Claim`)
  only when it can apply them on this host. `GET /v1/system/info` lists the
  claimed types in `kit_capabilities`.
- A `kits.Selector` accepts the requests of the claimed types that the
  create does not turn off. The library refuses a required request that
  the selector refuses, and skips an optional one. Thus a kit that
  requires a type with no handler stops the create with the reason
  `kit_capability_unsupported`.
- A handler gets these calls for each sandbox that selects one of its
  types: `Prepare` before the root disk exists, `Started` after the kit
  phases of each start, `Stopped`, `Removed`, `Recreate`, and `Recovered`
  when a new daemon finds a running sandbox. Each call holds the operation
  lock of the sandbox. A handler with a `Phase` method also applies the
  host part of each kit phase.
- A type that needs the guest agent has a feature in the hello answer (see
  [Protocol](#protocol)). Before it uses the guest part, the handler checks
  the feature. With no feature, the start usually fails with
  `unavailable`, and the error names the type.

### Kit phases

Each start of a kit sandbox runs these steps (`internal/sandbox/kitphase.go`):

1. The policy step of the install phase, before the guest boots. The
   handlers apply the network rules and the credentials of the install
   phase.
2. `kit.install` in the guest: the install hooks run. The time limit is
   30 minutes.
3. The policy step of the runtime phase. The rules and the credentials of
   the install phase go, and those of the runtime phase apply.
4. `kit.start` in the guest: the guest agent writes the kit files, runs
   the startup hooks and starts the workload. The time limit is 10
   minutes.

Steps 1 to 3 run only until the install is complete. Then the kit state
has the phase `runtime`, and a restart runs only the policy step of the
runtime phase and step 4. A recreate sets the phase back, so the install
runs again. Each step sends a `kit.phase` event when it starts and when it
ends. A step that fails stops the sandbox, which gets the error state. The
hooks of a kit always run in the guest, never on the host.

The sandbox has the state `starting` until step 4 ends. A stop or a forced
remove ends the context of the steps (`bootContext`). A daemon that stops
during the steps leaves the sandbox running in the state `starting`, and
the next daemon goes on (`resumeStart`). It calls the steps again: the
guest agent keeps the results of `kit.install` and `kit.start` for one
boot, and a second call waits for the first one.

The policy engine applies only the kit rules of the current phase
(`Engine.SetKitRules` and `SetKitPhase`, see `internal/policy/kit.go`).
The kit rules cannot widen the organisation layer, and cannot open the
built-in blocks. The default deny of the kits replaces the preset. In the
install phase, the default deny asks nobody, so an install never waits
for a person. In the runtime phase, with approvals on, the user is asked.

### Grants and approvals

- The permission surface lists the hosts, the credentials, the ports, the
  host paths and the other services of the selected requests. A grant
  (`kits.Grant`) records a surface that the user accepted for a set of
  kits. A widening is an entry of the surface that the grant does not
  cover.
- The identity of a kit is its repository, with no tag and no digest.
  Thus the store compares the surface of a new version of a kit with the
  grant of the old version, and the user approves only the widenings. The
  grant ID is the first 12 hex digits of the SHA-256 of the identities.
- The `GrantStore` keeps the grants in `kit-grants.json` with mode 0600.
  The file is trust data. A file that is not valid gives `ErrGrantFile`,
  and the daemon trusts no grant in it.
- When approvals are on, a create with widenings asks a kit approval. The
  answer `once` allows the create. The answer `always` also stores a
  grant. An answer can turn off optional types. When approvals are off,
  the create fails with the reason `kit_approval_required`. To answer a
  kit approval or to store a grant, the token needs the `admin` scope.
- The surface and the kit state hold argument values, which can be
  private. No log, event or error has them. `KitState` gives a copy with
  `RedactedValue` in place of each value.

`test/kittck/adapter` runs each step of the runtime suite of the
specification with the CLI and the Go SDK. `scripts/kit-tck.sh` runs both
suites (see
[The kit conformance suites](../dev/testing.md#the-kit-conformance-suites)).

## API tokens and scopes

- Package `tokens` keeps the API tokens in `tokens.json` with mode 0600. A
  token value is `sandpit_<id>_<secret>`. The ID has 16 characters of
  lower-case base32 and is public. The secret has 43 characters of
  base64url (32 random bytes). The file holds only the SHA-256 hash of
  each value. `Store.Create` gives the value once, and `Store.Verify`
  compares the hashes in constant time. An ephemeral token, for example the
  token of `sandpit mcp serve`, stays in memory only.
- A token has one scope: `read`, `run` or `admin`. Each scope includes the
  scopes below it. A `run` token can also have roots: the host folders
  that it can use as a workspace or a mount.
- Each operation of `api/openapi.yaml` has the extension
  `x-sandpit-scope`. The server reads the scopes from the spec that
  `pkg/api` embeds (`internal/server/scopes.go`). A route with no valid
  scope needs `admin`, so that a mistake fails closed.
  `TestEveryOperationHasScope` checks the spec, and `make docs` writes the
  table of the scopes to `docs/api-scopes.md`.

### The request order

The handler of the daemon runs these steps for each request
(`internal/server/auth.go`):

1. `logRequests` keeps the transport, the token ID and the route of the
   request. At the end of a remote request, it writes a log line.
2. `authenticate` finds the principal: the transport of the connection
   and the token in the header `Authorization: Bearer <token>`. The daemon
   never reads a token from a query. On the local socket, a request with
   no token has the `admin` scope. On the remote socket, on the TLS
   listener and on the HTTP listener, each request needs a token. A missing
   or bad token gives 401 `unauthenticated`.
3. `refuseBrowsers` refuses a request with an `Origin` header or a
   `Sec-Fetch-*` header. It runs after the authentication, so the limit of
   the failed authentications also counts a web page that has no token.
4. The idempotency cache. It runs after the authentication, so a kept
   answer never goes to a caller that did not authenticate.
5. The router, then `authorize`. A scope that is too low gives 403
   `forbidden` with the reason `insufficient_scope`.
6. The handler, with its own checks. Below `admin`, `authorizeCreate`
   refuses SSH agent forwarding, a template or a kit from host files, and
   the host paths of the kit options. Each host folder of the request must
   be in the roots of the token. `authorizePublish` accepts only a
   loopback host address, and `authorizePull` accepts only a registry
   reference.

Other rules of the authentication:

- A revoke of a token cancels the requests of that token that still run.
- 20 failed authentications from one source in one minute block that
  source for 30 seconds (503). A source is one address on the TLS
  listener, or the remote socket or the HTTP listener as a whole. The local
  socket has no limit. Behind a tunnel, all clients have one address, and
  each program on the computer can send bad tokens. So a block of the HTTP
  listener does not refuse a request with a valid token. The log has one line
  for the block. It has the requests that the block refuses only at the debug
  level, so that a program with no token cannot fill the log.
- A log line and a `token` event have at most the token ID, never the
  value. When a path looks like a token value, the log gets the route
  pattern in its place.

## Remote daemons

- The remote socket `sandpitd-remote.sock` exists when `remote.ssh` is
  on, which is the default. On Windows, it is a named pipe. It has mode
  0600 and the same peer check as the API socket. Over SSH, `sshd` starts
  `sandpit system dial-stdio` as the user of the daemon. That command
  connects its standard input and output to the remote socket. The CLI and
  the three SDKs use the `ssh` program of the system for an `ssh://` host.
- The HTTP listener runs when `remote.http.listen` is set. The settings
  accept only a loopback address, and the daemon checks the address of the
  open listener again. It has the same handler as the other listeners and
  at most 256 open connections. The daemon knows nothing about the tunnel or
  the reverse proxy in front of it, and reads none of its headers.
- The daemon sends a WebSocket ping each 30 seconds on the HTTP listener
  (`internal/server/keepopen.go`), because a tunnel or a proxy can close a
  quiet connection. `pkg/client` does not answer the ping. The WebSocket
  library sends the answer only when no write is blocked, and else it ends
  the connection after 5 seconds. A slow upload would then fail. For the
  same reason, the other transports get no ping: an older client answers it.
- For an `https://` or an `http://` host, `pkg/client`
  (`transport_http.go`) adds the extra headers of the user to each request
  to that host. It finds the answers that do not come from the daemon: a
  redirect, a web page, or an error with no JSON body of the API. They
  become a `GatewayError`, or an `UnreachableError` for a status from 500.
- The TLS listener runs when `remote.tls.listen` is set. It accepts only
  TLS 1.3 and a client certificate that the client CA signed. It has at
  most 64 open connections.
- Package `remotetls` keeps the certificates. By default, the daemon has
  its own CA with an ECDSA P-256 key. The CA certificate is valid for 10
  years, and the server certificate for one year. The daemon makes a new
  server certificate when less than 30 days remain, or when the names
  change. `remote-tls/` holds only `ca.pem` and `server.pem`. The private
  keys are the system secrets `remote-tls-ca-key` and
  `remote-tls-server-key`. The private key of a client certificate goes
  only into the client bundle.
- A client certificate of the daemon has the URI SAN
  `sandpit:token:<token ID>`. On a connection with that certificate, the
  daemon accepts only the token with that ID.
- The gateway refuses each connection from a sandbox to the port of the
  TLS listener or of the HTTP listener (rule `builtin:daemon-api`). The
  port of the HTTP listener stays reserved when the listener does not
  start. The daemon gives the same check to the sandbox manager
  (`sandbox.Options.ReservedPort`), which refuses a TCP kit host port
  (`host-port@1`) to the listeners.
- The daemon reads `remote.ssh`, `remote.tls` and `remote.http` only at its
  start. A
  remote part that does not start does not stop the daemon: the log tells
  why, and the local socket works.
- The CLI keeps its hosts in `hosts.yaml` (package `hostcreds`), with no
  token, no private key and no header value. The token, the client bundle and
  the extra headers of a host go into the keychain with the service
  `sandpit-host`. When no keychain
  works, they go into a secret file of their own, which the daemon never
  reads.

## Move

A move copies a stopped sandbox from one daemon to another daemon.
`client.Move` calls four endpoints in this order:

1. `GET /v1/sandboxes/{id}/export/manifest` on the source gives the
   manifest of the sandbox.
2. `POST /v1/sandboxes/import/check` on the target gives the import plan.
   It changes nothing. A problem in the plan stops the move.
3. `GET /v1/sandboxes/{id}/export` on the source streams the bundle. The
   export holds the operation lock of the sandbox until the stream ends,
   so the sandbox cannot start.
4. `POST /v1/sandboxes/import` on the target reads the bundle from the
   request body. The answer is 202 with an operation of the kind
   `sandbox.import`.

The bundle format is `sandpit-move/1` (package `move`). It is one tar
stream with the members in this order: the manifest
`sandpit-move.json` (at most 1 MiB), the template as an OCI layout
(optional), the disk, and the end member `sandpit-move-end.json` with the
counts. A stream with no end member, or with other counts, is truncated.
The disk has one of two forms:

- `rootfs/<path>`: the changes of the sandbox as the entries of one OCI
  layer (`backend.ChangeExporter`). The guest files of Sandpit, the mounts
  and the shadow folders are not in it.
- `disk/<16 hex digits>`: the extents of the read-write disk image of a
  microVM backend (`backend.DiskMover`). Each extent starts and ends on a
  4 KiB boundary.

The target treats the bundle as untrusted, also when it comes from a
daemon of the same user, because the layer and the disk come from a
guest:

- Package `move` checks the order, the names, the types and the sizes of
  the members, and applies its limits.
- `layoutstage.Stager` writes the template files through an `os.Root` of
  a staging folder in `import/`, with `O_EXCL`. It accepts only the names
  of an OCI layout, and checks the digest of each blob. The template
  import (`POST /v1/templates/import`) uses the same stager.
- `savelayer.Filter` checks the layer entries again, and removes the
  Sandpit CA from the CA bundles.
- `move.WriteSparse` writes the extents into a new sparse `disk.img`. The
  host never mounts a disk image: only the guest kernel reads it.
- The manager checks the free disk space before and during the read. When
  a step fails, the import removes the new sandbox, its templates and the
  staging folder. At its start, the daemon removes what a stopped import
  left in `import/`.

The rules of a move:

- The mode clone becomes the mode mountless, and the clone stays on the
  disk. A sandbox in the mode direct or review gets the workspace of the
  import, or the same path. The workspace must exist on the target.
- A start folder in the workspace becomes the same folder in the workspace
  of the target. When the target does not have it, the plan has a warning,
  and the agent starts in the workspace.
- Secret values, OAuth records, MCP definitions of the sandbox scope and
  the MCP gateway token never move. The sandbox gets new placeholders. A
  locked rule does not move, and a rule of an environment file becomes a
  user rule.
- A kit sandbox moves with its kits, their arguments and their lock. The
  target needs its own grant or approval. Kit volumes, kit host-mount
  folders and kit options do not move.
- An MCP helper sandbox cannot move.

## MCP gateway

### Definitions

Package `mcpdef` keeps the MCP server definitions in `mcp.yaml` with mode
0600. A remote server has a URL. A local server has a command, and it
runs in a helper sandbox, never on the host. A definition has the scope
`global` or the name of one sandbox. In a sandbox, a definition of the
sandbox scope replaces a global definition with the same name. The file
holds no secret value: a definition names a secret, and the gateway reads
the value when it connects. The gateway serves only a definition that is
approved and enabled. A new definition from the user is approved at once.
A definition from an environment file waits for an approval, unless it
does not change an approved definition. A change of the `forward` list
waits for an approval too.

### The route in the guest

The gateway serves the MCP gateway of each sandbox at
`mcp.sandpit.internal:8811`, which is the gateway address in the guest
(`internal/gateway/mcp.go`). The route is plain HTTP/1.1 on the private
link. The handler checks the `Host` header, the `Origin` header and the
token of the sandbox. Each sandbox that is not a helper has its own MCP
gateway token. The guest gets the URL in `MCP_GATEWAY_URL` and the token
in `MCP_SENTINEL_TOKEN_NAME`. An agent with an MCP adapter gets the entry
`mcp-gateway` in its configuration file (see `internal/agents/mcp.go`).
The token of one sandbox does not work in another sandbox.

### The broker

Package `mcpgw` is a broker on the host. It ends the MCP protocol on both
sides, with the Go SDK of MCP:

- The guest side is one MCP server for each sandbox, with the routes
  `/mcp` (the tools, prompts and resources of all servers of the sandbox)
  and `/mcp/<server>` (one server).
- The upstream side is one `Upstream` for each server of a sandbox for the
  requests with no session, and one for each server that a guest session
  uses. A remote server gets an HTTP upstream through the
  `UpstreamTransport` of the gateway, so the network policy of the sandbox
  applies to it. A local server gets a stdio upstream in a helper sandbox.
- The broker treats each server as untrusted. It checks each listed item
  against its limits (for example 512 tools for each server, 64 KiB for a
  schema), and it makes each result again with only the fields of the MCP
  specification. It applies `tools_allow`, `tools_deny` and `tool_prefix`.
- The host adds the credentials of a remote server to each request, so
  the guest never sees one. The broker removes the secret values from each
  result (`credentials.Scrubber`). The credential bindings of the sandbox
  get the same misuse check as in the proxy.
- The broker writes one audit record for each call to a tool, a prompt or
  a resource. It never puts a request body, a result body, an argument or
  a header value in a log, an error or a record.

### Guest sessions

A guest client that starts with `initialize` gets a session
(`internal/mcpgw/session.go`). Through the session, the broker passes the
list-changed notifications of the servers to the guest, asks the guest
for its roots, and passes the sampling and elicitation requests of a
server when its definition lists them in `forward`. A forward has limits:
10 requests a minute, 1 MiB for each request, and 4 requests in progress
for each session.

A sandbox has at most 16 sessions. A session ends when the guest deletes
it, after 30 minutes with no request, and when the sandbox stops. A
request with an unknown session ID gets 404, so the client starts a new
session. A request with no session ID goes to a stateless MCP server, so a
client that does not keep a session still works, with no notifications.

### Helper sandboxes

- `EnsureHelper` makes the helper of a local server for a running parent
  sandbox at the first use. The name is `<parent>-mcp-<server>`, cut and
  with a hash when it is too long. Only `EnsureHelper` sets the helper
  labels: a create request with these labels is refused.
- A helper is mountless and uses the shell agent. It has the backend of
  its parent, and the image of the server or the template of the shell
  agent. It has no Docker Engine, no SSH agent, no BROWSER shim and no
  registry mirror. Its rules are the rules of its template and the
  `network_allow` patterns of the server, not the rules of the parent. It
  binds only the secrets that the server names, and its secret scope is
  its own name.
- The broker runs the command of the server in the helper with no
  terminal, and speaks MCP over its standard input and output. A stdio
  server gets one process for each session that uses it, at most 4.
- A helper stops when its parent stops, and after `mcp.helper.idle_timeout`
  with no request. A helper goes when its parent goes. A check runs every
  15 seconds, so a helper also follows a parent that stopped by itself.

## MCP server

`sandpit mcp serve` (package `mcpserve`) is an MCP server for an MCP
client on the host, for example an orchestrator agent. It is a client of
the daemon API, and does not import the packages of the daemon.

- Each tool has the scope `read` or `run`. A server with a `read` token
  gives only the read tools. No tool needs `admin`, so no tool can change
  the policy or the secrets. The daemon checks the scope again for each
  request.
- With no token, the server makes an ephemeral token with the `run`
  scope, or the `read` scope for a read-only server. The token goes when
  the server stops.
- The server serves one session on standard input and output, or
  Streamable HTTP on a loopback address with a bearer token and checks of
  the `Host` and `Origin` headers.
- A sandbox that the server makes can mount a host folder only in a
  workspace root. With no roots, the server makes only sandboxes with no
  workspace.
- Data from a guest is untrusted. The server limits its size, removes
  terminal escapes and control characters, and puts it only in the fields
  of the structured result. It never logs tool arguments or results.
- A command has a time limit of 120 seconds by default and 3600 seconds
  at most. The result keeps the first 32 KiB and the last part of each
  stream, up to 64 KiB by default and 1 MiB at most.

## Organisation policy and hooks

### The bundle

Package `orgpolicy` reads a signed bundle in `paths.OrgPolicyDir()`:
`/etc/sandpit/org-policy` on Linux, `/Library/Application
Support/Sandpit/org-policy` on macOS and `%ProgramData%\Sandpit\org-policy`
on Windows. No variable changes the folder in a release build. Only a test
build (tag `e2e`) reads `SANDPIT_ORG_POLICY_DIR`.

- The bundle has the document `org-policy.yaml` (at most 1 MiB), its
  minisign signature `org-policy.yaml.minisig` (at most 4 KiB) and the
  trusted public keys `keys/*.pub` (at most 16).
- Only an administrator can change the folder. The package checks the
  owner and the mode of the folder and its files, and the size of each
  file. Then it checks the signature over the exact bytes of the document,
  and only then parses the document. The trusted comment of the signature
  must start with `sandpit-org-policy`. An unknown key is an error.
- The state file `org-policy.json` keeps the serial of the last valid
  bundle, and the daemon refuses a lower serial. The user can change that
  file, so the expiry date (at most 400 days after the issue date) is the
  real limit of a bundle.
- The watcher checks the folder at each file event, every 30 seconds, at
  `SIGHUP` and at a reload through the API. It checks a bundle that is not
  valid again after 2 seconds, because a deploy can be half done.

A bundle that is not valid or that expired makes the daemon fail closed:
the policy engine denies all network traffic, and the manager refuses new
sandboxes and each start. Running sandboxes keep running, with no network.
The daemon sends an alert 7 days before the expiry.

### The organisation layer

The daemon converts the document into the organisation layer of the
policy engine (`Engine.SetOrg`, `internal/policy/org.go`), and gives its
limits (`orgpolicy.Constraints`) to the manager. The layer is step 1 of
each decision:

- A deny rule of the organisation always wins.
- The decision hooks of the organisation decide a destination that no
  organisation rule matches, before all local rules.
- In the closed mode, only a destination that the organisation allows can
  pass. The gateway and the host services keep their built-in rules.
- The HTTP allow rules of the organisation narrow each request to their
  host. Local HTTP rules can narrow it more.
- A forced preset replaces the preset of the user, and a local preset can
  never be wider than the maximum preset.
- With approvals off, a decision that would ask is a deny.

A local rule, a preset, a setting, an approval or a kit cannot widen the
layer. A local deny rule can still narrow it.

### Hooks

The settings file adds the lifecycle hooks and the decision hooks. The
organisation bundle adds decision hooks. A kit, an environment file or an
API call never adds a hook.

- A hook program runs with no shell. Before each run, it must pass
  `policy.CheckHookFile`: an absolute path to a regular, executable file.
  The file, its folder and the folder of the file after the symbolic links
  must belong to the daemon user or to root, and the group and other users
  must not be able to write to them.
- A hook gets only an allow-list of the daemon environment
  (`policy.HookEnv`), `SANDPIT_HOOK=lifecycle` or
  `SANDPIT_HOOK=decision`, and the variables of the event. It never gets a
  secret, a token or a proxy setting from the daemon.
- `Engine.DecideDNS` asks the decision hooks also for a DNS query, but
  only for a name that no rule lets resolve. Thus a hook can widen the DNS
  filter, but never narrow it.

## Event sinks and OCSF

Package `sinks` sends a copy of the daemon events to event sinks: a JSON
lines file (`jsonl`), a syslog server (`syslog`, RFC 5424 over UDP, TCP,
TLS or a Unix socket), OpenTelemetry logs (`otlp`, over HTTP with protobuf
or JSON, or over gRPC) and JSON lines in HTTP POST requests (`http`). A
sink has the format `sandpit` or `ocsf`.

- The manager has one buffered subscription to the event bus (65536
  events). Each sink has its own bounded queue (10000 events by default)
  and its own worker. When a queue is full, the sink drops the oldest
  event and counts it. Thus a slow sink never blocks the bus, the gateway
  or another sink.
- A worker sends batches of at most 512 events, at the latest 1 second
  after the first event. After a failure, it waits from 1 second up to 60
  seconds. After 5 minutes of failures, the manager sends the alert
  `event-sink`, then at most one alert every 10 minutes.
- The `sandpit` format gives the event as `GET /v1/events` gives it, with
  only the data fields that the package allows. A record over 64 KiB
  becomes a short record with `"truncated": true`.
- The sinks of the organisation bundle come first and are locked. A sink
  of the settings with the same name does not run. While the bundle is not
  valid or expired, the sinks of the last valid bundle keep running.
- The credential headers of the `otlp` and `http` sinks are system secrets
  with the name `sink-<name>`. No record, log, status or alert has a
  header value.
- A reload applies the sinks again. A sink that did not change keeps
  running. A sink that changed starts again with an empty queue.
- When the daemon stops, the gateway, the MCP gateway and the audit log
  first write the summary records that are open (`audit.Limiter` and
  `credentials.MisuseLimiter`). Then the sinks stop, so that they have the
  same counts as the policy log.

Package `ocsf` maps the policy log and the events to records of OCSF
1.10.0. `GET /v1/policy/log/ocsf`, `GET /v1/events?format=ocsf` and the
sinks with the format `ocsf` use it. The classes are 4001 Network
Activity, 4002 HTTP Activity (also each MCP record), 4003 DNS Activity,
2004 Detection Finding (alerts and credential misuse), 3002
Authentication (`token` events), 3004 Entity Management (approvals and the
organisation policy), 6002 Application Lifecycle (`sandbox.state`) and 0
Base Event. The package reads the data of an event into structs of its
own, so only the fields that it names go into a record. It cleans each
text value and cuts it to a length limit. `TestOCSFSchema` checks the
records against the schema in `internal/ocsf/testdata`, and
`ocsf-drift.yml` compares that schema with the published one each week.

## Credential helpers

A credential helper is a program `sandpit-credential-<name>` that gives
secret values to the daemon (package `credhelper`):

- The daemon runs the helper with the arguments `[path, verb]` and no
  shell. The verbs are `get`, `list` and `version`. The request is JSON on
  standard input, so the key never shows in the process list. The answer
  is one JSON object on standard output, with a size limit. The exit codes
  are 0 (success), 2 (no value for the key), 3 (a login is necessary) and
  4 (a bad request).
- The daemon looks for the helper in the folders of
  `credential_helpers.dirs` (default `<config>/helpers`), then in the
  folder of the daemon binary. The file and its folder must belong to the
  daemon user or to root, and the group and other users must not be able
  to write to them.
- The helper gets only `PATH`, `HOME`, `XDG_RUNTIME_DIR` and
  `DBUS_SESSION_BUS_ADDRESS` (and some system variables on Windows), the
  variables that `credential_helpers.pass_env` names, and
  `SANDPIT_CREDENTIAL_HELPER=1`.

The helper `exec` (`credhelper.ExecName`) is a part of the daemon. Its keys
name the commands of `credential_helpers.commands`. The daemon runs a command
with the environment, the time limit, the output limit and the process group
of a helper. The output with no line end is the value. The key is in
`hostOnlyKeys` of `internal/config/keys.go`, so a remote client cannot change
a command.

`secrets.HelperStore` wraps the secret store. The reference file
`secret-helpers.json` (mode 0600) names the helper and the key of each
helper secret, with no value. Thus each reader of the store (the
credential injection, the custom secrets, the kit credentials and the MCP
credentials) gets the helper values with no change:

- A `get` of a helper secret runs the helper, with one call at a time for
  each secret. The value stays in memory for the cache time, but never
  after the `expires_at` time of the helper. It never goes to disk. An
  error stays for 10 seconds.
- An error of a helper belongs to its secret. The injector keeps it in the
  value of the binding (`SecretError`), and the proxy answers 502 only for
  the hosts of that binding. `HelperStore` also keeps the last state of each secret for
  `GET /v1/secrets`.
- A `PUT` of a link runs the helper one time, so that the user sees the error
  at once.
- A failed call gives a log line and the alert `credential-helper` with
  the helper, the scope, the name and the exit code. They never have the
  key, the value or the output.
- The organisation policy can limit the helpers (`secrets.helpers`).

The built-in helpers (package `credhelper/builtin`, programs
`cmd/sandpit-credential-*`) are `1password`, `vault`, `aws`, `gcp` and
`azure`. Each one runs the command-line tool of its manager with a fixed
argument list and no shell, and reads the output of the tool. The tools
take the parts of the key as arguments, so the process list shows the key
while a tool runs, but never the value. On Windows, a helper refuses an
argument with a character that `cmd.exe` reads, because `az` and `gcloud`
are batch files. The release puts the helpers next to `sandpitd`.

## Rate limits of bindings

The setting `credentials.rate_limits` gives a rate limit to a credential
binding (`internal/credentials/ratelimit.go`). The key is a service, a
custom secret, `kit:<name>`, `mcp:<server>`, or `*` for each other
binding. The value is `N/s`, `N/m` or `N/h`, with N from 1 to 999999.

- One `RateLimiter` keeps a token bucket for each sandbox and binding. The
  proxy of the gateway and the MCP gateway share it. A bucket starts full.
- A request into which the gateway writes the value of a binding takes one
  request from the bucket of that binding. For a request with more than
  one binding, each bucket must have a request, else the request takes
  from no bucket (all or nothing). The proxy finds the bindings of a
  request first (`Values.Prepare`), and takes from the buckets before it
  sends the request.
- Over the limit, the proxy answers 429 with `Retry-After`, and the audit
  log gets a deny record with the rule `builtin:credential-rate-limit`.
  The MCP gateway gives the guest the error -32003. The daemon sends the
  alert `credential-rate` at most once a minute for each sandbox and
  binding.
- The limiter reads the settings for each request, so a change has an
  effect at the next request. The buckets are in memory only. A restart of
  the daemon fills them, and a `sandbox.state` event of a removed sandbox
  drops them.

## Driver plug-ins

A driver plug-in is a separate program that gives the daemon a backend.
`pkg/driverplugin` is its SDK. The protocol is gRPC over
`hashicorp/go-plugin`, and
`pkg/driverplugin/proto/sandpit/driver/v1/driver.proto` defines it. The
protocol mirrors the Go interface of the built-in drivers.
Package `internal/backend/plugin` is the host side:

- The setting `drivers.plugins` gives the name, the path, the SHA-256
  digest and the arguments of each plug-in. The daemon refuses a program
  with another digest.
- The program starts with a clean environment: a fixed `PATH`, and only
  `HOME`, `TMPDIR` and `XDG_RUNTIME_DIR` of the daemon (other system
  variables on Windows).
- The plug-in must serve gRPC on a Unix socket in a new folder in
  `plugins/`. On Windows, go-plugin has no Unix sockets, so the daemon
  accepts a TCP address on the loopback interface. Each start gets new
  certificates for mutual TLS (go-plugin AutoMTLS). Both sides limit the
  size of each message and check its fields.
- The daemon watches the process. When the process stops, or fails the
  gRPC health check 3 times, the daemon sends the alert `driver-plugin`
  and starts the program again, at most once in the restart window.
- The plug-in starts one helper process for each sandbox
  (`pkg/driverplugin/helperkit`). The helper serves the helper protocol of
  the daemon on a socket in the runtime folder of the sandbox. The daemon
  connects to that socket and to the guest agent socket itself, so the
  data of a sandbox never goes through gRPC. The helpers and the guests
  keep running when the plug-in or the daemon stops.
- The daemon treats the plug-in as trusted code, but it checks all data
  from it. Each endpoint must be a socket in the runtime folder of the
  sandbox, with no symbolic link in the path, and the hello of the helper
  must name the plug-in. All text from the plug-in is clean before it goes
  into an error, a log line or an event.
- The standard error of the plug-in goes to `plugins/<name>.log` (at most
  1 MiB, and one older file `<name>.log.1`). The daemon log never gets the
  arguments of the plug-in.
- The optional capabilities of a plug-in (`base_disk`,
  `device_disk_limit`, `disk_build` and `tree_remove`, and the optional
  interfaces for changes, review and disk moves) turn on the matching
  interfaces of the backend. A plug-in with no `shadow_file` never gets a
  shadow file: the create fails.

`gvisorplug` is a test plug-in that serves the built-in gVisor driver over
the protocol. It is not in a release.

## SSH endpoint and editors

The guest agent is the SSH server of the sandbox (`ssh-server.serve`). It
listens on no socket in the guest or on the host:

- An API client asks for a connection (`GET
  /v1/sandboxes/{id}/ssh/connect`, a WebSocket, scope `run`). The daemon
  opens a guest stream on the forward session, and copies the bytes of
  the SSH connection in both directions. It does not read them: SSH
  encrypts them from end to end. `GET /v1/sandboxes/{id}/ssh` (scope
  `read`) gives the users and the public host key.
- Each sandbox has its own ed25519 host key in `ssh_host_ed25519_key` in
  its data folder, with mode 0600. The daemon makes it at the first use,
  and keeps it while the sandbox exists, so a client can pin it. The key
  goes to the guest agent in each request, and never into a log, an event
  or an error.
- The server accepts only the method `none`, for the agent user and root.
  The access check of the API is the authentication. It accepts session
  channels (a shell, a command or SFTP) and `direct-tcpip` to a loopback
  address of the guest. It refuses remote forwards, agent forwarding and
  X11.
- The SFTP server runs in a child process (`sandpit-init` with the program
  name `sandpit-sftp-server`). The child changes to the SSH user and sets
  `no_new_privs`, so each file access has the permissions of that user.
- Each connection gives an `ssh.session` event when it opens and when it
  closes, with the byte counts and no content.

`sandpit editor` (package `editor`) opens a sandbox in an editor of the
table `editor.Editors`, for example VS Code, Cursor or Zed, over this
endpoint:

- Each sandbox gets the host alias `<name>.sandpit` in the SSH
  configuration of Sandpit (`<config>/ssh/config`, mode 0600). The
  `ProxyCommand` is `sandpit editor proxy NAME`, which connects its
  standard input and output to the SSH endpoint (`client.DialSSH`).
- The public host key goes into `<config>/ssh/known_hosts`, and `ssh`
  checks it (`StrictHostKeyChecking yes`). `ssh` offers no key and no
  password, and forwards no agent.
- After the entries of the sandboxes, the file has one block for the new
  sandboxes of each daemon (`Host *.sandpit`, not on Windows). Its
  `ProxyCommand` is `sandpit editor proxy --alias -- '%h'`, which finds the
  sandbox of the host alias. The pattern excludes each name with a single
  quote, so the shell of the `ProxyCommand` reads no part of a name.
- `sandpit editor proxy` writes the entry and the host key of the sandbox
  before it connects, when the files do not have them. `ssh` reads the
  `known_hosts` file after the first bytes of the server, so it finds the
  new key.
- `~/.ssh/config` gets one `Include` line, only after a question. The
  package never changes a `~/.ssh/config` that is a symbolic link.
- The editor gets the folder as one argument, never through a shell:
  `--folder-uri` for VS Code and Cursor, and an `ssh://` URL for Zed.

## Clipboard of a terminal session

The CLI joins the clipboard of its computer with a TTY session
(`internal/cli/clipboard.go`):

- Package `osc52` takes the clipboard sequences out of the output, before the
  terminal gets it. It drops each read. It gives the texts of the writes to
  the CLI, which follows `clipboard.copy`.
- Package `hostclip` runs the clipboard programs of the computer. With no
  program, the CLI writes the sequence again in a form of its own.
- In an agent session, the reader of the input looks for Ctrl-V in each form
  of a key, and for an empty paste. Only then `hostclip` reads the image. The
  CLI sends it with the files API and gives the path to the agent as a
  bracketed paste. This needs no program in the guest, and it is the same for
  each agent.

## Display

A sandbox can have a virtual screen (`--display`). The package `display`
has the size limits, the viewer limit and the RFB handshakes. The daemon,
the guest agent and the CLI use it. The display is not a kit type.

- The guest agent starts TigerVNC `Xvnc`, or `Xvfb` with `x11vnc`, on the
  X display `:99`. The VNC server listens on `127.0.0.1:5999` in the guest
  and asks for no password. The guest agent starts the server again when
  it stops, with a back-off.
- After the server, the guest agent starts the window manager Openbox when
  the image has it, with its own configuration file
  (`/run/sandpit-openbox.xml`). A window manager that fails does not
  change the state of the display.
- An API client asks for a connection (`GET
  /v1/sandboxes/{id}/display/connect`, a WebSocket, scope `run`). The
  daemon opens a guest stream (`display.connect`) and copies the RFB bytes
  in both directions. It does not read them. `GET
  /v1/sandboxes/{id}/display` (scope `read`) gives the size, the state and
  the number of viewers.
- A sandbox has at most 4 viewers at the same time
  (`display.MaxViewers`). One more viewer gets the status 429.
- The state and the error text come from the guest, so the daemon checks
  and cleans them.
- Each viewer gives a `display.connected` and a `display.disconnected`
  event with no screen data. The second one has the byte counts.
- `sandpit display NAME` listens on a loopback address of the host. It
  asks the viewer for a random password (VNC authentication), and connects
  to the guest with no password.
- The desktop app shows the screen with noVNC. The page opens no socket:
  the bound `DisplayService` opens the connection, and
  `desktop/internal/bridge` carries the bytes to the page.

[Show the screen of a sandbox](../display.md) tells how to use the display
and lists the security limits.

## Terminal dashboard and SDKs

`sandpit tui` (package `tui`) is a Bubble Tea program. It gets all its
data from the daemon API, as the CLI does: one event stream for live
changes, and a list of the sandboxes with their CPU and memory use at a
fixed interval. Names, paths, host names and messages can come from a
guest. The dashboard shows each such text only after `termtext` cleans
it. The dashboard and the desktop app make a rule from a record of the
network log with the same package (`recordrule`). The rule is always for
the exact host and port of the record, or for the exact address and port.

The TypeScript SDK (`sdk/typescript`) and the Python SDK (`sdk/python`)
get their types and calls from `api/openapi.yaml` (`make sdk-generate`).
Each SDK adds the transports by hand: the Unix socket, the named pipe,
mutual TLS with a client bundle, and `ssh://` through the `ssh` program of
the system and `sandpit system dial-stdio`, as in the Go SDK. The unit
tests of the SDKs use the fake daemon `test/sdkfake`.

## Execs

- A daemon exec ID is `<sandbox id>.<guest exec id>`, so the manager finds the
  sandbox from the ID. The guest exec ID is 12 hex digits, or `agent` for the
  agent session.
- The agent session is a TTY session in the agent workdir, as the agent user.
  It keeps running when no client is attached. Output goes to a 256 KiB ring
  buffer, and a new attach gets the buffer first.
- A program sets the modes of its terminal one time, for example the
  alternate screen, the mouse and the keyboard protocol. The package
  `termmode` follows these modes in the output:
  - In the guest agent, a `termmode.Tracker` reads the output that leaves
    the ring buffer. A new attach to a TTY session first gets the control
    sequences that set the same modes, and then the buffer. When output left
    the buffer and the client has the terminal size of the last client, the
    guest agent makes the terminal one line smaller for 100 ms. The program
    then draws its screen again.
  - In the CLI, a tracker reads the output that goes to the terminal of the
    user. At the end of an attach (a detach, a signal, a lost connection or
    the exit of the program), the CLI undoes only the modes that are on. It
    drops the output that comes after that. It writes nothing after SIGHUP,
    because the terminal is gone.
- A program can also change the form of the keys (the kitty keyboard
  protocol and `modifyOtherKeys`). The Go client finds the detach keys in
  each form (`pkg/client/detach.go`). It sends the start of a possible key
  after 25 ms, so that the Escape key does not wait for the next key. The
  TypeScript and Python SDKs find only the bytes of the detach keys.
- The start of a sandbox starts the agent session with the arguments that
  the sandbox keeps (`agent_args` of the create). `sandpit run` starts a
  stopped sandbox with `start_agent=false`, and then starts the agent session
  with the arguments of the run. So the daemon keeps no argument of a run,
  and the program gets the terminal size of the user from its first moment.
- `resume` of an exec adds the arguments of the resume adapter
  (`agents.Resume`). First, the daemon asks the guest agent for the files of
  a conversation (`Resume.Files`), because some agents stop with an error
  when they have none (`agent.conversation`). With no conversation, the
  agent starts a new one. Then the daemon asks a second time for a
  conversation that only a `prompt` can continue, so that the client can say
  so (`prompt_conversation`).
- `sandpit run --continue` has one way to open a conversation: `resume`. For
  a new sandbox, the CLI first copies the last conversation of the agent in
  the folder from the history (`continueFromHistory`), before it starts the
  agent session.
- A headless run (`prompt` or `headless`) is a normal exec with no TTY,
  beside the agent session. The command of a `prompt` comes from
  `agents.Agent.Prompt`, which `agent_run` of the MCP server uses too.
- An exec with `detach: false` starts at its first attach.
- In a TTY session, the guest agent joins the small pieces of continuous
  output (`joinReader`), because each piece costs a frame through the daemon.
  The first output after a pause goes out at once. Output that comes directly
  after other output waits for at most 2 ms.
- The attach bridge of the daemon writes to the WebSocket with no time
  limit: a slow client slows the guest stream down (flow control). The
  guest agent has three modes for a slow client:
  - The first client of an exec with `foreground` (an exec with
    `detach: false` and no TTY) holds the command. The guest agent reads no
    more of the output pipe while 1 MiB waits for this client. Before this
    client attaches, the output fills the ring buffer and then waits, for
    at most 30 seconds. When the client goes away, the command does not
    wait any more, and the next client gets its place.
  - A client of a TTY session that is 8 MiB behind loses the queue and gets
    the content of the ring buffer.
  - The guest agent disconnects each other client after 2 minutes with no
    progress or 8 MiB of queued output.
- After the exit of a command, the guest agent waits up to 2 seconds for
  the end of the output pipes, because a background process can keep them
  open. It then waits until the client has the bytes that the pipes held at
  the exit (`drainOutput`), also when the client is slow. The SSH server
  does the same.

## Agent status and notifications

The user guide is [Agent status and notifications](../agent-status.md).

### The state of an agent

- Package `agentstate` has the states and the `Tracker`. The Tracker is a
  state machine with no clock and no input or output. Its inputs are the
  reports of the hooks, the notifications in the terminal output (a
  `Filter` finds them), the output, the input of the user, the process and
  its exit code.
- The guest agent runs one Tracker for the agent session. It looks at the
  input of the session only for Enter, Esc, Ctrl-C and a choice key. It
  does not keep the input.
- `writeAgentHooks` writes the hook files before each start of the agent
  session, only for the agent programs in the `PATH`. It writes in system
  folders or drop-in folders, so that the hooks of the user and of the
  project stay. In a file that the image can also have, it changes only the
  entries that have the path of the Sandpit command. Each hook first looks
  for the command, so that a saved template also works with no Sandpit.
- OpenCode gets a plug-in of its terminal interface. The variable
  `OPENCODE_TUI_CONFIG` of the agent session names a configuration with
  the path of the plug-in. A plug-in of the OpenCode server is not usable:
  OpenCode then installs npm packages before its first start, which can
  take minutes.
- A hook runs `sandpit-agent-state hook EVENT` with the JSON of the agent
  program on its standard input. The command keeps only the event, the ID
  of the tool call and one clean line of text. It sends them to
  `/run/sandpit-browser/state/state.sock`. It writes nothing and always
  exits with 0, because many agent programs read the output of a hook.
- The guest agent takes a report only from a process of the agent session.
  An agent program that another agent program started does not change the
  state.
- The hooks of the tool calls run very often. They only look for the file
  `/run/sandpit-browser/state/waiting`, which exists only while the agent
  waits for the user, or while only a guess tells that the wait ended.
- Each runtime of the daemon keeps one `agent.state` call open. The daemon
  checks each frame: the state and the source must be known values, and
  the message is clean and short. It reads at most 20 frames in a second.
  The state is only in memory. After a start of the daemon, the first
  frame gives it again.
- The hooks of the user run at the same time as the hooks of Sandpit, and
  they can change the event. Thus `ParseHook` marks a permission request
  and the end of a task as `Pending`. The Tracker then waits for the output
  to stop, for a later report, or for the state in the terminal output. A
  pending `waiting-permission` is a guess, and it makes no notification
  (`Status.Pending`).
- An agent program that runs one prompt (`RunsOnePrompt` reads its command
  line) stays `working` until it ends. The Tracker keeps the end that the
  hooks tell, and uses it as the message of the last state.
- After an answer to a permission request, the Tracker hides the wait. When
  a later report tells that the agent still waits, the hidden wait comes
  back with its number.
- Each occurrence of a state has a number (`Seq`). A wrong guess that ends
  gives back the old number, so that no one gets a second notification.

### Notifications

- Package `notifier` reads the events `agent.state`,
  `approval.requested`, `approval.resolved` and `sandbox.state`. It
  decides if the user gets a notification, and who shows it: the desktop
  app, the daemon or an attached terminal. It publishes one
  `notification` event and runs the programs of `hooks.notify`.
- Package `tasks` calls `Options.Ended` after the last attempt of a task,
  but not after a stop by the user. The notifier then makes one notification
  with the event `finished` or `failed`. Its event has `task` and no
  `sandbox`. An attempt has no agent session, so its end has no
  `agent.state` event.
- After a start of the daemon, a state of the last minute gives a
  notification, but not when `<state>/notifications.json` has it. The state
  can have started while no daemon ran.
- The desktop app opens its event stream with `shows_notifications=true`.
  The daemon counts these streams. It ignores the parameter on the remote
  socket, on the TLS listener and on the HTTP listener.
- Package `hostnotify` shows a notification from the daemon. On Linux and
  BSD, it calls `org.freedesktop.Notifications` on the session bus, only
  through a Unix socket and with no autolaunch. On macOS, it runs
  `terminal-notifier` from a fixed path, because macOS shows notifications
  only for an app with a bundle. It does not use `osascript`: this program
  shows a notification in the name of the Script Editor, and gives no error
  when the user did not allow it. Text of the guest goes to the standard
  input. On Windows, only the desktop app shows notifications.
- The attach bridge tells the sandbox manager when the user types
  (`presence`). It keeps only the time of the last key and the focus of the
  terminal.
- `agentNotes` in the CLI is between the output of the agent and the
  terminal. It takes the notification sequences of the agent out of the
  output. It drops a sequence when the daemon told the user the same
  thing. While the agent waits, it holds the sequence until the daemon
  tells the wait. Else it writes it again, with clean text and the name of
  the sandbox. It writes only between two sequences of the output. It drops
  the sequences in the first 2 seconds of an attach, because the ring buffer
  has old ones.
- The message of the agent can have a part of a conversation. It is in the
  API and in the notifications of the user, but not in the event sinks and
  not in the OCSF records.

## Errors

Packages return plain errors. The manager returns `*sandbox.Error` with a
code. The server maps codes to HTTP status codes, and the CLI prints
`Error: <message>` and, if set, `Hint: <hint>`. CLI exit codes: 0 success,
1 command failed, 125 Sandpit error, 126 the command cannot run, 127 command
not found, otherwise the exit code of the agent or the command.
`sandpit editor proxy` exits with 255 for an error, as `ssh` does.

A feature that this version does not have gives the API code
`not_implemented` (HTTP 501), the CLI exit code 125, and the message
"<feature> is not available in this version of Sandpit." The token
middleware adds 401 `unauthenticated` and 403 `forbidden` with the reason
`insufficient_scope` (see [The request order](#the-request-order)).

## Sandbox logs

`sandpit logs` reads `<state>/sandboxes/<id>/` (`internal/sandbox/logs.go`).

- While a sandbox runs, the daemon is a client of the agent session, as
  `sandpit attach` is, but it sends no input. So the logs work with each guest
  agent. After a restart of the daemon, `state.json` tells which part of the
  output that the guest agent kept is in the log already. The daemon waits until
  this part is there, also when the guest stops for a long time in the middle of
  it. Thus a slow guest does not give the same lines two times.
- `internal/termlog` is a small terminal. A line goes to the log when it cannot
  change any more: when it scrolls off the screen, or at once for a program that
  only writes lines. When a program clears the screen and writes all its output
  again, the log gets only the lines from the first difference. A spinner or a
  menu gives no line for each picture. `sandpit logs` also shows the text that is
  on the screen now. The alternate screen gives its last picture when the program
  leaves it.
- The daemon copies the new lines of `vmm.log` each 5 seconds, before each start
  and after each stop, because a start makes a new `vmm.log`. The helper can
  write in its runtime folder, so the daemon opens the file with `os.Root` and
  accepts only a regular file. The logs are in the state folder, where the helper
  has no access.
- The recorder limits its share of the CPU. A guest that writes without end
  loses output in the log, and does not slow down the daemon.
- The API gives the logs as JSON lines. A slow reader misses entries, and gets one
  entry that tells how many.

## Logs and secrets

The daemon log is JSON lines (`log/slog`). No log, event or audit record has a
header value, a secret value or a request body. The proxy logs only the
header names that it changed. The guest chooses the host, the method and the
path of a request, so the gateway replaces each placeholder and real value of
the sandbox in them with `[redacted]` before it writes a record
(`credentials.Values.Redact`). For each proxied request, the gateway reads
the secrets once (`Injector.Load`): the request, the scrub of its response
and its record use the same values.

The proxy sends a response with no change (`DisableCompression`). For a host
with a binding, it asks for the identity coding, and
`credentials.Values.ScrubHost` checks the body. A coded body goes through a
decoder, the scrub and an encoder. The limits are 250 decoded bytes for each
compressed byte plus 256 MiB, and a zstd window of 8 MiB. When the gateway
cannot check a body, it gives a `credentials.ScrubError`: a 502 before the
header, or the end of the response after it.

Published ports, SSH agent forwarding and the file event replay follow the
same rule:

- A published port gives one debug log line for each connection, with the
  addresses, the byte counts, the duration and the reason of the end. No
  log, event or error has data of a connection.
- An SSH signature gives no data to sign and no signature in a log, an
  event or an approval. The daemon logs at most one info line each second
  for each sandbox for requests that the user does not answer.
- The file event replay logs no file paths in the guest.
- Text from the guest goes through `cleanText` and has a length limit.

The later features follow the same rule:

- Review mode: no log, event or error has the content of a file, a link
  target or a patch. An error quotes a path in an escaped form.
- OAuth logins: no log, event or error has a token, a code, a PKCE
  verifier, a state value or a placeholder. The log of a browser URL has
  only its host and its path, and `hostopen` logs the output of the opener
  with no query.
- Template save: a finding names the path and the kind of the pattern,
  never the value that matched.
- Registry mirror: no log, error or audit record has a header value, a
  credential, a token or a query string.
- Desktop app: the log filter drops the arguments and the results of bound
  calls, because an argument can be a secret value.
- openvmm: the helper cleans each line of the guest console and of
  `openvmm.exe` before it writes the line to `vmm.log`, and the log has a
  size limit.
- Sandbox logs: the log of the agent session has the text of its terminal, and so
  what the user types. It never goes into the daemon log or an event.

Kits, remote access, the MCP gateway and the other newer features follow
the same rule:

- Tokens: the token file has only hashes. A log line, an event and an
  error have at most the token ID. No error of `tokens`, `remotetls` or
  `hostcreds` has a token value, a private key or a client bundle.
- Kits: no log, event or error has an argument value, a hook output or a
  credential value. An error gives the kit reference, the phase and the
  number of the hook, and its exit code.
- MCP: the broker and `sandpit mcp serve` never log a request body, a
  result body, a tool argument or a header value.
- Credential helpers: the daemon never logs the standard output of a
  helper. It removes the key and the value from the standard error before
  it logs it.
- Event sinks and OCSF: a record has only the data fields that the package
  names. No record, log, status or alert has a header value of a sink.
- Driver plug-ins: all text from a plug-in is clean before it goes into a
  log, an event or an error. The daemon log never gets the arguments of a
  plug-in.
- SSH endpoint: the daemon does not read the SSH data. The host key never
  goes into a log, an event or an error. The guest agent never logs the
  data of a session, a command or an environment value.
- Move: an error never has a secret value, and it names a layer entry by
  its number, because the names come from the guest.
- Rate limits: the error of a request over a limit has no secret and no
  request data, so the guest can see it.

## Tests

- Unit tests in each package. Fuzz tests (`go test -fuzz`) for each parser of
  guest data: `helperproto` frames, `guestproto` frames (also the forward,
  file event, boot configuration and disk build frames), the DNS handler,
  the SNI and HTTP sniffers, the policy pattern parser, the tar extraction
  of `sandpit cp`, the SSH agent messages, the Git remote helper protocol
  and the guest text of the microVM driver. Later parsers have fuzz tests
  too: the upper layer, the review lists and the apply requests of review
  mode, the OAuth messages, the registry mirror, environment files, the
  layer of a template save, the network frames of OpenVMM and the input of
  the desktop app. The newer parsers have fuzz tests too: kit descriptors,
  kit states and grants, move bundles and OCI layouts, MCP files and
  messages, the organisation bundle, the SSH payloads, the output of the
  credential helpers, the plug-in messages, the sink frames, tokens and
  client bundles. [Fuzz targets](../dev/testing.md#fuzz-targets) lists all
  fuzz targets.
- `test/e2e` has end-to-end tests with build tag `e2e`. They need `runsc`
  (set `SANDPIT_E2E_RUNSC` or put it in `PATH`) and network access. Each
  test daemon has its own folders. `Shared` gives the daemon that most tests
  share, and `NewDaemon` gives a daemon for one test, for example a test
  that restarts the daemon. `SANDPIT_E2E_BACKEND` selects the backend, and
  `requireBackend` marks a test for one backend only.
  [Test Sandpit](../dev/testing.md#the-variables-of-the-end-to-end-tests)
  lists the variables of the tests.
- The unit tests of `internal/vmm` and `internal/vmm/krun` use a fake
  libkrun that they build with the C compiler. They check that TSI is off,
  the read-only disks and shares, and the order of the calls.
- `test/e2e/microvm_test.go` (build tags `e2e` and `linux`) has the tests
  of the libkrun backend: own kernel, disk limit (`ENOSPC`), shared base
  disk, no TSI, the helper jail, a daemon restart, and a log of free page
  reporting. They skip on other backends and with no `/dev/kvm`, unless
  `SANDPIT_E2E_REQUIRE` is set. The `e2e-libkrun` job runs the whole
  suite on libkrun.
- The tests of `internal/vmm/vz` use a fake VMM, so they also run on
  Linux. The `macos` job runs them on macOS, with the Seatbelt profile in
  a child process. `e2e-vz.yml` runs the end-to-end tests with
  `SANDPIT_E2E_BACKEND=vz` in small groups on Intel macOS runners, or on a
  self-hosted Mac (see
  [The end-to-end tests on a Mac](../dev/testing.md#the-end-to-end-tests-on-a-mac)).
- `TestKVMReviewOverlay` and `TestKVMExportVM` (package
  `backend/microvm`) boot libkrun VMs for the review overlay and the
  export VM. They run only with `SANDPIT_TEST_KVM_SMOKE=1` and the real
  libraries, in the `kvm-smoke` job of `guest.yml`.
- The unit tests of checkpoints stop a restore and a fork at each step
  (`manager.cpHook`), open the data folder with a new manager, and check that
  the old or the new state is complete. `TestCheckpointDaemonKill` in
  `test/e2e` kills a real daemon during a restore. `TestFreezeDisk` freezes a
  real file system when `SANDPIT_TEST_FREEZE_DIR` names a folder on it. No
  test boots a microVM for a checkpoint.
- The end-to-end tests of review mode, OAuth logins, template save, the
  registry mirror, environment files, labels, the daemon settings and the
  shutdown call are in `test/e2e`. The OAuth tests use fake providers
  (`fakeoauth_test.go`), the programs `fakebrowser` and `oauthclient`, and
  the setting `oauth.open_command`. So they need no real account.
- The tests of `vmm/openvmm` use a fake `openvmm.exe`, so they also run on
  Linux. The `windows` job of `ci.yml` runs the unit tests on Windows.
  The end-to-end tests also build for Windows (`harness_windows_test.go`),
  and `e2e-openvmm.yml` runs them with `SANDPIT_E2E_BACKEND=openvmm` on a
  self-hosted Windows host.
- The desktop app has Go unit tests and fuzz targets
  (`make desktop-test`), and its front end has Vitest tests.
  `desktop/test/e2e` (build tag `desktope2e`) runs the app under Xvfb
  against a fake daemon, and one test against a real gVisor daemon.
- The end-to-end tests of kits, remote daemons, move, the MCP gateway,
  `sandpit mcp serve`, the organisation policy, event sinks, credential
  helpers, driver plug-ins, the SSH endpoint, the editors and the
  dashboard are in `test/e2e`. They use local fakes: OCI layouts and a TLS
  registry for kits, a local `sshd`, two daemons for a move, a fake MCP
  server and authorisation server, fake collectors, fake command-line
  tools of the secret managers (or moto), and the test plug-in
  `gvisorplug`. So they need no real account.
  [Test Sandpit](../dev/testing.md#the-tests-of-each-feature) lists the
  tests and their variables.
- The SDKs have unit tests against `test/sdkfake` (`make sdk-test`) and
  end-to-end tests in `test/e2e` against a real daemon. The kit
  conformance suites run with `make kit-tck` and `make kit-tck-validate`.
- The benchmarks (`test/e2e/bench_test.go`, build tags `e2e` and `bench`)
  and their method are in [benchmark.md](benchmark.md).
