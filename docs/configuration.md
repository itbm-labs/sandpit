# Configuration

This page describes `settings.yaml`, the settings file of the daemon,
`desktop.yaml`, the settings file of the desktop app, and the files and
folders that Sandpit uses on the host. The network policy is in a different
file; see [Network policy](network-policy.md).

## The settings file

The settings are in `~/.config/sandpit/settings.yaml`. On Windows, they
are in `%LOCALAPPDATA%\sandpit\config\settings.yaml`.

- If the file does not exist, the daemon uses the defaults.
- A key that the file does not set keeps its default value.
- If the file has an error, the daemon keeps the old settings.
  `sandpit daemon reload` and the daemon log show the error. A
  `network.upstream_proxy` that is not an `http://`, `https://`, `socks5://`
  or `socks5h://` URL is an error.

### Change a setting

1. Show the settings with their values:

   ```console
   $ sandpit settings ls
   ```

2. Change a setting:

   ```console
   $ sandpit settings set resources.memory 8GiB
   ```

3. To use the default value again, remove the setting from the file:

   ```console
   $ sandpit settings unset resources.memory
   ```

The command checks the value before it writes the file. It keeps the
comments and the other keys. Then it makes the daemon read the file again. If
the setting applies only after a restart of the daemon, the command tells
you. It also warns you about an entry with a name that Sandpit does not know,
for example `agents.claud`.

| Command | Effect |
| --- | --- |
| `sandpit settings ls` | Lists the keys, their values and the source of each value. `--changed` leaves out the keys with the source `default`. `--wide` also shows the default and when a change applies. |
| `sandpit settings get KEY` | Prints one value, for example for a script. |
| `sandpit settings set KEY VALUE...` | Changes one key. Give the items of a list as more than one `VALUE`. |
| `sandpit settings set KEY --value-stdin` | Changes one key to the value on stdin. In a terminal, the command asks for the value with no echo. |
| `sandpit settings unset KEY...` | Removes keys or groups of keys from the file. |
| `sandpit settings edit` | Opens the file in your editor (`$VISUAL` or `$EDITOR`). The command checks the file before it saves it. When you change nothing and the file has an error, the command shows the error and returns exit code 125. |
| `sandpit settings path` | Prints the path of the file. |

For a value with a password, for example a proxy URL such as
`http://user:password@proxy.example.com:3128`, use `--value-stdin` or
`sandpit settings edit`. A value on the command line stays in the history
of your shell, and the other users of the computer can see it in the list
of the processes.

A command with `sudo` can make `root` the owner of the file. The daemon then
cannot read it, and the error has the text "permission denied". To make your
user the owner again, run the command of the hint, for example:

```console
$ sudo chown -hR "$(id -u):$(id -g)" ~/.config/sandpit/settings.yaml && chmod u+rwX ~/.config/sandpit/settings.yaml
```

The source of a value is one of these:

| Source | Meaning |
| --- | --- |
| `file` | The settings file sets the key. |
| `default` | No place sets the key. |
| `environment` | A variable of the daemon gives the value: `HTTPS_PROXY` or `HTTP_PROXY`, when `network.upstream_proxy` is empty. |
| `system` | The operating system gives the value: the proxy settings of macOS or Windows, when `network.upstream_proxy` and the proxy variables are empty. |
| `organisation` | The [organisation policy](org-policy.md) does not permit the value of the file or the default. The daemon then uses the value in the list. You can change the file, but the change has no effect until the organisation policy permits it. |

The commands need the daemon for the last three sources. When the daemon does
not run, they show and change only the file.

