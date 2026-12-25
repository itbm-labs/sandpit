# Conversation history

This page explains how Sandpit keeps the conversations of the agents after
a sandbox stops or goes: how to list, read, continue and export them, how to
remove them, and which risks they have.

An agent keeps its conversations on the disk of its sandbox. `sandpit rm`
removes this disk. So that you do not lose your work, Sandpit copies the
conversations to a history on your computer first.

## Continue the last conversation

1. Remove the old sandbox, for example to use a new template:

   ```console
   $ sandpit rm -f claude-my-app
   claude-my-app
   3 conversations of claude-my-app stay in the history. To see them, run: sandpit history ls --sandbox 4be1c07a92d3
   ```

2. Make a new sandbox in the same folder with `--continue`:

   ```console
   $ cd ~/src/my-app
   $ sandpit run claude --continue
   ```

The new sandbox gets the last conversation of this agent in this folder from
the history. The agent opens it and continues.

- When the history has no conversation for the folder, the agent starts a
  new one, and a line tells you so.
- To continue the conversation of a `--prompt` task of Claude Code, also use
  `--prompt`: `sandpit run claude --prompt "Now add a test" --continue`.
- When a sandbox of the folder exists, `--continue` does not use the
  history: the agent goes on with its last conversation in this sandbox. See
  [Continue the last conversation](agents.md#continue-the-last-conversation).
- A sandbox with no workspace folder, a new Git worktree and a sandbox with
  [kits](kits.md) get no conversation from the history. Use
  [`sandpit history restore`](#copy-a-conversation-to-a-sandbox) for them.

In the desktop app, go to **History** and select **Continue** beside a
conversation. See [History](desktop.md#history).

## List and read conversations

The desktop app shows the conversations on its [History](desktop.md#history)
screen. With the CLI, use these commands:

```console
$ sandpit history ls --workspace .
$ sandpit history show 3f9a2c41d0be | less
```

- `ls` shows the last conversation first. Select conversations with
  `--workspace`, `--agent` and `--sandbox`.
- `CONTINUE` is `yes` when `--continue` can open the conversation. It is
  `with --prompt` when only `--prompt TASK --continue` can open it: Claude
  Code does not open the conversation of a `--prompt` task in a terminal.
- `show` writes the conversation as Markdown: the messages, the calls of
  the tools and the start of their results. It does not show the thoughts
  of the model. It works for Claude Code and Codex.
- The start of an ID is enough when only one ID starts with it. Give at
  least 4 characters.

To write a conversation to a file, use `export`:

```console
$ sandpit history export 3f9a2c41d0be -o conversation.md
$ sandpit history export 3f9a2c41d0be --files -o conversation.tar
```

With `--files`, you get the original files of the agent in a tar archive.
Only you can read the new file. `export` never replaces a file.

## Copy a conversation to a sandbox

```console
$ sandpit history restore 3f9a2c41d0be claude-my-app
```

The sandbox must have the same agent. The command starts a stopped sandbox.
It never replaces a conversation of the sandbox. Then end the agent and
continue the last conversation with `sandpit run claude --name claude-my-app
--continue`, or select the conversation with the command of the agent, for
example `/resume`.

## Which conversations Sandpit keeps

| Agent | Kept | `sandpit history show` | Files in the home folder of the agent |
| --- | --- | --- | --- |
| `claude` | Yes | Yes | `.claude/projects/` |
| `codex` | Yes | Yes | `.codex/sessions/` |
| `gemini` | Yes | No | `.gemini/tmp/PROJECT/chats/` |
| `copilot` | Yes | No | `.copilot/session-state/` |
| `opencode`, `kiro`, `docker-agent`, `goose` | No | No | A database |
| `antigravity`, `cursor`, `droid`, `grok`, `pi` | No | No | The format is not checked |
| Your own agents, `shell` | No | No | |

- OpenCode, Kiro, Docker Agent and Goose keep all their conversations in one
  database. A copy of a database that a program changes can be damaged, so
  Sandpit does not copy it.
- For Antigravity CLI, Cursor CLI, Factory Droid, Grok Build and Pi, Sandpit
  does not know the format of the files. These conversations stay only on
  the disk of the sandbox, and `sandpit rm` removes them.
- Sandpit does not keep the conversations of a sandbox with
  [kits](kits.md), because a kit selects the agent and its folders.
- Sandpit copies only the files of the conversations. It does not copy the
  login, the settings, the memory or the plug-ins of the agent.

Sandpit copies the conversations at these times:

- Before a sandbox stops. A stop with `--timeout 0` kills the sandbox at
  once and copies nothing.
- Before `sandpit rm -f` removes a running sandbox.

The copy takes at most 10 seconds.

### When the history can miss conversations

After a normal stop, the history has all conversations of the sandbox. In
these cases, it can miss some of them:

- The sandbox crashed, or the computer lost its power.
- You stopped the sandbox with `--timeout 0`.
- Sandpit stopped the sandbox because its disk was full. Sandpit then copies
  nothing, so that the sandbox cannot write more.
- An older version of Sandpit stopped the sandbox.
- The copy took too long, or a [limit](#settings-and-limits) stopped it.
  `sandpit stop` then shows a warning with the reason.

Before you lose these conversations, Sandpit tells you:

- `sandpit rm` and `sandpit prune` ask first. The question tells why the
  history can miss conversations. With `-f`, they do not ask, and they show a
  warning.
- The terminal dashboard and the desktop app tell it in the question before
  the remove.
- A [recreate](kits.md) of the sandbox stops with an error.

To copy the conversations, start the sandbox and stop it again:

```console
$ sandpit start claude-my-app
$ sandpit stop claude-my-app
```

When a limit is the reason, change it first.

## Settings and limits

The history is on by default. Without it, you lose each conversation with
its sandbox, and you find that out too late. The history does not send data
to another computer: it holds only what the disk of the sandbox held
before. The files have the mode 0600, so only your user can read them, but
they are not encrypted. To turn the history off, set `history.keep` to
`false`:

```console
$ sandpit settings set history.keep false
```

You can also change these settings in the desktop app, in **Settings** >
**History**.

These keys of `settings.yaml` control it:

```yaml
history:
  keep: true
  max_size: 1GiB
  max_age: 720h
```

| Key | Meaning |
| --- | --- |
| `history.keep` | `false` stops the copies. The conversations in the history stay until you remove them. |
| `history.max_size` | The maximum size of the history. Sandpit removes the oldest conversations first. |
| `history.max_age` | How long Sandpit keeps a conversation after its last change. The default is 30 days. |

`0` turns `max_size` or `max_age` off. The daemon applies the limits after
each copy and each hour.

- The conversations of one sandbox use at most a quarter of
  `history.max_size`. So one sandbox cannot push out the conversations of
  the others. Sandpit keeps the newest conversations of the sandbox.
- The size is the space on the disk. Each conversation needs at least 12 KiB,
  also when it is short.
- Sandpit keeps at most 1000 conversations of one sandbox, and at most 10,000
  conversations of all sandboxes.
- Sandpit does not copy a file that is larger than 128 MiB.

## Remove conversations

| Task | Command |
| --- | --- |
| Remove one conversation | `sandpit history rm ID` |
| Remove a sandbox and its conversations | `sandpit rm --forget-history NAME` |
| Remove the conversations of a folder | `sandpit history prune --workspace PATH` |
| Remove the old conversations | `sandpit history prune --older-than 7d` |
| Remove all conversations | `sandpit history prune --all` |

In the desktop app, select the conversations on the **History** screen, and
select **Delete**.

`prune` shows the number of the conversations and asks first. To only see
the IDs, use `--dry-run`.

While the sandbox of a conversation exists, its next stop copies the
conversation again.

`sandpit reset` and `sandpit prune` do not remove conversations. `sandpit
uninstall` and `sandpit reset --all` remove the complete history.

## Secrets in conversations

A conversation has all that the agent read and wrote: your messages, parts
of your files, and the output of commands. So it can have secrets, for
example the content of an `.env` file or a password that you typed.

- The history is in the data folder of Sandpit, `<data>/history/`. Only
  your user can read it (file mode 0600). The files are not encrypted.
- Sandpit does not search the conversations for secrets, and it does not
  change them.
- The sandbox never has the real value of a secret that the
  [gateway injects](credentials.md), so this value is not in a conversation.
  The conversation can have the placeholder.
- A backup of your home folder can contain the history.
- Read an exported conversation before you share it.

For a project with very sensitive data, set `history.keep: false`, or
remove its sandboxes with `--forget-history`.

## Text from a sandbox

Each conversation comes from a sandbox, so it is untrusted data. A web page
or a file that the agent read can hold instructions for an agent (prompt
injection). These instructions are then in the conversation.

- A new sandbox gets a conversation only when you ask for it, with
  `--continue`, `restore` or **Continue** in the desktop app. Sandpit never
  does it by itself.
- The agents on your own computer do not read the history. When you extract
  an exported archive in your home folder, your agent can open the
  conversation there, with your files and with no sandbox. Do this only
  when you trust the conversation.
- Sandpit accepts only regular files with known names, and it applies the
  limits of this page. It ignores links. The names of the files on your
  computer do not come from the sandbox.
- `show` and the desktop app remove control characters from the text.
  `export --files` gives the original files.
- A program in the sandbox can change or invent a conversation before
  Sandpit copies it. Do not use the history as a proof of what the agent
  did. The [policy log](network-policy.md) is outside the sandbox.

## The API

The API has the same operations. They need a token with the scope `run`,
because a conversation can have secrets. See
[The history of the conversations](api.md#the-history-of-the-conversations).
