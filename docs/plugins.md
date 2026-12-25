# Driver plug-ins

This page explains driver plug-ins. A driver plug-in is a separate program
that gives the daemon one more isolation backend. The page tells how to
install a plug-in, how the daemon checks and runs it, how to find
problems, and how to write a plug-in.

## What a driver plug-in is

The daemon has built-in backends: `gvisor`, `libkrun`, `vz` and
`openvmm`. A driver plug-in adds a backend with its own name, for example
a microVM monitor that Sandpit does not have.

- The daemon starts each plug-in of the setting `drivers.plugins` when the
  daemon starts. It never starts a program only because the program is in
  a folder.
- The daemon and the plug-in use gRPC with
  [hashicorp/go-plugin](https://github.com/hashicorp/go-plugin). The
  connection is a Unix socket with mutual TLS.
- The plug-in starts one helper process for each sandbox. The helper and
  the guest keep running when the plug-in or the daemon stops.
- The daemon connects to the helper and to the guest agent itself. So the
  network policy, the credentials, the approvals and the Git protection
  apply to a plug-in sandbox as they apply to a built-in backend.
- `sandpit system info` and `GET /v1/system/info` show the backend of a
  plug-in with the kind `plugin`.

A plug-in is trusted code. It runs as the daemon user. When the daemon
runs as root, the plug-in also runs as root. Install only plug-ins that
you trust.

## Install a plug-in

1. Copy the program to a folder that only root or the daemon user can
   change:

   ```sh
   sudo install -m 0755 my-vmm /usr/local/lib/sandpit/plugins/my-vmm
   ```

2. Get the SHA-256 digest of the program:

   ```sh
   sha256sum /usr/local/lib/sandpit/plugins/my-vmm
   ```

3. Add the plug-in to `drivers.plugins` in `settings.yaml`. Give the
   digest of step 2 as `sha256`:

   ```yaml
   drivers:
     plugins:
       - name: my-vmm
         path: /usr/local/lib/sandpit/plugins/my-vmm
         sha256: 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
         args: ["-log-level", "info"]
   ```

4. Restart the daemon. The daemon reads `drivers.plugins` only when it
   starts.

5. Make sure that the plug-in runs:

   ```sh
   sandpit system plugins
   ```

6. Make a sandbox on the backend of the plug-in:

   ```sh
   sandpit create claude --backend my-vmm
   ```

You can also give the name of the plug-in in the setting `backend`, or as
`backend` in an [environment file](environment-files.md). The value `auto`
never selects a plug-in.

When you update the program, do steps 2 to 4 again. The daemon does not
start a program with another digest.

See [Configuration](configuration.md) for the keys of `drivers.plugins`.

## The checks of the daemon

The daemon checks each plug-in before and while it runs it:

- The name has 1 to 32 lower-case letters, digits and `-`, and starts
  with a letter. It is not the name of a built-in backend. Each plug-in
  has a different name. At most 16 plug-ins, with at most 64 arguments
  each.
- The path is absolute.
- The program, its folder and its folder after symbolic links belong to
  root or to the daemon user. The group and other users cannot write to
  them. Otherwise another user could replace the program after the check
  of its digest. The daemon does not start such a program, and its state
  is `failed`. On Windows, the daemon does not do this check.
- The daemon reads the program and checks its SHA-256 digest before it
  starts it. A program with another digest does not start. Its state is
  `failed`, with the error "the SHA-256 digest of the plug-in program is
  not the sha256 of the settings".
- The plug-in gets a clean environment: `PATH` has a fixed value, and only
  `HOME`, `TMPDIR` and `XDG_RUNTIME_DIR` come from the daemon.
- The plug-in must serve gRPC on a Unix socket in a new folder in
  `<data>/plugins`. The daemon refuses a TCP address and a socket in
  another folder.
- The plug-in must start and serve its socket in 10 seconds.
- The sockets of a sandbox must be in the runtime folder of the sandbox,
  and must belong to the daemon user or to root.
- The helper of a sandbox must send the name of the plug-in and the ID of
  the sandbox in its first message. The daemon refuses a helper of another
  backend.
- The daemon cleans all text from a plug-in before the text goes into an
  error, a log line or an event. The daemon log never shows the arguments
  of a plug-in.

## The states of a plug-in

`sandpit system plugins` and `GET /v1/system/plugins` show the state of
each plug-in:

| State | Meaning |
| --- | --- |
| `running` | The plug-in runs, and its backend works. |
| `failed` | The plug-in does not run. The error tells why, for example a wrong digest, a program that other users can change, a program that stopped, or a restart that is in progress. |
| `disabled` | The organisation policy does not allow driver plug-ins. See [The organisation policy](#the-organisation-policy). |

The daemon watches each plug-in. It sends a health check every 30
seconds. When the process stops, or does not answer 3 health checks in a
row, the daemon sends the alert `driver-plugin` and starts the program
again. While the daemon starts it again, the state is `failed`. The
sandboxes of the plug-in continue to run, and the new process finds them
again.

The daemon starts a plug-in again only one time in 10 minutes. When the
plug-in stops again in that time, the daemon sends the alert again, and
the plug-in stays `failed`. Restart the daemon to try again.

When a plug-in does not run at the start of the daemon, each sandbox that
ran on it gets the state `error`, because the daemon cannot tell if the
sandbox still runs. Correct the problem of the plug-in, then restart the
daemon. The daemon then finds each sandbox that still runs. You can
start the other sandboxes again.

On Linux, a plug-in also stops when the daemon stops without a clean
shutdown.

## The log of a plug-in

The daemon writes the standard error of each plug-in to
`<data>/plugins/<name>.log`. At 1 MiB, the daemon moves the file to
`<name>.log.1` and starts a new file. The daemon also writes the clean
lines to its own log.

To see why a plug-in does not run:

1. Show the error of the plug-in:

   ```sh
   sandpit system plugins
   ```

2. Read the end of the log of the plug-in:

   ```sh
   tail -n 50 ~/.local/share/sandpit/plugins/my-vmm.log
   ```

`~/.local/share/sandpit` is the default data folder. Use the data folder
of your daemon. See [Files and folders](configuration.md#files-and-folders).

## The organisation policy

An organisation policy can turn driver plug-ins off with
`sandboxes.plugins: off`. Its list `sandboxes.backends` also applies to
the names of plug-ins.

- When the policy does not allow plug-ins at the start of the daemon, the
  daemon does not start them. Their state is `disabled`. Their backends
  are not available, so the daemon cannot create, start, stop or remove a
  sandbox on them. A sandbox that ran on such a plug-in gets the state
  `error`, because the daemon cannot tell if it still runs.
- When the policy turns plug-ins off while the daemon runs, the plug-ins
  continue to run, so that you can stop and remove their sandboxes. The
  daemon refuses each new sandbox and each start on a plug-in. The state
  is `disabled`.
- When the policy allows plug-ins again, restart the daemon. The daemon
  then starts the plug-ins that it did not start.

## Write a plug-in

Use the Go SDK `github.com/itbm-labs/sandpit/pkg/driverplugin`:

1. Implement the interface `driverplugin.Driver`.
2. Call `driverplugin.Serve` in the function `main` of the program.
3. Start one helper process for each sandbox. Use package
   `driverplugin/helperkit` in the helper.
4. Return the helper socket and the guest agent socket from
   `Driver.Endpoints`.

The daemon calls `Driver.Info` first, each time that it starts the
plug-in. `Info` gets a `driverplugin.Host`:

- `Host.Name` is the name of the plug-in in the settings. Give it to the
  helper as `helperkit.Options.Backend`.
- `Host.SandboxDataDir` and `Host.SandboxRuntimeDir` give the data folder
  and the runtime folder of a sandbox. Put the sockets of a sandbox in its
  runtime folder.
- `Host.StateDir` is a folder for the files of the plug-in itself.

`Info` returns the kind of the plug-in (`microvm`, `container` or
`remote`) and its capabilities. The SDK adds the capability of each
optional interface that the driver implements: `ChangeExporter`,
`ReviewReader`, `DiskBuilder`, `TreeRemover` and `DiskMover`.

Package `driverplugin/unpack` gives the safe layer unpacker of the
built-in drivers. Use it in `Driver.UnpackLayers`.

The protocol is in
`pkg/driverplugin/proto/sandpit/driver/v1/driver.proto`, version 1. A
request from the daemon is at most 64 MiB. A reply or a stream message
from the plug-in is at most 1 MiB.

### Limits of a plug-in backend

- **Kit capabilities.** A plug-in that cannot apply the kit capabilities
  `privileged@1` (also `dockerd@1`) or `fuse@1` must list `kit-privileged`
  or `kit-fuse` in `Check.Limited`. Then the daemon does not give these
  capabilities to a kit sandbox on the plug-in. See [Kits](kits.md).
- **Recreate with a disk file.** A plug-in with the capability
  `disk_file` (`DiskMover`) keeps the disk of a sandbox in one file. A
  recreate of a kit sandbox removes this file. The data on the disk, for
  example the Docker storage of `dockerd@1`, is then lost. The built-in
  microVM backends keep the Docker storage.
- **Shadow files.** Only a plug-in with the capability `shadow_file` gets
  a [shadow file](workspaces.md#shadow-files). With another plug-in, a
  create with a shadow file fails, because the sandbox would see the file of
  the host.
- **Guest agent.** At each start, the daemon sends agent files to the
  guest agent, for example the MCP gateway entry. A plug-in that boots an
  older guest agent than the one of the daemon can refuse these files, or
  write them at the wrong place. The daemon then writes a warning to its
  log. The answers to the first questions of an agent go to the guest agent
  only when it can write them (the feature `agent-files-3`), after the start
  of the sandbox. Use the guest agent (`sandpit-init`) of the same Sandpit version.

### The test plug-in

The source tree has a test plug-in, `gvisorplug`. It serves the built-in
gVisor backend through the plug-in protocol. The end-to-end tests use it.
It is not in a release. It works only on Linux, with a daemon that runs as
root. To build it:

```sh
go build -o gvisorplug ./internal/backend/plugin/internal/gvisorplug
```

Its arguments are `-vmm PATH` (the `sandpit-vmm` program), `-init PATH`
(the `sandpit-init` program), `-runsc PATH`, `-platform NAME` and
`-runsc-flag FLAG`, which you can give more than one time.

## Licence

The daemon and the SDK use
[hashicorp/go-plugin](https://github.com/hashicorp/go-plugin), under the
Mozilla Public License 2.0.
