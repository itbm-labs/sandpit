# Sandpit

Sandpit runs coding agents, such as Claude Code, Codex and Gemini CLI, in
isolated sandboxes on your own computer. The agent can work with no
permission prompts, and your host stays safe when the agent does something
wrong.

Sandpit is open source (Apache 2.0). It is an alternative to Docker
Sandboxes, with the same command style. It needs no account and no sign-in,
and it sends no telemetry.

> **There is no release yet.** To use Sandpit today, build it from source.
> See [Install](#install).

You control Sandpit with the `sandpit` CLI, the terminal dashboard
(`sandpit tui`), the REST API, the SDKs or the desktop app. The daemon can
also run on another computer, and you connect to it over SSH or TLS. The
desktop app shows your sandboxes, a terminal for each sandbox, the network
decisions, the changes of review mode and the approvals. See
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
  custom secrets that you make for other hosts.
- **Logins stay on the host.** Claude Code, Codex and Gemini CLI can use
  your account in place of an API key. The daemon keeps the OAuth tokens
  on the host and refreshes them there. The agent gets only placeholder
  tokens. For Gemini CLI, Google accepts only an account with a Gemini Code
  Assist Standard or Enterprise licence.
- **SSH keys stay on the host.** SSH agent forwarding is off by default.
  When you turn it on, the sandbox sees only the keys that you select, and
  each signature waits for your approval.
- **A record of each connection.** The daemon records each network decision.
  `sandpit policy log` shows them.
- **Kits ask first.** A kit adds tools, rules and credentials to a sandbox.
  A kit gets only the permissions that you approved.
- **Tokens for remote access.** A client on another computer needs an API
  token. A token has the scope `read`, `run` or `admin`.

Read [docs/security.md](docs/security.md) for the threat model and for its
limits.

## Status

Sandpit runs on Linux on x86-64 and Arm64. There is no release yet: the
first one is the next item of the [roadmap](ROADMAP.md). It will have:

- the libkrun microVM backend for hosts with KVM, and the gVisor backend
  for all Linux hosts,
- the egress gateway with presets, groups of hosts for common tools, host,
  CIDR, HTTP method and path rules, DNS filtering, approvals and a policy
  log,
- credential injection for the built-in services (Anthropic, OpenAI, Google,
  GitHub, GitHub Copilot, Cursor, Factory, Kiro, Mistral, Groq, xAI,
  OpenRouter, and Amazon Bedrock with AWS SigV4), and custom secrets for the
  hosts that you give,
- OAuth logins for Claude Code (a Claude account), Codex (a ChatGPT
  account) and Gemini CLI (a Google account with a Gemini Code Assist
  Standard or Enterprise licence), on the host or in the sandbox,
- SSH agent forwarding, with a key filter and an approval for each
  signature,
- direct-mount, mountless, clone and review workspaces, and the replay of
  host file events in direct mode,
- published ports, and `sandpit port forward`, which opens a port of a
  sandbox on your computer, also when the daemon is on a server,
- the [agents](docs/agents.md) Claude Code, Codex, Gemini CLI, Antigravity
  CLI, Copilot CLI, Cursor CLI, Grok Build, OpenCode, Pi, Goose, Factory
  Droid, Kiro CLI and Docker Agent, and a plain shell,
- [local models](docs/local-models.md): Ollama, LM Studio, llama.cpp, vLLM
  and other servers, with one option and one narrow network rule,
- Docker Engine in each sandbox: the full Docker Engine in a microVM, and
  Docker with bridge networks and Compose service names on gVisor,
- a pull-through registry mirror on the host, so that the Docker Engines
  of all sandboxes share one cache of image data,
- `sandpit template save`, which makes a template from the disk of a
  sandbox,
- environment files (`sandpit.yaml`), with `sandpit env up` and
  `sandpit env down`,
- the CPU and memory use of each running sandbox,
- kits: OCI images that add tools, credentials, network rules and other
  capabilities to a sandbox, with an approval for each new permission,
- the MCP gateway, which gives each sandbox the MCP servers that you add,
  with their credentials on the host, and `sandpit mcp serve`, which gives
  the tools of Sandpit to an MCP client on the host,
- remote daemons over SSH or mutual TLS, API tokens with scopes, and
  `sandpit move`, which moves a sandbox to another daemon,
- the terminal dashboard (`sandpit tui`), which also creates sandboxes, shows
  and applies their changes, and publishes their ports,
- VS Code, Cursor, VS Code Insiders, VSCodium and Windsurf in a sandbox over
  SSH (`sandpit editor open`),
- the organisation policy: a signed policy that an administrator puts on
  each computer,
- event sinks (a file, syslog, OpenTelemetry logs and HTTP), and the OCSF
  format for the policy log and the events,
- credential helpers, which get secrets from 1Password, HashiCorp Vault,
  AWS, Google Cloud, Azure or your own program,
- rate limits for credentials,
- driver plug-ins, which add backends,
- the `sandpit` CLI, the REST API over a Unix socket, SSH or TLS, an
  OpenAPI file and a Go SDK.

The code also has these parts, but the first release will not contain them:

- the vz backend for macOS on Intel Macs and, as a preview, on Apple
  silicon. See [macOS](docs/install.md#macos).
- the openvmm backend for Windows, the Windows installer and the winget
  package. See [Windows](docs/install.md#windows).
- the desktop app for Linux, macOS and Windows. See
  [The desktop app](docs/desktop.md).
- the TypeScript and Python SDKs. Install them from the repository. See
  [SDKs for TypeScript and Python](docs/sdks.md).

The status of the microVM backends and of the newest features:

| Feature | Status |
| --- | --- |
| MicroVMs: libkrun on Linux | Done. The Linux packages of a release contain the libkrun files. For a build from source, you build them yourself. The backend `auto` selects libkrun when the host has KVM. Only CI boots a microVM in the tests, because a boot needs `/dev/kvm`: see the jobs `kvm-smoke` and `e2e-libkrun`. These jobs run on x86-64 only. For Linux on Arm64, CI only builds the programs and the guest files, and boots no libkrun microVM. See [Prepare the host for the libkrun backend](docs/install.md#prepare-the-host-for-the-libkrun-backend). |
| MicroVMs: Virtualization.framework on macOS | In the code, not in the releases. The `macos` CI job builds the vz backend and runs its unit tests. The workflow `e2e-vz.yml` boots microVMs on the Intel macOS runners of GitHub and runs the end-to-end tests there. Apple silicon is a preview: the Apple silicon runners of GitHub cannot boot a microVM, and the tests have not passed on a Mac with Apple silicon yet. The releases get macOS files after `e2e-vz.yml` passes. See [macOS](docs/install.md#macos). |
| MicroVMs: OpenVMM on Windows | In the code, not in the releases. The `windows` CI job builds the Windows programs on x64 and Arm64 and runs their unit tests. The GitHub runners have no Windows Hypervisor Platform, so only a self-hosted Windows host can boot a microVM (`e2e-openvmm.yml`). The releases get Windows files after these tests pass on a Windows host with the Windows Hypervisor Platform. See [Windows](docs/install.md#windows). |
| Review mode | Done. `sandpit diff` and `sandpit apply` work on a running sandbox of each backend, and on a stopped gVisor sandbox. Start a stopped microVM sandbox first. See [Review mode](docs/workspaces.md#review-mode). |
| Checkpoints and forks | Done on the gVisor backend, with end-to-end tests. In the code for the microVM backends, where only unit tests cover them. The desktop app does not show them. See [Checkpoints and forks](docs/checkpoints.md). |
| Parallel agents and pull requests | In the code, with unit tests and no end-to-end tests yet: `sandpit task` and `sandpit pr`. The desktop app does not show them. See [Parallel agents and pull requests](docs/parallel-agents.md). |
| OAuth logins | Done for Claude Code, Codex and Gemini CLI. See [OAuth logins](docs/credentials.md#oauth-logins). |
| Save a sandbox as a template | Done. The gVisor backend reads the changes on the host. The microVM backends read them in an export VM. See [Save a sandbox as a template](docs/templates.md#save-a-sandbox-as-a-template). |
| Pull-through registry mirror | Done. It uses the registry credentials of the host user, and the guest never gets them. The setting `mirror.host_credentials: false` turns this off. See [Registry mirror](docs/templates.md#registry-mirror). |
| Environment files | Done. See [Environment files](docs/environment-files.md). |
| Desktop app | In the code, not in the releases. Build it from source with `make desktop-frontend` and `make desktop`. The end-to-end tests run the app under Xvfb, also with a real gVisor daemon. See [The desktop app](docs/desktop.md). |
| Kits | Done. CI runs the kit conformance suites (`kits.yml`). See [Kits](docs/kits.md). |
| MCP servers | Done for remote and local MCP servers, with OAuth logins. See [MCP servers](docs/mcp.md). |
| Remote daemons | Done over SSH and TLS. The desktop app connects only to the daemon on its own computer. See [Remote daemons](docs/remote.md). |
| TypeScript and Python SDKs | In the code, not on npm or PyPI. The release jobs that publish the packages are off. See [SDKs for TypeScript and Python](docs/sdks.md). |

The benchmarks of the backends are in
[docs/design/benchmark.md](docs/design/benchmark.md).

## Install

You need Linux on x86-64 or Arm64. For the libkrun backend, the host also
needs `/dev/kvm`. See [docs/install.md](docs/install.md) for the full
requirements.

There is no release yet, so there is no package to download. Build Sandpit
from source:

1. Install Go (see `go.mod` for the version), GNU make, Git and a C
   compiler, for example the `build-essential` package on Debian and
   Ubuntu.
2. Build and install Sandpit:

   ```console
   $ git clone https://github.com/itbm-labs/sandpit.git
   $ cd sandpit
   $ make build
   $ sudo make install
   ```

3. Install gVisor `runsc`. See
   [Install gVisor runsc](docs/install.md#install-gvisor-runsc).
4. Prepare your computer. Setup starts the daemon, shows the command that
   corrects each problem of the host, for example the AppArmor profile on
   Ubuntu, and offers to run it. It also imports your API keys, and shows
   the command that starts your agent:

   ```console
   $ sandpit setup
   ```

5. Check the host. `sandpit doctor` gives a hint for each problem, for
   example when your user has no subordinate IDs:

   ```console
   $ sandpit doctor
   ```

6. Optional: build the desktop app. It needs Node.js and npm, and the
   development files of GTK 4 and WebKitGTK 6.0. The app is
   `bin/sandpit-desktop`:

   ```console
   $ make desktop-frontend
   $ make desktop
   ```

A source build has no files of the libkrun backend, so it uses gVisor. To
use microVMs, build the guest files too. See
[Install from source](docs/install.md#install-from-source).

The first release will have an installer script, `.deb` and `.rpm` packages
and tarballs, with gVisor `runsc` and the files of the libkrun backend. One
command will then install Sandpit and start `sandpit setup`. See
[Install with one command](docs/install.md#install-with-one-command).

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
   keychain. You do not need this step when `sandpit setup` imported the key.
2. `sandpit run claude` makes the sandbox `claude-my-app` for this folder,
   starts Claude Code in it, and attaches your terminal. The sandbox sees
   `~/src/my-app` at the same path. The first run makes the Claude Code
   template on your computer. The agent templates are not published: Sandpit
   makes each one once for each version, from a published base template and
   the packages of the vendor. For Claude Code on x86-64, the first run
   downloads about 440 MB. The sandbox has its own private Docker Engine,
   Git, GitHub CLI, Python and Node.js. For other base templates, see
   [docs/templates.md](docs/templates.md#base-templates).
3. `sandpit policy log --follow` shows each connection that the sandbox
   opens, and the decision.
4. `sandpit policy allow network` lets the sandbox reach one more host.
5. `sandpit stop` stops the sandbox. Its disk stays. The next
   `sandpit run claude` in the same folder uses the same sandbox again. Add
   `--continue` to go on with the last conversation of the agent.

To use your Claude account in place of an API key, log in on the host in
place of step 1:

```console
$ sandpit secret login anthropic       # opens the sign-in page in your browser
```

The tokens stay on the host. See
[OAuth logins](docs/credentials.md#oauth-logins).

To give the agent one task with no terminal, for example in a script, use
`--prompt`:

```console
$ sandpit run claude --prompt "fix the failing test"
```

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
| [Concepts](docs/concepts.md) | Sandboxes, agents, templates, workspaces, kits, the daemon, the gateway, remote daemons and the other parts of Sandpit. |
| [Comparison](docs/comparison.md) | Sandpit and other ways to run an agent, with the sources. |
| [Move from Docker Sandboxes](docs/migrate-from-docker-sandboxes.md) | The commands, the policy, the secrets and the environment file. |
| [Move into a sandbox](docs/migrate-to-a-sandbox.md) | From an agent on the host, a Git worktree or a dev container. |
| [Agents](docs/agents.md) | The built-in agents: their vendors, licences and logins. Start an agent, give it a task, continue a conversation, and share your own instructions and skills. Add an agent of your own with one YAML file. |
| [Local models](docs/local-models.md) | Use an agent with a model on your computer: Ollama, LM Studio, llama.cpp, vLLM, each other compatible server, and OpenRouter. |
| [Desktop app](docs/desktop.md) | Install and use the desktop app: the screens, the tray icon, approvals, notifications and updates. |
| [Agent status and notifications](docs/agent-status.md) | See what each agent does, wait for an agent in a script, and get a notification when an agent needs you. |
| [Conversation history](docs/history.md) | Read and continue the conversations of an agent after its sandbox is gone, and remove them. |
| [Tokens, cost and budgets](docs/usage.md) | See the tokens and the estimated cost of the agents, set prices, and give a sandbox a budget. |
| [Terminal dashboard](docs/tui.md) | Use `sandpit tui`: the tabs, the keys and attach. |
| [Editors](docs/editors.md) | Open a sandbox in VS Code, Cursor or a similar editor over SSH. |
| [Network policy](docs/network-policy.md) | Presets, rules, DNS, host services, the registry mirror, approvals and the policy log. |
| [Credentials](docs/credentials.md) | Built-in services, OAuth logins, custom secrets, placeholders, the secret store and SSH agent forwarding. |
| [Workspaces](docs/workspaces.md) | Workspace modes, clone mode, review mode, mounts, Git protection, worktrees and file watchers. |
| [Checkpoints and forks](docs/checkpoints.md) | Save the state of a sandbox, compare it, go back to it, and make more sandboxes from it. |
| [Parallel agents and pull requests](docs/parallel-agents.md) | Run one prompt in more than one sandbox, compare the results, and open a pull request with the work of a sandbox. |
| [Package caches](docs/package-caches.md) | Share the downloads of npm, pip, uv, Go, Cargo, Maven and Gradle between the sandboxes of a project, and the risk of it. |
| [Environment files](docs/environment-files.md) | `sandpit.yaml`: the sandboxes of a project, `sandpit env up` and `sandpit env down`. |
| [Published ports](docs/ports.md) | Make a server in a sandbox available on the host. |
| [Display](docs/display.md) | Give a sandbox a virtual screen and see it in a VNC viewer. |
| [Templates](docs/templates.md) | The base templates, the agent templates, custom templates, saved templates, the registry mirror and the labels. |
| [Kits](docs/kits.md) | Make a sandbox from kits, build a kit, grants and approvals, capability types and the conformance suites. |
| [MCP servers](docs/mcp.md) | The MCP gateway, remote and local MCP servers, OAuth logins and `sandpit mcp serve`. |
| [Remote daemons](docs/remote.md) | Use a daemon on another computer over SSH or TLS, tokens and scopes, and move a sandbox. |
| [Organisation policy](docs/org-policy.md) | A signed policy that an administrator puts on each computer: locked rules and limits. |
| [Event sinks](docs/event-sinks.md) | Send the events to a file, syslog, OpenTelemetry or HTTP. |
| [Driver plug-ins](docs/plugins.md) | Add a backend with a driver plug-in. |
| [CLI reference](docs/cli.md) | All the commands and options of the `sandpit` CLI. |
| [Configuration](docs/configuration.md) | `settings.yaml` and the file locations. |
| [API](docs/api.md) | The REST API, tokens, the event stream and the Go SDK. |
| [API token scopes](docs/api-scopes.md) | The scope that each endpoint needs. |
| [SDKs](docs/sdks.md) | The TypeScript and Python SDKs. |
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
