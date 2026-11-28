# Quickstart

This page shows you how to run a coding agent in a sandbox, watch its
network traffic, change the network policy, and stop the sandbox. It uses
Claude Code. The steps for Codex and Gemini CLI are almost the same.

## Before you start

1. Install Sandpit. See [Install](install.md).
2. Make sure that the daemon runs:

   ```console
   $ systemctl --user status sandpitd
   ```

3. Check the host:

   ```console
   $ sandpit doctor
   ```

## Put your API key in the keychain

1. Run this command:

   ```console
   $ sandpit secret set anthropic
   ```

2. Type or paste your Anthropic API key when the command asks for it. The
   command does not show the key.

The daemon puts the key in your keychain. The sandbox never sees the real
key. It sees a placeholder, such as `sk-ant-sandpit-...`, in
`ANTHROPIC_API_KEY`. The gateway writes the real key into each request to
`api.anthropic.com`. See [Credentials](credentials.md).

If the key is already in a variable of your shell, you can copy it into the
keychain one time:

```console
$ sandpit secret import-env ANTHROPIC_API_KEY
```

## Start the agent in your project

1. Go to your project folder:

   ```console
   $ cd ~/src/my-app
   ```

2. Start Claude Code:

   ```console
   $ sandpit run claude
   ```

The command does these steps:

1. The first time, it builds the official Claude Code template on your
   computer. It pulls the base template `ghcr.io/sandpit/base:1`, and adds
   Claude Code in a builder sandbox. This happens once for each Sandpit
   version and can take some minutes. See
   [Agent templates on first use](templates.md#agent-templates-on-first-use).
2. It makes the sandbox `claude-my-app` for this folder and this agent.
3. It mounts `~/src/my-app` in the sandbox at the same path.
4. It starts Claude Code in that folder and attaches your terminal.

Claude Code runs with no permission prompts, because the sandbox is the
isolation boundary. The agent can change the files in `~/src/my-app`. Use
Git to review and undo its changes.

To detach your terminal, press Ctrl-P, then Ctrl-Q. The agent continues to
run. When the agent exits, `sandpit run` stops with the exit code of the
agent.

## Watch the network traffic

1. Open a second terminal.
2. Show each network decision as it occurs:

   ```console
   $ sandpit policy log --follow
   ```

Each line shows the sandbox, the host, the port, the decision and the rule
that made the decision. The `balanced` preset allows model APIs, package
registries, code hosts, container registries and OS package mirrors. It
blocks all other hosts.

## Allow one more host

If the agent needs a host that the policy blocks, add a rule.

1. Allow the host for this sandbox only:

   ```console
   $ sandpit policy allow network api.stripe.com --sandbox claude-my-app
   ```

2. Check the decision for a URL:

   ```console
   $ sandpit policy check https://api.stripe.com/v1/charges --sandbox claude-my-app
   ```

The new rule has an effect at once. Without `--sandbox`, the rule applies to
all sandboxes. See [Network policy](network-policy.md).

## Open a shell in the sandbox

```console
$ sandpit exec -it claude-my-app -- bash
```

The shell runs as the `agent` user, in the same sandbox as the agent. The
`agent` user has `sudo` in the sandbox.

## Stop and start the sandbox

1. Stop the sandbox:

   ```console
   $ sandpit stop claude-my-app
   ```

2. List all your sandboxes, also the stopped ones:

   ```console
   $ sandpit ls --all
   ```

3. Start the agent again. Run the command in the same folder:

   ```console
   $ cd ~/src/my-app
   $ sandpit run claude
   ```

`sandpit run` uses the existing sandbox for this folder and this agent. The
sandbox keeps its disk: the packages that you installed and the files
outside the workspace stay.

## Remove the sandbox

```console
$ sandpit rm claude-my-app
```

This command removes the sandbox, its disk, its sandbox rules and its
sandbox secrets. It does not change the files in your workspace. If the
sandbox runs, stop it first, or use `sandpit rm -f claude-my-app`.

## Other ways to start a sandbox

| Task | Command |
| --- | --- |
| Start Codex | `sandpit secret set openai`, then `sandpit run codex` |
| Start Gemini CLI | `sandpit secret set google`, then `sandpit run gemini` |
| Start a shell with no agent | `sandpit run shell` |
| Start in the background | `sandpit run claude --detach`, then `sandpit attach claude-my-app` |
| Give arguments to the agent | `sandpit run claude -- --continue` |
| Use another folder | `sandpit run claude ~/src/other-app` |
| Use no host folder | `sandpit run claude --mode mountless` |
| Work on a new Git branch | `sandpit run claude --worktree feature-x` |
| Change the limits | `sandpit run claude --cpus 4 --memory 8g` |

The options that change a sandbox, and the arguments after `--`, apply only
when `sandpit run` makes a new sandbox. If the sandbox exists, the command
shows a warning. Remove the sandbox first to change them.

## Next steps

- [Concepts](concepts.md) explains sandboxes, agents, templates and the
  daemon.
- [Network policy](network-policy.md) explains presets, rules and approvals.
- [Workspaces](workspaces.md) explains mounts, Git protection and worktrees.
- [Security](security.md) explains what Sandpit protects, and what it does
  not protect.
