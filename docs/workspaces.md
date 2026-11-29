# Workspaces

This page explains how a sandbox sees your host files: the workspace modes
(clone mode included), extra mounts, the folders of a microVM, file
ownership, the protection of Git paths, linked worktrees, shadow folders,
file copy, the workspace warnings and file watchers.

## Workspace modes

| Mode | How it works | The agent writes to host files | Phase |
| --- | --- | --- | --- |
| `direct` | The host folder is in the sandbox at the same absolute path. Changes show at once on both sides. | Yes, in the workspace only | Phase 1 |
| `mountless` | No host files. The agent works in the template working folder, `/home/agent/workspace`, on the sandbox disk. | No | Phase 1 |
| `clone` | The host repository is read-only at `/run/sandbox/source`. The agent works in a private clone. The host gets a `sandpit-<name>` Git remote. | No | Phase 2 |
| `review` | The host folder is the read-only lower layer of an overlay. `sandpit diff` shows the changes, and `sandpit apply` copies them to the host. | Only after `apply` | Phase 3 |

The mode is fixed when you make the sandbox. To change the mode, remove the
sandbox and make a new one.

### Direct mount

Direct mount is the default. `sandpit run` uses the current folder, or the
first folder that you give.

```console
$ cd ~/src/my-app
$ sandpit run claude
```

- The sandbox sees `~/src/my-app` at the same absolute path, for example
  `/home/me/src/my-app`. Paths in error messages and logs are then the same
  on both sides.
- If the path has symbolic links, Sandpit mounts the real folder at the path
  that you gave.
- The agent starts in this folder.
- The agent can read and change all files in the folder, `.env` files
  included. Use Git to review and undo its changes.

### Mountless

A mountless sandbox has no host files. Use it for work that does not need
your files, or when you copy the files in yourself.

```console
$ sandpit run claude --mode mountless
```

The agent starts in `/home/agent/workspace` (the `WORKDIR` of the
template). The files stay on the sandbox disk until `sandpit rm`.

### Clone mode

In clone mode, the agent works in a private clone of a Git repository. The
agent cannot change the files or the Git directory of the host repository.
You get its commits with `git fetch`, as from a usual remote.

```console
$ cd ~/src/my-app
$ sandpit run claude --mode clone
```

- The workspace must be the top folder of a Git repository: a usual
  repository or a linked worktree. Sandpit refuses a subfolder, a
  submodule, a `.git` link and a separate Git directory (`git init
  --separate-git-dir`).
- The workspace must not be in `/tmp` or `/run`. The sandbox has a tmpfs
  there, so each stop would remove the clone.
- `--shadow` and `--worktree` do not work in clone mode. For another
  branch, make a worktree with `git worktree add`, then give its folder as
  the workspace.
- The sandbox sees the repository read-only at `/run/sandbox/source`. For
  a linked worktree, it also sees the main Git directory read-only at its
  own path.
- The template must have `git`. The default templates have it.

When Sandpit makes the sandbox, it adds a remote to the host repository:

```console
$ git remote add --no-tags sandpit-<name> sandpit::<name>
```

If the repository has a remote with that name and another URL, the create
fails. Give the sandbox another name with `--name`, or remove the remote
if you do not use it.

The first start makes the clone before the agent starts. Sandpit runs
`git clone` in the sandbox, from `/run/sandbox/source` to the workspace
path on the sandbox disk, for example `/home/me/src/my-app`. The clone has
the remote `source`. While the clone runs, the sandbox has the state
`starting`. The clone can take 10 minutes at most. If it fails, the sandbox
stops with the state `error` and the error message of Git. Correct the
problem, then start the sandbox again. `sandpit stop` during the clone
stops Git and the sandbox.

The agent starts in the clone. Its files stay on the sandbox disk until
`sandpit rm`.

#### Get the commits of the agent

1. Make sure that the agent committed its work. Git fetches commits only,
   not changes in the work tree of the clone.
2. Fetch on the host, in the repository. The sandbox must run:

   ```console
   $ git fetch sandpit-<name>
   ```

3. Examine the commits, then merge them:

   ```console
   $ git log main..sandpit-<name>/main
   $ git merge sandpit-<name>/main
   ```

The fetch runs the Git remote helper `git-remote-sandpit`, which Git finds
in `PATH`. The packages, the tarball and `make install` add it as a link to
`sandpit`. `sandpit doctor` checks it. The fetch writes only
`refs/remotes/sandpit-<name>/*`, and it gets no tags. A push to the remote
is refused.

The objects of a fetch come from the sandbox. By default, Git on the host
does not check them. Tell Git to check each object that a fetch gets:

```console
$ git config fetch.fsckObjects true
```

#### What the clone does not have

- Changes that you did not commit on the host, and files that Git does not
  track. Commit them first, or copy files in with `sandpit cp`.
