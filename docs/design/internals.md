# Sandpit internals

This document is for contributors. It records the decisions that connect the
packages. The package documentation in each `doc` comment is the contract of
that package. The user documentation is in the other files of `docs/`.

## Scope of phase 1

Phase 1 is a Linux release with the gVisor backend, the egress gateway, the
credential proxy, the local API, the Go SDK and the CLI. Phase 1 also enforces
HTTP method and path rules, because the proxy already decrypts TLS for bound
hosts and the policy file example uses an HTTP rule.

A command or an API call for a feature of a later phase gives a clear error:
API code `not_implemented` (HTTP 501), CLI exit code 125, and the message
"<feature> comes in phase N of the Sandpit roadmap."

Phase 1 publishes the `.deb` and `.rpm` packages and the tarballs only as
assets of a GitHub release (`.goreleaser.yaml`). The release signs
`checksums.txt` with a keyless cosign (Sigstore) signature; the packages
themselves have no package signature. The apt and dnf repositories of the
design, with signed repository metadata and a repository key, and updates
through the system package manager, come in a later phase. They need a
host for the repositories and a signing key in the CI secrets.

## Scope of phase 2

Phase 2 adds the microVM backends: libkrun on Linux and vz
(Virtualization.framework) on macOS (see [MicroVM backend](#microvm-backend)).
The backend `auto` selects libkrun when it works on the host, else gVisor.

Phase 2 also adds these features. They work on the gVisor backend and on
the microVM backends:

- Docker Engine in the sandbox with bridge networks and Compose DNS (see
  [Docker Engine on gVisor](#docker-engine-on-gvisor)).
- Published ports (see [Published ports](#published-ports)).
- The credential services `aws` (Bedrock with SigV4), `copilot` and `kiro`,
  and custom secrets (see [Credential services](#credential-services)).
- The agents `copilot`, `opencode` and `kiro`, with official templates that
  Sandpit builds on the host at the first use (see
  [Official agent templates](#official-agent-templates)).
- SSH agent forwarding with an approval for each signature (see
  [SSH agent forwarding](#ssh-agent-forwarding)).
- The replay of host file events in the guest (see
  [File event replay](#file-event-replay)).
- Clone mode (see [Clone mode](#clone-mode)).
- The memory use of a running sandbox in `GET /v1/sandboxes/{id}` (see
  [OCI spec](#oci-spec) for gVisor, and
  [The libkrun helper and its jail](#the-libkrun-helper-and-its-jail)),
  and the benchmarks of [benchmark.md](benchmark.md). The vz backend
  does not report the memory use.

Only CI can boot a microVM, because a boot needs a hypervisor:

- libkrun needs `/dev/kvm`. The `kvm-smoke` job of
  `.github/workflows/guest.yml` boots the guest kernel with a test init.
  The `e2e-libkrun` job of `ci.yml` runs the whole end-to-end suite on
  libkrun. The development container of the project has no `/dev/kvm`.
- The `macos` job of `ci.yml` builds the vz backend, signs and probes the
  helper, and runs the unit tests of the macOS code. The GitHub macOS
  runners have no nested virtualisation, so only `e2e-vz.yml` on a
  self-hosted Mac with Apple silicon boots a vz VM.
- The release publishes no macOS files until `e2e-vz.yml` has passed once
  (see [Releases](../../CONTRIBUTING.md#releases)).

## Processes

| Process | Binary | Runs as | Job |
| --- | --- | --- | --- |
| Daemon | `sandpitd` | the user | API, policy, secrets, egress proxy, sandbox manager, port forwarder, SSH agent filter, host file watcher |
| Helper | `sandpit-vmm` | root in the user namespace of the sandbox (rootless), or root | network namespace, TAP device, overlay root file system, `runsc`, user-space network stack |
| Guest | `runsc` + `sandpit-init`, or a microVM kernel + `sandpit-init` | gVisor, or the microVM | the guest; `sandpit-init` is PID 1 |
| CLI | `sandpit` | the user | thin API client; it also builds official agent templates |
| Git remote helper | `git-remote-sandpit` (a link to `sandpit`) | the user | `git fetch` from a sandbox in clone mode |
| MicroVM helper (Linux) | `sandpit-vmm krun` | the user (rootless) or root | libkrun with one microVM, user-space network stack |
| MicroVM helper (macOS) | `sandpit-vmm vz` | the user of the daemon | one Virtualization.framework microVM, user-space network stack; a process of Virtualization.framework runs the VM |
| Builder VM | `sandpit-vmm krun` or `sandpit-vmm vz` | the user (rootless) or root | one VM that makes the base disk of a template; it stops with the daemon |

One helper and one guest run for each sandbox. They keep running when the
daemon stops. A new daemon finds them again. A builder VM does not: on
Linux, the kernel kills it when the daemon ends (`Pdeathsig`); on macOS,
it gets `SANDPIT_VMM_EXIT_WITH_PARENT=1` and stops when its parent process
ends.

## Folders

`paths.Paths` gives the base folders (XDG). For each sandbox:

```
<config>/
  custom-secrets.json   custom secret definitions with no values, mode 0600
<data>/sandboxes/<id>/
  sandbox.json          sandbox state (manager), with ports, ssh_agent,
                        file_events and clone
  upper/  work/         overlay upper and work folders (the sandbox disk)
  docker/               /var/lib/docker of the guest (Docker on)
  shadow/<n>/           shadow folders
  guest-files/          config.json, ca.pem, resolv.conf, hosts (driver writes)
<runtime>/sb/<id>/
  vmm.json              helper configuration (driver writes, package vmm/vmmconf)
  vmm.log               helper stdout and stderr (at most 8 MiB)
  helper.pid            helper process ID
  guest.pid             runsc sandbox process ID
  helper.sock           helper socket (helperproto)
  guest/                /run/sandpit in the guest; guest/agent.sock is the guest agent.
                        The helper empties it at start and gives it to guest root, mode 0700.
  runsc/                runsc --root
  bundle/config.json    OCI spec (helper writes)
  rootfs/               overlay mount point, in the mount namespace of the helper
<data>/templates/
  layout/               OCI image layout with all blobs
  index.json            templates
  rootfs/<digest hex>/  unpacked root file system, shared read-only
  disks/<digest hex>.ext4
                        base disk of the microVM backends, shared read-only (mode 0444)
<runtime>/template-build-<hex>.lock
                        lock of the CLI for the build of one official agent template
```

The microVM driver uses other names in the data folder of a sandbox:
`disk.img` is the read-write disk, and `guest-files/` is the boot share (see
[MicroVM backend](#microvm-backend)). Its builder VMs use
`<runtime>/build/<id>/`.

The sandbox ID is 12 lower-case hex digits from crypto/rand. Unix socket
paths must stay shorter than 108 bytes; this is why the runtime folder of a
sandbox is `<runtime>/sb/<id>`.

One daemon owns these folders. At start, `daemon.acquireInstance` takes a
`flock` on `<runtime>/sandpitd.pid` (it opens the path again when a stopping
daemon removed the file between the open and the lock) and on
`sandpitd.lock` in the config, data and state folders. A runtime folder of
another `XDG_RUNTIME_DIR` does not hide a second daemon: the lock of the data
folder stops it. `paths.CheckRuntimeDir` refuses a runtime folder that is a
symbolic link, belongs to another user or that others can write to; the
daemon (`Ensure`) and the SDK (for the local daemon) call it. The SDK also
reads `SO_PEERCRED` of the socket and refuses a server of another user
(root passes).

The helper can write to `<runtime>/sb/<id>`, so the daemon and the helper do
not trust its entries. They work in an `os.Root` of that folder
(`vmmconf.MakeDir`, `ClearDir`, `CreateLog`), so they never follow a symbolic
link out of it, and they replace an entry that is not a real folder. The
daemon makes `vmm.log` again with `O_EXCL` at each start. It opens
`helper.pid`, `guest.pid` and `vmm.log` with `O_NOFOLLOW|O_NONBLOCK`, and
reads only a regular file (package `backend/helperproc`). The helper reads
the runsc state in the same way.

## Names and scopes

- A sandbox name is 2 to 63 ASCII letters, digits, hyphens or periods. Each
  dot-separated part starts and ends with a letter or a digit. `default`,
  `global` and `system` are reserved. The default name is
  `<agent>-<workspace base name>`, changed to a valid name. If the name is
  taken by a sandbox for another workspace, the manager adds `-` and 4 hex
  digits.
- Policy rules, secrets, audit records and events use the sandbox name as the
  scope, because the user types names. API paths accept an ID or a name.
- The secret scope is `global` or a sandbox name. A sandbox secret wins over a
  global secret. The same rule applies to custom secret definitions.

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
4. Rootless, the guest agent socket belongs to guest root (a subordinate
   ID). `Driver.DialGuest` runs `sandpit-vmm connect` in a new user namespace
   with the outer maps. That process connects to the socket and sends the
   connected socket back over a socket pair. With root, the driver dials the
   socket directly. Each dial costs one short process, so the manager keeps
   one guest session open.
   In the same way, `Driver.DiskUsage` runs `sandpit-vmm du` and removals
   run `sandpit-vmm rm`: the guest can make folders that the host user
   cannot read or remove (a folder of guest root with mode 0700, or a
   folder of the agent with mode 0).
5. The helper:
   1. Brings up `lo`, makes the TAP device `eth0` (`IFF_TAP|IFF_NO_PI`), sets
      `192.168.127.2/30` and the default route through `192.168.127.1`.
   2. Mounts overlayfs at `rootfs/` with `nodev` and `nosuid`: lower is the
      template rootfs, upper and work are the sandbox disk. Rootless adds the
      `userxattr` option. The guest does not need devices or setuid bits
      there: gVisor implements its devices itself and refuses device nodes on
      this mount, and with `--allow-suid` it applies setuid bits in the guest
      itself (for `sudo`).
   3. Writes `bundle/config.json` (see "OCI spec") with the network namespace
      path `/proc/<helper pid>/ns/net`. runsc makes a new network namespace if
      the spec has none, so the path is necessary.
   4. Starts `runsc run`, listens on `helper.sock`, jails itself
      (`applyJail`), and runs the network stack on the TAP device. The jail,
      on all threads:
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
        folder `/proc/<pid>/task`: libpsx lists the threads there.
   5. Exits when runsc exits, and removes the runsc state.
6. After the start, the manager opens the sessions with the helper and the
   guest (see "Sessions with the helper and the guest"). Then it opens the
   published ports, the SSH agent loop and the file event loop of the
   sandbox, when they apply.

## OCI spec

- Process: `/.sandpit/bin/sandpit-init` as UID 0, cwd `/`, the image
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
  - `/run/sandpit` from `<runtime>/sb/<id>/guest/`, read-write. runsc flag
    `--host-uds=create` lets the guest agent make its socket there.
  - `/run/sandpit-ssh`: a tmpfs of 64 KiB (`nosuid`, `nodev`, `noexec`, mode
    700), also with no SSH agent forwarding. With `--host-uds=create`, a
    socket on the root file system or in `/run/sandpit` would be a socket
    file on the host. A mount of the user cannot cover this path.
  - `/etc/resolv.conf` and `/etc/hosts` from `guest-files/`, read-only.
  - The workspace and the extra mounts, at their destinations (`rbind`). In
    clone mode, the workspace is read-only at `/run/sandbox/source` (see
    [Clone mode](#clone-mode)).
  - The shadow folders, after the workspace.
  - `/var/lib/docker` from `docker/`, when Docker is on.
- runsc flags: `--root=<runtime>/sb/<id>/runsc --platform=<settings> --network=sandbox --host-uds=create --overlay2=none --allow-suid`, plus `--ignore-cgroups` when rootless or when runsc cannot write to the cgroup file system, `--net-raw --allow-packet-socket-write --in-sandbox-cgroup=v2` when Docker is on, and the settings `extra_flags`. runsc has no flag for the total memory of the guest.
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
  least 2 seconds. Above the limit it sends a `disk-limit` alert and stops
  the sandbox with a stop timeout of 1 second, and a start above the limit
  fails (`checkDisk`). The overlay upper folder has no size of its own, so
  the guest can go above the limit by what it writes before the stop.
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
`gateway.sandpit.internal:3128`.

## Guest environment

The manager builds `guestproto.Config.Env`:

- `HTTP_PROXY`, `HTTPS_PROXY`, `http_proxy`, `https_proxy`: `netconf.ProxyURL`.
- `NO_PROXY`, `no_proxy`: `netconf.NoProxy`.
- The credential placeholders: `credentials.Sandbox.EnvWith`. It gives the
  variables of the built-in services and of the custom secrets. A custom
  secret variable wins over a variable of a built-in service.
- The adapter environment, then the user environment (`--env`).
- `SANDPIT=1`, `SANDPIT_SANDBOX=<name>`.
- `SSH_AUTH_SOCK=/run/sandpit-ssh/agent.sock`, only when the sandbox
  forwards the SSH agent. The user environment cannot change it.

`sandpit-init` adds `NODE_EXTRA_CA_CERTS=/.sandpit/ca.pem`, and sets
`SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE`, `CURL_CA_BUNDLE` and `GIT_SSL_CAINFO`
to the system bundle after it adds the Sandpit CA to that bundle. It does not
replace a value that the Config already has.

## Sessions with the helper and the guest

- After `Driver.Start`, and for each running sandbox at daemon start, the
  manager dials the helper (`Driver.DialHelper`), starts a
  `helperproto.Client` session and runs `gateway.Serve` in a goroutine. When
  the session ends and the sandbox still runs, the manager connects again
  with a backoff of 0.2 s to 5 s.
- The `Hello` and the `HelloAck` name the features of each side. A session
  uses a feature only when both sides name it, so that a daemon and a
  helper of other versions still work together. The `Hello` of a microVM
  helper also has the feature `vm` and the `Backend` `"libkrun"` or
  `"vz"`. The microVM driver refuses a helper of another `Backend`.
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

## The guest agent

`sandpit-init` (package `guest/agent`) is PID 1 of the guest. Its start:

1. In a microVM only: stage 0 (see [MicroVM backend](#microvm-backend)).
2. Read the Config. As PID 1, set the hostname.
3. Prepare Docker when it is on (see
   [Docker Engine on gVisor](#docker-engine-on-gvisor)). This step runs
   before the agent listens, so that the first hello answer has its limited
   features.
4. Listen on `/run/sandpit/agent.sock` (gVisor) or on vsock port 1024
   (microVM).
5. Run the boot steps: the Sandpit CA, the agent user, the working folder,
   the Git identity and the SSH agent socket. An error in a step goes to
   the log, and the other steps still run.
6. Start the agent session when `AgentAutostart` is set.

The agent answers `hello`, `health` and `shutdown` at once. Other calls
wait until the boot steps end, for at most 5 minutes. The daemon sends
`exec.start` for the exec ID `agent` before it attaches to it.

### Protocol

The guest protocol version stays 1. Phase 2 adds four optional calls:

| Call | Feature | Use |
| --- | --- | --- |
| `port.forward` | `port-forward` | One forwarded TCP connection of a published port. |
| `ssh-agent.accept` | `ssh-agent` | One guest connection to the SSH agent socket. |
| `fs.events` | `fs-events` | A stream of batches of host file events for the replay. |
| `disk.build` | `disk-build` | Only a builder VM: the layers of a new base disk. |

The hello and health answers list the features in `features`, and the
features that work only in part in `limited` (today only `docker-network`).
A feature file in `internal/guest/agent` calls `registerFeature` from
`init()` only when its call works. `disk-build` has no such call: only the
hello and health answers of a builder VM list it. A boot step reports a
partial feature with `a.limited.add(name)`. A guest agent with no such
feature answers "<op> is not supported by this guest agent". An older
guest agent answers "unknown operation".

The daemon uses an optional call only when hello lists its feature. It
also treats "unknown operation" as an old guest. For an old guest, the hint
is the same for all features: "Restart the sandbox to use <feature>."

The other constants of phase 2 are in `internal/guestproto`:

- Forward frames: type 16 (data, 0 to 64 KiB) and type 17 (close write).
- The SSH agent socket `/run/sandpit-ssh/agent.sock`.
- File event batches: at most 1024 events (`MaxFSBatch`), a path of at most
  4096 bytes (`MaxFSPath`), at most 256 roots (`MaxFSRoots`), and a frame of
  at most 1 MiB (`MaxFrame`). The kinds are `create`, `write`, `remove`,
  `rename`, `attrib` and `overflow`.
- MicroVM: vsock port 1024 (`VsockPort`), the boot configuration
  `/vm.json` (`BootConfigPath`), the disk serials `sandpit-base` and
  `sandpit-rw`, and the boot modes `sandbox` and `build`.

## Limited features

`Sandbox.limited` is the union of three sources (`internal/sandbox/limited.go`):

- the `Check` of the backend (gVisor: `docker`, and `resource-limits`
  when the host cannot apply the limits; gVisor and libkrun:
  `file-ownership` with a root daemon and `helper-jail` with no Landlock;
  vz: none), and the start of the backend (`resource-limits`, gVisor
  only);
- the guest agent, in its hello and health answers (`docker-network`);
- the daemon (`file-events`, when the file event watch gets to its cap).

## Docker Engine on gVisor

The netstack of gVisor has no full netfilter. Thus the gVisor driver sets
the Docker flags, and `sandpit-init` sets none of its own. The guest config
of a Docker sandbox has:

- `docker_args`: `--iptables=false`, `--ip6tables=false` and `--mtu=1500`;
- `docker_snat`: true;
- `docker_legacy_iptables`: true.

A microVM driver sets none of them, so the guest runs the full `dockerd`
with its own netfilter rules.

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
   the sandbox disk. It is never in `/run/sandpit`, because that folder is
   a host folder that the guest can write.
4. Makes `/var/run/docker.sock`. `dockerd` starts at the first connection.

When the template has no `iptables-legacy`, or a step fails, the guest
reports `docker-network` in `limited`. Containers with `--network=host`
still work.

The source NAT makes the traffic of the containers leave the guest with the
guest address. The gateway, the policy and the policy log treat it as
traffic of the sandbox. The rules are only in the guest kernel.

## Published ports

A published port forwards a host address and port to a TCP port of the
guest. The data goes over the guest agent channel (`port.forward`), not
through the gateway. This works the same over a Unix socket and over vsock.

Package `portfwd` has no code of a backend:

- `Mapping` is a host address, a host port, a guest port and the protocol
  `tcp`. `Mapping.Validate` gives the normal form: an IP literal (default
  `127.0.0.1`), no zone, an IPv4-mapped address changed to IPv4, ports from
  1 to 65535.
- `Mapping.Overlaps`: an unspecified address overlaps its family, and `::`
  also overlaps IPv4 (dual stack).
- The daemon has one `Registry` for the mappings of all sandboxes, running
  and stopped. A host address and port belongs to one sandbox only.
- Each running sandbox has one `Forwarder`. `Open` binds the listener at
  once, so that the caller gets the bind error. Each accepted connection
  gets one guest stream through a `Dialer`.
- Limits: 32 mappings and 256 open connections for each sandbox, and 10 s
  to open a guest stream. There is no idle time limit.
- Errors: `EADDRINUSE` gives a conflict (409). `EACCES` and `EPERM` give
  forbidden (403). `EADDRNOTAVAIL` and `EAFNOSUPPORT` give invalid (400).

The sandbox manager keeps `Sandbox.Ports` in `sandbox.json`. A publish to a
running sandbox binds at once. A publish to a stopped sandbox stores the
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

`Forwarder.OpenTransient` holds a mapping that the daemon does not save,
for the login redirect of phase 3. The `Registry` does not hold such a
mapping.

## Credential services

### Availability

`agents.Agent.Available()` and `credentials.Service.Available()` decide if
Sandpit supports an entry. An unexported flag in the built-in tables backs
them. `Phase` is data for the documentation and the API only. A feature
package turns on its own entries in `internal/agents/builtin.go` or
`internal/credentials/services.go`. An unavailable service gets no binding,
no guest variable, no TLS decryption and no injection. Its placeholder still
counts as a value that must not leave the sandbox. All built-in agents and
services of phases 1 and 2 are available in this version.

### Order of the request changes

`Values.prepare` changes a request in this order:

1. `findMisuse`: a placeholder or real value to a host outside its binding
   blocks the request.
2. `selectOwner`: one owner when two built-in services bind the host.
3. Header and query injection of the owners.
4. The replacement of custom secret placeholders.
5. `wrapRequestBody`: the misuse check of the body as a stream.
6. SigV4 signing, last, because the signature covers the final body.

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

A custom secret is a value of the user for one host. Its definition
(`credentials.Custom`: scope, name, host, variables, prefix) is in
`custom-secrets.json` with no value. The value stays in the secret store.
One `CustomStore` serves the gateway, the sandbox manager and the API, so
that a change has an effect at once. `EnsureCustom` gives a sandbox a
binding for each custom secret at create and at start.

For a TLS request to the host, the proxy replaces the placeholder in the
header values (also in decoded Basic credentials), in the query and in the
body (`InjectReplace`). It does not change the path, the header names, the
trailers or a compressed body. A body of known length up to 1 MiB is read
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
3. The `fsLoop` of the runtime calls `Watch.Replayed` before it writes a
   batch. For 2 s, the watch then drops a host `IN_ATTRIB` on each replayed
   path and its parent folder (the echo of the replay).
4. `guestproto.WriteFSBatch` writes the batch on one `fs.events` stream.
5. The guest replays the batch and writes one `FSAck`. The daemon reads it
   with `guestproto.ReadFSAck`. The ack is untrusted guest data.

A 30 s deadline covers the write of a batch and the read of its ack. A
failed stream opens again with a backoff of 0.2 s to 30 s. A confirmed
batch and the end of the guest connection set the backoff back to 0.2 s.
The watch and the batch that the guest did not confirm stay.

The replay runs only in direct mode, when `file_events.enabled` was on at
the start of the sandbox, and when the guest agent lists `fs-events`. The
roots are the folder mounts that the guest can write, in the order of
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
`IN_CLOSE_WRITE` (or `IN_CLOSE_NOWRITE`) to the guest program. For a folder
it changes the mode of the folder or of its parent. The replay does not use
`fallocate`, because that changes the host file and makes an echo loop. It
works in one `os.Root` for each root. It skips links, paths that are not
`filepath.IsLocal`, missing paths, read-only mounts (`EROFS`) and running
programs (`ETXTBSY`).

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
5. Remove removes the remote only when its URL is still `sandpit::<name>`
   (`workspace.RemoveRemote`). A remote that the user changed stays.

`git-remote-sandpit` is the `sandpit` binary with another program name
(`cli.IsGitRemoteHelper`). It offers only the `connect` capability, and it
connects only to `git-upload-pack`. It refuses push and
`git archive --remote`. For a fetch it checks with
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

## Official agent templates

The project publishes only the base image. The CLI builds each official
agent template on the host at its first use: `sandpit run`, `sandpit create`
and `sandpit template build --official`.

- The name is `sandpit.invalid/<template>:<12 hex digits>`
  (package `officialtemplates` in `templates/`). The tag is the start of a
  SHA-256 over a version string, the template name, the normalised base
  image reference (not its digest), the bake file and each file of the
  template folder but `README.md`. A Sandpit version that changes an input
  thus gives a new name, and the next use builds again.
- The host `sandpit.invalid` never resolves (RFC 6761). The daemon never
  pulls an official name. A create for an official name that the store does
  not have gives `not_found` with a build hint.
- The build runs in a builder sandbox from the base image
  (`templates.base_image`, default `ghcr.io/sandpit/base:1`). The CLI copies
  the base image from the template store into the builder sandbox, and
  gives it to the bake file as the build context `sandpit-base`. The
  builder runs the target of the template in the embedded bake file, as CI
  does. The CLI checks that the image archive has only the tag of the build,
  and imports it.
- The CLI checks that the network policy allows the hosts of the build. It
  does not change the policy.
- A lock file `<runtime>/template-build-<hex>.lock` makes a second command
  wait while the first one builds the same template.

## MicroVM backend

Each microVM sandbox is one virtual machine with its own guest kernel. One
driver (package `backend/microvm`) serves both VMMs: libkrun on KVM on
Linux (the backend `libkrun`), and Virtualization.framework on macOS (the
backend `vz`). Only the helper, the process code and the `Check` differ.

### Backend selection and wiring in the daemon

- The Linux daemon makes the drivers `gvisor` and `libkrun`
  (`internal/daemon/drivers_linux.go`), also on a host with no `/dev/kvm`.
  The macOS daemon makes only `vz` (`drivers_darwin.go`). Other systems
  get no driver, and a create gives the error of
  `sandbox.NoBackendError`, for example "The OpenVMM backend comes in
  phase 3 of the Sandpit roadmap." on Windows.
- `auto` selects the first of `libkrun`, `vz` and `gvisor` that the daemon
  has and whose check passes. The manager keeps a check for 10 minutes
  when the backend works, and for 15 seconds when it does not. When no
  backend passes, `auto` selects `gvisor` (on macOS `vz`), so that the
  create error tells why it does not work.
- `microvm` is `libkrun` on Linux and `vz` on macOS. A create request and
  `--backend` also accept `krun` for `libkrun`; the setting does not.
- `vz` on Linux gives `unavailable` (exit code 125): "the vz backend
  (Virtualization.framework) needs macOS". `gvisor` or `libkrun` on macOS
  give "the <name> backend needs Linux". `openvmm` keeps the error "The
  OpenVMM backend comes in phase 3 of the Sandpit roadmap."
- A sandbox keeps the backend of its create. `GET /v1/system/info` gives
  `default_backend` (`Manager.DefaultBackend`) and `BackendInfo.kind`:
  `microvm` for `libkrun` and `vz`, `gvisor` for `gvisor`.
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
  `Image.BaseDisk`.
- A `backend.DeviceDiskLimit` driver gets no `diskLoop` and no disk check
  at start. The guest gets `ENOSPC` at the limit, and the manager sends no
  `disk-limit` alert. The manager measures the disk use on demand and
  keeps it for up to 60 seconds (`usageTTL`).
- With Docker on, a create of a new microVM sandbox refuses a mount or a
  shadow folder at or over `/var/lib/docker` (`invalid_argument`),
  because stage 0 binds the Docker folder of the read-write disk there.
  A create that returns an existing sandbox is not refused.
- `Template.base_disk_bytes` is the allocated space of the base disk, only
  for a template with a base disk. `size_bytes` counts only the root file
  system, so it is 0 for a template with only a base disk.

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
filter, the DNS and the TCP paths do not change.

### Stage 0 in the guest

In a microVM, the kernel starts `sandpit-init` on the boot share: a
read-only virtio-fs folder with `vm.json`, `config.json`, `ca.pem`,
`resolv.conf`, `hosts`, `bin/mke2fs` and empty `dev`, `proc`, `sys` and `mnt`
folders. Stage 0:

1. Finds the base disk and the read-write disk by their serial.
2. Formats the read-write disk with ext4 when its first 64 KiB are zero.
3. Mounts an overlay: the base disk is the lower folder, and `upper/` and
   `work/` of the read-write disk are the upper and work folders. It makes
   the overlay the root file system.
4. Mounts `/proc`, `/sys`, `/dev` and cgroup2 (no cgroup v1).
5. Mounts the `/run` tmpfs first. Then it binds `docker/` of the read-write
   disk on the Docker folder, mounts the shares in path-depth order
   (`/run/sandbox/source`, then the workspace), and binds the shadow folders
   of the read-write disk. A mount point in a share must not be a link or
   be under one.
6. Copies the boot files into a read-only tmpfs on `/.sandpit`.
7. Configures `eth0` as `192.168.127.2/30` through rtnetlink, and listens on
   vsock port 1024.

A builder VM makes an ext4 file system on its one disk and serves only
`disk.build`. The guest unpacks the layers, so the host never parses the
tar streams of an image. The VM powers off after the shutdown call, and
after an error of stage 0.

### Base disks in the template store

The template store can keep a base disk for each image digest:
`<data>/templates/disks/<digest hex>.ext4`, mode 0444. A base disk is a
sparse file of 2 GiB plus 4 times the bytes of the compressed layers. The
store writes a temporary file, gives it to a `templates.DiskBuilder`, checks
that the builder did not replace it or change its length, and renames it
into place. The store never mounts, parses or reads a disk image.

`Store.EnsureDisk` makes the disk when a caller asks for it. Concurrent
calls share one build. A lease keeps the template while the build runs.
`Store.EnsureRootfs` unpacks the root file system later for a template that
has only a disk. `PullWith` with `NoRootfs` and `Disk` pulls with the disk
only; `Pull` still unpacks the root file system. GC, `Remove` and
`PruneDangling` delete both artefacts.

### The microVM driver

`microvm.New` returns the driver with the name `libkrun` on Linux and `vz`
on macOS. It implements `backend.Driver`, `backend.DiskImager`,
`backend.DeviceDiskLimit` and `templates.DiskBuilder`.

- `Options.LibDir` is the folder of the files of the release. The daemon
  gives the folder of `sandpitd`, `lib/sandpit` in it or `../lib/sandpit`:
  the first one that has `libkrun.so.1` (Linux) or `Image` (macOS).
  Without one, the driver uses `/usr/lib/sandpit`.
- On Linux, it finds libkrun at `microvm.libkrun_path`, else
  `LibDir/libkrun.so.1`, and the guest kernel at `microvm.kernel_path`,
  else `LibDir/libkrunfw.so.5`. On macOS, the guest kernel is
  `microvm.kernel_path`, else `LibDir/Image`. `mke2fs` is
  `LibDir/guest/<arch>/mke2fs`. It finds `sandpit-vmm` and `sandpit-init`
  next to the daemon, then in `PATH`, then in `LibDir`.
- `Prepare` makes `disk.img` as a sparse file of the disk limit. The guest
  makes its file system. The size of the device is the disk limit, so the
  guest gets `ENOSPC` and the sandbox continues to run. `DiskUsage` is
  `st_blocks × 512`. A bigger limit does not grow an existing `disk.img`.
- `Start` writes the boot share and `vm.json`. Mount `i` of the spec is the
  share with the tag `m<i>`, and shadow folder `i` is `shadow/<i>` on the
  read-write disk. A mount source must be a folder. It sets no Docker
  flags. It refuses a helper whose `Hello.Backend` is not the name of the
  driver.
- `Stop` sends `shutdown` to the guest agent and waits for the VM to power
  off. When the VM does not power off, it kills the helper process.
- `BuildDisk` runs a builder VM: 1 vCPU, 512 MiB, no network card, TSI off,
  one disk with the serial `sandpit-rw`, and a work folder
  `<runtime>/build/<id>`. It needs the guest feature `disk-build`. The
  builder VM stops with the daemon (see [Processes](#processes)).
- `Check` on Linux reports the kernel, KVM, the binaries, the libraries,
  the probe (`sandpit-vmm probe --krun`) and the Landlock ABI. Its limited
  features are `file-ownership` and `helper-jail`.
- `Check` on macOS checks Apple silicon and macOS 13 or later, the
  binaries, that `sandpit-init` and `mke2fs` are Linux arm64 programs, and
  that the kernel is an uncompressed arm64 `Image`. Then it runs
  `sandpit-vmm vz --probe --dir <dir> --kernel <file>`. The probe checks
  the entitlement, validates a test VM and applies the Seatbelt profile to
  itself. Each problem of the reason tells the user what to do.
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
  vsock, entropy and a memory balloon. The guest kernel is the arm64
  `Image`, and the helper copies `sandpit-init` into the boot share.
- The helper listens on the agent socket itself, and sends each
  connection to the vsock port of the guest agent.
- After the VM starts, the helper applies a Seatbelt profile
  (`sandbox_init`): no exec, no fork, no launchd jobs, no LaunchServices,
  no Apple events, no signals to other processes, no IP network, writes
  only in the runtime folder, and no reads in `/Users` and `/Volumes` out
  of the folders of the sandbox. Only then does it serve the daemon, the
  agent socket and the network stack. Before the profile, the helper has
  the network of the user, because macOS has no network namespaces.
- The process of Virtualization.framework serves the virtio-fs shares.
  macOS can ask for permission (TCC) for a workspace in Documents,
  Desktop, Downloads or iCloud Drive.
- `OpStats` reports no memory: the memory of the guest is in the process
  of Virtualization.framework. `OpShutdown` and `SIGTERM` stop the VM from
  the host.
- `helperproc` finds a helper with `kern.procargs2` (`IsHelper`), and
  dials its socket with a check of `LOCAL_PEERCRED`
  (`DialUnixNoFollow`). `peercred` uses `LOCAL_PEERCRED` and
  `LOCAL_PEERPID`.
- In a macOS virtual machine, the backend works only when the host gives
  nested virtualisation.

The binding to Virtualization.framework has the build constraint
`darwin && cgo`. The rest of the helper is portable Unix code, so its
tests run on Linux with a fake VMM. `sandpit-init` and the guest agent
build only for Linux (`GOOS=linux GOARCH=arm64` for macOS), so that
`GOOS=darwin go vet ./...` passes.

### Guest artefacts

`packaging/guest` builds libkrun 1.19.8, libkrunfw 5.6.4 with the Sandpit
guest kernel (Linux 6.12.115 with the libkrunfw patches), the kernel `Image`
for Virtualization.framework (arm64), and a static `mke2fs` (e2fsprogs
1.47.4, musl). `VERSIONS` pins each source with a SHA-256. The kernel has no
modules. `sandpit.config` adds virtio-blk, virtio-fs, virtio-net,
virtio-vsock, ext4, overlayfs, cgroup v2 only, the Docker netfilter
options, `BRIDGE_NETFILTER`, the balloon with `PAGE_REPORTING`, hw_random
and the serial consoles. `build-kernel.sh` stops when Moby
`check-config.sh` reports a missing option in "Generally Necessary".

`.github/workflows/guest.yml` builds the artefacts for each architecture
and caches them by a hash of the inputs. Its `kvm-smoke` job boots the
guest kernel in the libkrun helper with a test init
(`internal/vmm/testdata/smokeinit`). The Linux release ships
`libkrun.so.1`, `libkrunfw.so.5` and `guest/<arch>/mke2fs` in
`/usr/lib/sandpit`, with the GPL source archive of
`packaging/guest/build-source.sh`.

The macOS layout puts `sandpit`, `sandpitd`, `sandpit-vmm`, `sandpit-init`
and `git-remote-sandpit` in one folder, the kernel in `lib/sandpit/Image`
and `mke2fs` in `lib/sandpit/guest/arm64/mke2fs`. The `darwin` job of
`release.yml` makes this tarball, but it is off (repository variable
`SANDPIT_RELEASE_DARWIN`) until `e2e-vz.yml` passes. The job builds
`sandpitd` and `sandpit-vmm` with cgo, so the release has the FSEvents
source. `NOTICE` lists Code-Hex/vz and Code-Hex/go-infinity-channel (both
MIT), which the darwin build of `sandpit-vmm` links.

## Execs

- A daemon exec ID is `<sandbox id>.<guest exec id>`, so the manager finds the
  sandbox from the ID. The guest exec ID is 12 hex digits, or `agent` for the
  agent session.
- The agent session is a TTY session in the agent workdir, as the agent user.
  It keeps running when no client is attached. Output goes to a 256 KiB ring
  buffer, and a new attach gets the buffer first.
- An exec with `detach: false` starts at its first attach.
- The attach bridge of the daemon writes to the WebSocket with no time
  limit: a slow client slows the guest stream down (flow control), and the
  guest agent drops a client after 2 minutes with no progress or 8 MiB of
  queued output.

## Errors

Packages return plain errors. The manager returns `*sandbox.Error` with a
code. The server maps codes to HTTP status codes, and the CLI prints
`Error: <message>` and, if set, `Hint: <hint>`. CLI exit codes: 0 success,
1 command failed, 125 Sandpit error, 126 the command cannot run, 127 command
not found, otherwise the exit code of the agent or the command.

## Logs and secrets

The daemon log is JSON lines (`log/slog`). No log, event or audit record has a
header value, a secret value or a request body. The proxy logs only the
header names that it changed. The guest chooses the host, the method and the
path of a request, so the gateway replaces each placeholder and real value of
the sandbox in them with `[redacted]` before it writes a record
(`credentials.Values.Redact`). For each proxied request, the gateway reads
the secrets once (`Injector.Load`): the request, the scrub of its response
and its record use the same values.

The phase 2 features follow the same rule:

- A published port gives one debug log line for each connection, with the
  addresses, the byte counts, the duration and the reason of the end. No
  log, event or error has data of a connection.
- An SSH signature gives no data to sign and no signature in a log, an
  event or an approval. The daemon logs at most one info line each second
  for each sandbox for requests that the user does not answer.
- The file event replay logs no file paths in the guest.
- Text from the guest goes through `cleanText` and has a length limit.

## Tests

- Unit tests in each package. Fuzz tests (`go test -fuzz`) for each parser of
  guest data: `helperproto` frames, `guestproto` frames (also the forward,
  file event, boot configuration and disk build frames), the DNS handler,
  the SNI and HTTP sniffers, the policy pattern parser, the tar extraction
  of `sandpit cp`, the SSH agent messages, the Git remote helper protocol
  and the guest text of the microVM driver. CONTRIBUTING.md lists the fuzz
  targets of phase 2.
- `test/e2e` has end-to-end tests with build tag `e2e`. They need `runsc`
  (set `SANDPIT_E2E_RUNSC` or put it in `PATH`) and network access. Each
  test daemon has its own folders. `Shared` gives the daemon that most tests
  share, and `NewDaemon` gives a daemon for one test, for example a test
  that restarts the daemon. `SANDPIT_E2E_BACKEND` selects the backend, and
  `requireBackend` marks a test for one backend only. CONTRIBUTING.md lists
  the variables of the tests.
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
  `SANDPIT_E2E_BACKEND=vz` on a self-hosted Mac.
- The benchmarks (`test/e2e/bench_test.go`, build tags `e2e` and `bench`)
  and their method are in [benchmark.md](benchmark.md).
