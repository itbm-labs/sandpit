# Workspaces

This page explains how a sandbox sees your host files: the workspace modes,
extra mounts, file ownership, the protection of Git paths, linked worktrees,
shadow folders, file copy and the workspace warnings.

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

## File ownership

The `agent` user in the sandbox has the UID of your host user. Files that
the agent makes in the workspace belong to you on the host.

Files that root makes in the sandbox (for example with `sudo`) belong to a
subordinate ID of your user on the host. Your user cannot change these
files on the host. Use `sudo chown` in the sandbox, or change them on the
host with `sudo`.

## Protected Git paths

A Git hook or a Git configuration key can run code on the host the next
time that you use Git. The agent has root in the sandbox, so a read-only
mount in the sandbox cannot protect these files. Sandpit checks them on the
host.

In direct-mount mode, the daemon watches `.git/hooks` and `.git/config` of
each Git repository in the workspace:

- It restores each hook that the agent adds or changes. It sends a
  `git-hook-restored` alert.
- It sends a `git-config` alert when `.git/config` has a key that can run a
  command. The daemon does not change `.git/config`.
- It checks again every 10 seconds, in case it misses a file event.

The keys that cause an alert are:

- `core.fsmonitor`, `core.hooksPath`, `core.sshCommand`, `core.pager`,
  `core.editor`, `core.askPass`,
- `credential.helper`, `diff.external`, `diff.*.textconv`,
- `filter.*.clean`, `filter.*.smudge`, `filter.*.process`,
- `merge.*.driver`, `sequence.editor`, `gpg.program`, `gpg.*.program`,
- `uploadpack.packObjectsHook`, `include.path`, `includeIf.*.path`,
- `alias.*` values that start with `!`.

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
folder.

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

File watchers in the sandbox can miss changes that you make on the host.
The replay of host file events in the guest comes in phase 2. If a watcher
misses a change, use its polling mode, for example `CHOKIDAR_USEPOLLING=1`
for tools that use chokidar.
