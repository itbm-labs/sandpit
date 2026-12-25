# Sandpit

Sandpit runs coding agents, such as Claude Code, Codex and Gemini CLI, in
isolated sandboxes on your own computer. The agent works with no permission
prompts, and it sees only the folders that you give it.

> **There is no release yet.** You build Sandpit from source, and it works on
> Linux. The code for macOS and Windows is here too, but it is not ready for a
> release. See [Status](docs/status.md).

<picture>
  <source media="(prefers-reduced-motion: reduce) and (prefers-color-scheme: dark)" srcset="docs/images/demo/still-dark.svg">
  <source media="(prefers-reduced-motion: reduce)" srcset="docs/images/demo/still-light.svg">
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/demo/demo-dark.svg">
  <img alt="A terminal session. A script changes a file in a sandbox, and the network policy blocks example.com. A rule allows the host. Then sandpit diff shows the changes, and sandpit apply copies them to the project folder." src="docs/images/demo/demo-light.svg">
</picture>

*The commands and their output are real. The times are not, and a small script
stands in for the agent. The demo leaves out the progress of the new sandbox.
[Read the session as text](docs/images/demo/session.txt).*

**[Your first run](docs/guides/first-run.md)** ·
**[Documentation](docs/index.md)** ·
**[Security model](docs/security.md)**

## See the desktop app

<p>
  <a href="docs/images/walkthrough/walkthrough.mp4?raw=true">
    <picture>
      <source media="(prefers-reduced-motion: reduce)" srcset="docs/images/walkthrough/still.webp">
      <img alt="Get the video of the Sandpit desktop app. The preview shows a new sandbox for Claude Code, a request to allow a network connection, the changes of the agent, and one task with three agents." src="docs/images/walkthrough/preview.webp">
    </picture>
  </a>
</p>

**[Get the video](docs/images/walkthrough/walkthrough.mp4?raw=true)** (MP4, 9 MB,
1 min 53 s, with sound and captions) ·
**[Read it as text](docs/images/walkthrough/transcript.txt)** ·
**[Build the app](docs/dev/building.md#build-the-desktop-app)**

*The app, the sandboxes and the agents are real. The sandboxes use gVisor. The
video leaves out some waits, and plays some parts faster. The voice is
synthetic. Codex and OpenCode use open models here, not their usual models.*

## What Sandpit does

- **It isolates the agent.** Each sandbox is a microVM with its own Linux
  kernel. On a Linux computer with no KVM, and in a build from source with no
  microVM files, gVisor isolates the sandbox.
- **It keeps your keys on the host.** The sandbox gets a placeholder. A gateway
  writes the real key into the requests to the correct host only.
- **It controls the network, and keeps a log.** The default policy allows known
  hosts, such as model APIs, package registries and code hosts. It blocks each
  other host until you allow it.
- **It lets you review the changes.** In review mode, your files do not change
  until you apply the changes that you accept.
- **It runs work in the background.** Give one task to more than one agent,
  compare the results, and open a pull request with the best one
  ([parallel agents](docs/parallel-agents.md)). A
  [checkpoint](docs/checkpoints.md) lets you go back when an agent makes a
  mistake.
- **It needs no account, and it sends no telemetry.** It is open source, and it
  runs on your own computers.

An agent can still send your files to a host that the policy allows. Read
[the limits](docs/security.md#what-sandpit-does-not-protect-against).

## Start from source

You need Linux with Git, GNU make, Go and a C compiler. On Debian and Ubuntu,
also install the package `uidmap`.

```console
$ git clone https://github.com/itbm-labs/sandpit.git
$ cd sandpit
$ make build
$ export PATH="$PWD/bin:$PATH"
$ sandpit setup
```

`sandpit setup` looks for problems of your computer. It shows the command that
corrects each problem, and asks before it runs the command. It also offers to
download gVisor, and it starts the daemon.

[Your first run](docs/guides/first-run.md) explains each step, the downloads,
and what to do when a step fails. To install Sandpit for all terminals, or to
use microVMs, see [Install from source](docs/install.md#install-from-source).

## A first session

```console
$ cd ~/src/my-app
$ sandpit run claude --mode review --name my-app
$ sandpit policy log --sandbox my-app
$ sandpit diff my-app
$ sandpit apply my-app
```

1. `sandpit run` makes a sandbox for the folder and starts Claude Code in it.
   When there is no key for the agent, it asks you to log in or to give one.
   For Claude Code, the first run downloads about 440 MB.
2. `sandpit policy log` shows each connection and the decision.
3. `sandpit diff` shows what the agent changed. `sandpit apply` copies the
   changes to your folder.

With no `--mode review`, the agent changes the files in your folder directly.
See the [quickstart](docs/quickstart.md) for more.

Sandpit has 13 [agents](docs/agents.md) and a plain shell. You can add your
own agent, and use a [local model](docs/local-models.md).

## Systems

| Computer | Sandboxes | Status |
| --- | --- | --- |
| Linux on x86-64 | microVM (libkrun) or gVisor | Works. CI runs the end-to-end tests. |
| Linux on Arm64 | microVM (libkrun) or gVisor | CI builds it, and starts no sandbox. |
| macOS | microVM (Virtualization.framework) | In the code. Preview on Apple silicon. |
| Windows | microVM (OpenVMM) | In the code. The end-to-end tests have not passed yet. |

## Find more

- [Comparison](docs/comparison.md) with Docker Sandboxes, dev containers and
  other products.
- [Guides](docs/index.md#guides) for agents, workspaces, the network,
  credentials, templates and remote servers.
- [Desktop app](docs/desktop.md), [REST API](docs/api.md) and
  [SDKs](docs/sdks.md).
- [Troubleshooting](docs/troubleshooting.md), and [how to get help](SUPPORT.md).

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
