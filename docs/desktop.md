# The desktop app

This page explains the Sandpit desktop app. It tells how to install and
start the app, and how the app starts the daemon. It also explains the
screens, the tray icon, the approvals, the notifications and the updates,
and how to correct problems.

The desktop app is a client of the daemon, as the CLI is. It uses only the
API of the daemon (see [api.md](api.md)). All that you do in the app, you
can also do with the CLI. The sandboxes keep running when you close the app.

![The Sandboxes screen of the desktop app](images/desktop/sandboxes.png)

## Install the app

The app needs the CLI and the daemon of the same version. The app is in the
code, but the releases have no desktop files yet. The project publishes them
when the app is ready. Until then, build the packages from the source with
`make desktop-deb`, `make desktop-rpm` or `make desktop-tarball` (see
[Build the desktop app](dev/building.md#build-the-desktop-app)). The steps
below are for the release packages.

### Linux

The app needs GTK 4 and WebKitGTK 6.0. Ubuntu 24.04 and Fedora 40 and
later have them. Ubuntu 22.04 and Red Hat Enterprise Linux 9
do not have WebKitGTK 6.0, so the app does not work there. Use the CLI on
these systems.

To install the app from a package:

1. Install the `sandpit` package of the release (see
   [install.md](install.md)).
2. Download the `sandpit-desktop` package of the same release for your
   system and architecture.
3. Install the package. On Debian and Ubuntu:

   ```console
   $ sudo apt install ./sandpit-desktop_<version>_amd64.deb
   ```

   On Fedora, give the path of the .rpm file:

   ```console
   $ sudo dnf install ./sandpit-desktop-<version>.rpm
   ```

The package needs the `sandpit` package of the same version, GTK 4 and
WebKitGTK 6.0. It installs these files:

| File | Content |
| --- | --- |
| `/usr/bin/sandpit-desktop` | The app. |
| `/usr/share/applications/io.github.itbm_labs.sandpit.desktop.desktop` | The entry of the app in the menu of your desktop. |
| `/usr/share/metainfo/io.github.itbm_labs.sandpit.desktop.metainfo.xml` | The description of the app for software centres. |
| `/usr/share/icons/hicolor/*/apps/io.github.itbm_labs.sandpit.desktop.*` | The icons of the app. |

To install the app for your user only, use the tarball
`sandpit-desktop_<version>_linux_<arch>.tar.gz`:

1. Install the CLI and the daemon of the same release.
2. Extract the tarball:

   ```console
   $ tar -xzf sandpit-desktop_<version>_linux_amd64.tar.gz
   ```

3. Copy the app to a folder in your `PATH`:

   ```console
   $ install -m 0755 sandpit-desktop_<version>_linux_amd64/sandpit-desktop ~/.local/bin/
   ```

4. Copy the menu entry and the icons:

   ```console
   $ cp -r sandpit-desktop_<version>_linux_amd64/share/. ~/.local/share/
   ```

### macOS

The app needs macOS 13 or later. The disk image holds `Sandpit.app`. Each
type of Mac has its own disk image:

- `Sandpit_<version>_darwin_arm64.dmg` is for a Mac with Apple silicon.
- `Sandpit_<version>_darwin_amd64.dmg` is for an Intel Mac.

The app bundle also holds the CLI, the daemon, the credential helpers and
the guest files of the vz backend. For the status of the vz backend on each
type of Mac, see [macOS](install.md#macos).

1. Open the disk image of your Mac.
2. Drag `Sandpit.app` to the Applications folder.
3. Start Sandpit from the Applications folder.

### Windows

The MSI installer of Sandpit installs the app with the CLI and the daemon.
The app needs the Microsoft Edge WebView2 Runtime. See
[install.md](install.md) for the installer and its features.

## Start the app for the first time

Start Sandpit from the menu of your desktop, or run `sandpit-desktop`.

The app connects to the daemon of your user. It uses the same socket as
the CLI. To connect to another socket on this computer, start the app with
the `--host` option, as with `sandpit --host`.

The app connects only to the local daemon of your user. It refuses a
remote daemon: a `--host` value or a `SANDPIT_HOST` value that starts with
`ssh://`, `tcp://`, `https://` or `http://`, or that is the name of a saved
host of [`sandpit host`](cli.md#sandpit-host). The app then stops with exit
code 2 and tells which value to change. The name `local` selects the local
daemon, as in the CLI. To use a remote daemon, use the CLI with `--host`.
Programs on other computers can still use the daemon of this computer.
See [Remote access](#remote-access).

The app starts the daemon when the daemon does not run. It uses the
service manager when the service is installed. Else it starts `sandpitd`
as a background process. The app does this one time, at its own start. It
does not start a daemon again that you stopped. It also does not start a
daemon when `--host` or `SANDPIT_HOST` selects another socket.

When the daemon does not run, the screens show this. To start the daemon,
select **Start the daemon**. When the start fails, the screen shows the
reason and the next step.

To stop the automatic start of the daemon:

1. Go to **Settings** > **App**.
2. Clear **Start the daemon when the app starts**.
3. Select **Save**.

When you start the app again while it runs, the app that runs shows its
main window. The second start does nothing more.

### Make the first sandbox

While you have no sandboxes, the **Sandboxes** screen shows a guide with
four steps:

1. **Check this computer**: the app runs the checks of `sandpit doctor`,
   and shows the problems with their solutions. Correct each problem that
   has the mark **Failed**.
2. **Select an agent**: each card shows if the agent is ready (see
   [Agents that need a first download](#agents-that-need-a-first-download)).
3. **Sign in**: sign in to the account of the agent, or set an API key.
   Sandpit keeps the secret on your computer. The sandbox gets only a
   placeholder. You can skip this step.
4. **Select a folder**: select the folder of your project and the
   workspace mode. Then select **Create the sandbox**.

![The guide to the first sandbox](images/desktop/setup.png)

The app then shows the progress (see
[The progress of a new sandbox](#the-progress-of-a-new-sandbox)).

## Start the daemon at login

The daemon can start each time you log in. To set this up:

1. Go to **Settings** > **Daemon**.
2. Under **Start at login**, select **Install the service**.

In a terminal, `sandpit daemon install` does the same. Both install a
per-user service:

| System | Service |
| --- | --- |
| Linux | The systemd user unit `sandpitd.service`. |
| macOS | The launchd agent `io.github.itbm-labs.sandpit.sandpitd` in `~/Library/LaunchAgents`. |
| Windows | The start-up entry "Sandpit Daemon" in the Run key of your user. |

On macOS, `Sandpit.app` must be in the Applications folder before you
install the service. macOS runs an app that you open in the disk image or in
the Downloads folder from a temporary folder. The daemon would then not start
at the next login, so Sandpit refuses to install the service.

A computer with no per-user service manager, for example a container, has
no service. The app then starts the daemon as a process, and the daemon
does not start at login.

When you stop the daemon, the sandboxes keep running. The app cannot
control them until the daemon runs again.

## The screens

The bar on the left side of the window opens the screens. The bottom of the
bar shows the state and the version of the daemon. In a window narrower
than 1000 pixels, the bar shows only the icons of the screens. A table with
little room leaves out the columns with the least value, and keeps the
buttons of each row in view. To see all columns, make the window wider. A
long name of a sandbox or a secret goes on more lines.

The app has a light and a dark theme, and follows the theme of your
desktop. To select a theme, open **Settings** > **App**.

### Sandboxes

The **Sandboxes** screen lists all sandboxes, with their agent, workspace,
backend, state and resource use. For a running sandbox, the state also
tells what the agent does and for how long, for example **Waits for
permission** 3 min (see [Agent status and notifications](agent-status.md)).
Point to it to see the message of the agent. The number beside
**Sandboxes** in the bar on the left side is the number of the agents that
wait for you. Each row has buttons to open a terminal,
to start or stop the sandbox, and a **More** menu. The menu opens the
workspace folder, opens the sandbox in an editor (see
[Open a sandbox in an editor](#open-a-sandbox-in-an-editor)), or removes
the sandbox. While the app cannot reach the daemon, these actions are off.

To find a sandbox in a long list:

- Type a part of its name, agent, folder, backend or state in the filter
  above the list. With more words, a sandbox must have each word.
- Select a state next to the filter, for example **Running**. Select
  **Agent waits for you** to see only the sandboxes that need an answer.
- Select the title of a column to sort the list. Select it again to change
  the direction. With **State**, the agents that wait for you are first. The
  agent that waits for the longest time is at the top.

To start, stop or remove more than one sandbox:

1. Select the boxes of the sandboxes. The box in the title row selects all
   sandboxes that the list shows.
2. Select **Start**, **Stop** or **Remove** above the list. The number on
   the button is the number of the sandboxes that the action changes.
3. For **Remove**, read the names in the dialog, and select the button to
   remove them.

Before the app removes a sandbox, it asks. For a sandbox in clone mode, the
question gives the commits and the files that only the clone has: this work is
lost. For one sandbox with a Git worktree, select **Remove also the Git
worktree** to remove the worktree and its branch too. See
[Workspaces](workspaces.md#make-a-worktree-for-a-parallel-agent).

#### Make a sandbox

To make a sandbox:

1. Select **New sandbox**.
2. Select the agent. The list has the built-in agents and
   [your own agents](agents.md#your-own-agents). When an agent file is not
   valid, the dialog shows its errors. Each card shows the version of the
   agent that the sandbox gets. The line below the agents shows if you are
   signed in. If you are not, select **Sign in to** or **Set an API key**.
3. Select the workspace mode.
4. Type the workspace folder, or select it with **Select…**. A path can
   start with `~/`. **Recent** has the last 10 folders that you used.
5. Optional: type a name.
6. Optional: select a **Base template**: **Slim**, **Docker** or **Full**.
   Without a selection, the sandbox uses the one in the settings, which is
   **Docker** when you do not change it. See
   [Base templates](templates.md#base-templates).
7. Optional: select a backend.
8. Optional: select a screen size in **Display**. The sandbox then gets a
   virtual screen, which you see in the **Display** tab (see
   [The Display tab](#the-display-tab)). A display needs the base template
   **Full**, which is the default for a sandbox with a display. You cannot
   add or change the display after you make the sandbox.
9. Optional: open **Advanced**, and set the other options (see
   [The other options of a new sandbox](#the-other-options-of-a-new-sandbox)).
10. Select **Create**.

![The New sandbox dialog](images/desktop/new-sandbox.png)

See [workspaces.md](workspaces.md) for the workspace modes. The dialog
tells you when a folder does not fit, for example when Git cannot work in
the sandbox. When a value is not correct, **Create** goes to the field and
shows what to change. The daemon then checks all values again. The dialog
keeps your values after an error.

If a sandbox has the same agent, folder and mode, **Create** opens that
sandbox. To make another sandbox, type a name. The grey text in **Name**
shows the default name. When another sandbox has this name, Sandpit adds a
suffix to it.

#### The other options of a new sandbox

**Advanced** has the most used options of
[`sandpit create`](cli.md#sandpit-create). The title shows how many options
you changed. For the other options, for example `--account`, `--restart` and
`--idle-timeout`, use the command.

![The Advanced section of the New sandbox dialog](images/desktop/new-sandbox-advanced.png)

| Option | Meaning |
| --- | --- |
| **Template** | The image of the sandbox (see [templates.md](templates.md)). With a template, leave **Base template** at its default. |
| **Kits** | The kits of the sandbox, one on each line (see [kits.md](kits.md)). A sandbox with kits cannot have a template. |
| **CPUs**, **Memory**, **Disk** | The limits of the sandbox. The grey text shows the default of the settings. A size is, for example, `8g` or `512m`. |
| **Environment variables** | The variables of the agent, one `NAME=VALUE` on each line. The agent can read the values. For a key or a password, use a secret. |
| **Agent arguments** | The arguments for each start of the agent. |
| **Your own configuration of the agent** | Give the sandbox a read-only copy of your own instructions, skills and commands for the agent, or not. See [Share your configuration of an agent](agents.md#share-your-configuration-of-an-agent). |
| **More folders** | More folders of your computer that the sandbox gets. A new row is read-only. |
| **Shadow folders** | Paths in the workspace that get their own folder or file in the sandbox, for example `node_modules` or `.env*`. See [Shadow folders](workspaces.md#shadow-folders). |
| **New Git worktree branch** | Sandpit makes a Git worktree with this branch, and the sandbox uses it as its workspace. |
| **Package caches** | The package managers whose downloads the sandbox shares with other sandboxes. **Share the caches with** selects the sandboxes of this project or of all projects. Read [the risk](package-caches.md#the-risk) first. You cannot change the caches later. |
| **Network** | The policy of this computer, all hosts or no hosts. All hosts and no hosts add a rule for this sandbox before it starts. You can remove the rule on the **Settings** tab of the sandbox. |
| **Let the agent sign with SSH keys of this computer** | The sandbox can use the keys that you select. Sandpit asks you before each signature. |
| **Give the agent the MCP servers of Sandpit** | Clear the box to turn the MCP gateway off for this sandbox. |

The dialog shows only the options that the workspace mode has.

Open **Show the command for the terminal** to see the command that makes the
same sandbox in a terminal. **Copy** copies the command. With a choice in
**Network**, there are more commands: one makes the sandbox, one adds the
rule, and one starts the sandbox. When one of them fails, the next ones do not run.

#### Agents that need a first download

The card of each agent shows one of these marks:

| Mark | Meaning |
| --- | --- |
| **Ready** | The template of the agent is on this computer. A new sandbox starts in seconds. |
| **First build** | Sandpit builds the template before the first sandbox: it downloads the files of the agent, and adds them to the base image. This can take some minutes. |
| **First download** | Sandpit downloads an image before the first sandbox: the base image of the agent templates, or the template of the agent. Then it builds the template, if the agent needs this. |
| **Not available** | The settings of the daemon select a template that this version of Sandpit cannot build. |

You do not have to prepare an agent. After you select **Create**, the daemon
downloads and builds the template, and then makes the sandbox. See
[Agent templates on first use](templates.md#agent-templates-on-first-use).
For the size of the download and the free disk that the build needs, see
[The first run of an agent](install.md#the-first-run-of-an-agent).

#### The progress of a new sandbox

After you select **Create**, the app shows a page with the steps of the
work: the download, the build and the create. The page shows the size of
the download, and the last message of the daemon.

![The progress of a new sandbox](images/desktop/job.png)

- When the sandbox is ready, the page opens the terminal of the sandbox.
- You can open other screens. The work goes on. The **Sandboxes** screen
  shows the progress in a row of its table. A message in the corner of the
  window tells you when the sandbox is ready.
- **Cancel** stops the download or the build, and removes the new sandbox.
  It never removes a sandbox that existed before. Sandpit keeps the parts
  that it downloaded, so the next download is shorter.
- When the work fails, a message shows the error on each screen, and stays
  until you close it. Select **Show the job** to see the step that failed.
  Select **Try again** to start the work again.

When you quit the app, the daemon continues the work.

If the folder is your home folder, holds it, or has keys or logins, a
dialog tells you what the agent can read, and asks. If you select
**Cancel**, the app makes no sandbox. See
[Sensitive folders](workspaces.md#sensitive-folders).

#### Open a sandbox in an editor

**Open in an editor** in the **More** menu opens a sandbox in your editor.

VS Code, Cursor, VS Code Insiders, VSCodium and Windsurf open the sandbox
over SSH. The editor then runs its server and its extensions in the
sandbox, and it shows the files in the sandbox. This also works for a
sandbox with no folder on the host. The app does the same steps as
[`sandpit editor open`](cli.md#sandpit-editor-open):

1. It writes the SSH host entry and the host key of the sandbox to the SSH
   files of Sandpit. The host name is `NAME.sandpit`.
2. It adds the Include line of Sandpit to `~/.ssh/config`. A dialog asks
   you first. If you select **Cancel**, the file does not change, and the
   app shows the line to add. The editor finds the sandbox only after you
   add the line. The app does not change a `~/.ssh/config` that is a
   symbolic link.
3. It starts the sandbox if the sandbox is stopped.
4. It opens the working folder of the sandbox in the editor.

A note above the table shows the host name. The note also tells you when
the network policy of the sandbox does not allow the hosts from which the
editor downloads its server. Allow the hosts in the **Network** tab of the
sandbox, or run the command in the note.

The editor needs its SSH extension, for example Remote - SSH
(`ms-vscode-remote.remote-ssh`) for VS Code. See the table in
[Before you start](editors.md#before-you-start). The app does not check the
extension. `sandpit editor open NAME` shows a warning when the extension
is missing.

The other editors open the host folder of the sandbox. They cannot open a
sandbox with no host folder.

The app looks for an editor in `PATH`, and then in the usual install folders.
On macOS, install the editor in the Applications folder. IntelliJ IDEA and
GoLand also need their command, `idea` or `goland`, in `/usr/local/bin` or
`/opt/homebrew/bin`.

To open the host folder in all the editors:

1. Go to **Settings** > **App**.
2. Clear **Open the editor in the sandbox (SSH)**.
3. Select **Save**.

### A sandbox

Select the name of a sandbox to open its screen. The screen has these
tabs:

- **Terminal**: the session of the agent, and shells beside it (see
  [The Terminal tab](#the-terminal-tab)).
- **Overview**: the CPU, memory, disk and network use of the last
  minutes, the hosts that Sandpit denied, and the published ports.
  Select **Allow** beside a denied host to add a rule for this sandbox.
  Select **Open** beside a port to open the port in your browser. The app
  counts the bytes of a connection when the connection ends. The charts
  start when the app starts, and have a gap for the time that the daemon
  did not run. The tab also shows the tokens, the estimated cost and the
  budget of the sandbox. Select **All numbers** to open them on the
  [Usage](#usage) screen.
- **Display**: only for a sandbox with a display. The tab shows the
  screen of the sandbox, and sends your keyboard and mouse to it (see
  [The Display tab](#the-display-tab)).
- **Network**: the network decisions of the sandbox (see
  [The Network tab](#the-network-tab)).
- **Changes**: only for a sandbox in review mode. The tab shows the
  changes in the review copy of the workspace (see
  [The Changes tab](#the-changes-tab)).
- **Checkpoints**: the saved states of the sandbox (see
  [The Checkpoints tab](#the-checkpoints-tab)).
- **Logs**: the output of the agent and the log of the helper of the sandbox
  (see [The Logs tab](#the-logs-tab)).
- **Settings**: the details of the sandbox, its published ports, its
  rules, its secrets and its MCP servers (see
  [MCP servers in a sandbox](#mcp-servers-in-a-sandbox)). For a sandbox
  with kits, the tab also shows the kits, the kit phase, the kept data of
  an earlier sandbox and the permissions of the kits (see [Kits](#kits)).

When a sandbox does not work, the screen shows the reason above the tabs,
with a link to its logs.

![The Overview tab of a sandbox](images/desktop/overview.png)

![The Settings tab of a sandbox](images/desktop/sandbox-settings.png)

#### The Terminal tab

The tab has one terminal for the session of the agent. Select
**New shell** to open a shell beside it. A sandbox can have 8 shells in the
app. A shell keeps running when you open another screen. When you come
back, the tab connects to the shell again.

After the agent ends, **Connect again** starts it with a new conversation,
and **Continue the last conversation** starts it with the last one. For a
stopped sandbox, select **Start and continue the last conversation** (see
[Continue the last conversation](agents.md#continue-the-last-conversation)).

When a terminal loses its connection, the tab shows **(not connected)**. The
shell can still run. Select **Connect again** to go back to the same shell.
When the shell ended, the tab shows **(ended)**. Select **Start again** to
open a new one.

To end a shell, select the cross on its tab. The programs that run in the
shell end too. A program that you started with `nohup` or `setsid` keeps
running.

A right click in a terminal opens a menu. These keys also work in a
terminal:

| Linux and Windows | macOS | Action |
| --- | --- | --- |
| Ctrl+Shift+C | Cmd+C | Copy the selected text. |
| Ctrl+Shift+V | Cmd+V | Paste a text. |
| Ctrl+Shift+F | Cmd+F | Find a text in the output. |
| Ctrl++ or Ctrl+- | Cmd++ or Cmd+- | Make the text larger or smaller. |
| Ctrl+0 | Cmd+0 | Set the size of the text to its default. |
| Ctrl+Shift+M | Cmd+Shift+M | Move the focus out of the terminal. |

**Paste** in the menu shows the text in a dialog first, because the page of
the app cannot read your clipboard. The app removes the control characters
of each text that you paste, but keeps the tabs and the line ends.

![The terminal of a sandbox](images/desktop/terminal.png)

#### The Network tab

Each row is a connection of the sandbox, with the decision of Sandpit. A
row has one button: **Allow** for a host that Sandpit denies, and **Deny**
for a host that it allows. The button adds a rule for the host and port of
the row, for this sandbox or for all sandboxes. The rule applies to new
connections, and the row shows what Sandpit does now. A deny rule always
wins. To allow its host, remove the rule. The rules of the sandbox are on its
**Settings** tab, and the rules for all sandboxes are on the
**Network policy** screen.

A network rule does not change some rows. Such a row has no button:

- An MCP call. The row shows the server and the tool.
- A DNS query. Use the row of the connection to the host.
- A connection to a kit host port.
- A blocked secret.

A row of a connection of the MCP gateway to a remote server shows the host
with an **MCP** badge. A rule that denies this host also blocks the gateway.
Select **MCP gateway** in **Show** to see only the rows of the MCP gateway.

When the approvals are off, Sandpit denies an unknown host and does not ask
you. The tab then has the button **Turn on approvals** (see
[Approvals](#approvals)).

![The Network tab of a sandbox](images/desktop/network.png)

#### The Changes tab

The left side shows the changed files as a tree. The right side shows the
selected file with its line numbers. Select **Unified** or **Split** to
change the view.

To review the changes:

1. Select a file. Press J for the next file and K for the previous file.
2. Read the change. Select **Viewed** or press V to mark the file. The mark
   goes away when the sandbox changes the file again, and when you quit the
   app.
3. Select **Apply** to write the file to your workspace. Select **Discard**
   to remove the change from the review copy.

To apply or discard more files at the same time:

1. Select the boxes of the files in the tree, or press X. The box of a
   folder selects each file in it.
2. Select **Apply selected** or **Discard selected**.

You can apply a file only as a whole, not a part of it. The number on the
tab is the number of the changed files. It does not count a folder that
only holds other changes.

The app does not show the content of a binary file. For a long patch or a
long line, it shows the first part and a button for more. The app asks you
before it applies such a file, unless you made it show all of the lines. The
question names the files that you must look at, with the reason: for
example, a file that programs on your computer can run.

When a selected change is in conflict with the host, the question can merge
the text files, or replace the changes on the host. The list does not have
the Git data of the sandbox and the changes in ignored paths. A note tells how
many there are. See [Review mode](workspaces.md#review-mode).

The apply sends the digests of the files in the list, so it writes only the
content that the app showed. When the sandbox changed a file after the
list, the apply does not write the file. It also does not write a file that
the sandbox added to a selected folder after the list. Select **Refresh** to
load the list again.

Sandpit saves your workspace before each apply. After the apply, select
**Undo the apply** in the note to put the files of the workspace back. The
changes then wait for a review again. When you closed the note, use the
checkpoint with the reason **Before an apply** in the
[Checkpoints tab](#the-checkpoints-tab): restore only the workspace. When
Sandpit could not save the workspace, the note tells why, and there is no undo.

![The Changes tab of a sandbox in review mode](images/desktop/changes.png)

#### The Checkpoints tab

A [checkpoint](checkpoints.md) is a saved state of the sandbox: its disk and,
in direct and review mode, the files of the workspace. The tab lists the
checkpoints, the newest first. **Reason** tells who made a checkpoint:
**Yours** is a checkpoint that you made. Sandpit made the other ones, for
example before an apply or before a restore.

To make a checkpoint:

1. Select **New checkpoint**.
2. Optional: type a name.
3. Select what to save.
4. Select **Create**. The sandbox can run on.

To see what changed after a checkpoint, select **Compare**. The view has a
list for the workspace, for the disk and, in review mode, for the changes that
wait for a review. It shows the lines only for the workspace files, and the
permissions of a file when they changed. Press J for the next file and K for the
previous file. In **Compare with**, select another
checkpoint to compare the two.

To go back to a checkpoint:

1. Select **Restore**.
2. Select what to put back. In review mode, the default is only the disk.
3. Read what changes on your computer and in the sandbox.
4. Select **Restore**.

Sandpit saves the present state before the restore. Select **Undo the last
restore** to go back to it. This button shows while the restore is the last
entry of the list. Later, restore the checkpoint with the reason **Before a
restore**.

To make a second sandbox with the same disk, select **More** > **New sandbox
from this checkpoint**, or **New sandbox from now** for the present state. For
a sandbox in direct or review mode, select the workspace of the new sandbox:

- **A new Git worktree** has its own folder and a new branch of your
  repository.
- **A new folder** has a copy of the files and no Git repository.
- **The same folder** is the workspace of the first sandbox. In direct mode,
  the two agents can overwrite the changes of each other.

**More** > **Delete** removes a checkpoint. You cannot undo this.

While Sandpit makes or restores a checkpoint, a line shows the progress, and
**Cancel** stops the work. A restore that already changes the sandbox does not
stop: it runs to its end. See
[When something stops in the middle](checkpoints.md#when-something-stops-in-the-middle).

![The Checkpoints tab of a sandbox](images/desktop/checkpoints.png)

#### The Display tab

The **Display** tab shows the virtual screen of a sandbox. A sandbox has a
display only when you select a screen size in the **New sandbox** dialog,
or when you make it with `sandpit run --display` or
`sandpit create --display`. See [display.md](display.md) for the display,
the VNC server in the template, and the CLI.

![The Display tab of a sandbox](images/desktop/display.png)

The tab connects to the display when the sandbox runs and its VNC server
is ready. Then:

- Click the screen to give it the keyboard focus. The tab sends your keys,
  your mouse movements, your clicks and the mouse wheel to the sandbox.
- **Scale to fit** makes the screen fit the tab. Clear it to see the screen
  at its full size, with scroll bars.
- **Send Ctrl+Alt+Del** sends these keys to the sandbox. Your computer does
  not get them.
- **Disconnect** closes the connection. **Connect again** opens a new
  connection.
- The status line shows the state of the connection, the screen size and
  the name of the desktop.

The tab never shares a clipboard. Text that you copy on your computer does
not go to the sandbox, and text that you copy in the sandbox does not come
to your computer. To put text into the sandbox:

1. Click the window in the sandbox that must get the text.
2. Type or paste the text in **Copy text to the sandbox**.
3. Select **Type into the sandbox**.

The app types the text as key presses. It types at most 2000 characters at
a time. It types letters, digits, signs, tabs and line breaks. It leaves
out the other control characters. A program in the sandbox gets the text as if you
typed it.

The tab closes the connection when you go to another tab or screen. Each
open tab is one viewer of the display. A display has at most 4 viewers at
the same time, also from `sandpit display`. The app has at most 8 display
connections open at the same time.

The tab shows a note when the display does not work, for example when the
template has no VNC server. The note shows the error of the sandbox. The
sandbox tries again to start the display, and the tab connects when the
display is ready.

#### The Logs tab

The tab shows the last 1000 lines of `sandpit logs`. It also works after the
sandbox stopped or failed.

- Select **Agent** to see only the output of the agent. Select **Helper** to
  see only the log of the program that runs the sandbox. When a sandbox does
  not start, look at the lines of the helper.
- Type a text in the search field to see only the lines with this text.
- **Follow the new lines** reads the logs again each 2 seconds. Clear it to
  read a part of the output.
- **Copy** copies the lines that the tab shows. **Save** writes all lines to
  a file.

The output can have secrets, for example when a command prints a password.
Read the lines before you share them.

#### Pull requests

**Pull request…** at the top of the screen opens a pull request with the work
of the sandbox. It does the same as `sandpit pr`. The app must run on the
computer that has the repository.

1. Type the name of the new branch and of the base branch, or leave the
   fields empty to use the defaults. Select **Show the changes**. Sandpit
   makes the branch in your repository, and pushes nothing. It starts a
   stopped sandbox when this is necessary.
2. Read the commits, the files and the warnings. Correct the title and the
   text.
3. Select **Push and open…**. A native dialog shows the remote, the branch
   and the commit. For a fork, it also shows the repository that gets the pull
   request. Select **Push** to agree.

The app pushes only the commit that it showed, and only to the remote that it
showed. When the sandbox has other work now, or when a remote of the repository
has another URL, it pushes nothing. Select **Back**, and look at the changes
again.

When you close the dialog, a push that started goes on. A message then shows
its result.

The app opens the pull request with [`gh`](https://cli.github.com), when `gh`
is installed and has a login for the host. Else, it gives you the page for a
new pull request. For the rules of the push, see
[Open a pull request with the work of a sandbox](parallel-agents.md#open-a-pull-request-with-the-work-of-a-sandbox).

### Tasks

The **Tasks** screen gives one prompt to more than one sandbox at the same
time, and compares the results. See
[Parallel agents and pull requests](parallel-agents.md).

To start a task:

1. Select **New task**.
2. Select a folder of a Git repository, and type the work for the agents.
3. Select one or more agents, and type the number of attempts for each agent.
   A task has at most 16 attempts.
4. Optional: type a check command, for example `npm ci && npm test`, and
   select the time limit. **More options** has the mode, the name, and the
   CPUs and the memory of each sandbox.
5. Select **Start**.

The daemon runs the task, so you can close the window. The list shows the
state of each task. Select a task to compare its attempts: the state, the
result of the check, the time, the changes and the tokens. The tokens show
only when Sandpit counted some for the sandbox (see [Usage](#usage)).

![The comparison of the attempts of a task](images/desktop/task.png)

- **Changes** opens the changes of an attempt. Select another attempt in the
  list over the changes to see the difference between the two results.
- **Output** shows the output of the agent, also while it works. The page
  shows only the end of a long output. For all of it, use
  `sandpit task logs`.
- **Pick** takes the result of an attempt. **Make a branch…** makes a branch
  in your repository, and shows the command that merges it. **Open a pull
  request…** opens the dialog of [Pull requests](#pull-requests).
- **Stop all** stops the attempts that did not end. To stop only one, open
  **More** beside it.
- **Run again…** opens a new task with the same folder, work, agents, check, time
  limit, mode, CPUs and memory. It also keeps the option that the sandboxes run
  on after the end. A daemon of an older version does not tell the CPUs, the
  memory and this option. Then they have their default values. The other options
  of `sandpit task run`, for example the disk limit and the environment
  variables, are not in the new task.
- **Remove…** deletes the task, its results and its sandboxes. The branches
  stay.

A check that passes does not tell that the changes are correct: the agent can
change the tests. Read the changes before you merge or push them.

### History

The **History** screen shows the conversations that Sandpit kept from your
sandboxes, also after you removed the sandbox. See
[Conversation history](history.md).

To find a conversation, type a part of its title, its folder or its agent.
You can also select an agent next to the search field.

![The History screen](images/desktop/history.png)

Select the title of a conversation to read it. The page shows your messages
and the messages of the agent. The calls of the tools are closed. Select a
call to see its input and its result. Select **Show more** to see all of a
long text. The app can show the conversations of Claude Code and Codex. For
the other agents, you can export the files.

- **Copy** copies the conversation as Markdown.
- **Export** writes the conversation to a file: as Markdown, or as a tar
  archive with the original files of the agent.
- **Delete** removes the conversation from the history. To remove more than
  one, select the boxes in the list, and select **Delete** above the list.

To continue a conversation:

1. Select **Continue in a sandbox**, or **Continue** in the list.
2. Select where the agent continues:

   - **A new sandbox** makes a sandbox with the same agent in the same
     folder. When you have a sandbox for this agent and this folder already,
     give the new one a name.
   - **A sandbox that exists** copies the conversation to a sandbox with
     the same agent and with no kits. Sandpit starts the sandbox when it is
     stopped. You can also select the sandbox that the conversation is from.
     It still has the conversation, so Sandpit copies nothing.

3. Select **Continue**. The terminal of the sandbox opens with the
   conversation.

In these cases, the terminal does not open with the conversation:

- The sandbox runs already. The app does not stop its agent.
- The conversation is from this sandbox, and it is not the last one there.

The app then tells you how to open the conversation, for example with
`/resume`.

To set the limits of the history or to turn it off, go to **Settings** >
**History**. See [Settings and limits](history.md#settings-and-limits).

### Usage

The **Usage** screen shows the tokens and the estimated cost of the agents.
See [Tokens, cost and budgets](usage.md).

- Select a period: today, the last 7 days, the last 30 days or all time.
- The chart shows the tokens of each day. Point to a bar to see its number.
- **Details** has one line for each sandbox, agent, model or day.
- To see only one sandbox, select it at the top of the screen.

![The Usage screen](images/desktop/usage.png)

Sandpit has no built-in prices. When a model has no price, the screen tells
you how to add it. See [Prices](usage.md#prices).

**Budgets** shows the used part of the budget of each sandbox. To set a
budget:

1. Select **Set a budget** or **Change** beside the sandbox.
2. Type the largest number of tokens, for example `20M`, or the largest
   estimated cost.
3. Select when the budget starts again, and what happens when it is used up.
4. Select **Save**.

**No budget** removes the limit of this sandbox. **Use the settings** uses
the budget of `settings.yaml` again. See [Budgets](usage.md#budgets).

### Network policy

The **Network policy** screen shows the preset and the global rules. Use it
to change the preset and to add or remove rules. See
[network-policy.md](network-policy.md).

![The Network policy screen](images/desktop/policy.png)

A rule with the kind **Group** allows the hosts of
[groups for common tools](network-policy.md#groups-of-hosts). The app shows
these rules and can remove them. To add one, use
`sandpit policy allow group NAME`.

#### An organisation policy

Your organisation can install a signed policy on this computer. See
[org-policy.md](org-policy.md). When the daemon has an active
organisation policy, a banner at the top of the **Network policy** screen
shows these facts:

- The name and the serial number of the policy.
- The mode. In open mode, your rules also apply. In closed mode, a host
  needs an allow rule of the organisation.
- The preset that the policy sets, or the widest preset that it allows.
- The approval setting, when the policy turns approvals off.
- The number of locked rules and of decision hooks.
- The signing key and the end date.

The banner turns yellow when the policy ends in less than 7 days. Ask your
administrator for a new policy bundle before the end date.

The organisation policy changes the screen:

- A rule of the policy has the source **Organisation** and a padlock. You
  cannot change or remove a locked rule.
- A preset that the policy does not allow has a padlock and the reason.
  You cannot select it.
- **Test a URL** tells you when the organisation policy made the decision.
  You cannot change this decision with a rule.

When the policy is expired or not valid, the banner is red. It shows the
error of the daemon and the bundle folder. The daemon then refuses to make
or start a sandbox, and it blocks the network of the running sandboxes.
See [Fail closed](org-policy.md#fail-closed).

The daemon reads the bundle again within 30 seconds of a change. To read
it at once, select **Load the policy again** in the banner. The screen
also reads the policy again when the daemon sends a change event.

![The banner of an organisation policy](images/desktop/policy-org.png)

### Secrets, Templates and Settings

- **Secrets** lists the services, the custom secrets and the secrets of
  one sandbox, with their hosts. Use **Set key** to set the key of a
  service, **Add a custom secret** to give a key to one host, and
  **Remove** to remove a secret. For a custom secret with more than one
  host, or for a value in the query or the body, use
  `sandpit secret set-custom`. Use **Sign in** to log in to a service
  with OAuth, with the browser, manual or device method. The app never
  shows a secret value. The mark **Refused by the server** or **Helper
  failed** shows that a secret does not work, with the cause and what to do.
  See [credentials.md](credentials.md) and
  [OAuth logins](credentials.md#oauth-logins). Use **Use a helper** or
  **Use a credential helper** to get the value of a secret from a
  credential helper (see [Credential helpers](#credential-helpers)).
- **Templates** lists the templates and the saved templates. A row shows
  the name of a template first, and its registry under it. The button
  beside the name copies the full reference. Use **Add a template** to get
  a template (see [Add a template](#add-a-template)). Use **Build a
  template** to build a template from your Dockerfile, and **Remove** to
  remove a template. Use
  **Save a sandbox** to save a sandbox as a template. Sandpit stops a
  running sandbox for the save, then starts it again. You can leave out
  paths, and also save the workspace of a sandbox in mountless or clone
  mode. You can cancel a save or a build. See
  [templates.md](templates.md) and
  [Save a sandbox as a template](templates.md#save-a-sandbox-as-a-template).
- **Settings** has the settings of the daemon and of the app, the remote
  access of the daemon (see [Remote access](#remote-access)), the event
  sinks (see [Event sinks](#event-sinks)), the driver plug-ins (see
  [Plug-ins](#plug-ins)), the daemon log and the results of
  `sandpit doctor`.
  In **Defaults**, **Give the sandboxes a copy of my agent configuration**
  changes the setting `agent_config` (see
  [Share your configuration of an agent](agents.md#share-your-configuration-of-an-agent)).
  **History** has the limits of the [conversation history](history.md), and
  **Notifications** has the events that show a notification (see
  [Notifications](#notifications)). In **Daemon**, **Disk use** shows the
  size of the templates, the sandboxes, the checkpoints, the package caches,
  the volumes of kits and the history. Select **Clean up** beside the
  [package caches](package-caches.md) to remove some of them. At first, the
  caches that no sandbox has are selected.

![The Secrets screen](images/desktop/secrets.png)

![The Templates screen](images/desktop/templates.png)

### Add a template

The template of an agent is not in a registry. Sandpit builds it on your
computer. It does this before the first sandbox of the agent. To build the
template before you need it:

1. On the **Templates** screen, select **Add a template**.
2. In the row of the agent, select **Build**.

To download a template from a registry:

1. On the **Templates** screen, select **Add a template**.
2. Type the reference of the template, for example
   `ghcr.io/itbm-labs/sandpit/base:1`. For a
   [base template](templates.md#base-templates), you can type `slim`,
   `docker` or `full`.
3. Select **Pull**.

![The Add a template dialog](images/desktop/template-add.png)

The **Templates** screen shows the progress of each build and download.
You can cancel it.

### Credential helpers

A credential helper is a program on this computer that gives the value of
a secret, for example from a password manager. The secret store of Sandpit
keeps only a link: the name of the helper and the key of the value in the
helper. See [Credential helpers](credentials.md#credential-helpers).

To link a secret to a helper:

1. On the **Secrets** screen, select **Use a helper** in the row of the
   secret. To link a new custom secret, select **Use a credential helper**
   at the top of the screen.
2. Select the secret and the scope, if the dialog asks for them.
3. For a new custom secret, type its name, its host and its variables.
4. Select the helper.
5. Type the key of the value in the helper. To find a key, select **List
   the keys**. Then select a key in the list.
6. Optional: type a cache time in seconds.
7. Select **Use the helper**.

The row of the secret then shows **Helper** and the name of the helper.
The app never shows the key of a linked secret, and it never gets the
value.

- The daemon finds a helper `NAME` as the program
  `sandpit-credential-NAME` in the folders of the setting
  `credential_helpers.dirs`. The default folder is `<config>/helpers`,
  for example `~/.config/sandpit/helpers`.
- The daemon keeps a value from a helper in memory for the time of the
  setting `credential_helpers.cache_ttl`. The default is 5 minutes. The
  cache time of one secret is 0 or from 10 to 86400 seconds. 0 uses the
  setting.
- When you link a secret to a helper, the daemon removes the value that
  its store has for the secret. **Set key**, **Set** and
  **Change the value** are then off. To give the secret a value again,
  remove the secret first. The value in the helper stays.
- Your organisation can limit the helpers. The dialog shows only the
  helpers that the organisation policy allows. When the organisation
  policy is expired or not valid, the daemon allows no helper.

![The Secrets screen with a secret that gets its value from a helper](images/desktop/secrets-helper.png)

### Remote access

**Settings** > **Remote access** shows how programs on other computers can
use the daemon of this computer:

- **SSH** shows if the remote socket exists, and its path. A client
  connects to it with `--host ssh://USER@HOST`. The daemon setting
  `remote.ssh` turns it on or off.
- **TLS** shows the TLS listener: its address, its names, the SHA-256
  fingerprint of the client CA and the expiry of the server certificate.
  The daemon settings `remote.tls.listen` and `remote.tls.names` turn it
  on. See [configuration.md](configuration.md).
- **HTTP** shows if the HTTP listener runs, and its address. The listener is
  for a tunnel or a reverse proxy on this computer. The daemon setting
  `remote.http.listen` turns it on. See
  [Connect over HTTP](remote.md#connect-over-http).
- **API tokens** lists the tokens of the daemon, with their scope, expiry,
  last use and roots. The daemon keeps only a hash of each token, so the
  app cannot show a token value.

To revoke a token:

1. Select **Revoke** in the row of the token.
2. Read the question in the dialog.
3. Select **Revoke**.

The token stops at once. You cannot undo this.

The app does not make tokens or client certificates, so that no token
value and no private key goes into the app. To give access to another
computer, run one of these commands on this computer:

```console
$ sandpit token create NAME --scope SCOPE
$ sandpit system tls client create NAME --scope SCOPE
```

The first command shows the token value once. The second command writes a
bundle file with a client certificate and a token. See
[`sandpit token`](cli.md#sandpit-token) and
[`sandpit system tls client create`](cli.md#sandpit-system-tls-client-create).

### Event sinks

**Settings** > **Event sinks** lists the event sinks of the daemon. An
event sink gets a copy of the daemon events, for example a file, a syslog
server or a SIEM. The daemon setting `event_sinks` gives your sinks, and
the organisation policy can add more. See [event-sinks.md](event-sinks.md).

Each row shows the name, the type, the protocol and the format of a sink,
its state and the last error, the counts of the events, and the time of
the last delivery. The column with this time shows only in a window that is
wider than the default window. A sink of the organisation policy has the
mark **Organisation**. You cannot change or remove it in the settings.

The app cannot add or change a sink. Change the setting `event_sinks` in
the configuration file of the daemon.

An `otlp` or `http` sink can send credential headers, for example an
`Authorization` header. A sink of the organisation policy can also have a
credential. To set the credential of a sink:

1. Select **Set** in the row of the sink.
2. Type the name of the header. The first name is `Authorization`.
3. Type the value of the header, for example `Bearer <token>`.
4. To add one more header, select **Add a header**. A credential has at
   most 16 headers.
5. Select **Save the credential**.

The app sends the values to the daemon and then clears the fields. The
daemon keeps the values in its secret store. The app never gets a value
back, so it cannot show which headers a credential has. A new credential
replaces all headers of the old credential. The sink uses the new
credential at its next send.

To remove the credential of a sink, select **Remove** in its row. A
failing sink with HTTP status 401 or 403 in its error needs a new
credential.

The command
[`sandpit system sinks credential NAME`](cli.md#sandpit-system-sinks-credential)
does the same in a terminal. Its option `--remove` removes the credential.

![The Event sinks part of the settings](images/desktop/settings-sinks.png)

### Plug-ins

**Settings** > **Plug-ins** lists the driver plug-ins of the daemon. A
driver plug-in is a program that gives the daemon one more backend for
sandboxes. See [plugins.md](plugins.md).

Each row shows the backend name of a plug-in, its state and its error,
the path and the SHA-256 sum of its program, and its capabilities. The
column with the sum shows only in a window that is wider than the default
window. The command
[`sandpit system plugins`](cli.md#sandpit-system-plugins) shows the same
list.

The list is read-only. The setting `drivers.plugins` of the daemon adds a
plug-in with the SHA-256 sum of its program. The daemon starts the
plug-ins only when it starts. So a plug-in that failed starts again only
when the daemon starts again. Your organisation can turn the plug-ins off.

![The Plug-ins part of the settings](images/desktop/settings-plugins.png)

### Kits

The **Kits** screen shows the kits on this computer. A kit adds tools and
permissions to a sandbox. See [kits.md](kits.md). The screen has these
parts:

- **Kits**: the kits in the kit store, with their kind, capabilities,
  size and use. Use **Pull a kit** to pull a kit from a registry. Use
  **Build a kit** to build a kit from a folder with the CLI. Use
  **Remove** to remove a kit that no sandbox uses.
- **Grants**: the stored grants. A grant keeps your "Always" answer for a
  set of kits with their arguments. Use **Revoke** to remove a grant. The
  next sandbox with these kits then asks for an approval again.
- **Volumes**: the kit volumes, with their sandbox, path and use. Use
  **Remove** to remove a volume and its data. You cannot remove a volume
  that a running sandbox uses.
- **Host folders**: the folders on this computer that kits use
  (host-mount@1). Use **Remove** to remove a folder and its content.
- **Kit builds**: the last kit builds, with their output. Use **Cancel**
  to stop a build.

To see what a set of kits asks for:

1. Select **Inspect kits**, or select **Inspect** in the row of a kit.
2. Type one kit on each line: the workload kit first, then the mixin
   kits. Write the arguments of a kit after its reference, as
   `REF,NAME=VALUE`.
3. Select **Inspect**.

The inspection shows the kits, the new permissions that no grant covers,
the permission surface and the capabilities. It shows the names of the
kit arguments, but not their values. Clear the box of an optional
capability to turn it off. To store a grant for the shown permissions,
select **Store a grant**, then **Store the grant**.

The app shows the names, descriptions and paths of kits only as text.
It never loads the icon of a kit. A build argument or a kit argument can
be private, so an error never shows its value. The app forgets the
values of build arguments when the build starts. It keeps the values of
kit arguments only while the inspection shows.

![The Kits screen](images/desktop/kits.png)

### MCP servers

The **MCP servers** screen shows the MCP server definitions of the
daemon. The gateway of each sandbox connects to these servers for the
agents. The keys and the OAuth tokens of a server stay
on the host of the daemon. A sandbox never gets them.

Each row shows the name and the scope of a server, its address or its
program, its authentication and its state. The scope is **All
sandboxes** or the name of one sandbox. The state tells if the server
waits for an approval, if it is on or off, and if it needs a sign-in.

To add a remote server:

1. Select **Add a remote server**.
2. Type a name: 1 to 32 lower-case letters, digits and "-".
3. Select the scope.
4. Type the address of the server. The address must start with
   `https://`.
5. Select the transport: **Streamable HTTP**, or **SSE** for an older
   server.
6. Select the authentication: **None**, **A secret from the Secrets screen**
   or **OAuth login**.
7. For a secret, type the name of the secret and select how the gateway
   sends it.
8. Select **Add**.

The dialog takes the name of a secret, not its value. Set the value on
the **Secrets** screen. To add a server that runs a program, use
`sandpit mcp add` or an environment file (see
[environment-files.md](environment-files.md#mcp-servers)). The program
runs in a helper sandbox.

A definition from an environment file waits for your approval. The
gateway does not use it until you approve it. To approve a definition:

1. Select **Check and approve** in its row.
2. Read the definition. Check the address, the program, the secrets and
   the hosts of the helper sandbox.
3. Select **Approve**.

The dialog reads the definition from the daemon again when it opens. The
approval is for the definition that the dialog shows.

To sign in to a server with an OAuth login:

1. Select **Sign in** in the row of the server.
2. Select **Sign in with the browser** or **Copy the address from the
   browser**.
3. Select **Sign in**. The app asks before it opens the sign-in page.
4. Sign in on the page.
5. For the copy method, copy the full address from the address bar of
   the browser. Paste it in the dialog, then select **Send**.

The browser method needs the daemon on this computer. For a daemon on a
remote host, use the copy method. The app does not show the address that
you paste, and it clears the field before it sends the address.

The other buttons of a row:

- **Sign out** removes the login of the server from the host. It is
  also there when the tokens do not work any more.
- **Turn off** and **Turn on** change the server for all the sandboxes of
  its scope.
- **Details** shows the definition.
- **Remove** removes the definition. The secrets stay on the **Secrets**
  screen.

![The MCP servers screen](images/desktop/mcp-servers.png)

### MCP servers in a sandbox

The **Settings** tab of a sandbox shows the MCP servers of the sandbox.
The section shows the address of the gateway in the sandbox. For each
server, it shows the scope, the transport, the state, the number of
tools, the time of the last call and the last error. A stdio server
also shows its helper sandbox. A server that does not run shows its last
result, for example "Last result: Ready, 4 tools, 5 min ago".

- Select **Turn off** to turn off a server for this sandbox only. For a
  server of all sandboxes, the app adds a turned-off copy to the scope of
  the sandbox.
- Select **Turn on** to turn the server on again for this sandbox. The
  app removes the copy, so the sandbox uses the definition of all
  sandboxes again.
- Select **Sign in** or **Check and approve** to open the **MCP servers**
  screen.
- Select **Show the tools** to list the tools of the servers that are
  ready. The sandbox must run. The list shows the description of each
  tool, and tells if the definition blocks the tool.

When the sandbox has no MCP gateway, the section tells you so. A sandbox
has no gateway when you made it with `--no-mcp`, or when the daemon
setting `mcp.gateway` is off. A change of the setting applies when the
sandbox starts again.

The names, descriptions and errors come from the MCP servers. The app
shows them only as text.

## Keyboard shortcuts

These keys work in the main window. On macOS, press Cmd in place of Ctrl.

| Keys | Action |
| --- | --- |
| Ctrl+K | Find a sandbox, a screen or an action. |
| Ctrl+N | Make a new sandbox. |
| Ctrl+1 to Ctrl+9 | Go to a screen of the bar on the left side. |
| Ctrl+, | Open the settings. |
| / | Go to the filter of the **Sandboxes** screen. |
| ? | Show the list of the shortcuts. |

Ctrl+K opens the command palette. Type a part of a name, for example
`stop web`. Use the arrow keys to select an entry, and press Enter. The
palette also opens with **Find** in the bar on the left side.

When the terminal or the display of a sandbox has the focus, the sandbox
gets each key. To use a shortcut, select a part of the window that is not
the terminal or the display. In a terminal, you can also press Ctrl+Shift+M
(Cmd+Shift+M on macOS) first. The [Terminal tab](#the-terminal-tab) and the
[Changes tab](#the-changes-tab) have more keys.

In a menu, use the arrow keys, Home, End, or the first letter of an item.
Escape closes a menu or a dialog. A click beside a dialog closes the dialog
only when you changed nothing in it.

## The tray icon

The app shows an icon in the tray (the notification area) of your desktop.
The icon shows the number of sandboxes that run, and a mark when an
approval or an agent waits for you. The tooltip tells the same, for example
"Sandpit: 2 running, 1 agent waits for you, 1 approval waits".

The menu of the icon has these items:

- A summary line, for example "2 running, 1 stopped".
- **Approvals**: shows the approval window, or the Approvals view when no
  request waits in the window. The number of approvals that wait is in
  brackets.
- A submenu for each sandbox, with **Open terminal**, **Open folder**, and
  **Stop** or **Start**. The agents that wait for you are first. The name
  of the submenu tells what the agent does, for example
  "claude-api (waits for permission)".
- **Open Sandpit**: shows the main window.
- **Settings**: shows the settings.
- **Quit Sandpit**: stops the app. The daemon and the sandboxes keep
  running.

When you close the main window, the app keeps running in the tray. To
stop the app when you close the window:

1. Go to **Settings** > **App**.
2. Clear **Keep the app in the tray when I close the window**.
3. Select **Save**.

On GNOME, the tray icon needs an extension (see
[GNOME and the tray icon](#gnome-and-the-tray-icon)).

## Approvals

With approvals on, a sandbox asks you before it connects to a host that no
rule allows. The connection waits for your answer. When the time ends, the
daemon denies the connection.

Approvals are off until you turn them on. With approvals off, the daemon
denies each connection to a host that no rule allows, and it does not ask
you. The **Approvals** screen then shows this, with the button **Turn on
approvals**.

![The Approvals screen with approvals off](images/desktop/approvals-off.png)

To turn approvals on, and to set the time to answer:

1. Go to **Settings** > **Approvals**.
2. Select **Ask before a sandbox connects to a host that no rule allows**.
3. Set **Time to answer (seconds)**.
4. Select **Save**.

![The approval settings](images/desktop/settings-approvals.png)

Other requests also come to the app. A sandbox can ask for an SSH
signature with a forwarded key. It can also ask to open a web page or a
login page in your browser. An alert tells you when Sandpit blocked a
credential.

### The approval window

When a request arrives, the app shows a small approval window on top of
the other windows. The window shows the oldest request. The first line
names the sandbox and the host. Below it, you see the process in the
sandbox that made the request, and the time that is left to answer. Select
**More details** to see the other values. The buttons always show, also
when the text is long.

![The approval window](images/desktop/approval-window.png)

The buttons of a network request are:

| Button | Result |
| --- | --- |
| **Allow once** | Allows this connection only. This is the default. |
| **Allow for this sandbox** | Allows the connection, and adds an allow rule for the sandbox. |
| **Allow always** | Allows the connection, and adds an allow rule for all sandboxes. |
| **Deny** | Blocks this connection only. A deny adds no rule. |

A rule that an answer adds has the exact host and port of the request. It
never has a wildcard.

When other requests wait, the window shows their number. **Show all** opens
[the Approvals view](#the-approvals-view). When the sandbox has more
requests, **Deny all** denies them together.

A sandbox can have 5 requests that wait at the same time. The daemon denies
its next connections with no question. The window and the Approvals view
tell you when a sandbox is at this limit. The **Network** tab of the
sandbox shows the connections that the daemon denied.

An SSH signature has **Allow once**, **Allow until the sandbox stops** and
**Deny**. A web page has **Allow once**, **Allow for this sandbox** and
**Deny**, with no **Allow always**.

To protect you from a click by mistake, the buttons stay off for a short
time (750 ms) after the window shows. When another request takes the place
of the first one, its buttons also stay off for this time. The app also
refuses an allow in this time. Press Escape to deny the request at the top
of the window.

### Kit approvals

With approvals on, a sandbox with kits asks for an approval when the kits
need permissions that no grant covers. The window shows the kits, their references and
the new permissions, one row for each permission, as
`KIND (TYPE): DETAIL`. A permission with a risk has a warning, for
example for a Docker engine that runs as root.

When the sandbox gets the volumes of an earlier sandbox with the same
name, the window shows one line for each volume, as
`Kept volume: PATH (volume NAME, SIZE)`. These volumes keep the data of
the earlier sandbox. If the new sandbox must not see that data, deny the
request.

An optional capability has a box. The kits also work without it. Clear
the box to turn the capability off before you allow the request.

The buttons of a kit approval are:

| Button | Result |
| --- | --- |
| **Deny** | Stops the create or the recreate of the sandbox. This is the default, and it has the focus. |
| **Allow once** | Allows this create or recreate only. |
| **Always for these kits** | Allows the create or recreate, and stores a grant. Sandboxes with the same kits and arguments then do not ask again. |

Because the focus is on **Deny**, Enter denies the request. The
notification of a kit approval has only **Deny**. To allow the request,
look at the permissions in the window first.

![A kit approval in the approval window](images/desktop/approval-window-kit.png)

### The Approvals view

The **Approvals** screen of the main window lists all requests that wait,
with the same buttons. The number of the requests that wait shows next to
**Approvals** in the bar. The first line of a long request stays in view
together with its buttons, so you always see which request you answer.

The requests of one sandbox are together. When a sandbox has more than one
request, two more buttons show:

- **Allow all connections for this sandbox** allows its network requests,
  and adds a rule for each host. It does not answer an SSH signature, a web
  page or a kit approval. Answer these one by one.
- **Deny all** denies each request of the sandbox.

Both buttons show the number of the requests that they answer.

![The Approvals screen](images/desktop/approvals.png)

## Notifications

The app also shows a notification for each request. A notification of a
network request or an SSH signature has two actions:

- **Allow once** allows this request only.
- **Deny** blocks this request.

A notification of a web page or of a kit approval has only **Deny**. To
allow a web page or kits, open the app. A click on the notification shows
the approval window. When more than three approvals wait, the app shows
one summary notification and no notification for each request.

The app also shows a notification when an agent waits for you, and when it
finished or failed. A click on it shows the terminal of the sandbox. When the
last attempt of a [task](#tasks) ended, one notification tells how many
attempts succeeded. A click on it shows the task. The notification of a wait
goes away when the agent goes on. While the app runs, the daemon shows no
notification itself. To select the events, go to **Settings** >
**Notifications**. The choice also applies to the notifications of the daemon
and of the terminals. See
[Agent status and notifications](agent-status.md#notifications).

The notification shows the text from the sandbox as plain text. When the
approval window has just opened, the app refuses an allow from a
notification and shows the window.

To turn the notifications off:

1. Go to **Settings** > **App**.
2. Clear **Show notifications for approvals, alerts and agents**.
3. Select **Save**.

This also turns off the notifications about the agents. The daemon shows
none in place of the app while the app runs.

## Updates

The app looks for a new version 1 minute after it starts, and then once a
day. It installs a new version only when you tell it to. Before the
install, it checks the signature of the download.

![The Updates settings](images/desktop/settings-updates.png)

To look for a new version now:

1. Go to **Settings** > **Updates**.
2. Select **Check now**.
3. If a new version is available, select **Install the update**.
4. Select **Restart the app**.

The update channel decides which releases the app looks for:

| Channel | Releases |
| --- | --- |
| Stable | The app looks for new releases. This is the default. |
| Beta | The app also looks for test releases. |
| Off | The app does not look for new releases. |

To change the update channel:

1. Go to **Settings** > **App**.
2. Select the channel.
3. Select **Save**.

The app cannot replace its own files when a package manager installed
them, for example from a .deb, .rpm or MSI package. The app then tells you
that it cannot install the update. Select **Open the releases page…** to
get the new version. Update the app with the package manager, or install
the new version in the same way as before.

A build of the app with no release key does not look for updates.

## GNOME and the tray icon

GNOME shows no tray icons. To see the tray icon of Sandpit on GNOME,
install an extension that shows them, for example "AppIndicator and
KStatusNotifierItem Support". Ubuntu has this extension on by default.

With no tray, the app works without the icon:

- The approvals show in the approval window, in the Approvals view and in
  the notifications.
- When you close the main window, the app keeps running. It shows a note
  about this one time. To show the window again, start Sandpit again.

## Security of the app

- The app opens no network port. It talks to the daemon on its socket.
  Its page talks to the app through the app itself, not through a network
  port.
- The page of the app loads only its own files. Its
  Content-Security-Policy blocks other scripts, frames, plugins and forms.
- The app never shows its pages in a frame. It refuses a request for a
  frame with "403 Forbidden".
- The app shows all text from a sandbox as plain text, also in the tray
  menu and in the notifications.
- The app shows the definitions, tool names, tool descriptions and errors
  of MCP servers only as plain text. It never gets an OAuth token or the
  value of a header of an MCP server.
- The app connects only to the local daemon of your user. It refuses an
  `ssh://`, `tcp://`, `https://` or `http://` host, and the name of a saved
  host.
- The app never gets an API token value or a private key of a TLS client.
  It shows the tokens without their values, and it can revoke a token
  after a native dialog. Make tokens and client bundles with the CLI.
- The app shows the organisation policy, the event sinks, the driver
  plug-ins and the credential helpers only as plain text.
- The app sends the values of a sink credential to the daemon and then
  clears the fields. The daemon never sends a value back to the app.
- The app never gets the value of a secret from a credential helper. It
  sends only the name of the helper and the key to the daemon.
- **Open in an editor** gives the editor only a `vscode-remote://` address
  that the app makes from the host name and the folder of the sandbox. The
  editor gets it as one argument, never through a shell.
- The **Display** tab opens no socket in the page. The page sends and gets
  the bytes of the display through the app, and the app connects to the
  display through the daemon. The tab draws the screen as pixels on a
  canvas. It shows the desktop name and the errors of the display as plain
  text.
- The page of the app cannot read the clipboard of your computer. **Paste**
  in the menu of a terminal shows the text in a native dialog first, and
  the page gets the text only when you confirm it. **Copy** writes only a
  text that the page shows, or the conversation of the history that the page
  shows. A command in a terminal cannot read or write the clipboard.
- The app shows a conversation of the history and the logs of a sandbox only
  as plain text, with no links and no pictures. It removes the control
  characters. You select the file of an export in a native dialog, and only
  your user can read the file.
- The app shows the changes and the output of a task, and the commits and the
  files of a pull request, only as plain text.
- Before a push, the app asks you in a native dialog. The page cannot answer
  it, and it cannot select the remote or the commit. `sandpit pr` does the
  push, and stops when the commit or the URL of the remote is different now. See [Tasks and pull requests](security.md#tasks-and-pull-requests).
- The page can change only the settings of the history and of the
  notifications in `settings.yaml` by their keys. None of these keys names a
  program, a file or a host.
- **Open** beside a published port gives the app only the numbers of the
  port. The app makes the address from the list of the daemon.
- The app keeps the last 10 folders of your new sandboxes in the file
  `desktop-folders.json` in the state folder of Sandpit. Only your user can
  read the file. To forget the folders, delete the file.
- The **Display** tab never reads or writes the clipboard of your
  computer. It sends no clipboard text to the sandbox, and it ignores the
  clipboard text of the sandbox.

## Correct problems

The window of the app is empty or white on Linux.
:   The renderer of WebKitGTK can fail with some graphics drivers. Start the
    app with this variable:

    ```console
    $ WEBKIT_DISABLE_DMABUF_RENDERER=1 sandpit-desktop
    ```

The app shows "The daemon does not run" or "The app cannot reach the Sandpit daemon".
:   Select **Start the daemon**.

The app shows "The daemon did not start".
:   Read the error on the screen, and do the step that it gives. If the
    error does not help, select **check this computer** to see the results
    of `sandpit doctor`, or select **open the daemon log**. See
    [troubleshooting.md](troubleshooting.md).

A new sandbox stops at "Build the agent template".
:   Read the error on the page of the work. A common cause is a network
    connection that does not work. Correct the problem, then select
    **Try again**.

The message "the daemon is of an earlier version and cannot make the template of the agent" shows.
:   The daemon that runs is older than the app. Restart the daemon in
    **Settings** > **Daemon**.

The message "This version of the daemon cannot stop a download" shows after a cancel.
:   The daemon that runs is older than the app. The daemon continues the
    download. Restart the daemon in **Settings** > **Daemon**.

The tray icon does not show.
:   Install a tray extension on GNOME (see
    [GNOME and the tray icon](#gnome-and-the-tray-icon)).

The app stops with "the --host value is a remote daemon" or "SANDPIT_HOST is a remote daemon".
:   The app connects only to the local daemon. Start it with no `--host`,
    or with a `unix://` or `npipe://` host. Unset `SANDPIT_HOST`, or set it
    to a local host. Use the CLI for a remote daemon.

The editor opens, but it cannot connect to the sandbox.
:   Install the SSH extension of the editor (see
    [Open a sandbox in an editor](#open-a-sandbox-in-an-editor)). Make sure
    that `~/.ssh/config` has the Include line of Sandpit: run
    `sandpit editor setup`. Read the note above the table of the
    **Sandboxes** screen, and allow the hosts that it names.

The **Network policy** screen shows "The organisation policy has expired" or "The organisation policy is not valid".
:   The daemon refuses new sandboxes and blocks the network of the running
    sandboxes. Ask your administrator for a new policy bundle. Then select
    **Load the policy again**. To see the error, run
    `sandpit policy org show`. See [org-policy.md](org-policy.md).

The **Display** tab shows "The display of the sandbox does not work".
:   The template has no VNC X server, or the server stopped. Install
    TigerVNC `Xvnc` in the template, or use the base template `full`.
    The sandbox tries again to start the display. See
    [display.md](display.md#correct-problems).

The **Display** tab shows "Cannot connect to the display" and "4 open display viewers".
:   A display has at most 4 viewers at the same time. Close a viewer, for
    example another **Display** tab or a `sandpit display` command. Then
    select **Connect again**.

A sandbox has no **Display** tab.
:   The sandbox has no display. You cannot add a display to a sandbox.
    Make a new sandbox, and select a screen size in **Display**.

The app does not start on Ubuntu 22.04 or Red Hat Enterprise Linux 9.
:   These systems do not have WebKitGTK 6.0. Use the CLI.

## Test the app

The end-to-end tests of the app run the real app under Xvfb on Linux. The
tests use a fake daemon, two tests use a real daemon with no sandbox, and
two tests use a real daemon with the gVisor backend. The screenshots on
this page come from these tests.

The fake daemon (`sandpit-desktop-fake`) gives the sandbox `claude-my-app`
a demo desktop, so that you can try the **Display** tab with no real
sandbox. Each character that you type adds a block to its window, and each
click adds a dot. The real daemon test of the display installs TigerVNC
with `apk` in an Alpine sandbox, so it needs network access to the Alpine
package hosts.

1. Build the front end of the app:

   ```console
   $ make desktop-frontend
   ```

2. Run the tests:

   ```console
   $ SANDPIT_E2E_RUNSC=/usr/local/bin/runsc make desktop-e2e
   ```

3. Optional: write the screenshots of this page again:

   ```console
   $ SANDPIT_DESKTOP_E2E_SHOTS=$PWD/docs/images/desktop make desktop-e2e
   ```

The package documentation of `desktop/test/e2e` lists the variables of the
tests.
