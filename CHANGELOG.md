# Changelog

This file lists the changes that a user of Sandpit can see. The format
follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the
version numbers follow [Semantic Versioning](https://semver.org/). Before
version 1.0, a minor version can have a change that is not compatible. The
entry then says so.

## [Unreleased]

There is no release yet. The `main` branch has the features in this
section.

### Added

Sandboxes and workspaces:

- Sandboxes for coding agents on Linux: microVMs with libkrun on hosts with
  KVM, and gVisor on other hosts. The setting `auto` selects the backend.
- The agents Claude Code, Codex, Gemini CLI, Antigravity CLI, Copilot CLI,
  Cursor CLI, Grok Build, OpenCode, Pi, Goose, Factory Droid, Kiro CLI and
  Docker Agent, and a plain shell.
- Agent files: one YAML file adds an agent of your own, or changes a
  built-in agent. See `sandpit agent` and [Agents](docs/agents.md).
- Model servers for the agents with `--provider` and `--model`, for example
  Ollama on your computer. See [Local models](docs/local-models.md).
- The option `--ask`, which keeps the permission prompts of the agent.
- `sandpit setup`, which prepares the computer for the first sandbox.
- `sandpit run --prompt`, which runs one task with no terminal, and
  `sandpit run --continue`, which goes on with the last conversation.
- The setting `agent_config` and the option `--agent-config`, which give a
  sandbox your own instructions, skills and commands of the agent.
- The daemon makes the templates of the built-in agents on their first use.
  `sandpit agent update` installs a new version of an agent.
- The base templates slim, docker and full.
- The workspace modes direct, mountless, clone and review. In review mode,
  `sandpit diff` shows the changes and `sandpit apply` copies them to the
  host. An apply finds the files that you changed on the host, and
  `sandpit apply --merge` merges the two versions.
- In clone mode, Sandpit gets the commits of the agent into your repository
  when the sandbox stops. `rm`, `prune` and `reset` ask before they delete
  work that is not on the host. `--include` and `--include-uncommitted` copy
  host files into the clone.
- Git worktrees with `--worktree` and `--from`. `sandpit rm --worktree`
  removes the worktree when no work is lost.
- Checks of the Git hooks, the Git configuration and other files that a
  sandbox can write and that run programs on the host. Sandpit keeps a copy
  of each change that it undoes. `sandpit guard` shows the alerts and puts a
  change back.
- The option `--shadow`, which gives a sandbox its own version of a folder,
  a file or the files of a pattern, for example `--shadow '.env*'`.
- `sandpit fix-ownership`, which gives the files that a sandbox made on the
  host back to you.
- Docker Engine in each sandbox, with a registry mirror on the host.
- Published ports, a virtual screen and the replay of host file events.
  `run` and `create` publish ports with `-p`, and Sandpit shows the ports
  that a program in the sandbox opens.
- The options `--env-file`, `--workdir`, `--pull`, `--allow-network` and
  `--deny-network` of `run` and `create`.
- Environment files (`sandpit.yaml`), with the values of one person in
  `sandpit.local.yaml`, arguments, kits and a JSON schema for editors.
  `sandpit init` writes the first file, and `sandpit env exec` and `env logs`
  work with one sandbox of the file. An `env up` that failed in the setup
  continues at the line that failed.
- Dev containers: `sandpit run --devcontainer` makes a sandbox with the
  `devcontainer.json` file of the workspace. See
  [Dev containers](docs/devcontainers.md).
- Your own setup in each sandbox: dotfiles, packages, a shell, variables and
  the Git identity. See [Your own setup](docs/personal.md).
- Saved templates and kits. Mixin kits also work on a built-in agent and on an
  agent file: `sandpit run claude --kit REF`. A kit can come from a commit of
  a Git repository, and `sandpit kit push` pushes and signs a kit.
- Skills for the agents of all sandboxes, or of one project: `sandpit skill
  add`. See [Skills](docs/skills.md).
- A build cache for `sandpit template build` and `sandpit kit build`, and
  the options `--target`, `--no-cache`, `--pull` and `--secret`.
- `sandpit template export`, `load` and `push`.
- `sandpit move`, which moves a sandbox to another daemon.
- An agent can offer text for your clipboard: an OSC 52 copy is now a
  question, and Ctrl-Y copies the text. A sandbox can never read your
  clipboard. Ctrl-V gives the agent the image of your clipboard, when it has
  one.

Network and credentials:

- A gateway for all network traffic, with presets, rules for hosts, CIDR
  ranges, HTTP methods and paths, DNS filtering, approvals and a policy
  log.
- Credential injection on the host for built-in services and custom
  secrets, with rate limits. The sandbox sees only placeholders.
- OAuth logins for Claude Code, Codex and Gemini CLI, with the tokens on
  the host.
- SSH agent forwarding with an approval for each signature.
- Credential helpers for 1Password, HashiCorp Vault, AWS, Google Cloud and
  Azure.
- The MCP gateway, which keeps the credentials of MCP servers on the host.
- Signature rules for the images of kits and templates, in the settings and in
  the organisation policy.

Clients and administration:

- The CLI, the terminal dashboard (`sandpit tui`) and `sandpit mcp serve`. The
  JSON output no longer escapes `<`, `>` and `&`.
- `sandpit system profile`, which records a profile of the daemon for a bug
  report.
- The REST API, with an OpenAPI file and SDKs for Go, TypeScript and
  Python. The import name of the Python SDK is `sandpit_sdk`.
- VS Code, Cursor and Zed in a sandbox over SSH.
- Remote daemons over SSH and TLS, with API tokens that have a scope.
- A signed organisation policy, event sinks, hooks and driver plug-ins.

Releases and security:

- Signed checksums, SBOMs and an attestation of the build for the files of a
  release. See [Verify a release](docs/install.md#verify-a-release).
- [Examples](examples/README.md): an environment file, a template, two kits,
  a program with the Python SDK and a CI job.

In the code, but not in the release files yet:

- The vz backend for macOS and the openvmm backend for Windows.
- The desktop app for Linux, macOS and Windows.

### Known limits

- No macOS or Windows packages, and no apt or dnf repository. See
  [Install Sandpit](docs/install.md).
- The npm and PyPI packages of the SDKs are not published. See
  [Install the SDKs](docs/sdks.md#install-the-sdks).
- No test boots a libkrun microVM on Arm64.
- [What Sandpit does not protect against](docs/security.md#what-sandpit-does-not-protect-against)
  lists the limits of the isolation.

[Unreleased]: https://github.com/itbm-labs/sandpit/commits/main
