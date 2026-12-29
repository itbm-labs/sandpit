# Workspaces

This page explains how a sandbox sees your host files: the workspace modes
(clone mode and review mode included), extra mounts, the folders of a
microVM, workspaces on Windows, file ownership, the protection of Git
paths, linked worktrees, shadow folders and files, file copy, the workspace
warnings and file watchers.

## Workspace modes

| Mode | How it works | The agent writes to host files |
| --- | --- | --- |
| `direct` | The host folder is in the sandbox at the same absolute path. Changes show at once on both sides. For a microVM, see [Host changes in a microVM](#host-changes-in-a-microvm). | Yes, in the workspace only |
| `mountless` | No host files. The agent works in the template working folder, `/home/agent/workspace`, on the sandbox disk. | No |
| `clone` | The host repository is read-only at `/run/sandbox/source`. The agent works in a private clone. Its work tree is on the disk of the sandbox, and not in a folder of the host. The host gets a `sandpit-<name>` Git remote. | No |
| `review` | The host folder is the read-only lower layer of an overlay. `sandpit diff` shows the changes, and `sandpit apply` copies them to the host. See [Review mode](#review-mode). | Only after `apply` |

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
  included. Use Git to review and undo its changes. To hide a file from the
  agent, use a [shadow file](#shadow-files). The first sandbox of a folder
  with such files shows [a tip](#the-files-with-secrets-of-a-project).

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
- The sandbox sees the repository read-only at `/run/sandbox/source`, with the
  files that `.gitignore` ignores. For a linked worktree, it also sees the main
  Git directory read-only at its own path.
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
the remote `source`, which is the host repository, and the remote `origin`
(see [The remote origin](#the-remote-origin)). While the clone runs, the sandbox has the state
`starting`. The clone can take 10 minutes at most. If it fails, the sandbox
stops with the state `error` and the error message of Git. Correct the
problem, then start the sandbox again. `sandpit stop` during the clone
stops Git and the sandbox.

The agent starts in the clone. Its files stay on the sandbox disk until
`sandpit rm`.

#### The remote origin

The clone gets the remote `origin` with the URL that `origin` has in your
repository. So the agent can push a branch, and tools such as `gh` find the
repository.

- Sandpit removes the credentials from the URL. When the sandbox has a
  secret for the host, the gateway adds the credentials to HTTPS requests. See
  [Credentials](credentials.md). An SSH URL needs
  [SSH agent forwarding](credentials.md#ssh-agent-forwarding).
- The clone has the branches `origin/*` that your repository has. Your
  branch follows the same branch of `origin` as on the host.
- A `git push` with no remote goes to `origin`.
- When your repository has no `origin`, or its URL is a path on the host, the
  clone has only `source`.
- The network policy must permit the host of the URL.

To make a clone with no `origin`, use `--no-origin`. To turn `origin` off for
all new sandboxes, set [`clone.origin`](configuration.md#keys) to `false`.

#### See the changes of the agent

`sandpit diff <name>` compares the files of the clone with the newest commit
that your repository also has. So it shows the commits of the agent, and the
files that are not committed, new files included:

```console
$ sandpit diff claude-my-app --stat
 main.go   | 12 +++++++-----
 README.md |  3 +++
 2 changes, 10 insertions(+), 5 deletions(-)
The clone has 2 commits of the branch main, after the commit 1f6c0a9d2b7e.
The branches sandpit-claude-my-app/* of /home/me/src/my-app have the commits. Merge them with: git -C /home/me/src/my-app merge sandpit-claude-my-app/main
```

- The options `--stat`, `--name-only`, `--name-status`, `--binary` and `-U`
  work as in [review mode](#see-the-changes). `--git` and `--ignored` do not
  work.
- For a stopped sandbox, the diff has only the commits that Sandpit got at the
  stop. A warning tells you when the clone has more.
- `sandpit apply` does not work in clone mode. Merge the commits. To take
  changes that are not committed, give the patch to Git:

  ```console
  $ sandpit diff claude-my-app --binary | git apply
  ```

#### Get the commits of the agent

Sandpit gets the commits of the agent into your repository for you. It does
this when an agent session of `sandpit run` or `sandpit attach` ends, when
the sandbox stops, and before `sandpit rm -f` removes a running sandbox. The
commits come into the branches `sandpit-<name>/*`. Your branches and your
files do not change.

```console
Sandbox claude-my-app has 2 commits that you did not merge. The branches sandpit-claude-my-app/* of /home/me/src/my-app have them. Merge them with: git -C /home/me/src/my-app merge sandpit-claude-my-app/main
```

1. Examine the commits:

   ```console
   $ git log main..sandpit-<name>/main
   ```

2. Merge them:

   ```console
   $ git merge sandpit-<name>/main
   ```

To make a local branch or a pull request from the clone, also with the files
that are not in a commit, use [`sandpit pr`](parallel-agents.md#open-a-pull-request-with-the-work-of-a-sandbox)
in place of these steps.

You can also get the commits at any time while the sandbox runs:

```console
$ git fetch sandpit-<name>
```

- Sandpit gets commits only. Changes that the agent did not commit stay in
  the clone. `sandpit inspect <name>` shows the number of files with such
  changes, and the number of Git stash entries.
- When the HEAD of the clone is not on a branch, its commits come into the
  branch `sandpit-<name>/detached-HEAD`.
- When only a tag has a commit, the commit comes into the branch
  `sandpit-<name>/tags/<tag>`. Sandpit does not make the tag in your
  repository. To get the tags, run `git fetch sandpit-<name> --tags` while the
  sandbox runs.
- If the clone has a branch with one of these names, Sandpit adds a number, for
  example `sandpit-<name>/tags-2/<tag>`.
- Sandpit does not get more than 1 GiB of new objects. `sandpit inspect`
  then shows a note. Use `git fetch` for such a clone.
- For a stopped sandbox, `git fetch sandpit-<name>` gives the branches that
  Sandpit got at the stop. When Sandpit could not get them, the command
  tells you to start the sandbox first.
- While a [task](parallel-agents.md#what-an-attempt-sees) runs, Sandpit does
  not get the commits of its attempts. The task keeps the results.
- To get the commits only with `git fetch`, set
  [`clone.auto_fetch`](configuration.md#keys) to `false`. Sandpit then only
  counts the commits.

`git fetch` runs the Git remote helper `git-remote-sandpit`, which Git finds
in `PATH`. The packages, the tarball and `make install` add it as a link to
`sandpit`. `sandpit doctor` checks it. The fetch writes only
`refs/remotes/sandpit-<name>/*`, and it gets no tags. A push to the remote
is refused.

The commits come from the sandbox, so do not trust them. Sandpit checks each
object that it gets with the rules of `git fsck`. By default, `git fetch`
does not do this. Tell Git to check each object that a fetch gets:

```console
$ git config fetch.fsckObjects true
```

#### What the clone does not have

- Changes that you did not commit on the host, and files that Git does not
  track. When you make the sandbox, a warning gives their names. To copy
  them, see [Copy files that Git does not
  have](#copy-files-that-git-does-not-have).
- Submodules. Run `git submodule update --init` in the sandbox when the
  network policy permits the URLs of the submodules.
- The files of Git LFS. They are pointer files, unless the template has
  Git LFS and the network policy permits the LFS server.

#### Copy files that Git does not have

A new clone, and a new worktree of [`--worktree`](#make-a-worktree-for-a-parallel-agent),
has only the files of a commit. Sandpit can copy more host files into it, for
example an `.env` file:

- Name the files with `--include PATTERN`. You can give the option again. A
  pattern has the syntax of `.gitignore`, and it finds only files that Git
  does not track:

  ```console
  $ sandpit run claude --mode clone --include .env --include 'config/*.local'
  ```

- To copy the same files each time, write the patterns to the file
  `.worktreeinclude` at the top of the repository. Claude Code uses the same
  file. Sandpit copies a file that matches a pattern only when `.gitignore`
  also ignores it:

  ```text
  .env
  .env.local
  config/secrets.json
  ```

- To copy your changes that are not committed, and the new files that
  `.gitignore` does not ignore, use `--include-uncommitted`. Files that you
  deleted are also deleted in the copy. For a worktree, the new branch must
  start at your current commit.

Sandpit copies the files one time: into a clone at the first start, and into a
worktree when it makes the worktree. `sandpit inspect <name>` shows the copied
files. A file that you copy is in the sandbox, so the agent can read it: do
not copy a file with secrets that the agent must not have. Use
[credentials](credentials.md) for these.

A copied file in a clone does not count as work of the agent while the agent
does not change it. `sandpit rm` then does not ask about it.

- Sandpit copies at most 50000 files and 2 GiB. For more files, it copies
  none and shows a warning.
- A symbolic link that points out of the repository, a device file and a FIFO
  are not copied. A warning gives their names.

#### Remove the sandbox

`sandpit rm` deletes the clone with the sandbox disk. So `sandpit rm`,
`sandpit prune`, the terminal UI and the desktop app ask first when the clone
has work that is not on the host:

```console
$ sandpit rm claude-my-app
Sandbox claude-my-app has 1 file that is not committed. Remove the sandbox and lose this work? [y/N]
```

- The numbers come from the check at the last stop. The stop first ends the
  processes in the sandbox, so the check also finds a commit that a process
  makes when it ends.
- When Sandpit did not check the clone, for example because the host lost
  power or because a new fork did not start yet, the question tells you. Start
  and stop the sandbox to check the clone.
- `sandpit rm -f` does not ask. For a running sandbox, it first gets the
  commits. Then it shows a warning about the work that it deleted.
- `sandpit rm` removes the remote `sandpit-<name>` from the host repository,
  but only when its URL is still `sandpit::<name>`. If you changed the URL,
  the remote stays, and `sandpit rm` shows a warning.
- `sandpit rm` removes the branches `sandpit-<name>/*` that you merged. A
  branch with commits that no other branch or tag has stays, and
  `sandpit rm` shows its name. Delete such a branch with
  `git branch -r -D sandpit-<name>/<branch>`.
- When you make a sandbox with the same name again, Sandpit renames the
  branches that stayed, for example to `sandpit-<name>_1/main`.

### Review mode

In review mode, the agent cannot change your host files. The writes of the
sandbox go to an overlay on the sandbox disk. You examine the changes with
`sandpit diff`. Then you copy the changes that you accept to the host with
`sandpit apply`. Use review mode for an agent or a task that you do not
trust yet.

```console
$ cd ~/src/my-app
$ sandpit run claude --mode review --shadow node_modules
```

- The sandbox sees the workspace at the same absolute path, as in direct
  mode. On Windows, it sees the [guest path](#workspaces-on-windows) of
  the workspace. The agent starts in this folder.
- The host workspace is the read-only lower layer of the overlay. The
  writes of the sandbox go to the upper layer. The host workspace changes
  only when you run `sandpit apply`.
- The sandbox sees the host changes of the files that it did not change.
  A file that the sandbox changed shows the version of the sandbox.
- Extra folders must be read-only. Give them with `--mount SRC:DST:ro`.
  The create refuses an extra folder that the sandbox can write, because
  only `sandpit apply` writes to the host.
- `--shadow` and `--worktree` work. Put dependency and build folders in
  [shadow folders](#shadow-folders), so that the dependencies of the host and
  of the sandbox stay apart. When a project has `package.json`,
  `pyproject.toml` or a similar file, and Git ignores its dependency folder,
  `sandpit run` and `sandpit create` show a tip with the command:

  ```text
  Tip: sandpit update claude-my-app --shadow node_modules keeps the dependencies out of the review.
  ```

- The sandbox cannot write the Git files of the host, so Sandpit does not
  watch them (see [Protected Git paths](#protected-git-paths)). Apply
  never writes a path in `.git`.
- The workspace check of the create looks only for a network folder (see
  [Workspace warnings](#workspace-warnings)).

#### The overlay on each backend

| Backend | Who makes the overlay | Upper layer |
| --- | --- | --- |
| `gvisor` | The helper process of the sandbox (`sandpit-vmm`) mounts the overlay on the host before gVisor starts. gVisor then sees the merged view at the workspace path. | `<data>/sandboxes/<id>/review/upper` on the host |
| `libkrun`, `vz`, `openvmm` | The guest agent mounts the overlay in the guest kernel at the start of the virtual machine. The workspace comes into the virtual machine with virtio-fs. The host side of virtio-fs also refuses writes to it. | The `review/upper` folder on the disk of the sandbox |

In both cases, the sandbox sees the upper layer read-only at
`/run/sandpit-review/upper`. Only root in the sandbox can read this folder.
On the `gvisor` backend, the daemon reads the changes from the upper layer
on the host. On the other backends, the guest agent reads the changes and
sends them to the daemon. The daemon compares the changes with the host
workspace.

#### See the changes

A change is an entry of the sandbox that is not the same as the host entry
now. A file that the sandbox copied with no change is not a change. The
removal of a host folder is a removal of each entry in it. The changes in
`.git` folders and of ignored paths are not in the list (see [Git data and
ignored paths](#git-data-and-ignored-paths)).

1. Show the changes as a patch:

   ```console
   $ sandpit diff claude-my-app
   ```

2. Show the number of changed lines of each file:

   ```console
   $ sandpit diff claude-my-app --stat
   ```

3. Show the changes of some files and folders only:

   ```console
   $ sandpit diff claude-my-app src/ README.md
   ```

A folder selects all the changes in it. Sandpit finds a PATH in this way:

- When the current folder is in the workspace, a relative PATH starts at the
  current folder, as with `git diff`.
- In another folder, and with a remote host (`--host`), a relative PATH
  starts at the workspace.
- An absolute PATH must be in the workspace.

The paths in the output always start at the workspace.

| Option | Output |
| --- | --- |
| (none) | A patch in the format of `git diff`. |
| `--stat` | The number of changed lines of each file, and a summary line. |
| `--name-only`, or the global `-q` | Only the paths. |
| `--name-status` | A letter for the kind of each change (`A` added, `M` modified, `D` deleted, `T` type changed), a mark (`!` in conflict with the host, `x` refused) and the path. |
| `--format json` | The list of changes, with their digests and notes. |
| `--binary` | The patch, with the content of the binary files. |
| `--ignored` | Also the changes of the paths that `.gitignore` ignores. |
| `--git` | Also the changes in `.git` folders. Use it with `--stat`, `--name-only`, `--name-status` or `--format json`. |
| `-U N` | The patch with N lines of context, from 0 to 100. The default is 3. |
| `--color auto\|always\|never` | Colour for the patch and the `--stat` output. `auto` gives colour only on a terminal, when `NO_COLOR` is empty and `TERM` is not `dumb`. |

A path with a special character is in double quotes, with C escapes, as
Git shows it. The patch comes from the sandbox, so it is untrusted data. On
a terminal, and with colour, `sandpit diff` shows each control character
as an escape sequence, for example `\x1b`. Thus the sandbox cannot send
commands to your terminal. To a file or a pipe with no colour, the patch
keeps its bytes, so that `git apply` can read it:

```console
$ sandpit diff claude-my-app --binary > changes.patch
$ git apply --check changes.patch
```

Without `--binary`, the patch has only a line that tells that a binary file
is different. `git apply` then refuses the patch, and `sandpit diff` shows
a warning with the number of these files. To apply the other files only,
use the `--exclude` option of `git apply`. A patch never has the content of
a file that is larger than 64 MiB. Use `sandpit apply` for such a file.

In the JSON output, a change can have notes. Examine a change with notes
with care before you apply it:

| Note | Meaning |
| --- | --- |
| `mode` | The permission bits changed. |
| `executable` | The change adds an execute bit to a file. |
| `setuid-dropped` | The sandbox file has the set-user-ID or set-group-ID bit. Apply removes these bits. |
| `host-code` | Host tools can run the file, for example `Makefile`, `package.json`, `.envrc`, `.npmrc` or a file in `.vscode/`, `.githooks/` or `.devcontainer/`. |
| `host-edited` | The host changed the file while the sandbox ran, before the sandbox wrote it. See [Conflicts with the host](#conflicts-with-the-host). |
| `large` | The file is larger than 8 MiB. The patch shows it as a binary file, with no lines. |

#### Git data and ignored paths

Two kinds of changes are not in the list. They also do not count in the
questions, in the exit code and in the number of changes that
`sandpit inspect`, `sandpit stop` and `sandpit rm` use. `sandpit diff` and
`sandpit apply` show one line on stderr for each kind.

- **The changes in `.git` folders.** The Git data of the sandbox is private
  to it. An agent can commit, make branches and change the index, and apply
  never copies these changes. The line tells how many commits the sandbox
  has that the host does not have:

  ```text
  Sandbox claude-my-app has 2 commits in its private .git folder. Apply never copies Git data. To get the commits of an agent, use clone mode.
  ```

  To list the entries, use `sandpit diff NAME --git --name-status`. The line
  shows "at least" when the sandbox has a commit that the daemon cannot
  count, for example in a pack file after `git gc` or `git fetch`.

- **The changes of ignored paths**, for example `node_modules` after `npm
  install`. The line tells the number of changes and the paths with the most
  changes:

  ```text
  8208 changes in ignored paths (node_modules, dist and 3 more) are not in the list. Add --ignored to see them.
  ```

  To select these changes, add `--ignored` to `sandpit diff` or
  `sandpit apply`. Or give the PATH, for example `sandpit apply NAME dist`.
  To keep a dependency folder out of the review, use
  `--shadow node_modules` (see [Shadow folders](#shadow-folders)).

The daemon uses the rules of Git to find the ignored paths. It reads each
`.gitignore` file in the workspace and `.git/info/exclude` of the host. A
`.gitignore` file that the sandbox changed counts as the sandbox has it. A
file that the host repository tracks is never ignored. The daemon does not
read your personal ignore file (`core.excludesFile`).

If you remove the sandbox, the commits and the ignored files are lost with
it. `sandpit rm` does not ask about them.

#### Apply the changes

1. Examine the changes:

   ```console
   $ sandpit diff claude-my-app
   ```

2. Apply some changes:

   ```console
   $ sandpit apply claude-my-app src/main.go docs/
   ```

3. Or apply all changes. Apply shows the number of changes and asks first:

   ```console
   $ sandpit apply claude-my-app
   ```

| Option | What it does |
| --- | --- |
| `-n`, `--dry-run` | Shows what apply would do. Apply writes nothing. |
| `-f`, `--force` | Does not ask for a confirmation. Without a terminal, or with `--no-input`, an apply of all changes needs `-f`. |
| `-i`, `--interactive` | Asks about each change: `y` applies it, `n` skips it, `d` shows its patch and `q` stops. |
| `--merge` | Merges the text files that the host and the sandbox changed. See [Conflicts with the host](#conflicts-with-the-host). |
| `--conflict-markers` | Merges as `--merge`, and writes conflict markers where both changed the same lines. |
| `--skip-conflicts` | Leaves out the changes that are in conflict with the host, and applies the others. |
| `--overwrite` | Applies also the changes that are in conflict with the host. |
| `--ignored` | Selects also the changes of the paths that `.gitignore` ignores. |
| `--discard` | Discards the selected changes, and does not copy them. See [Discard changes](#discard-changes). |

Apply shows one line for each change, for example
`applied   write    src/main.go`. It exits with code 1 when a change is
refused or in conflict with the host, and when it writes conflict markers.

When apply asks about the changes, it sends the digests of the changes
that it showed. The `d` answer of `--interactive` sends the same digests
with its request for the patch. The sandbox can change a file between two
reads, so the daemon checks the files against these digests:

- When a file is not the file of the digests, the `d` answer fails with
  "the changes are not the changes of the diff that you saw", and apply
  writes nothing. When the file changes after your answer, the change is
  in conflict, and apply writes nothing. Run the command again.
- When the sandbox gave no SHA-256 of a file, apply refuses the file,
  because it cannot check the file. The guest agent hashes at most 16 GiB
  of files for one list, so only a very large diff has such files. To
  apply such a file, give its PATH: `sandpit apply NAME PATH`.

Thus apply writes only the content that you saw. The Changes tab of the
desktop app works the same way.

Before an apply writes, the daemon makes a checkpoint of the workspace. To
undo the apply, restore the checkpoint that apply prints. See
[Undo an apply in review mode](checkpoints.md#undo-an-apply-in-review-mode).

Apply checks each change again before it writes:

- It writes each file to a temporary name in the target folder. It checks
  the SHA-256 of the data against the list of the sandbox. Then it renames
  the file over the target. Thus a host file is never half written.
- It never writes through a symbolic link, and each parent folder must be
  a real folder on the host.
- It removes the set-user-ID, set-group-ID and sticky bits of the sandbox. A
  folder that the host already has keeps its set-group-ID bit, so its new files
  get the group of the project.
- It removes a host folder only when it removes each entry in the folder.
  When the host folder has an entry that the diff does not show, the
  change is in conflict.
- When the daemon runs as root, the new entries get the owner of the
  workspace folder.
- On a host that ignores the case of names (macOS and Windows), it
  refuses a name that the host cannot tell from another name.

Apply never copies a refused change. `sandpit diff` shows a warning for
the first 20 refused changes, and then the number of the others. Apply refuses:

- a symbolic link with an absolute target, or with a target out of the
  workspace,
- a FIFO, a socket or a device file,
- a name that is not valid UTF-8 or that has a backslash,
- each path with a `.git` name, so that apply never writes Git metadata,
  hooks or configuration. Only `sandpit diff --git`, or a PATH in a `.git`
  folder, shows such a change,
- an entry that the overlay keeps in another place (an overlay redirect).

To remove a refused change from the diff, discard it.

After an apply, the host and the sandbox have the same files, so a later
diff does not show them. When you then change, remove or restore an applied
file on the host, a running sandbox gets the host version within some
seconds. This is also true for the result of a merge. Sandpit does not
change the file in the sandbox in these conditions:

- The sandbox changed the file after the apply. The change is then in the
  diff.
- A program in the sandbox has the file open for writing. Sandpit tries
  again some seconds later.
- The host file has more than 8 MiB, or the change is a folder or a symbolic
  link.
- The sandbox started with an older version of Sandpit.

In the last two conditions, the sandbox sees the host version after its next
start.

#### Conflicts with the host

While the sandbox runs, the daemon looks for new entries in the upper layer
every few seconds, and after each host change in the workspace. When the
sandbox writes a path for the first time, the daemon records the host
version of the path: the base. A change is in conflict with the host when
the host entry is not the base any more. The base does not change when the
sandbox writes the path again.

| Reason | Meaning |
| --- | --- |
| the host file changed after the sandbox read it | The host entry is not the base. |
| the host file changed after the last apply | The host entry is not the version that apply wrote. The last apply is the base. |
| the host has a new file at this path | The host had no entry at this path, or apply removed it. |
| the host removed the file after the sandbox read it | The base is gone. |
| the host file changed at about the same time, so Sandpit cannot tell if the sandbox read the new version | The sandbox and the host changed the path between two looks of the daemon, or while no daemon ran. |
| the host file has changes of the last merge that the sandbox file does not have | The sandbox changed its file again after an apply with `--merge`. Use `--merge` again. |

The reason "at about the same time" can show a conflict where there is none.
For example, you renamed the folder of the file, or added a file to it.
Examine the patch.
When the sandbox version has your host change, add `--overwrite`.

A sandbox of an earlier version of Sandpit has no bases. The daemon records
them when it looks at the sandbox for the first time. A host file that
changed after the create is then in conflict.

`sandpit diff` shows a warning for the first 20 conflicts, and then the number
of the others. To see all of them, use `--name-status` or `--format json`.

When a selected change is in conflict, apply writes nothing. To continue:

1. Examine the change. The old side of the patch is the host version now:

   ```console
   $ sandpit diff claude-my-app README.md
   ```

2. Merge the text files that the host and the sandbox changed:

   ```console
   $ sandpit apply claude-my-app --merge
   ```

   The merge starts from the base and has the rules of `git merge-file`. A
   change of only one side goes into the host file. When both sides changed
   the same lines, or lines next to each other, the file stays in conflict.

3. For a file that stays in conflict, use one of these options:

   - `--conflict-markers` writes both versions into the host file, between
     the lines `<<<<<<< host` and `>>>>>>> sandbox`. Correct the file on the
     host.
   - `--overwrite` writes the sandbox version over the host version.
   - `--skip-conflicts` leaves the file out, and applies the other changes.

To see the result first, add `--dry-run`. `--overwrite` does not work with the
other options.

Apply can merge a file only in these conditions:

- The host and the sandbox have a text file at the path, of at most 4 MiB
  and 500000 lines each.
- The daemon has the content of the base. It keeps the content of text files
  of at most 1 MiB, and at most 128 MiB for one sandbox. Without the base,
  only `--conflict-markers` helps. Each difference is then a conflict.

After a merge, the running sandbox gets the merged file, as after a host
change of an applied file. When the sandbox writes the file before that, the
change is in conflict. The next `--merge` puts it into the host file.

The patch always shows the real host content. On the `libkrun`, `vz` and
`openvmm` backends, the list of the upper layer comes from the sandbox. A
sandbox that sends a false list can hide a conflict, but it cannot change
the host side of the patch.

An agent can read a file, then you edit the file on the host, and then the
agent writes its version. The base is then your version, so there is no
conflict, but your edit can be missing in the sandbox version. Such a change
has the note `host-edited` in the JSON output, and `sandpit diff` and
`sandpit apply` show a warning. Examine the patch before you apply the
change.

#### Discard changes

A change that you do not want stays in the overlay until you discard it.

```console
$ sandpit apply claude-my-app build/ --discard
```

- The discarded changes leave the diff at once. The host workspace does not
  change.
- The sandbox keeps its version of the files until its next start.
- An apply of all changes with `--discard` asks first, as for an apply.

#### What the next start removes

At each start, before the sandbox sees the overlay, Sandpit removes from
the upper layer each entry that you applied or discarded. It removes an
entry only when the entry is still the same. The type, the SHA-256 of a
file and the target of a link must not change. An entry that the sandbox
changed again stays.

An entry also stays when the sandbox removed its folder and made it again, and
one of these conditions is true:

- The host folder has a file that the new folder does not have.
- The host folder is a Btrfs subvolume.

After the start, the sandbox sees the host version of these files again,
also the host changes that you make later. When the sandbox writes such a
file again, the base is the host version of that time.

#### Review a stopped sandbox

- On the `gvisor` backend, `sandpit diff` and `sandpit apply` also work on
  a stopped sandbox. The daemon reads the upper layer on the host. A start
  of the sandbox waits until they end.
- On the `libkrun`, `vz` and `openvmm` backends, the upper layer is in the
  disk image of the sandbox. `sandpit diff` and `sandpit apply` then give an error.
  Start the sandbox first:

  ```console
  $ sandpit start claude-my-app
  ```

`sandpit stop` first ends the processes in the sandbox. Then it counts the
changes, for at most 10 seconds. A stop with `-t 0` does not count them.
`sandpit inspect` shows the count of the last check, for example
`Review: 3 changes not applied (checked 10:42)`. A diff, an apply and a
stop are checks. When the count can be too small, `sandpit inspect` shows
`there can be more now`.

When a `sandpit run` session of a sandbox in review mode ends, the command
shows the number of changes. It also shows the commands to see and apply
them.

#### Remove a sandbox in review mode

The changes that you did not apply are lost with the sandbox disk.
`sandpit rm` asks first when the last check found such changes, and when
Sandpit did not count them, for example in a fork that did not start yet. To
see the changes, run `sandpit diff <name>`. `sandpit rm -f` does not ask. The
question of `sandpit prune` gives the number of changes that the stopped
sandboxes lose.

#### Limits of review mode

- A rename of a folder that the host has fails with the error "Invalid
  cross-device link" (`EXDEV`). Most tools then copy the folder and remove
  the old folder, as `mv` does. The diff then shows the removal of the old
  folder and each entry of the new folder.
  `git mv` does not copy the folder, so it fails. Use `mv`, and then
  `git add -A`.
- Programs in the sandbox see the host changes of the files that the
  sandbox did not change. But they get no inotify events for these changes,
  because Sandpit does not replay host file events in review mode. For a
  microVM, see also [Host changes in a microVM](#host-changes-in-a-microvm).
- On the `gvisor` backend, the overlay keeps the names that the sandbox
  looked for. When a host program replaces a file, as most editors do,
  removes it or makes a new one, the daemon thus refreshes the overlay. The
  sandbox then sees the change, usually in less than one second. In these
  conditions, the sandbox can see the old file, or not see a new file:
  - A program in the sandbox has the old file open, or watches this file (not
    only its folder). After the program closes the file, the sandbox sees the
    new file at the next change of a host file name in the workspace.
  - `file_events.enabled` is `false`.
  - The daemon does not watch the folder (see
    [Large workspaces](#large-workspaces)).
  - The host has a Linux kernel older than 5.2.

  To correct this, stop the sandbox and start it again.
- The sandbox can have only read-only extra folders.
- Apply never writes a path in `.git`. Commits that the agent makes in the
  sandbox stay in the sandbox (see [Git data and ignored
  paths](#git-data-and-ignored-paths)). To get the commits of the agent, use
  [clone mode](#clone-mode). Or apply the changes, then commit on the host.
- For a [linked worktree](#linked-worktrees), the sandbox can read the main
  Git directory, so `git status` and `git diff` work. `git commit` fails.
  The create shows a warning.
- The `libkrun`, `vz` and `openvmm` backends cannot show the changes of a
  stopped sandbox. Start the sandbox first.
- On the `gvisor` backend, a FIFO that the sandbox makes stays in the
  memory of gVisor. It does not show in the diff, and the stop removes it.
- Hard links in the sandbox become separate files on the host.
- The diff lists at most 200000 entries of the upper layer, with at most
  32 MiB of paths and link targets. A diff of a sandbox with more entries
  shows a warning, and an apply of all changes needs PATHs.
- The patch shows a file larger than 8 MiB as a binary file. A patch has
  at most 256 MiB. For more changes, give PATHs, or use `--stat`.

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
`SRC` is a host path. `DST` is an absolute path in the sandbox, or a path
that starts with `~/`, for the home folder of the sandbox user. For example,
`--mount ~/src/notes:~/notes:ro` puts the folder at `~/notes` of the sandbox
user.

To give the agent your own instructions, skills and commands, you do not
need a mount. See
[Share your configuration of an agent](agents.md#share-your-configuration-of-an-agent).

## Sensitive folders

An agent can read all files of its workspace and of its mounts. So Sandpit
does not use these host folders without your answer:

- Your home folder, and each folder that holds it.
- A folder with keys or logins, for example `~/.ssh`, `~/.aws`,
  `~/.gnupg`, `~/.kube`, `~/.docker`, `~/.config`, `~/.claude` and
  `~/.codex`. On macOS, also `~/Library`. On Windows, also `AppData`.
- A file with a login, for example `~/.netrc` or `~/.docker/config.json`.

A project in one of these folders is not sensitive, for example
`~/src/my-app`, `~/.config/nvim` or `~/.claude/skills`. But each folder
below `~/.ssh`, `~/.aws` and the other folders that have only keys is.
Sandpit follows symbolic links before it checks a folder.

In a terminal, Sandpit tells what the agent can read, and asks:

```console
$ sandpit run claude ~/src/my-app --mount ~/.aws:~/.aws:ro
Warning: the mount /home/sam/.aws has private data. An agent in the sandbox can read ~/.aws (AWS credentials).
Give the sandbox this folder all the same? [y/N]
```

The default answer is no. Use a project folder, or run the agent with no
host folder:

```console
$ sandpit run claude --mode mountless
```

With no terminal, or with `--no-input`, the command stops. To accept the
folder with no question, add `--allow-sensitive-folders` to `sandpit run`,
`sandpit create`, `sandpit update`, `sandpit env up` or `sandpit move`.

A sandbox must never see the folders of Sandpit. So you cannot use a folder
that holds one of them, also not with `--allow-sensitive-folders`. Your home
folder usually does, because the data folder is `~/.local/share/sandpit`:

```console
$ cd ~
$ sandpit run claude
Error: the workspace /home/sam is your home folder. An agent in the sandbox can read all your files, also ~/.ssh (SSH keys), ~/.aws (AWS credentials). It also holds the Sandpit folder /home/sam/.local/share/sandpit, which a sandbox must not see
Hint: Use a project folder, or run the agent with no host folder: --mode mountless.
```

The settings are in `~/.config/sandpit`, so `~/.config` has the same limit.

The daemon does the same check for each client. The desktop app asks in a
dialog of its own. A request to the API gets `403 forbidden` with
the reason `sensitive_folder`, and `allow_sensitive_folders` accepts the
folder. The check is only for a new sandbox, and for a folder that
`sandpit update --mount` adds. A sandbox that you made with an earlier version
keeps its folders.

The check knows only the usual places. Look at the files of a folder
before you give it to an agent.

## Working folder

The agent, `sandpit exec` and an SSH session start in the workspace. To
start in another folder, give `-w` when you make the sandbox:

```console
$ sandpit run claude ~/src/monorepo -w packages/api
```

- A relative path starts at the workspace. In a mountless sandbox, it
  starts at the working folder of the template.
- An absolute path is a path in the sandbox, for example `-w /srv/tools`.
- A folder in the workspace or in an extra folder must exist on the host.
  Otherwise the command stops, and makes no sandbox.
- The sandbox makes another folder that does not exist.
- The agent still sees the full workspace.

If the folder goes away later, the agent starts in the workspace. The
working folder is fixed when `run` or `create` makes the sandbox.
`sandpit inspect NAME` shows it. For one command, use `sandpit exec -w DIR`.

## Folders in a microVM

On the microVM backends (`libkrun`, `vz` and `openvmm`), each sandbox is a
virtual machine with its own kernel. The host folders go into the virtual
machine with virtio-fs:

- The workspace and each extra folder are at the same paths as on the
  gVisor backend. On Windows, they are at their guest paths (see
  [Workspaces on Windows](#workspaces-on-windows)).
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

### Host changes in a microVM

The kernel of a microVM keeps some data about the files in a shared folder.
On the `libkrun` backend:

- When a host program writes to a file, the sandbox sees the new data and
  the new size at once.
- When a host program replaces a file, or removes or renames it, the kernel
  can use the old file for up to 5 seconds. Most editors replace a file when
  they save it. No setting of libkrun changes this time.
- The [file watcher](#file-watchers) of Sandpit makes the kernel look for
  the file again, usually in less than one second. It does this in the
  folders that the sandbox can write.

The full 5 seconds can thus apply in these conditions:

- The file is in a read-only extra folder.
- `file_events.enabled` is `false`.
- The daemon does not watch the folder (see
  [Large workspaces](#large-workspaces)).
- Too many files change at the same time (more than 4096 paths).

The `vz` and `openvmm` backends can also use old data for a short time.
On the `vz` backend, the kernel can also use the old size of a file. A
program that reads the file immediately after a host change can thus get
only a part of the new data. The file watcher usually corrects this in less
than one second.

A program that has the old file open continues to use the old file, as on
Linux without a sandbox.

In review mode, the overlay in the sandbox keeps the files that it found
before with no time limit. The daemon also watches the workspace of a
sandbox in review mode on a microVM backend, and tells the sandbox to look
for the changed files again. When the daemon does not watch the folder, or
when a program in the sandbox has the old file open, two problems can occur:

- A file that a host program replaced gives the error "Stale file handle".
- A new host file does not show, when the sandbox looked for its name
  before.

To correct this, stop the sandbox and start it again.

## Workspaces on Windows

On Windows, the openvmm backend shares each host folder with virtio-fs. A
Windows path cannot be a Linux path, so the sandbox sees each folder at a
guest path:

- The guest path has the form of Git Bash. For example,
  `C:\Users\me\src\app` is `/c/Users/me/src/app` in the sandbox. The drive
  letter is in lower case.
- A workspace or an extra folder must be on a drive with a letter. Sandpit
  refuses a network path (`\\server\share\...`), a device path
  (`\\?\...` or `\\.\...`) and a path with an alternate data stream (a
  colon after the drive).
- `--mount C:\src\reference:/reference:ro` gives an extra folder another
  path in the sandbox. The colon after the drive letter does not end the
  source. The destination is always a Linux path.
- Paths in error messages and logs of the sandbox are guest paths.

A file with no Linux owner, for example a file that a Windows program
made, belongs to the agent user in the sandbox. The share keeps the Linux
mode and owner that the sandbox sets in NTFS extended attributes. Thus an
executable bit that the sandbox sets stays. Windows programs do not use
it.

NTFS ignores the case of names. Sandpit compares host paths without case
too. Sandpit does not find a folder in which you turned on case
sensitivity (`fsutil file setCaseSensitiveInfo`). Do not use such a folder
as a workspace.

A copy from a sandbox (`sandpit cp`) and an apply of review mode
(`sandpit apply`) refuse names that Windows cannot keep:

- names with a control character or with one of `< > : " | ? * \`,
- names that end with a dot or a space, because Windows removes them,
- device names, such as `CON`, `NUL`, `COM1` or `LPT1`, also with an
  extension, such as `nul.txt`,
- names longer than 255 characters,
- two names that differ only in case. This rule can refuse two names that
  NTFS can keep apart.

In review mode, the diff shows a change with such a name as refused. NTFS
does not keep Linux modes, so the diff ignores a change of the mode, and
an apply sets no mode.

Windows lets a program make symbolic links only in Developer Mode or with
the right to make symbolic links (`SeCreateSymbolicLinkPrivilege`).
Without it, `sandpit cp` skips a symbolic link, and `sandpit apply`
cannot make one. Turn on Developer Mode in the Windows settings when you
need links.

For the file events on Windows, see [File watchers](#file-watchers).

## File ownership

The `agent` user in the sandbox has the UID of your host user. Files that
the agent makes in the workspace belong to you on the host.

On the gVisor backend, files that root makes in the sandbox (for example
with `sudo`) belong to a subordinate ID of your user on the host. While the
sandbox runs, your user cannot change these files on the host.

When the sandbox stops, Sandpit makes you the owner of these files. It does this
in the workspace and in each read-write mount, and again before `sandpit rm`
removes the sandbox. It changes only files that are newer than the sandbox.

Sandpit does not take the files of other users of the sandbox, for example of a
database in a container. The database needs them at the next start. `sandpit rm`
tells you when such files stay. To take them, use this command:

```console
$ sandpit fix-ownership --dry-run ~/src/my-app
$ sandpit fix-ownership ~/src/my-app
```

The command also works when the sandbox is gone and when the daemon does not
run. It asks before it takes files of other users than root, because rootless
Podman and rootless Docker on the host use the same user IDs. It does not follow
symbolic links. It refuses your home folder and the storage folders of Podman,
Docker and Sandpit.

A file with a group that is not the group of your user, for example in a folder
with the setgid bit, can stay. The command then shows the `sudo chown` command
for it.

On the libkrun backend, when the daemon runs as your user, the helper
process of each sandbox has only your user ID on the host. Thus the files
that root and `agent` make in the workspace belong to your user on the
host. The helper cannot change to the ID of another guest user or group.
Thus a write in the workspace by another guest user, or by a process with
another group ID, gives the error "Operation not permitted". A change of
the owner to root or to another guest user, for example
`sudo chown root:root FILE`, gives the error "Invalid argument".

On the vz backend, all files of the workspace belong to your user on the
host, and to the `agent` user in the sandbox. A change of the owner in the
sandbox, for example `sudo chown root:root FILE`, gives no error and has no
effect.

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

The disks of macOS and Windows usually ignore the letter case of a name. Git on
the host then opens a folder with the name `.GIT` as `.git`, so the daemon also
guards such a folder.

In clone mode, the sandbox cannot write the host repository. The host
makes the mount at `/run/sandbox/source` read-only, and root in the
sandbox cannot change it. So only the Git repositories in read-write extra
mounts are watched.

In review mode, the daemon does not watch Git directories. The sandbox
writes only to the overlay, and its extra folders are read-only. Apply is
the only writer to the host workspace, and it never writes a path in
`.git`. See [Review mode](#review-mode).

### Git hooks

The daemon takes a snapshot of the hooks when the sandbox starts. While the
sandbox runs:

- It removes a hook that is new, and restores a hook that changed. In a Git
  directory that the agent made, it removes each hook except the `*.sample`
  files.
- It keeps a copy of each hook that it removes, and of the changed version of
  each hook that it restores. The copy is not in the workspace, so the sandbox
  cannot change it.
- It sends a `git-hook-restored` alert.

Sandpit cannot see which program wrote a hook, because the files of the agent
have your user ID. So it also removes a hook that you install on the host
while a sandbox runs. This includes the hooks of these commands:

- `pre-commit install`
- `lefthook install`
- `git lfs install`
- `husky`, which sets the Git config value `core.hooksPath`

You do not lose the hook. Look at it, and put it back:

```console
$ sandpit guard ls
ID          SANDBOX        ACTION   WHAT                            LAST
g-1a2b3c4d  claude-my-app  removed  /src/my-app/.git/hooks/pre-commit  2 minutes ago
$ sandpit guard show g-1a2b3c4d
$ sandpit guard restore g-1a2b3c4d
Restored /src/my-app/.git/hooks/pre-commit.
```

After the restore, the guards trust this version of the hook, and protect it
against changes. You can also install the hooks while no sandbox writes to the
folder. The next session starts with them.

A program in a hook can be in the workspace too: `pre-commit` reads
`.pre-commit-config.yaml`, and `lefthook` reads `lefthook.yml`. The agent can
change these files, so they are in the list of [Other files that run on the
host](#other-files-that-run-on-the-host).

When Sandpit cannot read or change the hooks folder (for example, root in the
sandbox made the folder unreadable), it renames the folder to
`sandpit-quarantine-hooks-<time>` in the Git directory. Git does not use a
folder with that name. Then it makes the hooks folder again from the snapshot.
The alert has the action `moved`. Examine and remove the moved folder. Files of
root in the sandbox need `sudo` to remove.

When Sandpit cannot rename the folder either, it sends an alert with the action
`failed`. `sandpit inspect` then shows a warning, and the stopped sandbox keeps
it as its error. Do not run Git in that repository until you examine it.

### Git config

The daemon also watches the config files for a value that makes Git run a
program or write files outside the work tree. When the sandbox adds or changes
such a value, the daemon writes the value of the session start again, or
removes the new one. It changes no other line of the file. It keeps a copy of
the value, and sends a `git-config` alert.

If you set such a value on the host while a sandbox runs, put it back with
`sandpit guard restore ID`.

Sandpit cannot check a config file of more than 4 MiB. It also cannot check a
file that became a symbolic link. It then does these steps:

1. It renames the file to `sandpit-quarantine-config-<time>` in the Git
   directory. Git does not use a file with that name.
2. It writes the content of its last check again.
3. It sends an alert with the action `moved`.

Examine the moved file before you copy a value from it.

When the file already had more than 4 MiB at the start of the session, Sandpit
does not change it. The alert has the action `failed`, and `sandpit inspect`
shows a warning.

To get only an alert, and to keep the value in the file, set
`guard.revert_git_config` to `false` in the [settings
file](configuration.md#the-settings-file). For the reason of the default, see
[Git config that runs programs](security.md#git-config-that-runs-programs).

These are the keys:

- `core.fsmonitor`, `core.hooksPath`, `core.sshCommand`, `core.pager`,
  `core.editor`, `core.askPass`, `core.gitProxy`, `core.worktree`,
  `core.alternateRefsCommand`
- `credential.helper`, `diff.external`, `diff.*.textconv`, `diff.*.command`
- `filter.*.clean`, `filter.*.smudge`, `filter.*.process`
- `merge.*.driver`, `sequence.editor`, `pager.*`, `interactive.diffFilter`
- `gpg.program`, `gpg.*.program`, `gpg.ssh.defaultKeyCommand`
- `mergetool.*`, `difftool.*`, `guitool.*`, `browser.*` and `man.*` with `cmd`
  or `path`
- `include.path`, `includeIf.*.path`
- `alias.*` values that start with `!`, or that run a program with an option
- `remote.*.vcs`, `remote.*.uploadpack`, `remote.*.receivepack`,
  `protocol.allow` and `protocol.ext.allow`
- `submodule.*.update` values that start with `!`
- `hook.*.command`, `init.templateDir`, `gc.recentObjectsHook`,
  `uploadpack.packObjectsHook`, `trailer.*.command`, `trailer.*.cmd`,
  `tar.*.command`
- the commands of `sendemail`, `imap`, `instaweb`, `svn` and Git LFS

Some values cause no alert, because they run only a common program of the host:

- `cat`, `less`, `more`, `vi`, `vim`, `nvim`, `nano` or `emacs` as a pager or an
  editor
- the filter of Git LFS, as `git lfs install --local` writes it
- `core.worktree` in the Git directory of a submodule, when it points to a
  folder that the sandbox can write

### Other files that run on the host

Some other files run a program when you open or use the folder on the host. For
example, an editor reads `.vscode/tasks.json`, and direnv reads `.envrc`. The
agent also changes such files as a part of its usual work, so Sandpit does not
change them. It compares them with the start of the session, and tells you one
time at the end:

```text
Warning: /src/my-app/.vscode/tasks.json changed while sandbox claude-my-app ran (task build). VS Code and editors that are made from it run programs from this file. Examine it before you use it on the host. To see the change, run: sandpit guard show g-5e6f7a8b
```

`sandpit guard show ID` shows the change. `sandpit guard restore ID` writes the
content of the session start again. `sandpit guard accept ID` closes the alert,
and the file stays as it is.

Sandpit compares these files in the top folder of the workspace and of each
read-write mount:

| Files | What runs them |
| --- | --- |
| `.vscode/tasks.json`, `settings.json`, `launch.json` and `mcp.json`, `*.code-workspace`, `devcontainer.json` | VS Code and editors that are made from it. Sandpit tells only about the parts that run a program: tasks, paths of programs, terminal profiles, `initializeCommand`. |
| `.idea/runConfigurations/`, `.idea/watcherTasks.xml`, `.idea/startup.xml`, `.idea/tools/`, `.run/` | JetBrains IDEs. |
| `.zed/`, `.exrc`, `.nvimrc`, `.nvim.lua`, `.vimrc`, `.dir-locals.el` | Zed, Vim, Neovim and Emacs. |
| `.claude/settings.json`, `.mcp.json`, `.cursor/`, `.codex/`, `.gemini/settings.json`, `opencode.json` and the files of other agents | A coding agent that runs on the host. Sandpit tells only about hooks, MCP servers, helper commands and permissions. |
| `.envrc`, `mise.toml` | direnv and mise. |
| `.husky/`, `.pre-commit-config.yaml`, `lefthook.yml` | The Git hooks that these tools installed. |
| `package.json` | npm, pnpm, Yarn and Bun. Sandpit tells only about the scripts that an install runs, for example `preinstall`, `postinstall` and `prepare`. |
| `.npmrc`, `.yarnrc.yml`, `.pnpmfile.cjs`, `.cargo/config.toml`, the Gradle and Maven wrappers | The package managers and build tools. |

A `Makefile`, the other scripts of `package.json`, a `Dockerfile` and the CI
configuration are not in the list. They change in most sessions, and they run
only when you start them. Review such changes before you run them on the host.

To turn the comparison off, set `guard.host_files` to `false`.

In clone mode and in review mode, the sandbox cannot write the files of the
host folder, so Sandpit does not compare them. Review the changes when you
fetch or apply them. Sandpit still compares the files in read-write extra
mounts.

### Alerts

`sandpit run`, `sandpit attach` and `sandpit stop` print the new alerts of the
sandbox at their end. Each alert has the command that shows or undoes the
change. An alert stays open until you restore or accept it. The open alerts are
in:

- `sandpit guard ls`
- `sandpit ls`, as a number in the column ALERTS
- `sandpit inspect`, and the Info part of the [dashboard](tui.md)
- the field `guard` of the [API](api.md#workspace-alerts), and the [event
  stream](api.md#events)

These are the commands:

| Command | Task |
| --- | --- |
| `sandpit guard ls` | List the open alerts. With `-a`, also list the closed ones. |
| `sandpit guard show ID` | Show the change. |
| `sandpit guard restore ID` | Put the copy of Sandpit back: the hook, the config value, or the file of the session start. |
| `sandpit guard accept ID` | Close the alert, and keep the files as they are now. |
| `sandpit guard rm ID` | Delete the alert and its copy. |

The copies stay when you remove the sandbox. Sandpit deletes a closed alert
after 30 days. It keeps at most 200 alerts and 64 MiB of copies for each
sandbox, and then deletes the oldest closed alerts first. It never deletes an
open alert.

When a sandbox has 200 open alerts, Sandpit still removes new hooks and config
values. The content then stays in the Git directory, in a file with a name that
starts with `sandpit-quarantine-`. The new alert is a warning of the sandbox, in
`sandpit inspect` and at the end of `sandpit stop`. To make room, close the
alerts of the sandbox:

```sh
sandpit guard accept claude-my-app
```

Sandpit cannot copy a hook of more than 16 MiB. It then renames the hook in the
Git directory, and the alert names the new path. For other files, it keeps the content of files up to
256 KiB. Of a larger file, it only tells that the file changed.

Sandpit tells who wrote a file only when it knows. With a rootless daemon on
gVisor, a file of root in the sandbox has a subordinate user ID, so the alert
says that the sandbox wrote it.

### Limits of the Git guard

- The daemon checks again every 10 seconds, in case it misses a file event. It
  looks for new Git repositories every 30 seconds. The search has limits
  (50,000 folders, 256 Git directories). When it reaches a limit, a
  `git-config` alert with the change `incomplete` names the folders.
- A Git command on the host can run a hook or a config value in the short time
  before the daemon removes it. `sandpit run`, `sandpit attach` and
  `sandpit stop` end only after a check. Thus a Git command after one of these
  commands, for example in a script, does not run a hook of that session.
- When the daemon was not running while the sandbox stopped, for example after
  a crash, the daemon restores the snapshot when it starts again. A sandbox
  that stopped while the daemon watched it gets a new snapshot at its next
  start, so a hook that you add between two sessions stays.
- When a shared folder is not there at that time, for example because a disk
  is not connected, the daemon sends an alert with the action `failed`. It
  keeps the snapshot, and restores the hooks before the next start of the
  sandbox. Do not run Git in that repository before.

## Linked worktrees

When the workspace is a linked Git worktree, Sandpit also mounts the main
Git directory of the repository at its own path. Git then works in the
sandbox. The Git path protection also covers the main Git directory.

In review mode, the main Git directory is read-only. `git status` and
`git diff` work in the sandbox, but `git commit` fails, and the create
shows a warning. Apply the changes, then commit on the host.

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

- A new branch starts at the current commit of your folder. To start it at
  another commit, branch or tag, use `--from`:

  ```console
  $ sandpit run claude --worktree fix/login --from origin/main
  ```

- The name of the sandbox has the whole branch name. The branch `fix/login`
  gives the sandbox `claude-fix-login`.
- When your folder is a linked worktree, the new worktree still goes next to
  the main repository, in `<main repository>.worktrees`.
- When the branch or its worktree exists, Sandpit uses it. With `--from`, the
  branch must then have that commit already, or the create fails.
- The repository must have a commit. In an empty repository, make a first
  commit: `git commit --allow-empty -m "first commit"`.
- The worktree does not have the files that Git ignores, such as `.env`. See
  [Copy files that Git does not have](#copy-files-that-git-does-not-have).

An agent can change the repository configuration, so Sandpit runs no hook,
no file system monitor and no filter driver of the repository when it makes
the worktree. The files of Git LFS stay pointer files: run `git lfs pull`
in the worktree on the host when you need them. Sandpit also refuses to
make the worktree when the repository configuration has a key of the list
in [Protected Git paths](#protected-git-paths), other than `core.fsmonitor`
and `core.hooksPath`.

To start more than one agent from the same state, with the same installed
packages, make a [fork](checkpoints.md#fork-a-sandbox) of a sandbox:

```console
$ sandpit fork claude-my-app try-sqlite --worktree try-sqlite --start
```

To run the same prompt with more than one agent and compare the results, use
a [task](parallel-agents.md). It needs no worktree.

To use the same package downloads in all these sandboxes, give them a
[package cache](package-caches.md).

When you merged the branch, remove the sandbox, the worktree and the branch
with one command:

```console
$ sandpit rm --worktree claude-feature-x
```

`sandpit rm --worktree` refuses when work is lost, also with `-f`, and then
removes nothing:

- The worktree has a file that is not committed, or a new file that
  `.gitignore` does not ignore.
- The branch, or the HEAD of the worktree, has a commit that no other branch
  or tag has.
- The worktree is locked, or it has submodules.
- A folder that `.gitignore` ignores is a Git repository with commits that no
  remote of it has. The message names the folder.
- Another sandbox uses the folder.

The files that `.gitignore` ignores, such as `node_modules`, are deleted with
the worktree. Sandpit deletes the branch only when it made the branch.

With no `--worktree`, `sandpit rm` keeps the worktree and the branch, and shows
the commands that remove them:

```console
$ sandpit rm claude-feature-x
claude-feature-x
The worktree /home/me/src/my-app.worktrees/feature-x and the branch feature-x stay. When you do not need them, run: git -C /home/me/src/my-app worktree remove /home/me/src/my-app.worktrees/feature-x && git -C /home/me/src/my-app branch -d feature-x
```

### More than one sandbox in a folder

Two sandboxes in direct mode can use the same folder, for example with two
agents. Each agent then changes the files of the other one while it works.
When you make or start such a sandbox, Sandpit shows a note:

```console
Sandbox claude-my-app also writes to the folder /home/me/src/my-app. For parallel agents, give each sandbox its own copy: use --mode clone or --worktree BRANCH.
```

`sandpit inspect` shows these sandboxes in the row `Shared with`.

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
- When the host does not have the folder, Sandpit makes an empty one.
- You can delete the folder on the host and make it again, for example with
  `rm -rf node_modules` and `npm install`. The sandbox keeps its own folder.

### Change the shadows of a sandbox

`sandpit update` adds and removes shadows of a sandbox that exists:

```console
$ sandpit update claude-my-app --shadow .env --rm-shadow .venv
$ sandpit restart claude-my-app
```

- `--shadow` takes a folder, a [file](#shadow-files) or a
  [pattern](#the-files-with-secrets-of-a-project), as for a new sandbox. A
  pattern hides the files that match now.
- `--rm-shadow` takes the path of one shadow. The sandbox then sees the folder
  or the file of the host. The data of the shadow stays on the sandbox disk, and
  comes back when you add the shadow again.
- The change applies at the next start. Until then, the agent can still read
  the file.
- The shadows of a sandbox with [kits](kits.md) cannot change.

### Shadow files

`--shadow` also takes a file. Use it to hide a file from the agent, for
example an `.env` file with keys:

```console
$ sandpit run claude --shadow .env --shadow config/key.pem
```

- The sandbox sees an empty file at first. It can write to this file, for
  example to give its own test values. The data stays on the sandbox disk
  until `sandpit rm`.
- Your file on the host does not change.
- You can change the file on the host while the sandbox runs. The sandbox
  does not see the change.
- In the sandbox, a program can write to the file. It cannot delete the file,
  and it cannot rename another file over it: the error is
  `Device or resource busy`. Thus `sed -i` and `git checkout` fail on it.

The type of the path comes from the host when you make the sandbox, or when you
add the shadow with `sandpit update`. When the host does not have the path,
Sandpit makes a folder. To get a file, put `:file` at the end of the path:

```console
$ sandpit run claude --shadow .env:file
```

Use this form in an environment file (`sandpit.yaml`) that other persons
use: not each person has an `.env` file. `sandpit inspect <name>` shows
`(file)` after each shadow file.

#### The files with secrets of a project

`--shadow` also takes a pattern. Sandpit makes a shadow for each file and
each folder in the workspace that matches:

```console
$ sandpit run claude --shadow '.env*' --shadow 'config/*.pem'
```

- Put the pattern in quotes, so that your shell does not replace it.
- A pattern has the syntax of a line in `.gitignore`. A pattern with no slash
  matches in each folder. A pattern with a slash starts at the workspace:
  `./.env*` matches only at the top. The case of the letters does not count.
- Sandpit looks for the files one time, when you make the sandbox. It does not
  hide a file that you add later. To hide it too, give the pattern again to
  [`sandpit update`](#change-the-shadows-of-a-sandbox). Or give the path of the
  file with `:file` before you make it. `sandpit inspect <name>` shows the
  result.
- A pattern does not match example files: the names that end with `.example`,
  `.sample`, `.template` or `.dist`. It does not look in `.git`,
  `node_modules`, `site-packages`, `vendor`, `.venv`, `venv` and `.tox`. For
  such a file, give the path.
- When no file matches, or when a pattern matches only a symbolic link to a
  file that Sandpit does not hide, a warning tells you.
- A sandbox can have at most 32 shadows. The create refuses a pattern that
  gives more.

For all persons of a project, put the patterns in the
[environment file](environment-files.md):

```yaml
sandboxes:
  web:
    agent: claude
    shadows: [".env*", "*.pem"]
```

`sandpit run` and `sandpit create` look for the usual files with secrets:
`.env*`, `*.pem`, `*.key`, `*.p12`, `*.pfx` and SSH keys. When the folder has
such files and no sandbox yet, they show one line with the command:

```text
Tip: the agent can read 3 files that can have secrets: .env, .env.local and web/.env. To hide them, run: sandpit update claude-my-app --shadow '.env*'
```

The modes are different:

| Mode | The files with secrets |
| --- | --- |
| `direct`, `review` | The agent can read each file of the workspace that has no shadow. In review mode, it cannot change the file on the host. |
| `clone` | The clone has the files that Git tracks, and the files that you copy with `--include`. The agent can also read all files of the repository in the read-only folder `/run/sandbox/source`. `--shadow` does not work. |
| `mountless` | The sandbox has no file of the host. |

When Git tracks a hidden file, Git in the sandbox shows it as changed,
because it is empty there. Do not let the agent commit this change.

#### Limits of shadow files

A shadow file does not hide these copies of the data:

- **Other names of the file.** Examples are a backup file of an editor
  (`.env~`), a hard link and `.env.local`. Give a shadow for each one, or a
  pattern such as `.env*`.
- **The history of the repository.** When Git tracks the file, the agent can
  read it with `git show HEAD:.env`.
- **A change that you make while the agent looks.** Many editors save a new
  file and rename it over the old one. Sandpit then hides the new file again.
  This takes some milliseconds, and an agent that reads the path all the time
  can see the new file in this time. Before you put a new secret in the file,
  stop the sandbox.
- **An agent that works against you.** The agent can rename the folder of the
  file, and it can use `sudo` to remove the mount. It can then read the file,
  at the latest after the next start of the sandbox.

Thus a shadow file stops an agent that reads too much, but it does not stop
hostile code. To be sure that an agent cannot read a secret, do not put it in
the workspace. Give it as a [custom secret](credentials.md#custom-secrets).
[Clone mode](#clone-mode) does not hide the file: the sandbox sees the
repository read-only, with the files that `.gitignore` ignores.

## Copy files

`sandpit cp` copies files and folders between the host and a sandbox. If the
sandbox does not run, `cp` starts it first, and the sandbox then keeps
running. The sandbox name and a colon come before a sandbox path:

```console
$ sandpit cp claude-my-app:/home/agent/workspace/report.txt ./report.txt
$ sandpit cp ./data claude-my-app:/home/agent/workspace/
```

A copy from a sandbox is untrusted data. `sandpit cp` refuses paths that go
out of the target folder (`..`). It writes only one name in the target
folder, the name of SRC or the new name, so a stream with more top entries
(for example `.bashrc` next to `report.txt`) fails. It does not change the
mode of a folder that exists. When a copy fails, `sandpit cp` removes the
folder that it made.

In a folder that you copy from a sandbox, `sandpit cp` skips these entries.
It shows a warning for each of the first 10, and copies the rest:

- a symbolic link with an absolute target, for example `bin/python ->
  /usr/bin/python3` in a Python venv,
- a link that points out of the target folder,
- a device file or a FIFO.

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

The check looks at up to 50000 files. It skips `.git`, the shadow folders
and the shadow files.

In review mode, the check looks only for a network folder. The sandbox
cannot write the host files, so a hard link in the workspace is no risk.

## File watchers

Programs in the sandbox that watch files get events for the changes that
you make on the host. Examples are development servers and test runners in
watch mode. The sandbox does not get these events from the host itself.
Thus the daemon watches the host folders, and the guest agent replays each
host change in the sandbox.

The replay gives events only to a sandbox in direct mode. A sandbox in
review mode gets no events (see
[Limits of review mode](#limits-of-review-mode)). But the daemon also watches
the workspace of a sandbox in review mode, so that the sandbox sees the
files that a host program replaced. In direct mode:

- The daemon watches the workspace and the extra folders that the sandbox
  can write.
- The daemon does not watch read-only folders, shadow folders and
  `.git/objects`.
- The daemon collects the host changes for 50 ms. Then it sends them to the
  sandbox. While many files change, for example during an install of packages,
  it collects them for up to one second.
- The guest agent does an operation on each changed path. The operation
  gives an event in the sandbox. It does not change the data or the
  modification time of the file.
- When no program in the sandbox watches files, the guest agent does nothing
  with the changes. In a microVM, it also looks if a program watches the
  folders of the host. On gVisor, each program that watches some file counts.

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
`0444`. It is the same for a script or a program that has an execute
permission, because the sandbox cannot start a file that is open for writing.

The replay cannot give `IN_MODIFY`, `IN_CREATE`, `IN_DELETE` or the
`IN_MOVED_*` events. Many file watchers use `IN_ATTRIB` or
`IN_CLOSE_WRITE` as a change, and read the file again. Some tools ignore
these events. For example, Go programs that use fsnotify get a `Chmod`
event and not a `Write` event. If a watcher misses a change, use its
polling mode, for example `CHOKIDAR_USEPOLLING=1` for tools that use
chokidar.

A change that a program in the sandbox makes also shows on the host. The
daemon cannot tell it from a change of the host, so it sends the change too.
The guest agent does not replay it, because the watchers in the sandbox already
got the events. So one save gives one event. In some cases, a watcher still gets
a second event for a change of the sandbox:

- for the first changes after a program starts to watch files, and for the
  first change in some folders of a large workspace, because the guest agent
  watches at most 1024 folders
- when the host changes the same file at about the same time

The echo of a replay on the host gives no new event, so there is no loop.

On macOS, the daemon gets the host changes from FSEvents:

- The daemon must be a cgo build. A `sandpitd` built with
  `CGO_ENABLED=0` gives no replay on macOS.
- FSEvents watches each folder and all its subfolders, so the setting
  `file_events.max_watches` does not apply, and the sandbox does not get
  the `file-events` limitation.
- On a file system that keeps the modification time to the second, for
  example HFS+, the daemon can miss a host write in the same second as a
  replay.

On Windows, the daemon gets the host changes with `ReadDirectoryChangesW`:

- The daemon opens one handle for each folder that it watches. The handle
  gives the changes of the folder and of all its subfolders. Thus the
  setting `file_events.max_watches` does not apply, and the sandbox does
  not get the `file-events` limitation.
- While the daemon watches a folder, Windows does not let you rename or
  move a parent folder of it. Stop the sandbox first.
- Windows can give a change with the short name (8.3 name) of a file, for
  example `LONGFI~1.TXT`. The daemon does not change a short name to the
  long name, so the sandbox can miss that change.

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