To turn approvals on or off, you can also use
[`sandpit policy approvals`](network-policy.md#approvals).

### Change the settings of a remote daemon

The commands also work for the daemon of another host, with `--host`. Your
token must have the `admin` scope. See [Remote access](remote.md).

```console
$ sandpit --host build settings set approvals.timeout 2m
```

- The output does not have the passwords and the tokens of the file. It
  shows `[hidden]` in their place, and in place of each argument of a
  driver plug-in or of a command in `credential_helpers.commands`.
- `settings edit` does not work.
- Some keys change only on the host itself. These keys name a program or a
  file of the host, open the host to other computers, or use the clipboard of
  the host:
  `runsc.path`, `runsc.extra_flags`, the `hooks` keys, `decision_hooks`,
  `network.upstream_ca_file`, the `microvm` keys, `ssh_agent.socket`,
  `oauth.open_command`, the `remote` keys, `event_sinks`,
  `credential_helpers.dirs`, `credential_helpers.pass_env`,
  `credential_helpers.commands`, `drivers.plugins`, the `personal` keys and
  the `clipboard` keys. The key `agent_hooks` also changes only there.

### Edit the file

You can also change the file with any program. Then tell the daemon to read
it again:

```console
$ sandpit daemon reload
```

The command shows the errors, and the keys that apply only after a restart.
It warns you about a key that Sandpit does not know, for example a key with a
typing error, with the line number and the name of the nearest key. Such a key
has no effect. It also warns you about a value that is out of its limits. The
daemon log has the same warnings, at the start and at a reload, and
`sandpit doctor` shows them too.

Reload works on Linux, macOS and Windows, and also with `--host`. On Linux and
macOS, `systemctl --user reload sandpitd` and the signal `SIGHUP` do the
same, but then only the daemon log shows the result.

The desktop app and the API can also change settings. See
[Change the settings from the desktop app or the API](#change-the-settings-from-the-desktop-app-or-the-api).

### When a change applies

The resource limits apply to new sandboxes. A sandbox keeps the limits that
it was made with. A rootless daemon on the gVisor backend applies the CPU,
memory and process limits only with cgroup v2 and the systemd user manager.
See
[Troubleshooting](troubleshooting.md#a-sandbox-uses-more-cpu-or-memory-than-its-limits).
The approval settings have an effect at once.

A reload also reads `policy.yaml`, the organisation policy, the event
sinks and `mcp.yaml` again. Each part reloads on its own. When one part has
an error, the daemon keeps the old state of that part and reloads the other
parts. An event sink with an error is disabled, and the other settings
apply.

A reload does not change these keys:

- `decision_hooks`
- `network.upstream_ca_file`
- `remote.ssh`, the `remote.tls` keys and `remote.http.listen`
- `drivers.plugins`

If you change one of these keys, restart the daemon. Until the restart,
the daemon uses the old values. `sandpit settings set` and
`sandpit daemon reload` then show the names of these keys. To restart the
daemon:

```console
$ sandpit daemon restart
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
agent_context: true
docker_container_ca: true
host_time_zone: true
agent_setup:
  "*": true
agent_config: off        # share | off
personal:
  dotfiles: https://github.com/me/dotfiles
  packages: [ripgrep]
  shell: zsh
clipboard:
  copy: ask              # ask | on | off
  paste_images: true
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
  notify: []
agent_hooks: true
notifications:
  desktop: auto          # auto | off
  terminal: auto         # auto | on | off
  events: [waiting-permission, waiting-input, finished, failed, approval]
decision_hooks:
  - exec: /home/me/bin/opa-check
    timeout: 2s
network:
  upstream_ca_file: /etc/ssl/corp-ca.pem
  upstream_proxy: http://proxy.example.com:3128
  upstream_proxy_resolves: false
  no_proxy: [intranet.example.com, 10.0.0.0/8]
agents:
  claude: registry.example.com/team/claude-code:1
  codex:
    version: latest
agent_models:
  opencode:
    provider: ollama
    name: coder:30b
agent_ask:
  claude: true
ssh_agent:
  socket: ""
file_events:
  enabled: true
  max_watches: 65536
ports:
  auto_publish: "off"    # off | ask | on
clone:
  auto_fetch: true
  origin: true
guard:
  revert_git_config: true
  host_files: true
templates:
  base_image: docker     # or slim, full, or your own image
  build_cache_size: 20GiB
oauth:
  browser_shim: true
  open_command: []
mirror:
  enabled: true
  max_size: 20GiB
  host_credentials: true
  upstreams:
    docker.io: https://mirror.example.com/hub
history:
  keep: true
  max_size: 1GiB
  max_age: 720h
usage:
  prices:
    example-large*:
      input: 4
      output: 20
      cache_read: 0.4
  budget:
    tokens: 50M
    period: day
    action: alert
remote:
  ssh: true
  tls:
    listen: ""           # for example 0.0.0.0:7443
  http:
    listen: ""           # for example 127.0.0.1:7780
mcp:
  gateway: true
  call_timeout: 60s
  max_result: 4MiB
  helper:
    idle_timeout: 10m
event_sinks:
  - name: audit-file
    type: jsonl
    path: /home/me/sandpit-events.jsonl
signatures:
  - images: ["ghcr.io/acme/**"]
    keys: ["ssh-ed25519 AAAA..."]
credentials:
  rate_limits:
    anthropic: 100/m
  only_injected: false
  own_key_hosts: []
credential_helpers:
  timeout: 10s
  cache_ttl: 5m
drivers:
  plugins: []
checkpoints:
  before_run: false
  before_apply: true
  keep: 10
tasks:
  parallel: 0
updates:
  check: false
detach_keys: ctrl-p,ctrl-q
```

### Keys

| Key | Default | Description |
| --- | --- | --- |
| `backend` | `auto` | The backend of new sandboxes: `auto`, `gvisor`, `libkrun`, `vz`, `microvm`, `openvmm` or the name of a driver plug-in of `drivers.plugins`. `auto` never selects a driver plug-in. `auto` selects the first backend that works on the host: `libkrun`, then `vz`, then `openvmm`, then `gvisor`. When no backend works, `auto` selects `gvisor` when the daemon has it, else the first backend of the daemon. The error of the create then tells why that backend does not work. The daemon keeps the result of the check of a backend for 10 minutes when the backend works, and for 15 seconds when it does not. `sandpit doctor` starts a new check. `microvm` selects the microVM backend of the host: `libkrun` on Linux, `vz` on macOS, `openvmm` on Windows. On Linux, `vz` and `openvmm` give an error. On macOS, `gvisor`, `libkrun` and `openvmm` give an error. On Windows, `gvisor`, `libkrun` and `vz` give an error. The releases have no macOS or Windows files yet (see [macOS](install.md#macos) and [Windows](install.md#windows)). A sandbox keeps the backend of its create, so a change applies only to new sandboxes. |
| `resources.cpus` | Half of the host CPUs, at least 1 | The CPU limit of a new sandbox. |
| `resources.memory` | Half of the host memory, from 512 MiB to 32 GiB. On macOS, a quarter, but at least 4 GiB | The memory limit of a new sandbox. On macOS, a sandbox keeps the memory that it used until it stops. On Windows, Sandpit does not read the memory of the host, and the default is 4 GiB. Give `0` (the default), or at least `256MiB`. |
| `resources.disk` | `64GiB` | The disk limit of a new sandbox: `0` (the default), or at least `1GiB`. On the gVisor backend, the daemon stops a sandbox that uses more than its limit. See [A sandbox stops at its disk limit](troubleshooting.md#a-sandbox-stops-at-its-disk-limit). On the microVM backends (`libkrun`, `vz` and `openvmm`), the limit is the size of the disk of the sandbox. When that disk is full, programs in the sandbox get the error "No space left on device", and the sandbox continues to run. |
| `approvals.enabled` | `false` | Ask the user about connections that no rule matches. See [Approvals](network-policy.md#approvals). This key does not change the approvals of SSH signatures. |
| `approvals.timeout` | `30s` | The time to wait for an answer, for a connection and for an SSH signature, from 1 second to 24 hours. With no answer, the decision is deny. |
| `docker` | `true` | Turn on Docker Engine in new sandboxes. A sandbox keeps the value of its create. On the gVisor backend, this feature is limited. On the microVM backends, the sandbox runs the full Docker Engine with its own network rules, and the Docker data is on the disk of the sandbox. |
| `agent_context` | `true` | Tell the agent about its sandbox: put a short text in the instruction file of the agent, in the home folder of the sandbox. With `false`, the next start of a sandbox removes the text. See [The text for the agent](concepts.md#the-text-for-the-agent). |
| `docker_container_ca` | `true` | Give the CA certificate of Sandpit to each container and to each `RUN` step of an image build in a sandbox. Then HTTPS to a host with a credential works in them. Sandpit does not change the images. A change applies at the next start of a sandbox. See [Docker in the sandbox](concepts.md#docker-in-the-sandbox). |
| `host_time_zone` | `true` | Give the name of the time zone of the host, for example `Europe/London`, to each sandbox in the variable `TZ`. See [Time zone](#time-zone). A change applies at the next start of a sandbox. |
| `agent_setup` | empty | For each agent, `true` or `false`: answer the questions of the first start of the agent. The key is an agent name, or `"*"` for each other agent. An agent with no value gets the answers. See [First start of an agent](#first-start-of-an-agent). A change applies at the next start of a sandbox. |
| `agent_config` | empty | `share` gives each sandbox a read-only copy of your own instructions, skills and commands for its agent, for example `~/.claude/CLAUDE.md`. `off` gives no copy. Empty has the effect of `off`, but the CLI asks one time if it can share them. `--agent-config` of `sandpit run` and `sandpit create` changes the value for one sandbox. See [Share your configuration of an agent](agents.md#share-your-configuration-of-an-agent). A change applies at the next start of a sandbox. |
| `personal.enabled` | `true` | Use your personal setup in each new sandbox. `false` turns it off, and keeps the other keys. `--no-personal` of `sandpit run` and `sandpit create` makes one sandbox without the setup. See [Your personal setup](personal.md). |
| `personal.dotfiles` | empty | A Git repository, or a folder of the daemon host, with your dotfiles. |
| `personal.install` | empty | The shell command that installs the dotfiles in the sandbox. |
| `personal.packages` | empty | Packages of the Linux distribution of the template, at most 128. |
| `personal.shell` | empty | The login shell, for example `zsh`. |
| `personal.git.name`, `personal.git.email` | empty | Your Git identity. Empty means the value of the Git configuration of the daemon host. A change applies at the next start of a sandbox. |
| `personal.git.sign` | `false` | Sign your commits and tags with the first key of your SSH agent. A change applies at the next start of a sandbox. |
| `personal.env` | empty | Environment variables for each sandbox, at most 64. A variable of the sandbox wins. A change applies at the next start of a sandbox. |
| `clipboard.copy` | `ask` | What occurs when a program in a sandbox copies text in a terminal session: `ask`, `on` or `off`. The CLI reads this key from the settings file of its own computer, also with a remote daemon. See [Copy text from a sandbox](personal.md#copy-text-from-a-sandbox). |
| `clipboard.paste_images` | `true` | Ctrl-V in the session of an agent pastes the image of your clipboard. The CLI reads this key, as for `clipboard.copy`. See [Paste an image into an agent](personal.md#paste-an-image-into-an-agent). |
| `runsc.path` | empty | The `runsc` binary. The `gvisor-bin` folder must be next to it. Empty means the first `runsc` with a `gvisor-bin` folder next to it: in the `PATH` of the daemon, then in the [folders of Sandpit](install.md#install-gvisor-runsc), then `/usr/local/bin/runsc`. |
| `runsc.platform` | `systrap` | The gVisor platform. |
| `runsc.extra_flags` | empty | Extra flags for each `runsc` command. |
| `microvm.libkrun_path` | empty | The libkrun library, for development builds only. Empty means `libkrun.so.1` of the Sandpit release. See [The files of the libkrun backend](install.md#the-files-of-the-libkrun-backend) for the folders that the daemon examines. Give an absolute path. A change applies at the next start of a sandbox. |
| `microvm.kernel_path` | empty | The guest kernel, for development builds: `libkrunfw.so.5` on Linux, the uncompressed kernel `Image` on a Mac with Apple silicon, `bzImage` on an Intel Mac, or on Windows an uncompressed kernel (`vmlinux` on x64, `Image` on Arm64). Empty means the kernel of the Sandpit package. Give an absolute path. A change applies at the next start of a sandbox. |
| `microvm.openvmm_path` | empty | The `openvmm.exe` program of the OpenVMM backend on Windows. Empty means the `openvmm.exe` of the Sandpit package. Give an absolute path. A change applies at the next start of a sandbox. See [The OpenVMM backend](#the-openvmm-backend). |
| `microvm.windows_appcontainer` | `false` | Run the processes of the OpenVMM backend in an AppContainer, in addition to the restricted token and the job object. This key applies only on Windows. A change applies at the next start of a sandbox. See [The OpenVMM backend](#the-openvmm-backend). |
| `hooks.create` | empty | Programs that run when a sandbox is made. Give absolute paths. See [Lifecycle hooks](#lifecycle-hooks). |
| `hooks.start` | empty | Programs that run when a sandbox starts. Give absolute paths. |
| `hooks.stop` | empty | Programs that run when a sandbox stops. Give absolute paths. |
| `hooks.notify` | empty | Programs that run for each notification. Give absolute paths. See [Lifecycle hooks](#lifecycle-hooks). |
| `agent_hooks` | `true` | Add a hook of Sandpit to each agent program in a sandbox, so that the agent tells when it works, waits or finished. `false` removes the hooks. The state of an agent is then more often a guess. A change applies at the next start of a sandbox. See [How Sandpit finds the state](agent-status.md#how-sandpit-finds-the-state). |
| `notifications.desktop` | `auto` | With `auto`, the desktop app shows the notifications while it runs, else the daemon shows them on the desktop. `off` shows no notification on a desktop. A change has an effect at once. See [Notifications](agent-status.md#notifications). |
| `notifications.terminal` | `auto` | With `auto`, a terminal that is attached to the agent shows a notification only when no desktop shows it. `on` shows each notification also in the terminal. `off` shows no notification of Sandpit in a terminal. A change has an effect at once. |
| `notifications.events` | see description | The events that cause a notification: `waiting-permission`, `waiting-input`, `finished`, `failed`, `idle` and `approval`. The default is all of them except `idle`. An empty list turns the notifications off. A change has an effect at once. |
| `decision_hooks` | empty | Decision hooks for connections that no rule matches. Each entry has `exec` (the absolute path of a program) or `url` (an `http` or `https` URL), and an optional `timeout` (default 2 seconds). A change applies at the next start of the daemon. See [Decision hooks](#decision-hooks) and [Decision hooks](network-policy.md#decision-hooks) in the page about the network policy. |
| `network.upstream_ca_file` | empty | A PEM file with more trusted CA certificates for upstream TLS, for example for a company TLS proxy. The gateway, the pulls of templates and kits, and the downloads of the agents trust these certificates. Each guest also trusts them, because the company proxy signs the connections that the gateway does not intercept. A change applies at the next start of the daemon. The trust of a guest changes at the next start of its sandbox after that: it then trusts each new certificate, and no longer trusts a certificate that you removed from the file. |
| `network.upstream_proxy` | empty | The proxy for outbound connections, for example `http://proxy.example.com:3128` or `socks5h://proxy.example.com:1080`. The URL starts with `http://`, `https://`, `socks5://` or `socks5h://`. The last two mean the same: the proxy gets the name of the host. The pulls of templates and kits and the downloads of the agents also use this proxy, but not for the hosts in `NO_PROXY` of the daemon. Empty means the `HTTPS_PROXY`, `HTTP_PROXY` and `NO_PROXY` variables of the daemon, then the [proxy of the operating system](#the-proxy-of-the-operating-system). |
| `network.no_proxy` | empty | The hosts that the daemon connects to with no proxy, at most 256. Each entry is a host name (also for its subdomains), `.example.com` (only the subdomains), an IP address, a CIDR block or `*`. A host can have a port. The key applies to the proxy of each source. A loopback address, for example `127.0.0.1`, never uses a proxy. A change has an effect at once. |
| `network.upstream_proxy_resolves` | `false` | For a network where only the upstream proxy resolves external names. With `true`, the gateway sends a name that the host cannot resolve to the proxy, if an allow rule names the host. The gateway cannot check the addresses of such a name. The daemon reads the value for each new connection. See [Networks where only the proxy resolves names](network-policy.md#networks-where-only-the-proxy-resolves-names). |
| `agents` | empty | A map from an agent name to the template and the version of the agent. The two rows below are its keys. To change more than the template and the version, use an agent file. See [Change a built-in agent](agents.md#change-a-built-in-agent). |
| `agents.<name>.template` | empty | A template reference, or the name of a [base template](templates.md#base-templates): `slim`, `docker` or `full`. A reference changes the default template of the agent. A name selects the base template of the official template of the agent. The short form `<name>: <template>` is the same. A change has an effect at once for new sandboxes. See [Use a custom template as the default of an agent](templates.md#use-a-custom-template-as-the-default-of-an-agent). |
| `agents.<name>.version` | `pinned` | The version of the agent in new sandboxes: `pinned` (the version that the Sandpit project tested), `latest` or a version number. It applies to the official template of the agent, so an agent has a template reference or a `version`, not both. The name of a base template can stand next to a `version`. `sandpit agent update` changes this key. A change has an effect at once for new sandboxes. A Sandpit version that is older than this key does not read a settings file with it. See [Agent versions](templates.md#agent-versions). |
| `agent_models` | empty | A map from an agent name to the model server of its new sandboxes. The name `"*"` is for each agent that has no entry of its own; put it in quotes in YAML. Each entry has the keys `agent_models.*` below. At most 64 entries. A change has an effect at once for new sandboxes. See [Local models](local-models.md). |
| `agent_models.<agent>.provider` | none | `ollama`, `lmstudio`, `llamacpp`, `vllm`, `openai-compatible`, `anthropic-compatible` or `openrouter`. `none` means the model service of the agent. The entry then has no other key. |
| `agent_models.<agent>.name` | empty | The name of the model on the server. Empty means the only model of the server. |
| `agent_models.<agent>.base_url` | empty | The URL of the server, as a program on the host uses it. Empty means the usual address of the provider. The compatible providers need a URL. Do not write a key in the URL. |
| `agent_models.<agent>.context_window` | `0` | The context window of the model in tokens. `0` means the value that the server gives. |
| `agent_ask` | empty | A map from an agent name to `true` or `false`. With `true`, the agent keeps its permission prompts in new sandboxes. The name `"*"` is for each agent that has no entry of its own. At most 64 entries. A change has an effect at once for new sandboxes. See [Permission prompts](agents.md#permission-prompts). |
| `ssh_agent.socket` | empty | The socket of the SSH agent on the host that the daemon forwards to sandboxes. Empty means the first socket of a fixed list that passes the checks of the daemon. The daemon does not read `SSH_AUTH_SOCK`. Give an absolute path. The daemon reads the value for each new guest connection, so a change has an effect at once, also for running sandboxes. See [The SSH agent socket of the host](credentials.md#the-ssh-agent-socket-of-the-host). |
| `file_events.enabled` | `true` | Replay the file events of the host in the guest, for a workspace in direct mode. Then programs in the guest that watch files see the changes that you make on the host. In review mode on Linux hosts, with gVisor or a microVM backend, the setting makes the sandbox look for changed files again (see [Limits of review mode](workspaces.md#limits-of-review-mode) and [Host changes in a microVM](workspaces.md#host-changes-in-a-microvm)). A change applies at the next start of a sandbox. A running sandbox keeps the value of its start, also when the daemon restarts. See [File watchers](workspaces.md#file-watchers). |
| `file_events.max_watches` | `65536` | The maximum number of folders that the daemon watches for each sandbox, from 1 to 1048576. The daemon also watches at most a quarter of the host limit `fs.inotify.max_user_watches` for each sandbox. Above the lower number, the sandbox gets the `file-events` limitation. A change applies at the next start of a sandbox. This key does not apply on macOS. See [Large workspaces](workspaces.md#large-workspaces). |
| `ports.auto_publish` | `off` | What Sandpit does with a port that a program in a sandbox listens on and that is not published. `off`: the CLI only shows the port at the end of `run` and `attach`. `ask`: the CLI also asks if you want to publish it. `on`: the daemon publishes the port on `127.0.0.1` with the same number when that host port is free, and removes it when the program stops. A change applies the next time that a program starts or stops to listen. See [Ports that programs listen on](ports.md#ports-that-programs-listen-on). |
| `clone.auto_fetch` | `true` | Get the commits of a sandbox in clone mode into your repository, as the branches `sandpit-NAME/*`. The daemon gets them when an agent session ends, when the sandbox stops, and before `sandpit rm -f` removes a running sandbox. It does not get the commits of a [task](parallel-agents.md#what-an-attempt-sees) that runs. With `false`, the daemon only counts the commits. Get them with `git fetch sandpit-NAME` while the sandbox runs. A change has an effect at once. See [Clone mode](workspaces.md#clone-mode). |
| `clone.origin` | `true` | Give the clone the remote `origin` of your repository, with no credentials in the URL. With `false`, the clone has only the remote `source`. A change has an effect for new sandboxes. See [The remote origin](workspaces.md#the-remote-origin). |
| `guard.revert_git_config` | `true` | Undo a change of the Git config that makes Git run a program on the host, for example `core.fsmonitor` or `core.hooksPath`. The daemon keeps a copy of the changed file. With `false`, the daemon only sends an alert, and the next Git command on the host can run the program. A change applies at the next start of a sandbox. See [Git config](workspaces.md#git-config). |
| `guard.host_files` | `true` | Compare the files of the workspace that run programs on the host, for example `.vscode/tasks.json` and `.envrc`, with the start of the session, and tell the changes at the end. A change applies at the next start of a sandbox. See [Other files that run on the host](workspaces.md#other-files-that-run-on-the-host). |
| `templates.base_image` | `docker` | The base image: the template of the `shell` agent and of the builder sandbox, and the base of the [official agent templates](templates.md#official-templates). Give the name of a [base template](templates.md#base-templates) (`slim`, `docker` or `full`) or a registry reference. `slim` has no Docker Engine, so with `slim` the builder sandbox uses `docker`. The base image is part of the name of each official agent template, so a change gives new names, and the next use of each agent makes its template again. The daemon and the CLI read this key. A change has an effect at once for new sandboxes. |
| `templates.build_cache_size` | `20GiB` | The maximum size of the build cache: `0`, or at least `1GiB`. The build cache is the disks of the builder sandboxes that the daemon keeps for the next build. `0` turns the build cache off, and each build then starts with an empty builder. The daemon reads this key when a build starts and when it ends. See [The build cache](templates.md#the-build-cache). |
| `oauth.browser_shim` | `true` | Set `BROWSER` in each sandbox to the Sandpit browser shim, `/run/sandpit-browser/sandpit-browser`. The shim sends each URL that a program in the sandbox opens to the daemon. The daemon checks the URL and the network policy of the sandbox. Then it opens the URL in a browser on the host. A change applies at the next start of a sandbox. See [OAuth and the browser shim](#oauth-and-the-browser-shim). |
| `oauth.open_command` | empty | The host command that opens a URL, for example `["/usr/bin/firefox", "--new-window"]`. The first item is an absolute path. The daemon adds the URL as the last argument, and runs the command with no shell. Empty means the first program that works of `$BROWSER`, `xdg-open`, `open` and `rundll32`. On Windows, the program must be a `.exe` or `.com` file. A change has an effect at once. See [OAuth and the browser shim](#oauth-and-the-browser-shim). |
| `mirror.enabled` | `true` | Turn on the pull-through registry mirror for Docker Engine in each sandbox. The mirror keeps the image layers in a cache on the host, so the next pull of the same image is fast. A change applies at the next start of a sandbox. See [The registry mirror](#the-registry-mirror). |
| `mirror.max_size` | `20GiB` | The maximum size of the cache of the registry mirror: `0`, or at least `1GiB`. `0` turns the cache off. The mirror then gets each pull from the registry and keeps nothing. A change has an effect at once for new downloads. See [The registry mirror](#the-registry-mirror). |
| `mirror.host_credentials` | `true` | Let the registry mirror use your registry credentials on the host. Then a sandbox can pull the private images that you can pull on the host, with no registry secret in the sandbox. A change has an effect at once. See [The registry mirror](#the-registry-mirror). |
| `mirror.upstreams` | empty | A map from a registry to the `https` URL of the registry to pull from in its place, for example `docker.io: https://mirror.example.com/hub`, at most 64. It applies to the pulls of templates and kits and to the registry mirror. A change has an effect at once. See [Pull through the registry of your company](templates.md#pull-through-the-registry-of-your-company). |
| `history.keep` | `true` | Keep the conversations of the agents on this computer when a sandbox stops or goes. `false` stops the copies, and does not remove the conversations that are there. A change has an effect at once. See [Conversation history](history.md). |
| `history.max_size` | `1GiB` | The maximum size of the history: `0`, or at least `16MiB`. Above it, the daemon removes the oldest conversations. `0` means no limit. A change has an effect at the next check, at most one hour later. |
| `history.max_age` | `720h` | How long the daemon keeps a conversation after its last change. The default is 30 days. `0` means no limit. A change has an effect at the next check, at most one hour later. |
| `usage.prices` | empty | A map from a model to its prices in US dollars for one million tokens: `input`, `output`, and the optional `cache_read`, `cache_write` and `cache_write_1h`. A name with `*` at the end is the start of a name. A change has an effect at once, also for old numbers. See [Prices](usage.md#prices). |
| `usage.budget.tokens` | `0` | The largest number of tokens of each sandbox, for example `20M`. The tokens of the cache count too. `0` means no limit. A budget that you give to a sandbox wins over `usage.budget`. A change of a `usage.budget` key has an effect at once. See [Budgets](usage.md#budgets). |
| `usage.budget.cost_usd` | `0` | The largest estimated cost of each sandbox in US dollars. `0` means no limit. |
| `usage.budget.period` | `total` | When the budget starts again: `day`, `month` or `total` (never). |
| `usage.budget.action` | `alert` | What happens after the budget. `alert` sends an alert. `block` also refuses more requests to the model APIs. |
| `remote.ssh` | `true` | Make the remote socket, `<runtime>/sandpitd-remote.sock` (on Windows, a named pipe). A client on another host connects to it over SSH. Each request on the remote socket needs a token. A change applies at the next start of the daemon. See [Remote access](#remote-access). |
| `remote.tls.listen` | empty | The address of the TLS listener of the daemon, for example `0.0.0.0:7443`. The host part is empty (all addresses), an IP address or a DNS name. The port is from 1 to 65535. Empty means no TLS listener. The listener uses TLS 1.3, and each request needs a client certificate and a token. A change applies at the next start of the daemon. |
| `remote.tls.names` | empty | The DNS names and IP addresses of the server certificate that the daemon makes, at most 32. Empty means the host name. A change applies at the next start of the daemon. |
| `remote.tls.cert_file`, `remote.tls.key_file` | empty | The PEM files of your own server certificate and its private key. Set both or neither. Empty means that the daemon makes its own CA and server certificate. It writes the certificates to `<data>/remote-tls/` and keeps the private keys in the secret store. Give absolute paths. A change applies at the next start of the daemon. |
| `remote.tls.client_ca_file` | empty | The PEM file of your own CA for client certificates. Empty means the CA of the daemon. With your own CA, the daemon cannot make client certificates. Give an absolute path. A change applies at the next start of the daemon. |
| `remote.http.listen` | empty | The address of the HTTP listener of the daemon, for a tunnel or a reverse proxy on the same computer, for example `127.0.0.1:7780`. It must be a loopback address (`127.0.0.1` or `[::1]`) and a port from 1 to 65535. Empty means no HTTP listener. The listener has no encryption, and each request needs a token. A change applies at the next start of the daemon. See [Connect over HTTP](remote.md#connect-over-http). |
| `mcp.gateway` | `true` | Turn on the MCP gateway in each sandbox. A change applies at the next start of a sandbox. See [The MCP gateway](#the-mcp-gateway). |
| `mcp.call_timeout` | `60s` | The longest time of one MCP request to a server, from 1 second to 10 minutes. A change has an effect at once. |
| `mcp.max_result` | `4MiB` | The largest result of one MCP request that the gateway sends to a sandbox, from `1KiB` to `32MiB`. A change has an effect at once. |
| `mcp.helper.resources.cpus`, `mcp.helper.resources.memory`, `mcp.helper.resources.disk` | 1 CPU, `512MiB`, the `resources.disk` value | The limits of a helper sandbox that runs a local MCP server. `0` means the value of the same key in `resources`. The smallest memory and disk limits are `64MiB`. A change applies to new helper sandboxes. |
| `mcp.helper.idle_timeout` | `10m` | Stop a helper sandbox that gets no MCP request for this time: `0`, or from 1 minute to 24 hours. `0` means that a helper sandbox stops only with its sandbox. A change has an effect at once. |
| `event_sinks` | empty | The places outside the daemon that get a copy of the daemon events, at most 16. Each entry has the keys `event_sinks[].*` below. The daemon reads this key again when you reload the settings. A sink with an error is disabled, and the daemon log shows the error. See [Event sinks](event-sinks.md). |
| `event_sinks[].name` | none | The name of the sink: 1 to 32 lower case letters, digits and `-`. Each sink has a different name. |
| `event_sinks[].type` | none | `jsonl` (a file with one JSON record on each line), `syslog` (RFC 5424), `otlp` (OpenTelemetry logs) or `http` (JSON lines in HTTP POST requests). |
| `event_sinks[].format` | `sandpit` | The format of the records: `sandpit` or `ocsf`. |
| `event_sinks[].types` | empty | The event types that the sink gets, for example `network.decision` and `alert`, at most 64. Empty means all types. |
| `event_sinks[].queue` | `10000` | The largest number of events that wait for the sink: `0`, or from 100 to 100000. `0` means the default. When the queue is full, the sink drops the oldest event. |
| `event_sinks[].path` | none | For `jsonl` only: the absolute path of the file. |
| `event_sinks[].network` | `unix` | For `syslog` only: `udp`, `tcp`, `tls` or `unix` (a local socket). |
| `event_sinks[].address` | empty | For `syslog` only: `host:port` for `udp`, `tcp` and `tls`, or the absolute path of a socket for `unix`. Empty is valid only for `unix`, and means the syslog socket of the host. |
| `event_sinks[].endpoint` | none | For `otlp` and `http` only: the URL of the collector. It starts with `https://`, or with `http://` for a loopback address such as `127.0.0.1` or `localhost`. It has no user name, password or fragment. With the `grpc` protocol, it has no path and no query. Errors do not show the URL. Put credentials, such as the API key of a collector, in the secret store, not in the URL. |
| `event_sinks[].protocol` | `http/protobuf` | For `otlp` only: `http/protobuf`, `http/json` or `grpc`. |
| `event_sinks[].tls_ca_file` | empty | For `otlp`, `http` and `syslog` with `tls` only: a PEM file of CA certificates that the sink trusts in addition to the system certificates. Give an absolute path. |
| `signatures` | empty | The rules for the signatures of kits and templates, at most 64. The daemon reads this key again when you reload the settings. See [Signatures](#signatures). |
| `signatures[].images` | none | 1 to 256 patterns of image references, for example `ghcr.io/acme/**`. `*` matches the text in one part between `/` characters. A part `**` matches any number of parts. A pattern with no tag and no digest also matches the reference with a tag or a digest. |
| `signatures[].keys` | none | 1 to 32 public keys: a PEM public key, such as the text of `cosign.pub`, or a line of an SSH public key. A signature of one of the keys is enough. |
| `credentials.rate_limits` | empty | A map from a binding name to a rate limit: `N/s`, `N/m` or `N/h`, with `N` from 1 to 999999, for example `100/m`. A binding name is a service such as `anthropic`, a custom secret, `kit:<credential name>` or `mcp:<server>`, with at most 64 characters. The name `"*"` sets the limit of each other binding; put it in quotes in YAML. The limit counts, for each sandbox, the requests into which the gateway writes the credential of the binding. Above the limit, the gateway refuses the request. At most 256 entries. Empty means no limit. A change has an effect at once. See [Rate limits](credentials.md#rate-limits). |
| `credentials.only_injected` | `false` | With `true`, a sandbox can use the hosts of the model APIs only with the credential that the gateway writes, and the code hosts (GitHub, GitLab, Bitbucket and Codeberg) only with that credential or with none. The gateway blocks a request with another credential, and a login in a sandbox. So a program in the sandbox cannot send data to the account of an attacker through these hosts. The gateway reads the value for each request. See [Keys that are not yours](network-policy.md#keys-that-are-not-yours). |
| `credentials.own_key_hosts` | empty | The hosts to which `credentials.only_injected` does not apply, at most 64: a host name, `*.example.com` for one label, or `**.example.com` for one or more labels, with no port. A change has an effect at once. |
| `credential_helpers.dirs` | `<config>/helpers` | The folders in which the daemon finds credential helpers (programs named `sandpit-credential-<name>`), at most 16. After them, the daemon also looks in the folder of the daemon program (`sandpitd`), which has the built-in helpers. Give absolute paths. A change has an effect at once. See [Credential helpers](credentials.md#credential-helpers). |
| `credential_helpers.timeout` | `10s` | The longest time of one call to a credential helper, from 1 second to 2 minutes. A change has an effect at once. |
| `credential_helpers.cache_ttl` | `5m` | The time for which the daemon keeps a value from a credential helper in memory: `0`, or from 10 seconds to 24 hours. `0` means no cache. A change has an effect at once. |
| `credential_helpers.pass_env` | empty | The names of more variables of the daemon environment that a credential helper gets, for example `VAULT_ADDR`, at most 64. A change has an effect at once. |
| `credential_helpers.commands` | empty | A map from a key to a command, for example `gh: [/usr/bin/gh, auth, token]`, at most 64. The credential helper `exec` runs the command, and its output is the value of the secret. A command starts with the absolute path of a program and has at most 64 items. A change has an effect at once. See [A secret from a command](credentials.md#a-secret-from-a-command). |
| `drivers.plugins` | empty | The backend drivers in separate programs, at most 16. Each entry has the keys `drivers.plugins[].*` below. The daemon starts only the plug-ins of this list. It never starts a program only because the program is in a folder. A change applies at the next start of the daemon. See [Driver plug-ins](plugins.md). |
| `drivers.plugins[].name` | none | The backend name of the plug-in: 1 to 32 lower case letters, digits and `-`, and the first character is a letter. It must not be the name of a built-in backend. Each plug-in has a different name. |
| `drivers.plugins[].path` | none | The absolute path of the program. |
| `drivers.plugins[].sha256` | none | The SHA-256 digest of the program, as 64 hex digits. The daemon does not start a program with another digest. |
| `drivers.plugins[].args` | empty | The arguments of the program, at most 64. Errors do not show the arguments. |
| `checkpoints.before_run` | `false` | Make a checkpoint of a sandbox before its agent starts. The checkpoint has the disk and the workspace. A change has an effect at once. See [Automatic checkpoints](checkpoints.md#automatic-checkpoints). |
| `checkpoints.before_apply` | `true` | Make a checkpoint of the host workspace before `sandpit apply` writes the changes of a sandbox in review mode. A change has an effect at once. See [Automatic checkpoints](checkpoints.md#automatic-checkpoints). |
| `checkpoints.keep` | `10` | The number of automatic checkpoints that a sandbox keeps, from 1 to 100. The daemon removes the oldest ones. It never removes a checkpoint that you made. A change has an effect at the next checkpoint. |
| `tasks.parallel` | `0` | The largest number of attempts of `sandpit task run` that run at the same time, for all tasks together, from 0 to 64. `0` means half of the host CPUs, at least 1 and at most 4. A change has an effect when the next attempt starts. See [Attempts that run at the same time](parallel-agents.md#attempts-that-run-at-the-same-time). |
| `updates.check` | `false` | Look for a new version of Sandpit. With `true`, the CLI asks GitHub for the latest release at most one time each day, and tells you in the terminal when there is one. It sends no data about you or your computer. Only the CLI on the computer of the file reads this key. The desktop app has its own key `update_channel`. A change has an effect at once. See [Look for a new version each day](install.md#look-for-a-new-version-each-day). |
| `detach_keys` | `ctrl-p,ctrl-q` | The keys that detach your terminal from a session, for `run`, `attach`, `exec -t` and the terminal dashboard. The syntax is that of Docker: keys with a comma between them. A key is one character, or `ctrl-` with a letter or one of `@`, `[`, `\`, `]`, `^`, `_`, for example `ctrl-a,d`. An empty value (`""`) turns the keys off. Only the CLI reads this key, from the file of its own computer, also with `--host`. The flag `--detach-keys` changes the keys for one command. A change has an effect at the next command. |

### Sizes and durations

- A size is a number of bytes, or a number with a unit: `512k`, `512m`,
  `4g`, `4GiB`, `4GB` or `1t`. All units are powers of 1024, so `4GB` is
  the same as `4GiB`.
- A duration is a number of seconds, or a number with a unit: `30s`, `2m`
  or `1h`.

### Time zone

With `host_time_zone: true`, the daemon sets `TZ` in each sandbox that
starts. The times of the logs and of the Git commits of an agent are then
the same as on the host.

- The daemon reads the name of the zone at each start of a sandbox. After
  you go to another time zone, stop the sandbox and start it again.
- On Linux and macOS, the name comes from the `TZ` variable of the daemon,
  or else from the link `/etc/localtime`. On Linux, the daemon also reads
  `/etc/timezone`.
- On Windows, the name comes only from the `TZ` variable of the daemon.
  Windows has other names for the time zones.
- When the daemon does not find the name, it sets no `TZ`, and the sandbox
  uses the time zone of its template (usually UTC).
- To give another time zone to one sandbox, use
  `sandpit run --env TZ=Asia/Tokyo`. This value has priority. A template
  with its own `TZ` variable also keeps it.
- The template must have the time zone data (the package `tzdata`). Without
  it, many programs show UTC.

The name of the time zone tells an agent, and the provider of its model, in
which region you are. To keep it private, set `host_time_zone: false`.

### First start of an agent

An agent asks questions at its first start, for example "Do you trust the
files in this folder?". In a sandbox, Sandpit knows the answers. At each
start of a sandbox, it writes them into the files of the agent. The first
screen of the agent is then its input prompt.

| Agent | Answers | Files in the sandbox |
| --- | --- | --- |
| `claude` | The theme "auto", the approval of the placeholder key, the trust in the workspace folder, and the warning about `--dangerously-skip-permissions`. | `~/.claude.json`, `~/.claude/settings.json` |
| `codex` | The sign-in with the API key, and the trust in the workspace folder. | `~/.codex/auth.json`, `~/.codex/config.toml` |
| `gemini` | The sign-in method. The official template turns the folder trust off. | `~/.gemini/settings.json` |
| `kiro` | The trust in the workspace folder, and the warning about `--trust-all-tools`. | `~/.kiro/settings/cli.json`, `~/.kiro/workspace-roots/` |

The `copilot`, `opencode` and `docker-agent` agents ask no such question.

- Sandpit writes only the values that the files do not have. Your own
  values stay, for example your theme or an API key that you rejected.
- Sandpit answers a warning about a mode with no permission prompts only
  when the start command turns this mode on. The official templates do that.
  When your template starts the agent with its permission prompts, the
  agent asks. Codex then also asks for the trust in the folder, because
  that trust sets its approval policy.
- Without a secret or a login for the agent, the sign-in screen of the agent
  stays, so that you can log in in the sandbox.
- Sandpit approves only its own placeholder. When you give Claude Code a key
  with `--env ANTHROPIC_API_KEY=...`, Claude Code asks for the approval.
- Sandpit writes no answers into a folder of the host. An example is
  `--mount ~/.codex:~/.codex`. A warning in `sandpit inspect NAME` names the
  files, and the agent asks its questions.
- In a kit sandbox, Sandpit writes the answers after the files and the hooks
  of the kits. The values of the kits stay.
- The trust in the workspace folder lets the hooks and the MCP servers of the
  workspace run in the sandbox. See
  [Trust in the workspace](security.md#trust-in-the-workspace).

To see the questions of Codex again, set:

```yaml
agent_setup:
  codex: false
```

To turn the answers off for all agents, use the key `"*"`. A sandbox keeps
the answers that it has.

### OAuth and the browser shim

The `oauth` keys control how a URL from a sandbox, or a login URL of the
CLI, opens on the host. See
[Log in in the sandbox](credentials.md#log-in-in-the-sandbox) and
[Approvals of URLs](network-policy.md#approvals-of-urls).

- With `oauth.browser_shim: true`, each sandbox that starts gets the
  variable `BROWSER=/run/sandpit-browser/sandpit-browser`. A sandbox that
  started with the shim off gets no `BROWSER` variable from Sandpit. A
  program in it cannot open a URL on the host. A change applies at the
  next start of a sandbox.
- The daemon uses `oauth.open_command` for each URL from the browser shim.
  `sandpit secret login` also reads `oauth.open_command` from the settings
  file, and uses it for the login URL on the host.
- Give the command as a list. The first item is the absolute path of the
  program. The other items are arguments. The daemon adds the URL as the
  last argument, as one item, and runs the command with no shell. So `~`,
  variables and quotes have no special meaning.
- A program works when it ends with the exit status 0, or when it still
  runs after a short time. When `oauth.open_command` is set, the daemon
  uses only this command.
- When `oauth.open_command` is empty, the daemon tries each program of its
  `BROWSER` variable, then the program of the system: `xdg-open` on Linux,
  `/usr/bin/open` on macOS, and `rundll32 url.dll,FileProtocolHandler` on
  Windows. The separator of the `BROWSER` list is `:` on Linux and macOS,
  and `;` on Windows. The daemon skips an entry with a space or `%s`, and
  a relative path with a folder. So it skips a path in
  `C:\Program Files`. Use `oauth.open_command` for such a program.
- On Windows, the program must be a `.exe` or `.com` file. Windows runs a
  `.bat` or `.cmd` file with `cmd.exe`, and `cmd.exe` reads characters of
  the URL as commands. The settings file accepts such a file, but the open
  of a URL then fails.

A command that does not start with an absolute path is an error:

```console
oauth.open_command must start with an absolute path, not "firefox"; the daemon runs the command with no shell and does not expand ~ or variables
```

Example for Linux:

```yaml
oauth:
  open_command: ["/usr/bin/firefox", "--new-window"]
```

Example for Windows:

```yaml
oauth:
  open_command: ['C:\Program Files\Mozilla Firefox\firefox.exe', '-new-window']
```

### The registry mirror

The `mirror` keys control the pull-through registry mirror of Docker
Engine in the sandboxes. See [Registry mirror](templates.md#registry-mirror).

- `mirror.enabled` applies at the next start of a sandbox. A running
  sandbox keeps the value of its start. A sandbox that started with the
  mirror off cannot reach the mirror, and pulls from the registries itself.
- `templates.build_cache_size` is `0`, or at least `1GiB`.
- `mirror.max_size` is `0`, or at least `1GiB`. A smaller value gives the
  error "mirror.max_size must be 0 or at least 1GiB, not 512MiB". A
  smaller maximum applies at the next write to the cache, or at the hourly
  check of the cache. With `0`, the mirror keeps nothing, and the hourly
  check removes the cache.
- `mirror.host_credentials` applies at once. With `false`, the mirror sends
  no registry credentials. A pull of a private image then needs a registry
  login in the sandbox. See
  [Private images and host credentials](templates.md#private-images-and-host-credentials).

`sandpit doctor` and `sandpit system info` show the state of the mirror.
When its cache does not open at the start of the daemon, the mirror is
off. See
[The registry mirror is not available](troubleshooting.md#the-registry-mirror-is-not-available).

### The OpenVMM backend

The `microvm.openvmm_path` and `microvm.windows_appcontainer` keys apply
only on Windows. See
[The openvmm backend on Windows](security.md#the-openvmm-backend-on-windows).

- Leave `microvm.openvmm_path` empty to use the `openvmm.exe` of the
  installer, in `%ProgramFiles%\Sandpit\bin`. Set it only for a build of
  OpenVMM that you made yourself. A value that is not an absolute path
  gives the error "microvm.openvmm_path must be an absolute path".
- `microvm.kernel_path` also applies on Windows. Empty means the kernel in
  `%ProgramFiles%\Sandpit\lib\guest\<arch>`.
- With `microvm.windows_appcontainer: true`, the helper and `openvmm.exe`
  run in an AppContainer with no capabilities. The AppContainer can read
  only the folders that all application packages can read, for example
  `%ProgramFiles%`. So an `openvmm_path` or a `kernel_path` in your user
  folder does not work in this mode.
- The builder VM of the agent templates and the export VM of
  `sandpit template save` never use the AppContainer.
- The data folder and the runtime folder must not have a comma, a
  semicolon or an equals sign in their paths, because OpenVMM cannot use
  them. A shared host folder must not have a comma in its path.
- The disk of a sandbox is a sparse file. The data folder must be on an
  NTFS or ReFS drive.

### Remote access

The `remote` keys control how programs on other computers use the daemon.
See [Remote daemons](remote.md).

- `remote.ssh` is on by default. The daemon makes the remote socket. A
  client connects over SSH, and runs `sandpit system dial-stdio` on the
  server.
- `remote.tls.listen` turns on the TLS listener. The listener uses TLS 1.3.
  Each connection needs a client certificate.
- `remote.http.listen` turns on the HTTP listener, for a tunnel or a
  reverse proxy on the same computer. The listener has no encryption, so
  the key accepts only a loopback address. See
  [Connect over HTTP](remote.md#connect-over-http).
- Each request on the remote socket, on the TLS listener or on the HTTP
  listener needs a token.
  Make tokens with `sandpit token create`. See
  [Tokens and scopes](remote.md#tokens-and-scopes).
- With no `remote.tls.cert_file`, the daemon makes its own CA and server
  certificate. Make a client bundle with
  `sandpit system tls client create NAME`. See
  [Connect over TLS](remote.md#connect-over-tls).
- A sandbox cannot connect to the address of the TLS listener or of the
  HTTP listener. The gateway refuses the connection with the rule
  `builtin:daemon-api`. The daemon also refuses a kit host port
  (`host-port@1`) to these listeners.
- A change of a `remote` key applies at the next start of the daemon.

### The MCP gateway

The `mcp` keys control the MCP gateway of the sandboxes. The server
definitions are in another file, `<config>/mcp.yaml`. See
[MCP servers](mcp.md).

- With `mcp.gateway: false`, a sandbox that starts gets no MCP gateway,
  and its agent gets no `mcp-gateway` entry. A running sandbox keeps the
  value of its start.
- `mcp.call_timeout` and `mcp.max_result` apply at once. A server
  definition can have a longer time with `--timeout`, up to 1 hour.
- `mcp.helper.resources` sets the limits of a helper sandbox. A helper
  sandbox runs a local MCP server. A server definition can have its own
  limits. A change applies to new helper sandboxes.
- `mcp.helper.idle_timeout` stops a helper sandbox that gets no request for
  this time. A change applies at once.
- A reload reads `mcp.yaml` again. When `mcp.yaml` does not open at the
  start of the daemon, the MCP commands fail with HTTP 503. Correct or
  remove the file, then restart the daemon.

### Event sinks

`event_sinks` sends a copy of the daemon events to a file, a syslog
server, an OpenTelemetry collector or an HTTP endpoint. See
[Event sinks](event-sinks.md).

- A reload reads `event_sinks` again. A sink that did not change
  continues to run.
- Put the credential of a sink in the secret store with
  `sandpit system sinks credential NAME`. Do not put it in the URL.
- An `otlp` or `http` sink uses `HTTPS_PROXY` and `NO_PROXY` of the daemon.
  `network.upstream_proxy` does not apply to sinks.
- An organisation policy can add sinks that you cannot change. See
  [Organisation sinks](event-sinks.md#organisation-sinks).

### Signatures

`signatures` names the images of kits and templates that must have a
signature, and the public keys that can sign them:

```yaml
signatures:
  - images: ["ghcr.io/acme/**"]
    keys:
      - ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFUHglVyondunw9muuPx5iK6kAly94X72cNq2+pWEfSk
      - |
        -----BEGIN PUBLIC KEY-----
        ...
        -----END PUBLIC KEY-----
```

- The daemon looks for the signature in the registry each time that it pulls
  a kit or a template that a rule names. With no signature of a key of the
  rule, the pull fails with the code `forbidden`, and the store does not keep
  the image.
- A create and a recreate compare the image in the store with the rules
  again. An image that was there before the rule needs a new pull. The same
  is true for an image that you built, saved or imported with a name that a
  rule matches.
- The rules also count for a base image: `templates.base_image`, the image of
  a dev container and `base_image` in a request. The daemon checks the
  signature before it makes the agent template on the image. When a rule is
  newer than the agent template, the next create looks for the signature
  again.
- When more than one rule matches an image, the image needs a signature for
  each of them. The rules of the
  [organisation policy](org-policy.md#signatures) add to your rules.
- An image that no rule names needs no signature.
- `sandpit template ls` and `sandpit kit ls` show the fingerprints of the
  keys in the column `SIGNED BY`.

Sign an image with [cosign](https://docs.sigstore.dev/cosign/) and a key:

```sh
cosign sign --key cosign.key ghcr.io/acme/tools@sha256:DIGEST
```

For a kit, `sandpit kit push --key` does the same with an SSH key. See
[Publish a kit](kits.md#publish-a-kit).

The daemon reads the signature tag of cosign (`sha256-DIGEST.sig`) and the
Sigstore bundles that refer to the image.

Limits:

- The daemon does not accept a keyless signature (a signature with a
  certificate for an identity). It also does not look in a transparency log.
- The rules do not apply to the base templates of Sandpit, which Sandpit pins
  by digest, and to the agent templates that the daemon makes on them.
- The rules do not apply to a sandbox that exists, and to the template of a
  sandbox that you import.

### Rate limits of credentials

`credentials.rate_limits` limits how often a sandbox can use a
credential. Each sandbox has its own limits. See
[Rate limits](credentials.md#rate-limits).

```yaml
credentials:
  rate_limits:
    anthropic: 100/m
    mcp:search: 30/m
    "*": 1000/h
```

- Above a limit, the gateway does not send the request. The sandbox gets
  HTTP 429 with a `Retry-After` header. An MCP server call gets the error
  -32003.
- After a reload, the new limit applies at the next request.
- The limits are in the memory of the daemon. A restart of the daemon
  gives each binding its full limit again.

### Credential helpers

A credential helper is a program on the host that gives the value of a
secret, for example from a password manager. See
[Credential helpers](credentials.md#credential-helpers).

- The daemon finds the helper `NAME` as the program
  `sandpit-credential-NAME` in the folders of `credential_helpers.dirs`.
  Then it looks in the folder of the daemon program.
- The program and its folders must belong to the user of the daemon or to
  root. The group and other users must not be able to write to them.
- A helper gets only `PATH`, `HOME`, `XDG_RUNTIME_DIR` and
  `DBUS_SESSION_BUS_ADDRESS` of the daemon environment. On Windows, it
  also gets `USERPROFILE`, `APPDATA`, `LOCALAPPDATA` and `SystemRoot`. Add
  more names with `credential_helpers.pass_env`, for example `VAULT_ADDR`.
- The daemon keeps a value in memory for `credential_helpers.cache_ttl`.
  It never writes a value from a helper to a file.
- The helper `exec` is a part of the daemon. It runs only the commands of
  `credential_helpers.commands`. See
  [A secret from a command](credentials.md#a-secret-from-a-command).
- A change of a `credential_helpers` key applies at once.

### Driver plug-ins

`drivers.plugins` adds backends that run in separate programs. See
[Driver plug-ins](plugins.md).

- The daemon starts only the programs of this list. Before it starts a
  program, it checks the SHA-256 digest of the program.
- The program and its folders must belong to the user of the daemon or to
  root. The group and other users must not be able to write to them. On
  Windows, the daemon does not do this check.
- A plug-in runs as the user of the daemon. Install only plug-ins that you
  trust.
- The daemon reads `drivers.plugins` only when it starts. After a change,
  restart the daemon.
- An organisation policy can turn off driver plug-ins.

### Change the settings from the desktop app or the API

The desktop app changes the default backend, the default resources and
`agent_config` in **Settings** > **Defaults**. It uses
`PUT /v1/system/settings` of the API.

- The daemon writes the change to `settings.yaml`, and keeps the comments
  and the other keys of the file.
- The file can be a symbolic link, for example to a folder with your
  dotfiles. The daemon keeps the link and changes the target. The same is
  true for `policy.yaml`, `mcp.yaml` and `hosts.yaml`.
- The change applies at once to the sandboxes that you make after it. No
  reload is necessary.
- A resource value of `0` removes its key from the file, so the default of
  the host applies.
- When `settings.yaml` has an error, the daemon does not change the file.
  The answer is an error with the hint "Fix the error in the settings
  file, then try again."

The app also changes the keys `history.*` in **Settings** > **History**, and
the keys `notifications.desktop`, `notifications.terminal` and
`notifications.events` in **Settings** > **Notifications**. It cannot change
the other keys. Use `sandpit settings` or the file. The API can change each key with
[`PATCH /v1/system/settings/keys`](api.md#keys-of-the-settings-file).

### The level of the daemon log

The daemon writes its log with the level `info`. To see more, change the
level while the daemon runs:

```console
$ sandpit daemon log-level debug
```

The levels are `debug`, `info`, `warn` and `error`. The level applies until
the daemon stops. With no level, the command prints the present level.

### Lifecycle hooks

A lifecycle hook is a program on the host. The daemon runs it when a
sandbox is made (`hooks.create`), when a sandbox starts (`hooks.start`)
and when a sandbox stops (`hooks.stop`). It also runs the programs of
`hooks.notify` for each [notification](agent-status.md#notifications), for
example when an agent waits for you or when a task ended.

- Only the settings file can add hooks. A template, a kit or an
  environment file cannot add them.
- Give the absolute path of each program. With a relative path, the daemon
  does not start, and a reload keeps the old settings. The daemon runs the
  program with no shell, and does not expand `~` or variables.
- Before each run, the daemon checks the program. The program, its folder
  and its real folder after symbolic links must belong to the user of the
  daemon or to root. On Windows, they can also belong to SYSTEM,
  Administrators or TrustedInstaller. The group and other users (on
  Windows, other accounts) must not be able to write to them. The daemon
  skips a hook that is not safe, and writes a warning to its log.
- The hooks of an event run one after the other, in the background. A
  hook that fails, or that runs for more than 30 seconds, does not stop
  the operation. The daemon writes a warning to its log.
- A hook runs in the folder `/`. It gets no input, and the daemon discards
  its output.

You can keep your hook programs in `~/.config/sandpit/hooks/`. To correct
a hook that is not safe, run for example `chmod go-w` on the program and
its folder.

A hook gets these variables:

| Variable | Value |
| --- | --- |
| `SANDPIT_HOOK` | `lifecycle`. |
| `SANDPIT_EVENT` | `create`, `start`, `stop` or `notify`. |
| `SANDPIT_SANDBOX_ID` | The sandbox ID. |
| `SANDPIT_SANDBOX_NAME` | The sandbox name. |
| `SANDPIT_AGENT` | The agent name. |
| `SANDPIT_WORKSPACE` | The workspace path. It is empty for a mountless sandbox. |
| `SANDPIT_BACKEND` | The backend of the sandbox, for example `gvisor`. |

A `hooks.notify` program also gets these variables:

| Variable | Value |
| --- | --- |
| `SANDPIT_TASK` | The name of the task, for the end of a [task](parallel-agents.md). The variables of the sandbox and the agent are then empty, and `SANDPIT_WORKSPACE` is the repository. For the other notifications, the variable is not set. |
| `SANDPIT_NOTIFICATION` | The event: a value of `notifications.events`. |
| `SANDPIT_TITLE` | The title, for example `claude-my-app waits for your permission`. |
| `SANDPIT_MESSAGE` | The message, or an empty value. It can be a text of the agent, so do not use it as a command. It has one line with no control characters, and it does not start with a hyphen. |

A hook also gets these variables of the daemon environment, when the
daemon has them: `PATH`, `HOME`, `USER`, `LOGNAME`, `LANG`, `LC_ALL`, `TZ`,
`TMPDIR`, `XDG_RUNTIME_DIR` and `DBUS_SESSION_BUS_ADDRESS`. With the last
two, a hook can send a desktop notification. On Windows, a hook also gets
`SystemRoot`, `SystemDrive`, `windir`, `ComSpec`, `PATHEXT`, `TEMP`,
`TMP`, `USERPROFILE`, `USERNAME`, `APPDATA`, `LOCALAPPDATA`,
`ProgramData` and `ProgramFiles`. No other variable of the daemon goes to
a hook. So a hook never gets a secret, a token or a proxy setting from
the daemon environment.

### Decision hooks

`decision_hooks` adds programs or HTTP endpoints that decide about a
connection when no rule matches. The protocol is in
[Decision hooks](network-policy.md#decision-hooks) in the page about the
network policy.

- Only the settings file can add your decision hooks. An organisation
  policy can also add hooks. Its hooks come first.
- Each entry has `exec` or `url`, not both. `exec` is the absolute path of
  a program. `url` is an `http` or `https` URL with a host. `timeout` must
  not be negative. With another value, the daemon does not start, and a
  reload keeps the old settings.
- Before each run of an `exec` hook, the daemon checks the program, as for
  a [lifecycle hook](#lifecycle-hooks). When the program is not safe, the
  hook does not decide.
- An `exec` hook runs with no shell. It gets the variable
  `SANDPIT_HOOK=decision`, and the same variables of the daemon
  environment as a lifecycle hook, but not `XDG_RUNTIME_DIR` or
  `DBUS_SESSION_BUS_ADDRESS`.
- The input of a hook has the field `phase`: `connection`, `http` or
  `dns`. At the `dns` phase, the sandbox asks for the address of a name
  that no rule lets resolve. Then `port` is 0, and the input has no `ip`,
  `method` or `path`. The daemon asks the hooks at this phase only when
  approvals are off. When a hook allows the name at this phase, the hooks
  still decide each connection to that name.
- The `path` of the input has no query string, because a query string can
  hold a secret.
- A change of `decision_hooks` applies at the next start of the daemon.

### Settings in the daemon environment

Some settings are environment variables of the daemon, for example
`HTTPS_PROXY`. The variables of your shell do not change a daemon that runs.

On Linux, the daemon usually runs as a systemd user service. Add a drop-in
file:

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

3. Restart the service, so that the daemon gets the new environment:

   ```console
   $ sandpit daemon restart
   ```

With no service, for example on macOS, `sandpit daemon start` gives the
daemon the variables of your shell. Set them, and start the daemon again:

1. Stop the daemon. The sandboxes keep running:

   ```console
   $ sandpit daemon stop
   ```

2. Set the variables, and start the daemon from the same shell:

   ```console
   $ export HTTPS_PROXY=http://proxy.example.com:3128
   $ export NO_PROXY=localhost,127.0.0.1
   $ sandpit daemon start
   ```

To keep the variables for the next start, add the two `export` lines to the
profile of your shell, for example `~/.zprofile`.

When the desktop app installed the daemon as a launchd agent on macOS,
launchd starts the daemon, and the variables of the shell have no effect.
Between the stop and the start, use `launchctl setenv` for each variable. Do
this again after each login:

```console
$ launchctl setenv HTTPS_PROXY http://proxy.example.com:3128
$ launchctl setenv NO_PROXY localhost,127.0.0.1
```

The proxy in `HTTPS_PROXY` and `HTTP_PROXY` can have the same schemes as
`network.upstream_proxy`. When the settings have no `network.upstream_proxy`,
the daemon does not start with another scheme in these variables.

### The proxy of the operating system

On macOS and Windows, the daemon reads the proxy settings of the operating
system when `network.upstream_proxy` and the proxy variables are empty. It
reads them again each 30 seconds.

- On macOS, the daemon uses the proxies for HTTPS, HTTP and SOCKS, and the
  list of the hosts with no proxy. macOS keeps the password of a proxy in the
  keychain, and the daemon does not read it. For a proxy with a password, set
  `network.upstream_proxy`.
- On Windows, the daemon uses the manual proxy, and not a SOCKS proxy.
- The daemon does not run a proxy script (PAC), and it does not search for a
  proxy (WPAD). `sandpit doctor` tells when the operating system has only a
  proxy script. Then find the address of the proxy in the script, and set
  `network.upstream_proxy`.

`sandpit doctor` shows the proxy that the daemon uses, with no password.

## Files and folders

On Linux and macOS, Sandpit follows the XDG base directory specification.

| Folder | Default | Contents |
| --- | --- | --- |
| Config | `$XDG_CONFIG_HOME/sandpit`, else `~/.config/sandpit` | `settings.yaml`, `policy.yaml`, `ca.pem`, `secrets.json`, `secrets-index.json`, `custom-secrets.json`, `env-trust.json`, `desktop.yaml`, `agents/`, `hooks/`, `tokens.json`, `hosts.yaml`, `mcp.yaml`, `kit-grants.json`, `secret-helpers.json`, `helpers/`, `ssh/` |
| Data | `$XDG_DATA_HOME/sandpit`, else `~/.local/share/sandpit` | `templates/`, `sandboxes/`, `history/`, `usage/`, `mirror/`, `remote-tls/`, `import/`, `builds/`, `checkpoints/`, `package-caches/`, `tasks/`, `daemon-id`, `layout.json`, `agent-versions.json`, `kit-builds.json`, `volumes/`, `host-mounts/`, `plugins/`, `skills/` |
| State | `$XDG_STATE_HOME/sandpit`, else `~/.local/state/sandpit` | `audit.jsonl`, `sandpitd.log`, `oauth-placeholders.json`, `org-policy.json`, `notifications.json`, `cli-shown.json`, `agent-builds/`, `guard/`, `setup/` |
| Runtime | `$XDG_RUNTIME_DIR/sandpit`, else `/run/user/<uid>/sandpit` if `/run/user/<uid>` is your folder, else `~/.sandpit/run` on macOS, else `/tmp/sandpit-<uid>` | `sandpitd.sock`, `sandpitd-remote.sock`, `sandpitd.pid`, `sb/` |

macOS removes old files from the temporary folder. For this reason, the
runtime folder is in your home folder on macOS. The path of a Unix socket
has a limit of 103 bytes there. If the path of your home folder has more
than 49 bytes, Sandpit uses `$TMPDIR/sandpit-<uid>`.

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

### Folders on Windows

On Windows, the folders are in `%LOCALAPPDATA%\sandpit`. Sandpit does not
read the XDG variables there.

| Folder | Default |
| --- | --- |
| Config | `%LOCALAPPDATA%\sandpit\config` |
| Data | `%LOCALAPPDATA%\sandpit\data` |
| State | `%LOCALAPPDATA%\sandpit\state` |
| Runtime | `%LOCALAPPDATA%\sandpit\run`, or `%LOCALAPPDATA%\sp` when the sockets of a sandbox in `sandpit\run` would be too long |

- Sandpit makes your user the owner of each new folder, and gives the
  folder an access list for your user and LocalSystem only.
- The daemon does not start when the runtime folder is a symbolic link or
  a junction, belongs to another user, or another account can write to it.
- The owner of the runtime folder can also be the Administrators group.
  Windows makes this group the owner of a new folder when you make it in an
  elevated terminal ("Run as administrator"). Sandpit accepts such a folder
  when only your user, LocalSystem and Administrators can write to it. The
  daemon then makes your user the owner.
- The API is a named pipe, not a socket file. See
  [Start the daemon on Windows](install.md#start-the-daemon-on-windows).
- A socket path on Windows has at most 107 bytes. When the path of
  `%LOCALAPPDATA%` is long, set `SANDPIT_RUNTIME_DIR` to a short path, for
  example `C:\sp`. See
  [A socket path is too long](troubleshooting.md#a-socket-path-is-too-long).

### Files

| File | Contents |
| --- | --- |
| `<config>/settings.yaml` | The settings of the daemon. |
| `<config>/.settings.yaml.lock` | The lock for a change of `settings.yaml`, so that the daemon and the CLI do not change it at the same time. It is empty and stays. |
| `<config>/policy.yaml` | The network policy: the preset and your rules. |
| `<config>/ca.pem` | The public certificate of the Sandpit CA. The private key stays in the secret store. |
| `<config>/secrets.json` | The file fallback of the secret store, mode 0600. |
| `<config>/secrets-index.json` | The names and scopes of the secrets, with no values. |
| `<config>/custom-secrets.json` | The definitions of the custom secrets, with no values: the scope, the name, the hosts, the places, the variables and the prefix of each one. Mode 0600. See [Custom secrets](credentials.md#custom-secrets). |
| `<config>/env-trust.json` | The environment files (`sandpit.yaml`) that you trust: the absolute path and the SHA-256 digest of each file. Mode 0600. |
| `<config>/desktop.yaml` | The settings of the desktop app. The daemon does not read this file. See [The settings of the desktop app](#the-settings-of-the-desktop-app). |
| `<config>/agents/` | The [agent files](agents.md#your-own-agents), one `NAME.yaml` for each agent of your own. You can edit them. |
| `<config>/hooks/` | A place for your lifecycle hook scripts. |
| `<config>/tokens.json` | The API tokens of the daemon: the ID, the name, the scope and a SHA-256 hash of each token, with no token value. Mode 0600. |
| `<config>/hosts.yaml` | The remote hosts of the CLI: the name and the URL of each host, the names of its extra headers, and the references of its credentials in the secret store. It holds no token, private key or header value. |
| `<config>/host-secrets.json`, `<config>/host-secrets-index.json` | The credentials of the saved hosts when the keychain does not work, mode 0600, and the names of these credentials. |
| `<config>/mcp.yaml` | The MCP server definitions, with no secret values. Mode 0600. |
| `<config>/kit-grants.json` | The kit grants: the permissions of each kit that you approved. Mode 0600. |
| `<config>/secret-helpers.json` | The credential helper of each secret that a helper gives, and the key of the secret in the helper, with no values. Mode 0600. |
| `<config>/helpers/` | The default folder of the credential helpers (`credential_helpers.dirs`). |
| `<config>/ssh/` | The SSH files of `sandpit editor`: the SSH configuration that `~/.ssh/config` includes, and the `known_hosts` file of the sandboxes. |
| `<data>/templates/` | The pulled templates: an OCI image layout, and the unpacked files for the gVisor backend in `layers/` and `rootfs/`. Templates with the same lower layers share the folders in `layers/`. See [Shared layers](templates.md#shared-layers). |
| `<data>/templates/disks/` | The base disks and the layers disks of the microVM backends: read-only disk files `<hex>.ext4` with mode 0444. `<hex>` is the digest of the image, or a hash of the layers for a disk that templates can share. All sandboxes of a template share its disks. See [Base disks](templates.md#base-disks). |
| `<data>/sandboxes/<id>/` | The disk and the state file (`sandbox.json`) of each sandbox. The disk of a microVM sandbox is the sparse file `disk.img`. Its size is the disk limit. |
| `<data>/checkpoints/<id>/` | The checkpoints of each sandbox: one folder for each checkpoint, and `workspace.git`, the private Git repository with the copies of the workspace. See [Checkpoints and forks](checkpoints.md). |
| `<data>/tasks/<id>/` | The tasks of `sandpit task run`: `task.json`, and the logs and the result of each attempt. See [Parallel agents and pull requests](parallel-agents.md). |
| `<data>/history/` | The conversations of the agents that Sandpit keeps: one folder for each conversation, with `entry.json` and the files. They can have secrets. Mode 0600. See [Conversation history](history.md). |
| `<data>/usage/` | The tokens of the agents: one file for each day, and `budgets.json` with the budgets of the sandboxes. They have only numbers and names. Mode 0600. Sandpit removes a file after 400 days. See [Tokens, cost and budgets](usage.md). |
| `<data>/mirror/` | The cache of the registry mirror: image manifests and blobs, which the mirror finds by their digests. `mirror.max_size` sets the maximum size. |
| `<data>/remote-tls/` | The certificates of the TLS listener: the Sandpit CA of the listener and the server certificate. It holds no private key: the private keys stay in the secret store. |
| `<data>/import/` | The staging folder of template and sandbox imports. The daemon removes what an import leaves in it. |
| `<data>/daemon-id` | The ID of the daemon. It stays the same when the daemon restarts. |
| `<data>/agent-versions.json` | The versions of the agents that are not the pinned versions, with the checksums of their files, and the result of the last check for new versions. When you delete the file, the daemon gets the checksums from the vendors again. |
| `<data>/layout.json` | The version of the layout of the data folder, and the version of the last daemon that used the folder. An earlier version of Sandpit does not start with a layout that it does not know. |
| `<data>/kit-builds.json` | The index of the local cache of `sandpit kit build`. |
| `<data>/volumes/` | The kit volumes. A volume stays when its sandbox is removed. |
| `<data>/package-caches/` | The package caches that sandboxes share. A cache stays when its sandboxes are removed. See [Package caches](package-caches.md). |
| `<data>/host-mounts/` | The host mounts of kits. |
| `<data>/skills/` | The [skills](skills.md) that you added, with the source, the commit and the license of each one. |
| `<data>/plugins/` | The sockets and the logs of the driver plug-ins (`drivers.plugins`). |
| `<state>/audit.jsonl` | The policy log, one JSON record on each line. |
| `<state>/sandpitd.log` | The daemon log, one JSON record on each line. At 10 MiB, the daemon copies it to `sandpitd.log.1` and empties it. It keeps two old files, `sandpitd.log.1` and `sandpitd.log.2`. |
| `<state>/sandboxes/<id>/` | The logs of each sandbox: `agent.log` (the output of the agent session) and `helper.log` (the log of the helper process), with two old files each. `sandpit rm` removes them. Mode 0600. See [Logs](concepts.md#logs). |
| `<state>/version-check.json` | The time of the last check of the CLI for a daemon with another version. |
| `<state>/oauth-placeholders.json` | The OAuth placeholders that the daemon gave to the sandboxes, with no tokens. The tokens stay in the secret store. Mode 0600. |
| `<state>/update-check.json` | The latest version of Sandpit and the time of the last look, when `updates.check` is on. |
| `<state>/updates/` | The new `.deb` or `.rpm` package from `sandpit upgrade`. The next upgrade removes it. |
| `<state>/org-policy.json` | The state of the organisation policy: the digest and the serial of the last good policy bundle. |
| `<state>/notifications.json` | The states of the agents that gave a [notification](agent-status.md#notifications) in the last minute, with no text of an agent. Thus a restart of the daemon does not repeat a notification. Mode 0600. |
| `<state>/guard/` | The alerts of the workspace guards and the copies of the hooks and files, mode 0700. They stay when a sandbox is removed. See [Alerts](workspaces.md#alerts). |
| `<state>/cli-shown.json` | The warnings that the CLI shows one time and that it showed already. To see them again, remove this file. |
| `<state>/setup/` | The files that `sandpit setup` writes for its `sudo` commands, for example the AppArmor profile. You can remove them. |
| `<state>/desktop-folders.json` | The last 10 workspace folders of the **New sandbox** dialog of the desktop app. Mode 0600. You can remove the file. |
| `<state>/agent-builds/NAME.log` | The output of the last build of the template of an agent file. |
| `<runtime>/sandpitd.sock` | The API socket, mode 0600. |
| `<runtime>/sandpitd-remote.sock` | The remote socket (`remote.ssh`). Each request on it needs a token. On Windows, it is the named pipe `\\.\pipe\sandpitd-remote-<SID>-<hash>`. |
| `<runtime>/sandpitd.pid` | The process ID of the daemon. |
| `<config>/sandpitd.lock`, `<data>/sandpitd.lock`, `<state>/sandpitd.lock` | The locks of the running daemon, with its process ID and its socket. They stay, empty, after the daemon stops. |
| `<config>/.settings.yaml.lock` | The lock of `settings.yaml`. The daemon and the `sandpit settings` commands take it for each change, so that no change gets lost. It stays, empty, after a change. |
| `<runtime>/sb/<id>/` | The sockets, the logs and the runtime files of each running sandbox. |
| The organisation policy folder | The signed policy bundle of your organisation and the public keys that the daemon trusts. An administrator owns this folder, and it is not in the folders of the user: `/etc/sandpit/org-policy` on Linux, `/Library/Application Support/Sandpit/org-policy` on macOS and `%ProgramData%\Sandpit\org-policy` on Windows. In a release build, no variable changes it. |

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
108 bytes on Linux and 104 bytes on macOS, and the runtime folder holds the
sockets of each sandbox. So the path of the runtime folder can have at most
79 bytes on Linux and 75 bytes on macOS. With a longer path, the daemon does
not start, and the error tells the limit.

### Other variables

| Variable | Use |
| --- | --- |
| `SANDPIT_TOKEN` | The API token for a remote daemon. It replaces the saved token of the host. See [Remote daemons](remote.md). |
| `SANDPIT_TLS_BUNDLE` | The client bundle file of a `tcp://` daemon. It replaces the saved bundle of the host. |
| `SANDPIT_HEADERS` | The extra headers for the server in front of an `https://` or an `http://` daemon, with one `Name: value` on each line. They replace the saved headers of the host. See [Connect over HTTP](remote.md#connect-over-http). |
| `SANDPIT_SSH_COMMAND` | The `ssh` program for an `ssh://` daemon. The default is `ssh` in `PATH`. |
| `SANDPIT_HOST` | The daemon that the CLI uses, the same as `--host`. `sandpit daemon start` and `stop` manage only the local daemon, so they refuse another socket: set `SANDPIT_RUNTIME_DIR` instead. An `ssh://`, `tcp://`, `https://` or `http://` value, or the name of a saved host, selects a remote daemon (see [`sandpit host`](cli.md#sandpit-host)). The desktop app refuses a remote daemon (see [desktop.md](desktop.md#start-the-app-for-the-first-time)). |
| `SANDPIT_INSTALL_URL` | Another address of the releases, for [the installer script](install.md#install-with-one-command) and [`sandpit upgrade`](install.md#update-sandpit). It must use `https`. |
| `SANDPIT_AUTOSTART` | With the value `0`, `false`, `no` or `off`, the CLI does not start the local daemon for a command that needs it. See [Daemon](concepts.md#daemon). |
| `SANDPIT_E2E_RUNSC` | The `runsc` binary for the end-to-end tests. The default is `runsc` in `PATH`. A path that is not an executable file counts as no `runsc` (see `SANDPIT_E2E_REQUIRE`). For contributors only. |
| `SANDPIT_E2E_REQUIRE` | When the value is `1`, the end-to-end tests fail if they find no `runsc`. Else they skip. For contributors only. |
| `SANDPIT_E2E_UPSTREAM_CA` | A PEM file that the end-to-end tests write to `network.upstream_ca_file`, for a TLS proxy on the test host. For contributors only. |
| `SANDPIT_E2E_TEMPLATE` | The template of the end-to-end test sandboxes. The default is `alpine:3.22`. For contributors only. |
| `SANDPIT_E2E_BIN` | The folder with the binaries for the end-to-end tests. The default is the `bin` folder of the repository. For contributors only. |
| `SANDPIT_ORG_POLICY_DIR` | An absolute path that replaces the organisation policy folder. Only a test build (`go build -tags e2e`) reads it: a release build ignores it. For contributors only. |

## The settings of the desktop app

The desktop app keeps its own settings in `<config>/desktop.yaml`. The
daemon does not read this file. Change the settings in the app, in
**Settings** > **App**. The app writes the file.

```yaml
# Preferences of the Sandpit desktop app. The app writes this file.
update_channel: stable
editor: code
editor_remote: true
notifications: true
start_at_login: false
start_daemon: true
close_to_tray: true
theme: system
```

| Key | Default | Description |
| --- | --- | --- |
| `update_channel` | `stable` | The releases that the app looks for: `stable`, `beta` or `off`. See [Updates](desktop.md#updates). |
| `editor` | empty | The editor of **Open in an editor**: `code`, `cursor`, `code-insiders`, `codium`, `windsurf`, `zed`, `subl`, `idea` or `goland`, or the absolute path of one of these programs, with no arguments. Empty means the first of `code`, `cursor`, `code-insiders`, `codium`, `windsurf`, `zed` and `subl` that is on your computer. In the app, this is **Editor for “Open in an editor”**. |
| `editor_remote` | `true` | Open a sandbox in `code`, `cursor`, `code-insiders`, `codium` and `windsurf` over SSH, in the sandbox. `false` opens the host folder of the sandbox. The other editors always open the host folder. In the app, this is **Open the editor in the sandbox (SSH)**. See [Open a sandbox in an editor](desktop.md#open-a-sandbox-in-an-editor). |
| `notifications` | `true` | Show native notifications for approvals, alerts and agents. In the app, this is **Show notifications for approvals, alerts and agents**. |
| `start_at_login` | `false` | Start the app when you log in. In the app, this is **Start the app when I log in**. This key does not start the daemon. See [Start the daemon at login](desktop.md#start-the-daemon-at-login). |
| `start_daemon` | `true` | Start the daemon when the app starts and the daemon does not run. In the app, this is **Start the daemon when the app starts**. See [Start the app for the first time](desktop.md#start-the-app-for-the-first-time). |
| `close_to_tray` | `true` | Keep the app running in the tray when you close the main window. In the app, this is **Keep the app in the tray when I close the window**. |
| `theme` | `system` | The colours of the app: `system`, `light` or `dark`. `system` follows the theme of your desktop. In the app, this is **Theme**. |

- A key that the file does not have gets its default.
- The file can have at most 64 KiB. The app writes it with mode 0600, to a
  temporary file first, then renames it.
- When the file has a bad value, the app uses the defaults and shows the
  problem in **Settings** > **App**. Select **Save** to write a new file.

## Daemon options

`sandpitd` has these command-line options. The systemd unit uses none of
them.

| Option | Use |
| --- | --- |
| `-log-level` | `debug`, `info` (default), `warn` or `error`. |
| `-log-stderr` | Also write the log to stderr. |
| `-version` | Show the version and stop. |
