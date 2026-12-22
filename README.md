# Sandpit

Sandpit runs coding agents, such as Claude Code, Codex and Gemini CLI, in
isolated sandboxes on your own computer. The agent can work with no
permission prompts, and your host stays safe when the agent does something
wrong.

Sandpit is open source (Apache 2.0). It is an alternative to Docker
Sandboxes, with the same command style. It needs no account and no sign-in,
and it sends no telemetry.

You control Sandpit with the `sandpit` CLI, with the local REST API or
with the desktop app. The desktop app shows your sandboxes, a terminal for
each sandbox, the network decisions, the changes of review mode and the
approvals. The releases do not contain the desktop app yet. See
[docs/desktop.md](docs/desktop.md) and [Status](#status).

![The Sandboxes screen of the Sandpit desktop app](docs/images/desktop/sandboxes.png)

## How Sandpit keeps the host safe

- **Isolation.** Each sandbox has its own kernel boundary. On a Linux host
  with KVM, each sandbox is a microVM with its own Linux kernel (libkrun).
  On a Linux host with no KVM, Sandpit uses gVisor, a user-space kernel.
  On macOS, the microVM uses Virtualization.framework (vz). On Windows, it
  uses OpenVMM on the Windows Hypervisor Platform (openvmm).
- **Only the workspace.** The sandbox sees your project folder and the
  folders that you add. It does not see the other files of the host.
- **Review before your files change.** In review mode, the writes of the
  agent go to an overlay, and your project folder does not change.
  `sandpit diff` shows the changes. `sandpit apply` copies the changes that
  you accept to the host.
- **One network path.** The only network card of a sandbox connects to a
  gateway on the host. The gateway applies your network policy and blocks
  each host that the policy does not allow. The default preset, `balanced`,
  allows only model APIs, package registries, code hosts, container
  registries and OS package mirrors.
- **No real credentials in the sandbox.** Your API keys stay in the host
  keychain. The agent sees only a placeholder. The gateway writes the real
  key into requests to the correct host only. This also applies to the
  custom secrets that you make for one host.
- **Logins stay on the host.** Claude Code, Codex and Gemini CLI can use
  your account in place of an API key. The daemon keeps the OAuth tokens
  on the host and refreshes them there. The agent gets only placeholder
  tokens.
- **SSH keys stay on the host.** SSH agent forwarding is off by default.
  When you turn it on, the sandbox sees only the keys that you select, and
  each signature waits for your approval.
- **A record of each connection.** The daemon records each network decision.
  `sandpit policy log` shows them.

Read [docs/security.md](docs/security.md) for the threat model and for its
limits.

## Status

The current release is for Linux on x86-64 and Arm64. It has:

- the libkrun microVM backend for hosts with KVM, and the gVisor backend
  for all Linux hosts,
- the egress gateway with presets, host, CIDR, HTTP method and path rules,
  DNS filtering, approvals and a policy log,
- credential injection for the built-in services (Anthropic, OpenAI, Google,
  GitHub, GitHub Copilot, Kiro, Mistral, Groq, xAI, OpenRouter, and Amazon
  Bedrock with AWS SigV4), and custom secrets for one host,
- OAuth logins for Claude Code (a Claude account), Codex (a ChatGPT
  account) and Gemini CLI (a Google account), on the host or in the
  sandbox,
- SSH agent forwarding, with a key filter and an approval for each
  signature,
- direct-mount, mountless, clone and review workspaces, and the replay of
  host file events in direct mode,
- published ports,
- the agents Claude Code, Codex, Gemini CLI, Copilot CLI, OpenCode and
  Kiro CLI, and a plain shell,
- Docker Engine in each sandbox: the full Docker Engine in a microVM, and
  Docker with bridge networks and Compose service names on gVisor,
- a pull-through registry mirror on the host, so that the Docker Engines
  of all sandboxes share one cache of image data,
- `sandpit template save`, which makes a template from the disk of a
  sandbox,
- environment files (`sandpit.yaml`), with `sandpit env up` and
  `sandpit env down`,
- the CPU and memory use of each running sandbox,
- the `sandpit` CLI, the local REST API over a Unix socket, an OpenAPI file
  and a Go SDK.

The code also has these parts, but the releases do not contain them yet:

- the vz backend for macOS on Apple silicon. See
  [macOS](docs/install.md#macos).
- the openvmm backend for Windows, the Windows installer and the winget
  package. See [Windows](docs/install.md#windows).
- the desktop app for Linux, macOS and Windows. See
  [The desktop app](docs/desktop.md).

The status of the microVM backends and of the newest features:

| Feature | Status |
| --- | --- |
| MicroVMs: libkrun on Linux | Done. The Linux packages contain the libkrun files. The backend `auto` selects libkrun when the host has KVM. Only CI boots a microVM in the tests, because a boot needs `/dev/kvm`: see the jobs `kvm-smoke` and `e2e-libkrun`. These jobs run on x86-64 only. For Linux on Arm64, CI only builds the programs and the guest files, and boots no libkrun microVM. See [Prepare the host for the libkrun backend](docs/install.md#prepare-the-host-for-the-libkrun-backend). |
| MicroVMs: Virtualization.framework on macOS | In the code, not in the releases. The `macos` CI job builds the vz backend and runs its unit tests. Only a self-hosted Mac with Apple silicon can boot it (`e2e-vz.yml`). The releases get macOS files after `e2e-vz.yml` passes once. See [macOS](docs/install.md#macos). |
| MicroVMs: OpenVMM on Windows | In the code, not in the releases. The `windows` CI job builds the Windows programs on x64 and Arm64 and runs their unit tests. The GitHub runners have no Windows Hypervisor Platform, so only a self-hosted Windows host can boot a microVM (`e2e-openvmm.yml`). The releases get Windows files after these tests pass on a Windows host with the Windows Hypervisor Platform. See [Windows](docs/install.md#windows). |
| Review mode | Done. `sandpit diff` and `sandpit apply` work on a running sandbox of each backend, and on a stopped gVisor sandbox. Start a stopped microVM sandbox first. See [Review mode](docs/workspaces.md#review-mode). |
| OAuth logins | Done for Claude Code, Codex and Gemini CLI. See [OAuth logins](docs/credentials.md#oauth-logins). |
| Save a sandbox as a template | Done. The gVisor backend reads the changes on the host. The microVM backends read them in an export VM. See [Save a sandbox as a template](docs/templates.md#save-a-sandbox-as-a-template). |
| Pull-through registry mirror | Done. It uses the registry credentials of the host user, and the guest never gets them. The setting `mirror.host_credentials: false` turns this off. See [Registry mirror](docs/templates.md#registry-mirror). |
| Environment files | Done. See [Environment files](docs/environment-files.md). |
| Desktop app | In the code, not in the releases. Build it from source with `make desktop-frontend` and `make desktop`. The end-to-end tests run the app under Xvfb, also with a real gVisor daemon. See [The desktop app](docs/desktop.md). |

The benchmarks of the backends are in
[docs/design/benchmark.md](docs/design/benchmark.md).

Phase 4 adds kits, the terminal dashboard (`sandpit tui`), an MCP server
for orchestrator agents, remote daemons, scoped API tokens, and
TypeScript and Python SDKs.

## Install

You need Linux on x86-64 or Arm64. For the libkrun backend, the host also
needs `/dev/kvm`. The releases have no files for macOS or Windows yet, and
no desktop app. See [docs/install.md](docs/install.md) for the full
requirements.

### From a package

1. Download the `.deb` or `.rpm` package for your architecture from the
   [releases page](https://github.com/itbm/sandpit/releases).
2. Install the package:

   ```console
   $ sudo apt install ./sandpit_*_amd64.deb      # Debian and Ubuntu
   $ sudo dnf install ./sandpit-*.x86_64.rpm     # Fedora
   ```

3. Start the daemon as your own user:

   ```console
   $ systemctl --user enable --now sandpitd
   ```

4. Check the host:

   ```console
   $ sandpit doctor
   ```

The packages contain gVisor `runsc` and the files of the libkrun backend:
libkrun, the guest kernel and `mke2fs`.

### From source

1. Install Go (see `go.mod` for the version), GNU make, Git and a C
   compiler, for example the `build-essential` package on Debian and
   Ubuntu.
2. Install gVisor `runsc` and the `uidmap` package. See
   [docs/install.md](docs/install.md).
3. Build and install Sandpit:

   ```console
   $ git clone https://github.com/itbm/sandpit.git
   $ cd sandpit
   $ make build
   $ sudo make install
   ```

4. Start the daemon:

   ```console
   $ systemctl --user daemon-reload
   $ systemctl --user enable --now sandpitd
   ```

5. Optional: build the desktop app. It needs Node.js and npm, and the
   development files of GTK 4 and WebKitGTK 6.0. The app is
   `bin/sandpit-desktop`:

   ```console
   $ make desktop-frontend
   $ make desktop
   ```

## A first session

```console
$ sandpit secret set anthropic       # asks for the key and puts it in the keychain
$ cd ~/src/my-app
$ sandpit run claude                 # makes the sandbox claude-my-app and attaches
$ sandpit policy log --follow        # in a second terminal
$ sandpit policy allow network api.stripe.com --sandbox claude-my-app
$ sandpit stop claude-my-app
```

1. `sandpit secret set anthropic` puts your Anthropic API key in the host
   keychain.
2. `sandpit run claude` makes the sandbox `claude-my-app` for this folder,
   starts Claude Code in it, and attaches your terminal. The sandbox sees
   `~/src/my-app` at the same path. The first run builds the Claude Code
   template on your computer, which can take some minutes. The agent
   templates are not published: Sandpit builds each one once for each
   version, from the published base template `ghcr.io/sandpit/base:1`. The
   first run also downloads the base template: 1.47 GB for x86-64. See
   [docs/templates.md](docs/templates.md#agent-templates-on-first-use).
3. `sandpit policy log --follow` shows each connection that the sandbox
   opens, and the decision.
4. `sandpit policy allow network` lets the sandbox reach one more host.
5. `sandpit stop` stops the sandbox. Its disk stays. The next
   `sandpit run claude` in the same folder uses the same sandbox again.

To use your Claude account in place of an API key, log in on the host in
place of step 1:

```console
$ sandpit secret login anthropic       # opens the sign-in page in your browser
```

The tokens stay on the host. See
[OAuth logins](docs/credentials.md#oauth-logins).

To examine the changes of the agent before they reach your files, start
the sandbox in review mode:

```console
$ sandpit run claude --mode review --name claude-review
$ sandpit diff claude-review           # shows the changes as a patch
$ sandpit apply claude-review          # copies the changes to ~/src/my-app
```

See [docs/quickstart.md](docs/quickstart.md) for more.

## Documentation

| Page | Contents |
| --- | --- |
| [Install](docs/install.md) | Requirements, packages, build from source, the daemon service, macOS and Windows. |
| [Quickstart](docs/quickstart.md) | Your first sandboxes, step by step. |
| [Concepts](docs/concepts.md) | Sandboxes, agents, templates, workspaces, environment files, the daemon, the helper, the gateway and the desktop app. |
| [Desktop app](docs/desktop.md) | Install and use the desktop app: the screens, the tray icon, approvals, notifications and updates. |
| [Network policy](docs/network-policy.md) | Presets, rules, DNS, host services, the registry mirror, approvals and the policy log. |
| [Credentials](docs/credentials.md) | Built-in services, OAuth logins, custom secrets, placeholders, the secret store and SSH agent forwarding. |
| [Workspaces](docs/workspaces.md) | Workspace modes, clone mode, review mode, mounts, Git protection, worktrees and file watchers. |
| [Environment files](docs/environment-files.md) | `sandpit.yaml`: the sandboxes of a project, `sandpit env up` and `sandpit env down`. |
| [Published ports](docs/ports.md) | Make a server in a sandbox available on the host. |
| [Templates](docs/templates.md) | The base template, the agent templates, custom templates, saved templates, the registry mirror and the labels. |
| [CLI reference](docs/cli.md) | All the commands and options of the `sandpit` CLI. |
| [Configuration](docs/configuration.md) | `settings.yaml` and the file locations. |
| [API](docs/api.md) | The local REST API, the event stream and the Go SDK. |
| [Security](docs/security.md) | The threat model and its limits. |
| [Troubleshooting](docs/troubleshooting.md) | Common problems and their solutions. |

## Contributing

Read [CONTRIBUTING.md](CONTRIBUTING.md). Each commit needs a sign-off under
the Developer Certificate of Origin (`git commit -s`). To report a
vulnerability, read [SECURITY.md](SECURITY.md).

## Licence

Sandpit uses the [Apache License 2.0](LICENSE). See [NOTICE](NOTICE) for the
third-party parts in the release packages.

Docker and Docker Sandboxes are trademarks of Docker, Inc. Sandpit is not
part of Docker, Inc. and Docker, Inc. does not support it. This page uses
the name only to describe compatibility.
