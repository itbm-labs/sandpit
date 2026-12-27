# Checkpoints and forks

This page explains how to save the state of a sandbox, how to go back to it,
and how to make a second sandbox from it. It tells what a checkpoint has and
does not have, when the daemon makes checkpoints itself, how much disk space
they need, and what a fork gets from its source.

- A **checkpoint** is a saved state of a sandbox. You can compare it with
  the state of now, and you can go back to it.
- A **fork** is a new sandbox that starts with a copy of the disk of another
  sandbox. Use forks to try more than one way at the same time.

This page uses the commands. The desktop app has the same functions in the
**Checkpoints** tab of a sandbox. See
[The Checkpoints tab](desktop.md#the-checkpoints-tab).

## What a checkpoint has

A checkpoint has one or two parts:

| Part | What it has | Workspace modes |
| --- | --- | --- |
| `disk` | What the sandbox wrote to its own disk: installed packages, the home folder, the changes that wait for a review, the clone of clone mode, the Docker data and the shadow folders. | All modes |
| `workspace` | The files of the workspace folder on the host. | `direct` and `review` |

In direct mode, the workspace is a folder of the host and not a part of the
sandbox disk. So a checkpoint of the disk alone does not have your source
files. This is why the daemon copies the workspace as a second part.

A checkpoint does not have these things:

- **The memory.** A program that runs in the sandbox is not a part of the
  checkpoint. After a restore, the sandbox starts again.
- **The kit volumes.** See [Kits](kits.md).
- **The extra mounts** of `--mount`. They are folders of the host.
- **The settings and the rules of the sandbox.** A restore does not change
  the network rules, the secrets or the published ports.

### The copy of the workspace

The daemon keeps the copies of the workspace in a private Git repository in
its data folder. It does not use the repository of your workspace. So a
checkpoint never changes your branches, your index, your stash or your Git
configuration, and `git log` does not show it. It runs no hook and no filter
of your repository.

The workspace can also be a plain folder with no Git repository. But the
host needs the `git` command.

The copy has the files that Git tracks and the new files that Git does not
ignore, also when they are not in a commit. It does not have:

- the files that Git ignores, for example `node_modules`. The rules come
  from `.gitignore`, from `.git/info/exclude` and from your global ignore
  file, as for `git status`;
- empty folders;
- other Git repositories in the workspace, for example submodules;
- the shadow folders of the workspace, which are on the sandbox disk;
- sockets, FIFOs and device files;
- files of more than 256 MiB.

The copy also keeps the permissions of the files and the folders. So a
private file, for example a key with the mode `0600`, stays private after a
restore and in a fork. A restore never gives other users more rights on a file
than they have now. It writes the hard links of a file as separate files.

A warning names the repositories and the large files that the checkpoint
left out. A workspace of more than 200,000 files or 2 GiB has no copy. Add the
large folders to `.gitignore`, or save only the disk.

## Make a checkpoint

```console
$ sandpit checkpoint create claude-my-app before-refactor
Checkpoint before-refactor of sandbox claude-my-app created (disk 50.4 MiB, workspace 212 files).
To go back to it, run: sandpit checkpoint restore claude-my-app before-refactor
```

The name is optional. Each checkpoint also has an ID, for example
`cp-0cd5a6e8`. In each command, you can use the name, the ID or `latest`,
which is the newest checkpoint.

The sandbox can run on:

1. The daemon copies the disk while the sandbox uses it.
2. The daemon pauses the writes of the sandbox. In a microVM, a program that
   writes to the disk waits. On gVisor, all programs wait.
3. The daemon copies what changed after step 1. Then the programs go on.

So the pause is short, also for a large disk. The pause is longer in two cases:

- For a microVM on a file system that cannot share blocks, step 3 reads the
  disk image one time.
- On gVisor with the data folder of Sandpit on a tmpfs or an overlay, there is
  no step 1, and step 3 copies the full disk. These file systems do not show
  each change of a file.

A program in the sandbox sees the restored disk as after a power cut. A
database repairs its files at its start, as it does after a crash. To get a
clean state, stop the program or the sandbox before you make the checkpoint.
The daemon does not copy the disk and the workspace at the same moment.

To save only one part, use `--only`:

```console
$ sandpit checkpoint create claude-my-app --only workspace
```

A sandbox that started before an update of Sandpit has the old guest agent,
which cannot pause the writes. Stop the sandbox first. See
[The guest agent of a sandbox is old](troubleshooting.md#the-guest-agent-of-a-sandbox-is-old).

## List the checkpoints

```console
$ sandpit checkpoint ls claude-my-app
ID            NAME              REASON   DISK       WORKSPACE   CREATED
cp-5b1f0a72   before-refactor   manual   50.4 MiB   212 files   2 hours ago
cp-91c3d4e0   -                 apply    -          214 files   12 minutes ago
```

`REASON` tells who made the checkpoint:

| Reason | Meaning |
| --- | --- |
| `manual` | You made it. The daemon never removes it. |
| `run` | The daemon made it before a run of the agent. |
| `apply` | The daemon made it before an apply in review mode. |
| `restore` | The daemon made it before a restore. It has the state that the restore replaced. |

`sandpit inspect` shows the number of the checkpoints, and `sandpit tui`
shows them in the details of a sandbox.

## See what changed

Compare a checkpoint with the state of now:

```console
$ sandpit checkpoint diff claude-my-app before-refactor
Disk (3 changes):
M /etc/motd (3 B)
A /opt/pkg/a (0 B)
A /opt/pkg/b (0 B)

Workspace (4 changes):
M a.txt (+1 -1)
A b.txt (+12 -0)
D old.txt (+0 -3)
M run.sh (mode 0644 -> 0755)
```

`A` is an added file, `M` is a changed file and `D` is a deleted file. In
review mode, a third section shows the changes that wait for a review.

`mode` shows a change of the permissions of a file. For the workspace, Sandpit
knows only if a file is executable (0755) or not (0644).

Compare two checkpoints, or print the changes of the workspace as a patch:

```console
$ sandpit checkpoint diff claude-my-app before-refactor after-refactor
$ sandpit checkpoint diff claude-my-app before-refactor --patch
```

The comparison does not show the ignored files, empty folders, the shadow
folders and the Docker data.

## Go back to a checkpoint

```console
$ sandpit checkpoint restore claude-my-app before-refactor
Sandbox claude-my-app is back to checkpoint before-refactor (running).
The state from before the restore is checkpoint cp-0cd5a6e8. To undo the restore, run: sandpit checkpoint restore claude-my-app cp-0cd5a6e8
```

A restore first saves the state of now in a new checkpoint. So you can
always go back from a restore.

- **Disk.** The daemon stops a running sandbox, puts the disk of the
  checkpoint in its place, and starts the sandbox again. The agent and the
  other programs stop. The conversation of the agent is on the disk, so it
  also goes back.
- **Workspace.** The daemon writes the files of the checkpoint and removes
  the files that came after it. It does not touch your branches and your
  index. It also does not touch the files that Git ignored at the time of
  the checkpoint, also when `.gitignore` is different now. When you made
  commits after the checkpoint, the commits stay, and `git status` shows the
  difference.

The parts that a restore puts back:

| Mode | Default | Other choice |
| --- | --- | --- |
| `direct` | The disk and the workspace | `--only disk` or `--only workspace` |
| `review` | Only the disk, because the workspace has your own files | `--only workspace` |
| `clone` and `mountless` | The disk | None |

If you change a file of the workspace during the restore, your version
stays, and the restore shows a warning with the name of the file. A restore
also keeps the files that the checkpoint left out, for example a repository
in the workspace that is now a normal folder. The warning names them.

### Undo an apply in review mode

`sandpit apply` prints the checkpoint from before the apply. To undo the
apply, restore its workspace:

```console
$ sandpit apply claude-my-app
...
The workspace from before the apply is checkpoint cp-91c3d4e0. To undo the apply, run: sandpit checkpoint restore claude-my-app cp-91c3d4e0
```

The changes then wait for a review again, and `sandpit diff` shows them. In
the desktop app, select **Undo the apply** after an apply in the **Changes**
tab.

A new start of the sandbox after an apply removes the applied changes from the
disk of the sandbox, because the host has them. A restore after this start
undoes the apply on the host, but `sandpit diff` does not show the changes. Only
the checkpoint that the restore prints has them. The restore shows a warning
with the command that gets them back. The warning also counts the files that
you changed on the host after the apply.

This checkpoint also has the files that the apply changes and that Git
ignores, for example `.env`. So the restore brings them back too. When the
checkpoint cannot have one of them, for example a file of more than 256 MiB,
`sandpit apply` shows a warning with its name. A fork from this checkpoint
does not get the ignored files.

### When a restore cannot work

- **Another template.** `sandpit recreate` can give a sandbox a new
  template. The disk of an older checkpoint does not fit it. You can still
  restore the workspace with `--only workspace`.
- **Another backend.** The disk of a checkpoint fits only sandboxes of the
  same backend.
- **A driver plug-in.** A [plug-in backend](plugins.md) cannot copy a disk.
  Its sandboxes have only checkpoints of the workspace.

## Automatic checkpoints

The daemon can make checkpoints itself. Three keys of
[settings.yaml](configuration.md) control this:

```yaml
checkpoints:
  before_run: false
  before_apply: true
  keep: 10
```

- `before_run: true` makes a checkpoint of the disk and the workspace each
  time that the agent starts. This is off by default, because a copy of a
  large disk needs time and space on some file systems. When the daemon
  cannot make the checkpoint, the agent starts all the same. The daemon log
  tells why, and a start of the sandbox shows a warning.
- `before_apply` makes a checkpoint of the workspace before `sandpit apply`
  writes to it. The daemon waits at most 30 seconds for this checkpoint.
  When it cannot make the checkpoint, the apply goes on, and a warning tells
  why. There is no automatic checkpoint before a discard.
- `keep` is the number of the automatic checkpoints that each sandbox keeps.
  The daemon removes the oldest ones. The checkpoints from before a restore
  count too. To keep a state, make a checkpoint yourself.

## Disk space

- On APFS, Btrfs and XFS with reflinks, a checkpoint shares its blocks with
  the sandbox. It needs almost no time and no space. It uses space only for
  what changes later. `sandpit checkpoint ls` shows `(shared)`.
- On another file system, for example ext4, a checkpoint is a full copy of
  the disk. The daemon needs free space for the size of the disk and 1 GiB.
  Otherwise the command stops before the copy, and shows the sizes.
- The copies of the workspace share the files that are the same.

`sandpit df` shows the space of the checkpoints of each sandbox. The disk
limit of a sandbox does not count its checkpoints.

Remove the checkpoints that you do not need:

```console
$ sandpit checkpoint rm claude-my-app before-refactor
```

A sandbox has at most 100 checkpoints of your own. `sandpit rm` and
`sandpit prune` remove a sandbox with all its checkpoints. They ask first when
you made some of them, unless you use `--force`. The forks of the sandbox stay.

`sandpit move` does not move checkpoints. It removes them with the sandbox on
the source, and asks first when you made some of them. To keep them, use
`sandpit move --keep`.

## Fork a sandbox

A fork is a new sandbox with a copy of the disk of its source. The fork and
the source are independent. The source does not change, and it can run on.

```console
$ sandpit fork claude-my-app try-sqlite --worktree try-sqlite --start
Sandbox try-sqlite created (running).
Its workspace is the Git worktree /home/me/src/my-app.worktrees/try-sqlite with the branch try-sqlite.
To work in it, run: sandpit attach try-sqlite
```

To start from a checkpoint and not from the state of now, use
`--checkpoint`:

```console
$ sandpit fork claude-my-app old --checkpoint before-refactor
```

### The workspace of a fork

| Mode of the source | Option | The workspace of the fork |
| --- | --- | --- |
| `direct` | None | The same host folder. The two agents see and can overwrite the changes of each other. The fork shows a warning. |
| `review` | None | The same host folder as the read-only lower layer. Each sandbox has its own changes. |
| `direct` or `review` | `--worktree BRANCH` | A new Git worktree with the new branch `BRANCH`, in `<repository>.worktrees/BRANCH`. |
| `direct` or `review` | `--workspace DIR` | A new folder with the files, and no Git repository. |
| `clone` | None | Its own copy of the clone. The host gets the remote `sandpit-<fork>`. |
| `mountless` | None | Its own copy of the working folder. |

With `--worktree` and `--workspace`, the fork copies the files of the
workspace, also the changes that are not in a commit. It does not copy the
files that Git ignores. Install the dependencies in the fork again.

The new workspace has another path. Some agents keep their conversations for
each path, so the agent of the fork can start with no earlier conversation.

### What a fork gets

| The fork gets | The fork does not get |
| --- | --- |
| The agent, its arguments and the environment variables | The published ports |
| The mode, the backend, the template, the resources and the working folder | The kit volumes |
| The extra mounts, the shadow folders and the [package caches](package-caches.md) | The secrets that only the source has (`--sandbox`) |
| The network rules of the source | The MCP servers that only the source has |
| The kits, with their options and approvals | The checkpoints of the source |
| The settings of the SSH agent, of the display and of the MCP gateway | The labels of an environment file |
| The accounts, the model and the setting `--ask` | The [conversation history](history.md) on the host, and the [token counts and the budget](usage.md) |
| The restart policy and the idle timeout | The automatic removal (`--rm`) |

The conversations on the disk of the source are also on the disk of the fork.
So `sandpit run --continue` in the fork goes on with the last conversation, when
the path of the workspace is the same.

A global secret works in the fork, as in each sandbox. The fork gets its own
credential placeholders. A file on the disk with a placeholder of the source
does not work in the fork.

The command shows a warning for the published ports, the kit volumes, the
secrets and the MCP servers that the fork does not get. `sandpit inspect` shows
the warnings again. The warning about a port, a secret or an MCP server goes
away when you add it to the fork.

### Remove a fork

```console
$ sandpit rm --worktree try-sqlite
```

With `--worktree`, `sandpit rm` also removes the Git worktree. It stops when
the worktree has files that are not in a commit, for example the changes that
the fork copied. Commit them first. With no `--worktree`, `sandpit rm` keeps
the worktree. It never removes the new folder of `--workspace`. A worktree also
stays when the fork fails after it made the worktree.

To run one prompt more than one time and compare the results, a
[task](parallel-agents.md) is easier than forks.

## When something stops in the middle

Each command keeps the old state until the new state is complete. `Ctrl-C`
stops the operation on the daemon.

| What stops | What you have |
| --- | --- |
| A create of a checkpoint | The sandbox as before, and no checkpoint. The sandbox can write again. |
| A restore, before it changes the sandbox | The sandbox as before. |
| A restore, during the change of the disk | The next start of the daemon or of the sandbox completes the change. |
| A restore, during the change of the workspace | Files of the two states. `sandpit inspect` and the next start of the sandbox show the command that completes the restore, and the command that goes back. |
| A fork | The source as before. When the daemon stops, the next daemon removes the new sandbox. The new folder or worktree stays. |

## Use checkpoints from a program

The API and the SDKs have the same functions. See
[Checkpoints and forks](api.md#checkpoints-and-forks) in the API page.
