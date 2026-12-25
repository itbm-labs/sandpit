# Questions and answers

Short answers to the questions that new users ask. Each answer has a link to
the page with the details. For a message of a command, see
[Error messages](error-messages.md).

## The product

### Do I need an account? Does Sandpit send data about me?

No. Sandpit has no account, no sign-in and no telemetry. It can look for a new
version at GitHub, but only when you turn on the setting `updates.check`. An
agent is another matter: it talks to the service of its vendor, with your key
or your login. Sandpit turns off the usage data of Claude Code, Gemini CLI,
Copilot, Goose, Grok Build, Kiro and Docker Agent. Codex can send usage data to
`chatgpt.com`, a host that its ChatGPT login needs. To turn this off for a run,
use `sandpit run codex -- -c analytics.enabled=false`. For the other agents,
the rules leave out the hosts that get usage data. See [Agents](agents.md).

### Which systems does it work on?

Linux on x86-64 and Arm64 is the first system. The code also has a backend for
macOS and one for Windows, but they have fewer tests with real computers.
There is no release yet, so you build Sandpit from source. See
[Install Sandpit](install.md).

### How is it different from Docker Sandboxes?

The commands are similar, and Sandpit runs the same OCI images. Sandpit is
open source, needs no account, and also works on a Linux host with no KVM.
Docker Sandboxes has releases for macOS, Windows and Ubuntu, a company behind
it, cloud sandboxes and experimental GPU support on Linux. See
[Comparison with other products](comparison.md) and
[Move from Docker Sandboxes](migrate-from-docker-sandboxes.md).

## Isolation

### Do I get a microVM or gVisor?

