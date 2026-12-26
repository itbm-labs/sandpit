# Status

This page tells what works today, what the first release will have, and
which tests exist for each part.

**There is no release yet.** To use Sandpit today, build it from source on
Linux: see [Your first run](guides/first-run.md). The first release is the
next item of the [roadmap](../ROADMAP.md).

## Systems

| Computer | Sandboxes | Status |
| --- | --- | --- |
| Linux on x86-64 | libkrun microVMs with KVM, or gVisor with no KVM | Works. CI runs the end-to-end tests with the two backends. |
| Linux on Arm64 | libkrun microVMs with KVM, or gVisor with no KVM | In the first release. CI builds the programs and the guest files, and starts no sandbox. |
| Mac with an Intel processor | microVMs with Virtualization.framework (vz) | In the code, not in a release. CI runs the end-to-end tests. |
| Mac with Apple silicon | microVMs with Virtualization.framework (vz) | Preview. In the code, not in a release. The end-to-end tests have not passed on such a Mac yet. |
| Windows on x64 and Arm64 | microVMs with OpenVMM (openvmm) | In the code, not in a release. The end-to-end tests have not passed on a Windows host yet. |

## The parts and their tests

| Part | Status |
| --- | --- |
| MicroVMs: libkrun on Linux | Done. The Linux packages of a release contain the libkrun files. For a build from source, you build them yourself. The backend `auto` selects libkrun when the host has KVM. Only CI boots a microVM in the tests, because a boot needs `/dev/kvm`: see the jobs `kvm-smoke` and `e2e-libkrun`. These jobs run on x86-64 only. For Linux on Arm64, CI only builds the programs and the guest files, and boots no libkrun microVM. See [Prepare the host for the libkrun backend](install.md#prepare-the-host-for-the-libkrun-backend). |
| MicroVMs: Virtualization.framework on macOS | In the code, not in the releases. The `macos` CI job builds the vz backend and runs its unit tests. The workflow `e2e-vz.yml` boots microVMs on the Intel macOS runners of GitHub and runs the end-to-end tests there. The Apple silicon runners of GitHub cannot boot a microVM. The releases get macOS files after `e2e-vz.yml` passes. See [macOS](install.md#macos). |
| MicroVMs: OpenVMM on Windows | In the code, not in the releases. The `windows` CI job builds the Windows programs on x64 and Arm64 and runs their unit tests. The GitHub runners have no Windows Hypervisor Platform, so only a self-hosted Windows host can boot a microVM (`e2e-openvmm.yml`). The releases get Windows files after these tests pass on a Windows host with the Windows Hypervisor Platform. See [Windows](install.md#windows). |
| Review mode | Done. `sandpit diff` and `sandpit apply` work on a running sandbox of each backend, and on a stopped gVisor sandbox. Start a stopped microVM sandbox first. See [Review mode](workspaces.md#review-mode). |
| OAuth logins | Done for Claude Code, Codex and Gemini CLI. For Gemini CLI, Google accepts only an account with a Gemini Code Assist Standard or Enterprise licence. See [OAuth logins](credentials.md#oauth-logins). |
| Save a sandbox as a template | Done. The gVisor backend reads the changes on the host. The microVM backends read them in an export VM. See [Save a sandbox as a template](templates.md#save-a-sandbox-as-a-template). |
| Pull-through registry mirror | Done. It uses the registry credentials of the host user, and the guest never gets them. The setting `mirror.host_credentials: false` turns this off. See [Registry mirror](templates.md#registry-mirror). |
| Environment files | Done. See [Environment files](environment-files.md). |
| Checkpoints and forks | Done on the gVisor backend. In the code for the microVM backends. The end-to-end tests are for each backend, and the CI job `e2e-libkrun` runs them on libkrun. The commands are `sandpit checkpoint` and `sandpit fork`. The desktop app has the **Checkpoints** tab. |
| Parallel agents and pull requests | In the code: `sandpit task`, `sandpit pr`, and the **Tasks** screen and the pull requests of the desktop app. An end-to-end test runs a task with two attempts. The pull requests have only unit tests. See [Parallel agents and pull requests](parallel-agents.md). |
| Desktop app | In the code, not in the releases. Build it from source with `make desktop-frontend` and `make desktop`. The end-to-end tests run the app under Xvfb, also with a real gVisor daemon. See [The desktop app](desktop.md). |
| Kits | Done. CI runs the kit conformance suites (`kits.yml`). See [Kits](kits.md). |
| MCP servers | Done for remote and local MCP servers, with OAuth logins. See [MCP servers](mcp.md). |
| Remote daemons | Done over SSH, TLS, and HTTP through a tunnel or a reverse proxy. The desktop app connects only to the daemon on its own computer. See [Remote daemons](remote.md). |
| TypeScript and Python SDKs | In the code, not on npm or PyPI. The release jobs that publish the packages are off. Install the SDKs from the repository. See [SDKs for TypeScript and Python](sdks.md). |

The benchmarks of the backends are in [Benchmarks](design/benchmark.md).

## What the first release will have

The first release is for Linux on x86-64 and Arm64.

Isolation and workspaces:

- the libkrun microVM backend for hosts with KVM, and the gVisor backend for
  all Linux hosts,
- [direct, mountless, clone and review workspaces](workspaces.md), and the
  replay of host file events in direct mode,
- checkpoints and forks of a sandbox, and shared package caches,
- [Docker Engine in each sandbox](concepts.md#docker-in-the-sandbox): the
  full Docker Engine in a microVM, and Docker with bridge networks and Compose
  service names on gVisor,
- [published ports](ports.md), and `sandpit port forward`, which opens a port
  of a sandbox on your computer, also when the daemon is on a server,
- a [virtual screen](display.md) for a sandbox,
- the CPU and memory use of each running sandbox.

Network and credentials:

- the [egress gateway](network-policy.md) with presets, groups of hosts for
  common tools, host, CIDR, HTTP method and path rules, DNS filtering,
  approvals and a policy log,
- [credential injection](credentials.md) for the built-in services
  (Anthropic, OpenAI, Google, GitHub, GitHub Copilot, Cursor, Factory, Kiro,
  Mistral, Groq, xAI, OpenRouter, and Amazon Bedrock with AWS SigV4), and
  custom secrets for the hosts that you give,
- OAuth logins for Claude Code (a Claude account), Codex (a ChatGPT account)
  and Gemini CLI (a Google account with a Gemini Code Assist Standard or
  Enterprise licence), on the host or in the sandbox,
- credential helpers, which get secrets from 1Password, HashiCorp Vault, AWS,
  Google Cloud, Azure or your own program, and rate limits for credentials,
- SSH agent forwarding, with a key filter and an approval for each signature.

Agents:

- the [agents](agents.md) Claude Code, Codex, Gemini CLI, Antigravity CLI,
  Copilot CLI, Cursor CLI, Grok Build, OpenCode, Pi, Goose, Factory Droid,
  Kiro CLI and Docker Agent, a plain shell, and your own agents,
- [local models](local-models.md): Ollama, LM Studio, llama.cpp, vLLM and
  other servers, with one option and one narrow network rule,
- the state of each agent, notifications, the history of the conversations,
  and the tokens and the estimated cost,
- parallel agents for one prompt, and pull requests from a sandbox,
- the [MCP gateway](mcp.md), which gives each sandbox the MCP servers that you
  add, with their credentials on the host, and `sandpit mcp serve`, which
  gives the tools of Sandpit to an MCP client on the host,
- skills for the agents (`sandpit skill`).

Images and projects:

- `sandpit template save`, which makes a [template](templates.md) from the
  disk of a sandbox,
- a pull-through registry mirror on the host, so that the Docker Engines of
  all sandboxes share one cache of image data,
- [environment files](environment-files.md) (`sandpit.yaml`), with
  `sandpit env up` and `sandpit env down`, and the `devcontainer.json` file of
  a project,
- [kits](kits.md): OCI images that add tools, credentials, network rules and
  other capabilities to a sandbox, with an approval for each new permission,
- your own dotfiles, packages and Git identity in each sandbox.

Programs and administration:

- the `sandpit` CLI, and the [terminal dashboard](tui.md) (`sandpit tui`),
  which also creates sandboxes, shows and applies their changes, and publishes
  their ports,
- the [REST API](api.md) over a Unix socket, SSH, TLS or HTTP, an OpenAPI
  file and a Go SDK,
- [editors in a sandbox over SSH](editors.md) (`sandpit editor open`): VS Code,
  VS Code Insiders, VSCodium, Cursor, Windsurf and Zed,
- [remote daemons](remote.md) over SSH, mutual TLS, or HTTP through a tunnel
  or a reverse proxy, API tokens with scopes, and `sandpit move`, which moves a sandbox to another daemon,
- the [organisation policy](org-policy.md): a signed policy that an
  administrator puts on each computer,
- [event sinks](event-sinks.md) (a file, syslog, OpenTelemetry logs and HTTP),
  and the OCSF format for the policy log and the events,
- [driver plug-ins](plugins.md), which add backends.

## What the first release will not have

These parts are in the code, but the first release will not contain them:

- the vz backend for macOS. See [macOS](install.md#macos).
- the openvmm backend for Windows, the Windows installer and the winget
  package. See [Windows](install.md#windows).
- the desktop app for Linux, macOS and Windows. See
  [The desktop app](desktop.md).
- the TypeScript and Python SDKs. Install them from the repository. See
  [SDKs for TypeScript and Python](sdks.md).
