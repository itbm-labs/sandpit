# Sandpit internals (phase 1)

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

## Processes

| Process | Binary | Runs as | Job |
| --- | --- | --- | --- |
| Daemon | `sandpitd` | the user | API, policy, secrets, egress proxy, sandbox manager |
| Helper | `sandpit-vmm` | root in the user namespace of the sandbox (rootless), or root | network namespace, TAP device, overlay root file system, `runsc`, user-space network stack |
| Guest | `runsc` + `sandpit-init` | gVisor | the guest; `sandpit-init` is PID 1 |
| CLI | `sandpit` | the user | thin API client |

One helper and one guest run for each sandbox. They keep running when the
daemon stops. A new daemon finds them again.

## Folders

`paths.Paths` gives the base folders (XDG). For each sandbox:

```
<data>/sandboxes/<id>/
  sandbox.json          sandbox state (manager)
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
```

The sandbox ID is 12 lower-case hex digits from crypto/rand. Unix socket
paths must stay shorter than 108 bytes; this is why the runtime folder of a
sandbox is `<runtime>/sb/<id>`.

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
  global secret.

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
   5. The driver imports only `internal/vmm/vmmconf` (the `vmm.json` format)
      and `internal/vmm/diskusage`, so the daemon does not link the network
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
   2. Mounts overlayfs at `rootfs/`: lower is the template rootfs, upper and
      work are the sandbox disk. Rootless adds the `userxattr` option.
   3. Writes `bundle/config.json` (see "OCI spec") with the network namespace
      path `/proc/<helper pid>/ns/net`. runsc makes a new network namespace if
      the spec has none, so the path is necessary.
   4. Starts `runsc run`, listens on `helper.sock`, applies Landlock and
      seccomp to itself, and runs the network stack on the TAP device.
   5. Exits when runsc exits, and removes the runsc state.

## OCI spec

- Process: `/.sandpit/bin/sandpit-init` as UID 0, cwd `/`, the image
  environment plus `PATH` if the image has none. No terminal.
- Hostname: the sandbox name.
- Root: `rootfs/`, read-write. runsc flag `--overlay2=none`, so that writes go
  to the overlay and persist.
- Namespaces: pid, ipc, uts, mount, network (with path), and, rootless, user
  with the keep-id inner mappings of `userns.Plan.InnerMappings`.
- Mounts, after the runsc defaults (`/proc`, `/dev`, `/sys`, ...):
  - `/.sandpit` from `guest-files/`, read-only.
  - `/.sandpit/bin/sandpit-init` from the host `sandpit-init` binary, read-only.
  - `/run/sandpit` from `<runtime>/sb/<id>/guest/`, read-write. runsc flag
    `--host-uds=create` lets the guest agent make its socket there.
  - `/etc/resolv.conf` and `/etc/hosts` from `guest-files/`, read-only.
  - The workspace and the extra mounts, at their destinations (`rbind`).
  - The shadow folders, after the workspace.
  - `/var/lib/docker` from `docker/`, when Docker is on.
- runsc flags: `--root=<runtime>/sb/<id>/runsc --platform=<settings> --network=sandbox --host-uds=create --overlay2=none`, plus `--ignore-cgroups` when rootless or when runsc cannot write to the cgroup file system, `--net-raw --allow-packet-socket-write` when Docker is on, and the settings `extra_flags`. runsc has no flag for the total memory of the guest.
- Resources: `linux.resources` has the memory limit, the CPU quota
  (`cpus * 100000` over a period of 100000) and a PID limit of 4096
  (`vmmconf.PidsLimit`). With root, runsc applies them in the cgroup
  `/sandpit/<id>`. With `--ignore-cgroups`, runsc does not apply them.
  Rootless, the driver asks the systemd user manager for a transient scope
  `sandpit-<id>-<helper pid>.scope` (busctl `StartTransientUnit` with
  `PIDs`, `MemoryMax`, `CPUQuotaPerSecUSec`, `TasksMax` and
  `CollectMode=inactive-or-failed`). It does this after `launch` writes the
  user namespace maps and before the sync byte, so the helper, runsc and all
  guest processes start in the scope. Then it reads `memory.max`, `cpu.max`
  and `pids.max` of the scope to check the limits. A failure is logged, and
  the sandbox starts with no limits. When the host cannot apply the limits,
  `Check` adds `resource-limits` to the limited features, and `sandpit
  doctor` shows a `resource limits` warning. The disk limit is checked by
  the manager every 30 seconds; at the limit it sends a `disk-limit` alert,
  and a start above the limit fails.

## Network addresses

See `internal/gateway/netconf`. The guest has `192.168.127.2/30`, the gateway
is `192.168.127.1` (`gateway.sandpit.internal`), and `host.sandpit.internal`
is the virtual address `192.168.127.254`. The forward proxy is
`gateway.sandpit.internal:3128`.

## Guest environment

The manager builds `guestproto.Config.Env`:

- `HTTP_PROXY`, `HTTPS_PROXY`, `http_proxy`, `https_proxy`: `netconf.ProxyURL`.
- `NO_PROXY`, `no_proxy`: `netconf.NoProxy`.
- The credential placeholders: `credentials.Sandbox.Env`.
- The adapter environment, then the user environment (`--env`).
- `SANDPIT=1`, `SANDPIT_SANDBOX=<name>`.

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
- The manager keeps one `guestproto.Client` for each running sandbox, and
  makes a new one when the old one is done.

## Execs

- A daemon exec ID is `<sandbox id>.<guest exec id>`, so the manager finds the
  sandbox from the ID. The guest exec ID is 12 hex digits, or `agent` for the
  agent session.
- The agent session is a TTY session in the agent workdir, as the agent user.
  It keeps running when no client is attached. Output goes to a 256 KiB ring
  buffer, and a new attach gets the buffer first.
- An exec with `detach: false` starts at its first attach.

## Errors

Packages return plain errors. The manager returns `*sandbox.Error` with a
code. The server maps codes to HTTP status codes, and the CLI prints
`Error: <message>` and, if set, `Hint: <hint>`. CLI exit codes: 0 success,
1 command failed, 125 Sandpit error, 126 the command cannot run, 127 command
not found, otherwise the exit code of the agent or the command.

## Logs and secrets

The daemon log is JSON lines (`log/slog`). No log, event or audit record has a
header value, a secret value or a request body. The proxy logs only the
header names that it changed.

## Tests

- Unit tests in each package. Fuzz tests (`go test -fuzz`) for each parser of
  guest data: `helperproto` frames, `guestproto` frames, the DNS handler, the
  SNI and HTTP sniffers, the policy pattern parser and the tar extraction of
  `sandpit cp`.
- `test/e2e` has end-to-end tests with build tag `e2e`. They need `runsc`
  (set `SANDPIT_E2E_RUNSC` or put it in `PATH`) and network access. Each
  test daemon has its own folders. `Shared` gives the daemon that most tests
  share, and `NewDaemon` gives a daemon for one test, for example a test
  that restarts the daemon. CONTRIBUTING.md lists the variables of the
  tests.
