# The terminal dashboard

This page explains how to use `sandpit tui`, the dashboard in the terminal.
It tells you what each tab shows and which keys work. It also tells you how
to create a sandbox, attach to it, apply its changes, publish its ports, set
secrets, pull templates and correct problems.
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

The key `e` opens a sandbox in VS Code, Cursor, Zed or a similar editor. To
choose the editor, use `--editor` with a name of the table in
[Before you start](editors.md#before-you-start). With no `--editor`, the
dashboard uses the first editor of the table that is on this computer:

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
  filter that you type, the last result or a summary of the tab. An alert
  about the disk or the memory, for example `host-disk`, also shows here. The
  terminal can cut its end. For the next steps, see
  [The disk of the host is full](troubleshooting.md#the-disk-of-the-host-is-full)
  and [A sandbox stops at its memory limit](troubleshooting.md#a-sandbox-stops-at-its-memory-limit).
- The help line. It shows the keys that work now. On a narrow screen, it
  leaves out some keys and shows `…` in their place. Press `?` to see all the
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

The Sandboxes tab shows the name, the agent, the state, the activity, the
backend, the CPU use, the memory use and the workspace of each sandbox. On
a narrow terminal, the dashboard removes the backend column first, then
the memory column.

The activity is what the agent does now, for example `working (40s)` or
`waits for input (3m)`. A question mark, as in `idle?`, tells that Sandpit
guesses the state. See [Agent status and notifications](agent-status.md).

The agents that wait for you are at the top of the list, with the longest
wait first. The info line shows their number. The other sandboxes are in
the sequence of their names.

The CPU use is a percentage of the CPUs of the sandbox. The dashboard
calculates it from two lists, so it shows `-` until the second list.

When the selected sandbox stopped with an error or at a limit, the info line
tells why.

| Key | What it does |
| --- | --- |
| `n` | Create a sandbox. See [Create a sandbox](#create-a-sandbox). |
| `C` | Cancel the create that runs. |
| `Enter` | Show the details of the selected sandbox. |
| `a` | Attach to the agent session of the selected sandbox. |
| `c` | Attach too, but an agent that does not run goes on with its last conversation. See [Continue the last conversation](agents.md#continue-the-last-conversation). |
| `t` | Open a login shell in the selected sandbox. |
| `e` | Open the selected sandbox in an editor, as `sandpit editor open` does. See [Open a sandbox in an editor](#open-a-sandbox-in-an-editor). |
| `s` | Start the selected sandbox. |
| `S` | Stop the selected sandbox. |
| `x` | Remove the selected sandbox. The dashboard asks first. `y` removes it with force. The question gives the work that is lost: changes that you did not apply, and commits and files that only a clone has. |
| `u` | Show the tokens and the estimated cost of the agents. See [The usage of the agents](#the-usage-of-the-agents). |

### Create a sandbox

1. In the Sandboxes tab, press `n`.
2. Fill in the fields of the form. Press `Enter` to go to the next field.
3. In the last field, press `Enter` to create the sandbox.
4. When the dashboard asks if it attaches to the sandbox, press `y` or `n`.

The form has these fields:

| Field | What to type |
| --- | --- |
| Agent | The name of an agent. `Left` and `Right` select one. |
| Folder | The folder that the agent works in. The form starts with the folder in which you started the dashboard. With a remote daemon, type an absolute path on the server, or leave the field empty for a sandbox with no folder. |
| Mode | `direct`, `clone`, `review` or `mountless`. `Left` and `Right` select one. With `mountless`, the dashboard does not use the folder. See [Workspace](concepts.md#workspace). |
| Name | The name of the sandbox. Leave it empty for a name from the agent and the folder. |
| Template | An image reference. Leave it empty for the template of the agent. |

The dashboard does the same checks as `sandpit run`, and the new sandbox has
the same defaults. For the other options, for example mounts and kits, use
`sandpit run` or `sandpit create`.

Above the list, the tab shows the progress of the create. You can use the
dashboard while it runs. The dashboard creates one sandbox at a time. If you
type something or look at another tab at the end of the create, the
dashboard does not ask. The info line then shows the result.

- If the agent has a sandbox for the folder already, the dashboard creates no
  second sandbox. It offers to attach to the first one.
- If the create fails, the form opens again with your answers and the error.
- To cancel the create, press `C`. The daemon then removes the new sandbox.
- If you quit the dashboard, the daemon continues the create.

### The details of a sandbox

The details of a sandbox have these parts:

- Info: the settings and the state of the sandbox. The keys `a`, `c`,
  `t`, `s`, `S` and `u` work as in the Sandboxes tab.
- Network: the network log of the sandbox. The keys of the Network tab work
  here.
- Ports: the published ports of the sandbox. See
  [Publish a port](#publish-a-port).
- Checkpoints: the saved states of the sandbox. See
  [Use the checkpoints of a sandbox](#use-the-checkpoints-of-a-sandbox).
- Changes: the changes of a sandbox in review mode. See
  [Examine and apply changes](#examine-and-apply-changes).
- MCP: the MCP servers of the sandbox. See
  [Look at the MCP servers](#look-at-the-mcp-servers).

`Left` and `Right`, or `h` and `l`, go to the previous or the next part.
`Esc` closes the details.

### The usage of the agents

The key `u` shows the same table as `sandpit usage`. In the Sandboxes tab,
it shows all the sandboxes. In the Info part of the details, it shows only
that sandbox. The text below the table tells which numbers are missing. See
[Tokens, cost and budgets](usage.md).

| Key | What it does |
| --- | --- |
| `b` | Change the group: sandbox, model or day. |
| `p` | Change the time: 30 days, all days, 24 hours or 7 days. |
| `Esc` | Close the usage. |

### Attach to a sandbox

1. In the Sandboxes tab, select the sandbox.
2. Press `a` to attach to the agent session. If the agent ended and you
   want its last conversation, press `c`. To open a login shell, press `t`.
3. Use the session.
4. To go back to the dashboard, press `Ctrl-P Ctrl-Q`. To use other keys,
   change [`detach_keys`](configuration.md#keys).

The session keeps running after you go back. If the sandbox is stopped,
the dashboard starts it first. A shell also ends when you exit it.

If an end signal, for example `SIGINT` or `SIGTERM`, stops an attach, the
dashboard also stops. The exit code of the command is the exit code of
that signal.

### Use the checkpoints of a sandbox

A checkpoint is a saved state of a sandbox. See
[Checkpoints and forks](checkpoints.md).

1. In the Sandboxes tab, select the sandbox and press `Enter`.
2. Press `Right` three times to go to the Checkpoints part. It lists the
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

### Publish a port

1. In the details of the sandbox, go to the Ports part.
2. Press `p`.
3. Type the host port and the guest port, for example `8080:3000`.
   With only the guest port, the daemon selects a free host port. It uses the
   same number when that port is free.
4. Press `Enter`.

The host port listens on `127.0.0.1`, so only programs on the computer of
the daemon can connect. To use another address, put it first, for example
`192.168.1.5:8080:3000`. The dashboard then tells you that other computers
can connect, and asks first.

To remove a published port, select it and press `x`. The dashboard asks
first.

### Examine and apply changes

The Changes part lists the changes of a sandbox in
[review mode](quickstart.md#review-the-changes-before-they-reach-your-files). The column `NOTE` shows a mark for a
change that needs your attention:

| Mark | What it means |
| --- | --- |
| `conflict` | The file on the host also changed. |
| `refused` | Sandpit never applies this change. |
| `check` | The change can run code on the host, or it needs a check for another reason. |

Under the list, the part tells the reason for the selected change.

| Key | What it does |
| --- | --- |
| `Enter` | Show the patch of the selected change. |
| `Space` | Select the change for `a` and `d`, or cancel the selection. |
| `*` | Select all the changes, or none. |
| `a` | Apply the selected changes to the host. |
| `d` | Discard the selected changes. |

With no selection, `a` and `d` work on the change with the cursor. A folder
selects all the changes in it. The dashboard asks before it applies or
discards. For a conflict, the question names the file, and `y` writes over
the version of the host.

The dashboard applies only the changes that you saw. If a file changed after
the dashboard read the list, the daemon writes nothing. Press `r` to read the
list again.

In the patch, the keys that move the selection scroll the text. `Left` and
`Right` scroll to the side. The dashboard shows at most 20 000 lines or 2 MiB
of a patch. To see a longer patch, use `sandpit diff`.

For a sandbox in another mode, the part shows the command that gets or shows
its changes.

### Look at the MCP servers

The MCP part lists the MCP servers that the sandbox can use, with their
state, the number of their tools and their last result. Under the list, the
part shows the error of the selected server. When a server waits for an
approval or a login, the part shows the command. Copy it and run it in
another terminal, because the approval shows what the server can do.

To connect to the servers and check them, press `Enter`. This takes up to 30
seconds.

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
| `t` | Turn approvals on or off. The dashboard asks first. |

When approvals are off, the tab says so. No request comes then, and the
policy blocks each connection that no rule allows.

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
| `Enter` | Show or hide the details of the selected record: all its fields, the full reason, and the command that allows the group of the host. |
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
selected secret. When a secret does not work, `Problem` tells the cause and
what to do. The dashboard never shows the value of a secret.

| Key | What it does |
| --- | --- |
| `n` | Set a new secret. A form asks for the name, the scope and the value. |
| `Enter`, `s` | Set the value of the selected secret. A form asks for the value. |
| `x` | Remove the selected secret. The dashboard asks first. |

### Set a secret

1. In the Secrets tab, press `n`.
2. Type the name of the secret, for example `anthropic`. Press `Enter`.
3. Type the scope: `global` for all the sandboxes, the name of one
   sandbox, or `account_NAME` for an
   [account](credentials.md#accounts). Press `Enter`.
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
2. Type the image reference, for example `registry.example.com/team/tools:2`,
   or the name of a [base template](templates.md#base-templates), for example
   `full`.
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
- Agents: each agent that a new sandbox can use, its source, and what the
  first sandbox does for its template. The source is `built-in`,
  `agent file` for an [agent of your own](agents.md#your-own-agents), or
  `changed` for a built-in agent that an agent file changes. If an agent
  file is not valid, the line tells the first errors.
- Disk use: the disk space of the templates, of each sandbox, of its
  checkpoints, of the package caches, of the logs and results of the tasks,
  and of the registry mirror, and the total.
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

The dashboard shows the paths and the patches of the Changes part in the
same way. A path with special characters is in quotes, as in `sandpit diff`.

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
