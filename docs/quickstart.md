# Quickstart

This page shows you how to run a coding agent in a sandbox, watch its
network traffic, change the network policy, and stop the sandbox. It also
shows you how to:

- log in with your account,
- review the changes of an agent before they reach your files,
- describe the sandboxes of a project in `sandpit.yaml`,
- use Sandpit in PowerShell on Windows.

The page uses Claude Code. The steps for the other agents are almost the
same.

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

   The `backend` lines show the backends that work on the host. With the
   default setting `backend: auto`, each new sandbox is a microVM when the
   line `backend libkrun` shows `available`. Else, new sandboxes use
   gVisor. On Windows, see
   [Use Sandpit in PowerShell on Windows](#use-sandpit-in-powershell-on-windows).
   See [Backend](concepts.md#backend).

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

## Log in with your account in place of an API key

Claude Code, Codex and Gemini CLI can use your account in place of an API
key. The daemon keeps the real tokens on the host. The sandbox gets only
placeholder tokens.

1. Start the login on the host:

   ```console
   $ sandpit secret login anthropic
   ```

2. Sign in on the page that opens in your browser.
3. Wait until the CLI shows that the secret is set:

   ```console
   Secret anthropic is set for global with an OAuth login (account you@example.com).
   ```

| Agent | Account | Command |
| --- | --- | --- |
| Claude Code | A Claude account | `sandpit secret login anthropic` |
| Codex | A ChatGPT account | `sandpit secret login openai` |
| Gemini CLI | A Google account | `sandpit secret login google` |

- A login replaces the secret of the service in the same scope, also an
  API key.
- In an SSH session, or on Linux with no display, the CLI shows a URL.
  Open the URL in a browser on any computer. For `anthropic` and `google`,
  paste the code of the page when the CLI asks for it. For `openai`, type
  the code of the CLI on the page.
- To select a method, give `--method`, for example
  `sandpit secret login google --method manual`. The methods are
  `browser` and `manual` for `anthropic` and `google`, and `browser` and
  `device` for `openai`.
- The daemon refreshes the tokens on the host.

The agent can also log in itself in the sandbox, for example with `/login`
in Claude Code. In a sandbox, Gemini CLI uses only its manual login: open
the URL that it shows in a browser on the host, then paste the code in
Gemini CLI. A login on the host is better, because it works for all
sandboxes. See [OAuth logins](credentials.md#oauth-logins).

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
   computer. It pulls the published base template `ghcr.io/sandpit/base:1`,
   and adds Claude Code in a builder sandbox. This happens once for each
   Sandpit version and can take some minutes. See
   [Agent templates on first use](templates.md#agent-templates-on-first-use).
2. It makes the sandbox `claude-my-app` for this folder and this agent.
3. It mounts `~/src/my-app` in the sandbox at the same path.
4. It starts Claude Code in that folder and attaches your terminal.

The base template is a large download: 1.47 GB for x86-64, and 5.72 GB on
the disk when it is unpacked. It has Docker Engine, Git, GitHub CLI,
Node.js, Python, Go, PHP, Ruby, Java, Rust, the database servers
PostgreSQL, MariaDB and Valkey (a fork of Redis), SQLite, and Playwright
with Chromium. See
[Contents of the base template](templates.md#contents-of-the-base-template).

Claude Code runs with no permission prompts, because the sandbox is the
isolation boundary. The agent can change the files in `~/src/my-app`. Use
Git to review and undo its changes. To examine the changes before they
reach your files, use review mode. See
[Review the changes before they reach your files](#review-the-changes-before-they-reach-your-files).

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
| Start Codex | `sandpit secret set openai` or `sandpit secret login openai`, then `sandpit run codex` |
| Start Gemini CLI | `sandpit secret set google` or `sandpit secret login google`, then `sandpit run gemini` |
| Start Copilot CLI | `sandpit secret set copilot`, then `sandpit run copilot` |
| Start OpenCode | Set the secret of a model provider, for example `sandpit secret set anthropic`, then `sandpit run opencode` |
| Start Kiro CLI | `sandpit secret set kiro`, `sandpit policy allow network prod.download.cli.kiro.dev:443` for the first build, then `sandpit run kiro` |
| Start Docker Agent | Set the secret of a model provider, for example `sandpit secret set openai`, then `sandpit run docker-agent` |
| Start a shell with no agent | `sandpit run shell` |
| Start in the background | `sandpit run claude --detach`, then `sandpit attach claude-my-app` |
| Give arguments to the agent | `sandpit run claude -- --continue` |
| Use another folder | `sandpit run claude ~/src/other-app` |
| Use no host folder | `sandpit run claude --mode mountless` |
| Keep the repository read-only, and fetch the commits of the agent | `sandpit run claude --mode clone`, then `git fetch sandpit-NAME` on the host (see [Clone mode](workspaces.md#clone-mode)) |
| Examine the changes before they reach your files | `sandpit run claude --mode review --name claude-review`, then `sandpit diff claude-review` and `sandpit apply claude-review` (see [Review mode](workspaces.md#review-mode)) |
| Work on a new Git branch | `sandpit run claude --worktree feature-x` |
| Use an SSH key of the host agent | `sandpit run claude --ssh-agent --ssh-key ~/.ssh/id_ed25519.pub` (see [SSH agent forwarding](credentials.md#ssh-agent-forwarding)) |
| Change the limits | `sandpit run claude --cpus 4 --memory 8g` |

The options that change a sandbox, and the arguments after `--`, apply only
when `sandpit run` makes a new sandbox. If the sandbox exists, the command
shows a warning. Remove the sandbox first to change them.

## Open a server of the sandbox on the host

To open a server of the sandbox in your browser, publish its port. For
example, publish the guest port 3000 on the host port 8080:

```console
$ sandpit port publish claude-my-app 8080:3000
```

Then open `http://127.0.0.1:8080` on the host. See
[Published ports](ports.md).

## Review the changes before they reach your files

In review mode, the agent cannot change your host files. The writes of the
sandbox go to an overlay on the sandbox disk. You examine the changes, and
then you copy the changes that you accept to your files.

1. Start Claude Code in review mode. This sandbox is not the sandbox in
   direct mode for the same folder. Give it a name, so that you can find
   it easily:

   ```console
   $ cd ~/src/my-app
   $ sandpit run claude --mode review --name claude-review
   ```

2. Give a task to the agent.
3. Detach your terminal: press Ctrl-P, then Ctrl-Q.
4. Show the number of changed lines of each file:

   ```console
   $ sandpit diff claude-review --stat
   ```

5. Show the changes as a patch:

   ```console
   $ sandpit diff claude-review
   ```

6. Apply all changes. The command shows the number of changes and asks
   first:

   ```console
   $ sandpit apply claude-review
   ```

- To apply only some changes, give their paths, for example
  `sandpit apply claude-review src/ README.md`. A path is relative to the
  workspace.
- To remove changes that you do not want, give `--discard`, for example
  `sandpit apply claude-review build/ --discard`. Your files do not
  change.
- Apply never writes in `.git`, and it refuses some changes, for example
  a symbolic link out of the workspace. When you changed a file on the
  host after the sandbox read it, apply writes nothing and shows a
  conflict.
- Extra folders of a sandbox in review mode must be read-only.

See [Review mode](workspaces.md#review-mode).

## Describe the sandboxes of a project in sandpit.yaml

An environment file, `sandpit.yaml`, lists the sandboxes of a project. Put
it in the project folder and add it to version control. Then each person
in the team can make the same sandboxes with one command.

1. Write `sandpit.yaml` in the project folder:

   ```yaml
   version: 1
   sandboxes:
     web:
       agent: claude
       ports: ["8080:3000"]
       network:
         allow: [registry.npmjs.org]
       setup:
         - npm ci
   ```

2. Examine the plan. The command changes nothing:

   ```console
   $ sandpit env up --dry-run
   ```

3. Make and start the sandboxes. The command shows the plan again. Examine
   each line that starts with `!`, then type `y`:

   ```console
   $ sandpit env up
   ```

4. Attach to the agent:

   ```console
   $ sandpit attach claude-my-app
   ```

5. Stop the sandboxes:

   ```console
   $ sandpit env down
   ```

- The file holds no secret values. It can only name secrets. `env up`
  asks in the terminal for the value of each new custom secret of the
  file.
- `env up` asks again when the file changes. An agent in direct mode can
  change the file, so examine each new plan.
- `sandpit env down --rm` removes the sandboxes and their disks.

See [Environment files](environment-files.md).

## Use Sandpit in PowerShell on Windows

The releases do not contain files for Windows yet. To build and install
Sandpit on Windows, see [Windows](install.md#windows). Most steps on this
page are the same in PowerShell. In the examples of this section, `>` is
the PowerShell prompt.

1. Open PowerShell as your user. Do not use a terminal with administrator
   rights.
2. Start the daemon:

   ```console
   > sandpit daemon start
   ```

3. Check the host. The line `whp` must show that the hypervisor runs, and
   the line `backend openvmm` must show `available`:

   ```console
   > sandpit doctor
   ```

4. Put your API key in the Windows Credential Manager:

   ```console
   > sandpit secret set anthropic
   ```

5. Go to your project folder:

   ```console
   > Set-Location $HOME\src\my-app
   ```

6. Start Claude Code:

   ```console
   > sandpit run claude
   ```

- The sandbox sees the folder `C:\Users\me\src\my-app` at the path
  `/c/Users/me/src/my-app`. See
  [Workspaces on Windows](workspaces.md#workspaces-on-windows).
- To copy a key from a variable, set the variable in PowerShell first:

  ```console
  > $env:ANTHROPIC_API_KEY = "..."
  > sandpit secret import-env ANTHROPIC_API_KEY
  ```

- Windows has no signal for a reload. After a change of `policy.yaml` or
  `settings.yaml`, run `sandpit daemon stop`, then `sandpit daemon start`.
  The sandboxes keep running.
- To complete the commands with the Tab key, run this command, or add it
  to your PowerShell profile:

  ```console
  > sandpit completion powershell | Out-String | Invoke-Expression
  ```

- To start the daemon when you sign in to Windows, use the desktop app.
  See [Start the daemon on Windows](install.md#start-the-daemon-on-windows).

## Next steps

- [Concepts](concepts.md) explains sandboxes, agents, templates and the
  daemon.
- [Network policy](network-policy.md) explains presets, rules and approvals.
- [Workspaces](workspaces.md) explains mounts, clone mode, review mode, Git
  protection, worktrees and file watchers.
- [Credentials](credentials.md) explains the services, OAuth logins, custom
  secrets and SSH agent forwarding.
- [Environment files](environment-files.md) explains `sandpit.yaml`.
- [The desktop app](desktop.md) explains the app for your desktop.
- [Published ports](ports.md) explains how to reach a server in a sandbox.
- [Security](security.md) explains what Sandpit protects, and what it does
  not protect.