- Submodules. Run `git submodule update --init` in the sandbox when the
  network policy permits the URLs of the submodules.
- The files of Git LFS. They are pointer files, unless the template has
  Git LFS and the network policy permits the LFS server.

#### Remove the sandbox

`sandpit rm` removes the remote `sandpit-<name>` and its refs from the
host repository, but only when its URL is still `sandpit::<name>`. If you
changed the URL, the remote stays, and `sandpit rm` shows a warning.
Commits that you did not fetch are lost with the sandbox disk. Fetch them
before you remove the sandbox.

## Extra folders

1. Give more folders after the first one. Each folder is in the sandbox at
   the same path, with write access:

   ```console
   $ sandpit run claude ~/src/my-app ~/src/shared-lib
   ```

2. Or mount a folder at another path, or read-only, with `--mount
   SRC:DST[:ro]`:

   ```console
   $ sandpit run claude --mount ~/src/reference:/reference:ro
   ```

The first workspace folder is the primary one. The agent starts there.
`SRC` is a host path and `DST` is an absolute path in the sandbox.

## Folders in a microVM

On the microVM backends (`libkrun` and `vz`), each sandbox is a virtual
machine with its own kernel. The host folders go into the virtual machine
with virtio-fs:

- The workspace and each extra folder are at the same paths as on the
  gVisor backend.
- A microVM can share only folders. A mount of one file gives an error at
  the start.
- A folder that you mount with `:ro` is also read-only in the virtual
  machine.
- The shadow folders are on the disk of the sandbox, as on the gVisor
  backend.
- When Docker Engine is on, its data is in `/var/lib/docker` on the disk of
  the sandbox. A create refuses a mount or a shadow folder at
  `/var/lib/docker` or at a folder that contains it.
- The disk of the sandbox has the size of the disk limit. When the disk is
  full, programs in the sandbox get the error "No space left on device".
  The sandbox continues to run. Remove files in the sandbox to make space.
- On macOS, a process of Virtualization.framework reads the shared
  folders. macOS can ask you for permission when a workspace is in
  Documents, Desktop, Downloads or iCloud Drive.

## File ownership

The `agent` user in the sandbox has the UID of your host user. Files that
the agent makes in the workspace belong to you on the host.

On the gVisor backend, files that root makes in the sandbox (for example
with `sudo`) belong to a subordinate ID of your user on the host. Your user
cannot change these files on the host. Use `sudo chown` in the sandbox, or
change them on the host with `sudo`.

On the libkrun backend, when the daemon runs as your user, the helper
process of each sandbox has only your user ID on the host. Thus the files
that root and `agent` make in the workspace belong to your user on the
host. The helper cannot change to the ID of another guest user or group.
Thus a write in the workspace by another guest user, or by a process with
another group ID, gives the error "Operation not permitted".

