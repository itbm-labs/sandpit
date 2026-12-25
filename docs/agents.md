# Agents

This page shows how `sandpit run` starts an agent, how you give it a task
with no terminal, how it goes on with an earlier conversation, and how a
sandbox gets your own instructions, skills and commands.

For the list of the agents, their templates and their accounts, see
[Agent](concepts.md#agent). For their credentials, see
[Credentials](credentials.md).

## Start an agent

```console
$ cd ~/src/my-app
$ sandpit run claude
```

- The first run in a folder makes a sandbox. A later run uses the same
  sandbox: it starts the sandbox when it is stopped, and it starts the agent
  when the agent has ended.
- When the agent still runs, `sandpit run` attaches your terminal to it.
- To detach, press Ctrl-P, then Ctrl-Q. The agent continues to run.
- When the agent ends, `sandpit run` returns its exit code. The sandbox
  continues to run, and a line shows the command that stops it.
- When you stop the sandbox from another terminal, `sandpit run` ends too,
  and a line shows the command that starts it again.

The agent starts at its input prompt. It does not ask for a theme, a login
or the trust of the folder, because Sandpit answers these questions in the
sandbox. See
[First start of an agent](configuration.md#first-start-of-an-agent).

OpenCode installs a package from the npm registry at its first start in a
sandbox. Its screen can stay empty for some time, mainly on the gVisor
backend.

### Give arguments to the agent

The arguments after `--` go to the agent:

```console
$ sandpit run claude -- --verbose
```

- The arguments belong to this run only. The sandbox does not keep them, and
  the next `sandpit run claude` starts the agent with no arguments.
- When the agent of the sandbox runs already, it cannot get new arguments.
  `sandpit run` tells you so, and asks if it can attach with no arguments.
  With `--no-input`, the command fails.
- To keep arguments in a sandbox, give them to
  `sandpit create claude -- ARGS`. Each start of the agent in this sandbox
  then uses them, also a start of the desktop app. The arguments of a
  sandbox that an earlier version of `sandpit run` made stay too. For one
  run with no arguments, put `--` at the end of the command:
  `sandpit run claude --`.

### Run an agent with no terminal

When the input or the output of `sandpit run` is not a terminal, the agent
gets no terminal in the sandbox. The output has no control characters of a
terminal, and the agent reads the input of the command. This run does not
use the terminal session of the agent, so it also works while the agent runs
in another terminal:

```console
$ sandpit run shell -- -c 'npm test' > test.log
```

Most agents need a terminal, unless their arguments give them a task. To
give a task to an agent, use `--prompt`.

## Give an agent one task

`--prompt` gives the agent one task. The agent does the task, prints its
answer and ends. The exit code of `sandpit run` is the exit code of the
agent, so you can use the command in a script:

```console
$ sandpit run claude --prompt "fix the failing test"
```

- Sandpit starts each agent with the command that it has for a task, for
  example `claude -p` or `codex exec`. The arguments after `--` go to this
  command too.
- With `--prompt -`, the command reads the task from its input:

  ```console
  $ sandpit run codex --prompt - < task.md
  ```

- The agent can read the input of the command as text for the task:

  ```console
  $ git diff | sandpit run claude --prompt "review this change"
  ```

- The task does not use the terminal session of the agent. You can give a
  task while the agent runs in another terminal.
- After the task, the sandbox continues to run. `sandpit stop NAME` stops
  it.
- An error of Sandpit gives the exit code 125, for example a wrong option or
  a daemon that does not answer.
- The agent `shell` takes no task. Use `sandpit exec NAME -- COMMAND`.

The API and the SDKs have the same function. See
[Run an agent](api.md#run-an-agent) and
[Give an agent one task](sdks.md#give-an-agent-one-task). An MCP client on
the host has the tool `agent_run`. See [MCP servers](mcp.md).

## Continue the last conversation

The conversations of an agent stay on the disk of the sandbox, also after a
stop. A new start of the agent makes a new conversation. To go on with the
last one, use `--continue`:

```console
$ sandpit run claude --continue
```

- When the sandbox is stopped, the command starts it first.
- When the agent has no conversation in this sandbox, it starts a new one,
  and a line tells you so. Claude Code also does this when the only
  conversation is from `--prompt`. To continue that one, use `--prompt TEXT
  --continue`.
- When the agent runs already, the command attaches to it. To continue an
  earlier conversation, end the agent first.
- `--continue` works with `--prompt`: the task goes to the last
  conversation.
- When a `sandpit run` with no `--continue` starts a new conversation, and
  the sandbox has an older one, a line shows the command that continues it.
  An agent can hide this line while it runs. The line shows again when the
  agent ends.

In the terminal dashboard, select the sandbox and press `c`. In the desktop
app, use the button **Continue the last conversation** of the terminal.

| Agent | What Sandpit adds to the command | Which conversation |
| --- | --- | --- |
| `claude` | `--continue` | The last one of the workspace folder. Claude Code does not open a conversation of `--prompt` in a terminal. `--prompt` with `--continue` opens each one. |
| `codex` | `resume --last` | The last one of the workspace folder |
| `gemini` | `--resume latest` | The last one of the workspace folder |
| `copilot` | `--continue` | The last one of all folders in the sandbox |
| `opencode` | `--continue` | The last one of the workspace folder |
| `docker-agent` | `--session -1` | The last one of all folders in the sandbox |
| `kiro` | `--resume` | The last one of the workspace folder. Sandpit does not check first that a conversation exists. |

To select an older conversation, give the option of the agent after `--`,
for example `sandpit run claude -- --resume`.

## Share your configuration of an agent

You can have your own instructions, skills and commands for an agent in your
home folder, for example `~/.claude/CLAUDE.md`. A sandbox does not see your
home folder. Sandpit can give a sandbox a read-only copy of these files.
This is off until you turn it on:

- **For one sandbox:** `sandpit run claude --agent-config`, or
  `sandpit create claude --agent-config`. `--agent-config=false` leaves the
  files out, also when the setting is on.
- **For all sandboxes:** set `agent_config: share` in `settings.yaml`. The
  desktop app has the same setting on the page **Settings**.

When you have such files, the first `sandpit run` or `sandpit create` that
makes a sandbox in a terminal asks one time if Sandpit can share them. The
answer goes to `agent_config`.

### The files that a sandbox gets

The list of the files is fixed for each agent. A path starts at your home
folder:

| Agent | Instructions | Skills | Other files |
| --- | --- | --- | --- |
| `claude` | `.claude/CLAUDE.md` | `.claude/skills` | `.claude/rules`, `.claude/commands`, `.claude/agents` |
| `codex` | `.codex/AGENTS.override.md`, else `.codex/AGENTS.md` | `.agents/skills`, `.codex/skills` | `.codex/prompts` (only earlier versions of Codex read them) |
| `gemini` | `.gemini/GEMINI.md` | `.gemini/skills`, `.agents/skills` | `.gemini/commands` |
| `copilot` | `.copilot/copilot-instructions.md` | `.copilot/skills`, `.agents/skills` | `.copilot/instructions`, `.copilot/agents` |
| `opencode` | `.config/opencode/AGENTS.md`, else `.claude/CLAUDE.md` | `.config/opencode/skills`, `.agents/skills`, `.claude/skills` | `.config/opencode/commands`, `.config/opencode/agents` |
| `kiro` | None | `.kiro/skills` | `.kiro/steering`, `.kiro/prompts` |
| `docker-agent` | `AGENTS.md` | `.agents/skills` | None |

- In a folder of the column "Other files", only the files that the agent
  reads count: `.md` files, and `.toml` files for `.gemini/commands`.
- OpenCode also accepts the folder names `skill`, `command` and `agent`.
- A skill is a folder with the file `SKILL.md`. Its other files, for example
  scripts, come with it.

A sandbox never gets these parts of your configuration:

- logins and keys,
- the history and the conversations of the agent,
- settings files, because they can hold hooks, environment variables, MCP
  servers and permissions,
- plug-ins and tools that the agent loads as code,
- the agents of Kiro CLI, because their files hold hooks and MCP servers.

To add a skill to sandboxes from a folder or a Git repository, see
[Skills](skills.md).

To give a sandbox MCP servers, use the MCP gateway. See
[MCP servers](mcp.md).

### How it works

1. At each start of the sandbox, the daemon makes a new copy of the files
   from the home folder of the user that runs the daemon. A change on the
   host shows in the sandbox at its next start.
2. The sandbox sees the copy read-only at `/run/sandpit-config`. The
   agent finds each skill and each file through a link in its own folder.
3. Your instructions become a marked section at the start of the
   instruction file in the sandbox. The other text of that file stays.

- An item that the sandbox already has under the same name wins.
- A sandbox cannot change your files. With the setting off, the next start
  removes the copy and the links from the sandbox.
- `sandpit template save` leaves these files out of the template.
- A file that `CLAUDE.md` imports with `@` is not in the copy.
- Kit sandboxes do not get these files.

The daemon does not copy an item in these cases. A warning names the item:

- A link inside a skill or a folder leads out of it.
- A link leads to a folder with keys or logins, for example `~/.ssh`.
- A link leads to a file with another ending, for example from `CLAUDE.md`
  to `notes.txt`.
- A program in a sandbox can make a link on the way to the item. See
  [Links to a dotfiles folder](#links-to-a-dotfiles-folder).
- The name of a file is a usual name of a login or a key, for example
  `.env` or `id_ed25519`.
- The item is too large. The limits are 256 KiB for the instructions,
  16 MiB for a file, 128 MiB for all files, and 1000 items.

To see the warnings, run `sandpit inspect NAME`.

### Links to a dotfiles folder

An item of the list can be a link to another folder, for example to a
dotfiles repository. The sandbox then gets a copy of its target, and a
warning names the link. The link must be in your home folder or in a folder
of the list, for example in `~/.claude` or in `~/.claude/skills`.

The daemon does not follow a second link that leaves its own folder. An
example is a link from `~/.claude/CLAUDE.md` to `~/dotfiles/CLAUDE.md`, when
`~/dotfiles/CLAUDE.md` is also a link to another folder. The reason is that
`~/dotfiles` can be the workspace of a sandbox. A program in that sandbox can
put a link to each of your files there. If you made the second link, let the
first link lead to the last file or folder.

- A link in a folder that your user cannot change, for example in
  `/nix/store`, can lead to each folder.
- When a sandbox has a writable mount of `~/.claude` itself, the daemon also
  does not follow the links in `~/.claude` that leave their folder.
- A link to a skill must lead to the folder with the file `SKILL.md`. A link
  to a folder with more than one skill does not count.

The agent does what these files tell it, and it can run the scripts of a
skill in the sandbox. They have only the access of the sandbox. Each program
in the sandbox can read the copy, so keep keys out of these files.
