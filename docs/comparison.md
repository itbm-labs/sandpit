# Comparison with other products

This page compares Sandpit with other ways to run a coding agent. Use it to
find the product that fits your computer and your work.

- We read the documentation of each product on 25 December 2026. We did not
  run the other products.
- Each statement about another product has a number. The number leads to the
  source at the end of the page. A source is always the documentation or the
  repository of that product.
- "Not found in its documentation" means that we found no statement. It does
  not mean that the product cannot do it.
- The Sandpit column tells what the code of this version has.

In short, look at Sandpit when these points are important for you:

- It is open source, and it needs no account.
- It runs on a Linux computer or server with KVM, and also with no KVM.
- In review mode, your files change only when you apply the changes.
- API keys stay on the host, and local MCP servers do not run on the host.
- You see and control each network connection of the agent.

Sandpit has no release yet, and its first release is for Linux only. See
[When another product is the better choice](#when-another-product-is-the-better-choice).

The products change often. To report an error in a table, open
[an issue](https://github.com/itbm-labs/sandpit/issues/new?template=question.yml),
and give a link to the correct page of the product.

## Products that run the agent in a virtual machine

| | Sandpit | Docker Sandboxes | microsandbox | Lima |
| --- | --- | --- | --- | --- |
| Licence | Apache-2.0. | Not open source: "All rights reserved".[^d-licence] The CLI and the local sandboxes are free, also for commercial work.[^d-free] | Apache-2.0.[^m-licence] | Apache-2.0.[^l-licence] |
| Account | None. | A Docker account.[^d-account] | None for local sandboxes.[^m-account] | Not found in its documentation. The installation steps have no login.[^l-install] |
| Isolation | A microVM with its own kernel on Linux with KVM. gVisor, a kernel in user space, on Linux with no KVM. See [Security model](security.md). | A microVM with its own kernel.[^d-isolation] | A microVM with its own kernel.[^m-isolation] | A virtual machine with QEMU, Virtualization.framework, WSL 2 or krunkit.[^l-vmtype] |
| Platforms | No release yet. The first release is for Linux on x86-64 and Arm64. | macOS 14 or later on Apple silicon, Windows 11 on x86-64, and Ubuntu 24.04 or later with KVM.[^d-install] | macOS on Apple silicon[^m-macos], Linux with KVM, and Windows. The project calls it beta software.[^m-readme] | macOS, Linux and Windows.[^l-install] |
| Agents | Claude Code, Codex, Gemini CLI, Antigravity, Copilot, Cursor, Droid, Goose, Grok Build, Kiro, OpenCode, Pi and Docker Agent. Your own agent with one YAML file. See [Agents](agents.md). | Antigravity, Claude Code, Codex, Copilot, Cursor, Devin, Docker Agent, Droid, Kiro and OpenCode.[^d-agents] Other agents with a kit.[^d-kits] | Guides for Claude Code, Codex, Gemini CLI, Goose, Hermes Agent, OpenClaw, OpenCode and Pi.[^m-agents] | Guides for Aider, Antigravity, Claude Code, Codex, Copilot and OpenCode.[^l-agents] |
| Credentials outside the sandbox | API keys, custom secrets and OAuth logins of three agents stay on the host. The gateway writes them into the requests. Some logins stay in the sandbox. See [Credentials](credentials.md). | A proxy on the host writes API keys and managed OAuth tokens into the requests.[^d-credentials] | The sandbox has a placeholder. The host writes the value into the requests to the hosts that you allow.[^m-secrets] | Not found in its documentation. The guides log in inside the virtual machine.[^l-agents] |
| Network policy | Three presets, and rules for hosts, IP ranges, HTTP methods and paths. The default preset denies a host that no rule allows. See [Network policy](network-policy.md). | Three presets, and rules for hosts and HTTP requests. TCP to a host that no rule allows is blocked.[^d-network] | Rules for IP ranges and domains. The default allows the public internet and blocks private networks.[^m-network] | Not found in its documentation.[^l-network] |
| Log of the network decisions | `sandpit policy log`. | `sbx policy log`.[^d-log] | Not found in its documentation. | Not found in its documentation. |
| Review before the write to your files | Review mode: `sandpit diff` shows the changes, and `sandpit apply` writes them. Clone mode: fetch the commits with Git. See [Workspaces](workspaces.md). | Clone mode: fetch the commits with Git.[^d-git] | Not found in its documentation. | `limactl shell --sync` asks before it copies the changes to the host.[^l-agents] |
| Checkpoint and fork | `sandpit checkpoint` keeps the disk, and in direct and review mode also the workspace. `sandpit fork` makes a new sandbox with a copy of the disk. The memory is in neither. | `sbx template save` keeps the disk as a template. The memory only for a cloud sandbox.[^d-save] A fork: not found in its documentation. | Snapshots of the disk, or of the disk and the memory. `msb fork` copies a sandbox that runs.[^m-snapshots] | `limactl snapshot` keeps the disk. For a QEMU machine that runs with no mounts, it also keeps the memory. It is experimental.[^l-snapshots] `limactl clone` copies a machine.[^l-clone] |
| Remote use | A daemon on another computer of yours, over SSH, TLS, or HTTP through a tunnel. See [Remote daemons](remote.md). | Cloud sandboxes of Docker, and `sbx move` between the computer and the cloud.[^d-cloud] | Cloud sandboxes of the project, or a server of your own.[^m-cloud] | "Lima itself does not support connecting to a remote Linux machine".[^l-faq] |
| MCP | A gateway with the credentials on the host. A local server runs in a sandbox of its own. See [MCP servers](mcp.md). | A gateway. A local server with a command runs on the host.[^d-mcp] | An MCP server that controls the sandboxes.[^m-mcp] | MCP tools that let an agent on the host use the virtual machine. Experimental.[^l-mcp] |
| GPU | None. | NVIDIA on Linux x86-64, experimental.[^d-gpu] | Not found in its documentation. | Vulkan on Apple silicon with the krunkit driver, experimental.[^l-gpu] |
| Telemetry | None. | The CLI and the daemon send usage data. You can turn this off.[^d-telemetry] | Not found in its documentation. | Not found in its documentation. |

## Ways with no virtual machine of their own

Some agents have a sandbox of their own. This table has one example, the Bash
sandbox of Claude Code. The last column is an agent that runs as a normal
program of your user, with its permission prompts off. Its cells follow from
that, and not from the documentation of one product.

| | Dev container | Bash sandbox of Claude Code | Agent on the host with no sandbox |
| --- | --- | --- | --- |
| Licence | The specification: CC BY 4.0.[^c-spec] The Dev Container CLI: MIT.[^c-cli] | Not open source.[^s-licence] | The licence of the agent. |
| Account | Not found in its documentation. | An account of Anthropic, or of another provider of the model.[^s-setup] | The account of the agent. |
| Isolation | A container on a Docker host.[^c-vscode] | Limits of the operating system, for shell commands only. The file tools, hooks and local MCP servers of Claude Code run outside. The sandbox is off until you turn it on, and its documentation says that it "isn't a security boundary".[^s-sandbox] | None. The agent can do all that your user can do. |
| Platforms | Linux, macOS and Windows with Docker.[^c-vscode] The CLI has files for macOS and Linux.[^c-clireadme] | macOS, Linux and WSL 2.[^s-sandbox] | The platforms of the agent. |
| Agents | Each agent that you install in the container. For example, Claude Code has a dev container feature.[^c-claude] | Claude Code. | Each agent. |
| Credentials outside the sandbox | Not found in its documentation. Claude Code keeps its login in the container.[^c-claude] | The sandbox hides some credential files from the commands, for example `~/.ssh` and `~/.aws`. The commands can read the logins of npm, the GitHub CLI, Docker and Kubernetes, and the environment variables.[^s-reference] | None. |
| Network policy | An example of Claude Code has a firewall script.[^c-claude] | A proxy allows or denies domains.[^s-sandbox] | None. |
| Log of the network decisions | Not found in its documentation. | Not found in its documentation. | None. |
| Review before the write to your files | Not found in its documentation. The container writes directly to the project folder.[^c-claude] | A permission prompt for each action, which depends on the permission mode.[^s-modes] | Git, after the write. |
| Checkpoint and fork | Not found in its documentation. | `/rewind` restores the files that its edit tools changed. A file that only shell commands changed stays as it is.[^s-checkpoints] | Git, for the files that Git tracks. |
| Remote use | An SSH host, or GitHub Codespaces.[^c-tools] | Cloud sessions[^s-cloud], and Remote Control of a local session.[^s-remote] | SSH. |
| MCP | The MCP servers of the agent run in the container with the agent. | Local MCP servers run on the host, outside the sandbox.[^s-sandbox] | MCP servers run on the host. |
| GPU | The key `hostRequirements.gpu` asks for one.[^c-json] | Not found in its documentation. | The GPU of the host. |
| Telemetry | VS Code sends usage data. You can turn this off.[^c-telemetry] | Claude Code sends usage data. You can turn this off.[^s-telemetry] | The telemetry of the agent. |

## When another product is the better choice

Choose another product in these cases:

- **You need a release today.** Sandpit has no release. You must build it
  from source.
- **You use macOS or Windows.** The code has backends for both, but the
  first release has only Linux files. See [Install Sandpit](install.md).
- **You need a GPU in the sandbox.** Sandpit has no GPU support.
- **You want cloud sandboxes.** Sandpit runs only on computers that you
  manage.
- **You need the memory of a sandbox in a checkpoint.** A checkpoint of
  Sandpit has only the disk and the workspace. The programs start again.
- **You use an agent that Sandpit does not have,** for example Devin, and you
  do not want to write an agent file.
- **Your team works in dev containers.** Sandpit uses only a part of a
  `devcontainer.json` file, and has no features and no editor settings. See
  [From a dev container](migrate-to-a-sandbox.md#from-a-dev-container).
- **You want a Linux computer for general work.** Sandpit makes sandboxes for
  agents, and not virtual machines with an init system.
- **You trust the agent and the code, and you read each prompt.** The
  permission prompts of the agent can be sufficient for you.

Do you use Docker Sandboxes now? See
[Move from Docker Sandboxes](migrate-from-docker-sandboxes.md).

## Trademarks

Docker and Docker Sandboxes are trademarks of Docker, Inc. All other product
names are the names or trademarks of their owners. This page uses the names
only to identify the products. Sandpit is not part of these companies and
projects, and they do not support Sandpit.

## Sources

We opened each of these pages on 25 December 2026.

[^d-licence]: Docker, [LICENSE of docker/sbx-releases](https://raw.githubusercontent.com/docker/sbx-releases/main/LICENSE).
[^d-free]: Docker, [FAQ: commercial work](https://docs.docker.com/sandboxes/faq/#is-docker-sandboxes-free-to-use-for-commercial-work).
[^d-account]: Docker, [FAQ: sign in](https://docs.docker.com/sandboxes/faq/#why-do-i-need-to-sign-in).
[^d-isolation]: Docker, [Isolation](https://docs.docker.com/sandboxes/security/isolation/).
[^d-install]: Docker, [Install the CLI](https://docs.docker.com/sandboxes-cli/install/).
[^d-agents]: Docker, [Agents](https://docs.docker.com/sandboxes-cli/agents/).
[^d-kits]: Docker, [Kits](https://docs.docker.com/sandboxes/kits/).
[^d-credentials]: Docker, [Credential injection](https://docs.docker.com/sandboxes/credentials/injection/).
[^d-network]: Docker, [Security defaults](https://docs.docker.com/sandboxes/security/defaults/) and [Network rules](https://docs.docker.com/ai-governance/local/network-rules/).
[^d-log]: Docker, [sbx policy log](https://docs.docker.com/reference/cli/sbx/policy/log/).
[^d-git]: Docker, [Git workflows](https://docs.docker.com/sandboxes-cli/workflows/git/).
[^d-save]: Docker, [sbx template save](https://docs.docker.com/reference/cli/sbx/template/save/).
[^d-cloud]: Docker, [Local and cloud](https://docs.docker.com/sandboxes/local-and-cloud/) and [Move a sandbox](https://docs.docker.com/sandboxes-cli/cloud/move/).
[^d-mcp]: Docker, [MCP gateway](https://docs.docker.com/sandboxes-cli/mcp-gateway/).
[^d-gpu]: Docker, [GPU passthrough](https://docs.docker.com/sandboxes-cli/configuration/gpu-passthrough/).
[^d-telemetry]: Docker, [FAQ of the CLI: telemetry](https://docs.docker.com/sandboxes-cli/faq/#does-the-cli-collect-telemetry).
[^m-licence]: microsandbox, [LICENSE](https://raw.githubusercontent.com/superradcompany/microsandbox/main/LICENSE).
[^m-account]: microsandbox, [Introduction](https://docs.microsandbox.dev/getting-started/introduction.md).
[^m-isolation]: microsandbox, [Isolation](https://docs.microsandbox.dev/security/isolation.md).
[^m-macos]: microsandbox, [Troubleshooting on macOS](https://docs.microsandbox.dev/troubleshooting/macos.md).
[^m-readme]: microsandbox, [README](https://raw.githubusercontent.com/superradcompany/microsandbox/main/README.md).
[^m-agents]: microsandbox, [How-to guides](https://docs.microsandbox.dev/how-to/overview.md).
[^m-secrets]: microsandbox, [Secrets](https://docs.microsandbox.dev/sandboxes/secrets.md).
[^m-network]: microsandbox, [Networking](https://docs.microsandbox.dev/networking/overview.md).
[^m-snapshots]: microsandbox, [Snapshots](https://docs.microsandbox.dev/sandboxes/snapshots.md).
[^m-cloud]: microsandbox, [Cloud](https://docs.microsandbox.dev/cloud/overview.md).
[^m-mcp]: microsandbox, [Agents](https://docs.microsandbox.dev/getting-started/agents.md).
[^l-licence]: Lima, [LICENSE](https://raw.githubusercontent.com/lima-vm/lima/master/LICENSE).
[^l-install]: Lima, [Installation](https://lima-vm.io/docs/installation/).
[^l-vmtype]: Lima, [VM types](https://lima-vm.io/docs/config/vmtype/).
[^l-agents]: Lima, [Examples: AI agents](https://lima-vm.io/docs/examples/ai/).
[^l-network]: Lima, [Network](https://lima-vm.io/docs/config/network/).
[^l-snapshots]: Lima, [Snapshots](https://lima-vm.io/docs/config/snapshots/).
[^l-clone]: Lima, [limactl clone](https://lima-vm.io/docs/reference/limactl_clone/).
[^l-faq]: Lima, [FAQ](https://lima-vm.io/docs/faq/).
[^l-mcp]: Lima, [AI agents outside Lima](https://lima-vm.io/docs/config/ai/outside/) and [Experimental features](https://lima-vm.io/docs/releases/experimental/).
[^l-gpu]: Lima, [krunkit](https://lima-vm.io/docs/config/vmtype/krunkit/).
[^c-spec]: Development Containers, [LICENSE of the specification](https://raw.githubusercontent.com/devcontainers/spec/main/LICENSE).
[^c-cli]: Development Containers, [LICENSE of the CLI](https://raw.githubusercontent.com/devcontainers/cli/main/LICENSE.txt).
[^c-clireadme]: Development Containers, [README of the CLI](https://raw.githubusercontent.com/devcontainers/cli/main/README.md).
[^c-vscode]: Visual Studio Code, [Developing inside a container](https://code.visualstudio.com/docs/devcontainers/containers).
[^c-tools]: Development Containers, [Supporting tools](https://containers.dev/supporting), and Visual Studio Code, [Developing inside a container](https://code.visualstudio.com/docs/devcontainers/containers).
[^c-claude]: Claude Code, [Development containers](https://code.claude.com/docs/en/devcontainer).
[^c-json]: Development Containers, [Metadata reference](https://containers.dev/implementors/json_reference/).
[^c-telemetry]: Visual Studio Code, [Telemetry](https://code.visualstudio.com/docs/configure/telemetry).
[^s-licence]: Claude Code, [LICENSE.md](https://raw.githubusercontent.com/anthropics/claude-code/main/LICENSE.md).
[^s-setup]: Claude Code, [Advanced setup](https://code.claude.com/docs/en/setup).
[^s-sandbox]: Claude Code, [Sandboxing](https://code.claude.com/docs/en/sandboxing) and [Sandbox environments](https://code.claude.com/docs/en/sandbox-environments).
[^s-reference]: Claude Code, [Sandbox reference](https://code.claude.com/docs/en/sandbox-reference).
[^s-modes]: Claude Code, [Permission modes](https://code.claude.com/docs/en/permission-modes).
[^s-checkpoints]: Claude Code, [Checkpointing](https://code.claude.com/docs/en/checkpointing).
[^s-cloud]: Claude Code, [Claude Code on the web](https://code.claude.com/docs/en/claude-code-on-the-web).
[^s-remote]: Claude Code, [Remote Control](https://code.claude.com/docs/en/remote-control).
[^s-telemetry]: Claude Code, [Data usage](https://code.claude.com/docs/en/data-usage).
