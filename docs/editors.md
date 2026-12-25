# Open sandboxes in an editor

This page explains how to open a sandbox in VS Code, Cursor, Zed or a similar
editor over SSH, and how to use JetBrains Gateway, Neovim, `ssh` and `sftp`
with a sandbox. It also covers the SSH files of Sandpit, the limits, the
security rules and how to correct problems.

## How the connection works

VS Code, Cursor and similar editors can open a folder over SSH. Zed needs no
extension for this. The editor runs its server and its extensions in the
sandbox, not on this
computer. The editor shows the files of the sandbox. So it also works for a
sandbox with no folder on the host.

For each SSH connection, these steps occur:

1. The editor runs the `ssh` program of this computer with the host alias
   of the sandbox, for example `claude-my-app.sandpit`.
2. `ssh` reads the entry of the alias in the SSH configuration of Sandpit.
   The entry runs `sandpit editor proxy claude-my-app` as its
   `ProxyCommand`.
3. `sandpit editor proxy` connects to the daemon API. If the sandbox is
   stopped, the proxy starts it.
4. The daemon opens a stream to the guest agent of the sandbox. The guest
   agent is the SSH server.
5. `ssh` checks the host key of the sandbox. The key comes from the daemon.

No network port opens on this computer or in the sandbox. `ssh` sends no
key and no password. Your access to the daemon API is the authentication.

## Before you start

You need these items on this computer:

- One of the editors in this table, with its SSH extension.
- The command-line program of the editor. Sandpit looks in `PATH` first,
  then in the usual install folders.
- The OpenSSH client program `ssh`.

| Editor | `--editor` | Program | SSH extension |
| --- | --- | --- | --- |
| VS Code | `code` | `code` | Remote - SSH (`ms-vscode-remote.remote-ssh`) |
| Cursor | `cursor` | `cursor` | Remote SSH (`anysphere.remote-ssh`) |
| VS Code Insiders | `code-insiders` | `code-insiders` | Remote - SSH (`ms-vscode-remote.remote-ssh`) |
| VSCodium | `codium` | `codium` | Open Remote - SSH (`jeanp413.open-remote-ssh`) |
| Windsurf (Devin Desktop) | `windsurf` | `devin-desktop` or `windsurf` | None. The SSH support is built in. |

The Remote - SSH extension of Microsoft does not work in VSCodium. Do not
install a different SSH extension in Windsurf, because it conflicts with
the built-in support.

VS Code Insiders, VSCodium and Windsurf are not tested with a real editor.
Their entries follow the documentation of each editor.

The server of the editor needs a Linux template with glibc, for example a
template that is based on Debian or Ubuntu. The templates of Sandpit are
based on Debian.

To install the SSH extension of VS Code:

```console
$ code --install-extension ms-vscode-remote.remote-ssh
```

## Open a sandbox in the editor

`sandpit editor open` writes the SSH entry of the sandbox, and starts the
sandbox if it is stopped. Then it opens the working folder of the sandbox
in the editor.

1. Open the sandbox:

   ```console
   $ sandpit editor open claude-my-app
   Add this line at the top of /home/me/.ssh/config, so that ssh and the editor find the sandboxes?
     Include "/home/me/.config/sandpit/ssh/config"
   [y/N]
   ```