A daemon that runs as root gives the sandbox no user namespace. Root in
the sandbox then makes files that belong to root on the host, in the
workspace and in each mount that it can write to. These files can have the
setuid bit, so a program that the agent leaves there can run as root on
the host. `sandpit inspect` shows `file-ownership` in the list of limited
features. Run the daemon as your user. See
[Start the daemon](install.md#start-the-daemon).

## Protected Git paths

A Git hook or a Git configuration key can run code on the host the next
time that you use Git. The agent has root in the sandbox, so a read-only
mount in the sandbox cannot protect these files. Sandpit checks them on the
host.

In direct-mount mode and in clone mode, the daemon watches the hooks
folder and the config files (`config`, `config.worktree`) of each Git
directory that the sandbox can write:

- the Git directory of the workspace, and the main Git directory of a
  linked worktree,
- the Git directories of submodules (`.git/modules/`) and of linked
  worktrees (`.git/worktrees/`),
- each other Git repository in the workspace folders and in read-write
  mounts, also a repository that the agent makes while the sandbox runs.

In clone mode, the sandbox cannot write the host repository. The host
makes the mount at `/run/sandbox/source` read-only, and root in the
sandbox cannot change it. So only the Git repositories in read-write extra
mounts are watched.

What the daemon does:

- It takes a snapshot of the hooks when the sandbox starts. It restores
  each hook that the agent adds or changes, and sends a
  `git-hook-restored` alert. In a Git directory that the agent made while
  the sandbox ran, it removes each hook except the `*.sample` files.
- When it cannot read or change the hooks folder (for example, root in the
  sandbox made the folder unreadable), it renames the folder to
  `sandpit-quarantine-hooks-<time>` in the Git directory, where Git does not
  use it, and makes the hooks folder again from the snapshot. The alert has
  the action `moved`. Examine and remove the moved folder; files of root in
  the sandbox need `sudo` to remove.
- When it cannot rename the folder either, it sends an alert with the
  action `failed`. `sandpit inspect` then shows a warning, and the stopped
  sandbox keeps it as its error. Do not run Git in that repository until
  you examine it.
- It sends a `git-config` alert when a config file gets a key that can run
  a command or make Git write files outside the work tree. A key that the
  agent removes and adds again gives a new alert. The daemon does not
  change the config files.
- It checks again every 10 seconds, in case it misses a file event, and it
  looks for new Git repositories every 30 seconds. The search has limits
  (50,000 folders, 256 Git directories). When it reaches a limit, a
  `git-config` alert with the change `incomplete` names the folders.
- When the daemon was not running while the sandbox stopped, for example
  after a crash, the daemon restores the snapshot when it starts again. A
  sandbox that stopped while the daemon watched it gets a new snapshot at
  its next start, so a hook that you add between two sessions stays.

The keys that cause an alert are:

- `core.fsmonitor`, `core.hooksPath`, `core.sshCommand`, `core.pager`,
  `core.editor`, `core.askPass`, `core.worktree`,
- `credential.helper`, `diff.external`, `diff.*.textconv`,
- `filter.*.clean`, `filter.*.smudge`, `filter.*.process`,
- `merge.*.driver`, `sequence.editor`, `gpg.program`, `gpg.*.program`,
- `uploadpack.packObjectsHook`, `include.path`, `includeIf.*.path`,
- `alias.*` values that start with `!`.

Git sets `core.worktree` in the Git directory of a submodule. That value
causes no alert when it points to a folder that the sandbox can write.

When you get a `git-config` alert, examine `.git/config` before you run Git
on the host.

The alerts go to the event stream. See [API](api.md#events).

Sandpit does not check other files that can run code later, such as npm
scripts, a `Makefile` or a CI configuration. Review these changes before
you run them on the host.

## Linked worktrees

When the workspace is a linked Git worktree, Sandpit also mounts the main
Git directory of the repository at its own path. Git then works in the
sandbox. The Git path protection also covers the main Git directory.

## Make a worktree for a parallel agent

`--worktree` makes a Git worktree and a branch on the host, then a sandbox
for that worktree.

1. Go to your repository:

   ```console
   $ cd ~/src/my-app
   ```

2. Start an agent on a new branch:

   ```console
   $ sandpit run claude --worktree feature-x
   ```

Sandpit makes the worktree in `~/src/my-app.worktrees/feature-x`. It makes
the branch `feature-x` if the branch does not exist. Each worktree gets its
own sandbox, so you can run more than one agent on the same repository.

An agent can change the repository configuration, so Sandpit runs no hook,
no file system monitor and no filter driver of the repository when it makes
the worktree. The files of Git LFS stay pointer files: run `git lfs pull`
in the worktree on the host when you need them. Sandpit also refuses to
make the worktree when the repository configuration has a key of the list
in [Protected Git paths](#protected-git-paths), other than `core.fsmonitor`
and `core.hooksPath`.

When the work is done, remove the sandbox, then remove the worktree on the
host:

```console
$ sandpit rm claude-feature-x
$ git worktree remove ~/src/my-app.worktrees/feature-x
```

## Shadow folders

`--shadow` puts a sandbox-local folder over a path in the workspace. Use it
for build output and dependency folders. Linux build output then stays in
the sandbox and does not break the copy on your host.

```console
$ sandpit run claude --shadow node_modules --shadow .venv
```

- The path is relative to the workspace.
- The sandbox sees an empty folder at first. The host keeps its own folder.
- The data stays on the sandbox disk until `sandpit rm`.

## Copy files

`sandpit cp` copies files and folders between the host and a running
sandbox. The sandbox name and a colon come before a sandbox path:

```console
$ sandpit cp claude-my-app:/home/agent/workspace/report.txt ./report.txt
$ sandpit cp ./data claude-my-app:/home/agent/workspace/
```

A copy from a sandbox is untrusted data. `sandpit cp` refuses paths that go
out of the target folder (`..`) and links that point out of the target
folder. It writes only one name in the target folder, the name of SRC or
the new name, so a stream with more top entries (for example `.bashrc`
next to `report.txt`) fails. It does not change the mode of a folder that
exists.

The agent can make symbolic links in the workspace and in the mounts that
are not read-only. So in these folders, a copy from a sandbox does not
write through a link at the destination: `./out` that links to
`~/.bashrc` fails. It also does not follow a link in the destination path
that leads out of the folder. Your own links out of these folders work.

A copy to a sandbox reads each file and folder through the entry that it
checked, so a link that the agent swaps in during the copy cannot send a
file from outside SRC. The copy then fails with "changed while it was
read". A link at SRC, or SRC with `/.` at the end, is resolved, as in
`docker cp`. The links in SRC stay links, as tar keeps them, also links
that point out of SRC, such as `bin/python -> /usr/bin/python3` in a
Python venv. In the sandbox, the copy still refuses paths that go out of
the target folder and never writes through a link.

## Workspace warnings

When you make a sandbox, the daemon checks the workspace and shows warnings.
`sandpit inspect NAME` also shows them.

| Warning | Reason |
| --- | --- |
| Hard link | A workspace file has more than one link. A hard link to a file outside the workspace lets the agent change that file. |
| Network folder | The workspace is on network or cloud-synced storage. Each read and write then crosses the network, and the sandbox is slow. |

The check looks at up to 50000 files. It skips `.git` and the shadow
folders.

## File watchers

Programs in the sandbox that watch files get events for the changes that
you make on the host. Examples are development servers and test runners in
watch mode. The sandbox does not get these events from the host itself.
Thus the daemon watches the host folders, and the guest agent replays each
host change in the sandbox.

The replay works for a sandbox in direct mode:

- The daemon watches the workspace and the extra folders that the sandbox
  can write.
- The daemon does not watch read-only folders, shadow folders and
  `.git/objects`.
- The daemon collects the host changes for 50 ms. Then it sends them to the
  sandbox.
- The guest agent does an operation on each changed path. The operation
  gives an event in the sandbox. It does not change the data or the
  modification time of the file.

The replay gives these inotify events in the sandbox:

| Change on the host | Events in the sandbox |
| --- | --- |
| You make, write or rename a file. | `IN_OPEN`, `IN_ATTRIB` and `IN_CLOSE_WRITE` on the file. |
| You change the mode or the owner of a file. | `IN_OPEN`, `IN_ATTRIB` and `IN_CLOSE_NOWRITE` on the file. |
| You make or rename a folder. | `IN_ATTRIB` on the folder and on its parent folder. |
| You remove a file or a folder, or rename it to another name. | `IN_ATTRIB` on the parent folder. |
| More than 4096 paths change before the sandbox gets them, or the host loses events. | `IN_ATTRIB` on the workspace folder and on each extra folder that the sandbox can write. |

The sandbox gets `IN_CLOSE_NOWRITE` and not `IN_CLOSE_WRITE` for a file
that the guest agent cannot open for writing, for example a file of mode
`0444`.

The replay cannot give `IN_MODIFY`, `IN_CREATE`, `IN_DELETE` or the
`IN_MOVED_*` events. Many file watchers use `IN_ATTRIB` or
`IN_CLOSE_WRITE` as a change, and read the file again. Some tools ignore
these events. For example, Go programs that use fsnotify get a `Chmod`
event and not a `Write` event. If a watcher misses a change, use its
polling mode, for example `CHOKIDAR_USEPOLLING=1` for tools that use
chokidar.

A change that a program in the sandbox makes also shows on the host. The
daemon replays it too, so a watcher in the sandbox can get two events for
one change. The daemon does not replay the events of its own replay again,
so there is no loop.

On macOS, the daemon gets the host changes from FSEvents:

- The daemon must be a cgo build. A `sandpitd` built with
  `CGO_ENABLED=0` gives no replay on macOS.
- FSEvents watches each folder and all its subfolders, so the setting
  `file_events.max_watches` does not apply, and the sandbox does not get
  the `file-events` limitation.
- On a file system that keeps the modification time to the second, for
  example HFS+, the daemon can miss a host write in the same second as a
  replay.

### Turn off the replay

Set `file_events.enabled` to `false` in the
[settings](configuration.md#keys). A change applies at the next start of a
sandbox. A running sandbox keeps the settings of its start, also when the
daemon restarts.

### Large workspaces

The daemon watches each folder. For each sandbox, it watches at most
`file_events.max_watches` folders (default 65536). It also uses at most a
quarter of the host limit `fs.inotify.max_user_watches`. When a sandbox has
more folders, some folders get no watch. Then the guest does not get the
host changes in these folders. `sandpit inspect NAME` then shows
`file-events` in the limited features, and the daemon log has a warning.

To watch fewer folders, put large dependency and build folders in
[shadow folders](#shadow-folders) when you make the sandbox, for example
`--shadow node_modules`. The daemon does not watch shadow folders.

To watch more folders:

1. Show the host limit:

   ```console
   $ sysctl fs.inotify.max_user_watches
   ```

2. Set a higher host limit:

   ```console
   $ sudo sysctl fs.inotify.max_user_watches=524288
   ```

3. If the sandbox has more than 65536 folders, increase
   `file_events.max_watches` in the [settings](configuration.md#keys).
4. Stop and start the sandbox:

   ```console
   $ sandpit stop NAME
   $ sandpit start NAME
   ```

### Known limits

- A sandbox that runs an older guest agent gets no replay. Restart the
  sandbox to use the replay.
- The replay sets the mode that a file has. A change of the mode on the
  host that comes at the same time can go back to the old mode.
- The daemon does not replay the host changes that you make while the
  daemon does not run.
