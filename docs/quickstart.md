# Quickstart

This page shows you how to run a coding agent in a sandbox, watch its
network traffic, change the network policy, and stop the sandbox. It also
shows you how to:

- log in with your account,
- review the changes of an agent before they reach your files,
- describe the sandboxes of a project in `sandpit.yaml`,
- make a sandbox from kits,
- use a daemon on another computer,
- use Sandpit in PowerShell on Windows.

The page uses Claude Code. The steps for the other agents are almost the
same.

## Before you start

1. Install Sandpit. There is no release yet, so build it from source on
   Linux. [Your first run](guides/first-run.md) shows each step, with a small
   example that needs no API key.
2. Prepare your computer:

   ```console
   $ sandpit setup
   ```

   Setup starts the daemon, looks for problems of the host, asks for the
   network preset, imports your API keys and prepares an agent. At the end,
   it shows the command to run in the folder of your project. See
   [Set up Sandpit](install.md#set-up-sandpit).

3. Optional: look at all checks of the host:

   ```console
   $ sandpit doctor
   ```

   The last line tells what new sandboxes are, for example
   `Ready: new sandboxes are microVMs (libkrun).` With the default setting
   `backend: auto`, each new sandbox is a microVM when the libkrun backend
   works. Else, new sandboxes use gVisor. On Windows, see
   [Use Sandpit in PowerShell on Windows](#use-sandpit-in-powershell-on-windows).
   See [Backend](concepts.md#backend).

## Put your API key in the keychain

If `sandpit setup` imported your key or logged you in, go to
[Start the agent in your project](#start-the-agent-in-your-project).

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

If the key is already in a variable of your shell or in a file of an agent,
Sandpit can find it. This command shows the names of the keys that it finds,
and asks before it copies each one into the keychain:

```console
$ sandpit secret import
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
| Gemini CLI | A Google account with a Gemini Code Assist Standard or Enterprise licence | `sandpit secret login google` |

- A login replaces the secret of the service in the same scope, also an
  API key.
- Gemini CLI does not work with the free plan of Google, Google AI Pro or
  Google AI Ultra. With such an account, set a paid API key:
  `sandpit secret set google`. See
  [Google accounts and Gemini CLI](credentials.md#google-accounts-and-gemini-cli).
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

1. When the host has no credential for the agent, it asks you to log in or
   to set a key. See
   [A new sandbox with no credential](credentials.md#a-new-sandbox-with-no-credential).
2. When you have your own instructions, skills or commands for Claude Code
   on the host, for example `~/.claude/CLAUDE.md`, it asks one time if the
   sandboxes can have a read-only copy. See
   [Share your configuration of an agent](agents.md#share-your-configuration-of-an-agent).
3. The first time, the daemon makes the official Claude Code template on
   your computer. It downloads the published base template `docker`, and adds
   Claude Code from the npm registry: about 440 MB in total for x86-64. This
   happens once for each Sandpit version. See
   [Agent templates on first use](templates.md#agent-templates-on-first-use).
   To use the newest version of an agent, see
   [Agent versions](templates.md#agent-versions).
4. It makes the sandbox `claude-my-app` for this folder and this agent.
5. It mounts `~/src/my-app` in the sandbox at the same path.
6. It starts Claude Code in that folder and attaches your terminal. The first
   screen of Claude Code is its input prompt: type your task.

The sandbox has Git, GitHub CLI, Node.js, Python and its own private Docker
Engine: `docker build`, `docker run` and `docker compose` work with no
option. See [Docker in the sandbox](concepts.md#docker-in-the-sandbox).

When your project needs more, use `sandpit run claude --template full`. This
sandbox also has Go, PHP, Ruby, Java, Rust, database servers and a browser. It
is a large download. For a smaller download, see
[Base templates](templates.md#base-templates).

Claude Code runs with no permission prompts, because the sandbox is the
isolation boundary. The agent can change the files in `~/src/my-app`. Use
Git to review and undo its changes. To examine the changes before they
reach your files, use review mode. See
[Review the changes before they reach your files](#review-the-changes-before-they-reach-your-files).

To cancel the create of the sandbox, press Ctrl-C before the agent starts.
The daemon then removes the new sandbox.

To detach your terminal, press Ctrl-P, then Ctrl-Q. The agent continues to
run. To attach again, use the same `sandpit run claude` in the same folder.

When the agent ends, for example with `/exit` in Claude Code, `sandpit run`
returns the exit code of the agent. The sandbox still runs. The last line
shows the command that stops it.

While the agent works, you can do other work. When the agent waits for you
or finishes, Sandpit shows a notification. `sandpit ls` shows what each
agent does now. See [Agent status and notifications](agent-status.md).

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

   To allow all hosts of a common tool, use a group, for example
   `sandpit policy allow group playwright`. `sandpit policy groups` lists the
   groups.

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

3. Start the agent again, and go on with your last conversation. Run the
   command in the same folder:

   ```console
   $ cd ~/src/my-app
   $ sandpit run claude --continue
   ```

   With no `--continue`, the agent starts a new conversation.

`sandpit run` uses the existing sandbox for this folder and this agent. The
sandbox keeps its disk: the packages that you installed and the files
outside the workspace stay.

`sandpit attach` and `sandpit exec` also start a sandbox that does not
run.

## Remove the sandbox

```console
$ sandpit rm claude-my-app
```

This command removes the sandbox, its disk, its sandbox rules and its
sandbox secrets. It does not change the files in your workspace. If the
sandbox runs, stop it first, or use `sandpit rm -f claude-my-app`.

The conversations of the agent stay on your computer. To continue the last
one in a new sandbox, run this command in the same folder:

```console
$ sandpit run claude --continue
```

To remove the conversations too, use `sandpit rm --forget-history`. See
[Conversation history](history.md).

## Other ways to start a sandbox

| Task | Command |
| --- | --- |
| Start Codex | `sandpit secret set openai` or `sandpit secret login openai`, then `sandpit run codex` |
| Start Gemini CLI | `sandpit secret set google` with a paid API key, or `sandpit secret login google` with a [Gemini Code Assist licence](credentials.md#google-accounts-and-gemini-cli), then `sandpit run gemini` |
| Start the Antigravity CLI, for a personal Google account | `sandpit run antigravity`, then log in from the CLI (see [Antigravity](agents.md#antigravity)) |
| Start Copilot CLI | `sandpit secret set copilot`, then `sandpit run copilot` |
| Start OpenCode | Set the secret of a model provider, for example `sandpit secret set anthropic`, then `sandpit run opencode` |
| Start Kiro CLI | `sandpit secret set kiro`, `sandpit policy allow network prod.download.cli.kiro.dev:443` for the first build, then `sandpit run kiro` |
| Start Docker Agent | Set the secret of a model provider, for example `sandpit secret set openai`, then `sandpit run docker-agent` |
| Start Pi or Goose | Set the secret of a model provider, for example `sandpit secret set anthropic`, then `sandpit run pi` or `sandpit run goose` |
| Start Cursor CLI, Grok Build or Factory Droid | `sandpit secret set cursor`, then `sandpit run cursor`; `sandpit secret set xai`, then `sandpit run grok`; `sandpit secret set factory`, then `sandpit run droid` (see [Agents](agents.md)) |
| Start a shell with no agent | `sandpit run shell` |
| Start in the background | `sandpit run claude --detach`, then `sandpit attach claude-my-app` |
| Continue the last conversation | `sandpit run claude --continue` |
| Give the agent one task with no terminal | `sandpit run claude --prompt "fix the failing test"` |
| Give arguments to the agent, for this run only | `sandpit run claude -- --verbose` |
| Give the sandbox your own instructions, skills and commands | `sandpit run claude --agent-config` |
| Use another folder | `sandpit run claude ~/src/other-app` |
| Use no host folder | `sandpit run claude --mode mountless` |
| Keep the repository read-only, and fetch the commits of the agent | `sandpit run claude --mode clone`, then `git fetch sandpit-NAME` on the host (see [Clone mode](workspaces.md#clone-mode)) |
| Examine the changes before they reach your files | `sandpit run claude --mode review --name claude-review`, then `sandpit diff claude-review` and `sandpit apply claude-review` (see [Review mode](workspaces.md#review-mode)) |
| Work on a new Git branch | `sandpit run claude --worktree feature-x` |
| Use an SSH key of the host agent | `sandpit run claude --ssh-agent --ssh-key ~/.ssh/id_ed25519.pub` (see [SSH agent forwarding](credentials.md#ssh-agent-forwarding)) |
| Change the limits | `sandpit run claude --cpus 4 --memory 8g` |
| Watch all sandboxes in a terminal dashboard | `sandpit tui` (see [The terminal dashboard](tui.md)) |
| Open the sandbox in VS Code, Cursor or Zed | `sandpit editor open claude-my-app` (see [Editors](editors.md)) |

The options that change a sandbox apply only when `sandpit run` makes a new
sandbox. If the sandbox exists, the command shows a warning. Remove the
sandbox first to change them. `--continue`, `--prompt` and the arguments
after `--` belong to one run, so they work with each sandbox. See
[Agents](agents.md).

## Open a server of the sandbox on the host

To open a server of the sandbox in your browser, publish its port. For
example, publish the guest port 3000 on the host port 8080:

```console
$ sandpit port publish claude-my-app 8080:3000
```

Then open `http://127.0.0.1:8080` on the host. To publish the port when you
make the sandbox, use `-p`:

```console
$ sandpit run claude -p 8080:3000
```

When a program in the sandbox listens on a port that is not published,
`sandpit run` and `sandpit attach` show the port and the command that
publishes it when they end. See
[Ports that programs listen on](ports.md#ports-that-programs-listen-on).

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
- For your own values, for example another host port, write
  `sandpit.local.yaml` next to the file. See
  [Your own values](environment-files.md#your-own-values-in-sandpitlocalyaml).
- `env up` asks again when the file changes. An agent in direct mode can
  change the file, so examine each new plan.
- `sandpit env down --rm` removes the sandboxes and their disks.

See [Environment files](environment-files.md).

## Make a sandbox from kits

A kit is an OCI image that adds tools, files, network rules, credentials
and other capabilities to a sandbox. A sandbox gets the permissions of
its kits only after you approve them. The examples use the kits
`ghcr.io/acme/agent-kit:1` and `ghcr.io/acme/tools-kit:2`. Use the
references of your own kits. To write a kit, see
[Your first kit](kits.md#your-first-kit).

1. Show the capabilities and the permissions of the kits. Give the
   workload kit first. The command makes nothing:

   ```console
   $ sandpit kit inspect ghcr.io/acme/agent-kit:1 ghcr.io/acme/tools-kit:2
   ```

2. Make the sandbox and attach to it. Give each kit with `--kit`, the
   workload kit first. Give the arguments of a kit after its reference:

   ```console
   $ sandpit run shell --name my-kit-box --kit ghcr.io/acme/agent-kit:1,region=eu --kit ghcr.io/acme/tools-kit:2
   ```

3. Examine the permissions that the command shows. Then answer:

   - Type `y` to allow the permissions. The command stores a grant for
     these kits.
   - Press Enter to deny them. The command then makes no sandbox.

   After an allow, the command asks about each optional capability. Type
   `y` to turn it on. With `approvals.enabled: true`, `y` allows the
   permissions for this sandbox only, and `a` also stores a grant.

4. Show the kits and the capabilities of the sandbox:

   ```console
   $ sandpit kit selection my-kit-box
   ```

- Other processes on the host can read the command line. Do not give a
  secret as an argument of a kit.
- To add mixin kits to a built-in agent, give no workload kit:
  `sandpit run claude --kit REF`. See
  [Add kits to an agent](kits.md#add-kits-to-an-agent).
- `--template` does not work with a workload kit, because the image comes
  from the workload kit.
- To make kit sandboxes with no question, store a grant first with
  `sandpit kit grant REF...`. This needs the `admin` scope.
- The kits are fixed when you make the sandbox. To use other kits, run
  `sandpit recreate my-kit-box --kit REF`.

See [Kits](kits.md).

## Use a daemon on another computer

You can run the sandboxes on another computer, for example a build
server, and control them from your computer over SSH. The examples use
the server `build.example.com` and the user `me`.

Do these steps on the server:

1. Install Sandpit. See [Install](install.md).
2. Prepare the server. This command starts the daemon as a systemd user
   service, and keeps it running when you are not logged in:

   ```console
   $ sandpit setup --linger
   ```

See [Prepare the server](remote.md#prepare-the-server) for the other
checks on the server.

Do these steps on your computer:

1. Connect to the server once. Check and accept its host key:

   ```console
   $ ssh me@build.example.com true
   ```

2. Save the host. The command makes a token with the `run` scope on the
   server, and keeps it in your keychain:

   ```console
   $ sandpit host add build ssh://me@build.example.com
   ```

3. List the sandboxes of the server:

   ```console
   $ sandpit --host build ls
   ```

4. Optional: use the server for each command with no `--host`:

   ```console
   $ sandpit host use build
   ```

   To use the daemon on your computer again, run `sandpit host use local`.

- The token of `host add` has no roots, so it can make only sandboxes with
  no workspace. To use folders of the server, make a token with roots on
  the server, and give it to `host add`:

  ```console
  $ ssh me@build.example.com sandpit token create laptop --scope run --root /srv/work -q | sandpit host add build ssh://me@build.example.com --token-stdin
  ```

- Paths are folders of the server. A published port opens on the server.
- `sandpit env up` and `sandpit env down` do not work with a remote
  daemon. Run them on the server.
- `sandpit host rm build` removes the host from your computer. To revoke
  its token, run `sandpit token rm TOKEN` on the server.
- To connect over the network with mutual TLS in place of SSH, see
  [Connect over TLS](remote.md#connect-over-tls).

See [Remote daemons](remote.md).

## Use Sandpit in PowerShell on Windows

There is no package for Windows yet. To build and install Sandpit on
Windows, see [Windows](install.md#windows). Most steps on this page are the
same in PowerShell. In the examples of this section, `>` is the PowerShell
prompt.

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

- After you change `policy.yaml` or `settings.yaml` in an editor, run
  `sandpit daemon reload`. Windows has no signal for a reload.
- To complete the commands with the Tab key, run this command, or add it
  to your PowerShell profile:

  ```console
  > sandpit completion powershell | Out-String | Invoke-Expression
  ```

- To start the daemon when you sign in to Windows, use the desktop app.
  See [Start the daemon on Windows](install.md#start-the-daemon-on-windows).

## Next steps

- [Concepts](concepts.md) explains sandboxes, agents, templates, kits and
  the daemon.
- [Network policy](network-policy.md) explains presets, rules and approvals.
- [Workspaces](workspaces.md) explains mounts, clone mode, review mode, Git
  protection, worktrees and file watchers.
- [Credentials](credentials.md) explains the services, OAuth logins, custom
  secrets and SSH agent forwarding.
- [Agent status and notifications](agent-status.md) explains how you know
  which agent needs you.
- [Conversation history](history.md) explains how to read and continue the
  conversations of an agent after you remove its sandbox.
- [Tokens, cost and budgets](usage.md) explains what the agents use, and
  how to set a limit.
- [Environment files](environment-files.md) explains `sandpit.yaml`.
- [The desktop app](desktop.md) explains the app for your desktop.
- [Published ports](ports.md) explains how to reach a server in a sandbox.
- [Kits](kits.md) explains kits, grants and capability types.
- [MCP servers](mcp.md) explains how agents use MCP servers through the
  MCP gateway.
- [Remote daemons](remote.md) explains SSH, TLS, tokens and moves.
- [The terminal dashboard](tui.md) explains `sandpit tui`.
- [Editors](editors.md) explains how to open a sandbox in VS Code or
  Cursor.
- [Local API](api.md) and [SDKs](sdks.md) explain the API and the SDKs.
- [Security](security.md) explains what Sandpit protects, and what it does
  not protect.
