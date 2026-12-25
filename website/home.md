# Sandpit

Sandpit runs coding agents, such as Claude Code, Codex and Gemini CLI, in
isolated sandboxes on your own computer. The agent works with no permission
prompts, and it sees only the folders that you give it.

**There is no release yet.** You build Sandpit from source, and it works on
Linux. See [Status](../docs/status.md) for macOS and Windows.

```console
$ sandpit secret set anthropic
$ cd ~/src/my-app
$ sandpit run claude
```

[Your first run](../docs/guides/first-run.md){ .md-button .md-button--primary }
[Quickstart](../docs/quickstart.md){ .md-button }

## What Sandpit does

- **It isolates the agent.** Each sandbox is a microVM with its own kernel, or
  a gVisor sandbox on a computer with no KVM. See
  [Security model](../docs/security.md).
- **It keeps your keys on the host.** The sandbox gets a placeholder, and a
  gateway writes the real value into the requests. See
  [Credentials](../docs/credentials.md).
- **It controls the network.** The policy allows known hosts and denies the
  others. You see each decision in a log. See
  [Network policy](../docs/network-policy.md).
- **It lets you review the changes.** In review mode, the agent changes a copy,
  and you select what goes to your files. See
  [Workspaces](../docs/workspaces.md#review-mode).
- **It runs work in the background.** Give one task to more than one agent, and
  compare the results. See [Parallel agents](../docs/parallel-agents.md).

Sandpit has no account and no telemetry.

## Find a page

- Are you new to Sandpit? Do [Your first run](../docs/guides/first-run.md), and
  then read [Concepts](../docs/concepts.md).
- Do you want the packages, the requirements or a service of the daemon? Read
  [Install Sandpit](../docs/install.md).
- Do you use another product now? Read [Comparison](../docs/comparison.md).
- Do you look for a command? Read the [CLI reference](../docs/cli.md).
- Does something not work? Read [Troubleshooting](../docs/troubleshooting.md).

[All pages](../docs/index.md) lists the complete documentation. Press `/` to
search.
