# Troubleshooting

This page helps you find and correct common problems with Sandpit. Start
with `sandpit doctor`. It checks the host and gives a hint for each problem
that it finds.

```console
$ sandpit doctor
```

## Find the logs

| Log | Command or path |
| --- | --- |
| Daemon log | `sandpit daemon logs`, or `~/.local/state/sandpit/sandpitd.log` (the older lines are in `sandpitd.log.1` and `sandpitd.log.2`) |
| Start errors of the daemon | `journalctl --user -u sandpitd` |
| Output of the agent of a sandbox | `sandpit logs NAME --source agent` |
| Helper log of a sandbox | `sandpit logs NAME --source helper` |
| Policy log | `sandpit policy log`, or `~/.local/state/sandpit/audit.jsonl` |
| Daemon log on Windows | `sandpit daemon logs`, or `%LOCALAPPDATA%\sandpit\state\sandpitd.log` |

`sandpit inspect NAME` shows the ID, the state, the error, the warnings and
the limited features of a sandbox.

For more detail, change the level of the daemon log. The change needs no
restart, and it stays until the daemon stops:

```console
$ sandpit daemon log-level debug
$ sandpit daemon log-level info
```

To keep the level after a restart, start the daemon with `-log-level debug`:

1. Add a drop-in file:

   ```console
   $ systemctl --user edit sandpitd
   ```

2. Replace the start command:

   ```ini
   [Service]
   ExecStart=
   ExecStart=/usr/bin/sandpitd -log-level debug
   ```

3. Restart the daemon:

   ```console
   $ sandpit daemon restart
   ```

The logs of the daemon and the helper never contain secret values, header
values or request bodies. The output of the agent is the text of its terminal.
It has all that the agent shows, and what you type in the session.