2. Type `y` and press Enter.
3. Read the warnings. If the network policy blocks the server download,
   allow the hosts. See [The server download](#the-server-download).
4. Wait for the editor to open the folder.

The first time, the editor installs its server in the sandbox. This can
take some time.

These options change what `open` does:

| Option | What it does |
| --- | --- |
| `--editor NAME` | Opens the sandbox in this editor, for example `--editor cursor`. With no `--editor`, Sandpit uses the first editor of the table in [Before you start](#before-you-start) that is on this computer. |
| `--path FOLDER` | Opens another folder of the sandbox, for example `--path /home/agent/workspace/docs`. The folder must exist in the sandbox. |
| `--yes` | Adds the Include line with no question. |

With `--no-input`, or with no terminal, `open` does not ask. It stops and
shows the command that adds the Include line.

The desktop app and the terminal dashboard also open a sandbox in the
editor. See [desktop.md](desktop.md#open-a-sandbox-in-an-editor) and
[Open from the dashboard](#open-from-the-dashboard).

## Set up all the sandboxes

`sandpit editor setup` writes the SSH entries of all the sandboxes of the
daemon. It also removes the entries of the sandboxes that do not exist now.

1. Write the entries:

   ```console
   $ sandpit editor setup
   ```

2. If Sandpit asks to add the Include line, type `y` and press Enter.
3. Connect with `ssh`:

   ```console
   $ ssh claude-my-app.sandpit
   ```

You can also connect from the editor. In VS Code, run the command
**Remote-SSH: Connect to Host**, and type the host alias.

On macOS and Linux, one setup is enough. The SSH file also has an entry for
the sandboxes that you make later, so `ssh NEW-NAME.sandpit` works at once.
The first connection writes the entry of the new sandbox.

Run `sandpit editor setup` again to show the new sandboxes in the host list
of an editor before the first connection, and to remove the entries of old
sandboxes. On Windows, run it after you make a sandbox.

## Use another program

Each program that runs `ssh`, or that reads `~/.ssh/config` with its
`ProxyCommand`, can connect to a sandbox. Run `sandpit editor setup` one
time, then use the host alias, for example `claude-my-app.sandpit`.

### JetBrains Gateway

1. Run `sandpit editor setup`.
2. In JetBrains Gateway, make a new SSH connection.
3. For the host, type the host alias. For the user name, type `agent`.
4. For the authentication type, select **OpenSSH config and authentication
   agent**. The other types do not use the `ProxyCommand`.
5. Select the IDE and the folder of the project in the sandbox.

Gateway downloads the IDE into the sandbox, or uploads it from this
computer. For the download, allow the hosts that the policy log shows. See
[The server download](#the-server-download). The IDE needs more memory than
an agent: give the sandbox 8 GiB or more with `--memory`.

Sandpit has no test with JetBrains Gateway.

### Zed

`sandpit editor open NAME --editor zed` opens the working folder. You can
also open another folder:

```console
$ zed ssh://claude-my-app.sandpit/home/agent/workspace
```

### Neovim

To edit one file of the sandbox with the Neovim of this computer:

```console
$ nvim scp://claude-my-app.sandpit//home/agent/workspace/README.md
```

To run Neovim in the sandbox, with your own configuration, add `neovim` and
your dotfiles to [your personal setup](personal.md):

```console
$ ssh -t claude-my-app.sandpit nvim
```

## Host aliases

Each sandbox has a host alias for `ssh` and the editor.

| Daemon | Host alias | Example |
| --- | --- | --- |
| The local daemon | `NAME.sandpit` | `claude-my-app.sandpit` |
| Another daemon (`--host`) | `NAME.LABEL-XXXXXXXX.sandpit` | `codex-api.prod-3eb9d4ee.sandpit` |

- `LABEL` is the name of the saved host, or the host name of the daemon
  URL.
- `XXXXXXXX` are 8 hex digits of a hash of the `--host` value. So two
  daemons give different aliases.
- An alias has only lower case letters. A sandbox name with upper case
  letters gets `-` and 8 hex digits of a hash of the name. So the
  sandboxes `Box` and `box` get different aliases.

## The SSH files of Sandpit

Sandpit keeps its SSH files in the folder `ssh` of the Sandpit
configuration folder:

| System | Folder |
| --- | --- |
| Linux and macOS | `~/.config/sandpit/ssh/`, or `$XDG_CONFIG_HOME/sandpit/ssh/` |
| Windows | `%LOCALAPPDATA%\sandpit\config\ssh\` |

| File | Contents |
| --- | --- |
| `config` | One `Host` block for each sandbox, and on macOS and Linux one block for the new sandboxes of each daemon. |
| `known_hosts` | The host key of each sandbox, from the daemon. |

The files have mode 0600, and the folder has mode 0700. Sandpit replaces
the files when it writes an entry, so do not change them.

### The Include line

Your `~/.ssh/config` gets one Include line for the `config` file of
Sandpit:

```text
# Added by sandpit editor. Remove it with: sandpit editor remove
Include "/home/me/.config/sandpit/ssh/config"
```

Sandpit puts the line at the top of the file. An Include line after a
`Host` line belongs to that `Host` block, so `ssh` would not read it for
other hosts.

Sandpit does not change a `~/.ssh/config` that is a symbolic link. Then
Sandpit shows the line, and you add it yourself.

### The host entry

This is the entry of one sandbox:

```text
Host claude-my-app.sandpit
  User agent
  ProxyCommand "/usr/local/bin/sandpit" --host "local" editor proxy claude-my-app
  HostKeyAlias claude-my-app.sandpit
  UserKnownHostsFile "/home/me/.config/sandpit/ssh/known_hosts"
  StrictHostKeyChecking yes
  UpdateHostKeys no
  CheckHostIP no
  PubkeyAuthentication no
  PasswordAuthentication no
  KbdInteractiveAuthentication no
  GSSAPIAuthentication no
  IdentitiesOnly yes
  IdentityAgent none
  ForwardAgent no
  ForwardX11 no
  PermitLocalCommand no
  ServerAliveInterval 30
```

`User` is the agent user of the sandbox. `ssh` checks the host key with
the `known_hosts` file of Sandpit, and it refuses a different key. The proxy
writes the key of the daemon into this file before `ssh` reads it.

After the entries of the sandboxes, the file has the entry for new sandboxes:

```text
Host *.sandpit "!*'*"
  User agent
  ProxyCommand "/usr/local/bin/sandpit" --host "local" editor proxy --alias -- '%h'
```

It has the other options too, except `HostKeyAlias`. The first connection to
a sandbox whose agent user is not `agent` can fail. Then connect again.

### Set up SSH by hand

To use an SSH configuration file of your own, show the entries and copy
them:

```console
$ sandpit editor config claude-my-app
```

`sandpit editor config` writes the entries and the host keys into the SSH
files of Sandpit. It does not change `~/.ssh/config`.

### Remove the SSH files

To remove the Include line and the SSH files of Sandpit:

```console
$ sandpit editor remove
```

`remove` asks before it changes `~/.ssh/config`. It does not stop or
remove sandboxes.

## The server download

When the editor connects for the first time, its extension downloads the
server of the editor into the sandbox. The sandbox gets the server from
these hosts, on port 443:

| Editor | Hosts |
| --- | --- |
| VS Code | `update.code.visualstudio.com`, `vscode.download.prss.microsoft.com` |
| Cursor | `downloads.cursor.com`, `cursor.blob.core.windows.net` |
| VS Code Insiders | `update.code.visualstudio.com`, `vscode.download.prss.microsoft.com` |
| VSCodium | `github.com`, `release-assets.githubusercontent.com` |
| Windsurf (Devin Desktop) | `windsurf-stable.codeiumdata.com` |
| Zed | `zed.dev`, and the hosts to which it sends the download |

The `balanced` preset of the network policy allows only the hosts of
VSCodium.
`sandpit editor open` checks the policy of the sandbox. If the policy
blocks a host, or asks first, `open` shows a warning with the commands
that allow the hosts.

To let the sandbox download the server of VS Code:

1. Allow the first host for the sandbox:

   ```console
   $ sandpit policy allow network update.code.visualstudio.com --sandbox claude-my-app
   ```

2. Allow the second host for the sandbox:

   ```console
   $ sandpit policy allow network vscode.download.prss.microsoft.com --sandbox claude-my-app
   ```

3. Connect again.

VS Code can also download its server on this computer. Then the sandbox
does not need the download hosts. To use this method:

1. Open the user settings of VS Code as JSON.
2. Add this setting:

   ```json
   "remote.SSH.localServerDownload": "always"
   ```

3. Connect again.

VS Code then downloads the server on this computer and copies it into the
sandbox over SSH.

Zed has the setting `upload_binary_over_ssh` for the same purpose. Set it to
`true` for the host in `ssh_connections` of the Zed settings.

The extensions that the editor installs in the sandbox can need other
hosts. To find the blocked hosts, read the policy log of the sandbox:

```console
$ sandpit policy log --sandbox claude-my-app --decision deny
```

See [network-policy.md](network-policy.md) for the rules and the scopes.

## Open from the dashboard

In the terminal dashboard (`sandpit tui`), select a sandbox in the
Sandboxes tab and press `e`. The dashboard then does the steps of
`sandpit editor open`:

1. The dashboard gives the terminal to `sandpit editor open`.
2. If necessary, it asks to add the Include line.
3. After a warning or an error, press Enter to go back to the dashboard.

The dashboard also waits for Enter when `~/.ssh/config` does not have the
Include line. To select the editor, start the dashboard with `--editor`:

```console
$ sandpit tui --editor cursor
```

See [tui.md](tui.md) for the other keys.

## Use ssh, sftp and port forwards

The host alias also works with the OpenSSH programs:

```console
$ ssh claude-my-app.sandpit
$ ssh claude-my-app.sandpit -- git status
$ ssh -l root claude-my-app.sandpit
$ sftp claude-my-app.sandpit
$ ssh -N -L 127.0.0.1:8080:127.0.0.1:3000 claude-my-app.sandpit
```

The SSH server of the sandbox accepts two users: the agent user of the
sandbox, and `root`. The agent user is the default.

The SSH server does these things:

- It runs the login shell of the user. A command runs with
  `SHELL -c COMMAND`.
- It accepts only these variables from the client: `LANG`, `LC_*`,
  `TERM`, `COLORTERM` and `TZ`.
- It sets `SSH_CONNECTION` to `127.0.0.1 0 127.0.0.1 22`.
- It starts SFTP in the home folder of the user.
- It forwards `ssh -L` and `ssh -D` connections only to a loopback address
  of the sandbox: `localhost`, `127.0.0.0/8` or `::1`.

The SSH server refuses these requests:

- Remote forwards (`ssh -R`).
- Agent forwarding (`ssh -A`).
- X11 forwarding.
- Forwards to Unix sockets.

To make a server in the sandbox available on the host with no SSH, use a
published port. See [ports.md](ports.md).

## Remote daemons

`sandpit editor` also works with a sandbox on another daemon. The editor
and `ssh` run on this computer, and the sandbox runs on the server.

1. Save the remote daemon as a host:

   ```console
   $ sandpit host add prod ssh://me@build.example.com
   ```

2. Open the sandbox with `--host`:

   ```console
   $ sandpit --host prod editor open codex-api
   ```

The `ProxyCommand` of the entry has `--host "prod"`. `ssh` runs the proxy
without the `SANDPIT_*` variables of your shell. So save the host with
`sandpit host add`: then the proxy finds the credentials of the host.
Sandpit shows a warning for a `--host` URL that is not a saved host.

The token of the host needs the scope `run` or `admin`. See
[api-scopes.md](api-scopes.md).

`sandpit --host prod editor setup` writes the entries of the sandboxes of
`prod`. The entries of the other daemons stay.

## A new sandbox with an old name

Each sandbox has its own host key. If you remove a sandbox and make a new
sandbox with the same name, the new sandbox has a new key. The proxy gets the
key from the daemon and writes it into the `known_hosts` file of Sandpit at
the next connection, so you do nothing.

An entry in an SSH configuration of your own, with another `known_hosts`
file, keeps the old key. Then `ssh` shows `Host key verification failed`. To
get the new entry, run `sandpit editor config claude-my-app`.

## Stop, start and limits

- `ssh` starts a stopped sandbox through the proxy. To stop this, give
  `--no-start` to `sandpit editor proxy` in an entry of your own.
- When a sandbox stops, or when you remove it, its SSH connections close.
  If the editor connects again, the proxy starts the sandbox again.
- Each SSH connection gives two `ssh.session` events: `opened` and
  `closed`. The `closed` event has the byte counts and the duration. The
  events have no SSH data. To show them, run
  `sandpit system events --type ssh.session`.

| Limit | Value |
| --- | --- |
| Open SSH connections to one sandbox | 32 |
| Channels in one SSH connection | 64 |
| Time for the SSH handshake | 30 seconds |
| Length of one command | 256 KiB |
| Variables from the client in one session | 64 |

## Security

The editor runs its server and its extensions in the sandbox. This is
safer than opening the folder of the sandbox on the host. The server and
the extensions get the network policy and the credential rules of the
sandbox.

Sandpit sets up SSH with these rules:

- The SSH server has no network listener. The guest agent serves SSH only
  on the guest channel of the daemon.
- Your access to the daemon API is the authentication. A user who can run
  `sandpit exec` in a sandbox can also connect over SSH.
- Each sandbox has its own ed25519 host key, in the data folder of the
  sandbox on the host. The file has mode 0600. Sandpit never logs the key.
- The host entry sets `ForwardAgent no`, and the SSH server refuses agent
  forwarding. Your SSH agent never goes into the sandbox through the
  editor. To give the sandbox some of your SSH keys, use
  [SSH agent forwarding](credentials.md#ssh-agent-forwarding) of Sandpit.
- `ssh -L` and `ssh -D` reach only the loopback addresses of the sandbox.
  The sandbox cannot open a connection to this computer through SSH.
- Sandpit never writes text from the sandbox into the SSH files. The alias
  comes from the checked sandbox name, and the host key comes from the
  daemon.
- Logs and events have no SSH data, no key and no command.

A sandbox can be hostile. Follow these recommendations for work that you
do not trust:

- Keep Workspace Trust on in the editor (`security.workspace.trust.enabled`).
  A hostile sandbox can try to attack the editor through its remote
  connection.
- Set `"remote.autoForwardPorts": false` in VS Code. Else VS Code opens a
  port on the loopback address of this computer for each server that
  starts in the sandbox.
- Set `"remote.SSH.enableAgentForwarding": false` in VS Code. The SSH
  server refuses agent forwarding, but the setting stops the request.

See [security.md](security.md) for the security model of Sandpit.

## Windows and macOS

These parts are not tested:

- On Windows, the SSH configuration of the user is
  `%USERPROFILE%\.ssh\config`. Sandpit runs the `.exe` file of the editor,
  for example `Code.exe`, never a batch file. It cannot check the SSH extension there.
- On Windows, the editor uses the OpenSSH client of Windows.
- On macOS, Sandpit also looks for the editors in `/Applications` and
  `~/Applications`.

## Correct problems

### The editor cannot find the host

`~/.ssh/config` does not have the Include line of Sandpit.

1. Add the line:

   ```console
   $ sandpit editor setup
   ```

2. Type `y` and press Enter.

If `~/.ssh/config` is a symbolic link, add the line that Sandpit shows at
the top of the file yourself. If the setting `remote.SSH.configFile` of
VS Code names another file, add the line to that file.

### ssh shows "Host key verification failed"

The `known_hosts` file does not have the host key of the sandbox. Run
`sandpit editor setup` again. With an SSH entry of your own, see
[A new sandbox with an old name](#a-new-sandbox-with-an-old-name).

### The editor stops while it downloads its server

The network policy of the sandbox blocks the download hosts. Allow the
hosts, or let VS Code download the server on this computer. See
[The server download](#the-server-download).

### Sandpit cannot find the editor

The message starts with `cannot find` and ends with `on this computer`.
Put the command-line program of the editor in `PATH`. In VS Code on macOS,
run the command **Shell Command: Install 'code' command in PATH**.

### Sandpit shows "the folder ... does not exist in sandbox"

`--path` names a folder that is not in the sandbox. Give the absolute path
of a folder in the sandbox, or make the folder first:

```console
$ sandpit exec claude-my-app -- mkdir -p /home/agent/workspace/docs
```

### Sandpit shows a warning about the extension

The editor does not have its SSH extension. Install the extension, for
example:

```console
$ code --install-extension ms-vscode-remote.remote-ssh
```

### The login fails with "This sandbox has no SSH user with that name"

The SSH server accepts only the agent user of the sandbox and `root`. The
message shows the names. Connect with one of them:

```console
$ ssh -l root claude-my-app.sandpit
```

### The proxy shows "has no SSH server"

The guest agent of the sandbox is too old. Stop and start the sandbox to
update its guest agent:

```console
$ sandpit stop claude-my-app
$ sandpit start claude-my-app
```

### The proxy shows "open SSH connections, the limit"

The sandbox has 32 open SSH connections. Close an SSH connection to the
sandbox, for example an editor window, and try again.