On Linux, Sandpit uses a microVM when `/dev/kvm` works, and gVisor on the
other hosts. macOS and Windows always use a microVM. A microVM is the stronger
boundary, because the guest has its own Linux kernel. `sandpit inspect NAME`
shows the backend of a sandbox. See
[gVisor and virtual machines](security.md#gvisor-and-virtual-machines).

### Does it work on a cloud server or in CI?

Yes, with gVisor, which needs no virtualisation. For a microVM, the server
must have nested virtualisation, and many cloud servers do not have it.
`sandpit doctor` shows what your host can do. See
[Run sandboxes on a remote server](guides/remote-server.md) and
[Use Sandpit in CI and in scripts](guides/ci.md).

### What can the agent see of my computer?

It sees the project folder and the folders that you add with `--mount`. It
does not see your home folder, your SSH keys, your browser or your other
projects. Your keys are placeholders in the sandbox. An option can open more,
for example SSH agent forwarding, a host port or a kit, and each one is off by
default. See [Workspaces](workspaces.md).

### Can the agent read my `.env` file?

Yes, in the usual mode: it can read each file of the project folder. To hide
such files, make the sandbox with `--shadow '.env*'`. Clone mode does not hide
them, because the sandbox also sees your repository read-only, with the files
that Git ignores. When Git tracks the file, the agent can also find it in the
history. See [Shadow files](workspaces.md#shadow-files).

### Can the agent damage my project?

In the usual mode, yes: it can change and delete the files of the project
folder. Commit your work first, or use `--mode review` or `--mode clone`. Then
your files change only when you apply or merge the work. See
[Work with Git](guides/git.md).

### Is it safe to run an agent with no permission prompts?

It is safer than on the host, and it is not free of risk. The sandbox protects
your computer. It does not protect the files in the workspace, and it does not
stop all the ways out through an allowed host. Review the code before you run
it on the host. To keep the prompts, use `--ask`. See
[What Sandpit does not protect against](security.md#what-sandpit-does-not-protect-against).

## The network and the credentials

### Can my code still leave the sandbox?

Yes, through a host that you allow. The default preset allows model APIs, code
hosts and package registries, and some of them take uploads. The setting
`credentials.only_injected` stops uploads with the key of another person to
the model APIs and the code hosts. For secret work, use the preset `deny-all`,
and allow only the hosts that you need. See
[Keys that are not yours](network-policy.md#keys-that-are-not-yours).

### Can the agent steal my API key?

The key is not in the sandbox, so a program there cannot read it. The gateway
writes the key only into requests to the hosts of its service. But the agent
can use the key there while the sandbox runs. For example, it can push with
your GitHub token. Use a token with a small scope. See
[Credentials](credentials.md).

### Does Sandpit read my encrypted traffic?

For some hosts, yes, on your own computer. The gateway decrypts the
connections to a host that has a credential, an HTTP rule or a check of its
keys. It does not decrypt other connections, and it does not log headers or
bodies. See [Network policy](network-policy.md).

### Does it work behind a company proxy?

Yes. Sandpit uses the proxy of the variable `HTTPS_PROXY` of the daemon, or
the one of the setting `network.upstream_proxy`. Add the certificate of the
company with `network.upstream_ca_file`. See
[Use private registries](guides/private-registries.md).

## The agents

### Can I use Claude Code or Codex with my subscription?

Yes. Log in on the host with `sandpit secret login anthropic` or
`sandpit secret login openai`. The daemon keeps the tokens, and the sandbox
gets placeholders. The terms of the vendor apply to your account. See
[OAuth logins](credentials.md#oauth-logins).

### Why does Gemini CLI refuse my Google account?

Since 18 June 2026, Google accepts this login only with a Gemini Code Assist
Standard or Enterprise licence. With a personal account, use the agent
`antigravity`, or use Gemini CLI with a paid API key. See
[Gemini CLI and personal Google accounts](agents.md#gemini-cli-and-personal-google-accounts).

### Do Claude Code Remote Control and Claude in Chrome work?

Do not count on them. Sandpit does not support Remote Control: it needs
features that Sandpit turns off, and the gateway replaces the token that it
sends. Claude in Chrome connects the agent to a browser on the same computer,
and the sandbox has no way to your browser. Nobody has tested them with
Sandpit. For a browser in the sandbox, use a [display](display.md).

### Can I use a model on my own computer?

Yes, for example with `sandpit run claude --provider ollama --model MODEL`. It
works with `claude`, `codex`, `copilot`, `goose`, `opencode`, `pi` and your
own agents. The model must be able to call tools, and a small model often does
not do the work. See [Local models](local-models.md).

### Can I use an agent that is not in the list?

Yes, when it is a command-line program for Linux. Write one YAML file that
says how to install it, which hosts it needs and which key it uses. See
[Use your own agent](guides/own-agent.md).

### Does the agent get my own instructions and skills?

It gets the files that are in the project, for example `CLAUDE.md`. It does
not see the files in your home folder. To share a read-only copy of your
instructions, skills and commands, use `--agent-config`. Your logins and keys
are never in this copy.

## Work with sandboxes

### Do I lose the conversation when I remove a sandbox?

The conversation is on the disk of the sandbox, and it stays there after a
stop. When you remove the sandbox, Sandpit first copies the conversations of
`claude`, `codex`, `gemini` and `copilot` to a history on your computer. See
them with `sandpit history ls`. For the other agents, and for a sandbox with
kits, the conversation goes with the disk. To go on with the last one, use
`sandpit run claude --continue`.

### Can I use Docker in a sandbox?

Yes. Each sandbox has a Docker Engine of its own, which starts at its first
use. The images and the containers stay in the sandbox, and the engine does
not use the Docker of your host. With gVisor, some image builds fail. See
[Docker in the sandbox](concepts.md#docker-in-the-sandbox).

### Can I use my GPU?

No. A sandbox has no GPU, and there is no date for it. Run the model server on
the host, and let the agent use it as a [local model](local-models.md). For
training in the sandbox, use another product.

### Can I run an amd64 image on an Arm computer?

No. Sandpit does not translate programs, also not with Rosetta on a Mac. The
pull stops with the message `the image is for ..., but this host needs ...`.
Use an image for more than one platform, or build the image for Arm64. See
[Templates](templates.md).

### Can the agent build an iOS app?

Not in the sandbox, which is a Linux system with no Xcode. The agent can start
a build on your Mac through an MCP server. This build runs outside the
sandbox, with your rights. See
[Build with Xcode on a Mac](guides/editors.md#build-with-xcode-on-a-mac).

### How much disk and memory does it use?

The first run of an agent downloads and builds its template, which needs some
gigabytes. All sandboxes of the template share it. A sandbox can use half of
the CPUs, half of the memory (at most 32 GiB) and 64 GiB of disk by default.
On macOS, it can use a quarter of the memory, but at least 4 GiB.
These are limits: it uses only what its programs need. To see and to free the
disk space, use `sandpit df --verbose` and `sandpit prune`. See
[Default limits](concepts.md#default-limits) and
[Remove what you do not use](concepts.md#remove-what-you-do-not-use).