`sandpit logs NAME` also works after the sandbox stopped. See
[Logs](concepts.md#logs).

## The result of sandpit doctor

The last line tells if this computer is ready, and what new sandboxes are:

```text
Ready: new sandboxes are microVMs (libkrun).
```

Each other line has a status:

| Status | Meaning |
| --- | --- |
| `ok` | The check passed. |
| `info` | Nothing to do. For example, a part is missing, but only a backend that you do not use needs it. |
| `warn` | Sandboxes work, but a feature is limited or not available. |
| `fail` | Something that you use does not work. |

You use the backend of new sandboxes, and the backend of each sandbox that
you have. A computer with KVM and with no gVisor thus has no failure, unless
one of your sandboxes uses gVisor.

Doctor ends with exit code 1 when a check fails or when new sandboxes do not
work, else with exit code 0.

To test the isolation of the sandboxes, use `sandpit doctor --isolation`. See
[Check the isolation yourself](security.md#check-the-isolation-yourself).

### Use the result in a script

`sandpit doctor --json` prints a list of checks. Each check has the fields
`id`, `name`, `status` and `message`, and it can have the field `hint`. The
IDs do not change in a later version. The names and the texts can change.

An ID can be there more than once: for example, each backend has its own
check of the resource limits. A check that does not apply is not in the list.

| ID | Checks |
| --- | --- |
| `ready` | What new sandboxes are. This check is always the last one. |
| `host` | The type of the host, when some checks do not apply. |
| `runsc` | The gVisor program. |
| `newuidmap`, `newgidmap` | The programs that write the ID maps for gVisor. |
| `subuid`, `subgid` | The subordinate IDs of your user. |
| `user-namespaces` | The kernel settings for user namespaces. |
| `apparmor-userns` | The AppArmor restriction of user namespaces. |
| `kvm` | Your access to `/dev/kvm`. |
| `whp` | The Windows Hypervisor Platform. |
| `git`, `git-helper` | Git, and `git-remote-sandpit` for clone mode. |
| `disk-space` | The free disk space of the folders of the daemon. |
| `settings` | The settings file, its unknown keys, the values that are out of their limits, and the settings that wait for a restart. |
| `daemon` | The connection to the daemon. |
| `daemon-user` | A daemon that runs as root. |
| `pipe` | The named pipe of the daemon on Windows. |
| `backend-gvisor`, `backend-libkrun`, `backend-vz`, `backend-openvmm` | The result of the check of each backend. A backend of a plug-in has the ID `backend-NAME`. |
| `default-backend` | A backend of the settings that the daemon does not have. |
| `libkrun` | The files of the libkrun backend. |
| `openvmm`, `guest-kernel`, `jail` | The files and the jail of the openvmm backend. |
| `resource-limits` | The CPU, memory and process limits of a backend. |
| `organisation-policy` | The policy of your organisation. |
| `network-log` | The records that the network log lost. |
| `sandboxes` | Each sandbox that cannot start before a [repair](#a-sandbox-needs-a-repair). |
| `secret-store` | Where the daemon keeps the secrets. |
| `secrets` | Each secret that a server refused, or that the daemon cannot get. |
| `mirror` | The registry mirror. |
| `proxy` | The proxy that the daemon uses, a proxy that only your shell knows, or a proxy script of the operating system. |
| `notifications` | The program that shows the [notifications](agent-status.md#notifications) of the agents. |
| `ssh-agent` | The SSH agent of the host. |
| `version` | A daemon with another version than the CLI. |
| `transport`, `scope` | The connection to a remote daemon. |
| `client-certificate`, `server-certificate` | The end dates of the certificates of a remote daemon. |

## The sandpit command is another program

Other projects also use the name `sandpit`. The package `sandpit` on PyPI
installs a command with this name. When that command comes first in your
`PATH`, `sandpit run claude` prints `[sandpit] tracing claude`, and the other
commands of this documentation fail with the text `invalid choice`.

1. List each `sandpit` in your `PATH`. The shell uses the first one:

   ```console
   $ type -a sandpit
   ```

2. Ask that program for its version:

   ```console
   $ sandpit version
   ```

   The `sandpit` of this project prints a line that starts with `Client:`
   and has the text `API v1`. Another output comes from another program.

3. If another program is first, do one of these steps:
   - Remove the other package, for example with `pip uninstall sandpit` or
     `pipx uninstall sandpit`.
   - Leave the Python virtual environment that has it (`deactivate`).
   - Put the folder of this `sandpit` first in your `PATH`. The packages
     use `/usr/bin`, and `make install` uses `/usr/local/bin`.

4. Tell your shell to look for the command again:

   ```console
   $ hash -r
   ```

For a remote daemon over SSH, do the same checks on the server. The client
runs `sandpit system dial-stdio` there, with the `PATH` of an SSH session
with no terminal. To see that program, run
`ssh USER@HOST 'command -v sandpit'`.

The Python SDK of this project has the package name `sandpit-sdk` and the
import name `sandpit_sdk`. It installs no command, and it can be in one
virtual environment with the other package.

## The CLI cannot connect to the daemon

The CLI starts the daemon when a command needs it. When the CLI still
cannot connect:

1. Start the daemon, to see the error that stops it:

   ```console
   $ sandpit daemon start
   ```

2. With systemd or launchd, or on Windows, install the service of the
   daemon and start it:

   ```console
   $ sandpit daemon install
   ```

3. Check that `XDG_RUNTIME_DIR` is set in your shell:

   ```console
   $ echo "$XDG_RUNTIME_DIR"
   ```

   Some SSH and `su` sessions do not set it. The CLI and the daemon must use
   the same runtime folder. With no `XDG_RUNTIME_DIR`, Sandpit uses
   `/run/user/<uid>/sandpit` if that folder is yours, else
   `/tmp/sandpit-<uid>`. (On macOS, Sandpit uses `~/.sandpit/run`, and you do
   not have to set the variable.) Set it for your shell:

   ```console
   $ export XDG_RUNTIME_DIR=/run/user/$(id -u)
   ```

4. If you set `SANDPIT_RUNTIME_DIR`, set the same value for the daemon and
   for the CLI.

   On macOS, launchd and the desktop app do not get the variables of your
   shell. When your shell sets `XDG_CONFIG_HOME`, `XDG_DATA_HOME`,
   `XDG_STATE_HOME` or `XDG_RUNTIME_DIR` to another folder than the default,
   the CLI uses other folders than the app, and `sandpit daemon install` gives
   an error. Remove the variable, or give it to launchd before you start the
   app:

   ```console
   $ launchctl setenv XDG_CONFIG_HOME "$XDG_CONFIG_HOME"
   ```

   launchd forgets the variable when you restart the Mac.
5. If you updated Sandpit, restart the daemon with `sandpit daemon restart`.
   The daemon of an earlier version can have another runtime folder. See
   [Update Sandpit](install.md#update-sandpit).

If the CLI says that the path of the runtime folder is too long, the sockets
in it would have a longer path than the system allows. Set
`SANDPIT_RUNTIME_DIR` to a folder with a shorter path, for the daemon and
for the CLI.

If the CLI says that no daemon of `root` runs, you used `sudo`. Run the
command without `sudo`: your sandboxes belong to the daemon of your user.

If the CLI says that the daemon runs but did not answer, the daemon hangs.
Restart it:

```console
$ sandpit daemon restart
```

The sandboxes keep running. A daemon that does not answer gets 5 seconds
to stop, and then `SIGKILL`. Before the restart, save the end of the log for
a [bug report](#information-for-a-bug-report).

If Sandpit says that the runtime folder belongs to another user, is a
symbolic link, or can be changed by other users, remove that folder or set
another `XDG_RUNTIME_DIR` or `SANDPIT_RUNTIME_DIR`. Another user can make
`/tmp/sandpit-<uid>` before you. Sandpit does not use such a folder.
If you used `sudo`, the folder can be the one of your own daemon. Then do not
remove it: run the command without `sudo`.
On Windows, set `SANDPIT_RUNTIME_DIR`. The Administrators group can be the
owner of the folder there. See
[Folders on Windows](configuration.md#folders-on-windows).

If the CLI says that the process on the socket is another user, that
process is not your daemon. The CLI sends it nothing. Remove the folder of
the socket, or set `XDG_RUNTIME_DIR` or `SANDPIT_RUNTIME_DIR` to a folder
that only you can write to.

If the daemon log says that another daemon owns the socket, stop the other
daemon first. Run only one daemon for each user.

If `sandpit daemon start` or the daemon log says that another sandpitd uses
the data (or config, or state) folder, a daemon of your user runs with
another runtime folder, for example the systemd service of another session.
Use that daemon: set `SANDPIT_RUNTIME_DIR` to the folder of its socket, as
the error says. Or stop it first with the command that
`sandpit daemon start` shows. Two daemons on the same sandboxes would damage
them.

## The daemon refuses the data folder of a newer version

The daemon stops at its start with the message "a newer version of Sandpit
used the data folder". This occurs after you install an earlier version of
Sandpit. The earlier version cannot read the folder, and it does not change
it. Do one of these steps:

- Install the version in the message, or a later version.
- Give the earlier version its own folders. Set `XDG_DATA_HOME`,
  `XDG_CONFIG_HOME` and `XDG_STATE_HOME` for the daemon and for the CLI. The
  sandboxes of the newer version stay in the old folder.

## The daemon is older than the CLI

After an update of Sandpit, the old daemon runs until you restart it. A new
command or a new option then gives an error that says that the daemon is older
than this CLI. Restart the daemon. The sandboxes keep running.

```console
$ sandpit daemon restart
```

For a daemon on another computer, update Sandpit on that computer first.

## A setting has no effect

1. Look for a key that Sandpit does not know:

   ```console
   $ sandpit doctor
   ```

   A `settings` line shows the line number of the key and the name of the
   nearest key. The daemon log shows the same warning.

2. If you changed the file in an editor, tell the daemon to read it again:

   ```console
   $ sandpit daemon reload
   ```

3. Read when a change of the key applies. Some keys apply only to new
   sandboxes, or at the next start of a sandbox or of the daemon. See
   [Keys](configuration.md#keys).

## The sandboxes stop when I log out

systemd stops your user services when your last session ends. Enable
lingering:

```console
$ sandpit daemon install --linger
```

## A sandbox keeps running after the daemon stops

This is the correct behaviour. Each sandbox has its own helper process, so
a stop, a restart or an update of the daemon does not stop the sandboxes.
The next daemon finds them again. To stop a sandbox, use
`sandpit stop NAME`.

A builder VM, which makes the base disk of a template for the microVM
backends, stops with the daemon. The next start of a sandbox of the
template makes the base disk again.

## runsc is not found

The daemon looks for `runsc` in `runsc.path` of `settings.yaml`. If that
key is empty, it looks in its `PATH`, then in the folders of Sandpit, then
in `/usr/local/bin`, and takes the first `runsc` with the `gvisor-bin`
folder next to it. `sandpit doctor` shows the `runsc` that it finds, or each
`runsc` that has no `gvisor-bin` folder.

The packages and the tarball have `runsc`. If you copied only the programs
of the tarball to another folder, use the complete tarball. See
[Install from the tarball](install.md#install-from-the-tarball).

1. For a source install, install `runsc`. See
   [Install gVisor runsc](install.md#install-gvisor-runsc).
2. Make sure that the `gvisor-bin` folder is next to `runsc`.
3. If `runsc` is in another place, set its path:

   ```console
   $ sandpit settings set runsc.path /opt/runsc/runsc
   ```

4. Restart the daemon.

## The user has no subordinate IDs

The gVisor backend needs one range of at least 65536 subordinate IDs for
your user, in `/etc/subuid` and in `/etc/subgid`. Smaller ranges do not add
up, and a range that holds your own user or group ID does not count. The
error message and `sandpit doctor` tell you what is wrong.

1. Run `sandpit doctor`. The hint has a command with a range that no other
   user has.

2. Run the command of the hint, for example:

   ```console
   $ sudo usermod --add-subuids 100000-165535 --add-subgids 100000-165535 "$(id -un)"
   ```

3. Restart the daemon:

   ```console
   $ sandpit daemon restart
   ```

See [Add subordinate IDs](install.md#add-subordinate-ids).

## newuidmap or newgidmap fails

1. Install the helpers: `sudo apt install uidmap` (Debian and Ubuntu) or
   `sudo dnf install shadow-utils` (Fedora).
2. Make sure that they have the set-user-ID bit or file capabilities:

   ```console
   $ ls -l /usr/bin/newuidmap /usr/bin/newgidmap
   $ getcap /usr/bin/newuidmap /usr/bin/newgidmap
   ```

3. If you changed the systemd unit, make sure that it does not set
   `NoNewPrivileges=yes`. This setting stops `newuidmap` and `newgidmap`.

## User namespaces are blocked

The error is often "operation not permitted" when the sandbox starts.

1. On Ubuntu 23.10 and later, check the AppArmor restriction:

   ```console
   $ sysctl kernel.apparmor_restrict_unprivileged_userns
   ```

   If the value is `1`, install the Sandpit AppArmor profile. See
   [AppArmor on Ubuntu](install.md#apparmor-on-ubuntu).

2. Check that the profile is loaded:

   ```console
   $ sudo aa-status | grep sandpit
   ```

3. If `sandpitd`, `sandpit-vmm` or `runsc` are not in `/usr/bin` and
   `/usr/lib/sandpit`, change the paths in `/etc/apparmor.d/sandpit`, and
   load the profile again with `sudo apparmor_parser -r /etc/apparmor.d/sandpit`.

4. Check the limit of user namespaces. The value must be more than 0:

   ```console
   $ sysctl user.max_user_namespaces
   ```

5. On some older Debian kernels, unprivileged user namespaces are off.
   Check the value; it must be `1`:

   ```console
   $ sysctl kernel.unprivileged_userns_clone
   ```

## The sandbox does not start

1. Show the state and the error:

   ```console
   $ sandpit inspect NAME
   ```

2. Read the logs of the sandbox:

   ```console
   $ sandpit logs NAME
   ```

3. Read the daemon log.
4. On the microVM backends, the first start of a template can build its
   base disk. The progress shows "building the base disk". See
   [The libkrun backend does not work](#the-libkrun-backend-does-not-work).

The daemon waits 60 seconds for the helper and the guest agent. A slow host
or a large first pull can need more time. Start the sandbox again. If the
sandbox runs, but a command fails with "is not ready", see
[The guest is not ready](#the-guest-is-not-ready).

## The guest is not ready

After the kernel of the sandbox runs, `sandpit-init` does the boot steps: for
example, it adds the Sandpit CA and makes the agent user. `sandpit run`,
`sandpit create` and `sandpit start` wait for the end of these steps. When the
wait takes more than one second, a progress line tells which step runs:

```text
create: waiting for the guest: install the Sandpit CA
```

The error "sandbox NAME is not ready after 1m0s" tells that the steps took
more than 60 seconds. The command did not run, and it does not run later.

1. Examine the load of the host. On a host with a heavy load, wait, and run
   the command again.
2. If the sandbox does not get ready, read its log. The hint of the error
   gives the path.
3. Start the sandbox again:

   ```console
   $ sandpit stop NAME
   $ sandpit start NAME
   ```

## A sandbox needs a repair

The daemon or the computer can stop in the middle of an operation, or an
operation can fail half way. When the sandbox is then not complete, it gets
the state `error`, and a start gives an error with a hint. `sandpit doctor`
names each such sandbox. `sandpit inspect NAME` shows the line `Repair`.

| Message | What to do |
| --- | --- |
| `the daemon stopped before the create finished` | Run the same `sandpit run`, `sandpit create` or `sandpit env up` command again. The sandbox keeps its name and its ID. Or remove it with `sandpit rm NAME`. |
| `the daemon stopped before the recreate finished` | Run `sandpit recreate NAME`. |
| `the daemon stopped before the remove finished`, or a remove failed | Correct the cause in the message, if there is one. Then run `sandpit rm -f NAME`. |
| `the daemon cannot read the state file of the sandbox` | See the next section. |

After a stop in the middle of `sandpit template save --stop`,
`sandpit recreate` or `sandpit restart`, the daemon starts the sandbox again
at its next start, because the sandbox ran before.

### The state file cannot be read

The daemon keeps the state of a sandbox in the file
`~/.local/share/sandpit/sandboxes/ID/sandbox.json`. When the daemon cannot
read the file, `sandpit ls` shows the sandbox in the state `error`, with
its ID when the name is not known. The daemon does not change the file. If
the sandbox runs, it keeps running with no network. `sandpit template prune`
does not work in the meantime, because the daemon does not know which
template the sandbox uses.

- When the message says that a newer version of Sandpit wrote the file,
  install that version again.
- When a disk error damaged the file, restore it from a backup, and restart
  the daemon.
- Else, remove the sandbox. This stops the sandbox, and removes its disk,
  its policy rules and its secrets:

  ```console
  $ sandpit rm -f ID
  ```

When the file has no name that the daemon can read, the remove keeps the
rules and the secrets of that name. A warning then lists the names that have
rules or secrets, but no sandbox. A new sandbox with such a name gets them.
To remove them, run:

```console
$ sandpit policy rm --sandbox NAME
$ sandpit secret ls
$ sandpit secret rm SECRET --sandbox NAME
```

## The libkrun backend does not work

With the backend `auto`, the daemon uses gVisor when the libkrun backend
does not work. `sandpit inspect NAME` shows the backend of a sandbox.

1. Run `sandpit doctor`, and read the lines `/dev/kvm` and
   `backend libkrun`. The line `backend libkrun` gives the reason.
2. If the host has no `/dev/kvm`, turn on hardware virtualisation in the
   firmware. In a virtual machine, turn on nested virtualisation.
3. If your user cannot open `/dev/kvm`, add your user to the `kvm` group.
   Then log out and log in again:

   ```console
   $ sudo usermod -aG kvm "$(id -un)"
   ```

4. If a file of the libkrun backend is missing, install it. See
   [The files of the libkrun backend](install.md#the-files-of-the-libkrun-backend).
5. On Ubuntu 23.10 and later, install the AppArmor profile. See
   [User namespaces are blocked](#user-namespaces-are-blocked).
6. If the reason names a network interface in the network namespace of the
   helper, a module of the kernel makes this interface in each new
   namespace. For a tunnel module, turn this off:

   ```console
   $ sudo sysctl -w net.core.fb_tunnels_only_for_init_net=1
   ```

7. Restart the daemon:

   ```console
   $ sandpit daemon restart
   ```

The daemon keeps the result of the check of a backend for 15 seconds when
the backend does not work, and for 10 minutes when it works. `sandpit
doctor` starts a new check, and the next create uses its result.

A sandbox keeps the backend of its create. A sandbox that the daemon made
on gVisor stays on gVisor. To use libkrun for the same workspace and agent,
remove the sandbox with `sandpit rm NAME`, then make a new one. The remove
also removes the disk of the sandbox.

### The disk of a microVM is full

Programs in the sandbox get the error "No space left on device", and the
sandbox continues to run. The disk of a microVM sandbox has the size of its
disk limit.

1. Remove files in the sandbox, for example Docker images:

   ```console
   $ sandpit exec NAME -- docker system prune
   ```

2. To get a larger disk, change the limit, and restart the sandbox. The
   files stay:

   ```console
   $ sandpit update NAME --disk 128GiB
   $ sandpit restart NAME
   ```

## macOS does not let Sandpit read a folder

macOS protects the folders Documents, Desktop, Downloads, iCloud Drive and
the external disks. The first time that a sandbox uses such a folder, macOS
asks you for permission. When you refuse, or when nobody can see the
question, the start of the sandbox stops with "macOS does not let Sandpit
read".

macOS gives the permission to the app that starts the daemon. The name in the
list depends on how the daemon starts:

| How the daemon starts | Name in the list |
| --- | --- |
| `sandpit daemon start` in a terminal | The terminal app, for example Terminal or iTerm, or the editor with the terminal |
| [At login](desktop.md#start-the-daemon-at-login), as a launchd agent | `sandpitd` |
| From the desktop app | Sandpit |

To give the permission:

1. Open **System Settings > Privacy & Security > Files and Folders**.
2. Find the name of the table in the list, and turn on the folder.
3. If the name is not in the list, open **Full Disk Access** and add the app,
   or add `sandpitd`.
4. Restart the daemon with `sandpit daemon restart`.

You can also move the project to a folder that macOS does not protect, for
example `~/Projects`.

## macOS does not let a sandbox use the local network

macOS 15 and later ask you for permission before a program connects to
another computer in your local network, for example to a model server or a
Git server. The sandboxes connect through the daemon, so the daemon needs the
permission. Without it, the connection fails, usually with the text `no route
to host`. The internet and the servers on your Mac work.

A daemon that you started in the Terminal app of macOS, or over SSH, needs no
permission. For a daemon that you started in another terminal app, give the
permission to that app. For a daemon that starts at login, or that the desktop
app started:

1. Open **System Settings > Privacy & Security > Local Network**.
2. Turn on **Sandpit** or `sandpitd`.
3. Restart the daemon with `sandpit daemon restart`.

If no name is in the list, connect to the server from a sandbox again. macOS
adds the name at the first connection. The network policy of the sandbox must
also allow the server. See
[A connection is blocked in the sandbox](#a-connection-is-blocked-in-the-sandbox).

## The openvmm backend does not work on Windows

On Windows, the daemon has only the openvmm backend. When it does not
work, no sandbox can start. Run `sandpit doctor`, and read the lines
`whp`, `backend openvmm`, `openvmm`, `guest kernel` and `jail`. See
[Check the host on Windows](install.md#check-the-host-on-windows).

### The Windows Hypervisor Platform is off

| Message of `sandpit doctor` | What to do |
| --- | --- |
| "the Windows Hypervisor Platform is not installed" | Turn on the Windows feature "Windows Hypervisor Platform". Then restart Windows. See [Turn on the Windows Hypervisor Platform](install.md#turn-on-the-windows-hypervisor-platform). |
| "the Windows Hypervisor Platform is installed, but the hypervisor does not run" | Turn on the virtualisation support of the processor (Intel VT-x or AMD-V) in the firmware settings. Then restart Windows. In a virtual machine, turn on nested virtualisation. |

To turn on the feature in PowerShell as an administrator:

```console
> Enable-WindowsOptionalFeature -Online -FeatureName HypervisorPlatform -All
```

The hint of the line `backend openvmm` is "Correct the problems. The
daemon has no other backend on Windows."

### A socket path is too long

The sockets of a sandbox are Unix sockets in the runtime folder. A Unix
socket path on Windows has at most 107 bytes. The socket of the guest
agent has at most 103 bytes. A long user name or a long
`%LOCALAPPDATA%` path can make the paths too long. The error is, for
example, "the runtime folder ... is too long: the socket path ... has more
than 107 bytes, which is too long for a Unix socket".

The default runtime folder is `%LOCALAPPDATA%\sandpit\run`, or the shorter
`%LOCALAPPDATA%\sp`. When the path is still too long:

1. Select a short path of a folder that does not exist yet, for example
   `C:\sp`. The daemon makes the folder with an access list for your user
   and LocalSystem only. It refuses a folder that exists and that other
   accounts can write to.
2. Set `SANDPIT_RUNTIME_DIR` to this path, for your user:

   ```console
   > [Environment]::SetEnvironmentVariable('SANDPIT_RUNTIME_DIR', 'C:\sp', 'User')
   ```

3. Open a new terminal, then restart the daemon:

   ```console
   > sandpit daemon restart
   ```

The CLI must use the same runtime folder as the daemon, because the name of
the API pipe comes from it.

### A folder has a comma in its path

OpenVMM cannot use a path with a comma, a semicolon or an equals sign.

- When the data folder or the runtime folder has one of these characters,
  the backend does not work. Set `SANDPIT_DATA_DIR` or
  `SANDPIT_RUNTIME_DIR` to another folder.
- When a workspace or a mount has a comma in its path, the create gives
  the hint "Use a folder with no comma in its path." Move the folder, or
  use a link to it with no comma.

### The disk of a sandbox cannot be made

The disk of a sandbox is a sparse file. The error "the file system cannot
make sparse files" tells that the data folder is not on an NTFS or ReFS
drive. Set `SANDPIT_DATA_DIR` to a folder on such a drive.

### Another process owns the named pipe

The error "another process ... owns the named pipe ..." tells that a
daemon already runs, or that another program made the pipe first. Stop the
other daemon with `sandpit daemon stop`. When the error names a process
that is not `sandpitd.exe`, stop that process. Then start the daemon again.

### Smart App Control blocks a program

Smart App Control of Windows 11 can block a program that has no trusted
signature. The release programs and `openvmm.exe` have an Authenticode
signature when the release had a code signing certificate. A program that
you built yourself, for example `openvmm.exe` from source, has no
signature.

- When `sandpit doctor` shows that `openvmm.exe` or `sandpit-vmm.exe`
  cannot start, check if Windows blocked the program.
- Use the signed programs of a release, or sign your own build with your
  code signing certificate.
- Set `microvm.openvmm_path` only to a program that Windows lets run.

## A rootless sandbox has no resource limits

The line `resource limits` of `sandpit doctor` shows "not enforced on the
gvisor backend", and `sandpit inspect` shows `resource-limits` in `Limited`.
With no root, runsc cannot apply limits. The daemon uses a systemd user scope
for each sandbox. This needs:

- cgroup v2. Most distributions since 2021 use it. To check, run this
  command. The output must be `cgroup2fs`.

  ```console
  $ stat -fc %T /sys/fs/cgroup
  ```

- The daemon as the systemd user service:

  ```console
  $ sandpit daemon install
  ```

- The D-Bus user bus, and the systemd user manager on it. On Debian and
  Ubuntu, install the `dbus-user-session` package, then log out and log in
  again.
- The `cpu`, `memory` and `pids` controllers for the user manager. To check,
  run this command:

  ```console
  $ cat /sys/fs/cgroup/user.slice/user-$(id -u).slice/user@$(id -u).service/cgroup.controllers
  ```

  If a controller is missing, add a drop-in file for `user@.service` as
  root:

  ```console
  $ sudo mkdir -p /etc/systemd/system/user@.service.d
  $ printf '[Service]\nDelegate=cpu memory pids\n' | sudo tee /etc/systemd/system/user@.service.d/delegate.conf
  $ sudo systemctl daemon-reload
  ```

  Then log out and log in again.

A sandbox gets its limits when it starts. After you fix the host, restart
the sandboxes. When the daemon cannot put a sandbox in its scope, or cannot
check the limits of the scope, the sandbox starts with no limits. The daemon
log then has a warning, and `sandpit inspect` shows `resource-limits` in
`Limited` until a start applies the limits.

## The template pull fails

1. Check the network of the host. The daemon pulls on the host, not in the
   sandbox.
2. For a private registry, log in with your usual tool, for example
   `docker login registry.example.com`. The daemon uses the Docker
   credential helpers and `~/.docker/config.json` of the host.
3. Behind a company proxy, make sure that the daemon knows the proxy. A
   service of your user does not get `HTTPS_PROXY` of your shell. Run
   `sandpit setup` in a shell that has this variable, or set the proxy
   yourself:

   ```console
   $ sandpit settings set network.upstream_proxy http://proxy.example.com:3128
   ```

   The pulls and the traffic of the sandboxes then use this proxy. If the
   proxy signs the TLS connections with its own CA, also set
   `network.upstream_ca_file` and restart the daemon. For the hosts that need
   no proxy, set `network.no_proxy`:

   ```console
   $ sandpit settings set network.no_proxy intranet.example.com 10.0.0.0/8
   ```

   `sandpit doctor` shows the proxy that the daemon uses. If your company has
   its own registry for public images, see
   [Pull through the registry of your company](templates.md#pull-through-the-registry-of-your-company).
4. The host must resolve each name that a sandbox sends to the proxy.
   The daemon refuses a name that the host cannot resolve, because it must
   check the addresses of the name first. If only the proxy resolves
   external names in your network, see
   [Networks where only the proxy resolves names](network-policy.md#networks-where-only-the-proxy-resolves-names).

## The first run of an agent takes some time

The first `sandpit run AGENT` or `sandpit create AGENT` makes the official
template of the agent on your computer. The command shows the downloads,
for example "create: downloading @openai/codex 0.172.0-linux-x64: 47.5 MiB
of 166.3 MiB (28%)". This is correct. Sandpit does not publish the agent
templates. See
[Agent templates on first use](templates.md#agent-templates-on-first-use).

- The first agent also downloads the base template: 256 MB for x86-64. The
  next agents use the same files. With `--template full`, the download is
  larger. With `--template slim`, it is smaller. See
  [Base templates](templates.md#base-templates).
- When a second command needs the same template, it waits for the first
  one, and shows the same progress.
- To make the template before you need it, run for example
  `sandpit template build --official claude-code`.

## The daemon cannot make an agent template

The error starts with "cannot make the official template NAME". The daemon
downloads the files on the host, not in the sandbox. Thus the network
policy has no effect on these downloads.

| Error | Solution |
| --- | --- |
| `cannot download PACKAGE from HOST` | Make sure that the host can connect to HOST on port 443. Behind a company proxy, set `HTTPS_PROXY` and `NO_PROXY` for the daemon, not only for the shell. See [Settings in the daemon environment](configuration.md#settings-in-the-daemon-environment). |
| `x509: certificate signed by unknown authority` | A proxy or a firewall in your network makes its own certificates. Add its CA certificate to the trusted certificates of the host, and start the daemon again. |
| `HOST sent the HTTP status 403` or `407` | A proxy or a firewall refuses the download. Allow [the hosts of the template](templates.md#hosts-of-the-agent-packages). |
| `HOST sent the HTTP status 404` | The vendor removed this version. Upgrade Sandpit, or [select another version](templates.md#agent-versions). |
| `the download of PACKAGE from HOST does not have the pinned checksum` | A proxy or a filter in the network changed the file. The daemon did not use it. Try again in another network. |
| `not enough free disk space` | Free some disk space. `sandpit df` shows what Sandpit uses. |
| `the registry does not have this image` for a base image | The registry removed the image that this Sandpit version pins, or a mirror does not have it. Upgrade Sandpit. Or get the newest image with the command in the hint, for example `sandpit template pull docker`, then try again. |
| Another error about the base image | See [The template pull fails](#the-template-pull-fails). |

After you fix the problem, run the command again. The daemon does not
download the layers of the base template again that it has.

`the official template NAME is not on this host` means that the name comes
from another Sandpit version or another base template, for example in a
script. Use the name of the agent and no `--template`, or select a base
template with its name, for example `--template docker`.

These errors are about [a version of an agent](templates.md#agent-versions)
that is not the pinned version:

| Error | Solution |
| --- | --- |
| `cannot get the newest version of AGENT` | Make sure that the host can connect to the host in the error on port 443. To use the version that the Sandpit project tested, run `sandpit agent update AGENT --version pinned`. |
| `api.github.com sent the HTTP status 403` or `429` | GitHub limits the number of requests from one IP address. Try again in one hour. |
| `the vendor has no version X of AGENT` | Check the version number. For the newest version, run `sandpit agent update AGENT`. |
| `the vendor changed the files of AGENT X` | The vendor gives other checksums than before for this version. Do not use the version. Run `sandpit agent update AGENT --version pinned`. |
| `this version of Sandpit cannot make a template with AGENT X` | This version of the agent has other packages. Upgrade Sandpit, or use the pinned version. |
| `the metadata of AGENT X is not valid` | A proxy or a filter in the network can change the answer of the vendor. Try again later, or in another network. |

When a new version of an agent does not work in a sandbox, go back to the
pinned version with `sandpit agent update AGENT --version pinned`. Then
remove the sandbox and make it again.

`the daemon has version X, which cannot make the official templates of this
CLI` means that an old daemon still runs after an update of Sandpit. Start
it again:

```console
$ sandpit daemon restart
```

## A template build fails

- **The build cannot get an image or a package.** Read the hint after the
  build output. It names the hosts that the network policy blocked, and the
  command that allows them. A host with `(rule ...)` has a rule that denies
  it. To see the rule, run `sandpit policy ls`.
- **A step uses old data.** Run the build again with `--no-cache`. For a new
  `FROM` image, use `--pull`.
- **The builder sandbox does not work any more.** Remove the build cache with
  `sandpit template cache prune`, then build again.
- **`the daemon ended the build, because the CLI did not renew its lease`.**
  The CLI did not run for 60 seconds, for example after Ctrl-Z or when the
  computer was asleep. Run the build again. The steps that worked are in the
  build cache.
- **`the image has the value of a build secret`.** A step wrote the value of
  `--secret` to the image. See
  [Give a secret to a build](templates.md#give-a-secret-to-a-build).

## A connection is blocked in the sandbox

A program in the sandbox can show `403`, `Blocked by Sandpit policy`,
`access denied` or `Could not resolve host`. See
[A blocked connection in the sandbox](network-policy.md#a-blocked-connection-in-the-sandbox).

1. Find the blocked hosts and the commands that allow them:

   ```console
   $ sandpit policy log --summary --decision deny --sandbox NAME
   ```

2. Check the decision for the URL:

   ```console
   $ sandpit policy check https://api.example.com/ --sandbox NAME
   ```

3. Add a rule if the agent needs the host:

   ```console
   $ sandpit policy allow network api.example.com --sandbox NAME
   ```

   If the hosts are for a common tool, allow its group in place of each
   host. `sandpit policy groups` lists the groups.

Other reasons:

| Problem | Reason | Solution |
| --- | --- | --- |
| `Could not resolve host` | The DNS filter answers `NXDOMAIN` for names that no allow rule can match. | Add an allow rule for the name. |
| A `mongodb+srv://` URL does not work | The SRV record gives other host names, and each one needs a rule. With approvals on, a name with no rule gets no SRV record. | Allow the cluster and its servers, for example `**.abc12.mongodb.net:27017`. See [Other DNS records](network-policy.md#other-dns-records). |
| IPv6 does not work | The sandbox has no IPv6 route. DNS gives only IPv4 addresses. | Use IPv4. |
| `ping` does not work, and the rule ID is `builtin:icmp-blocked` | The gateway blocks ICMP. This also applies to containers in the sandbox. | Use a TCP check, for example `curl`. |
| A UDP protocol does not work, and the rule ID is `builtin:udp-blocked` | The gateway blocks UDP other than DNS. The program gets "connection refused". QUIC clients use TCP. | Use a TCP protocol. |
| `host.docker.internal` does not work | It is another name of `host.sandpit.internal`, and each port needs a rule. | Run `sandpit policy allow network host.docker.internal:PORT --sandbox NAME`. |
| `localhost` of the host does not work | The sandbox has its own loopback interface. | Use `host.sandpit.internal:PORT` and a rule. See [Host services](network-policy.md#host-services). |
| The agent cannot use Ollama or another model server of the host | The agent uses `localhost`, or the sandbox has no rule for the server. | Make the sandbox with `--provider` and `--model`. See [Local models](local-models.md). |
| A private address does not work | The gateway blocks private ranges. A host name rule cannot open them. | Add an IP or CIDR rule. |
| The rule ID is `builtin:published-port` | The destination is the host address of a published port of a sandbox. No rule can open it, because there is no route between sandboxes. | In the sandbox that publishes the port, connect to the guest port on `127.0.0.1`. See [Published ports of other sandboxes](network-policy.md#published-ports-of-other-sandboxes). |

`sandpit policy check` uses the rules only. It does not know the published
ports. It can show `allow` for a destination that the gateway refuses with
`builtin:published-port`.

## TLS errors on intercepted hosts

The gateway decrypts TLS for hosts with a credential binding or an HTTP
rule. For these hosts, the guest must trust the Sandpit CA. `sandpit-init` adds
the CA to the system bundle, and sets `NODE_EXTRA_CA_CERTS`,
`SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE`, `CURL_CA_BUNDLE` and
`GIT_SSL_CAINFO`.

Some programs use their own trust store or pin their certificates:

- For the Java packages of Debian, Ubuntu and Alpine, `sandpit-init` adds
  the CA to the Java key store. It does this in the background after the
  first start, and it can take some seconds. For another JVM, import
  `/.sandpit/ca.pem` into the key store in the sandbox:

  ```console
  $ sudo keytool -importcert -noprompt -cacerts -alias sandpit -file /.sandpit/ca.pem
  ```

- For a program that pins its certificates, remove the HTTP rule for its
  host. A host with a credential binding is always intercepted.
- A program that replaces `SSL_CERT_FILE` or the other variables does not
  see the Sandpit CA. Do not change these variables in your scripts.
- For containers and image builds in the sandbox, see
  [HTTPS fails in a container](#https-fails-in-a-container).

If the upstream server uses a company CA, for example behind a TLS proxy,
set `network.upstream_ca_file` with `sandpit settings set`. Then restart the
daemon and restart the sandbox. The gateway and the guests trust the certificates
of this file.

## The agent says that its API key is not valid

1. Check that the secret exists, and read its state:

   ```console
   $ sandpit secret ls
   ```

2. Set the secret if it is missing, for example with
   `sandpit secret set anthropic`. If the state is `refused`, the server
   refused the value. Make a new key at the service, and set the secret
   again. To check a value, use `sandpit secret verify anthropic`. See
   [Check a secret](credentials.md#check-a-secret).
3. Start the agent again. A running sandbox gets the placeholder of a new
   service at once, but an agent reads its credential only at its start.
   Exit the agent, then run:

   ```console
   $ sandpit attach NAME
   ```

   If `sandpit secret set` tells you that the sandbox gets the credential at
   its next start, restart the sandbox:

   ```console
   $ sandpit stop NAME
   $ sandpit start NAME
   ```

4. Look for `credential-misuse` records in the policy log. The gateway
   blocks a request that sends the placeholder to a host outside its
   service, for example to a custom base URL. Use the default API host of
   the service. For a host that has no built-in service, make a custom
   secret. See [Custom secrets](credentials.md#custom-secrets).
5. For `copilot`, set the `copilot` secret. The `copilot` service never
   uses the `github` secret. See
   [GitHub Copilot CLI](credentials.md#github-copilot-cli).

The key in the sandbox is always a placeholder, for example
`sk-ant-sandpit-...`. This is correct. The gateway writes the real key into
each request to the host of the service.

## The gateway refuses a key that I gave to the sandbox

The block page has the rule `builtin:only-injected`, or a request has no key
and the server answers 401. The setting `credentials.only_injected` is on.
Then the model APIs and the code hosts take only the credentials that
Sandpit writes.

- To use your own key, put it in the secret store. For example, run
  `sandpit secret set openai`. Then remove the key from the sandbox.
- If the page says that the agent of the sandbox does not use the service, a
  secret for the service has no effect. Make a custom secret for the host,
  for example with
  `sandpit secret set-custom my-openai --host api.openai.com`. Then start the
  agent again.
- To let the sandboxes use other keys with one host, add the host to
  `credentials.own_key_hosts`:

  ```console
  $ sandpit settings set credentials.own_key_hosts api.example.com
  ```

See [Keys that are not yours](network-policy.md#keys-that-are-not-yours).

## The agent does not know my instructions or skills

A sandbox does not see your home folder, so the agent does not find
`~/.claude/CLAUDE.md` or your skills.

1. Share them with a new sandbox:

   ```console
   $ sandpit run claude --name claude-skills --agent-config
   ```

2. Or share them with all sandboxes: set `agent_config: share` in
   `settings.yaml`, then stop and start the sandbox.
3. If an item is not there, read the warnings of the sandbox:

   ```console
   $ sandpit inspect claude-my-app
   ```

   A warning that starts with "Your configuration of the agent:" names the
   items that Sandpit did not copy, and gives the reason.

See
[Share your configuration of an agent](agents.md#share-your-configuration-of-an-agent).

## The agent forgot the conversation

A new start of the agent makes a new conversation. The old one is still on
the disk of the sandbox. To continue it:

1. End the agent, if it runs.
2. Run this command in the same folder:

   ```console
   $ sandpit run claude --continue
   ```

A sandbox that you removed has no conversations. See
[Continue the last conversation](agents.md#continue-the-last-conversation).

## An OAuth login needs a new login

The daemon refreshes the tokens of an OAuth login on the host. When the
provider refuses the refresh, the login needs a new login:

- The alert `oauth-needs-login` says "The OAuth login of service SERVICE
  (scope SCOPE) has expired, and Sandpit cannot refresh it. Log in again
  with: sandpit secret login SERVICE".
- The `EXPIRES` column of `sandpit secret ls` shows "login needed".
- Requests to the API host of the service get no token. The daemon log
  says "the OAuth record of service SERVICE is not valid, so the gateway
  writes no token; log in again".

Log in again. For a login in the scope of a sandbox, add `--sandbox`:

```console
$ sandpit secret login anthropic
$ sandpit secret login anthropic --sandbox claude-my-app
```

A running sandbox gets the new placeholders at once. See
[Token refresh](credentials.md#token-refresh).

## A login URL does not open in the browser

### No browser opens

For a login on the host, the CLI opens the browser. When it cannot, it
writes "Sandpit could not open a browser (...). Open the URL yourself."
Copy the URL into a browser on the same computer.

For a URL from a sandbox, the daemon opens the browser. When it cannot,
the browser shim writes "Sandpit could not open a browser on the host.
Open the URL of the page in a browser on the host." and the URL to stderr
in the sandbox.

| Cause | What to do |
| --- | --- |
| The daemon has no `DISPLAY` or `WAYLAND_DISPLAY`, for example a systemd user service that started before your desktop session. | Give the variables to the systemd user manager, then restart the daemon: `systemctl --user import-environment DISPLAY WAYLAND_DISPLAY` and `systemctl --user restart sandpitd`. |
| No program can open the URL. The daemon log says "no program on the host could open the URL". | Set `oauth.open_command` to the absolute path of your browser. See [OAuth and the browser shim](configuration.md#oauth-and-the-browser-shim). |
| The `BROWSER` variable of the daemon has an entry with a space or `%s`, for example a path in `C:\Program Files`. The daemon skips such an entry. | Set `oauth.open_command`. |
| On Windows, the program is a `.bat` or `.cmd` file. The error says that the program must be a `.exe` or `.com` file. | Set `oauth.open_command` to a `.exe` program. |
| The sandbox started with `oauth.browser_shim: false`. | Set `oauth.browser_shim: true`, then stop and start the sandbox. |

In an SSH session, or on Linux with no `DISPLAY` and no `WAYLAND_DISPLAY`,
`sandpit secret login` uses the manual or the device login by default. Then
it opens no browser.

### Sandpit refuses the login URL of an agent

The terminal of the agent shows a message of Sandpit with the reason and a
command for the host.

1. Run the command on the host, for example:

   ```console
   $ sandpit secret login anthropic
   ```

2. Exit the agent.
3. Start the agent again with `sandpit attach NAME`.

When the reason is a network rule, `sandpit policy ls` shows the rules. A
login on the host does not use the network rules of the sandbox.

### The port of the login is in use

Some logins use a fixed loopback port for the redirect of the browser.

- For a login on the host, the error is "the loopback port of the login is
  in use on the host: port 1455 or 1457; stop the program that uses the
  port, or log in with another method". The `openai` login uses these
  ports. A Codex login that runs on the host is often the cause. Stop that
  program, or use `--method device`.
- For a login in a sandbox, the shim writes "Sandpit did not open the
  login URL, because it could not forward the login redirect to the
  sandbox: the host port N is in use, or the sandbox cannot forward it
  now". Stop the program that uses port N on the host. A sandbox can have
  at most 2 open redirect forwards. Wait until a forward closes, or stop
  and start the sandbox.

The `anthropic` and `google` logins on the host use a free port.

### The URL needs an approval

A URL from a sandbox that is not a login URL of a service of the sandbox
needs an approval. With approvals off, it does not open. See
[Approvals of URLs](network-policy.md#approvals-of-urls).

## A custom secret does not reach the server

The server gets the placeholder, for example `sandpit-cs-...`, and not the
value.

1. Check the definition. `sandpit secret ls` shows the hosts, the places
   and the guest variables of each custom secret:

   ```console
   $ sandpit secret ls
   ```

2. Make sure that the program sends the request over HTTPS to a host of
   the secret. The gateway replaces the placeholder only there. A
   placeholder in a plain HTTP request, or in a request to another host, is
   misuse, and the gateway blocks the request.
3. Make sure that the placeholder is in a place of the secret. By default,
   this is only a header value. When the program sends the key in the query
   or in the body, the gateway blocks the request with the rule
   `builtin:credential-place`. To add the place, use for example
   `sandpit secret set-custom stripe --in header,query --keep-value`. The
   gateway does not change the URL path, the header names or a compressed
   body. See
   [Places of a custom secret](credentials.md#places-of-a-custom-secret).
4. Start the program again after a new custom secret, new variables or a new
   prefix. A running sandbox gets the variables and the placeholder at
   once, but a program that runs keeps the variables of its start. For the
   agent, exit it, then run:

   ```console
   $ sandpit attach NAME
   ```

5. Make sure that the network policy allows the host.
   `sandpit secret set-custom` warns when it does not.

A blocked request gives a `credential-misuse` record in the policy log, with
the name of the custom secret, for example "custom secret stripe". The
record never contains the value.

## Files in the workspace belong to another user

On the gVisor backend, files that root makes in the sandbox belong to a
subordinate ID of your user on the host. When the sandbox stops, Sandpit makes
you the owner of the files of root. Files of other users of the sandbox stay as
they are.

To take all files of a folder, run this command on the host. It also works when
the sandbox is gone:

```console
$ sandpit fix-ownership PATH
```

While the sandbox runs, you can also change the owner in the sandbox:
`sudo chown -R agent: PATH`.

Use the `agent` user in the sandbox for work in the workspace. Use `sudo`
only to install packages.

On the libkrun backend with a rootless daemon, the files that root and
`agent` make in the workspace belong to your user on the host. A write by
another guest user, or by a process with another group ID, gives the error
"Operation not permitted". See
[File ownership](workspaces.md#file-ownership).

A daemon that runs as root gives the sandbox no user namespace. The files
that root makes in the sandbox then belong to root on the host, and can be
setuid programs. `sandpit inspect` shows `file-ownership` in `Limited`. Do
not run such a file on the host. Find the setuid and setgid files in the
workspace with `find PATH -perm /6000`. Run the daemon as your user; see
[Start the daemon](install.md#start-the-daemon).

## The agent cannot read its own files in a microVM

In a microVM, the `agent` user has the user ID of your user on the host. An
earlier version of Sandpit gave this ID only to the folders in the home folder
of the agent, and not to the files. When your user ID is not 1000, or after a
`sandpit move`, a program then gets the error "Permission denied" for a private
file.

A new sandbox does not have this problem. To repair a sandbox that you made
with the earlier version, run this command one time while the sandbox runs:

```console
$ sandpit exec -u root NAME -- find /home/agent -xdev -nouser -exec chown -h agent: {} +
```

The command changes only files whose owner is not a user of the sandbox. It
does not go into a workspace or a mount below the home folder.

## I cannot remove the Sandpit data folder

On the gVisor backend, files that the guest made as root belong to your
subordinate IDs, so `rm` shows "Permission denied" for them. The commands of
Sandpit remove them with the correct IDs:

- To remove everything, run `sandpit uninstall`. See
  [Remove Sandpit](install.md#remove-sandpit).
- To remove one sandbox or one template, run `sandpit rm NAME` or
  `sandpit template rm REF`.
- When you removed a part of the folder with `rm`, start the daemon with
  `sandpit daemon start`. At its start, the daemon removes the files of
  sandboxes and templates that it does not know.

If a folder stays, for example because the range of your subordinate IDs
changed, remove it with `sudo rm -rf`.

## A feature works only partly

The first `sandpit run` or `sandpit create` on a computer can show this
warning: "these features work only partly on the gvisor backend: docker,
file-ownership". The names come from the backend and from your host. Your
sandbox works. The warning tells you which function has a limit, so that you
do not look for an error in your project.

The CLI shows the warning one time, and again when the list changes. To see
the list of a sandbox, run `sandpit inspect NAME` and look at `Limited`. To
see the list of each backend, run `sandpit doctor`.

| Feature | What it means | More information |
| --- | --- | --- |
| `docker` | Docker works in the sandbox, but some builds fail on gVisor. | [Docker in the sandbox fails](#docker-in-the-sandbox-fails) |
| `docker-network` | Containers on a bridge network cannot connect out. | [Containers on a bridge network cannot connect out](#containers-on-a-bridge-network-cannot-connect-out) |
| `file-events` | A file watcher in the sandbox can miss changes that you make on the host. | [A file watcher misses changes on the host](#a-file-watcher-misses-changes-on-the-host) |
| `file-ownership` | The daemon runs as root, so files that root makes in the sandbox belong to root on the host. | [Files in the workspace belong to another user](#files-in-the-workspace-belong-to-another-user) |
| `helper-jail` | The helper process of the sandbox has fewer restrictions on the host. | [The kernel has no Landlock](#the-kernel-has-no-landlock) |
| `resource-limits` | The CPU and memory limits do not apply. | [A rootless sandbox has no resource limits](#a-rootless-sandbox-has-no-resource-limits) |

A driver plug-in can add other names. The microVM backend has fewer limits.
On Linux, it needs KVM. See
[The libkrun backend does not work](#the-libkrun-backend-does-not-work).

## Docker in the sandbox fails

### The sandbox has no Docker Engine

The `docker` command says "this sandbox has no Docker Engine". The sandbox
uses the base template `slim`, which does not have it. `slim` is not the
default: `--template`, `settings.yaml` or a custom template selected it.

- To add Docker Engine to this sandbox, run `sudo sandpit-add-docker` in the
  sandbox. From the host, run
  `sandpit exec -u root NAME -- sandpit-add-docker`. The network policy must
  allow `download.docker.com:443` and `deb.debian.org:80`. The `balanced`
  preset allows them.
- To make a new sandbox with Docker Engine, use `--template docker`. To do
  this for all new sandboxes, remove `slim` from `templates.base_image` and
  `agents` in `settings.yaml`.

See [Docker in a sandbox of the slim template](templates.md#docker-in-a-sandbox-of-the-slim-template).

### Builds and container options fail

Docker in a gVisor sandbox works with extra `runsc` settings, and some
builds and container options fail. `sandpit inspect` shows `docker` in the
list of limited features.

- Look at the `dockerd` errors in the sandbox, in `/var/log` or in the
  output of the Docker command.
- Build images on the host, then pull them into the sandbox from a
  registry.
- Use the libkrun backend when the host has KVM. A microVM runs the full
  Docker Engine. See [Backend](concepts.md#backend).

### Containers on a bridge network cannot connect out

If `sandpit inspect` shows `docker-network` in the list of limited
features, containers on a Docker bridge network cannot connect out of the
sandbox, and Compose service names do not resolve. Containers with
`--network=host` still work. On gVisor, `sandpit-init` needs the
`iptables-legacy` programs of the template for the bridge networks. The
base templates `docker` and `full` have them.

Install `iptables-legacy` in the sandbox. The package stays on the sandbox
disk. On Debian and Ubuntu, install the `iptables` package. Most images have
no package lists, so get them first:

```console
$ sandpit exec -u root NAME -- apt-get update
$ sandpit exec -u root NAME -- apt-get install -y iptables
```

On Alpine, install the `iptables-legacy` package:

```console
$ sandpit exec -u root NAME -- apk add iptables-legacy
```

Some seconds later, the containers can connect out. You do not have to
restart the sandbox. `sandpit inspect` shows `docker-network` until the next
start of the sandbox.

If containers run during the installation, Compose service names still do not
resolve. Restart `dockerd` for this. This stops the containers that run:

```console
$ sandpit exec -u root NAME -- pkill dockerd
```

`dockerd` starts again at the next Docker command.

For new sandboxes, add the package to your template.

### Install Docker in a sandbox

When the template has no Docker Engine, install it in the sandbox:

- On Alpine, install `docker` and `iptables-legacy`:

  ```console
  $ sandpit exec -u root NAME -- apk add docker iptables-legacy
  ```

- On Debian and Ubuntu, install `docker.io` and `iptables`:

  ```console
  $ sandpit exec -u root NAME -- apt-get update
  $ sandpit exec -u root NAME -- apt-get install -y docker.io iptables
  ```

  On Debian 13 and later, also install `docker-cli` for the `docker`
  command.

Do not start `dockerd` yourself. Some seconds after the installation,
`sandpit-init` makes `/var/run/docker.sock`, and `dockerd` starts at the
first Docker command. The packages stay on the sandbox disk. For new
sandboxes, add the packages to your template.

A sandbox that you made with `docker: false` in `settings.yaml` does not
start `dockerd`. Set `docker: true`, then make a new sandbox.

### HTTPS fails in a container

Each container, and each `RUN` step of an image build, gets the Sandpit CA
and the same CA variables as the sandbox. See
[Docker in the sandbox](concepts.md#docker-in-the-sandbox). A program in a
container can still give a certificate error on an
[intercepted host](#tls-errors-on-intercepted-hosts):

- The program does not read the CA variables, or it has its own trust
  store. For Java, import the certificate when the container starts:

  ```console
  $ keytool -importcert -noprompt -cacerts -alias sandpit -file /dev/.sandpit/sandpit-ca.crt
  ```

- The container or the image sets one of the CA variables to its own file.
  Sandpit does not change this value. Remove the variable in the sandbox,
  or add `/dev/.sandpit/sandpit-ca.crt` to your file when the container
  starts.
- The container started before the sandbox had this function. Stop and start
  the sandbox, then start the container again.
- The build runs in a BuildKit container, for example of
  `docker buildx create`. That container has its own runtime, so its `RUN`
  steps do not get the Sandpit CA. Use the default builder:
  `docker buildx use default`.
- The container uses another runtime than `runc`, or it has its own `/dev`
  folder.
- The setting `docker_container_ca` is `false`. Set it to `true` in
  `settings.yaml`, then stop and start the sandbox.

Look for the reason in `/var/log/sandpit-dockerd.log` in the sandbox.

An image with no CA certificates gets the public CA certificates of the
sandbox. Outside of the sandbox, HTTPS fails in a container of such an
image. Install the CA certificates in your image, for example with the
package `ca-certificates`.

### Other Docker problems

- `ping` from a container does not work. The gateway blocks ICMP, and the
  source NAT rule of the guest changes only TCP and UDP.
- On gVisor, a container start can fail, rarely, with the error
  "bind-mount /proc/PID/ns/net -> /var/run/docker/netns/ID: no such file or
  directory". Start the container again. `docker compose up` starts only
  the services that do not run.
- On gVisor, `docker build` can stay at "exporting layers" for some time.
  gVisor does not have the file attributes that BuildKit needs for its fast
  method. BuildKit then compares all the files of the image for each new
  layer. Use a small base image and few `RUN` and `COPY` steps, or use a
  microVM backend.

## A sandbox stops when I do not use it

`sandpit ls --all` shows the state `stopped (idle timeout)`. The sandbox has an
idle timeout, and nobody used it for that time. The disk stays. Start the
sandbox again with `sandpit start NAME`. To change the time, or to turn it off:

```console
$ sandpit update NAME --idle-timeout 8h
$ sandpit update NAME --idle-timeout off
```

See [Idle timeout](concepts.md#idle-timeout) for how the daemon measures the
use.

## An agent stops its work while my Mac sleeps

A Mac that sleeps also pauses its sandboxes. The agent goes on when the Mac
wakes up, but its connections can be closed by then. To keep the Mac awake
until the agent finishes, run this command in a second terminal:

```console
$ caffeinate -i sandpit wait NAME
```

A MacBook also sleeps when you close the lid.

## A sandbox uses more CPU or memory than its limits

On the gVisor backend, the CPU, memory and process limits of a sandbox need
cgroups:

- As root, `runsc` applies the limits. It must be able to write to the
  cgroup file system. In a container, mount `/sys/fs/cgroup` read-write.
- Rootless, the daemon puts each sandbox in a systemd user scope with the
  limits. See
  [A rootless sandbox has no resource limits](#a-rootless-sandbox-has-no-resource-limits).

When the limits do not apply, a sandbox can use all the CPUs and all the
memory of the host. The disk limit still applies, because the daemon checks
the disk use and stops a sandbox above its limit. Sandpit tells you when the
limits do not apply:

- `sandpit doctor` shows `warn` for the `resource limits` check.
- `sandpit create` and `sandpit run` show a warning one time, and `sandpit
  inspect` shows `resource-limits` in the list of limited features. See
  [A feature works only partly](#a-feature-works-only-partly).

The microVM backends apply the CPU and memory limits in the virtual
machine, and need no cgroups.

## The disk of the host is full

The templates, the disks of the sandboxes and the cache of the registry
mirror are in the data folder of Sandpit. When its disk has no free space, a
sandbox cannot start, and a command that writes a file shows this error:

```text
Error: sandbox NAME did not start: the disk of the host is full: ...
```

The daemon also starts and works with a full disk, so that you can remove
sandboxes and templates. `sandpit doctor` shows the free space in the line
`disk space`: `warn` below 10 GiB, and `fail` when the disk is full.

1. See what Sandpit uses:

   ```console
   $ sandpit df --verbose
   ```

2. Free some space. These commands do not remove your work:

   - `sandpit template prune` removes the files that a pull left when it
     stopped. With `--all`, it also removes each template that no sandbox uses.
     The next sandbox that needs such a template pulls or builds it again.
   - `sandpit template cache prune` removes the build cache. The next build
     takes longer.
   - `sandpit template rm REF` removes one template that no sandbox uses.

   These commands remove data that you cannot get back:

   - `sandpit rm NAME` removes a sandbox with its disk.
   - `sandpit prune` removes all stopped sandboxes with their disks. It
     shows their names and asks first. `sandpit prune --filter until=7d`
     removes only the sandboxes that nobody used for 7 days. `--dry-run` shows
     what goes, and removes nothing.

   You can also delete files in a sandbox that runs, or free space outside
   Sandpit.

3. Start the sandbox again:

   ```console
   $ sandpit start NAME
   ```

The daemon sends a `host-disk` alert when less than 10 GiB is free, before
the disk is full. It sends the next alert only after the free space was good.

While the disk is full, the daemon cannot write its state and its log. It
writes the state again at the next change. When the first start of a new
install finds a full disk, the daemon stops: free some space, then run
`sandpit daemon start` again.

The disk limit of a sandbox does not look at the free space of the host. If
the disk of the host is small, set a smaller `resources.disk` in
[settings.yaml](configuration.md).

## A sandbox stops at its disk limit

On the gVisor backend, the daemon stops a sandbox whose disk uses more than
its limit. `sandpit ls --all` then shows the state `stopped (disk limit)`.
The daemon sends a `disk-usage` alert at 80 and 90 percent of the limit, and
a `disk-limit` alert when it stops the sandbox. The sandbox keeps its disk.

1. Start the sandbox again:

   ```console
   $ sandpit start NAME
   ```

   The sandbox can now write a small margin: 5 percent of the limit, at
   least 64 MiB and at most 1 GiB. The daemon stops the sandbox again when
   it writes more. `sandpit inspect NAME` shows the disk use and that value.

2. Delete files in the sandbox, for example Docker images:

   ```console
   $ sandpit exec NAME -- docker system prune
   ```

   When the disk use is not above the limit any more, the limit applies
   again. The daemon can need 30 seconds to see it.

3. If you need the files, copy them to the host:

   ```console
   $ sandpit cp NAME:/home/agent/results .
   ```

4. If the work needs a larger disk, set a larger limit. It applies at once:

   ```console
   $ sandpit update NAME --disk 128GiB
   ```

`sandpit df` shows the disk use of all sandboxes. On the microVM backends,
see [The disk of a microVM is full](#the-disk-of-a-microvm-is-full).

## A sandbox stops at its memory limit

On the gVisor backend, the kernel of the host stops a process of the sandbox
when the sandbox needs more memory than its limit.

The daemon sends a `memory-usage` alert before this, when the sandbox uses 90
percent of its limit. A fast increase can reach the limit before the alert.

Most often, it stops one program, and the sandbox continues to run. The
program ends with the exit code 137. `sandpit exec` then shows this message:

```text
Warning: the kernel of the host stopped a process in sandbox NAME while the command ran, because the sandbox needed more than its memory limit of 4 GiB. ...
```

`sandpit inspect NAME` shows the number of the stopped processes in the row
`Memory stops`. Use less memory, or set a larger limit (steps 2 and 3).

The kernel can also stop the sandbox, with all its processes.
`sandpit ls --all` then shows the state `stopped (memory limit)`, and a
running `sandpit exec` or `sandpit attach` ends with this message:

```text
Error: sandbox NAME stopped before the command exited: the sandbox needed more than its memory limit of 4 GiB, so the kernel of the host stopped it; ...
```

The sandbox keeps its disk. The files outside the workspace stay.

1. Start the sandbox again:

   ```console
   $ sandpit start NAME
   ```

2. Use less memory. For example, run fewer build jobs or fewer tests at the
   same time.

3. If the work needs more memory, set a larger limit. A sandbox that runs
   gets it at its next start:

   ```console
   $ sandpit update NAME --memory 8GiB
   $ sandpit restart NAME
   ```

   To set the limit for all new sandboxes, change `resources.memory` in
   [settings.yaml](configuration.md).

The state `stopped (host memory)` has another cause: the sandbox was below
its limit, but the host had no free memory. Close other programs or stop
other sandboxes, then start the sandbox again.

In a microVM, the kernel of the guest stops one process, and the sandbox
continues to run. The process then ends with the exit code 137. Sandpit does
not show the reason.

## The kernel has no Landlock

The helper of each sandbox restricts itself with Landlock and seccomp.
Landlock needs Linux 5.13 or later, with `landlock` in the list of security
modules. To check, run this command. The output must contain `landlock`.

```console
$ cat /sys/kernel/security/lsm
```

- Rootless, a sandbox starts with seccomp only. The helper then has the
  file access of your user. `sandpit doctor` shows `helper-jail` in the
  list of features that work only partly, and `sandpit inspect` shows it
  in `Limited`.
- As root, the gVisor and libkrun backends are not available, and
  `sandpit doctor` shows "the kernel has no Landlock". Run the daemon as
  your user, or turn on Landlock.

To turn on Landlock, add `landlock` to the `lsm=` boot option of the kernel,
for example `lsm=landlock,lockdown,yama,apparmor,bpf`. Keep the other
modules of the current list. Then restart the host.

## SSH agent forwarding does not work

1. Check the SSH agent of the host:

   ```console
   $ sandpit doctor
   ```

   The `ssh agent` check shows the socket that the daemon uses, and a
   `Key:` line for each key. Follow its hint:

   | The check says | What to do |
   | --- | --- |
   | "found no SSH agent socket" | Start an SSH agent, or set `ssh_agent.socket` in `settings.yaml`. |
   | "The SSH agent has no keys" | Add a key to the agent with `ssh-add`. |
   | "This shell uses another SSH agent" | The daemon does not read `SSH_AUTH_SOCK`. Set `ssh_agent.socket` to the socket of the agent of your shell. |
   | "found no usable SSH agent socket" | A socket fails the checks of the daemon: its owner, the owner of its folder, or the user of the agent process. Correct the socket, or use another agent. |

   See [The SSH agent socket of the host](credentials.md#the-ssh-agent-socket-of-the-host).

2. Check the settings of the sandbox. `sandpit inspect NAME` shows the
   `SSH agent:` row. With `off`, the sandbox has no `SSH_AUTH_SOCK`. The
   settings are fixed when you make the sandbox. To change them, remove the
   sandbox and make it again with `--ssh-agent` and `--ssh-key`.
3. In the sandbox, list the keys that the guest sees:

   ```console
   $ sandpit exec NAME -- ssh-add -l
   ```

   If a key is missing, compare its fingerprint and comment with the `Key:`
   lines of `sandpit doctor`. A `--ssh-key` value that matches no key is not
   an error.
4. If `ssh` says "agent refused operation", the signature was denied. With
   the approvals on, answer each signature in time. The default timeout is
   30 seconds. Watch for requests in a second terminal:

   ```console
   $ sandpit approvals --follow
   ```

5. Allow SSH to the server, for example
   `sandpit policy allow network github.com:22 --sandbox NAME`.

If the daemon log says that the guest agent does not support SSH agent
forwarding, restart the sandbox. A sandbox that started before an update of
Sandpit has the old guest agent.

## A file watcher misses changes on the host

The daemon replays host file events in sandboxes in direct mode. See
[File watchers](workspaces.md#file-watchers).

- The replay gives `IN_ATTRIB` and `IN_CLOSE_WRITE` events, not
  `IN_MODIFY`. Some tools ignore these events. Use the polling mode of the
  watcher, for example `CHOKIDAR_USEPOLLING=1`.
- If `sandpit inspect NAME` shows `file-events` in the limited features,
  the sandbox has more folders than the watch limit. See
  [Large workspaces](workspaces.md#large-workspaces).
- If the daemon log says "restart the sandbox to use file events", the
  sandbox has an old guest agent. Restart the sandbox.
- Check that `file_events.enabled` is not `false` in `settings.yaml`. A
  change applies at the next start of a sandbox.
- The replay gives file events only in direct mode.
- On macOS, `sandpitd` must be a cgo build. A `sandpitd` built with
  `CGO_ENABLED=0` gives no replay. See
  [Build the vz backend from source](install.md#build-the-vz-backend-from-source).

## A rename fails in review mode

In review mode, a rename of a folder that the host has fails with the
error "Invalid cross-device link" (`EXDEV`). The folder is in the lower
layer of the overlay, and the kernel does not move it to the upper layer.

- Most tools, for example `mv`, then copy the folder and remove the old
  folder. The diff shows the removal of the old folder and each entry of
  the new folder.
- A tool that does not copy fails. Copy the folder yourself, then remove
  the old folder.
- `git mv` of a folder is such a tool. Use `mv OLD NEW`, and then
  `git add -A`. Git finds the rename from the content of the files.

See [Limits of review mode](workspaces.md#limits-of-review-mode).

## Review mode refuses a change

`sandpit diff` marks a refused change with `x`, and apply never copies it.
The JSON output gives the reason. See
[Apply the changes](workspaces.md#apply-the-changes).

| Reason | What to do |
| --- | --- |
| "the overlay keeps the data of this entry in another place" or "a parent folder has an overlay redirect" | The kernel renamed a folder of the host in the overlay (an overlay redirect). Sandpit turns off this feature, so only a kernel that does not obey the setting does this. Copy the files in the sandbox to a new folder, and discard the refused change. |
| A path with a `.git` name | Apply never writes Git metadata. Commit in the sandbox and use clone mode, or apply the files and commit on the host. |
| A link out of the workspace, a FIFO, a socket or a device file | Discard the change. |

To remove a refused change from the diff, discard it:

```console
$ sandpit apply NAME PATH --discard
```

## A template save stops

### The save finds secret material

The error names the files and the kind of material, for example:

```console
Error: the disk of sandbox my-sandbox has secret material in 1 file: /home/agent/.config/tool/token (placeholder of the github service)
Hint: Remove these files in the sandbox, or exclude them with --exclude PATH.
```

1. Examine each file. The error never shows a value.
2. Remove the file in the sandbox, or exclude it:

   ```console
   $ sandpit template save my-sandbox my-template:1 --exclude '~/.config/tool'
   ```

3. Save again.

The save stops with exit code 125, and the daemon records no template. See
[Secret material](templates.md#secret-material).

### The save finds a renamed folder

The error "cannot save sandbox NAME: PATH: this kernel renamed a template
folder; Sandpit cannot save it" tells that the upper layer has an overlay
redirect. Sandpit turns off this overlay feature, so only a kernel that
does not obey the setting does this.

1. In the sandbox, copy the folder to a new path, and remove the old path.
2. Or exclude the path with `--exclude PATH`.
3. Save again.

## A checkpoint or a restore stops

| Message | What to do |
| --- | --- |
| "not enough free disk space to copy the disk of sandbox NAME" | A copy of the disk needs the size of the disk and 1 GiB. Remove checkpoints with `sandpit checkpoint rm`, or free disk space. On APFS, Btrfs and XFS, a checkpoint needs almost no space. |
| "the guest agent of sandbox NAME cannot pause its disk while it runs" | The sandbox started before an update of Sandpit. Stop it, then make the checkpoint. |
| "cannot pause the disk of a sandbox" | A program in the sandbox did not stop in time. Try again, or stop the sandbox first. |
| "the workspace PATH is too large" | Add the large folders to `.gitignore`, or save only the disk with `--only disk`. |
| "the copy of the workspace needs Git, and the daemon does not find it" | Install Git on the host. |
| "checkpoint NAME has a disk of another template" | The sandbox got a new template after the checkpoint. Restore only the files with `--only workspace`. |
| "The daemon stopped during the restore of the workspace." | The workspace can have files of two states. `sandpit inspect NAME` shows two commands: one completes the restore, and one goes back. |
| "the restore of a checkpoint of sandbox NAME did not finish" | Start the sandbox. The start completes the restore of the disk. |

See [Checkpoints and forks](checkpoints.md).

## The registry mirror is not available

When the cache of the mirror does not open at the start of the daemon, the
mirror is off. Sandboxes then pull images from the registries themselves.

- The daemon log says "the registry mirror is off, because its cache does
  not open; sandboxes pull images from the registries themselves". The log
  record also has the cause.
- The line `mirror` of `sandpit doctor` shows "not available".

To correct the problem:

1. Read the cause in the daemon log:

   ```console
   $ sandpit daemon logs
   ```

2. Correct the cause. For example, free disk space, or correct the owner
   and the mode of `<data>/mirror/`.
3. Restart the daemon.

Other values of the line `mirror`. At its end, the line also tells if the
mirror uses the registry credentials of the host:

| Value | Meaning |
| --- | --- |
| `on at URL; cache X of Y` | The mirror works. |
| `off; cache X of Y` | `mirror.enabled` is `false`. |
| `on at URL; no cache` | `mirror.max_size` is `0`. The mirror keeps nothing. |

A pull that fails with `DENIED` is a policy problem, not a mirror problem.
See [The mirror and the network policy](templates.md#the-mirror-and-the-network-policy).

## The guest agent of a sandbox is old

A sandbox keeps the guest agent of its start. After an update of Sandpit,
a running sandbox does not have a new feature until it starts again.

| Message | What to do |
| --- | --- |
| "the guest agent of sandbox NAME cannot read the changes of review mode" | Stop the sandbox, and start it again. |
| "the guest agent of sandbox NAME cannot write agent files" | Stop the sandbox, and start it again. The next start writes the files. |
| "the guest agent of the export VM cannot export layers; install sandpit-init of the same release as the daemon" | Install the `sandpit-init` of the same release as the daemon. A package or a tarball of one release has the correct file. |
| A program in the sandbox cannot open a URL with the browser shim | Stop the sandbox, and start it again. Also check that `oauth.browser_shim` is `true`. |
| After a new attach, the mouse, the paste or the screen of the agent does not work correctly, or the agent has fewer colours than on the host | Stop the sandbox, and start it again. A new guest agent sends the modes of the terminal at each attach, and gives `COLORTERM` to the agent. |
| "the guest agent of sandbox NAME has no SSH server" | Stop the sandbox, and start it again. Then `ssh`, `sftp` and the editors can connect. |
| "the guest agent of sandbox NAME does not support port forwarding" | Stop the sandbox, and start it again. |
| "the guest agent of sandbox NAME cannot pause its disk while it runs" | Stop the sandbox, then make the checkpoint or the fork. |
| "the guest agent of sandbox NAME cannot run the PHASE phase of its kits" | The guest agent is older than the daemon. Update Sandpit and its guest files, then make the sandbox again with `sandpit recreate NAME`. |
| "the guest agent of sandbox NAME cannot confine the workload of its kits", or cannot start the Docker Engine, write the agent context or give host ports | The same as above: update Sandpit, then run `sandpit recreate NAME`. The error has the reason `kit_capability_unsupported`. |
| "the guest agent of sandbox NAME cannot apply TYPE; update Sandpit, then start the sandbox again" | Update Sandpit, then run `sandpit recreate NAME`. |

To restart a sandbox:

```console
$ sandpit stop NAME
$ sandpit start NAME
```

For the messages of SSH agent forwarding and file events, see
[SSH agent forwarding does not work](#ssh-agent-forwarding-does-not-work)
and [A file watcher misses changes on the host](#a-file-watcher-misses-changes-on-the-host).

## A secret cannot be read

| Message | What to do |
| --- | --- |
| "the parts of the keychain item are missing or damaged" | A long secret value is in parts in the keychain, and a part is missing or changed. Remove the secret with `sandpit secret rm NAME`, then set it again. |
| "the secret file is encrypted with DPAPI, but DPAPI cannot decrypt it for this Windows user and logon session" | The daemon does not start. Start it in a session where you signed in to Windows with your password. See [The secret store on Windows](credentials.md#the-secret-store-on-windows). |

## sandpit env up stops

| Message | What to do |
| --- | --- |
| "the custom secret NAME of the entry KEY needs a value" | Run `sandpit env up` in a terminal, so that it can ask for the value. `--yes` does not give secret values. |
| "... remove that rule first" | A rule of yours has the other decision for a host of the file. Remove your rule with `sandpit policy rm ID`, or change the file. |

See [Correct problems](environment-files.md#correct-problems) in the page
about environment files.

## The desktop app does not work

See also [Correct problems](desktop.md#correct-problems) in the page about
the desktop app.

### The window is empty or white on Linux

The DMA-BUF renderer of WebKitGTK can fail with some graphics drivers.
Start the app with this variable:

```console
$ WEBKIT_DISABLE_DMABUF_RENDERER=1 sandpit-desktop
```

### The app fails with a long runtime folder

The bus proxy of WebKitGTK makes a socket in `XDG_RUNTIME_DIR`. A socket
path has at most 107 bytes on Linux. With a long `XDG_RUNTIME_DIR`, the bus
proxy fails, and the app does not work. Start the app with a short
`XDG_RUNTIME_DIR`, for example the default `/run/user/<uid>`.

### The tray icon does not show

The tray icon needs a StatusNotifierWatcher on the session bus. GNOME has
none by default. Install the GNOME extension "AppIndicator and
KStatusNotifierItem Support". See
[GNOME and the tray icon](desktop.md#gnome-and-the-tray-icon).

With no tray, the app shows the approvals in the approval window, in the
Approvals view and in the notifications.

### The desktop app refuses a remote daemon

The app stops with exit code 2 and the message "the --host value is a
remote daemon" or "SANDPIT_HOST is a remote daemon". The app connects only
to the local daemon of your user.

- Unset `SANDPIT_HOST`, or set it to a `unix://` or `npipe://` host.
- Use the CLI with `--host` for a remote daemon.

## A fetch from a sandbox in clone mode fails

| Error | What to do |
| --- | --- |
| `git: 'remote-sandpit' is not a git command` | Put `git-remote-sandpit` in the `PATH` of your shell. It is a link to `sandpit`. `sandpit doctor` checks it. See [Install](install.md). |
| "sandbox NAME is not running, and its clone can have commits that are not on the host" | Sandpit could not get the commits when the sandbox stopped. `sandpit inspect NAME` shows why. Start the sandbox with `sandpit start NAME`, then fetch again. |
| "this repository does not have its commit" | The sandbox is stopped, and you fetch into another repository than the one of the sandbox. Start the sandbox with `sandpit start NAME`, or fetch from the repository of the sandbox. |
| "the clone of sandbox NAME is not ready" | The sandbox makes its clone at the first start. Wait for the start to end. If the clone failed, `sandpit inspect NAME` shows the error. |
| "pushing to a sandbox is not supported" | This is correct. Fetch the commits of the agent with `git fetch sandpit-NAME`. |
| The sandbox does not exist | Remove the old remote with `git remote remove sandpit-NAME`. |

A create in clone mode fails when the host repository has a remote
`sandpit-NAME` with another URL. Give the sandbox another name with
`--name`, or remove the remote. See [Clone mode](workspaces.md#clone-mode).

## A published port does not work

See [Problems and fixes](ports.md#problems-and-fixes) in the page about
published ports.

## The daemon refuses a request with 401 or 403

A request on the remote socket or on the TLS listener needs a token. See
[Remote daemons](remote.md).

| Problem | What to do |
| --- | --- |
| HTTP 401 (`unauthenticated`) | Give a valid token. Save the host with `sandpit host add`, or set `SANDPIT_TOKEN`. A token that expired or that was revoked does not work: make a new token on the server with `sandpit token create`, and save the host again. |
| HTTP 403 with the reason `insufficient_scope`, for example "this request needs the admin scope; the token has the run scope" | Use a token with the scope that the message names. |
| HTTP 403 with the reason `sensitive_folder` | The workspace or a mount is your home folder, or has keys or logins. Use a project folder. See [Sensitive folders](workspaces.md#sensitive-folders). |
| HTTP 403 with the reason `org_locked` | The organisation policy does not allow the change. Run `sandpit policy org show`, and ask your administrator. |
| HTTP 403 with the reason `org_policy_invalid` | The organisation policy is not valid or expired. See [The organisation policy is not valid](#the-organisation-policy-is-not-valid). |
| HTTP 403 with the reason `kit_approval_required` | See [A kit sandbox cannot be made](#a-kit-sandbox-cannot-be-made). |
| HTTP 503 with a `Retry-After` header after many failed requests | The daemon blocks a source for 30 seconds after 20 failed authentications in a minute. Correct the token, wait, and try again. |
| A `run` token cannot use a folder | Each host folder must be in the roots of the token. Make a token with `--root` for the folder. |

## A kit sandbox cannot be made

The error has a reason. See [Correct problems](kits.md#correct-problems)
in the page about kits.

| Reason | What to do |
| --- | --- |
| `kit_capability_unsupported` | The daemon does not support a required type of the kits, for example `usb-device@1` or `kvm@1`. Use other kits. For an optional type, turn it off with `--reject-capability TYPE`. When the message names the guest agent, see [The guest agent of a sandbox is old](#the-guest-agent-of-a-sandbox-is-old). |
| `kit_approval_required` | Approvals are off, and the kits need new permissions. Run `sandpit kit inspect REF...`, then store a grant with `sandpit kit grant REF...`. |
| `kit_credential_missing` | Set the secret with `sandpit secret set NAME --sandbox SANDBOX`, or log in to the registry. Then start the sandbox again. |
| `org_locked` | The organisation policy does not allow the kit or the type. Use other kits, or ask your administrator. |

## A host port of a kit does not work

A kit host port (`host-port@1`) connects a port in the sandbox to a
service on the loopback address of the host. See
[Ports](kits.md#ports-port1-host-port1) in the page about kits.

| Problem | Cause and what to do |
| --- | --- |
| A connection fails, and a later connection works | The host service did not run at the time of the first connection. Start the host service before the program in the sandbox connects. |
| The start stops with the code `conflict` | A program in the sandbox uses the sandbox port of a host port. Stop that program, or change the port in the kit. |
| On a Windows host, a UDP flow stops | The host service refused a datagram. Windows then ends the flow. Start the host service, then send again. |
| On a Windows host, a `dual` TCP port does not reach a service on `::1` | On Windows, the daemon does not try `::1` after `127.0.0.1` refuses the connection. Make the host service listen on `127.0.0.1`, or set the family `ipv6`. |
| A connection resets when you stop or cancel a start | A connection at the time of a cancel can get a reset. Connect again. |

## An MCP server does not work

Run `sandpit mcp status SANDBOX --check` to connect to each server and to
see its state and its error. See
[Correct problems](mcp.md#correct-problems) in the page about MCP servers.

| Problem | What to do |
| --- | --- |
| The state is `needs_login` | The server needs an OAuth login, or it refused the token. Run `sandpit mcp login NAME`. |
| The state is `needs_approval` | Run `sandpit mcp approve NAME`. Examine the URL, the command and the secrets first. |
| The state is `stopped` after `sandpit mcp approve` or `sandpit mcp enable` | This is correct. The gateway connects at the next request of the agent. |
| The state is `denied` | The network policy denies the host of the server. Run `sandpit policy check URL --sandbox SANDBOX` to see the rule. |
| The state is `failed` | Read `ERROR`. For a remote server, set the secret again. For a local server, use an image with the program. |
| The agent gets HTTP 401 from the gateway | The token is missing, or it is the token of another sandbox. |
| A request gets the error -32003 | A rate limit of the server applies. See [A request gets HTTP 429](#a-request-gets-http-429). |

## The organisation policy is not valid

Sandpit fails closed. The gateway denies all traffic with the rule
`org:invalid`, and `create` and `start` fail with the reason
`org_policy_invalid` (exit code 125).

1. Show the error:

   ```console
   $ sandpit policy org show
   ```

2. Ask your administrator to deploy a valid bundle. The serial must not be
   lower than the serial of the last valid bundle.

3. Wait 30 seconds, or load the bundle at once:

   ```console
   $ sandpit policy org reload
   ```

The running sandboxes get their network back at once. See
[Problems](org-policy.md#problems) in the page about the organisation
policy.

Seven days before the bundle expires, `sandpit policy org show` shows a
warning, and the daemon sends an `org-policy` alert once a day. Ask your
administrator for a new bundle before the expiry.

## An event sink does not send events

Run `sandpit system sinks ls` to see the state and the error of each sink.
See [Problems](event-sinks.md#problems) in the page about event sinks.

| Problem | What to do |
| --- | --- |
| `STATE` is `failing`, and `ERROR` tells that the daemon cannot connect | Make sure that the host can reach the endpoint. An `otlp` or `http` sink uses `HTTPS_PROXY` and `NO_PROXY` of the daemon, not `network.upstream_proxy`. |
| `ERROR` tells HTTP status 401 or 403 | Set the credential of the sink again with `sandpit system sinks credential NAME`. |
| `STATE` is `disabled` | Read `ERROR`. Correct the entry with `sandpit settings edit`. |
| `DROPPED` grows | Make the `queue` larger, or select fewer `types`. |

After 5 minutes of failure, the daemon sends the alert `event-sink`.

## A credential helper fails

The message has `credential helper "NAME":`. The daemon log has
the error and the start of the error output of the helper. See
[When a helper fails](credentials.md#when-a-helper-fails).

| Message | What to do |
| --- | --- |
| "the helper did not answer in time" | Make sure that the helper works. Run it by hand. The default limit is 10 seconds. To change it, set `credential_helpers.timeout`. |
| "the helper needs a login or is locked" | Log in to the password manager or the secret manager of the helper, or unlock it. Then try again. |
| "the helper has no value for the key" | Check the key. Run `sandpit secret helpers keys NAME` to see the keys. |
| "the helper program is not installed" | Put the program `sandpit-credential-NAME` in a folder of the setting `credential_helpers.dirs`. |
| "the helper program is not safe to run" | Make the program and its folder belong to the user of the daemon or to root. Remove the write access of the group and of other users, for example with `chmod go-w`. |
| "the helper failed" | Run the helper by hand to find the problem. |

While a helper fails, the sandbox gets `502 Bad Gateway` for its requests to
the hosts of the secret. The requests to other hosts go as before.
`sandpit secret ls` and `sandpit doctor` show the state. The daemon sends
the alert `credential-helper` at most once each 5 minutes for each secret.

## A driver plug-in does not run

1. Show the state and the error of each plug-in:

   ```console
   $ sandpit system plugins
   ```

2. Read the end of the log of the plug-in:

   ```console
   $ tail -n 50 ~/.local/share/sandpit/plugins/NAME.log
   ```

| Error | What to do |
| --- | --- |
| "the SHA-256 digest of the plug-in program is not the sha256 of the settings" | Give the digest of the program in `drivers.plugins[].sha256`, for example from `sha256sum PROGRAM`. Then restart the daemon. |
| The program or its folder is not safe | Make the program and its folders belong to the user of the daemon or to root. Remove the write access of the group and of other users. |
| The plug-in does not start in 10 seconds | Run the program by hand, and read its log. |
| The state is `disabled` | The organisation policy does not allow driver plug-ins. Ask your administrator. |

The daemon reads `drivers.plugins` only when it starts. After a change,
restart the daemon. A sandbox on a plug-in that did not run at the start
of the daemon gets the state `error`. See
[The states of a plug-in](plugins.md#the-states-of-a-plug-in).

## A request gets HTTP 429

A rate limit of a credential applies (`credentials.rate_limits`). The
answer is a text page. It names the host, the rule
`builtin:credential-rate-limit`, the credential and the limit.

- Wait for the seconds of the `Retry-After` header.
- To see the blocked requests, run
  `sandpit policy log --decision deny`.
- To allow more requests, change the limit, for example with
  `sandpit settings set credentials.rate_limits.anthropic 60/m`.

An MCP server gets the error -32003 in place of HTTP 429. See
[Rate limits](credentials.md#rate-limits).

## An editor cannot connect to a sandbox

See [Correct problems](editors.md#correct-problems) in the page about the
editors.

- `ssh` shows "Host key verification failed". Run `sandpit editor setup`
  again. An SSH entry of your own keeps the key of an old sandbox. See
  [A new sandbox with an old name](editors.md#a-new-sandbox-with-an-old-name).
- The editor stops while it downloads its server. The network policy
  blocks the download hosts. See
  [The server download](editors.md#the-server-download).
- The proxy shows "has no SSH server". See
  [The guest agent of a sandbox is old](#the-guest-agent-of-a-sandbox-is-old).

## A command says that a feature is not available

The message is "FEATURE is not available in this version of Sandpit". For
example, an agent or a credential service can be in the list, but not in
this version. The CLI stops with exit code 125, and the API returns
`not_implemented` (HTTP 501).

- Run `sandpit services` to see the credential services. A service with
  `later` in the AVAILABLE column is not in this version.
- An event sink with a type or a format that this version does not have
  gets the state `disabled`. See
  [An event sink does not send events](#an-event-sink-does-not-send-events).
- Update Sandpit to get new features. See [Install](install.md).

## Exit codes of the CLI

| Code | Meaning |
| --- | --- |
| 0 | Success. |
| 1 | The command ran, and its result is not good: you answered no to a question, a check of `sandpit doctor` failed, `sandpit apply` found changes that it does not write, the organisation policy is not valid, or a setup line of `sandpit env up` failed. |
| 125 | An error of Sandpit itself: a wrong command line, a file or a folder on the host that does not exist, an error from the daemon, no connection to the daemon, or a feature that this version does not have. |
| 126 | The command in the sandbox cannot run. |
| 127 | The command in the sandbox is not found. |
| 130 | You pressed Ctrl-C. For another signal, the code is 128 plus the number of the signal, for example 143 for SIGTERM. |
| 255 | `sandpit editor proxy` failed. `ssh` uses the same code for a connection error. |
| Other | The exit code of the agent or the command (`sandpit run`, `sandpit attach` and `sandpit exec`). |

With `sandpit run`, the code 125 tells you that the agent did not run, or
that Sandpit lost its session. The code 1 comes from the agent, or from your
answer no to a question of `sandpit run`. Each other code comes from the
agent, or from a signal.

With `--prompt`, Ctrl-C goes to the agent. Some agents then end with the code
0. `sandpit run` returns 130 in this case, so that a script does not take the
task as completed.

The desktop app stops with exit code 2 when you give it a remote daemon.
See [The desktop app refuses a remote daemon](#the-desktop-app-refuses-a-remote-daemon).

## Slow file access

- If the workspace is on a network or cloud-synced folder, move it to a
  local disk. `sandpit inspect` shows a `network-folder` warning.
- For a Git repository, use `--mode clone`. The work tree is then on the disk
  of the sandbox, so the agent, its builds and its tests do not work through
  the shared host folder. See [Clone mode](workspaces.md#clone-mode).
- Put large dependency and build folders in shadow folders, for example
  `--shadow node_modules`. See [Shadow folders](workspaces.md#shadow-folders).

## Information for a bug report

Report a problem with the
[bug report form](https://github.com/itbm-labs/sandpit/issues/new?template=bug_report.yml).

1. Print the text for the form:

   ```console
   $ sandpit doctor --format markdown
   ```

   Each heading has the name of a field of the form. The text has the
   versions, the result of doctor, the operating system and the last warnings
   and errors of the daemon log.

2. If a sandbox does not start, or if the text does not explain the problem,
   make a diagnostics bundle too:

   ```console
   $ sandpit doctor --bundle sandpit.tar.gz
   ```

3. Look at the text and at the files of the bundle:

   ```console
   $ tar -xzf sandpit.tar.gz
   $ less sandpit-diagnostics/logs/sandpitd.log
   ```

4. Copy the text into the form, and add the bundle to it.

When the daemon is slow, uses much CPU time or memory, or does not answer
some requests, also record a profile while that occurs:

```console
$ sandpit system profile
$ sandpit system profile heap
$ sandpit system profile goroutine
```

Each command writes a file in the current folder. The first command takes
30 seconds. Attach the files to the report. They have names of functions of
the daemon, and counts. They have no secrets, no names of sandboxes and no
data of yours. See [`sandpit system profile`](cli.md#sandpit-system-profile).

Sandpit sends nothing itself. Remove private data, such as host names, paths
and the names of your SSH keys, from the texts before you share them.
[Get help](../SUPPORT.md) tells where to send the report. Report security
problems privately. See
[SECURITY.md](../SECURITY.md).

### The files of the bundle

| File | Content |
| --- | --- |
| `README.txt` | The list of the files. |
| `doctor.txt`, `doctor.json` | The versions and the result of `sandpit doctor`. |
| `system.json` | The operating system, the daemon, its backends, and the names of the environment variables that change Sandpit. |
| `settings.json` | The settings that are not the default. |
| `sandboxes.json` | The state, the backend, the resources, the error and the warnings of each sandbox. |
| `logs/sandpitd.log` | The last 2000 lines of the daemon log. |
| `logs/journal.txt` | The last lines of the systemd service. |
| `logs/sandbox-N.log` | The last 300 lines of the helper of a sandbox, for at most 20 sandboxes. |

The bundle has no policy log, no secrets and no files of a workspace. On
a remote host, make the bundle on the server: the bundle of your computer
then has no logs.

### What Sandpit replaces

The text and the bundle do not have these values:

| Value | Replaced with |
| --- | --- |
| Keys and tokens in a known form, private keys, and the values of fields such as `token` or `password` | `[hidden]` |
| The values of the variables of your shell with a name such as `GH_TOKEN` | `[hidden]` |
| The user, the path and the query of a URL | `[hidden]` |
| Your user name and your full name, the name of the computer, and e-mail addresses | `[user]`, `[host]`, `[email]` |
| The name of a sandbox | `sandbox-1` |
| The workspaces and the mounts | `<workspace of sandbox-1>`, `<mount of sandbox-1>` |
| Other paths in your home folder, in the home folders of other users, and on other disks | `~/[hidden]` |
| The folders of Sandpit | `<config>`, `<data>`, `<state>`, `<runtime>` |

Sandpit cannot know each private text. For example, the names of the hosts
that a sandbox connected to stay, and so do the names of sandboxes that you
removed. Thus always look at the result before you share it.
