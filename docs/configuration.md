# Configuration

This page describes `settings.yaml`, the settings file of the daemon, and
the files and folders that Sandpit uses on the host. The network policy is
in a different file; see [Network policy](network-policy.md).

## The settings file

The settings are in `~/.config/sandpit/settings.yaml`.

- If the file does not exist, the daemon uses the defaults.
- A key that the file does not set keeps its default value.
- If the file has an error, the daemon log shows the error. On a reload,
  the daemon keeps the old settings. A `network.upstream_proxy` that is not
  an `http://` or `https://` URL is an error.

After you change the file, tell the daemon to read it again:

```console
$ systemctl --user reload sandpitd
```

The resource limits apply to new sandboxes. A sandbox keeps the limits that
it was made with. A rootless daemon on the gVisor backend applies the CPU,
memory and process limits only with cgroup v2 and the systemd user manager.
See
[Troubleshooting](troubleshooting.md#a-sandbox-uses-more-cpu-or-memory-than-its-limits).
The approval settings have an effect at once.

A reload does not change `decision_hooks` or `network.upstream_ca_file`. If
you change one of these keys, restart the daemon:

```console
$ systemctl --user restart sandpitd
```

The sandboxes continue to run when the daemon restarts.

### Example

```yaml
backend: auto            # auto | gvisor | libkrun | vz | microvm | openvmm
resources:
  cpus: 2
  memory: 4GiB
  disk: 64GiB
approvals:
  enabled: false
  timeout: 30s
docker: true
runsc:
  path: /usr/lib/sandpit/runsc
  platform: systrap
  extra_flags: []
microvm:
  libkrun_path: ""
  kernel_path: ""
  openvmm_path: ""
  windows_appcontainer: false
hooks:
  create: []
  start: ["/home/me/bin/notify-start"]
  stop: []
decision_hooks:
  - exec: /home/me/bin/opa-check
    timeout: 2s
network:
  upstream_ca_file: /etc/ssl/corp-ca.pem
  upstream_proxy: http://proxy.example.com:3128
agents:
  claude: registry.example.com/team/claude-code:1
ssh_agent:
  socket: ""
file_events:
  enabled: true
  max_watches: 65536
templates:
  base_image: ghcr.io/sandpit/base:1
oauth:
  browser_shim: true
  open_command: []
mirror:
  enabled: true
  max_size: 20GiB
  host_credentials: true
```

### Keys

| Key | Default | Description |
| --- | --- | --- |
| `backend` | `auto` | The backend of new sandboxes: `auto`, `gvisor`, `libkrun`, `vz` or `microvm`. `auto` selects the first backend that works on the host: `libkrun`, then `vz`, then `gvisor`. When no backend works, `auto` selects `gvisor`, and the error of the create tells why `gvisor` does not work. The daemon keeps the result of the check of a backend for 10 minutes when the backend works, and for 15 seconds when it does not. `microvm` selects the microVM backend of the host: `libkrun` on Linux, `vz` on macOS. On Linux, `vz` gives an error. On macOS, `gvisor` and `libkrun` give an error. The releases have no macOS files yet (see [macOS](install.md#macos)). A sandbox keeps the backend of its create, so a change applies only to new sandboxes. The OpenVMM backend (`openvmm`) comes in phase 3. The settings file accepts it, but a create with it gives an error. |
| `resources.cpus` | Half of the host CPUs, at least 1 | The CPU limit of a new sandbox. |
| `resources.memory` | Half of the host memory, from 512 MiB to 32 GiB | The memory limit of a new sandbox. |
| `resources.disk` | `64GiB` | The disk limit of a new sandbox. On the gVisor backend, the daemon stops a sandbox that uses more than its limit. On the microVM backends (`libkrun` and `vz`), the limit is the size of the disk of the sandbox. When that disk is full, programs in the sandbox get the error "No space left on device", and the sandbox continues to run. |
| `approvals.enabled` | `false` | Ask the user about connections that no rule matches. See [Approvals](network-policy.md#approvals). This key does not change the approvals of SSH signatures. |
| `approvals.timeout` | `30s` | The time to wait for an answer, for a connection and for an SSH signature. With no answer, the decision is deny. |
| `docker` | `true` | Turn on Docker Engine in new sandboxes. A sandbox keeps the value of its create. On the gVisor backend, this feature is limited. On the microVM backends, the sandbox runs the full Docker Engine with its own network rules, and the Docker data is on the disk of the sandbox. |
| `runsc.path` | empty | The `runsc` binary. The `gvisor-bin` folder must be next to it. Empty means the first `runsc` with a `gvisor-bin` folder next to it: in the `PATH` of the daemon, then `/usr/lib/sandpit/runsc`, then `/usr/local/bin/runsc`. |
| `runsc.platform` | `systrap` | The gVisor platform. |
| `runsc.extra_flags` | empty | Extra flags for each `runsc` command. |
| `microvm.libkrun_path` | empty | The libkrun library, for development builds only. Empty means `libkrun.so.1` of the Sandpit release. See [The files of the libkrun backend](install.md#the-files-of-the-libkrun-backend) for the folders that the daemon examines. Give an absolute path. A change applies at the next start of a sandbox. |
| `microvm.kernel_path` | empty | The guest kernel, for development builds: `libkrunfw.so.5` on Linux, or an uncompressed kernel `Image` on macOS. Empty means the kernel of the Sandpit package. Give an absolute path. A change applies at the next start of a sandbox. |
| `microvm.openvmm_path` | empty | The `openvmm.exe` program of the OpenVMM backend on Windows. Empty means the `openvmm.exe` of the Sandpit package. Give an absolute path. A change applies at the next start of a sandbox. |
| `microvm.windows_appcontainer` | `false` | Run the processes of the OpenVMM backend in an AppContainer, in addition to the restricted token and the job object. This key applies only on Windows. A change applies at the next start of a sandbox. |
| `hooks.create` | empty | Executables that run when a sandbox is made. |
| `hooks.start` | empty | Executables that run when a sandbox starts. |
| `hooks.stop` | empty | Executables that run when a sandbox stops. |
| `decision_hooks` | empty | Decision hooks for connections that no rule matches. Each entry has `exec` or `url`, and an optional `timeout` (default 2 seconds). See [Decision hooks](network-policy.md#decision-hooks). |
| `network.upstream_ca_file` | empty | A PEM file with more trusted CA certificates for upstream TLS, for example for a company TLS proxy. The gateway trusts these certificates. Each guest also trusts them, because the company proxy signs the connections that the gateway does not intercept. |
| `network.upstream_proxy` | empty | The proxy for outbound connections, for example `http://proxy.example.com:3128`. The URL starts with `http://` or `https://`: the gateway does not support SOCKS proxies. Empty means the `HTTPS_PROXY`, `HTTP_PROXY` and `NO_PROXY` variables of the daemon. |
| `agents` | empty | A map from an agent name to a template reference. It changes the default template of the agent. |
| `ssh_agent.socket` | empty | The socket of the SSH agent on the host that the daemon forwards to sandboxes. Empty means the first socket of a fixed list that passes the checks of the daemon. The daemon does not read `SSH_AUTH_SOCK`. Give an absolute path. The daemon reads the value for each new guest connection, so a change has an effect at once, also for running sandboxes. See [The SSH agent socket of the host](credentials.md#the-ssh-agent-socket-of-the-host). |
| `file_events.enabled` | `true` | Replay the file events of the host in the guest, for a workspace in direct mode. Then programs in the guest that watch files see the changes that you make on the host. A change applies at the next start of a sandbox. A running sandbox keeps the value of its start, also when the daemon restarts. See [File watchers](workspaces.md#file-watchers). |
| `file_events.max_watches` | `65536` | The maximum number of folders that the daemon watches for each sandbox, from 1 to 1048576. The daemon also watches at most a quarter of the host limit `fs.inotify.max_user_watches` for each sandbox. Above the lower number, the sandbox gets the `file-events` limitation. A change applies at the next start of a sandbox. This key does not apply on macOS. See [Large workspaces](workspaces.md#large-workspaces). |
| `templates.base_image` | `ghcr.io/sandpit/base:1` | The base image: the template of the `shell` agent and of the builder sandbox, and the base of the [official agent templates](templates.md#official-templates). Give a registry reference. The reference is part of the name of each official agent template, so a change gives new names, and the next use of each agent builds its template again. The daemon and the CLI read this key. A change has an effect at once for new sandboxes. |
| `oauth.browser_shim` | `true` | Set `BROWSER` in each sandbox to the Sandpit browser shim, `/run/sandpit-browser/sandpit-browser`. The shim sends each URL that a program in the sandbox opens to the daemon. The daemon checks the URL and the network policy of the sandbox. Then it opens the URL in a browser on the host. A change applies at the next start of a sandbox. |
| `oauth.open_command` | empty | The host command that opens a login URL, for example `["/usr/bin/firefox", "--new-window"]`. The first item is an absolute path. The daemon adds the URL as the last argument, and runs the command with no shell. Empty means the first program that works of `$BROWSER`, `xdg-open`, `open` and `rundll32`. A change has an effect at once. |
| `mirror.enabled` | `true` | Turn on the pull-through registry mirror for Docker Engine in each sandbox. The mirror keeps the image layers in a cache on the host, so the next pull of the same image is fast. A change applies at the next start of a sandbox. |
| `mirror.max_size` | `20GiB` | The maximum size of the cache of the registry mirror: `0`, or at least `1GiB`. `0` turns the cache off. The mirror then gets each pull from the registry and keeps nothing. A change has an effect at once. |
| `mirror.host_credentials` | `true` | Let the registry mirror use your registry credentials on the host. Then a sandbox can pull the private images that you can pull on the host, with no registry secret in the sandbox. A change has an effect at once. |

### Sizes and durations

- A size is a number of bytes, or a number with a unit: `512k`, `512m`,
  `4g`, `4GiB`, `4GB` or `1t`. All units are powers of 1024, so `4GB` is
  the same as `4GiB`.
- A duration is a number of seconds, or a number with a unit: `30s`, `2m`
  or `1h`.

### Lifecycle hooks

A lifecycle hook is an executable on the host. The daemon runs it with no
shell, and sets these variables:

| Variable | Value |
| --- | --- |
| `SANDPIT_EVENT` | `create`, `start` or `stop`. |
| `SANDPIT_SANDBOX_ID` | The sandbox ID. |
| `SANDPIT_SANDBOX_NAME` | The sandbox name. |
| `SANDPIT_AGENT` | The agent name. |
| `SANDPIT_WORKSPACE` | The workspace path. It is empty for a mountless sandbox. |

Only you can add hooks. A template cannot add them. Give the absolute path
of each executable. You can keep your hook scripts in
`~/.config/sandpit/hooks/`.

### Settings in the daemon environment

The daemon runs as a systemd user service. To give it environment
variables, for example `HTTPS_PROXY`, add a drop-in file:

1. Open the editor for a drop-in:

   ```console
   $ systemctl --user edit sandpitd
   ```

2. Add the variables:

   ```ini
   [Service]
   Environment=HTTPS_PROXY=http://proxy.example.com:3128
   Environment=NO_PROXY=localhost,127.0.0.1
   ```

3. Restart the daemon:

   ```console
   $ systemctl --user restart sandpitd
   ```

The proxy in `HTTPS_PROXY` and `HTTP_PROXY` must be an `http://` or
`https://` proxy, as for `network.upstream_proxy`. When the settings have no
`network.upstream_proxy`, the daemon does not start with a SOCKS proxy in
these variables.

## Files and folders

Sandpit follows the XDG base directory specification.

| Folder | Default | Contents |
| --- | --- | --- |
| Config | `$XDG_CONFIG_HOME/sandpit`, else `~/.config/sandpit` | `settings.yaml`, `policy.yaml`, `ca.pem`, `secrets.json`, `secrets-index.json`, `custom-secrets.json`, `env-trust.json`, `desktop.yaml`, `hooks/` |
| Data | `$XDG_DATA_HOME/sandpit`, else `~/.local/share/sandpit` | `templates/`, `sandboxes/`, `mirror/` |
| State | `$XDG_STATE_HOME/sandpit`, else `~/.local/state/sandpit` | `audit.jsonl`, `sandpitd.log`, `oauth-placeholders.json` |
| Runtime | `$XDG_RUNTIME_DIR/sandpit`, else `/run/user/<uid>/sandpit` if `/run/user/<uid>` is your folder, else `/tmp/sandpit-<uid>` | `sandpitd.sock`, `sandpitd.pid`, `sb/` |

The daemon makes the folders with mode 0700. It does not start if the
runtime folder is a symbolic link, belongs to another user, or other users
can write to it. For the local daemon, the CLI and the SDK refuse such a
runtime folder too. They also check the peer credentials of the socket, and
they send nothing to a process of another user.

`/tmp` is open to all users, so on a host with other users, another user can
make `/tmp/sandpit-<uid>` before you. Sandpit then refuses the folder and
tells you so. Set `XDG_RUNTIME_DIR`, or `SANDPIT_RUNTIME_DIR`, to a folder
that only you can write to.

Run one daemon for each user. The daemon holds a lock in the config, data
and state folders. A second daemon with the same folders, for example a
daemon that a shell with another `XDG_RUNTIME_DIR` starts, does not start.
Its error names the socket of the running daemon.

### Files

| File | Contents |
| --- | --- |
| `<config>/settings.yaml` | The settings of the daemon. |
| `<config>/policy.yaml` | The network policy: the preset and your rules. |
| `<config>/ca.pem` | The public certificate of the Sandpit CA. The private key stays in the secret store. |
| `<config>/secrets.json` | The file fallback of the secret store, mode 0600. |
| `<config>/secrets-index.json` | The names and scopes of the secrets, with no values. |
| `<config>/custom-secrets.json` | The definitions of the custom secrets, with no values: the scope, the name, the host, the variables and the prefix of each one. Mode 0600. See [Custom secrets](credentials.md#custom-secrets). |
| `<config>/env-trust.json` | The environment files (`sandpit.yaml`) that you trust: the absolute path and the SHA-256 digest of each file. Mode 0600. |
| `<config>/desktop.yaml` | The settings of the desktop app. The daemon does not read this file. |
| `<config>/hooks/` | A place for your lifecycle hook scripts. |
| `<data>/templates/` | The pulled templates: an OCI image layout, and the unpacked files for the gVisor backend. |
| `<data>/templates/disks/` | The base disks of the microVM backends: one read-only disk file for each template image, `<hex>.ext4` with mode 0444. `<hex>` is the digest of the image. All sandboxes of a template share its base disk. See [Base disks](templates.md#base-disks). |
| `<data>/sandboxes/<id>/` | The disk and the state file (`sandbox.json`) of each sandbox. The disk of a microVM sandbox is the sparse file `disk.img`. Its size is the disk limit. |
| `<data>/mirror/` | The cache of the registry mirror: image manifests and blobs, which the mirror finds by their digests. `mirror.max_size` sets the maximum size. |
| `<state>/audit.jsonl` | The policy log, one JSON record on each line. |
| `<state>/sandpitd.log` | The daemon log, one JSON record on each line. |
| `<state>/oauth-placeholders.json` | The OAuth placeholders that the daemon gave to the sandboxes, with no tokens. The tokens stay in the secret store. Mode 0600. |
| `<runtime>/sandpitd.sock` | The API socket, mode 0600. |
| `<runtime>/sandpitd.pid` | The process ID of the daemon. |
| `<config>/sandpitd.lock`, `<data>/sandpitd.lock`, `<state>/sandpitd.lock` | The locks of the running daemon, with its process ID and its socket. They stay, empty, after the daemon stops. |
| `<runtime>/sb/<id>/` | The sockets, the logs and the runtime files of each running sandbox. |

The daemon reads `custom-secrets.json` at start. At each change of a custom
secret, it writes the full file again: first to a temporary file in the
same folder, then it renames that file. Do not edit the file while the
daemon runs, because the daemon then writes over your change. The daemon
ignores a definition in the file that is not valid. When the file is not
valid JSON, the daemon does not start, and the error names the file. Repair
the file, or remove it to start with no custom secrets.

### Change the folders

These variables change each folder. Sandpit uses the value as the folder,
and does not add `sandpit` to it:

| Variable | Folder |
| --- | --- |
| `SANDPIT_CONFIG_DIR` | Config |
| `SANDPIT_DATA_DIR` | Data |
| `SANDPIT_STATE_DIR` | State |
| `SANDPIT_RUNTIME_DIR` | Runtime |

Set the same values for the daemon and for the CLI. The CLI finds the API
socket in the runtime folder. For the systemd service, use a drop-in file
(see [Settings in the daemon environment](#settings-in-the-daemon-environment)).

Keep the runtime folder path short. Unix socket paths must be shorter than
108 bytes, and the runtime folder holds the sockets of each sandbox.

### Other variables

| Variable | Use |
| --- | --- |
| `SANDPIT_HOST` | The daemon that the CLI uses, the same as `--host`. `sandpit daemon start` and `stop` manage only the local daemon, so they refuse another socket: set `SANDPIT_RUNTIME_DIR` instead. Remote daemons (`ssh://` and `tcp://`) come in phase 4. |
| `SANDPIT_E2E_RUNSC` | The `runsc` binary for the end-to-end tests. The default is `runsc` in `PATH`. A path that is not an executable file counts as no `runsc` (see `SANDPIT_E2E_REQUIRE`). For contributors only. |
| `SANDPIT_E2E_REQUIRE` | When the value is `1`, the end-to-end tests fail if they find no `runsc`. Else they skip. For contributors only. |
| `SANDPIT_E2E_UPSTREAM_CA` | A PEM file that the end-to-end tests write to `network.upstream_ca_file`, for a TLS proxy on the test host. For contributors only. |
| `SANDPIT_E2E_TEMPLATE` | The template of the end-to-end test sandboxes. The default is `alpine:3.22`. For contributors only. |
| `SANDPIT_E2E_BIN` | The folder with the binaries for the end-to-end tests. The default is the `bin` folder of the repository. For contributors only. |

## Daemon options

`sandpitd` has these command-line options. The systemd unit uses none of
them.

| Option | Use |
| --- | --- |
| `-log-level` | `debug`, `info` (default), `warn` or `error`. |
| `-log-stderr` | Also write the log to stderr. |
| `-version` | Show the version and stop. |
