# The terminal dashboard

This page explains how to use `sandpit tui`, the dashboard in the terminal.
It tells you what each tab shows and which keys work. It also tells you how
to attach to a sandbox, set secrets, pull templates and correct problems.
For all the options of the command, see [sandpit tui](cli.md#sandpit-tui).

## Start the dashboard

1. Open a terminal.
2. Start the dashboard:

   ```console
   $ sandpit tui
   ```

3. To leave the dashboard, press `q`.

The dashboard needs a terminal for its input and its output. If you
redirect the input or the output, the command stops with exit code 125. It
also stops with exit code 125 when you give `--no-input`. In these two
cases, it sends no request to the daemon.

To show the details of one sandbox first, give its name or its ID:

```console
$ sandpit tui --sandbox claude-my-app
```

If the sandbox does not exist, the command stops with exit code 125.

The dashboard reads the CPU and memory use of the sandboxes every 2
seconds. To change this time, use `--refresh`. The minimum is 500ms:

```console
$ sandpit tui --refresh 5s
```

The key `e` opens a sandbox in VS Code or Cursor. To choose the editor,
use `--editor` with `code` (VS Code) or `cursor` (Cursor). With no
`--editor`, the dashboard uses VS Code if it is on this computer, else
Cursor:

```console
$ sandpit tui --editor cursor
```

## The parts of the screen

The screen has these parts, from the top to the bottom:

- The tab bar. It shows the tabs, the open details of a sandbox, the
  state of the event stream and the time of the last list. The state is
  `live`, or `reconnecting` after a stream error.
- The body of the tab.
- The info line. It shows the first of these items: the last error, the
  filter that you type, the last result or a summary of the tab.
- The help line. It shows the keys that work now. Press `?` to see all the
  keys.

The dashboard has seven tabs:

| Tab | What it shows |
| --- | --- |
| 1 Sandboxes | The sandboxes, their state and their use of CPU and memory. |
| 2 Approvals | The requests that wait for an answer. |
| 3 Network | The network log of all the sandboxes. |
| 4 Secrets | The names, the scopes and the kinds of the secrets. It never shows a value. |
| 5 Templates | The templates on the host, and the pulls that run. |
| 6 System | The information, the health, the disk use and the settings of the daemon. |
| 7 Tasks | The tasks, and the comparison of their attempts. |

On a narrow terminal, the tab bar first removes the time of the last list,
then the word `Sandpit`, then the state of the stream. If the tabs still do
not fit, the tab bar shows only the number of each tab that is not open.

## Keys in all tabs

| Key | What it does |
| --- | --- |
| `Tab`, `Shift-Tab`, `1` to `9` | Go to a tab. |
| `/` | Filter the rows. `Enter` keeps the filter, and `Esc` clears it. |
| `r` | Read the data again. |
| `?` | Show all the keys. |
| `Esc` | Close the details or the help. |
| `q`, `Ctrl-C` | Quit. |

In the tabs that have a list, these keys move the selection:

| Key | What it does |
| --- | --- |
| `Up`, `Down`, `k`, `j` | Select the previous or the next row. |
| `PgUp`, `PgDn` | Move one page. |
| `g`, `G`, `Home`, `End` | Go to the first or the last row. |

The filter is not case-sensitive. Each tab keeps its own filter.

When the dashboard asks a question, only `y`, `n`, `Esc` and `Ctrl-C`
work. Only `y` gives yes. `n` and `Esc` cancel, so a wrong key does
nothing.

## The Sandboxes tab

The Sandboxes tab shows the name, the agent, the state, the backend, the
CPU use, the memory use and the workspace of each sandbox. On a narrow
terminal, the dashboard removes the backend column first, then the memory
column.

The CPU use is a percentage of the CPUs of the sandbox. The dashboard
calculates it from two lists, so it shows `-` until the second list.

| Key | What it does |
| --- | --- |
| `Enter` | Show the details of the selected sandbox. |
| `a` | Attach to the agent session of the selected sandbox. |
| `t` | Open a login shell in the selected sandbox. |
| `e` | Open the selected sandbox in VS Code or Cursor, as `sandpit editor open` does. See [Open a sandbox in an editor](#open-a-sandbox-in-an-editor). |
| `s` | Start the selected sandbox. |
| `S` | Stop the selected sandbox. |
| `x` | Remove the selected sandbox. The dashboard asks first. `y` removes it with force. |

### The details of a sandbox

The details of a sandbox have four parts:

- Info: the settings and the state of the sandbox. The keys `a`, `t`, `s`
  and `S` work as in the Sandboxes tab.
- Network: the network log of the sandbox. The keys of the Network tab work
  here.
- Ports: the published ports of the sandbox.
- Checkpoints: the saved states of the sandbox. See
  [Use the checkpoints of a sandbox](#use-the-checkpoints-of-a-sandbox).

`Left` and `Right`, or `h` and `l`, go to the previous or the next part.
`Esc` closes the details.

### Attach to a sandbox

1. In the Sandboxes tab, select the sandbox.
2. Press `a` to attach to the agent session. To open a login shell, press
   `t`.
3. Use the session.
4. To go back to the dashboard, press `Ctrl-P Ctrl-Q`.

The session keeps running after you go back. If the sandbox is stopped,
the dashboard starts it first. A shell also ends when you exit it.

If an end signal, for example `SIGINT` or `SIGTERM`, stops an attach, the
dashboard also stops. The exit code of the command is the exit code of
that signal.

### Use the checkpoints of a sandbox

A checkpoint is a saved state of a sandbox. See
[Checkpoints and forks](checkpoints.md).

1. In the Sandboxes tab, select the sandbox and press `Enter`.
2. Press `Left` one time to go to the Checkpoints part. It lists the
   checkpoints, the newest first.

| Key | What it does |
| --- | --- |
| `n` | Make a checkpoint. |
| `Enter` | Restore the selected checkpoint. The dashboard tells what changes and asks first. |
| `f` | Make a fork from the selected checkpoint. The dashboard asks first. |
| `x` | Remove the selected checkpoint. The dashboard asks first. |

A restore first keeps the state of now in a new checkpoint. The info line
shows its ID. To compare checkpoints, to restore only one part of a
checkpoint, or to give a fork its own files, use the commands
`sandpit checkpoint` and `sandpit fork`.

### Open a sandbox in an editor

1. In the Sandboxes tab, select the sandbox.
2. Press `e`. The dashboard gives the terminal to `sandpit editor open`
   for a short time.
3. If the command asks to add the `Include` line to `~/.ssh/config`,
   answer the question.
4. If the command shows a warning or an error, or `~/.ssh/config` does
   not have the `Include` line, press `Enter` to go back to the
   dashboard.

The editor opens in a window of its own. See [Editors](editors.md).

## The Approvals tab

The Approvals tab shows the requests that wait for an answer.

| Key | What it does |
| --- | --- |
| `Enter`, `o` | Allow the selected request once. |
| `s` | Allow the request for its sandbox. |
| `A` | Allow the request always. The dashboard shows the warning and asks first. |
| `d` | Deny the request. |

These rules apply:

- You cannot allow an SSH signature or a browser request always from the
  dashboard.
- You cannot allow a kit request for its sandbox with `s`.
- Before you allow a kit request always, the dashboard shows at most 8
  lines about the permissions of the kit.
- The details of a browser request show the full URL, up to 2048
  characters.
- If the details of a request do not fit on the screen, the last line
  tells you to run `sandpit approvals`.

## The Network tab

The Network tab shows the network log of all the sandboxes. New records
show at the end.

| Key | What it does |
| --- | --- |
| `a` | Allow the host and port of the selected record for its sandbox. |
| `A` | Allow the host and port for all the sandboxes. |
| `d` | Deny the host and port for its sandbox. |
| `D` | Deny the host and port for all the sandboxes. |
| `f` | Stop or start the follow of new records. |
| `b` | Show only the blocked records, or all the records. |

Before the dashboard adds a rule, it shows the exact rule and asks. A rule
from a record has the exact host and port, and no wildcard. A DNS query, a
connection to a host port of a kit, an MCP call, a blocked secret, a
numeric name or the gateway name does not give a rule.

## The Secrets tab

The Secrets tab shows the name, the scope, the kind, the store, the time of
the last change and the hosts of each secret. The kind is `service`,
`custom` or `oauth`. Under the list, the tab shows the details of the
selected secret. The dashboard never shows the value of a secret.

| Key | What it does |
| --- | --- |
| `n` | Set a new secret. A form asks for the name, the scope and the value. |
| `Enter`, `s` | Set the value of the selected secret. A form asks for the value. |
| `x` | Remove the selected secret. The dashboard asks first. |

### Set a secret

1. In the Secrets tab, press `n`.
2. Type the name of the secret, for example `anthropic`. Press `Enter`.
3. Type the scope: `global` for all the sandboxes, or the name of one
   sandbox. Press `Enter`.
4. Paste or type the value. Press `Enter` to send it.

The name must be a credential service or a custom secret that exists. To
list the services, run `sandpit services`. To make a custom secret, use
`sandpit secret set-custom`.

In the form, these keys work:

| Key | What it does |
| --- | --- |
| `Enter` | Go to the next field. In the last field, send the form. |
| `Tab`, `Down` | Go to the next field. |
| `Shift-Tab`, `Up` | Go to the previous field. |
| `Backspace` | Erase the last character. |
| `Ctrl-U` | Clear the field. |
| `Esc` | Close the form and send nothing. |

While a form is open, all the keys go to the form. Only `Ctrl-C` quits the
dashboard.

The value field shows one mask character for each character of the value.
The mask character is `•`, or `*` with `TERM=dumb`. The value field accepts
at most 64 KiB. The name and the scope each accept at most 128 bytes.

A running agent reads its placeholders when it starts. If you set a
service for one sandbox, and the sandbox did not have that service before,
restart the agent.

A secret from a credential helper takes no value. If you press `Enter` on
such a secret, the info line shows the `sandpit secret set` command that
changes the helper.

To set or remove a secret, the token of the dashboard must have the
`admin` scope. See [API scopes](api-scopes.md).

## The Templates tab

The Templates tab shows the reference, the ID, the agent, the size, the
time of the pull and the use of each template. Under the list, the tab
shows the details of the selected template, for example its digest and its
labels.

| Key | What it does |
| --- | --- |
| `p` | Pull a template. A form asks for the image reference. |
| `x` | Remove the selected template. The dashboard asks first. |

### Pull a template

1. In the Templates tab, press `p`.
2. Type the image reference, for example `ghcr.io/itbm-labs/sandpit/base:1`.
3. Press `Enter`.

Above the list, the tab shows the progress of each pull. When the pull is
complete, the info line shows the reference, the digest and the size of the
template. At most 4 pulls can run at the same time from one dashboard. The
reference accepts at most 1024 bytes.

The tab also shows the template operations of other clients, for example a
`sandpit template pull` in a different terminal. The tab reads the list
again when an operation ends. The event stream can lose the end of an
operation, for example while the stream is down. So the tab also reads
these operations again after a new connection of the stream, and when you
press `r`.

You cannot remove a template that a sandbox uses. Remove those sandboxes
first.

To pull or remove a template, the token of the dashboard must have the
`run` scope. To pull from an `oci-layout:` or `docker-archive:` path on the
host of the daemon, the token must have the `admin` scope.

## The System tab

The System tab reads the daemon when the dashboard starts, and when you
press `r`. The info line shows the time of the last read. `Up` and `Down`,
or `k` and `j`, scroll the text.

The tab has these sections:

- Daemon: the health, the version, the operating system, the process, the
  API address, the access of the dashboard and the number of sandboxes.
- Backends: the default backend, and the state of each backend.
- Policy and services: the preset, the approvals, the organisation policy,
  the secret store, the registry mirror, the MCP gateway, the SSH agent
  and the kit spec.
- Paths: the paths that the daemon uses, for example its socket.
- Disk use: the disk space of the templates, of each sandbox, of its
  checkpoints and of the registry mirror, and the total.
- Settings: the settings file, the default backend, CPUs, memory and disk,
  the MCP gateway, the base image of the templates and the agent images.

If a part of the read fails, the tab shows the error in that section. The
other sections still show their data.

## The Tasks tab

The Tasks tab lists the tasks of `sandpit task run`, the newest first. Below
the list, it compares the attempts of the selected task: the agent, the
sandbox, the state, the time of the agent, the commits, the files, the lines,
the result of the check and the branch. See
[Parallel agents](parallel-agents.md).

| Key | What it does |
| --- | --- |
| `Enter` | Opens the task. |
| `s` | Stops all the attempts of the task that did not end, after a question. |
| `x` | Removes the task, its results and its sandboxes, after a question. |

In an open task, select an attempt with `Up` and `Down`. The lower part shows
its error, its warnings and its commits. It also shows the commands for its
log and its patch. These keys work:

| Key | What it does |
| --- | --- |
| `p` | Makes the branch `sandpit/<sandbox name>` from the result of the attempt, after a question. |
| `s` | Stops the attempt, after a question. |
| `x` | Removes the task, after a question. |
| `Esc` | Goes back to the list. |

The tab reads the tasks again at each refresh while an attempt runs. To start
a task, use the command `sandpit task run`.

## Colours and terminals

To show the dashboard with no colours, do one of these steps:

- Set `NO_COLOR` to a value that is not empty.
- Set `TERM=dumb`.

With these settings, the dashboard sends no colour sequence at all.
`TERM=dumb` also gives ASCII borders and rules.

## Live updates and limits

The events of the daemon update the dashboard live. These limits apply:

- The events reach the tabs at most 10 times a second.
- Each list keeps at most 1000 rows.
- The dashboard keeps at most 1000 waiting events. When it drops events,
  it lists the sandboxes again.

After a stream error, the dashboard connects again after 1 second, then 2
seconds, up to 30 seconds. It asks for the events that it did not get.
Each connection, also the first one, lists the sandboxes again.

## Security

The dashboard shows text from sandboxes, from templates and from the
daemon. It escapes control characters, bidirectional controls and bad
UTF-8 in this text. So, a sandbox cannot change the terminal or hide
text.

The dashboard does not keep the value of a secret:

- The form shows only mask characters.
- The dashboard overwrites the value in its form when you send the form or
  close it.
- The dashboard does not write the value in an error, an event or the info
  line.

The request to the daemon makes more copies of the value. The dashboard
cannot overwrite these copies. They stay in the memory of the process
until the Go runtime uses that memory again.

The dashboard uses the same daemon connection and the same token as the
other `sandpit` commands. With a token that has the `read` scope, all the
tabs show their data. The actions then fail with an error on the info
line.

## Correct problems

### The command stops with "sandpit tui needs a terminal"

The input or the output of the command is not a terminal. Run `sandpit
tui` in a terminal, and do not redirect its input or its output. For
scripts, use `sandpit ls`, `sandpit approvals` and `sandpit policy log`.

### The tab bar shows only numbers

The terminal is too narrow for the names of the tabs. Make the terminal
wider. The numbers still work as keys.

### A key does nothing

Look at the help line. A form or a question can be open. Press `Esc` to
close it.

### A secret does not get its value

Look at the info line. It shows the error from the daemon. If the error
tells you that the token has no permission, use a token with the `admin`
scope.

### A template cannot be removed

A sandbox uses the template. Remove the sandboxes that use it, then remove
the template.
