# Changelog

This file lists the changes that a user of Sandpit can see. The format
follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the
version numbers follow [Semantic Versioning](https://semver.org/). Before
version 1.0, a minor version can have a change that is not compatible. The
entry then says so.

## [Unreleased]

There is no final release yet. The `main` branch and the pre-releases have
the features in this section.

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
- The state of each agent in `sandpit ls`, the terminal dashboard and the
  desktop app: it works, waits for you, finished or failed. `sandpit wait`
  waits for an agent in a script. Notifications come on the desktop, in the
  terminal and from your own program (`hooks.notify`). A task gives one
  notification after its last attempt. See
  [Agent status and notifications](docs/agent-status.md).
- A history of the conversations of Claude Code, Codex, Gemini CLI and
  Copilot CLI, which stays after a sandbox is gone. A new sandbox continues
  the last conversation with `sandpit run --continue`. See `sandpit history`
  and [Conversation history](docs/history.md). The setting `history.keep:
  false` turns the history off.
- `sandpit usage`, which shows the tokens and the estimated cost of the
  agents. A budget can stop the requests of a sandbox to the model APIs. You
  give the prices in the settings. See
  [Tokens, cost and budgets](docs/usage.md).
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
- Checkpoints of the disk and of the workspace of a sandbox. `sandpit
  checkpoint` makes, compares and restores them, and `sandpit fork` makes a new
  sandbox from the state of another one. The comparison also shows a change of
  the permissions of a file. A checkpoint before each
  `sandpit apply` lets you undo the apply. See
  [Checkpoints and forks](docs/checkpoints.md).
- `sandpit task`, which runs one prompt in more than one sandbox and compares
  the results, and `sandpit pr`, which opens a pull request with the work of a
  sandbox. When the branch has newer work than the saved result of a task,
  `sandpit pr` does not publish it as the result: it stops and pushes nothing.
  In the desktop app, you can run a task again with the same values. See
  [Parallel agents and pull requests](docs/parallel-agents.md).
- Package caches with `--cache`, which sandboxes of the same project share.
  `sandpit cache` lists and removes them. See
  [Package caches](docs/package-caches.md).
- `sandpit kit volumes prune`, which removes the volumes of removed sandboxes.
- The host gets the disk space back when you delete files in a microVM.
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
- `sandpit port forward`, which opens a port of a sandbox on your computer
  while the command runs, also when the daemon is on a server.
- The setting `detach_keys` and the option `--detach-keys`, which change the
  keys that detach from an agent.
- The environment variables `IS_SANDBOX`, `SANDBOX_NAME`, `SANDBOX_ID` and
  `WORKSPACE_DIR` in each sandbox.
- An alert when the disk of the host has little free space, and when a gVisor
  sandbox nears its memory limit.
- The options `--env-file`, `--workdir`, `--pull`, `--allow-network` and
  `--deny-network` of `run` and `create`.
- Environment files (`sandpit.yaml`), with the values of one person in
  `sandpit.local.yaml`, arguments, kits and a JSON schema for editors.
  `sandpit init` writes the first file, with a template that has the languages
  of the project. `sandpit env exec` and `env logs`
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
  When a hook of a kit fails, the error gives its phase, its number, its exit
  code and the command that shows its log lines.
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
- A warning of `sandpit secret set`, `sandpit secret login` and
  `sandpit mcp login` when the daemon keeps the secrets in a file that is not
  encrypted.
- SSH agent forwarding with an approval for each signature.
- Credential helpers for 1Password, HashiCorp Vault, AWS, Google Cloud and
  Azure. The helper `exec` gets a secret from a command of your settings.
  `sandpit secret helpers ls` tells why the daemon does not run a helper.
- `sandpit policy allow github-repo`, which limits a sandbox to one repository
  on GitHub, and `network.github_repos` in `sandpit.yaml`.
- For company networks: SOCKS5 proxies, the proxy settings of macOS, hosts
  with no proxy (`network.no_proxy`) and company registries in the place of
  public ones (`mirror.upstreams`).
- The MCP gateway, which keeps the credentials of MCP servers on the host.
  `sandpit mcp status` shows the last result of each server.
- Signature rules for the images of kits and templates, in the settings and in
  the organisation policy.

Clients and administration:

- The CLI, with shell completion of the commands, the options and the names
  that the daemon knows, and `sandpit mcp serve`. The JSON output no longer
  escapes `<`, `>` and `&`.
- The terminal dashboard (`sandpit tui`), which also creates sandboxes, shows
  and applies the changes of review mode, publishes ports and shows the MCP
  servers.
- In the desktop app: the screens **Tasks**, **Usage** and **History**, and the
  tabs **Checkpoints** and **Logs** of a sandbox. The app also undoes an apply,
  opens pull requests, and gives a new sandbox package caches. Its tables
  show the long names of sandboxes and secrets, and the paths of plug-ins, in
  full. See [The desktop app](docs/desktop.md).
- `sandpit system profile`, which records a profile of the daemon for a bug
  report.
- The REST API, with an OpenAPI file and SDKs for Go, TypeScript and
  Python. The import name of the Python SDK is `sandpit_sdk`. The SDKs can
  connect to a port of a sandbox that is not published.
- VS Code, Cursor, Zed, VS Code Insiders, VSCodium and Windsurf in a sandbox
  over SSH.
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

### Fixed

- A rule for a wide range, such as `0.0.0.0/0`, no longer opens `0.0.0.0` and
  `::`. A connection to them goes to a loopback address of the host. So with
  such a rule, a sandbox could pass a deny rule for `127.0.0.0/8`, and through
  `::` it could reach a port that another sandbox publishes. No rule opens
  these two addresses now. For a service on the host, use
  `host.sandpit.internal`. For an MCP server on the host, use `127.0.0.1` in
  its URL and in the rule.
- A program in a sandbox that asks for a response over HTTP/2 and then reads
  nothing no longer holds the connection and the request to the server without
  an end. The gateway ends the request to the server after 5 minutes, as it does
  for HTTP/1, and the connection at most some minutes later.
- A login with the `oauth` form of a kit no longer gives the real token to the
  sandbox when the token endpoint answers in a form that Sandpit cannot read,
  for example XML, a part of the answer, or a token in a nested object. A
  program in the sandbox could ask for such an answer. Sandpit now always asks
  for the full answer. For another format than JSON, the login fails, and the
  message tells how to ask for JSON. For a token in a nested object, the login
  fails too.
- The gateway now also finds a secret value in the parts of a compressed
  response that a decoder skips: data after the end of a `deflate` body, the
  comment of a `gzip` body, and a `zstd` frame with no text.
- With `credentials.only_injected`, a sandbox can no longer send another
  credential next to the placeholder of a custom secret or a kit, for example
  as the password of `Basic` credentials whose user name is the placeholder.
  The gateway now keeps only a value that has the placeholder and no other
  credential, and the policy log tells you when it removed one.
- A checkpoint of a running gVisor sandbox no longer misses writes to a mapped
  file, for example of a database, when the data folder of Sandpit is on a
  tmpfs. There, and on an overlay, the daemon now copies the full disk while
  the programs of the sandbox wait, so the pause is longer.
- In a microVM, the files in the home folder of the agent now get the user ID
  of the host user, also after `sandpit move` to a host with another user ID.
  Before, only the folders got it, and the agent could not read its own
  private files. A sandbox that started with an earlier version keeps the
  wrong owner. See [how to repair
  it](docs/troubleshooting.md#the-agent-cannot-read-its-own-files-in-a-microvm).
- In a sandbox in review mode, a file that the agent deleted in a Btrfs
  subvolume of the workspace does not come back after you discard another
  change in the same folder.
- The libkrun backend now works on a host whose kernel has a tunnel module,
  for example `sit`, which a VPN can load. Before, each sandbox failed to
  start there with `the helper has the network interface "sit0"`. The check
  of the backend now also tells such a problem, so `auto` can use gVisor.
- When a driver plug-in stops during a stop, a removal or a status of a
  sandbox, the daemon now also waits for the new process when the connection
  is already closed. Before, the call failed with `the client connection is
  closing`, and the sandbox got the state `error` while it ran. On macOS and
  Windows, the call can still fail when a helper of the plug-in keeps an
  output pipe open.

### Known limits

- The releases have no files for macOS and Windows yet. The release workflow
  can make an apt repository, a dnf repository and an AUR package, but they
  are off until the project has the keys for them. See
  [Install Sandpit](docs/install.md).
- The npm and PyPI packages of the SDKs are not published. See
  [Install the SDKs](docs/sdks.md#install-the-sdks).
- No test boots a libkrun microVM on Arm64.
- [What Sandpit does not protect against](docs/security.md#what-sandpit-does-not-protect-against)
  lists the limits of the isolation.

[Unreleased]: https://github.com/itbm-labs/sandpit/commits/main
