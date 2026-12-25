# Agent status and notifications

This page explains how Sandpit tells you what each agent does: the states,
how to wait for an agent in a script, the notifications, how Sandpit finds
the state, and how to correct problems.

When you run several agents, you must know which one needs you. Sandpit
follows the agent session of each running sandbox. It shows the state of
each agent in the CLI, in the terminal dashboard and in the desktop app. It
also sends a notification when an agent waits for you or when it finished.

## The states

| State | Text | Meaning |
| --- | --- | --- |
| `starting` | starting | The program of the agent started. |
| `working` | working | The agent works on a task. |
| `waiting-input` | waits for input | The agent asked a question. It waits for your answer. |
| `waiting-permission` | waits for permission | The agent waits for your permission to use a tool. |
| `finished` | finished | The agent completed its task, or its program ended with no error. |
| `failed` | failed | An error stopped the task, or the program of the agent ended with an error. |
| `idle` | idle | The agent has no task. |

A question mark after the text, for example `idle?`, tells that Sandpit
guesses the state. See [How Sandpit finds the state](#how-sandpit-finds-the-state).

A state can have a short message of the agent, for example its question or
the first line of its answer.

The state is about the agent session only: the session that `sandpit run`
starts and `sandpit attach` shows. An agent that you start with `sandpit
exec` does not change it, with one exception for
[Codex](#a-second-codex-changes-the-state). A `sandpit run` with `--prompt`
also does not change it: the command itself waits for the end of the task.
Sandpit also follows the agent while no terminal is attached to it.

### See the state

- `sandpit ls` shows the state in the column `ACTIVITY`, with the time
  since it started. The column is there when Sandpit knows the state of an
  agent:

  ```console
  $ sandpit ls
  NAME         AGENT    STATE     ACTIVITY                    MODE     WORKSPACE   BACKEND   PORTS   LAST USED   CREATED
  claude-api   claude   running   waits for permission (3m)   direct   ~/src/api   libkrun   -       now         2 hours ago
  codex-web    codex    running   working (40s)               direct   ~/src/web   libkrun   -       now         1 hour ago
  ```

- `sandpit tui` shows the same column. The agents that wait for you are at
  the top. See [The Sandboxes tab](tui.md#the-sandboxes-tab).
- The desktop app shows the state in the list of the sandboxes, with the time
  since it started, and in the menu of the tray icon. The agents that wait
  for you are first in the menu, and in the list when you sort it by
  **State**. A number beside **Sandboxes** tells how many agents wait. See
  [Sandboxes](desktop.md#sandboxes) and
  [The tray icon](desktop.md#the-tray-icon).
- `sandpit inspect NAME` and the API give the full state, with the message
  and the source. See [The state of the agent](api.md#the-state-of-the-agent).

## Wait for an agent in a script

`sandpit wait NAME` stops until the agent of a sandbox finishes. It does
not attach to the agent.

```console
$ sandpit run --detach claude ~/src/api -- "Fix the failing tests"
$ sandpit wait claude-api && git -C ~/src/api diff
```

Use `--for` to select what to wait for, and `--timeout` to set a limit:

```console
$ sandpit wait claude-api --for input,finished --timeout 30m
waiting-permission
```

| Value of `--for` | The command ends when |
| --- | --- |
| `finished` | The agent finished its task. This is the default. |
| `input` | The agent waits for your answer or for your permission. |
| `finished,input` | One of the two occurs. |

The command writes the state to the standard output. These are the exit
codes:

| Exit code | Meaning |
| --- | --- |
| 0 | The agent got to the state. |
| 1 | The agent failed, ended or did not start, or the sandbox does not run or stopped. |
| 124 | The time of `--timeout` is over. |
| 125 | An error of Sandpit, for example no sandbox has this name. |

If the agent has the state already, the command ends immediately. An agent
that is idle for 3 seconds also counts as finished.

When the agent runs only one prompt and then ends, for example `claude -p`
or `codex exec`, the command waits for the end of its program. See
[An agent that runs one prompt](#an-agent-that-runs-one-prompt).

## Notifications

Sandpit tells you about these events:

| Event | When | By default |
| --- | --- | --- |
| `waiting-permission` | An agent waits for your permission. | On |
| `waiting-input` | An agent waits for your answer. | On |
| `finished` | An agent finished its task, or a [task with more than one sandbox](parallel-agents.md) ended. | On |
| `failed` | An agent failed, or no attempt of a task succeeded. | On |
| `approval` | A request of a sandbox waits for your [approval](network-policy.md#approvals). | On |
| `idle` | An agent has no task. This state is often a guess. | Off |

You get one notification for each event:

- Sandpit waits 1 second first. When the agent goes on in this time, you
  get no notification.
- When you are at the terminal of the agent, you get no notification that
  it finished. You are at the terminal when you pressed a key in the last
  10 seconds. In a terminal that reports its focus, this time is 2 minutes.
  When the agent waits, you get the notification after this time.
- When you end the program of the agent at its terminal, for example with
  `/exit`, you get no notification that it finished.
- A desktop notification of a wait goes away when the agent goes on.
- Sandpit sends at most 6 notifications in one minute for one sandbox, and
  at most 30 for all sandboxes.

A task of `sandpit task run` gives one notification after its last attempt,
with the name of the task and the counts, for example "2 of 3 attempts
succeeded". The end of a single attempt gives none. When you stop the last
attempts yourself, the task gives none.

### Who shows the notifications

One program shows a notification:

1. The [desktop app](desktop.md#notifications), while it runs.
2. Else the daemon, on the desktop of the computer that it runs on.
3. Else your terminal, while it is attached to the agent. No terminal is
   attached to a task, so a terminal does not show the end of a task.

To see which program does it now, run `sandpit doctor`. The line
`notifications` tells it, and what to do when no desktop shows them.

### Notifications of the daemon on Linux

The daemon uses the notification server of your desktop, on the D-Bus
session bus. You do not need `notify-send`. The daemon finds the session
bus with its variable `DBUS_SESSION_BUS_ADDRESS`, or with the socket `bus`
in `XDG_RUNTIME_DIR` or `/run/user/<uid>`.

A server with no desktop shows no notifications. Use a terminal, a
[notify hook](#run-a-program-for-each-notification) or an
[event sink](event-sinks.md) there.

### Notifications of the daemon on macOS

macOS shows notifications only for an app with a bundle. The daemon is not
such an app, so use one of these two:

- Start the desktop app.
- Install `terminal-notifier`. The daemon then uses it:

  ```console
  $ brew install terminal-notifier
  ```

  When macOS asks if `terminal-notifier` can show notifications, select
  **Allow**.

The daemon looks for the program only in `/opt/homebrew/bin`,
`/usr/local/bin` and `/opt/local/bin`.

### Notifications in the terminal

When no desktop shows a notification, the terminals that are attached to
the agent show it. The CLI writes the sequence that your terminal knows:
OSC 9, OSC 777 or OSC 99. For other terminals it adds the bell. In tmux,
set the option `allow-passthrough` to `on`. With no such option, tmux
marks only the window.

Many agents send such a sequence themselves. The CLI holds it for 5
seconds, or for as long as the agent waits for you. When Sandpit tells you
the same thing, or when the agent goes on, the CLI drops the sequence. Else
it sends the text to your terminal, with the name of the sandbox before it
and with no control characters.

When you attach again, the terminal gets the last output of the agent one
more time. The CLI drops the old sequences in this output.

### Select the events and the places

Use the key `notifications` in
[`settings.yaml`](configuration.md#the-settings-file):

```yaml
notifications:
  # auto or off.
  desktop: auto
  # auto, on or off. With auto, a terminal shows a notification only when
  # no desktop shows it.
  terminal: auto
  events: [waiting-permission, waiting-input, finished, failed, approval]
```

In the desktop app, go to **Settings** > **Notifications** to change these
keys.

To turn all notifications off, set `events: []`. A change with `sandpit
settings set` has an effect at once. After a change of the file, run
`sandpit daemon reload`. See
[The settings file](configuration.md#the-settings-file).

### Run a program for each notification

The key `hooks.notify` has programs that the daemon runs for each
notification, for example to send it to your phone:

```yaml
hooks:
  notify:
    - /home/me/.config/sandpit/hooks/notify.sh
```

```sh
#!/bin/sh
# SANDPIT_TITLE is a text of Sandpit. SANDPIT_MESSAGE can be a text of the
# agent.
exec curl --silent --data-binary "$SANDPIT_TITLE" https://ntfy.example.com/my-agents
```

See [Lifecycle hooks](configuration.md#lifecycle-hooks) for the variables
and the rules. A program that listens to the API gets the same data: see
the events `agent.state` and `notification` in [Events](api.md#events).

## How Sandpit finds the state

Sandpit uses the best source that an agent has. This is the sequence, with
the best source first:

1. **Hooks** (`hook`). Many agents run a command when their state changes.
   Sandpit adds its own command to these hooks. The hooks of you and of
   your project also run.
2. **The terminal output** (`terminal`). Some agents tell their state with
   the Program Status Protocol (OSC 7501). Other agents write a
   notification sequence (OSC 9, OSC 777, OSC 99) or the bell. Sandpit
   reads the text to find what the agent wants. When the text does not
   tell it, the state is a guess.
3. **The process** (`process`). The end of the agent program gives
   `finished` or `failed`. For the `shell` agent, Sandpit follows the
   commands that run in the shell. The end of a command that ran for more
   than 10 seconds gives `finished`.
4. **The output goes on or stops** (`output`). An agent with no output for
   30 seconds is probably idle. An agent with hooks gets 3 minutes. This is
   always a guess.

An agent with hooks can also tell its state in the terminal output. Sandpit
uses that state when no hook tells more in 2 seconds. For example, Codex
tells an error only there.

These are the agents with hooks, and the file in the sandbox that Sandpit
writes:

| Agent | File |
| --- | --- |
| Claude Code | `/etc/claude-code/managed-settings.d/sandpit-agent-state.json` |
| Codex | `/etc/codex/hooks.json` (only its own entries) |
| Gemini CLI | `/etc/gemini-cli/settings.json` (only its own entries) |
| GitHub Copilot CLI | `/etc/github-copilot/policy.d/sandpit-agent-state.json` |
| OpenCode | `/etc/opencode/sandpit-agent-state.js`, a plug-in of its terminal interface, and `/etc/opencode/sandpit-agent-state.json` |
| Kiro | `~/.kiro/hooks/sandpit-agent-state.json` |
| Docker Agent | `~/.config/cagent/hooks.d/50-sandpit-agent-state.yaml` |
| Antigravity CLI, Cursor CLI, Factory Droid, Goose, Grok Build, Pi | None. The state comes from the terminal output, the process and the time with no output, so it is often a guess. |

Sandpit writes a file only when the program of the agent is in the
sandbox. It has no hook for an agent of an
[agent file](agents.md#your-own-agents). Such an agent can
[tell its state itself](#tell-the-state-from-your-own-agent). The files are in the sandbox, not in your workspace and not in
your home folder on the host. A hook command writes nothing and always
ends with exit code 0, so it does not change what the agent does.

For OpenCode, Sandpit sets the variable `OPENCODE_TUI_CONFIG` in the agent
session. When you set this variable yourself, Sandpit does not change it.
OpenCode then has no plug-in of Sandpit, and the state is a guess.

To remove the hooks, set `agent_hooks: false` in `settings.yaml` and
restart the sandbox. Sandpit then uses the other sources.

### Your own hooks

Your hooks and the hooks of Sandpit run at the same time, and Sandpit does
not know what your hooks answer:

- **Permission hooks.** Your hook can allow a tool call, so that the agent
  does not wait for you. Thus the state is `waits for permission?` first.
  The question mark goes away when the agent tells that it waits, or when
  its output stops for 2 seconds. When the output goes on, the state
  becomes `working?`. You get no notification before the state is sure.
- **Stop hooks.** Your hook can send the agent back to work. Thus Sandpit
  shows `finished` only when the output stops for 2.5 seconds after the
  agent told its end. When your hook needs more time and the agent shows
  nothing in this time, the state is `finished` too early. It goes back to
  `working?` when the output goes on.

### After your answer

When you press a key that can be an answer, the state becomes `working?`.
Many agents tell nothing when you do not allow a tool call: they stop and
wait for the next prompt. When the output stops for 5 seconds after your
answer to a permission request, the state is `idle?`. After an answer to a
question, the state goes back to `waits for input`, because the agent can
have one more question.

### An agent that runs one prompt

Some agents can run one prompt and then end. Examples are `claude -p`,
`codex exec`, `gemini -p`, `droid exec` and `goose run`. Such an agent can work for a
long time with no output. After its answer, it can wait for a command that
still runs in the background. Thus its state stays `working` until its
program ends.

Sandpit finds this in the command of the agent session. It does not find it
for an agent that you start in a shell or in a script.

### Commands in the background

Claude Code can finish its answer while one of its commands runs in the
background, for example a development server. The state is then `finished`,
and its message starts with "A command still runs in the background." When
a subagent still runs, the state stays `working`.

### Tell the state from your own agent

A program or a script in the agent session can tell its state itself. The
variable `SANDPIT_AGENT_STATE` has the path of the command:

```sh
"$SANDPIT_AGENT_STATE" working
if make test; then
  "$SANDPIT_AGENT_STATE" finished "The tests are good"
else
  "$SANDPIT_AGENT_STATE" failed "The tests failed"
fi
```

The states are `working`, `waiting-input`, `waiting-permission`,
`finished`, `failed` and `idle`. The message is optional. The command works
only in the agent session. In a shell, a wait ends when the shell shows its
prompt again.

## Security

The state and its message come from programs in the sandbox. A bad program
can tell a wrong state, so do not use the state for a security decision.

- The daemon accepts only the states of the table above.
- A message is one line with at most 200 characters, with no control
  characters and no invisible characters.
- The daemon and the guest agent limit the number of reports.
- The title of a notification is always a text of Sandpit, with the name of
  the sandbox or of the task.
- An event sink does not get the message, because it can have a part of
  your conversation with the agent.

## Problems

### sandpit ls shows no activity

There is no column `ACTIVITY` when Sandpit knows the state of no agent. The
column shows `-` for a sandbox that does not run, and for a sandbox that
started with an older version of Sandpit. Restart the sandbox:

```console
$ sandpit stop claude-api
$ sandpit start claude-api
```

### The state has a question mark

The agent has no hooks, or it tells nothing. Look for the reason:

- `agent_hooks` is `false` in `settings.yaml`.
- The agent is not in the table above.
- An organisation or an option of the agent turns its hooks off.
- The agent session started before you installed the agent in the sandbox.
  Restart the sandbox.

The helper log of the sandbox tells which files Sandpit wrote, for example
"wrote the hooks of claude". See
[Find the logs](troubleshooting.md#find-the-logs).

### A second Codex changes the state

The Codex programs of a sandbox can use one background server. The server
runs the hooks for all of them. When you start a second Codex with
`sandpit exec`, Sandpit cannot see which one made a report. Then the state
of the sandbox can be the state of the second Codex. Use one more sandbox
for the second Codex.

### I get no notification

1. Run `sandpit doctor` and read the line `notifications`.
2. Look at the settings of your desktop. A "do not disturb" mode hides the
   notifications.
3. Look at `notifications.events` in `settings.yaml`, or at **Settings** >
   **Notifications** in the desktop app.
4. In the desktop app, go to **Settings** > **App** and make sure that
   **Show notifications for approvals, alerts and agents** is selected.
