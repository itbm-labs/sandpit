# CLI reference

This page lists all the commands of the `sandpit` CLI. The CLI is a thin
client of the daemon API. Each command sends API calls to `sandpitd`. The CLI
adds only the output format and the terminal attach.

Do not edit this page. The command `make docs` writes it from the code.

## Global rules

- `--format json` gives stable output for scripts. The default is a table.
- `-q` gives only the names or the IDs, for list commands.
- `--no-input` never asks a question. A command that needs an answer stops,
  and it prints the command to run.
- `--host` selects the daemon. The `SANDPIT_HOST` variable does the same. With
  neither, the CLI uses the current host of `sandpit host use`, else the local
  daemon. A value is one of these:
  - the name of a saved host (`sandpit host add`), or `local` for the local daemon;
  - `ssh://[user@]host[:port][/socket]`: the CLI runs `ssh` and
    `sandpit system dial-stdio` on the server;
  - `tcp://host:port`: the TLS listener of a daemon, with a client bundle;
  - `https://host[:port]`: the HTTP listener of a daemon, behind a tunnel or a
    reverse proxy;
  - `http://127.0.0.1:port`: the HTTP listener on this computer, or an SSH
    tunnel to it;
  - `unix:///path` on Linux and macOS, and `npipe:////./pipe/NAME` or
    `npipe://./pipe/NAME` on Windows: a local socket.
- A remote daemon needs a token. `sandpit host add` keeps it in the keychain.
  `SANDPIT_TOKEN`, `SANDPIT_TLS_BUNDLE`, `SANDPIT_HEADERS` and
  `SANDPIT_SSH_COMMAND` replace the saved credentials and the ssh program.
- A command for a feature that this version of Sandpit does not have stops
  with exit code 125 and the message "<feature> is not available in this
  version of Sandpit." The API gives the same message with the code
  `not_implemented` (HTTP 501).

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | The command was successful. |
| 1 | The command failed on the host, or you did not confirm a question. |
| 124 | The time of `wait --timeout` is over. |
| 125 | A Sandpit error: a bad command line, an API error, no connection to the daemon, or a feature that this version does not have. |
| 126 | The command in the sandbox cannot run. |
| 127 | The command in the sandbox was not found. |
| 255 | `editor proxy` failed. ssh uses the same code for a connection error. |
| Other | `run`, `attach` and `exec` give the exit code of the agent or the command. |

## Keys in an attached terminal

To detach and keep the agent session running, push Ctrl-P, then Ctrl-Q. The
setting `detach_keys` and the flag `--detach-keys` change these keys.

## Global options

| Option | Description |
| --- | --- |
| `--format STRING` | Output format: table or json. The default is `table`. |
| `--host STRING` | Daemon to connect to: the name of a saved host (see sandpit host), ssh://[user@]host[:port][/socket], tcp://host:port, `https://host[:port]`, `http://127.0.0.1:port`, unix:///path, npipe:////./pipe/NAME on Windows, or local for the local daemon (the default is the current host of sandpit host use, else the local daemon; also SANDPIT_HOST). |
| `--json` | Print JSON (the same as --format json). |
| `--no-input` | Never ask a question; stop and print the command to run. |
| `-q, --quiet` | Print only names or IDs (list commands). |

## Sandboxes

### sandpit attach

Attach to the agent session of a sandbox.

```text
sandpit attach NAME [flags]
```

Attach connects the terminal to the agent session of a sandbox. It starts
the sandbox if it is stopped. Press Ctrl-P Ctrl-Q to detach. The agent keeps
running, also when the terminal closes. To detach with other keys, use
--detach-keys or the setting detach_keys.

When the daemon restarts, attach connects again for up to 30 seconds.

Options:

| Option | Description |
| --- | --- |
| `--detach-keys STRING` | The keys that detach, for example ctrl-a,d; "" turns them off (default: the setting detach_keys, ctrl-p,ctrl-q). |

Examples:

```console
$ sandpit attach claude-my-app
```

### sandpit checkpoint

Save the state of a sandbox, compare it and go back to it.

```text
sandpit checkpoint
```

Aliases: `checkpoints`.

Checkpoint saves the state of a sandbox, so that you can go back to it. A
checkpoint has two parts:

  disk        what the sandbox wrote to its own disk: packages, the home
              folder, the changes of review mode, the clone of clone mode
              and the Docker data
  workspace   the files of the host workspace in direct and review mode,
              without the files that Git ignores

A checkpoint has no memory state: a program that runs in the sandbox is not
part of it. The volumes of a kit are also not part of it.

The daemon keeps the copy of the workspace in a private Git repository in
its data folder. It does not change your branches, your index or your
stash, and git log does not show the copy.

In each command, CHECKPOINT is the ID or the name of a checkpoint, or
"latest" for the newest one. The daemon can also make checkpoints itself:
see the settings checkpoints.before_run and checkpoints.before_apply.

### sandpit checkpoint create

Make a checkpoint of a sandbox.

```text
sandpit checkpoint create SANDBOX [NAME] [flags]
```

Create saves the state of the sandbox SANDBOX. The sandbox can run on: the
daemon copies the disk, then it pauses the writes of the sandbox for a short
time and copies what changed. The programs in the sandbox do not stop.

NAME is a name for the checkpoint: 2 to 63 letters, digits, hyphens and
periods. Without NAME, the checkpoint has only an ID. The daemon never
removes a checkpoint that you make. Remove it with sandpit checkpoint rm.

When the file system of the host can share blocks (APFS, Btrfs, XFS), the
copy needs almost no time and no space. On another file system, the copy
needs as much space as the sandbox uses. Create stops before the copy when
the disk of the host has too little space.

Options:

| Option | Description |
| --- | --- |
| `--only STRING` | Copy only one part: disk or workspace. |

Examples:

```console
$ sandpit checkpoint create claude-my-app
$ sandpit checkpoint create claude-my-app before-refactor
$ sandpit checkpoint create claude-my-app --only workspace
```

### sandpit checkpoint diff

Show what changed since a checkpoint.

```text
sandpit checkpoint diff SANDBOX CHECKPOINT [OTHER] [flags]
```

Diff lists the files that changed from CHECKPOINT to OTHER. OTHER is another
checkpoint of the sandbox, or "current" for the state of now. The default is
"current".

The list has up to three parts: the disk of the sandbox, the changes that
wait for a review (review mode), and the workspace on the host. Each line
starts with A (added), M (modified) or D (deleted). With --patch, diff
prints only the changes of the workspace, as a patch in the format of git
diff.

Diff does not show the files that Git ignores, empty folders, shadow folders
and Docker data. For the state of now of a running microVM, the daemon makes
a short copy of the disk first. This can need some time.

Options:

| Option | Description |
| --- | --- |
| `--color STRING` | Colour of the patch: auto, always or never. The default is `auto`. |
| `--only STRING` | Compare only one part: disk or workspace. |
| `-p, --patch` | Print the changes of the workspace as a patch. |

Examples:

```console
$ sandpit checkpoint diff claude-my-app latest
$ sandpit checkpoint diff claude-my-app before-refactor after-refactor --only disk
$ sandpit checkpoint diff claude-my-app before-refactor --patch
```

### sandpit checkpoint ls

List the checkpoints of a sandbox.

```text
sandpit checkpoint ls SANDBOX
```

Aliases: `list`.

Ls lists the checkpoints of the sandbox SANDBOX, the oldest first.

REASON tells who made the checkpoint. "manual" is a checkpoint that you
made. The daemon made the others: "run" before a run of the agent, "apply"
before an apply, and "restore" before a restore. The daemon keeps only the
newest ones of these (setting checkpoints.keep).

DISK is the size of the copy of the disk. "(shared)" tells that the copy
shares its blocks with the sandbox, so that it needs less space on the host
than its size. With -q, ls prints only the IDs.

### sandpit checkpoint restore

Put a sandbox back to the state of a checkpoint.

```text
sandpit checkpoint restore SANDBOX CHECKPOINT [flags]
```

Restore puts the sandbox SANDBOX back to the state of CHECKPOINT. The daemon
first saves the state of now in a new checkpoint, so you can also go back
from a restore. Restore prints the command for that.

A restore of the disk stops a running sandbox, and starts it again after the
restore. The agent and the other programs in the sandbox stop.

A restore of the workspace changes the files on the host. It writes the
files of the checkpoint, and removes the files that came after it. It does
not touch the files that Git ignores, your branches or your index. A file
that you change during the restore stays as it is, and restore shows a
warning.

In direct mode, clone mode and mountless mode, the default is each part of
the checkpoint. In review mode, the default is only the disk, because the
workspace has your own files. Use --only workspace to restore them.

Options:

| Option | Description |
| --- | --- |
| `--only STRING` | Restore only one part: disk or workspace. |

Examples:

```console
$ sandpit checkpoint restore claude-my-app latest
$ sandpit checkpoint restore claude-my-app before-refactor --only workspace
```

### sandpit checkpoint rm

Remove checkpoints of a sandbox.

```text
sandpit checkpoint rm SANDBOX CHECKPOINT...
```

Aliases: `remove`.

Rm removes checkpoints of the sandbox SANDBOX. The sandbox and its
workspace do not change. A fork of a checkpoint also does not change. To
remove all checkpoints of a sandbox:

  sandpit checkpoint rm NAME $(sandpit checkpoint ls -q NAME)

### sandpit create

Create a sandbox and do not attach.

```text
sandpit create AGENT [PATH...] [-- AGENT_ARGS...] [flags]
```

Create makes a sandbox for a folder (default: the current folder) and an
agent, and starts it. If a sandbox exists for the folder, the agent and the
mode, or with --name, create uses it. When that sandbox does not have the
options of the command, create stops and tells which options are not the
same. Change the sandbox with sandpit update.

The sandbox keeps the arguments after --: the agent gets them at each start.
For the arguments of one run, use sandpit run AGENT -- ARGS.

When the host has no credential for the agent, create asks you to log in or
to set a key. With no terminal, or with --no-input, it shows a warning. For an
agent of your own, it only shows the warning.

The mode of the workspace is fixed when create makes the sandbox. In review
mode (--mode review), the writes of the sandbox go to an overlay, and the
host folder does not change. See the changes with sandpit diff NAME. Copy
them to the host with sandpit apply NAME. Extra mounts must be read-only.

With --account, the sandbox uses the secrets of an account and never the
global secrets of these services. Make the account with "sandpit secret set
SERVICE --account NAME".

With --publish, a program on the host can connect to a port of the sandbox.
Give only the guest port to get a free host port. When another program uses
a host port, create stops before it makes the sandbox. See sandpit port.

On a remote host (--host), PATH and the source of --mount are folders on
the server. Give absolute paths. With no PATH, the sandbox is mountless.

With --kit, the image of the sandbox comes from kits: the workload kit
first, then the mixin kits. Give the arguments of a kit after its
reference, for example --kit ghcr.io/acme/kit:1,region=eu. A comma that
comes before NAME= starts a new argument. Other processes on the host can
read the command line, so do not give a secret as an argument value.

The kits ask for capabilities, and these give the permissions of the
sandbox. When no grant covers the permissions, the daemon asks for a kit
approval. In a terminal, create shows the new permissions and asks. With
--no-input, create denies the approval and stops. To make a sandbox with no
question, store a grant first (sandpit kit grant). Use --reject-capability
to turn off an optional capability. The kits are fixed when create makes
the sandbox. To change them, use sandpit recreate.

Press Ctrl-C to cancel the create. The daemon then removes the new sandbox.
A sandbox that existed before stays.

Options:

| Option | Description |
| --- | --- |
| `--account STRING` | Use the secrets of an account, not the global secrets: ACCOUNT for each service that the account has, or SERVICE=ACCOUNT for one service (repeatable; see sandpit secret set --account). |
| `--agent-config` | Give the sandbox a read-only copy of your own instructions, skills and commands for the agent, for example ~/.claude/CLAUDE.md; never your logins, settings or hooks (default from the setting agent_config). |
| `--allow-network STRING` | Let the sandbox connect to HOST[:PORT], for example api.example.com or 10.1.2.3:22 (repeatable, or separate with commas; see sandpit policy allow). |
| `--allow-sensitive-folders` | Accept a workspace or a mount that is your home folder, that holds it, or that has keys or logins, for example ~/.ssh; a folder that holds a Sandpit folder is never accepted. |
| `--ask` | Keep the permission prompts of the agent in its session (default from the setting agent_ask); --ask=false turns them off. |
| `--backend STRING` | Backend: auto, gvisor, libkrun, vz, openvmm, microvm or the name of a driver plug-in (default from the settings). |
| `--base-url STRING` | URL of the model server, for example `http://localhost:11434` (default the usual address of the provider). |
| `--cache STRING` | Share the download cache of a package manager with the other sandboxes of the project: npm, pip, uv, go, cargo, maven or gradle (repeatable; see sandpit cache). |
| `--cache-scope STRING` | Sandboxes that share the caches of --cache: project (default) or all; with all, a sandbox of one project can change the packages of another project. |
| `--context-window N` | Context window of the model in tokens (default from the model server). |
| `--cpus N` | Number of CPUs (default from the settings). |
| `--deny-network STRING` | Do not let the sandbox connect to HOST[:PORT] (repeatable, or separate with commas; see sandpit policy deny). |
| `--disk STRING` | Disk limit, for example 64GiB. |
| `--display STRING` | Give the sandbox a virtual screen of WIDTHxHEIGHT pixels, from 640x480 to 3840x2160; --display alone gives 1280x800 (see sandpit display). |
| `-e, --env STRING` | Environment variable for the agent: K=V, or K to take the value of this computer (repeatable). |
| `--env-file STRING` | Read environment variables from a file with one K=V or K in each line (repeatable; -e wins). |
| `--from STRING` | Commit, branch or tag at which the new branch of --worktree starts (default: the current commit of PATH). |
| `--idle-timeout DURATION` | Stop the sandbox when nobody uses it for this time, for example 30m or 2h; off (the default) turns it off. |
| `--include STRING` | Copy the host files that match PATTERN and that Git does not track into the clone or the new worktree, for example .env (.gitignore syntax; repeatable; see also the file .worktreeinclude). |
| `--include-uncommitted` | Copy the changes and the new files of the host that are not committed into the clone or the new worktree. |
| `--kit STRING` | Kit REF[,NAME=VALUE...] with its arguments (repeatable). Mixin kits add to the agent. A workload kit comes first and replaces the agent. A kit folder ./DIR or a Git URL builds first. |
| `--kit-clipboard-isolated` | Give clipboard@1 a clipboard of the sandbox only; --kit-clipboard-isolated=false gives it the host clipboard. The default is `true`. |
| `--kit-docker-auth-config STRING` | Host Docker configuration file with registry credentials for docker-auth@1. |
| `--kit-git-identity-config STRING` | Host Git configuration file for git-identity@1, or off. |
| `--kit-open-url-budget N` | Largest number of URLs that open-url@1 can open on the host (0: the default). |
| `--kit-open-url-isolated` | Keep the URLs of open-url@1 in the sandbox, and do not open them on the host. |
| `--kit-skills-host-mode STRING` | How agent-skills@1 sees the host skill store: readonly or off. |
| `--kit-skills-host-store STRING` | Host folder of the skill store for agent-skills@1. |
| `--kit-ssh-agent-socket STRING` | Host SSH agent socket for ssh-agent@1 (default from the settings). |
| `--kit-ssh-known-hosts STRING` | Host known_hosts file for ssh-agent@1. |
| `--memory STRING` | Memory limit, for example 4GiB. |
| `--mode STRING` | Workspace mode: direct, mountless, clone or review. |
| `--model STRING` | Name of the model on the model server (default the only model of the server). |
| `--mount STRING` | Extra mount SRC:DST[:ro] (repeatable); ~/ in DST is the home folder of the sandbox. |
| `--name STRING` | Sandbox name (default <agent>-<folder name>). |
| `--no-mcp` | Turn the MCP gateway off for the sandbox: the agent gets no MCP gateway entry and no MCP_GATEWAY_URL (see sandpit mcp). |
| `--no-origin` | Do not give the clone of --mode clone the remote origin of the host repository. |
| `--no-personal` | Make the sandbox without your personal setup: no dotfiles, packages, shell, Git identity or environment values of the setting personal. |
| `--no-start` | Create the sandbox but do not start it. |
| `--provider STRING` | Model server of the agent: ollama, lmstudio, llamacpp, vllm, openai-compatible, anthropic-compatible, openrouter; none selects the model service of the agent (default from the setting agent_models; see docs/local-models.md). |
| `-p, --publish STRING` | Publish a guest port on the host: [[HOST_IP:]HOST_PORT:]GUEST_PORT[/tcp], for example 3000 or 8080:3000 (repeatable; see sandpit port publish). |
| `--pull STRING` | When to pull the template: always, missing or never (default missing). |
| `--reject-capability STRING` | Optional capability type of the kits to turn off, for example volume@1 (repeatable). |
| `--restart STRING` | What the daemon does with the sandbox when it starts: no (the default) or unless-stopped, which starts a sandbox that ran before and that nobody stopped. |
| `--rm` | Remove the sandbox and its disk when it stops or when its agent ends; a sandbox stays when it has changes of review mode that are not applied, or work of clone mode that is not on the host. |
| `--shadow STRING` | Workspace path or pattern that gets a sandbox-local folder or file, for example node_modules, .env or '.env*' (repeatable). |
| `--ssh-agent` | Forward the SSH agent of the host; the sandbox sees only the keys of --ssh-key. |
| `--ssh-confirm` | Ask for an approval before each SSH signature; --ssh-confirm=false turns it off. The default is `true`. |
| `--ssh-key STRING` | SSH key that the sandbox can use: a SHA256 fingerprint, the path of a public key file or the exact comment of a key (repeatable; needs --ssh-agent). |
| `--template STRING` | Base template slim, docker or full (see sandpit template), or a template image (default from the agent and the settings). |
| `-w, --workdir STRING` | Folder where the agent and the commands start: a path in the workspace, or an absolute path in the sandbox (default: the workspace). |
| `--worktree STRING` | Make a Git worktree and a branch with this name on the host, and use it as the workspace. |

Examples:

```console
$ sandpit create claude
$ sandpit create codex ~/src/api --mode clone
$ sandpit create claude --mode review --shadow node_modules
$ sandpit create shell --kit ghcr.io/acme/agent-kit:1,region=eu --kit ghcr.io/acme/tools-kit:2
$ sandpit create shell --kit ghcr.io/acme/agent-kit:1 --reject-capability clipboard@1
```

### sandpit display

Show the screen of a sandbox in a VNC viewer.

```text
sandpit display NAME [flags]
```

Display opens a VNC viewer port on this computer for the virtual screen of
a sandbox. The sandbox must have a display: make it with sandpit run
--display or sandpit create --display.

The command prints a vnc:// address and a password. Open the address in a
VNC viewer and give the password. The password is new each time and works
only while the command runs. Other users of this computer can connect to a
loopback port, so the viewer must give the password. Press Ctrl-C to stop.

The command uses the API, so it also works with a remote host (--host). The
viewer port is always on this computer.

--open starts the VNC viewer of the system with the address. The viewer
asks for the password.

Options:

| Option | Description |
| --- | --- |
| `--listen STRING` | The loopback address and port of the viewer port; port 0 picks a free port. The default is `127.0.0.1:0`. |
| `--open` | Open the address in the VNC viewer of the system. |

Examples:

```console
$ sandpit run --display claude
$ sandpit display claude-myproject
$ sandpit display claude-myproject --listen 127.0.0.1:5901 --open
```

### sandpit fork

Make a new sandbox from the state of a sandbox.

```text
sandpit fork SANDBOX [NAME] [flags]
```

Fork makes the sandbox NAME with a copy of the disk of the sandbox SANDBOX.
The two sandboxes are then independent. SANDBOX does not change, and it can
run on. The default name is SANDBOX-fork.

The fork gets the agent, the mode, the backend, the resources, the mounts,
the network rules and the kits of SANDBOX. It does not get the published
ports, the kit volumes, and the secrets and the MCP servers that only SANDBOX
has. Fork shows a warning for each of these.

In direct and review mode, the fork uses the same host folder as SANDBOX. In
direct mode, the two agents then change the same files. To give the fork its
own files, use one of these options:

  --worktree BRANCH   Make a Git worktree with the new branch BRANCH, and
                      copy the files of the workspace to it.
  --workspace DIR     Copy the files of the workspace to the new folder DIR.
                      The copy has no Git repository.

The copy has the changes that are not in a commit, but not the files that Git
ignores, for example node_modules. The new workspace has another path in the
sandbox. Some agents keep their conversations for each path, so the fork can
start with no earlier conversation.

With --checkpoint, the fork starts from a checkpoint of SANDBOX and not from
its state of now.

Options:

| Option | Description |
| --- | --- |
| `--checkpoint STRING` | Start from this checkpoint of SANDBOX: an ID, a name or latest (default: the state of now). |
| `--start` | Start the fork. |
| `--workspace STRING` | Copy the files of the workspace to this new or empty host folder, and use it as the workspace of the fork. |
| `--worktree STRING` | Make a Git worktree with a new branch of this name, copy the files of the workspace to it, and use it as the workspace of the fork. |

Examples:

```console
$ sandpit fork claude-my-app
$ sandpit fork claude-my-app try-sqlite --worktree try-sqlite --start
$ sandpit fork claude-my-app old --checkpoint before-refactor
```

### sandpit inspect

Show the details of sandboxes.

```text
sandpit inspect NAME...
```

### sandpit logs

Show the output of the agent and the helper log.

```text
sandpit logs NAME [flags]
```

Logs shows the logs of a sandbox. The logs have two sources:

  agent   the output of the agent session, which is also what you see with
          sandpit attach
  helper  the log of the helper process, which runs the sandbox on the host.
          Its lines start with [helper].

The daemon records the logs while the sandbox runs, and keeps them after a
stop. sandpit rm removes them with the sandbox. For each source, the daemon
keeps the newest part: 12 MiB of the agent and 3 MiB of the helper.

The logs are text. Logs removes the colours and the control characters, and it
does not show each picture of a full-screen program: it shows the lines that
stay on the terminal. The output is untrusted data of the sandbox. It can hold
text that you typed in the session.

With --format json, each line is one JSON object.

Options:

| Option | Description |
| --- | --- |
| `-f, --follow` | Wait for new lines until the sandbox stops. |
| `--source STRING` | Show only one source: agent or helper. |
| `-n, --tail N` | Show only the last N lines of each source (0 shows all). |
| `-t, --timestamps` | Start each line with its time. |

Examples:

```console
$ sandpit logs claude-my-app
$ sandpit logs claude-my-app --follow --tail 20
$ sandpit logs claude-my-app --source helper --timestamps
```

### sandpit ls

List sandboxes.

```text
sandpit ls [flags]
```

Aliases: `list`, `ps`.

List shows the sandboxes that are not stopped. Use -a to show all
sandboxes: also the stopped sandboxes, the helper sandboxes of local MCP
servers (AGENT "MCP helper"), the sandboxes that make the template of an
agent file (AGENT "agent build") and the builder sandboxes (AGENT "builder").
When stopped sandboxes are not in the list, a line on stderr tells how many.

PORTS shows the published ports, HOST->SANDBOX. sandpit inspect NAME shows
the state of each port. LAST USED is the last time that somebody, or the
agent, used the sandbox.

The column ACTIVITY is there when Sandpit knows what an agent does. It tells
what the agent does now, and since when: starting, working, waits for input,
waits for permission, finished, failed or idle. A question mark, as in
"idle? (3m)", tells that Sandpit guesses the state from the terminal output
of the agent.

The column CHANGES is there when a sandbox has work that you did not take.
For review mode, it is the number of changes that you did not apply. For
clone mode, it is the number of commits that you did not merge, of files that
are not committed and of Git stash entries. The numbers come from the last
check: a diff, an apply, the end of an agent session or a stop. "not checked"
is for a stopped sandbox whose work the daemon did not check, for example a
fork that did not start yet.

The column ALERTS is there when a sandbox changed something that can run code
on the host. It is the number of open alerts: see them with sandpit guard ls.

Options:

| Option | Description |
| --- | --- |
| `-a, --all` | Show all sandboxes, also the stopped ones, the helper sandboxes and the builder sandboxes. |

Examples:

```console
$ sandpit ls
$ sandpit ls --all
$ sandpit ls --format json
```

### sandpit prune

Remove all stopped sandboxes.

```text
sandpit prune [flags]
```

Prune removes all stopped sandboxes, their disks and their checkpoints. It asks
first. The question gives the checkpoints that you made, the changes of review
mode that are not applied, and the work in clone mode that is not on the host:
commits, files that are not committed and Git stash entries. This work is lost
with the disks. The numbers of the changes and of the work come from the last
check of each sandbox. The question also names the sandboxes whose
conversations are perhaps not in the history (sandpit history). To copy them,
start such a sandbox and stop it again.

--filter selects the sandboxes. You can give it more than one time, and a
sandbox must then agree with all filters:

  until=TIME      the sandboxes that nobody used since TIME. TIME is an age such
                  as 24h or 7d, or a date such as 2026-05-01 or
                  2026-05-01T12:00:00Z. For a sandbox that never ran, the time of
                  its create counts.
  label=KEY       the sandboxes with this label
  label=KEY=VALUE the sandboxes with this value of the label

--dry-run shows what prune removes, and removes nothing.

Prune does not remove templates and package caches. See sandpit template prune
and sandpit cache prune.

Options:

| Option | Description |
| --- | --- |
| `--dry-run` | Show what prune removes, and remove nothing. |
| `--filter FILTER` | Remove only the sandboxes that agree: until=TIME, label=KEY or label=KEY=VALUE. |
| `-f, --force` | Do not ask for a confirmation. |

Examples:

```console
$ sandpit prune
$ sandpit prune --dry-run
$ sandpit prune --filter until=7d
```

### sandpit recreate

Make a kit sandbox again from its kits.

```text
sandpit recreate NAME [--kit REF[,NAME=VALUE...]]... [--reject-capability TYPE]... [flags]
```

Recreate makes the root disk of a kit sandbox again from its kits. It pulls
the kits again, so that a tag that moved gives the new kit. Then it stops
the sandbox if it runs, removes the changes to its root file system, and
starts it again if it ran before. The install phase of the kits runs again.

The sandbox keeps its ID, its name, its workspace and its kit volumes. Give
--kit to change the kits or their arguments. Give --reject-capability to
change the optional types that are turned off. A kit option flag replaces
all the kit options of the sandbox.

When the new kits ask for more permissions than the sandbox had, the
recreate needs a grant or a kit approval, as at the create. In a terminal,
recreate shows the new permissions and asks.

Options:

| Option | Description |
| --- | --- |
| `--kit STRING` | New kit REF[,NAME=VALUE...] with its arguments: the workload kit first, then the mixin kits (repeatable; the default keeps the kits of the sandbox). A kit folder ./DIR or a Git URL builds first. |
| `--kit-clipboard-isolated` | Give clipboard@1 a clipboard of the sandbox only; --kit-clipboard-isolated=false gives it the host clipboard. The default is `true`. |
| `--kit-docker-auth-config STRING` | Host Docker configuration file with registry credentials for docker-auth@1. |
| `--kit-git-identity-config STRING` | Host Git configuration file for git-identity@1, or off. |
| `--kit-open-url-budget N` | Largest number of URLs that open-url@1 can open on the host (0: the default). |
| `--kit-open-url-isolated` | Keep the URLs of open-url@1 in the sandbox, and do not open them on the host. |
| `--kit-skills-host-mode STRING` | How agent-skills@1 sees the host skill store: readonly or off. |
| `--kit-skills-host-store STRING` | Host folder of the skill store for agent-skills@1. |
| `--kit-ssh-agent-socket STRING` | Host SSH agent socket for ssh-agent@1 (default from the settings). |
| `--kit-ssh-known-hosts STRING` | Host known_hosts file for ssh-agent@1. |
| `--reject-capability STRING` | Optional capability type of the kits to turn off, for example volume@1 (repeatable; the default keeps the types that the sandbox turned off; --reject-capability '' turns them all on again). |

Examples:

```console
$ sandpit recreate my-kit-box
$ sandpit recreate my-kit-box --kit ghcr.io/acme/agent-kit:2
$ sandpit recreate my-kit-box --reject-capability clipboard@1
$ sandpit recreate my-kit-box --reject-capability ''
```

### sandpit restart

Stop sandboxes and start them again (the disk stays).

```text
sandpit restart NAME... | --all [flags]
```

Restart stops sandboxes and starts them again. The disks stay. The programs in
the sandbox end, and the agent session starts again. The new run has the
settings of sandpit update.

Restart also starts a sandbox that is stopped. With --all, it restarts only
the sandboxes that run. It works on up to 8 sandboxes at the same time.

Options:

| Option | Description |
| --- | --- |
| `-a, --all` | Restart all running sandboxes. |
| `-t, --timeout N` | Seconds to wait before the daemon kills the guest (all processes get SIGTERM first; 0 to 86400). The default is `10`. |

Examples:

```console
$ sandpit restart claude-my-app
$ sandpit restart --all
```

### sandpit rm

Remove sandboxes and their disks.

```text
sandpit rm NAME... | --all [flags]
```

Aliases: `remove`.

Rm removes sandboxes, their disks, their checkpoints, their sandbox rules
and their sandbox secrets. A running sandbox needs --force: its programs get
SIGTERM and 1 second to end. A fork of the sandbox stays.

For a sandbox in clone mode, rm asks first when the clone has work that is
not on the host: commits, files that are not committed or Git stash entries.
The numbers come from the check at the last stop, which also gets the
commits into the host repository (the setting clone.auto_fetch). With
--force, rm does the same check on a running sandbox, does not ask, and
warns about the work that it deleted. Rm removes the remote sandpit-NAME from
the host repository, but only when its URL is still sandpit::NAME. Branches
sandpit-NAME/* with commits that you did not merge stay.

For a sandbox in review mode, rm asks first when the sandbox has changes
that you did not apply. The changes are lost with the disk. The count comes
from the last check of the changes: a diff, an apply or a stop. Rm also asks
when Sandpit did not count the changes, for example in a fork that did not
start yet.

Rm also asks first when the sandbox has checkpoints that you made (sandpit
checkpoint). They are lost with the sandbox.

The conversations of the agent stay in the history (sandpit history). To
remove them too, use --forget-history. When the history can miss
conversations of a stopped sandbox, for example after a crash, rm asks
first. To copy them, start the sandbox and stop it again.

The Git worktree of --worktree stays, and rm prints the command that removes
it. With --worktree, rm removes the worktree that is the workspace, and the
branch when Sandpit made it. It does this only when no work is lost: the
worktree has no file that is not committed, and another branch or a tag has
all commits. Else rm says why, and removes nothing, also with --force. The files
that .gitignore ignores are deleted with the worktree. But rm refuses when an
ignored folder is a Git repository with commits that no remote of it has.

With --all, rm removes all the sandboxes, also those that run. It asks one
question first. The question gives the names and what you lose. With
--all --force, it does not ask.

Options:

| Option | Description |
| --- | --- |
| `-a, --all` | Remove all sandboxes, also those that run (asks one question). |
| `-f, --force` | Stop a running sandbox first, and do not ask about work that is only in the sandbox. |
| `--forget-history` | Also remove the conversations of the sandbox from the history. |
| `--worktree` | Remove also the Git worktree that is the workspace, when no work is lost. |

Examples:

```console
$ sandpit rm claude-my-app
$ sandpit rm -f claude-my-app shell-scratch
$ sandpit rm --worktree claude-feature-x
```

### sandpit run

Start an agent in a sandbox and attach to it.

```text
sandpit run [AGENT] [PATH...] [-- AGENT_ARGS...] [flags]
```

Run starts an agent in a sandbox for a folder and attaches the terminal to
the agent session.

A sandbox is keyed by its workspace path and its agent. If a sandbox exists
for PATH (default: the current folder) and AGENT, run uses it and starts it
if it is stopped. Else run creates it. With no AGENT, run uses the one
sandbox of the folder. More PATHs are mounted at the same path.

The arguments after -- are for this run of the agent. The sandbox does not
keep them. When the agent runs already, it cannot get arguments: run says so
and offers to attach.

With --continue, the agent goes on with its last conversation, for example
after a stop of the sandbox. A new sandbox gets the last conversation of the
agent in this folder from the history, for example of a sandbox that you
removed (see sandpit history). When there is none, the agent starts a new one.

With --prompt, the agent does one task and ends. It gets no terminal, so the
output is clean. Run sends its input to the agent, and returns the exit code
of the agent. The agent also gets no terminal when the input or the output
of run is not a terminal.

When the host has no credential for the agent of a new sandbox, run asks you
to log in or to set a key. With no terminal, or with --no-input, it shows a
warning. For an agent of your own, it only shows the warning.

In review mode (--mode review), the writes of the sandbox go to an overlay,
and the host folder does not change. See the changes with sandpit diff NAME.
Copy them to the host with sandpit apply NAME. Extra mounts must be
read-only.

The backend of a new sandbox comes from --backend, else from the backend
setting. microvm is the microVM backend of the host: libkrun on Linux, vz
on macOS and openvmm on Windows. auto selects the microVM backend when it
works on the host. Else, on Linux, it selects gvisor. A sandbox keeps its
backend. Run sandpit doctor to see which backends work.

With --provider and --model, the agent of a new sandbox uses another model
server, for example Ollama on this computer. The daemon checks that the
server runs and has the model. The sandbox can reach only that server and
that port. The model server is fixed when run makes the sandbox. To give an
option to the agent itself, put it after --.

An agent works with no question in a sandbox. With --ask, its session keeps
its own permission prompts. A sandbox keeps the value. To change it, stop the
sandbox first.

With --kit, the image and the capabilities of a new sandbox come from kits
(see sandpit kit and sandpit create --help). With no AGENT, run uses the one
sandbox of the folder that has these kits.

With --account, the sandbox uses the secrets of an account, for example the
keys for your work, and never the global secrets of these services. Make the
account with "sandpit secret set SERVICE --account NAME". The accounts are
fixed when run makes the sandbox.

With --publish, a program on the host can connect to a port of the sandbox.
Give only the guest port to get a free host port. For a sandbox that exists,
run publishes the ports that it does not have. See sandpit port.

On a remote host (--host), PATH and the source of --mount are folders on
the server. Give absolute paths. With no PATH, the sandbox is mountless.

Press Ctrl-P Ctrl-Q to detach. The agent keeps running, also when the
terminal closes. When the daemon restarts, run connects to the agent again.
To detach with other keys, use --detach-keys or the setting detach_keys.
Run returns the exit code of the agent.

Press Ctrl-C during the create to cancel it. The daemon then removes the new
sandbox.

Options:

| Option | Description |
| --- | --- |
| `--account STRING` | Use the secrets of an account, not the global secrets: ACCOUNT for each service that the account has, or SERVICE=ACCOUNT for one service (repeatable; see sandpit secret set --account). |
| `--agent-config` | Give the sandbox a read-only copy of your own instructions, skills and commands for the agent, for example ~/.claude/CLAUDE.md; never your logins, settings or hooks (default from the setting agent_config). |
| `--allow-network STRING` | Let the sandbox connect to HOST[:PORT], for example api.example.com or 10.1.2.3:22 (repeatable, or separate with commas; see sandpit policy allow). |
| `--allow-sensitive-folders` | Accept a workspace or a mount that is your home folder, that holds it, or that has keys or logins, for example ~/.ssh; a folder that holds a Sandpit folder is never accepted. |
| `--ask` | Keep the permission prompts of the agent in its session (default from the setting agent_ask); --ask=false turns them off. |
| `--backend STRING` | Backend: auto, gvisor, libkrun, vz, openvmm, microvm or the name of a driver plug-in (default from the settings). |
| `--base-url STRING` | URL of the model server, for example `http://localhost:11434` (default the usual address of the provider). |
| `--cache STRING` | Share the download cache of a package manager with the other sandboxes of the project: npm, pip, uv, go, cargo, maven or gradle (repeatable; see sandpit cache). |
| `--cache-scope STRING` | Sandboxes that share the caches of --cache: project (default) or all; with all, a sandbox of one project can change the packages of another project. |
| `--context-window N` | Context window of the model in tokens (default from the model server). |
| `--continue` | Go on with the last conversation of the agent in the sandbox; a new sandbox gets it from the history. |
| `--cpus N` | Number of CPUs (default from the settings). |
| `--deny-network STRING` | Do not let the sandbox connect to HOST[:PORT] (repeatable, or separate with commas; see sandpit policy deny). |
| `-d, --detach` | Start the sandbox and the agent, but do not attach. |
| `--detach-keys STRING` | The keys that detach, for example ctrl-a,d; "" turns them off (default: the setting detach_keys, ctrl-p,ctrl-q). |
| `--devcontainer STRING` | Make the sandbox with the devcontainer.json file of the workspace, or with the file of --devcontainer=PATH. |
| `--disk STRING` | Disk limit, for example 64GiB. |
| `--display STRING` | Give the sandbox a virtual screen of WIDTHxHEIGHT pixels, from 640x480 to 3840x2160; --display alone gives 1280x800 (see sandpit display). |
| `-e, --env STRING` | Environment variable for the agent: K=V, or K to take the value of this computer (repeatable). |
| `--env-file STRING` | Read environment variables from a file with one K=V or K in each line (repeatable; -e wins). |
| `--from STRING` | Commit, branch or tag at which the new branch of --worktree starts (default: the current commit of PATH). |
| `--idle-timeout DURATION` | Stop the sandbox when nobody uses it for this time, for example 30m or 2h; off (the default) turns it off. |
| `--include STRING` | Copy the host files that match PATTERN and that Git does not track into the clone or the new worktree, for example .env (.gitignore syntax; repeatable; see also the file .worktreeinclude). |
| `--include-uncommitted` | Copy the changes and the new files of the host that are not committed into the clone or the new worktree. |
| `--kit STRING` | Kit REF[,NAME=VALUE...] with its arguments (repeatable). Mixin kits add to the agent. A workload kit comes first and replaces the agent. A kit folder ./DIR or a Git URL builds first. |
| `--kit-clipboard-isolated` | Give clipboard@1 a clipboard of the sandbox only; --kit-clipboard-isolated=false gives it the host clipboard. The default is `true`. |
| `--kit-docker-auth-config STRING` | Host Docker configuration file with registry credentials for docker-auth@1. |
| `--kit-git-identity-config STRING` | Host Git configuration file for git-identity@1, or off. |
| `--kit-open-url-budget N` | Largest number of URLs that open-url@1 can open on the host (0: the default). |
| `--kit-open-url-isolated` | Keep the URLs of open-url@1 in the sandbox, and do not open them on the host. |
| `--kit-skills-host-mode STRING` | How agent-skills@1 sees the host skill store: readonly or off. |
| `--kit-skills-host-store STRING` | Host folder of the skill store for agent-skills@1. |
| `--kit-ssh-agent-socket STRING` | Host SSH agent socket for ssh-agent@1 (default from the settings). |
| `--kit-ssh-known-hosts STRING` | Host known_hosts file for ssh-agent@1. |
| `--memory STRING` | Memory limit, for example 4GiB. |
| `--mode STRING` | Workspace mode: direct, mountless, clone or review. |
| `--model STRING` | Name of the model on the model server (default the only model of the server). |
| `--mount STRING` | Extra mount SRC:DST[:ro] (repeatable); ~/ in DST is the home folder of the sandbox. |
| `--name STRING` | Sandbox name (default <agent>-<folder name>). |
| `--no-mcp` | Turn the MCP gateway off for the sandbox: the agent gets no MCP gateway entry and no MCP_GATEWAY_URL (see sandpit mcp). |
| `--no-origin` | Do not give the clone of --mode clone the remote origin of the host repository. |
| `--no-personal` | Make the sandbox without your personal setup: no dotfiles, packages, shell, Git identity or environment values of the setting personal. |
| `--prompt STRING` | Give the agent this one task, with no terminal, and end; - reads the task from the input. |
| `--provider STRING` | Model server of the agent: ollama, lmstudio, llamacpp, vllm, openai-compatible, anthropic-compatible, openrouter; none selects the model service of the agent (default from the setting agent_models; see docs/local-models.md). |
| `-p, --publish STRING` | Publish a guest port on the host: [[HOST_IP:]HOST_PORT:]GUEST_PORT[/tcp], for example 3000 or 8080:3000 (repeatable; see sandpit port publish). |
| `--pull STRING` | When to pull the template: always, missing or never (default missing). |
| `--reject-capability STRING` | Optional capability type of the kits to turn off, for example volume@1 (repeatable). |
| `--restart STRING` | What the daemon does with the sandbox when it starts: no (the default) or unless-stopped, which starts a sandbox that ran before and that nobody stopped. |
| `--rm` | Remove the sandbox and its disk when it stops or when its agent ends; a sandbox stays when it has changes of review mode that are not applied, or work of clone mode that is not on the host. |
| `--shadow STRING` | Workspace path or pattern that gets a sandbox-local folder or file, for example node_modules, .env or '.env*' (repeatable). |
| `--ssh-agent` | Forward the SSH agent of the host; the sandbox sees only the keys of --ssh-key. |
| `--ssh-confirm` | Ask for an approval before each SSH signature; --ssh-confirm=false turns it off. The default is `true`. |
| `--ssh-key STRING` | SSH key that the sandbox can use: a SHA256 fingerprint, the path of a public key file or the exact comment of a key (repeatable; needs --ssh-agent). |
| `--template STRING` | Base template slim, docker or full (see sandpit template), or a template image (default from the agent and the settings). |
| `-w, --workdir STRING` | Folder where the agent and the commands start: a path in the workspace, or an absolute path in the sandbox (default: the workspace). |
| `--worktree STRING` | Make a Git worktree and a branch with this name on the host, and use it as the workspace. |

Examples:

```console
$ sandpit run claude
$ sandpit run claude --continue
$ sandpit run claude --prompt "fix the failing test"
$ git diff | sandpit run claude --prompt "review this change"
$ sandpit run codex ~/src/api ~/src/shared
$ sandpit run claude --devcontainer
$ sandpit run claude --mode mountless --name scratch
$ sandpit run claude --mode clone
$ sandpit run claude --mode review
$ sandpit run claude -p 3000 -p 8080:80
$ sandpit run claude --worktree feature-x -- --model opus
$ sandpit run claude --provider ollama --model MODEL
$ sandpit run claude --ask
$ sandpit run claude --ssh-agent --ssh-key ~/.ssh/id_ed25519.pub
$ sandpit run claude --account work
$ sandpit run shell -- -c "npm test"
$ sandpit run shell --kit ghcr.io/acme/agent-kit:1
```

### sandpit start

Start stopped sandboxes and do not attach.

```text
sandpit start NAME... | --all [flags]
```

Start starts stopped sandboxes, up to 8 at the same time. The agent session
starts too. Use sandpit attach NAME to connect to it.

Options:

| Option | Description |
| --- | --- |
| `-a, --all` | Start all stopped sandboxes. |

Examples:

```console
$ sandpit start claude-my-app
$ sandpit start --all
```

### sandpit stats

Show the CPU, memory, disk and network use of sandboxes.

```text
sandpit stats [NAME...] [flags]
```

Stats shows the resources that sandboxes use now, and measures them again each
2 seconds until you stop it with Ctrl+C. With no NAME, it shows all sandboxes
that run. --no-stream shows one table and ends.

  CPU       the use of CPU, in percent of all CPUs of the sandbox. 100% means
            that the sandbox uses all its CPUs.
  MEMORY    the memory that the sandbox uses on the host, and its limit
  DISK      the size of the disk of the sandbox on the host, and its limit
  NET IN    the bytes that the sandbox received through the gateway since the
            start of the sandbox or of the daemon
  NET OUT   the bytes that the sandbox sent

A - is a value that the daemon cannot measure, for example of a sandbox that
does not run. With --format json, each table is one JSON array.

Options:

| Option | Description |
| --- | --- |
| `--no-stream` | Show one table and end. |

Examples:

```console
$ sandpit stats
$ sandpit stats claude-my-app --no-stream
$ sandpit stats --no-stream --json
```

### sandpit stop

Stop sandboxes (the disk stays).

```text
sandpit stop NAME... | --all [flags]
```

Stop ends all programs in the sandboxes, and then the sandboxes. The disks
stay. Each program gets SIGTERM and the time of --timeout to end. A program
with a terminal, such as a shell, also gets SIGHUP. With --timeout 0, the
programs get no time.

Stop also removes a running sandbox that has --rm (see sandpit create) and
its disk. When the sandbox has changes of review mode that are not applied, or
work of clone mode that is not on the host, it stays, and stop tells why. A
sandbox that does not run also stays.

Stop works on up to 8 sandboxes at the same time.

Options:

| Option | Description |
| --- | --- |
| `-a, --all` | Stop all running sandboxes. |
| `-t, --timeout N` | Seconds to wait before the daemon kills the guest (all processes get SIGTERM first; 0 to 86400). The default is `10`. |

Examples:

```console
$ sandpit stop claude-my-app
$ sandpit stop --all
```

### sandpit task

Run a prompt in more than one sandbox and compare the results.

```text
sandpit task
```

Aliases: `tasks`.

Task runs one prompt with one or more agents, one or more times, in the
background. Each attempt has a sandbox of its own with a clone of the
repository, and starts from the same commit. Your files do not change.

Compare the attempts with task ls TASK and task diff. Then make a branch from
the best one with task pick. The daemon keeps the logs and the results until
you remove the task.

Examples:

```console
$ sandpit task run -n 3 --agent claude,codex --check "make test" "Fix the login test"
$ sandpit task ls fix-the-login-test
$ sandpit task diff fix-the-login-test 2
$ sandpit task pick fix-the-login-test 2 --branch fix-login
```

### sandpit task diff

Show the changes of an attempt.

```text
sandpit task diff TASK ATTEMPT [OTHER] [flags]
```

Diff prints the changes of an attempt as a patch. With OTHER, it prints the
changes from the result of ATTEMPT to the result of the attempt OTHER.

Options:

| Option | Description |
| --- | --- |
| `--color STRING` | Colour the patch: auto, always or never. The default is `auto`. |

Examples:

```console
$ sandpit task diff fix-login 1
$ sandpit task diff fix-login 1 2
```

### sandpit task logs

Print the output of an attempt.

```text
sandpit task logs TASK ATTEMPT [flags]
```

Options:

| Option | Description |
| --- | --- |
| `--check` | Print the output of the check command. |
| `-f, --follow` | Print new output until the attempt ends. |

Examples:

```console
$ sandpit task logs fix-login 2
$ sandpit task logs -f fix-login 2
$ sandpit task logs --check fix-login 2
```

### sandpit task ls

List the tasks, or compare the attempts of a task.

```text
sandpit task ls [TASK]
```

Ls lists the tasks. With a TASK, it compares its attempts: the state, the time
of the agent, the commits, the changed files, the added and removed lines and
the result of the check. TASK is the name or the ID of a task.

Examples:

```console
$ sandpit task ls
$ sandpit task ls fix-login
```

### sandpit task pick

Make a branch from the result of an attempt.

```text
sandpit task pick TASK ATTEMPT [flags]
```

Pick makes a branch in your repository from the result of an attempt. It does
not change your files or the branch that you use. The default name is
sandpit/ and the name of the sandbox.

Options:

| Option | Description |
| --- | --- |
| `--branch STRING` | Name of the branch (default sandpit/<sandbox name>). |

Examples:

```console
$ sandpit task pick fix-login 2
$ sandpit task pick fix-login 2 --branch fix-login
```

### sandpit task rm

Remove tasks, their results and their sandboxes.

```text
sandpit task rm TASK... [flags]
```

Rm removes tasks with their logs, results and sandboxes. The branches that
task pick made stay. With --force, it asks no question and first stops the
attempts that did not end.

Options:

| Option | Description |
| --- | --- |
| `-f, --force` | Ask no question, and stop the attempts that did not end. |

### sandpit task run

Run a prompt in more than one sandbox.

```text
sandpit task run [flags] PROMPT [-- AGENT_ARG...]
```

Run starts the attempts of a new task and returns at once. With -n 3 and
--agent claude,codex, the task has six attempts: three for each agent. Use -
as the PROMPT to read it from stdin.

Each attempt gets a clone of the Git repository in the current folder, at the
commit of now. The clone does not have the changes that are not in a commit.
With --mode review, the attempts see your folder with these changes, and
their writes stay in the sandbox. The agent and the check run in the current
folder of the repository, also in a clone.

The daemon runs only some attempts at the same time, and the others wait (see
the setting tasks.parallel). When an agent ends, the daemon saves its work,
runs the --check command in the sandbox, and stops the sandbox.

The agent runs with no terminal, so it cannot ask a question. It has all its
tools in the sandbox, and the network policy applies.

Options:

| Option | Description |
| --- | --- |
| `--agent STRING` | Agent, or a list of agents with commas (repeatable). The default is `[claude]`. |
| `--backend STRING` | Backend (default from the settings). |
| `--cache STRING` | Share the download cache of a package manager with the other sandboxes of the project: npm, pip, uv, go, cargo, maven or gradle (repeatable; see sandpit cache). |
| `--cache-scope STRING` | Sandboxes that share the caches of --cache: project (default) or all; with all, a sandbox of one project can change the packages of another project. |
| `--check STRING` | Shell command that runs in each sandbox after the agent, for example "make test". |
| `-n, --count N` | Number of attempts for each agent. The default is `1`. |
| `--cpus N` | Number of CPUs of each sandbox (default from the settings). |
| `--disk STRING` | Disk limit of each sandbox, for example 64GiB. |
| `-e, --env STRING` | Environment variable for the agents: K=V, or K to take the value of this computer (repeatable). |
| `--env-file STRING` | Read environment variables from a file with one K=V or K in each line (repeatable; -e wins). |
| `--keep-running` | Do not stop the sandboxes after the end. |
| `--memory STRING` | Memory limit of each sandbox, for example 4GiB. |
| `--mode STRING` | Workspace mode: clone or review (default clone). |
| `--mount STRING` | Extra mount SRC:DST[:ro] (repeatable). |
| `--name STRING` | Name of the task: lower case letters, digits and hyphens (default from the prompt). |
| `--no-mcp` | Turn the MCP gateway off for the sandboxes. |
| `--parallel N` | Largest number of attempts of this task that run at the same time (default: only the limit of the daemon). |
| `--template STRING` | Template image (default from the agent). |
| `--timeout DURATION` | Time limit of the agent, and also of the check. The default is `2h0m0s`. |
| `--wait` | Wait for the end and print the results; the command fails when no agent succeeded or no attempt passed the check. |
| `-C, --workspace STRING` | Folder in the Git repository (default: the current folder). |

Examples:

```console
$ sandpit task run "Add a dark mode to the settings page"
$ sandpit task run -n 3 --agent claude,codex --check "npm test" "Fix issue 12"
$ sandpit task run --wait --name fix-login - < prompt.md
```

### sandpit task stop

Stop the attempts of a task.

```text
sandpit task stop TASK [ATTEMPT]
```

Stop stops an attempt, or all attempts of a task that did not end, and their sandboxes.

### sandpit update

Change the settings of sandboxes.

```text
sandpit update NAME... [flags]
```

Update changes the settings of sandboxes and keeps their disks.

--restart, --idle-timeout and --rm apply at once. The other settings apply at
the next start. For a sandbox that runs, update tells you to restart it. Then
run sandpit restart NAME. Until then, sandpit inspect NAME shows the settings
that wait.

--disk can grow the disk of a sandbox. On the gvisor backend, a new disk limit
applies at once, and it can also be smaller. The disk of a microVM can only
grow.

--mount adds a folder of the host. To change a mount, give the same path in
the sandbox again. --shadow hides a folder or a file of the workspace, and
gives the sandbox its own in its place. A pattern such as '.env*' hides each
file and folder that matches now, not the files that you add later.
--rm-mount and --rm-shadow remove a mount and a shadow. The data of a shadow
stays on the disk of the sandbox, and it comes back when you add the shadow
again.

A mount of your home folder or of a folder with keys needs your answer, as in
sandpit run. To accept it with no question, add --allow-sensitive-folders.

Update cannot change the agent, the workspace, the mode, the template or the
backend. Make a new sandbox to change them. To change the kits of a sandbox,
use sandpit recreate.

On a remote host (--host), the source of --mount is a folder on the server.

Options:

| Option | Description |
| --- | --- |
| `--allow-sensitive-folders` | Accept a --mount that is your home folder, that holds it, or that has keys or logins, for example ~/.ssh; a folder that holds a Sandpit folder is never accepted. |
| `--cpus N` | Number of CPUs. |
| `--disk STRING` | Disk limit, for example 64GiB; the disk of a microVM can only grow. |
| `-e, --env STRING` | Environment variable for the agent: K=V, or K to take the value of this computer (repeatable). |
| `--env-file STRING` | Read environment variables from a file with one K=V or K in each line (repeatable; -e wins). |
| `--idle-timeout DURATION` | Stop the sandbox when nobody uses it for this time, for example 30m or 2h; off (the default) turns it off. |
| `--memory STRING` | Memory limit, for example 4GiB. |
| `--mount STRING` | Extra mount SRC:DST[:ro] to add, or to put in place of the mount at DST (repeatable). |
| `--restart STRING` | What the daemon does with the sandbox when it starts: no (the default) or unless-stopped, which starts a sandbox that ran before and that nobody stopped. |
| `--rm` | Remove the sandbox and its disk when it stops or when its agent ends; a sandbox stays when it has changes of review mode that are not applied, or work of clone mode that is not on the host. |
| `--rm-env STRING` | Name of an environment variable to remove (repeatable). |
| `--rm-mount STRING` | Path in the sandbox of an extra mount to remove (repeatable). |
| `--rm-shadow STRING` | Shadow folder or file to remove; its data stays on the disk of the sandbox (repeatable). |
| `--shadow STRING` | Workspace path or pattern that gets a sandbox-local folder or file, for example node_modules, .env or '.env*' (repeatable). |

Examples:

```console
$ sandpit update claude-my-app --memory 8GiB --cpus 4
$ sandpit update claude-my-app --disk 128GiB
$ sandpit update claude-my-app --mount ~/src/shared:/src/shared:ro --shadow node_modules
$ sandpit update claude-my-app --shadow .env --shadow '*.pem'
$ sandpit update claude-my-app --restart unless-stopped --idle-timeout 2h
$ sandpit update claude-my-app --idle-timeout off --rm=false
```

### sandpit wait

Wait until the agent of a sandbox finishes or needs you.

```text
sandpit wait NAME [flags]
```

Wait blocks until the agent of a sandbox gets to a state. It does not attach
to the agent, and it changes nothing. If the agent has the state already,
the command returns immediately.

--for tells what to wait for:

  finished   the agent completed its task (the default)
  input      the agent waits for your answer or for your permission

Give the two values with a comma to wait for the first one of them.

The command writes the state on stdout: finished, idle, waiting-input,
waiting-permission or failed. With --format json, it writes the agent_status
object of the API. While the command waits for finished, it writes a line on
stderr each time the agent waits for you.

Some agents do not tell Sandpit when they finish. Sandpit then uses the
silence of the terminal output as a guess, and the state is idle.

The exit code is 0 when the agent got to the state, 1 when the agent failed,
ended or did not start, or when the sandbox does not run or stopped, 124 when
the time of --timeout is over, and 125 for a Sandpit error.

Options:

| Option | Description |
| --- | --- |
| `--for STRING` | What to wait for: finished, input, or finished,input. The default is `[finished]`. |
| `--timeout DURATION` | The longest time to wait, for example 30m (default: no limit). |

Examples:

```console
$ sandpit run --detach claude ~/src/api -- "Fix the failing tests"
$ sandpit wait claude-api && git -C ~/src/api diff
$ sandpit wait claude-api --for input,finished --timeout 30m
```

## Commands and files

### sandpit apply

Copy the changes of a sandbox in review mode to the host.

```text
sandpit apply NAME [PATH...] [flags]
```

Apply copies the changes of a sandbox in review mode to the host workspace.
With no PATH, apply copies all changes. It then shows the number of changes
and asks first.

A PATH selects a change, or all the changes in a folder. A relative PATH
starts at the current folder when that is in the workspace. In another
folder, it starts at the workspace. An absolute PATH must be in the
workspace.

Apply writes nothing when a change is in conflict with the host, for
example when the host file changed after the sandbox read it. Examine the
change with sandpit diff. Then use one of these options:

  - --merge puts the changes of the host and of the sandbox together in each
    text file, as git merge-file does. When both changed the same lines, the
    file stays in conflict.
  - --conflict-markers does the same, and also writes a file in which both
    changed the same lines. The file then has both versions between conflict
    markers. Correct the file on the host.
  - --skip-conflicts copies only the other changes.
  - --overwrite writes the sandbox version over the host version.

Apply never copies these changes, and shows them as refused: a symbolic link
that points out of the workspace, a device or a FIFO, and a name that is not
valid UTF-8.

Apply leaves out the changes in .git folders. The Git data of the sandbox is
private to it. To get Git commits out of a sandbox, use clone mode. Apply
also leaves out the changes of the paths that .gitignore ignores, for
example node_modules. To copy them, use --ignored, or give the PATH.

Apply does not work in clone mode. There, fetch and merge the commits of the
sandbox.

With --discard, apply removes the selected changes from the diff, and does
not copy them. The next start of the sandbox removes them from the sandbox,
so that the sandbox sees the host files again.

With -i, apply asks about each change: y copies it, n skips it, d shows its
patch and q stops. Apply then copies only the changes that you accepted.
Apply copies a change of a folder only when you accept all the changes in
the folder.

Apply exits with code 1 when a change is refused or in conflict, and when it
writes conflict markers.

Options:

| Option | Description |
| --- | --- |
| `--conflict-markers` | Merge as --merge, and write conflict markers where both changed the same lines. |
| `--discard` | Discard the selected changes, and do not copy them. |
| `-n, --dry-run` | Show what apply would do, and write nothing. |
| `-f, --force` | Do not ask for a confirmation. |
| `--ignored` | Select also the changes of the paths that .gitignore ignores. |
| `-i, --interactive` | Ask about each change. |
| `--merge` | Merge the text files that the host and the sandbox changed. |
| `--overwrite` | Copy also the changes that are in conflict with the host. |
| `--skip-conflicts` | Leave out the changes that are in conflict with the host. |

Examples:

```console
$ sandpit apply claude-my-app
$ sandpit apply claude-my-app src/main.go docs/
$ sandpit apply claude-my-app --dry-run
$ sandpit apply claude-my-app --merge
$ sandpit apply claude-my-app README.md --overwrite
$ sandpit apply claude-my-app build/ --discard
$ sandpit apply claude-my-app -i
```

### sandpit cp

Copy files between a sandbox and the host.

```text
sandpit cp [-L] SRC DST [flags]
```

Cp copies files and folders between a sandbox and the host, as docker cp
does. One side is NAME:PATH. A relative PATH in the sandbox starts at the
workdir of the sandbox.

If the sandbox does not run, cp starts it first and tells you so on stderr.
The sandbox then keeps running. With --no-start, cp fails for a sandbox that
does not run.

  - SRC is a folder and DST is a folder that exists: cp copies SRC into DST.
  - SRC ends with "/.": cp copies the contents of SRC.
  - DST does not exist: cp makes DST with the contents of SRC.
  - "-" as SRC reads a tar stream from stdin. "-" as DST writes a tar
    stream to stdout.

A tar stream from a sandbox is untrusted. In a folder, cp skips each link
that points out of the target folder, for example a link to an absolute
path, and each device file. It shows a warning for them and copies the rest.
Cp removes setuid bits. It writes only one name in DST: the name of SRC (or
the new name), and it does not change the mode of a folder that exists. When
a copy fails, cp removes the folder that it made.

A sandbox can make symbolic links in its workspace and in the mounts that
are not read-only. In these folders, cp does not write through a link at
DST, and it does not follow a link in the path of DST that leads out of
the folder.

Options:

| Option | Description |
| --- | --- |
| `-L, --follow-link` | Follow a symbolic link at SRC. |
| `--no-start` | Fail when the sandbox is not running; do not start it. |

Examples:

```console
$ sandpit cp claude-my-app:/home/agent/workspace/out ./out
$ sandpit cp ./fixtures claude-my-app:/tmp/
$ sandpit cp claude-my-app:/var/log - > logs.tar
```

### sandpit diff

Show the changes of a sandbox in review or clone mode.

```text
sandpit diff NAME [PATH...] [flags]
```

Diff shows the changes of a sandbox in review or clone mode. In review mode,
the writes of the sandbox go to an overlay, and the host workspace does not
change. Diff compares the overlay with the host workspace as it is now.

In clone mode, diff compares the files of the clone with the newest commit
that the host repository also has. So the diff has the commits of the agent
and the files that are not committed, also new files. Diff also gets the
commits into the host repository, as a stop does, and tells how to merge
them. For a stopped sandbox, the diff has only the commits.

In direct mode, there is no diff: the sandbox writes to the workspace
itself. Use git diff in the workspace.

With no PATH, diff shows all changes. A folder selects all the changes in it.
A relative PATH starts at the current folder when that is in the workspace,
as with git diff. In another folder, it starts at the workspace. An absolute
PATH must be in the workspace. The output always has paths that start at the
workspace.

The default output is a patch in the format of git diff. You can give the
patch to git apply. For a binary file, the patch has only a line that tells
that the file is different, and git apply then refuses the patch. Use
--binary to put the content of the binary files in the patch.

The patch comes from the sandbox, so it is untrusted.
On a terminal, and with colour, diff shows each control character as an
escape sequence, for example \x1b. To a file or a pipe with no colour, diff
writes the bytes of the patch with no change.

The other outputs:

  - --stat: the number of changed lines of each file, and a summary line.
  - --name-only: only the paths. -q gives the same output.
  - --name-status: a letter for the kind of each change (A added, M
    modified, D deleted, T type changed), a mark (! in conflict with the
    host, x refused) and the path.
  - --format json: the list of changes, with the digests that apply uses.

In review mode, two kinds of changes are not in the output. Diff shows a line
on stderr that tells how many there are:

  - The changes in .git folders. The Git data of the sandbox is private to
    it, because apply never copies it. To list these changes, use --git with
    --name-status, --name-only, --stat or --format json. To get the commits
    of an agent, use clone mode.
  - The changes of the paths that .gitignore ignores, for example
    node_modules. To see them, use --ignored, or give the PATH.

Diff puts a path that has a special character in double quotes, as Git
does. A change in conflict with the host, and a change that apply refuses,
get a warning on stderr. Diff names the first 20 changes of each kind, and
then gives the number of the others. --name-status and --format json show
all of them.

In review mode, diff needs a running sandbox. For the gvisor backend, diff
also works on a stopped sandbox.

Options:

| Option | Description |
| --- | --- |
| `--binary` | Put the content of the binary files in the patch, for git apply. |
| `--color STRING` | Colour the patch and the --stat output: auto, always or never (auto: only on a terminal, and only when NO_COLOR is empty and TERM is not dumb). The default is `auto`. |
| `--git` | List also the changes in .git folders. |
| `--ignored` | Show also the changes of the paths that .gitignore ignores. |
| `--name-only` | Show only the paths of the changes (the same as -q). |
| `--name-status` | Show the kind, a conflict mark and the path of each change. |
| `--stat` | Show the number of changed lines of each file, and a summary line. |
| `-U, --unified N` | Number of context lines in the patch, from 0 to 100. The default is `3`. |

Examples:

```console
$ sandpit diff claude-my-app
$ sandpit diff claude-my-app --stat
$ sandpit diff claude-my-app src/ README.md
$ sandpit diff claude-my-app --binary > changes.patch
```

### sandpit exec

Run a command in a sandbox.

```text
sandpit exec [-i] [-t] [-d] [-e K[=V]] [-w DIR] [-u USER] NAME [--] CMD [ARGS...] [flags]
```

Exec runs a command in a sandbox and returns its exit code. Put the options
before NAME.

If the sandbox does not run, exec starts it first and tells you so on
stderr. The sandbox then keeps running. With --no-start, exec fails for a
sandbox that does not run.

With -t, the command gets a terminal. Press Ctrl-P Ctrl-Q to detach. A
signal to the CLI, for example when the terminal closes, also detaches: the
command keeps running. To detach with other keys, use --detach-keys or the
setting detach_keys. Without -t, the CLI sends signals (for example Ctrl-C)
to the command.

Options:

| Option | Description |
| --- | --- |
| `-d, --detach` | Start the command and do not attach; print the exec ID. |
| `--detach-keys STRING` | The keys that detach, for example ctrl-a,d; "" turns them off (default: the setting detach_keys, ctrl-p,ctrl-q). |
| `-e, --env STRING` | Environment variable for the command: K=V, or K to take the value of this computer (repeatable). |
| `--env-file STRING` | Read environment variables from a file with one K=V or K in each line (repeatable; -e wins). |
| `-i, --interactive` | Send stdin to the command. |
| `--no-start` | Fail when the sandbox is not running; do not start it. |
| `-t, --tty` | Give the command a terminal. |
| `-u, --user STRING` | User name or UID in the sandbox (default: the agent user). |
| `-w, --workdir STRING` | Working folder in the sandbox. |

Examples:

```console
$ sandpit exec -it claude-my-app -- bash
$ sandpit exec claude-my-app -- git status
$ echo data | sandpit exec -i claude-my-app -- wc -c
$ sandpit exec --no-start claude-my-app -- git status
```

### sandpit fix-ownership

Give files that root made in a sandbox back to you.

```text
sandpit fix-ownership [PATH...] [flags]
```

Fix-ownership makes you the owner of files that you cannot change or delete,
because a sandbox made them as root or as another user. This happens on Linux
with the gVisor backend, when the daemon does not run as root. Without PATH,
it looks at the current folder and all folders in it.

Sandpit does this by itself for the files of root when a sandbox stops. Use the
command for the files of other users, for example of a database that ran in a
container in the sandbox, and for files of an older version of Sandpit. It
works also when the sandbox is gone, and needs no daemon.

Rootless Podman and rootless Docker on the host use the same user IDs. A
container that still uses a file can fail when the file gets another owner. So
the command asks first when there are files of other users than root. It never
follows a symbolic link, and does not enter another mount.

Options:

| Option | Description |
| --- | --- |
| `--dry-run` | Show the files, and change nothing. |
| `-y, --yes` | Take also the files of other users than root, and do not ask. |

Examples:

```console
$ sandpit fix-ownership --dry-run
$ sandpit fix-ownership ~/src/my-app/data
```

### sandpit guard

See and undo changes that can run code on the host.

```text
sandpit guard
```

Some files of a workspace run programs on the host: the Git hooks, some values
in the Git config, and files such as .vscode/tasks.json, .envrc and the
install scripts of package.json. An agent can write them. Sandpit tells you
at the end of a session, and keeps an alert until you close it.

  - Git hooks: Sandpit removes a hook that is new, and restores one that
    changed. It cannot know if you or the agent wrote the hook, so it always
    keeps a copy. For example, "pre-commit install" on the host while a
    sandbox runs needs "sandpit guard restore ID" after it.
  - Git config: Sandpit does the same for a value that runs a program, for
    example core.fsmonitor and core.hooksPath. With the setting
    guard.revert_git_config set to false, it only tells you.
  - Other files: Sandpit does not change them. It compares them with the
    start of the session, and tells you what changed.

The copies stay when you remove the sandbox.

### sandpit guard accept

Close alerts, and keep the files as they are now.

```text
sandpit guard accept ID|SANDBOX...
```

Accept closes alerts. It changes no file: a hook that Sandpit removed stays
away, and a file that changed stays as it is. To put a hook back, use
"sandpit guard restore ID". With the name of a sandbox, accept closes all open
alerts of the sandbox.

Examples:

```console
$ sandpit guard accept g-1a2b3c4d
$ sandpit guard accept claude-my-app
```

### sandpit guard ls

List the alerts of the guards.

```text
sandpit guard ls [SANDBOX] [flags]
```

Aliases: `list`.

List shows the open alerts, the newest first. Use -a to show also the alerts
that you accepted or restored. Sandpit deletes these after 30 days. SANDBOX
can be the name of a sandbox that you removed.

The column ACTION tells what Sandpit did:

  - removed: it removed a new hook or value.
  - restored: it wrote the earlier hook or value again.
  - lost: it removed a changed hook, and had no copy of the earlier hook.
  - moved: it moved the file away in the Git directory.
  - found: it did not change the file.
  - failed: it could not check the file. Do not run Git there.
  - replaced: you restored an alert, and this is the file that was there.

Options:

| Option | Description |
| --- | --- |
| `-a, --all` | Show also the alerts that you accepted or restored. |

### sandpit guard restore

Put the copies of alerts back.

```text
sandpit guard restore ID...
```

Restore puts a file back from the copy of an alert:

  - a Git hook or a value in the Git config that Sandpit removed. The guards
    then trust it, and protect it against changes.
  - a file such as .vscode/tasks.json, as it was at the start of the session.
    A file that was not there goes.

When another file is in the place, Sandpit keeps it as the copy of a closed
alert. See it with "sandpit guard ls -a".

Look at the change first: a hook from the agent runs on the host.

Examples:

```console
$ sandpit guard show g-1a2b3c4d
$ sandpit guard restore g-1a2b3c4d
```

### sandpit guard rm

Delete alerts and their copies.

```text
sandpit guard rm ID...
```

Aliases: `remove`.

### sandpit guard show

Show alerts with their changes.

```text
sandpit guard show ID...
```

Show prints an alert and its change. For a file that is still there, the
change is the difference from the start of the session. For a hook or a value
that Sandpit removed, it is the removed text. The text comes from the
sandbox, so show writes control characters as escape sequences.

### sandpit history

List, read and restore the conversations of the agents.

```text
sandpit history
```

History shows the conversations of the agents that Sandpit keeps on this
computer.

Before a sandbox stops, and before "sandpit rm -f" removes it, Sandpit
copies the conversations of its agent to the history. So you can read them
and continue them after the sandbox is gone. Sandpit does this for claude,
codex, gemini and copilot. It does not do it for sandboxes with kits.

A conversation can have secrets, for example the content of a file that the
agent read. The history stays on this computer. The settings history.keep,
history.max_size and history.max_age control it.

### sandpit history export

Write a conversation to a file.

```text
sandpit history export ID [flags]
```

Export writes a conversation as Markdown, or with --files the files of the
agent as a tar archive. The archive has the paths of the files in the home
folder of the agent, for example .claude/projects/...

The content comes from a sandbox, so it is untrusted, and it can have
secrets. Read it before you share it. Your own agent on this computer never
reads the history. When you extract the archive in your home folder, your
agent can open the conversation and see its text as earlier messages.

Options:

| Option | Description |
| --- | --- |
| `--files` | Write the files of the agent as a tar archive. |
| `-o, --output STRING` | The file to write (default: stdout); an existing file is an error. |

Examples:

```console
$ sandpit history export 3f9a2c41d0be -o conversation.md
$ sandpit history export 3f9a2c41d0be --files -o conversation.tar
```

### sandpit history ls

List the conversations.

```text
sandpit history ls [flags]
```

Aliases: `list`.

Ls lists the conversations that Sandpit keeps, the last one first.

CONTINUE is "yes" when "sandpit run AGENT --continue" can open the
conversation in a new sandbox. It is "with --prompt" when only "sandpit run
AGENT --prompt TASK --continue" can do it: Claude Code does not open the
conversation of a task in a terminal. It is "no" for a conversation of
another folder in the sandbox.

Options:

| Option | Description |
| --- | --- |
| `--agent STRING` | Only the conversations of this agent. |
| `--sandbox STRING` | Only the conversations of this sandbox (a name or an ID; the sandbox can be removed already). |
| `--workspace STRING` | Only the conversations of this workspace folder, for example . for the current folder. |

Examples:

```console
$ sandpit history ls
$ sandpit history ls --workspace . --agent claude
```

### sandpit history prune

Remove many conversations from the history.

```text
sandpit history prune [flags]
```

Prune removes the conversations that match all the options that you give. It
shows their number and asks first. With --all and no other option, it
removes all conversations.

Sandpit also removes conversations by itself: those that did not change for
history.max_age (30 days), and the oldest ones when the history is larger
than history.max_size (1 GiB).

Options:

| Option | Description |
| --- | --- |
| `--agent STRING` | Only the conversations of this agent. |
| `--all` | Remove all conversations that match the other options. |
| `--dry-run` | Only show the IDs of the conversations. |
| `-f, --force` | Do not ask for a confirmation. |
| `--older-than STRING` | Only the conversations that did not change for this time, for example 7d or 12h. |
| `--sandbox STRING` | Only the conversations of this sandbox (a name or an ID; the sandbox can be removed already). |
| `--workspace STRING` | Only the conversations of this workspace folder, for example . for the current folder. |

Examples:

```console
$ sandpit history prune --older-than 7d
$ sandpit history prune --workspace . --dry-run
$ sandpit history prune --all
```

### sandpit history restore

Copy a conversation to a sandbox.

```text
sandpit history restore ID NAME
```

Restore copies a conversation to the sandbox NAME, so that its agent can
continue it. The sandbox must have the same agent. Restore starts the
sandbox when it is stopped. It never replaces a conversation of the sandbox.

The text of the conversation comes from another sandbox. When that sandbox
read something bad, for example a web page with instructions for the agent,
the text is in the conversation too.

For a new sandbox, "sandpit run AGENT --continue" does this in one step: it
takes the last conversation of the agent in the folder.

Examples:

```console
$ sandpit history restore 3f9a2c41d0be claude-my-app
```

### sandpit history rm

Remove conversations from the history.

```text
sandpit history rm ID...
```

Aliases: `remove`.

Rm removes conversations from the history. It does not change a sandbox. When
the sandbox of a conversation still exists, its next stop copies the
conversation again. To stop the copies, set history.keep: false in
settings.yaml.

### sandpit history show

Show a conversation as Markdown.

```text
sandpit history show ID
```

Show writes a conversation as Markdown: the messages, the calls of the
tools and the start of their results. It works for claude and codex. For
another agent, get the files with "sandpit history export --files".

The start of an ID is enough when only one ID starts with it.

Examples:

```console
$ sandpit history show 3f9a2c41d0be | less
```

### sandpit pr

Open a pull request with the work of a sandbox.

```text
sandpit pr SANDBOX [flags]
```

Pr makes a branch in your repository from the work of a sandbox, shows its
commits and changes, and asks you. After a yes, it pushes the branch with your
Git credentials and opens a pull request with gh. When gh is not installed or
has no login for the host, pr prints the URL of the page for a new pull
request. The sandbox never gets your credentials.

The branch has the commits of the agent, and one more commit with the files
that are not in a commit. In review mode, it has the changes that wait for a
review. Pr does not change your files or the branch that you use.

For the sandbox of a task, the branch has the saved result of the attempt, as
with "sandpit task pick". The result does not have the files that the check
made, or later work in the sandbox. To use the files that the sandbox has now,
give --from sandbox.

The push does not run the hooks of the repository and does not use its
settings for connections, because an agent can change them. It uses your own
Git configuration. Pr never pushes with force. Run pr again after more work of
the agent: the branch moves forward, and an open pull request gets the new
commits.

A program can ask the user itself. With --no-push --json, pr makes the branch
and gives the preview of the pull request in the field pull_request. After a
yes of the user, run pr with --yes and with the values of this preview:
--expect with work.commit, --expect-remote with pull_request.remote.url, and
--expect-target with pull_request.target.url. When one of them is different
now, pr pushes nothing. An agent in direct mode can change the remotes of the
repository.

Options:

| Option | Description |
| --- | --- |
| `--base STRING` | Branch that gets the changes (default: the default branch of the repository). |
| `--body STRING` | Text of the pull request (default: the list of the commits). |
| `--body-file STRING` | File with the text of the pull request; - reads stdin. |
| `--branch STRING` | Name of the branch (default sandpit/<sandbox name>, or the branch of a linked worktree in direct mode). |
| `--committed` | Leave out the files that are not in a commit. |
| `--draft` | Open the pull request as a draft. |
| `--expect STRING` | ID of the commit that the branch must have; with another commit, pr pushes nothing. |
| `--expect-remote STRING` | URL that the remote for the push must have; with another URL, pr pushes nothing. |
| `--expect-target STRING` | URL that the remote for the pull request must have; with another URL, pr pushes nothing. |
| `--from STRING` | For the sandbox of a task: result (the saved result) or sandbox (the files that the sandbox has now) (default: the result when there is one). |
| `--message STRING` | Message for the commit with the files that are not in a commit. |
| `--no-push` | Only make the branch. |
| `--patch` | Show the changes as a patch and not as a list. |
| `--remote STRING` | Git remote for the push (default: remote.pushDefault, then origin). |
| `--title STRING` | Title of the pull request (default: the subject of the first commit). |
| `-y, --yes` | Push and open the pull request without a question. |

Examples:

```console
$ sandpit pr claude-my-app
$ sandpit pr claude-my-app --branch fix-login --title "Fix the login" --draft
$ sandpit pr claude-my-app --no-push
$ sandpit pr claude-my-app --no-push --json
```

## Network

### sandpit approvals

List the connections, SSH signatures, URLs and kits that wait for approval.

```text
sandpit approvals [flags]
```

Approvals lists the requests that wait for an answer. Answer them with
"sandpit approve ID" or "sandpit deny ID". When no request waits, approvals
also tells if the daemon asks about connections at all ("sandpit policy
approvals").

With --follow, approvals shows new requests as they come. In a terminal, it
shows one request at a time, and one key answers it: o allows it once, s
allows it for the sandbox, A allows it always, d denies it, and q stops the
command. With --no-input, or when the output is not a terminal, it reads no
keys and writes one line for each request.

The KIND column tells the type of each request:

  - network: the proxy holds a connection, because no rule matches and
    approvals are on. TARGET is the host and the port.
  - ssh-sign: a sandbox with SSH agent forwarding asks for a signature.
    TARGET is the key and what the signature is for. The guest supplies
    the purpose, so do not trust it fully.
  - browser: a program in the sandbox wants to open a URL in the browser of
    the host, and the URL is not a login URL that the daemon opens with no
    question. TARGET is the URL. The table cuts a long URL, and shows the
    full URL under the table. The URL comes from the sandbox: allow it only
    when you expect it.
  - kit: the kits of a new or recreated sandbox ask for more permissions
    than their grant. TARGET is the name of the kits. Under the table, the
    command shows the kits and each new permission. It also shows the
    optional capabilities that "sandpit approve ID --reject TYPE" can turn
    off. The kits supply the name and the details, so do not trust them
    fully.

With --format json and --follow, each line is one approval object, for the
list and for the new requests and answers. Its state tells a request
(pending) from an answer (allowed, denied or expired).

Options:

| Option | Description |
| --- | --- |
| `-f, --follow` | Show new approval requests as they come. |

### sandpit approve

Allow a connection, an SSH signature, a URL or kits that wait for approval.

```text
sandpit approve ID...|--all [--scope once|sandbox|always] [--reject TYPE]... [flags]
```

Approve answers one or more requests of "sandpit approvals". With --all, it
answers each request that waits now. It shows the requests and asks you
first, because the sandboxes select what they ask for. Use --yes to answer
with no question.

For a connection (kind network), the scope "once" allows this connection
only. "sandbox" also adds an allow rule for the sandbox, and "always" adds a
global allow rule.

For an SSH signature (kind ssh-sign), "once" allows this signature only.
"sandbox" allows all signatures with this key until the sandbox stops. It
adds no rule. The scope "always" is not valid for a signature.

For a URL (kind browser), the daemon opens the URL in the browser of the
host. "once" opens this URL only. "sandbox" also opens the later URLs of
the sandbox to the same host with no question, until the sandbox stops. It
adds no rule. The scope "always" is not valid for a URL.

For kits (kind kit), the scope "once" allows this create only. "always"
also stores a grant for the kits. Then a later create with the same kits
asks again only for new permissions. A new tag of a kit does not change
this. The scope "sandbox" is not valid for kits.

Use --reject to turn off an optional capability of the kits, for example
--reject volume@1. "sandpit approvals" shows the optional capabilities.
Give --reject one time for each capability. --reject is valid for kits
only, with one ID.

Options:

| Option | Description |
| --- | --- |
| `--all` | Answer each request that waits now. |
| `--reject STRING` | Optional capability type of kits to turn off, for example volume@1 (repeatable). |
| `--scope STRING` | Once, sandbox or always. The default is `once`. |
| `-y, --yes` | With --all: allow the requests with no question. |

Examples:

```console
$ sandpit approve a87a1433c4c0
$ sandpit approve a87a1433c4c0 51be0c2f7d10 --scope sandbox
$ sandpit approve --all
```

### sandpit deny

Deny a connection, an SSH signature, a URL or kits that wait for approval.

```text
sandpit deny ID...|--all [flags]
```

Deny answers one or more requests of "sandpit approvals". With --all, it
denies each request that waits now.

For a connection, deny blocks this connection only, and adds no rule. A
later connection to the same host asks again. To block a host for longer,
add a deny rule with sandpit policy deny.

For an SSH signature, deny refuses this signature only. The next signature
with the key asks again.

For a URL, deny refuses to open this URL only. The next URL asks again.

For kits, deny stops this create only. The next create with the same kits
asks again.

Options:

| Option | Description |
| --- | --- |
| `--all` | Answer each request that waits now. |

Examples:

```console
$ sandpit deny a87a1433c4c0
$ sandpit deny --all
```

### sandpit policy

Manage the network policy.

```text
sandpit policy
```

Policy manages the network policy of the sandboxes. The preset gives the
default. Rules allow or deny hosts, ports, IP ranges, HTTP methods and paths.
A deny rule always wins. Rules are global unless --sandbox sets a scope.

Host patterns: example.com, example.com:443, *.example.com (one level),
**.example.com (any depth), 10.1.2.3:22, 192.168.50.0/24:5432,
host.sandpit.internal:8080.

A group is a named list of the hosts of a common tool, for example
playwright. "sandpit policy groups" lists the groups.

### sandpit policy allow

Allow hosts, a group of hosts or one repository on GitHub.

```text
sandpit policy allow network|http HOST... | allow group NAME... | allow github-repo OWNER/NAME|origin [flags]
```

Adds a rule. A network rule matches hosts and ports. An http rule matches
HTTP methods and paths of the hosts; an http allow rule narrows a network
allow rule, and the proxy decrypts TLS for these hosts. Separate the hosts
with spaces or commas.

You can give a URL in place of a host. The rule then has the host and the
port of the URL. The path of the URL is the path of an http rule. A path that
ends with / is for all paths below it.

A group rule allows the hosts of common tools, for example playwright or
rust. "sandpit policy groups" lists the groups and their hosts.

With github-repo, the sandbox can use one repository on GitHub and no other
one: Git over HTTPS, the REST API of the repository, its files and its
releases. The command adds normal rules, which "sandpit policy ls" shows. With
--read-only, the sandbox can clone and read the repository, and it cannot
push. The word origin means the Git remote of the current folder. GraphQL
stays closed. "One repository on GitHub" in docs/network-policy.md tells what
stays open.

Options:

| Option | Description |
| --- | --- |
| `--method STRING` | HTTP method, for http rules (repeatable). |
| `--path STRING` | HTTP path pattern, for http rules; * is one segment, ** is any depth (repeatable). |
| `--read-only` | For github-repo: let the sandbox read the repository, and not push. |
| `--sandbox STRING` | Scope of the rule: one sandbox (default: global). |

Examples:

```console
$ sandpit policy allow network api.stripe.com --sandbox claude-my-app
$ sandpit policy allow network 10.1.2.3:22,192.168.50.0/24:5432
$ sandpit policy allow http api.github.com --method GET --path '/repos/**'
$ sandpit policy allow group playwright --sandbox claude-my-app
$ sandpit policy allow github-repo octo-org/octo-app --sandbox claude-my-app
$ sandpit policy allow github-repo origin --read-only --sandbox claude-my-app
```

### sandpit policy approvals

Turn the approvals of connections on or off.

```text
sandpit policy approvals [on|off] [--timeout TIME] [flags]
```

Approvals tells if the daemon asks you about a connection that no rule
matches. With "on" or "off", it turns this on or off, at once and for all
sandboxes.

When approvals are on, such a connection waits for your answer. When the
time of --timeout ends, the daemon denies the connection. Answer the
requests with "sandpit approvals --follow", in "sandpit tui" or in the
desktop app.

The command changes the settings approvals.enabled and approvals.timeout.
It also works for the daemon of another host (--host). It does not change
the approvals of SSH signatures, URLs and kits: these are always on.

Options:

| Option | Description |
| --- | --- |
| `--timeout STRING` | How long a connection waits for your answer, from 1s to 24h, for example 2m (default: no change). |

Examples:

```console
$ sandpit policy approvals
$ sandpit policy approvals on --timeout 2m
$ sandpit policy approvals off
```

### sandpit policy check

Show the decision for a destination and the rule that makes it.

```text
sandpit policy check URL|HOST[:PORT] [flags]
```

Options:

| Option | Description |
| --- | --- |
| `--method STRING` | HTTP method. |
| `--path STRING` | HTTP path. |
| `--sandbox STRING` | Check for this sandbox (default: global rules only). |

Examples:

```console
$ sandpit policy check https://api.github.com/user --method POST
$ sandpit policy check registry.npmjs.org:443 --sandbox claude-my-app
```

### sandpit policy connections

List the open network connections.

```text
sandpit policy connections [flags]
```

Aliases: `conns`.

Connections lists the network connections that are open now, oldest first,
with the time since the start and the bytes until now. SENT is the data from
the sandbox, and RECEIVED is the data to the sandbox.

The policy log (sandpit policy log) shows an allowed connection only after its
end. Use this command to find a connection that runs for a long time, for
example a WebSocket, a download or the answer of a model.

For a TLS connection that the gateway decrypts, the list has the connection
and each request that runs in it. A request has its method and its path in
DETAILS.

Options:

| Option | Description |
| --- | --- |
| `--sandbox STRING` | Show only the connections of this sandbox. |

Examples:

```console
$ sandpit policy connections
$ sandpit policy connections --sandbox claude-my-app --format json
```

### sandpit policy deny

Deny hosts with a policy rule.

```text
sandpit policy deny network|http HOST... [flags]
```

Adds a rule. A network rule matches hosts and ports. An http rule matches
HTTP methods and paths of the hosts; an http allow rule narrows a network
allow rule, and the proxy decrypts TLS for these hosts. Separate the hosts
with spaces or commas.

You can give a URL in place of a host. The rule then has the host and the
port of the URL. The path of the URL is the path of an http rule. A path that
ends with / is for all paths below it.

Options:

| Option | Description |
| --- | --- |
| `--method STRING` | HTTP method, for http rules (repeatable). |
| `--path STRING` | HTTP path pattern, for http rules; * is one segment, ** is any depth (repeatable). |
| `--sandbox STRING` | Scope of the rule: one sandbox (default: global). |

Examples:

```console
$ sandpit policy deny network api.stripe.com --sandbox claude-my-app
$ sandpit policy deny network 10.1.2.3:22,192.168.50.0/24:5432
$ sandpit policy deny http api.github.com --method GET --path '/repos/**'
```

### sandpit policy groups

List the groups of hosts of common tools.

```text
sandpit policy groups [NAME...]
```

Groups lists the groups of hosts that a group rule can allow, with their
hosts. With one or more names, it lists only these groups, with the web page
that names the hosts. A host with no port has the port 443.

To allow a group, use "sandpit policy allow group NAME".

Examples:

```console
$ sandpit policy groups
$ sandpit policy groups playwright
$ sandpit policy allow group playwright --sandbox claude-my-app
```

### sandpit policy init

Set the policy preset.

```text
sandpit policy init [--preset allow-all|balanced|deny-all] [flags]
```

Options:

| Option | Description |
| --- | --- |
| `--preset STRING` | Preset: allow-all, balanced or deny-all. |

### sandpit policy log

Show network decisions.

```text
sandpit policy log [flags]
```

Log shows the network decision records, newest last. With --follow, it
waits for new records. With --format json, each record is one JSON object;
--follow writes one object on each line. TIME has the date when the record is
of another day.

With --summary, log counts the records with the same sandbox, decision,
destination and rule, and gives the commands that allow the denied
destinations. It reads the newest 10000 records, unless --limit gives another
number.

When a sandbox makes the same denied connection again and again, the log has
the first 10 records of each minute, and then one summary record with the
number of the others. A sandbox that makes very many records gets a summary
record with the host * for more than one host. COUNT has these numbers. To see
only the records with the host *, use --dest '*'.

With --limit 0, log shows no records of the history. Use it with --follow to
see only new records. An allowed connection gets its record after its end.

A record of a request to the MCP gateway has the MCP server and the tool in
TOOL, as SCOPE/NAME:TOOL. DETAILS has the MCP method, for example
tools/call. The tool names come from the MCP servers, so log shows them as
escaped text.

With --format ocsf, each record is one OCSF 1.10.0 record on one line, for a
SIEM. The records are the same as GET /v1/policy/log/ocsf gives. See
docs/network-policy.md for the mapping.

Options:

| Option | Description |
| --- | --- |
| `--decision STRING` | Show only allow or deny records. |
| `--dest STRING` | Show only the records of this host pattern, IP address or range, for example '*.example.com' or example.com:443. |
| `-f, --follow` | Wait for new records. |
| `--format STRING` | Output format: table, json or ocsf. The default is `table`. |
| `--limit N` | The most records of the history to show (0: none). The default is `100`. |
| `--rule STRING` | Show only the records of this rule ID, for example preset:default-deny. |
| `--sandbox STRING` | Show only the records of this sandbox. |
| `--since STRING` | Show records after this time (2026-11-28T10:00:00Z) or duration (10m, 2d). |
| `--summary` | Count the records for each destination and rule. |
| `--wide` | Also show the IP address, the bytes and the duration. |

Examples:

```console
$ sandpit policy log --sandbox claude-my-app --decision deny
$ sandpit policy log --summary --decision deny --since 1d
$ sandpit policy log --dest '*.example.com' --wide
$ sandpit policy log --follow --limit 0
$ sandpit policy log --format ocsf --limit 100000 > decisions.ocsf.jsonl
```

### sandpit policy ls

List the policy rules.

```text
sandpit policy ls [flags]
```

Options:

| Option | Description |
| --- | --- |
| `--preset-rules` | Also show the rules of the preset. |
| `--sandbox STRING` | Show the rules that apply to this sandbox. |

### sandpit policy org

Show, check and sign the organisation policy.

```text
sandpit policy org
```

Org works with the organisation policy: a policy bundle that an administrator
signs and puts in a system folder. Local rules and settings cannot widen it.

Show and reload ask the daemon. Verify, keygen and sign work on files, so an
administrator can use them on a computer with no daemon. See
docs/org-policy.md.

### sandpit policy org keygen

Make a key pair to sign the organisation policy.

```text
sandpit policy org keygen [--public-key FILE] [--secret-key FILE] [flags]
```

Keygen makes a minisign key pair to sign the organisation policy. It writes the
public key file with mode 0644 and the secret key file with mode 0600. On
Windows, only you and the system can open the secret key file. Keygen does
not write over a file.

Keygen encrypts the secret key with a password. It asks for the password
two times, with no echo, or it reads it from --password-file. The
encryption needs about 1 GiB of memory for some seconds. --no-password
writes a secret key that is not encrypted.

Put the public key file in the keys folder of the bundle. Keep the secret
key file in a safe place, for example on a computer with no network. The
minisign tool can use the same key files.

Options:

| Option | Description |
| --- | --- |
| `--no-password` | Do not encrypt the secret key. |
| `--password-file STRING` | Read the password of the secret key from this file of one line, or from a pipe. |
| `--public-key STRING` | The public key file to write (name ends with .pub). The default is `org-policy.pub`. |
| `--secret-key STRING` | The secret key file to write (mode 0600). The default is `org-policy.key`. |

Examples:

```console
$ sandpit policy org keygen
$ sandpit policy org keygen --secret-key ~/keys/acme.key --public-key acme.pub
```

### sandpit policy org reload

Make the daemon read the organisation policy again.

```text
sandpit policy org reload
```

Reload makes the daemon read and check the organisation policy bundle now,
and prints the new state. The daemon also reads the bundle when a file
changes, every 30 seconds and on SIGHUP. Reload needs the admin scope.

The exit code is 1 when the new bundle is not valid or expired.

### sandpit policy org show

Show the organisation policy that the daemon applies.

```text
sandpit policy org show
```

Show prints the state of the organisation policy, its locked rules and the
limits that it puts on your settings.

The state is none (no organisation policy), active, invalid or expired.
With invalid or expired, the daemon fails closed: it refuses new sandboxes
and denies all network traffic of the running sandboxes.

Examples:

```console
$ sandpit policy org show
$ sandpit --format json policy org show
```

### sandpit policy org sign

Sign an organisation policy document.

```text
sandpit policy org sign POLICY [--secret-key FILE] [--output FILE] [flags]
```

Sign checks the policy document POLICY and signs it with the secret key of
keygen or of the minisign tool. It writes the signature to POLICY.minisig,
or to --output. It writes over an old signature.

For an encrypted secret key, sign asks for the password with no echo, or it
reads it from --password-file. Sign never prints the key or the password.

In the bundle folder, the document is org-policy.yaml and the signature is
org-policy.yaml.minisig. Replace the document first and the signature last.

Options:

| Option | Description |
| --- | --- |
| `-o, --output STRING` | The signature file to write (default: POLICY.minisig). |
| `--password-file STRING` | Read the password of the secret key from this file of one line, or from a pipe. |
| `--secret-key STRING` | The secret key file. The default is `org-policy.key`. |

Examples:

```console
$ sandpit policy org sign org-policy.yaml --secret-key ~/keys/acme.key
$ sandpit policy org sign org-policy.yaml --password-file /run/secrets/org-key-password
```

### sandpit policy org verify

Check an organisation policy bundle.

```text
sandpit policy org verify [DIR] [flags]
```

Verify checks the bundle in the folder DIR, as the daemon does: the files, the
signature with the keys in DIR/keys, the trusted comment, the document and
the dates. The default folder is the organisation policy folder of this
system.

The daemon reads only a folder that belongs to an administrator. Verify does
the same owner check. To check a bundle before you deploy it, use
--no-owner-check.

Verify does not compare the serial with an earlier bundle. The daemon refuses
a bundle with a lower serial than the last valid bundle.

The exit code is 0 for a valid bundle, and for no bundle in the default
folder. It is 1 for a bundle that is not valid or expired, and for a folder
DIR with no bundle.

Options:

| Option | Description |
| --- | --- |
| `--no-owner-check` | Do not check the owner and the mode of the files (for a bundle before you deploy it). |

Examples:

```console
$ sandpit policy org verify
$ sandpit policy org verify --no-owner-check ./bundle
```

### sandpit policy reset

Remove all user rules and set the balanced preset.

```text
sandpit policy reset [flags]
```

Reset removes all user, approval and env rules, global and for each sandbox,
and sets the balanced preset. When the organisation policy sets a preset, or
allows only presets narrower than balanced, reset sets that preset.

Options:

| Option | Description |
| --- | --- |
| `-f, --force` | Do not ask for a confirmation. |

### sandpit policy rm

Remove policy rules.

```text
sandpit policy rm ID... | rm --sandbox NAME [flags]
```

Rm removes your rules and approval rules by ID. With --sandbox and no ID, it
removes all user rules of that sandbox. Rm cannot remove a preset rule or an
agent rule: add a deny rule to block its hosts.

Options:

| Option | Description |
| --- | --- |
| `-f, --force` | Do not ask for a confirmation. |
| `--sandbox STRING` | Scope: one sandbox. |

### sandpit port

Publish and forward the ports of a sandbox.

```text
sandpit port
```

Aliases: `ports`.

Port publishes TCP ports of a sandbox on the host. A program on the host
connects to the host port. The daemon forwards the connection to the guest
port on the loopback address of the guest.

A published port listens on 127.0.0.1, unless you give another host address.
The daemon keeps the published ports of a sandbox. When the sandbox stops,
the daemon closes the host ports. When the sandbox starts, the daemon opens
them again.

"port forward" opens a port on this computer in place of the host of the
daemon, and only while the command runs.

### sandpit port forward

Forward ports of this computer to a sandbox while the command runs.

```text
sandpit port forward NAME [[LOCAL_IP:]LOCAL_PORT:]PORT...
```

Forward opens ports on this computer and forwards each connection to a TCP
port of the sandbox NAME. It uses the connection to the daemon, so it works
with a remote host (--host) and needs no published port. Press Ctrl-C to stop.

With only PORT, the local port has the same number. LOCAL_PORT and PORT can
be ranges with the same number of ports. The default LOCAL_IP is 127.0.0.1. LOCAL_IP must be a loopback address, so that other computers cannot
connect.

You can start the command before the server in the sandbox. Until the server
listens, the command closes each connection and tells why.

A token of the daemon needs the scope run. The daemon permits 128 connections
to each sandbox at the same time. With an ssh:// host, each connection is one
ssh process, and the command runs at most 32 at the same time.

Examples:

```console
$ sandpit port forward claude-my-app 3000
$ sandpit port forward claude-my-app 8080:3000 5432
$ sandpit --host build port forward claude-my-app 3000
```

### sandpit port ls

List the published ports and the ports that programs listen on.

```text
sandpit port ls [NAME]
```

Aliases: `list`.

Ls shows the published ports of the sandbox NAME. With no NAME, ls shows the
published ports of all sandboxes.

The state is listening when the host port is open, and stopped when the
sandbox does not run. The state is failed when the daemon cannot open the
host port. The error column then tells why.

Ls also shows the TCP ports that programs in a running sandbox listen on and
that are not published. They have no host address, and their state is
"listening, not published". To publish such a port, use sandpit port publish
NAME GUEST_PORT. When the setting ports.auto_publish is on, the daemon
publishes these ports itself, and their state is "listening,
auto-published". The program column shows the name that the sandbox gives.

Use -q to show only the host addresses of the published ports. The JSON
output also has only the published ports.

Examples:

```console
$ sandpit port ls claude-my-app
$ sandpit port ls --format json
```

### sandpit port publish

Publish guest ports on the host.

```text
sandpit port publish NAME [[HOST_IP:]HOST_PORT:]GUEST_PORT[/tcp]...
```

Publish forwards a host port to a guest port of the sandbox NAME. The default
HOST_IP is 127.0.0.1, so only programs on this host can connect. Put an IPv6
address in brackets, for example [::1]:8080:3000. HOST_IP is an IP address,
or localhost for 127.0.0.1.

With GUEST_PORT alone, the daemon selects a free host port. It uses the
number of the guest port when that port is free. The sandbox keeps the host
port when it starts again. With a HOST_IP, give 0 as the host port, for
example 0.0.0.0:0:3000.

HOST_PORT and GUEST_PORT can be ranges with the same number of ports, for
example 8000-8010:3000-3010.

An address that is not a loopback address, for example 0.0.0.0, lets other
computers connect to the port. Publish then shows a warning.

When the sandbox runs, the daemon opens the host port at once. When the
sandbox is stopped, the daemon opens the host port at the next start. A host
port belongs to one sandbox only. Sandpit publishes TCP ports only.

Publish shows each port as HOST_IP:HOST_PORT -> GUEST_PORT/tcp. Use -q to
show only the host addresses.

On a remote host (--host), the port opens on the server, not on this
computer. The default HOST_IP 127.0.0.1 is then the loopback address of the
server. To open a port on this computer, use "sandpit port forward".

Examples:

```console
$ sandpit port publish claude-my-app 3000
$ sandpit port publish claude-my-app 8080:3000
$ sandpit port publish claude-my-app 5173:5173 [::1]:5173:5173
$ sandpit port publish claude-my-app 0.0.0.0:8080:3000
```

### sandpit port rm

Remove published ports.

```text
sandpit port rm NAME [HOST_IP:]HOST_PORT[:GUEST_PORT]...
```

Aliases: `remove`.

Rm removes published ports of the sandbox NAME. The daemon closes the host
ports and their open connections. With only HOST_PORT, rm removes the port
on all host addresses. Give HOST_IP to remove the port on one host address,
for example 127.0.0.1:8080 or [::1]:8080.

The spec of port publish is also correct, for example 8080:3000. Rm then
removes the port only when it forwards to that guest port.

Rm shows each port that it removed. Use -q to show only the host addresses.

Examples:

```console
$ sandpit port rm claude-my-app 8080
$ sandpit port rm claude-my-app [::1]:5173
```

## Credentials

### sandpit secret

Manage credentials.

```text
sandpit secret
```

Secret manages the credentials of the sandboxes. The daemon keeps each
secret in the OS keychain. On a host with no keychain, for example a server,
it uses a file: sandpit doctor tells if this file is encrypted. The proxy
writes the secret into the requests to the bound hosts. A sandbox sees only a
placeholder. No command shows a secret value.

For a service with an OAuth login, for example a Claude or ChatGPT
subscription or a Google account, "sandpit secret login" runs the login on
the host. The tokens stay on the host.

A secret can also get its value from a credential helper: a program on the
host that reads a password manager or a secret manager. The value stays in
that manager. Set such a secret with "sandpit secret set NAME --helper
HELPER --key KEY". List the helpers with "sandpit secret helpers ls".

A secret is for all sandboxes (the global scope), for one sandbox
(--sandbox), or for an account (--account). An account has another secret
for a service, for example a key for your work. Only the sandboxes that you
make with --account use it.

### sandpit secret helpers

List the credential helpers and their keys.

```text
sandpit secret helpers
```

Helpers lists the credential helpers of the daemon and their keys. A
credential helper is a program on the host of the daemon. It gives the
values of secrets from a password manager or a secret manager, so the
values do not go in the secret store of Sandpit.

The program of the helper HELPER is sandpit-credential-HELPER. The daemon
looks for it in the folders of the setting credential_helpers.dirs, and
then in the folder of the daemon program. The program and its folder must
belong to the user of the daemon or to root. Other users must not be able
to change them.

To give a secret its value from a helper, run "sandpit secret set NAME
--helper HELPER --key KEY".

### sandpit secret helpers keys

List the keys of a credential helper.

```text
sandpit secret helpers keys HELPER
```

Keys runs the credential helper HELPER with the verb list on the host of the
daemon, and shows the keys that it gives. A key is the name of a value in
the helper, for "sandpit secret set NAME --helper HELPER --key KEY". Keys
shows no values. Not all helpers can list their keys.

The names of the keys can tell what the secrets are, so keys needs the
admin scope.

Examples:

```console
$ sandpit secret helpers keys pass
$ sandpit secret helpers keys vault -q
```

### sandpit secret helpers ls

List the credential helpers of the daemon.

```text
sandpit secret helpers ls
```

Aliases: `list`.

Ls lists the credential helpers that the daemon finds and that the
organisation policy allows. The daemon runs each helper with the verb
version. The VERSION column shows "-" when the helper gives no version,
when the verb fails, or when the daemon does not run the program because it
is not safe. For a program that is not safe, the PROBLEM column tells why.
When the verb fails, the daemon log tells why.

### sandpit secret import

Find the API keys on this computer and copy them into the secret store.

```text
sandpit secret import [SERVICE...] [--env-file FILE]... [--all] [--dry-run] [--force] [--sandbox NAME | --account NAME] [flags]
```

Import looks for the keys of the built-in services on this computer, and
copies the keys that you select into the secret store:

  - the variables of the services in each .env file that you give with
    --env-file,
  - the variables of the services in this shell, for example
    ANTHROPIC_API_KEY (see: sandpit services),
  - the API keys that Codex and OpenCode keep in their files,
  - the token of the GitHub CLI (gh). Import uses it for the service
    github, and for copilot when you give that name.

The first key that import finds for a service counts. Import never looks for
.env files by itself. Give only a file that you trust: an agent can change a
.env file in its workspace, and a key of another person in it sends your
requests to the account of that person.

In a terminal, import asks for each key. With the name of a service, import
copies the key of that service and does not ask. With --all, import copies
each key that it finds, also the GitHub token, and does not ask. A secret
that is set already stays, unless you agree to replace it or give --force. Import
never replaces a secret that gets its value from a credential helper.

Import never shows a value or a part of it. --dry-run shows only the names
and the places, and changes nothing.

Import does not copy an account login of an agent, for example a Claude or
ChatGPT subscription. The agent on this computer and the sandboxes would
share one login, and one of them would lose it. Import shows the command of
the login in its place: sandpit secret login SERVICE.

The organisation policy can turn import off (secrets.import_env: off).

Options:

| Option | Description |
| --- | --- |
| `--account STRING` | Scope: an account, for the sandboxes that you make with --account NAME. |
| `--all` | Import each key that import finds, and ask nothing. |
| `--dry-run` | Show what import finds, and change nothing. |
| `--env-file STRING` | Look in the .env file FILE first (repeatable). |
| `-f, --force` | Replace the secrets that are set already. |
| `--sandbox STRING` | Scope: one sandbox (default: global). |

Examples:

```console
$ sandpit secret import
$ sandpit secret import --dry-run
$ sandpit secret import anthropic openai
$ sandpit secret import --all
$ sandpit secret import --env-file ~/work/.env --account work --all
```

### sandpit secret import-env

Copy an environment variable of this shell into the secret store.

```text
sandpit secret import-env VAR [--service SERVICE] [--sandbox NAME | --account NAME] [flags]
```

Import-env reads the variable VAR from the environment of this command, one
time, and stores it as the secret of a service. The daemon never reads the
shell environment by itself. The default service is the service that uses
VAR, for example anthropic for ANTHROPIC_API_KEY. To find all keys of this
computer, use "sandpit secret import".

For aws, give AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY or AWS_SESSION_TOKEN.
Import-env then reads all three variables and stores them as one AWS key.
AWS_SESSION_TOKEN is optional.

To find and import many secrets at a time, use "sandpit secret import".

The organisation policy can turn import-env off (secrets.import_env: off).

Options:

| Option | Description |
| --- | --- |
| `--account STRING` | Scope: an account, for the sandboxes that you make with --account NAME. |
| `--sandbox STRING` | Scope: one sandbox (default: global). |
| `--service STRING` | The service of the secret (default: the service that uses VAR). |

Examples:

```console
$ sandpit secret import-env ANTHROPIC_API_KEY
$ sandpit secret import-env MY_TOKEN --service github
$ sandpit secret import-env AWS_ACCESS_KEY_ID
```

### sandpit secret login

Log in to a service with OAuth on the host.

```text
sandpit secret login SERVICE [--sandbox NAME | --account NAME] [--method browser|manual|device] [--no-browser] [--timeout 10m] [flags]
```

Login runs an OAuth login of a service on the host, for example with your
Claude or ChatGPT subscription or your Google account. The daemon keeps the
tokens in the secret store. A sandbox gets only placeholder tokens. The
daemon refreshes the tokens on the host. The LOGIN column of "sandpit
services" shows the services that have a login, and their methods.

Gemini CLI works with a login of google only when the account has a Gemini
Code Assist Standard or Enterprise licence. With another account, set a paid
API key: sandpit secret set google.

The methods are:

  - browser: login opens the page of the provider in a browser on this
    computer. After the sign-in, the page sends the browser to a loopback
    address of the daemon.
  - manual: you open the page of the provider, and after the sign-in the
    page shows a code. Login asks for the code with no echo. When stdin is
    not a terminal, login reads the code from the first line of stdin.
  - device: you open a page of the provider on any computer, and type the
    code that login shows.

The default method is browser. In an SSH session, and on Linux with no
DISPLAY and no WAYLAND_DISPLAY, the default is the manual or the device
method of the service, because these methods need no browser on this
computer. With --no-browser, login shows the URL and does not open it.

On a remote host (--host), the browser method does not work, and the
default is the manual or the device method. The tokens stay on the server.

The scope is global, one sandbox with --sandbox, or an account with
--account. A login replaces the secret of the service in that scope, also an
API key. Running sandboxes that use the login get its agent files at once.
Login names the sandboxes where you must start the agent again. Other
sandboxes get the files at their next start.

Login waits until the login is complete, at most for the time of
--timeout. With --timeout 0, only the time limit of the daemon applies.
Ctrl-C cancels the login. With --format json, login writes the operation
of the login as one JSON line when the login starts, and again when the
login is complete.

Options:

| Option | Description |
| --- | --- |
| `--account STRING` | Scope: an account, for the sandboxes that you make with --account NAME. |
| `--method STRING` | The method: browser, manual or device (default: browser, or the method that needs no browser on this computer). |
| `--no-browser` | Show the URL, and do not open a browser. |
| `--sandbox STRING` | Scope: one sandbox (default: global). |
| `--timeout DURATION` | The longest time to wait for the login; 0 means the time limit of the daemon. The default is `10m0s`. |

Examples:

```console
$ sandpit secret login anthropic
$ sandpit secret login openai --method device
$ sandpit secret login anthropic --sandbox claude-my-app --method manual
$ sandpit secret login google --method manual
```

### sandpit secret ls

List secret names and scopes (never values).

```text
sandpit secret ls
```

Aliases: `list`.

Ls lists the secrets: the names, the scopes, the kinds, the guest variables
and the hosts, never the values. The KIND column shows service, custom, or
oauth for the OAuth login of a service (sandpit secret login).

For an OAuth login, the EXPIRES column tells when the access token expires.
The daemon refreshes the token on the host when a sandbox uses it, so an
expired token is not an error. "login needed" tells that the refresh
failed: log in again with "sandpit secret login".

For a secret that gets its value from a credential helper, the STORE
column shows helper:HELPER. Ls does not run the helper.

The STATE column shows what the daemon knows about the value since its
start:

  - ok: the server of the service accepted the value in a check, or the
    credential helper gave the value.
  - refused: a server refused the value with HTTP 401 or 403.
  - helper failed: the credential helper did not give the value.
  - login needed: the refresh of the OAuth login failed.
  - "-": the daemon does not know.

For each secret that does not work, ls tells on stderr what to do. To check a
secret now, use "sandpit secret verify".

### sandpit secret rm

Remove secrets.

```text
sandpit secret rm NAME... [--sandbox NAME | --account NAME] [flags]
```

Aliases: `remove`.

Rm removes the secrets of services and custom secrets from the store. For a
custom secret, rm also removes the definition: the host and the variables.

For an OAuth login, rm removes the tokens from the host. For openai, the
daemon also tells the provider to revoke the tokens. The daemon tries this
for at most 15 seconds, and removes the tokens also when it fails.

For a secret that gets its value from a credential helper, rm removes the
link to the helper. The value stays in the password manager or the secret
manager of the helper.

Options:

| Option | Description |
| --- | --- |
| `--account STRING` | Scope: an account, for the sandboxes that you make with --account NAME. |
| `--sandbox STRING` | Scope: one sandbox (default: global). |

### sandpit secret services

List the built-in credential services.

```text
sandpit secret services
```

Services lists the built-in credential services of the daemon.

The SET column shows the scopes that have a secret for the service: global,
the name of a sandbox, or the name of an account. It shows "not available"
for a service that this daemon does not support. A later version of Sandpit
can support it.

The VARIABLES column shows the guest variables that get the placeholder of
the secret. The HOSTS column shows the hosts that get the real value. The
INJECTION column shows how the gateway writes the value into a request.

The LOGIN column shows the methods of the OAuth login of a service, for
"sandpit secret login". A service with no methods takes only an API key or
a token.

### sandpit secret set

Set the secret of a service.

```text
sandpit secret set SERVICE [--sandbox NAME | --account NAME] [--verify] [--value-stdin | --from-file FILE | --oauth | --helper HELPER --key KEY [--cache D]] [flags]
```

Set stores the secret of a built-in service, for example anthropic, in the
keychain. In a terminal, set asks for the value with no echo. Else it reads
the value from stdin. With --from-file FILE, set reads the value from a
file on this computer. The command line never holds the value, so the value
is not in the shell history or the process list. On a remote host
(--host), the CLI reads the value here and sends it to the daemon on the
server.

The scope is global, or one sandbox with --sandbox. A sandbox secret wins
over a global secret. List the services with "sandpit services".

With --account NAME, the secret is for the account NAME. Only a sandbox that
you make with "sandpit run --account NAME" uses it. This sandbox does not
use the global secret of the service.

A running sandbox gets a new secret at once. A process that runs keeps its
variables, so set names the sandboxes where you must start the agent again.

Set warns when the value does not look like a value of the service. With
--verify, the daemon then asks the server of the service if it accepts the
value. Set returns exit code 1 when the server refuses it. The secret stays
set. Set also warns when the host has no keychain and cannot encrypt the
secret file of the daemon.

The value of aws is an AWS key. In a terminal, set asks for the access key
ID, the secret access key and an optional session token. On stdin, set
reads the key as JSON in the credential_process format of the AWS CLI.

For a custom secret that exists, set changes only the value. The host and
the variables stay the same. To make a custom secret, use
"sandpit secret set-custom".

For another name that a kit credential uses, set stores a kit secret. A
kit secret has no host and no guest variable. Only the kit credential with
this name sends the value. In the global scope, the kit credential can be
in a sandbox or in a kit on the host.

With --oauth, set takes no value. It runs an OAuth login on the host with
the default method, as "sandpit secret login SERVICE" does. For the other
options of a login, use "sandpit secret login".

With --helper, set takes no value. The secret gets its value from the
credential helper HELPER, with the key KEY. The daemon runs the program
sandpit-credential-HELPER on the host when a sandbox needs the value. The
daemon removes the value that its store has for the secret. The daemon
keeps the value of the helper in memory for the time of --cache. The
default is the setting credential_helpers.cache_ttl (5 minutes). The time
is 0, or from 10s to 24h. Set runs the helper one time. When the helper
fails, set shows its error and returns exit code 1, and the secret stays
set. --helper also works for a custom secret that exists. List the helpers
with "sandpit secret helpers ls", and the keys of a helper with "sandpit
secret helpers keys HELPER".

Options:

| Option | Description |
| --- | --- |
| `--account STRING` | Scope: an account, for the sandboxes that you make with --account NAME. |
| `--cache DURATION` | How long the daemon keeps the value of the helper in memory: 0, or 10s to 24h (default: the setting credential_helpers.cache_ttl). |
| `--from-file STRING` | Read the value from FILE on this computer. |
| `--helper STRING` | Get the value from the credential helper HELPER (see: sandpit secret helpers ls). |
| `--key STRING` | The key of the value in the helper (with --helper). |
| `--oauth` | Run an OAuth login on the host in place of a value (see: sandpit secret login). |
| `--sandbox STRING` | Scope: one sandbox (default: global). |
| `--value-stdin` | Read the value from stdin. |
| `--verify` | Ask the service if it accepts the value. |

Examples:

```console
$ sandpit secret set anthropic
$ sandpit secret set github --sandbox claude-my-app
$ sandpit secret set github --account work --verify
$ sandpit secret set openai --oauth
$ pass show openai | sandpit secret set openai --value-stdin
$ sandpit secret set github --from-file ~/.config/tokens/github
$ sandpit secret set github --helper pass --key tokens/github --cache 1h
$ aws configure export-credentials --format process | sandpit secret set aws --value-stdin
```

### sandpit secret set-custom

Set a custom secret for one or more hosts.

```text
sandpit secret set-custom NAME --host HOST [--host HOST]... [--in header,query,body] [--env VAR]... [--prefix P] [--sandbox NAME] [--allow] [--value-stdin | --from-file FILE | --keep-value | --helper HELPER --key KEY [--cache D]] [flags]
```

Set-custom stores a secret of your own for one or more hosts, for example the
API key of a service that is not built in. In a terminal, set-custom asks for
the value with no echo. Else it reads the value from stdin. With --from-file
FILE, set-custom reads the value from a file on this computer. The command
line never holds the value.

A sandbox gets a placeholder in each variable of --env. With no --env, the
variable is NAME in upper case, with "_" for each "-" and ".". The
placeholder is the prefix and 32 random characters. The default prefix is
sandpit-cs-. Give --prefix when a tool checks the start of the key.

The gateway replaces the placeholder with the value only in HTTPS requests
to the hosts of --host, and only in the header values. When the service needs
the value in the query of the URL or in the body, give the places with --in,
for example --in header,body. An agent that can write the value into a body
can also write it into a text that it reads again, for example a comment or a
file on the same service. So give only the places that the service needs. The
gateway does not change the URL path. The placeholder in another place, and
the placeholder or the value in a request to another host, stops the request.

HOST is a host name or an IP address, with an optional :PORT. Give --host
again for each host, 32 at most. "*.example.com" is for the names with one
more label, and "**.example.com" is for all names below example.com. The
domain must belong to one owner: "*.com" and "*.github.io" are not valid. Give
the exact names when you know them. Put a wildcard in quotes, because the
shell also uses the character.

The value must have at least 8 bytes. The scope is global, or one sandbox with
--sandbox. Set-custom warns when a variable is also a variable of a built-in
service, and when the network policy does not allow a host. With --allow,
set-custom adds an allow rule for these hosts, in the same scope.

A running sandbox gets the placeholder at once. A process that runs keeps
its variables, so start the agent again: set-custom names the sandboxes. A
stopped sandbox gets the placeholder at its next start. A new value or a new
host has an effect at once. Run set-custom again to replace the definition.
With --keep-value, set-custom asks for no value: it changes only the parts of
the definition that you give, and keeps the value and the other parts. To
change only the value, run "sandpit secret set NAME".

With --helper, set-custom takes no value. The new custom secret gets its
value from the credential helper HELPER, with the key KEY, as with
"sandpit secret set NAME --helper". NAME must be new in the scope. To change
the helper of a custom secret that exists, run "sandpit secret set NAME
--helper HELPER --key KEY".

Options:

| Option | Description |
| --- | --- |
| `--allow` | Allow the hosts in the network policy, in the same scope. |
| `--cache DURATION` | How long the daemon keeps the value of the helper in memory: 0, or 10s to 24h (default: the setting credential_helpers.cache_ttl). |
| `--env STRING` | A guest variable that gets the placeholder; repeat it, or give names with commas (default: NAME in upper case). |
| `--from-file STRING` | Read the value from FILE on this computer. |
| `--helper STRING` | Get the value from the credential helper HELPER (see: sandpit secret helpers ls). |
| `--host STRING` | A host that gets the value: HOST, HOST:PORT or a wildcard such as '*.example.com'; repeat it, or give hosts with commas (required). |
| `--in STRING` | The places of a request that get the value: header, query and body; repeat it, or give places with commas (default: header). |
| `--keep-value` | Change the definition of a custom secret, and keep its value. |
| `--key STRING` | The key of the value in the helper (with --helper). |
| `--prefix STRING` | The start of the placeholder, at most 32 of A-Z, a-z, 0-9, '.', '_', '~' and '-' (default: sandpit-cs-). |
| `--sandbox STRING` | Scope: one sandbox (default: global). |
| `--value-stdin` | Read the value from stdin. |

Examples:

```console
$ sandpit secret set-custom stripe --host api.stripe.com --env STRIPE_API_KEY --prefix sk_test_
$ pass show jira | sandpit secret set-custom jira --host jira.example.com:8443 --value-stdin
$ sandpit secret set-custom grafana --host grafana.example.com --sandbox claude-my-app --allow
$ sandpit secret set-custom tracker --host api.example.com --host uploads.example.com
$ sandpit secret set-custom tracker --in header,body --keep-value
$ sandpit secret set-custom jira --host jira.example.com --helper vault --key kv/jira
```

### sandpit secret verify

Ask a service if it accepts a stored secret.

```text
sandpit secret verify SERVICE [--sandbox NAME | --account NAME] [flags]
```

Verify asks the server of a built-in service if it accepts the stored value.
The daemon sends one request that costs nothing, for example a request for
the list of models. The value goes only to the host of the service. A secret
of a credential helper runs the helper.

Verify returns exit code 0 when the server accepts the value, and exit code 1
when the server refuses it or gives no clear answer. Some services have no
such request. For these services, verify gives an error, with exit code 125.

"sandpit secret ls" shows the result in the STATE column until the daemon
stops or the value changes.

Options:

| Option | Description |
| --- | --- |
| `--account STRING` | Scope: an account, for the sandboxes that you make with --account NAME. |
| `--sandbox STRING` | Scope: one sandbox (default: global). |

Examples:

```console
$ sandpit secret verify github
$ sandpit secret verify anthropic --account work
```

### sandpit services

List the built-in credential services.

```text
sandpit services
```

Services lists the built-in credential services of the daemon.

The SET column shows the scopes that have a secret for the service: global,
the name of a sandbox, or the name of an account. It shows "not available"
for a service that this daemon does not support. A later version of Sandpit
can support it.

The VARIABLES column shows the guest variables that get the placeholder of
the secret. The HOSTS column shows the hosts that get the real value. The
INJECTION column shows how the gateway writes the value into a request.

The LOGIN column shows the methods of the OAuth login of a service, for
"sandpit secret login". A service with no methods takes only an API key or
a token.

### sandpit token

Make, list and revoke the API tokens of the daemon.

```text
sandpit token
```

Token manages the API tokens of the daemon. A remote client (ssh://, tcp://,
https:// or http://) needs a token for each request. The scope of a token sets what the
client can do: read (list and inspect), run (also make and use sandboxes)
or admin (also change the policy, the secrets and the tokens). A run token
can use only the host folders of its roots as a workspace or a mount.

The daemon keeps only a hash of each token. It shows the value only once,
when it makes the token. All token commands need the scope admin: on the
server, use the local daemon.

### sandpit token create

Make an API token and show its value once.

```text
sandpit token create NAME --scope SCOPE [--expires TIME] [--root PATH]... [flags]
```

Create makes an API token and writes its value to stdout. This is the only
time that the daemon gives the value, so keep it now. Keep it secret: do
not write it to a log or a shared file. A client gives it with
SANDPIT_TOKEN, or "sandpit host add NAME URL --token-stdin" saves it in
the keychain of the client.

The name has 1 to 64 characters: a to z, 0 to 9, ".", "_" and "-". The
default expiry is 90 days. --format json writes the token and the value as
JSON.

For a client that connects through a tunnel or a reverse proxy (https://),
use the scope run: the server in front of the daemon can read the token.

Options:

| Option | Description |
| --- | --- |
| `--description STRING` | A text about the token, for you. |
| `--expires STRING` | The time until the token stops, for example 12h, 30d or never (default 90d). |
| `--root STRING` | A host folder that a run token can use as a workspace or a mount (repeat for more). |
| `--scope STRING` | The scope of the token: read, run or admin (required). |

Examples:

```console
$ sandpit token create ci --scope read --expires 30d
$ sandpit token create laptop --scope run --root /srv/work
```

### sandpit token ls

List the API tokens.

```text
sandpit token ls
```

Aliases: `list`.

Ls lists the API tokens of the daemon. It never shows a token value.

### sandpit token rm

Revoke API tokens.

```text
sandpit token rm NAME|ID...
```

Aliases: `remove`, `revoke`.

Rm revokes API tokens. A token stops at once, also for the requests that
use it now.

## Agents, templates and kits

### sandpit agent

Show and update the agents, and add agents of your own.

```text
sandpit agent
```

Aliases: `agents`.

Sandpit has built-in agents, for example claude and codex. You can add an
agent of your own with an agent file: one YAML file that tells how to
install and start the agent, and which credentials and hosts it needs. An
agent file with the name of a built-in agent changes that agent.

The daemon keeps the agent files. You can also edit them in the folder that
sandpit agent show gives. A change applies to new sandboxes. An existing
sandbox keeps the values that it was made with.

Each official agent template has one version of its agent. The Sandpit
project tests that version: it is the pinned version. You can also use the
newest version of the agent, or a version number.

The setting agents.NAME.version of the daemon selects the version for new
sandboxes: pinned (the default), latest or a version number. An existing
sandbox keeps the version that it has.

### sandpit agent add

Add an agent of your own.

```text
sandpit agent add FILE|URL|KIT... [--replace] [--yes [--digest DIGEST]] [flags]
```

Add gives the daemon an agent file, so that sandpit run NAME starts the
agent. Give one of these sources:

  - FILE: an agent file on this computer, or - for the standard input
  - URL: the https:// address of an agent file
  - KIT: the reference of a workload kit, and then the other kits. Add makes
    an agent file from them. Give the arguments of a kit after its
    reference, for example ghcr.io/acme/kit:1,region=eu.

Add checks the file and shows the line of each error. It then shows what
the agent gets: its commands, its credentials and its hosts. It asks before
it keeps a file from the internet, from the standard input, or from kits.
For kits, add also stores a grant for their permissions, so that a new
sandbox needs no kit approval.

With no terminal, add cannot ask. It shows a file from the internet with its
digest, and stops. When the values are correct, run the command again with
--yes and --digest. Add then refuses a file that changed after the check.

The keys of an agent file are in docs/agents.md, in the section "Your own agents".
Do not write a password or an API key in the file. Set a key with
sandpit secret set.

Options:

| Option | Description |
| --- | --- |
| `--digest STRING` | Accept only a file with this digest, for example sha256:0123..., as add shows it. |
| `--name STRING` | Name of the agent, for a kit (default: from the reference of the first kit). |
| `--replace` | Replace the agent file with the same name. |
| `-y, --yes` | Do not ask for a confirmation. |

Examples:

```console
$ sandpit agent add ./my-agent.yaml
$ sandpit agent add https://example.com/my-agent.yaml
$ sandpit agent add ghcr.io/acme/agent-kit:1 --name acme
```

### sandpit agent ls

List the agents and their versions.

```text
sandpit agent ls
```

Aliases: `list`.

Ls shows the built-in agents and your own agents, with these values:

  - SOURCE: "built-in", "agent file", or "changed" for a built-in agent
    that an agent file changes
  - VERSION: the version of the agent in a new sandbox
  - SETTING: the setting agents.NAME.version, which is pinned, latest or a
    version number. "custom template" tells that the settings have a
    template for the agent.
  - NEWEST: the newest version at the time of the last check
  - CHECKED: the time of the last check
  - TEMPLATE: "ready" when the template of a new sandbox is on the host. If
    not, the next create of a sandbox builds it or pulls it. "ready on
    full" tells that the host has the template only on the base template
    full.

Ls makes no request to the network. To look for newer versions, use
sandpit agent update --check.

### sandpit agent rm

Remove agents of your own.

```text
sandpit agent rm NAME...
```

Aliases: `remove`.

Rm removes the agent file of each agent, and the template that the daemon
made from it. A built-in agent that the file changed is then as before. The
sandboxes that exist do not change.

### sandpit agent show

Show an agent.

```text
sandpit agent show NAME [--yaml] [flags]
```

Show prints the commands, the template, the credentials and the hosts of an
agent. For an agent of your own, it also prints the path of the agent file.

With --yaml, show prints the agent file as the daemon has it.

Options:

| Option | Description |
| --- | --- |
| `--yaml` | Print the agent file. |

Examples:

```console
$ sandpit agent show claude
$ sandpit agent show my-agent --yaml > my-agent.yaml
```

### sandpit agent update

Give new sandboxes another version of an agent.

```text
sandpit agent update [--version VERSION] [--check] [AGENT...] [flags]
```

Update gives new sandboxes the newest version of an agent. The daemon gets
the version and its checksums from the vendor, and makes the template. Then
it changes the setting agents.AGENT.version. When the update fails, the
setting does not change.

With no AGENT, update changes each agent that has a template on the host or
a version in the settings.

VERSION is one of these values:

  - a number: use this version, for example 1.2.3. The setting keeps the
    number until the next update.
  - latest: use the newest version now, and look for a newer version each
    day when you make a sandbox
  - pinned: use the version that the Sandpit project tested with this
    Sandpit version

Without --version, an agent with the setting latest keeps this setting. For
another agent, the setting changes to the number of the newest version.
Some agents, for example cursor, have only the version of this Sandpit
version. To get another one, upgrade Sandpit.

An existing sandbox keeps the version that it has. To use the new version,
save your work, and make the sandbox again: sandpit rm NAME, then sandpit
run AGENT in the same folder. The remove deletes the disk of the sandbox.

Press Ctrl-C to cancel the update.

Options:

| Option | Description |
| --- | --- |
| `--check` | Only show if there are newer versions, and change nothing. |
| `--version STRING` | Version for new sandboxes: a number such as 1.2.3, latest or pinned (the default is the newest version). |

Examples:

```console
$ sandpit agent update --check
$ sandpit agent update claude
$ sandpit agent update claude --version latest
$ sandpit agent update codex --version 0.150.0
$ sandpit agent update codex --version pinned
```

### sandpit kit

Manage kits, kit grants and kit storage.

```text
sandpit kit
```

Aliases: `kits`.

A kit is an OCI image with a kit descriptor. A workload kit gives the image
of a sandbox. A mixin kit adds to the workload kit. Make a sandbox from kits
with sandpit run AGENT --kit REF or sandpit create AGENT --kit REF.

A kit asks for capabilities, for example network access, credentials or
host folders. These give the permissions of the sandbox. A grant records
the permissions that you accept for a set of kits. Without a grant, a
create asks for a kit approval.

A kit folder on this computer (a reference that starts with ".", "/" or
"~/") or a Git URL builds first: see sandpit kit build.

The display names, the descriptions and the permissions come from the
kits. The commands show them as escaped text.

### sandpit kit build

Build a kit from a kit folder.

```text
sandpit kit build [-t NAME:TAG] [--arg NAME=VALUE...] [--layout OUT] DIR|URL [flags]
```

Build builds a kit image from the kit folder DIR, so that the host needs no
Docker. DIR is a folder with a kit descriptor, or the descriptor file. In a
folder, build uses NAME.yaml, where NAME is the name of the folder. If that
file does not exist, build uses the only descriptor in the folder.

For a kit in a Git repository, give a URL: https://HOST/PATH#REF or
https://HOST/PATH#ref=REF&path=FOLDER (also with ssh://, or git@HOST:PATH).
REF is a branch, a tag or a full commit. Build gets the commit with the git
program and your logins, and runs nothing of the repository on this
computer. Only a full commit always gives the same kit. The reference of
the kit is then sandpit.invalid/kit/NAME:COMMIT-HASH.

Build makes a builder sandbox from the base template, copies DIR into it
and runs docker buildx build with the kit frontend of the Kit
Specification. The frontend builds the content recipe, checks the kit and
adds the descriptor to the image. A set (kind: set) gets the kits that it
names and becomes one workload or mixin kit. Then build copies the kit out
to this computer and sends it to the kit store of the daemon. The daemon
keeps the builder sandbox with the build cache for the next build of DIR
(see sandpit template cache). The builder sandbox uses the network policy
of the host, so the policy must allow Docker Hub (for the frontend) and the
registries of the images that the kit uses.

Without -t, the kit gets the reference sandpit.invalid/kit/NAME:HASH. HASH
comes from the content of DIR, the descriptor file, the build arguments
and the frontend. The CLI records each build in kit-builds.json in its data
folder. When the kit store still has the kit of an earlier build with the
same content, arguments and reference, build uses that kit and does not
build again. Use --no-cache to build again. A build with --layout, and a
set that names a kit without a digest, always build again.

--arg gives a build argument of the kit (an argument with buildArg). Give
the create arguments of the kit at create, with --kit DIR,NAME=VALUE.

--layout OUT also writes the kit as an OCI layout to the folder OUT on this
computer. OUT must be empty or not exist. In the layout, the annotation
org.opencontainers.image.ref.name names the kit with the reference of -t, or
with the default reference. Tools that read the layout find the kit by this
name, for example kit-tck validate --layout OUT NAME.

You can also give a kit folder or a Git URL to --kit of run, create and recreate, and
to kit inspect and kit grant. The command then builds the kit first.

Options:

| Option | Description |
| --- | --- |
| `--arg STRING` | Build argument of the kit NAME=VALUE (repeatable). |
| `--base STRING` | Template of the builder sandbox: docker, full or an image that has Docker (default templates.base_image of the settings, but docker in the place of slim). |
| `--keep` | Keep the builder sandbox after the build, to look for errors. |
| `--layout STRING` | Also write the kit as an OCI layout to the folder OUT on this computer. |
| `--no-cache` | Build again with no build cache, also when the kit store has the kit of an earlier build. |
| `-t, --tag STRING` | Reference of the kit, for example my-kit:1 (default sandpit.invalid/kit/NAME:HASH). |

Examples:

```console
$ sandpit kit build ./hello
$ sandpit kit build -t my-kit:1 --arg greeting=there ./hello
$ sandpit kit build --layout ./out ./team
$ sandpit kit build "https://github.com/acme/kits#ref=v1&path=lint"
$ sandpit run shell --kit ./hello,greeting=there
```

### sandpit kit grant

Store a grant for the permissions of kits.

```text
sandpit kit grant REF[,NAME=VALUE...]... [--agent AGENT] [--reject-capability TYPE]... [--yes] [flags]
```

Grant composes kits as a create does, shows their permissions, and asks
before it stores a grant for them. Then a create with these kits needs no
kit approval. Give the workload kit first, then the mixin kits, as at the
create. With mixin kits only, --agent names the agent of the create. A
grant replaces the grant of the same kits.

With --yes, grant does not ask. With --no-input, or when stdin is not a
terminal, grant needs --yes when the kits have new permissions. A grant
needs the admin scope.

Options:

| Option | Description |
| --- | --- |
| `--agent STRING` | Built-in agent that mixin kits add to, for example claude (default shell). |
| `--reject-capability STRING` | Optional capability type of the kits to turn off, for example volume@1 (repeatable). |
| `-y, --yes` | Store the grant and do not ask. |

Examples:

```console
$ sandpit kit grant ghcr.io/acme/agent-kit:1
$ sandpit kit grant --agent claude ghcr.io/acme/tools-kit:2
$ sandpit kit grant ghcr.io/acme/agent-kit:1 ghcr.io/acme/tools-kit:2 --reject-capability clipboard@1
```

### sandpit kit grants

List the kit grants.

```text
sandpit kit grants
```

Grants lists the stored kit grants. A grant records the permissions that you
accepted for a set of kits. Its identity names the repository and the
digest of each kit. Remove a grant with sandpit kit revoke ID.

### sandpit kit host-mounts

Manage the host folders of kits.

```text
sandpit kit host-mounts
```

Aliases: `host-mount`.

A kit can ask for a host folder (host-mount@1). The daemon makes the folder
on the host and keeps it for the kit identity. A kit never names a host
path.

### sandpit kit host-mounts ls

List the host folders of kits.

```text
sandpit kit host-mounts ls [--ref REF] [flags]
```

Aliases: `list`.

Options:

| Option | Description |
| --- | --- |
| `--ref STRING` | Show only the folders of this kit reference. |

### sandpit kit host-mounts rm

Remove host folders of kits and their data.

```text
sandpit kit host-mounts rm ID...
```

Aliases: `remove`.

Rm removes host folders of kits and their data. A running sandbox cannot lose a folder.

### sandpit kit inspect

Show the capabilities and the permissions of kits.

```text
sandpit kit inspect REF[,NAME=VALUE...]... [--agent AGENT] [--reject-capability TYPE]... [flags]
```

Inspect composes kits as a create does, and shows the result. It makes
no sandbox and no grant. Give the workload kit first, then the mixin kits.
With mixin kits only, --agent names the agent that they add to. Give the
arguments of a kit after its reference, for example
ghcr.io/acme/kit:1,region=eu. The kits must be in the kit store, or be OCI
layouts on the daemon host. A kit folder on this computer (./DIR) builds
first and goes into the kit store, as with sandpit kit build.

The summary shows each capability and the decision of the daemon, the
permissions of the kits, and the new permissions: the permissions that no
grant covers. A create with new permissions asks for a kit approval.

Options:

| Option | Description |
| --- | --- |
| `--agent STRING` | Built-in agent that mixin kits add to, for example claude (default shell). |
| `--reject-capability STRING` | Optional capability type of the kits to turn off, for example volume@1 (repeatable). |

Examples:

```console
$ sandpit kit inspect ghcr.io/acme/agent-kit:1 ghcr.io/acme/tools-kit:2
$ sandpit kit inspect --agent claude ghcr.io/acme/tools-kit:2
$ sandpit kit inspect ghcr.io/acme/agent-kit:1 --reject-capability clipboard@1
```

### sandpit kit ls

List the kits on the host.

```text
sandpit kit ls
```

Aliases: `list`.

### sandpit kit pull

Pull a kit image.

```text
sandpit kit pull REF
```

Pull pulls a kit image into the kit store of the host. REF is a registry
reference, or oci-layout:PATH[:TAG] for an OCI layout on the daemon host. A
relative PATH starts at the current folder.

Examples:

```console
$ sandpit kit pull ghcr.io/acme/agent-kit:1
$ sandpit kit pull oci-layout:./build/kit:1
```

### sandpit kit push

Push a kit to a registry.

```text
sandpit kit push [--key FILE] [--arg NAME=VALUE...] DIR|URL|oci-layout:PATH[:TAG] REF [flags]
```

Push publishes a kit as REF, for example ghcr.io/acme/lint-kit:1. Give a kit
folder or a Git URL, which push builds first (see sandpit kit build), or an
OCI layout on this computer.

Push uses the registry logins of the Docker configuration on this
computer, also when the daemon is on another host.

--key signs the kit with a private key: an OpenSSH key file or a PEM file
with no passphrase. The signature has the format of cosign, so "cosign
verify --key" accepts it. The key stays on this computer. Give the public
key to the users, for the key signatures in their settings.yaml or in the
organisation policy.

Options:

| Option | Description |
| --- | --- |
| `--arg STRING` | Build argument of the kit NAME=VALUE (repeatable). |
| `--base STRING` | Template of the builder sandbox: docker, full or an image that has Docker (default templates.base_image of the settings, but docker in the place of slim). |
| `--key STRING` | Sign the kit with the private key in FILE (OpenSSH or PEM). |

Examples:

```console
$ sandpit kit push ./lint ghcr.io/acme/lint-kit:1
$ sandpit kit push --key ~/.ssh/kit_signing ./lint ghcr.io/acme/lint-kit:1
$ sandpit kit push oci-layout:./out ghcr.io/acme/lint-kit:1
```

### sandpit kit revoke

Remove kit grants.

```text
sandpit kit revoke ID...
```

Revoke removes kit grants. The next create with these kits asks for a kit
approval again. The sandboxes that exist keep their permissions. List the
grants with sandpit kit grants. A revoke needs the admin scope.

### sandpit kit rm

Remove kits that no sandbox uses.

```text
sandpit kit rm REF|ID...
```

Aliases: `remove`.

### sandpit kit selection

Show the kits, the capabilities and the permissions of a sandbox.

```text
sandpit kit selection NAME
```

Selection shows the kit state of a sandbox: its kits with the names of
their arguments, the kit phase, the capability requests that the daemon
selected and skipped, and the permissions of the sandbox. A skipped request
shows the reason. The argument values never show.

### sandpit kit volumes

Manage the volumes of kits.

```text
sandpit kit volumes
```

Aliases: `volume`.

A kit can ask for a volume (volume@1): a folder in the sandbox with data
that stays. A block volume keeps its data on the host disk, also after the
sandbox is removed. A tmpfs volume keeps its data in memory, and is empty
after each stop.

### sandpit kit volumes ls

List the volumes of kits.

```text
sandpit kit volumes ls [--sandbox NAME] [--name VOLUME] [flags]
```

Aliases: `list`.

Options:

| Option | Description |
| --- | --- |
| `--name STRING` | Show only the volumes with this name. |
| `--sandbox STRING` | Show only the volumes of this sandbox. |

### sandpit kit volumes prune

Remove the volumes of sandboxes that you removed.

```text
sandpit kit volumes prune [flags]
```

Prune removes each volume of a kit, and its data, when no sandbox has the name
that the volume belongs to. It asks first.

A volume stays after its sandbox is removed, so that a new sandbox with the
same name and kit gets the data again. After prune, that data is lost.

Options:

| Option | Description |
| --- | --- |
| `--dry-run` | Show what prune would remove, and remove nothing. |
| `-f, --force` | Do not ask for a confirmation. |

Examples:

```console
$ sandpit kit volumes prune --dry-run
```

### sandpit kit volumes rm

Remove volumes of kits and their data.

```text
sandpit kit volumes rm VOLUME... [--sandbox NAME] [flags]
```

Aliases: `remove`.

Rm removes volumes of kits and their data. A running sandbox cannot lose a
volume. Give --sandbox when more than one sandbox has a volume with the
same name.

Options:

| Option | Description |
| --- | --- |
| `--sandbox STRING` | The sandbox of the volumes. |

### sandpit skill

Add skills for the agents.

```text
sandpit skill
```

Aliases: `skills`.

Skill manages the skills that Sandpit gives to the agents in the sandboxes. A
skill is a folder with the file SKILL.md: instructions for the agent, and the
files that they use. Sandpit keeps a copy of each skill, and each sandbox gets
the copy at its next start, read-only, in the skills folder of its agent.

An agent follows the text of a skill and can run its scripts. Add only the
skills of authors that you trust.

### sandpit skill add

Add a skill from a folder or a Git repository.

```text
sandpit skill add SOURCE [--path DIR] [--ref REF] [--project] [--agent AGENT]... [flags]
```

Add copies a skill to Sandpit and shows its source and its license. SOURCE is a
folder on this computer, or the URL of a Git repository (https:// or ssh://).
For a Git repository, Sandpit keeps the full commit. The skill stays at this
commit until you run sandpit skill update.

When the source has more than one skill, name one with --path, or add them all
with --all. Each sandbox gets the skill at its next start. With --project, only
the sandboxes of the project folder get it. With --agent, only the sandboxes of
that agent get it.

A kit can also bring a skill: give the kit to the sandbox with --kit.

Options:

| Option | Description |
| --- | --- |
| `--agent STRING` | Agent that gets the skill (repeatable; default: all agents). |
| `--all` | Add each skill of the source. |
| `--dry-run` | Show the skill, its source and its license, and add nothing. |
| `--name STRING` | Name of the skill (default: the name in SKILL.md). |
| `--path STRING` | Folder of the skill in the source. |
| `--project` | Only for the sandboxes of a project folder: the current folder, or --workspace. |
| `--ref STRING` | Branch, tag or full commit of a Git source (default: the default branch). |
| `--replace` | Replace a skill with the same name in the same scope. |
| `--workspace STRING` | Project folder of the skill (implies --project; on a remote host, a folder of the server). |

Examples:

```console
$ sandpit skill add ./skills/release-notes
$ sandpit skill add https://github.com/acme/skills --path skills/pdf --ref v1.2
$ sandpit skill add https://github.com/acme/skills --all --project
```

### sandpit skill ls

List the skills.

```text
sandpit skill ls
```

Aliases: `list`.

Ls lists the skills that Sandpit keeps, with the source, the commit and the
license of each one. The scope user gives a skill to each sandbox. A path in the
column SCOPE is the project folder of the skill.

### sandpit skill rm

Remove skills.

```text
sandpit skill rm NAME... [flags]
```

Aliases: `remove`.

Rm removes the copies of the skills that Sandpit keeps. A sandbox that runs keeps
the skill until its next start. The source of the skill does not change. For a
skill of a project, give --project in its folder, or --workspace.

Options:

| Option | Description |
| --- | --- |
| `--project` | Only for the sandboxes of a project folder: the current folder, or --workspace. |
| `--workspace STRING` | Project folder of the skill (implies --project; on a remote host, a folder of the server). |

Examples:

```console
$ sandpit skill rm pdf
```

### sandpit skill update

Get the present version of skills from their sources.

```text
sandpit skill update [NAME...] [flags]
```

Update reads the sources of the skills again. For a Git source with a branch or
a tag, it gets the present commit, and shows the old and the new one. A skill
with a full commit as its ref does not change. With no NAME, update does all
skills. A folder source must be on this computer.

Options:

| Option | Description |
| --- | --- |
| `--dry-run` | Show what changes, and change nothing. |
| `--project` | Only for the sandboxes of a project folder: the current folder, or --workspace. |
| `--workspace STRING` | Project folder of the skill (implies --project; on a remote host, a folder of the server). |

Examples:

```console
$ sandpit skill update
$ sandpit skill update pdf --dry-run
```

### sandpit template

Manage templates.

```text
sandpit template
```

Aliases: `templates`.

A template is an OCI image with an agent and tools. The daemon pulls
templates on the host.

Sandpit has three base templates. Each one has all that the ones before it
have:

  slim    Git, GitHub CLI, Python and Node.js
  docker  slim, and Docker Engine (the default)
  full    docker, and more languages, databases, a browser and a display

To select one for a new sandbox, use --template, for example:
sandpit run claude --template full. To change the default for all new
sandboxes, set templates.base_image in the settings. For a template of your
own, start the Dockerfile with FROM ghcr.io/itbm-labs/sandpit/base:1-docker.
The other two images are base:1-slim and base:1 (full). A base template has
no agent, so the Dockerfile must also install the agent.

The official agent templates are not published. The daemon makes each one
from the base template and the packages of the vendor, the first time that a
sandbox needs it, or with template build --official NAME. To use another
version of an agent, see sandpit agent update.

### sandpit template build

Build a template in a builder sandbox.

```text
sandpit template build [-t TAG] [-f Dockerfile] CONTEXT | --official NAME [flags]
```

Build builds a template image from a Dockerfile, so that the host needs no
Docker. It makes a builder sandbox (mountless, by default from the base
template docker), copies CONTEXT into it, runs docker build there, copies
the image out to this computer and sends it to the daemon (a template
import). The builder sandbox uses the network policy of the host, so the
policy must allow the registries of the FROM images. When a build fails,
build names the hosts that the policy blocked.

CONTEXT and the Dockerfile are on this computer, also when the daemon is
on a remote host. The image then goes from the server to this computer
and back.

The daemon keeps the builder sandbox with the build cache, and the next
build of the same CONTEXT uses it. --no-cache runs each step again. To see
and to remove the build cache, use sandpit template cache. A FROM image
that is a template on the host needs no download. --pull looks for a new
one in the registry.

--secret gives a secret to a RUN step with --mount=type=secret,id=ID. The
value comes from a file or from an environment variable of this computer,
and it stays in the memory of the builder sandbox. Build hides the value in
the output. It does not import an image that has the value. A build with
--secret does not use the build cache, so each step runs again.

With --official NAME, build makes the official agent template NAME, with
no CONTEXT. The daemon makes this template itself, with no builder sandbox,
as at the first use of the agent. It also looks for a new base image. The
template has the version of the agent in the settings (see sandpit agent
update), so a new sandbox uses it. The image gets the name of the official
template, for example sandpit.invalid/claude-code:<hash>, and an older image
with that name loses it.

--base slim, --base docker and --base full make the template on that base
template. A sandbox with --template slim uses the template of --base slim.

With --official and -t, --build-arg, --keep or a --base image of your own,
build builds the official Dockerfile in a builder sandbox. The image then has
the pinned version of the agent, or the version of --build-arg. -t and
--build-arg make a custom template, and --base sets the base image of the
build.

Press Ctrl-C to cancel the build.

Options:

| Option | Description |
| --- | --- |
| `--base STRING` | Template of the builder sandbox: docker, full or an image that has Docker (default templates.base_image of the settings, but docker in the place of slim). With --official, the base image of the new template: slim, docker, full or another image (default templates.base_image). |
| `--build-arg STRING` | Build argument K=V (repeatable). |
| `-f, --file STRING` | Path of the Dockerfile (default CONTEXT/Dockerfile). |
| `--keep` | Keep the builder sandbox after the build, to look for errors. |
| `--no-cache` | Run each step again, and do not use the build cache. |
| `--official STRING` | Make the official agent template NAME (antigravity, claude-code, codex, copilot, cursor, docker-agent, droid, gemini, goose, grok, kiro, opencode, pi), or the template of the agent NAME. |
| `--pull` | Look for new FROM images in the registries, also when the host has the images. |
| `--secret STRING` | Build secret for RUN --mount=type=secret: id=ID,src=FILE or id=ID,env=NAME (repeatable). |
| `-t, --tag STRING` | Name and tag of the image, for example my-template:1. |
| `--target STRING` | Name of the build stage to build. |

Examples:

```console
$ sandpit template build -t my-template:1 .
$ sandpit template build -t my-tools -f docker/Dockerfile.agent .
$ sandpit template build -t my-tools --target dev --pull .
$ sandpit template build -t my-tools --secret id=npm,src=$HOME/.npmrc .
$ sandpit template build --official claude-code
$ sandpit template build --official claude-code --base slim
$ sandpit template build --official codex --build-arg CODEX_VERSION=0.172.0 -t my-codex:1
```

### sandpit template cache

Show and remove the build cache.

```text
sandpit template cache
```

The daemon keeps the builder sandboxes of template build and kit build with
their build cache, so that the next build is faster. A kept builder sandbox
is stopped between two builds. templates.build_cache_size in the settings
limits the size of the build cache, and 0 turns it off. sandpit df shows the
size.

### sandpit template cache ls

List the builder sandboxes that keep a build cache.

```text
sandpit template cache ls
```

Aliases: `list`.

### sandpit template cache prune

Remove the build cache.

```text
sandpit template cache prune
```

Prune removes the builder sandboxes that keep a build cache. It does not
remove a builder sandbox that a build uses now. The next build starts with
an empty cache. Templates and kits stay.

### sandpit template export

Export a template to an image archive.

```text
sandpit template export REF -o FILE [flags]
```

Export writes a template to the image archive FILE on this computer. REF is
the name or the ID of a template. With -o -, export writes the archive to
its standard output.

The archive is an OCI image layout and also a Docker archive. On another
computer, use sandpit template load FILE or docker load -i FILE.

First, the daemon examines the complete image for secret material: the
secrets that Sandpit stores, and the placeholders of the sandboxes. When it
finds secret material, export stops and names the files. The daemon cannot
find a secret that it does not store, so examine an image with private
data yourself before you give it to another person.

Options:

| Option | Description |
| --- | --- |
| `-o, --output STRING` | Image archive FILE to write, or - for the standard output. |

Examples:

```console
$ sandpit template export my-tools:1 -o my-tools.tar
$ sandpit template export my-tools:1 -o - | gzip > my-tools.tar.gz
```

### sandpit template load

Load a template from an image archive.

```text
sandpit template load [--tag NAME] FILE [flags]
```

Load makes a template from the image archive FILE on this computer: a file
of sandpit template export or docker save, or the tar file of an OCI image
layout. The archive must have one image. The template gets the name in the
archive, or the name NAME.

Options:

| Option | Description |
| --- | --- |
| `--tag STRING` | Name of the new template, for example my-template:1. |

Examples:

```console
$ sandpit template load my-tools.tar
$ sandpit template load --tag my-tools:2 my-tools.tar
```

### sandpit template ls

List the templates on the host.

```text
sandpit template ls
```

Aliases: `list`.

Ls lists the templates on the host. A template with more than one name has
one row for each name, with the same ID. template rm NAME removes only that
name when the template has another one.

SIZE is all the disk space of a template: the downloaded layers and the
unpacked files or disks. SHARED is the part of it that other templates or
kits also use, for example the layers of the base image. A removal of the
template frees SIZE minus SHARED.

The last line is the disk space of all the templates together. It counts
the shared layers one time, so it is less than the sum of the sizes.

### sandpit template prune

Remove templates and files that no sandbox uses.

```text
sandpit template prune [flags]
```

Prune frees the disk space of templates. It removes:

  - the files that a pull left when it stopped
  - the templates that lost their reference, because a newer image has it now
  - with --all, also each other template that no sandbox uses

It asks first when it removes templates. The next sandbox that needs a removed
template downloads it again.

A template of the build cache stays, because the builder sandboxes use it.
Remove the build cache first with sandpit template cache prune.

Prune does not remove kits. See sandpit kit rm.

Options:

| Option | Description |
| --- | --- |
| `-a, --all` | Also remove the templates that have a reference, when no sandbox uses them. |
| `--dry-run` | Show what prune removes, and remove nothing. |
| `-f, --force` | Do not ask for a confirmation. |

Examples:

```console
$ sandpit template prune
$ sandpit template prune --all --dry-run
```

### sandpit template pull

Pull a template image.

```text
sandpit template pull [--tag NAME] REF [flags]
```

Pull pulls a template image on the host. REF is an image reference, a base
template (slim, docker or full), an OCI layout (oci-layout:/path[:tag]) or a
docker save archive (docker-archive:/path.tar).

The local daemon reads an OCI layout or an archive itself. For a remote
host, the CLI reads the OCI layout or the archive on this computer and
sends it to the daemon (a template import). The CLI does the same with
--tag, and the new template gets the name NAME. Without --tag, the image
must have a name: a tag in the archive, or the annotation
io.containerd.image.name or org.opencontainers.image.ref.name in the OCI
layout.

Press Ctrl-C to cancel the pull.

Options:

| Option | Description |
| --- | --- |
| `--tag STRING` | Name of the new template, for example my-template:1; the CLI then reads the OCI layout or the archive and sends it. |

Examples:

```console
$ sandpit template pull docker
$ sandpit template pull registry.example.com/team/codex:1
$ sandpit template pull docker-archive:/tmp/my-template.tar
$ sandpit --host build template pull --tag my-template:1 oci-layout:./out:1
```

### sandpit template push

Push a template to a registry.

```text
sandpit template push REF REGISTRY/NAME[:TAG]
```

Push copies a template to a registry. REF is the name or the ID of a
template, and REGISTRY/NAME:TAG is the new name in the registry. The
default TAG is latest.

The daemon pushes from its host with the registry logins of the host user:
the file of docker login, and its credential helpers. On another computer,
use sandpit template pull REGISTRY/NAME:TAG.

First, the daemon examines the complete image for secret material, as
sandpit template export does. When it finds secret material, push stops and
names the files.

Press Ctrl-C to cancel the push.

Examples:

```console
$ sandpit template push my-tools:1 ghcr.io/acme/my-tools:1
```

### sandpit template rm

Remove templates that no sandbox uses.

```text
sandpit template rm REF|ID...
```

Aliases: `remove`.

### sandpit template save

Save a sandbox as a template.

```text
sandpit template save [--stop] [--exclude PATH]... [--include-workspace] NAME TEMPLATE [flags]
```

Save makes a new template from the changes on the disk of sandbox NAME.
TEMPLATE is the name of the new template, for example my-template:1. The
new template has the layers of the template of the sandbox and one new
layer with the changes. Save shows the progress and waits until the
template is ready. A TEMPLATE name that another template has moves to the
new template.

Save needs a stopped sandbox. With --stop, save stops a running sandbox
first, and starts it again after the save.

The new layer does not include these paths: the files that Sandpit writes
in the sandbox, the shell history files, the state and login files of the
agent, the mounts and the workspace. With --include-workspace, the layer
includes the workspace of a sandbox in mountless or clone mode. Each
--exclude PATH leaves out one more guest path. A PATH starts with / or
with ~/, the home folder of the agent user. Put quotes around a ~/ path, so
that your shell does not change it. In review mode, the changes that you
did not apply never go into the template.

Before the template is ready, the daemon examines the new layer for secret
material: the placeholders and the secret values of the sandbox, the
placeholders of other sandboxes and the OAuth placeholders. When the
daemon finds secret material, save stops and names the files. Remove the
files in the sandbox, or exclude them with --exclude PATH. Then save again.

Press Ctrl-C to cancel the save. The daemon then stops the save. When save
stopped the sandbox, the daemon starts it again.

Options:

| Option | Description |
| --- | --- |
| `--exclude STRING` | Guest PATH to leave out of the template, absolute or ~/... (repeatable). |
| `--include-workspace` | Also save the workspace (mountless and clone mode only). |
| `--stop` | Stop a running sandbox first, and start it again after the save. |

Examples:

```console
$ sandpit template save claude-my-app my-claude:1
$ sandpit template save --stop claude-my-app my-claude:1
$ sandpit template save claude-my-app my-claude:2 --exclude '~/.cache' --exclude /var/cache/apt
$ sandpit run claude --template my-claude:1
```

## Projects and integrations

### sandpit editor

Open sandboxes in VS Code, Cursor, Zed and other editors, and set up SSH.

```text
sandpit editor
```

Editor connects VS Code, Cursor, Zed and similar editors to sandboxes over
SSH. The editor runs its server and its extensions in the sandbox, not on
this computer. Other programs that read ~/.ssh/config, for example
JetBrains Gateway and Neovim, can use the same SSH hosts.

The guest agent of the sandbox is the SSH server. ssh connects to it
through the daemon API with "sandpit editor proxy", so no network port
opens on this computer or in the sandbox. ssh checks the host key of the
sandbox, which comes from the daemon. ssh sends no key and no password,
and it does not forward your SSH agent.

Sandpit writes one SSH host entry for each sandbox into its own SSH
configuration file, in the folder ssh of the Sandpit configuration folder.
The host alias is NAME.sandpit for the local daemon, and
NAME.HOST-XXXXXXXX.sandpit for another daemon. The file also has an entry
for the sandboxes that you make later, so you run setup only one time.
Your ~/.ssh/config gets one Include line for the file of Sandpit. Sandpit
asks before it adds the line. Sandpit does not change a ~/.ssh/config that
is a symbolic link: it shows the line to add.

Examples:

```console
$ sandpit editor open claude-my-app
$ sandpit editor open claude-my-app --editor cursor --path /home/agent/workspace/docs
$ sandpit editor setup --yes
$ ssh claude-my-app.sandpit
```

### sandpit editor config

Show the SSH entries of sandboxes, for a manual set-up.

```text
sandpit editor config [NAME...]
```

Config writes the SSH host entries of the sandboxes NAME into the SSH
files of Sandpit, and shows them. With no NAME, it does this for all the
sandboxes of the daemon. Use the entries to set up SSH by hand, for example
in an SSH configuration file of your own. The entries use the known_hosts
file of Sandpit, which has the host keys of the sandboxes. Config does not
change ~/.ssh/config, and it does not remove entries.

Examples:

```console
$ sandpit editor config claude-my-app
$ sandpit editor config >> ~/.ssh/sandpit-hosts
```

### sandpit editor open

Open a sandbox in VS Code, Cursor, Zed or another editor.

```text
sandpit editor open NAME [flags]
```

Open opens a sandbox in one of these editors:
  - code: VS Code, with the extension ms-vscode-remote.remote-ssh
  - cursor: Cursor, with the extension anysphere.remote-ssh
  - code-insiders: VS Code Insiders, with the extension ms-vscode-remote.remote-ssh
  - codium: VSCodium, with the extension jeanp413.open-remote-ssh
  - windsurf: Windsurf (Devin Desktop), SSH is built in
  - zed: Zed, SSH is built in

Open does these steps:
  1. It writes the SSH host entry and the host key of the sandbox.
  2. It adds the Include line to ~/.ssh/config, after a question. With
     --yes, it does not ask. With --no-input, or with no terminal, it stops
     and shows the command that adds the line.
  3. It starts the sandbox if the sandbox is stopped.
  4. It shows a warning if the editor does not have its SSH extension.
  5. It shows a warning if the network policy of the sandbox does not allow
     the hosts from which the editor downloads its server into the
     sandbox. The warning shows the commands that allow the hosts.
  6. It opens the working folder of the sandbox in the editor. Use --path
     to open another folder in the sandbox. The folder must exist.

With no --editor, open uses the first editor of the list that is on this
computer.

Options:

| Option | Description |
| --- | --- |
| `--editor STRING` | The editor: code, cursor, code-insiders, codium, windsurf or zed; the default is the first of these on this computer. |
| `--path STRING` | The folder in the sandbox to open (default: the working folder of the sandbox). |
| `-y, --yes` | Add the Include line to ~/.ssh/config with no question. |

Examples:

```console
$ sandpit editor open claude-my-app
$ sandpit editor open claude-my-app --editor cursor --yes
```

### sandpit editor proxy

Connect stdin and stdout to the SSH server of a sandbox.

```text
sandpit editor proxy NAME [flags]
```

Proxy connects stdin and stdout to the SSH server of a sandbox, through
the daemon API. ssh runs it as the ProxyCommand of the entries of sandpit
editor, so you do not usually run it yourself. Proxy starts a stopped
sandbox, except with --no-start. It exits with 0 when the connection
closes, and with 255 for an error, as ssh does.

Proxy also writes the host key of the sandbox into the known_hosts file of
Sandpit, so that ssh knows a new sandbox. The key comes from the daemon.

Options:

| Option | Description |
| --- | --- |
| `--alias` | NAME is the SSH host alias of the sandbox, for example claude-my-app.sandpit. |
| `--no-start` | Fail when the sandbox is not running; do not start it. |

Examples:

```console
# ssh runs: sandpit --host local editor proxy claude-my-app
$ ssh claude-my-app.sandpit
```

### sandpit editor remove

Remove the Include line and the SSH files of sandpit editor.

```text
sandpit editor remove [flags]
```

Remove removes the Include line of sandpit editor from ~/.ssh/config,
after a question, and then removes the SSH files of sandpit editor. With
--yes, it does not ask. It does not stop or remove sandboxes, and it does
not need the daemon. Remove does not change a ~/.ssh/config that is a
symbolic link: it shows the line to remove.

Options:

| Option | Description |
| --- | --- |
| `-y, --yes` | Remove the Include line from ~/.ssh/config with no question. |

Examples:

```console
$ sandpit editor remove --yes
```

### sandpit editor setup

Write the SSH entries of all sandboxes and add the Include line.

```text
sandpit editor setup [flags]
```

Setup writes the SSH host entries of all the sandboxes of the daemon, and
removes the entries of the sandboxes of the daemon that do not exist now.
The entries of other daemons stay. Then setup adds the Include line to
~/.ssh/config, after a question. With --yes, it does not ask. With
--no-input, or with no terminal, it stops and shows the command to run.

After setup, ssh and the SSH extensions of the editors can connect to each
sandbox with its host alias. On macOS and Linux, they can also connect to
a sandbox that you make later: ssh NAME.sandpit. Run setup again to show
the new sandboxes in the host list of an editor.

Options:

| Option | Description |
| --- | --- |
| `-y, --yes` | Add the Include line to ~/.ssh/config with no question. |

Examples:

```console
$ sandpit editor setup --yes
$ ssh claude-my-app.sandpit
```

### sandpit env

Start and stop the sandboxes of a sandpit.yaml file.

```text
sandpit env
```

An environment file (sandpit.yaml) lists the sandboxes of a project: the
agent, the workspace, the template, the network rules, the ports, the
secrets, the MCP servers and the setup lines of each sandbox. Put the file
in the folder of the project. Then "sandpit env up" makes and starts the
sandboxes, and "sandpit env down" stops them.

Each person can put their own changes in sandpit.local.yaml in the same
folder. Do not commit that file. The commands merge it into sandpit.yaml.
With --no-local, they ignore it.

The file cannot run a command on the host and cannot hold a secret value.
See docs/environment-files.md for the keys of the file.

On a remote host (--host), the env commands stop with an error: the file
and its folders are on this computer. Run them on the server.

### sandpit env down

Stop the sandboxes of sandpit.yaml.

```text
sandpit env down [KEY...] [-f FILE] [--rm] [--yes] [flags]
```

Down stops the sandboxes of an environment file. With KEYs, down works only
on these entries. Down finds the file as up does.

Down finds each sandbox by the labels that up gave it, else by the name
of the entry. A sandbox that does not exist is not an error.

With --rm, down removes the sandboxes and their disks, after one question
for all of them. The changes in the sandboxes are lost. The daemon also
removes the network rules, the secrets and the MCP servers of each
sandbox. With --yes, down asks no question. A stop keeps the MCP servers
and their approval.

The output has one row for each entry: KEY, NAME, STATE and ACTION.

Options:

| Option | Description |
| --- | --- |
| `--arg STRING` | Value NAME=VALUE of an argument of the file (repeatable). |
| `-f, --file STRING` | Path of the environment file (default: sandpit.yaml in this folder or in a parent folder). |
| `--no-local` | Ignore the local file, for example sandpit.local.yaml. |
| `--rm` | Remove the sandboxes and their disks, after a question. |
| `--yes` | Do not ask before a removal. |

Examples:

```console
$ sandpit env down
$ sandpit env down web
$ sandpit env down --rm
```

### sandpit env exec

Run a command in the sandbox of an entry.

```text
sandpit env exec [-i] [-t] [-d] [-e K=V] [-w DIR] [-u USER] [-f FILE] KEY [--] CMD [ARGS...] [flags]
```

Exec runs a command in the sandbox of the entry KEY of an environment file,
and returns its exit code. It is sandpit exec with the key of the entry in
place of the name of the sandbox. Put the options before KEY.

If the sandbox does not run, exec starts it first. If the entry has no
sandbox, exec stops with an error: run sandpit env up first.

Options:

| Option | Description |
| --- | --- |
| `--arg STRING` | Value NAME=VALUE of an argument of the file (repeatable). |
| `-d, --detach` | Start the command and do not attach; print the exec ID. |
| `--detach-keys STRING` | The keys that detach, for example ctrl-a,d; "" turns them off (default: the setting detach_keys, ctrl-p,ctrl-q). |
| `-e, --env STRING` | Environment variable for the command: K=V, or K to take the value of this computer (repeatable). |
| `--env-file STRING` | Read environment variables from a file with one K=V or K in each line (repeatable; -e wins). |
| `-f, --file STRING` | Path of the environment file (default: sandpit.yaml in this folder or in a parent folder). |
| `-i, --interactive` | Send stdin to the command. |
| `--no-local` | Ignore the local file, for example sandpit.local.yaml. |
| `--no-start` | Fail when the sandbox is not running; do not start it. |
| `-t, --tty` | Give the command a terminal. |
| `-u, --user STRING` | User name or UID in the sandbox (default: the agent user). |
| `-w, --workdir STRING` | Working folder in the sandbox. |

Examples:

```console
$ sandpit env exec web -- npm test
$ sandpit env exec -it web -- bash
```

### sandpit env logs

Show the logs of the sandbox of an entry.

```text
sandpit env logs KEY [flags]
```

Logs shows the output of the agent and the helper log of the sandbox of the
entry KEY of an environment file. It is sandpit logs with the key of the
entry in place of the name of the sandbox. In this command, -f is --follow:
give an environment file with --file.

Options:

| Option | Description |
| --- | --- |
| `--arg STRING` | Value NAME=VALUE of an argument of the file (repeatable). |
| `--file STRING` | Path of the environment file (default: sandpit.yaml in this folder or in a parent folder). |
| `-f, --follow` | Wait for new lines until the sandbox stops. |
| `--no-local` | Ignore the local file, for example sandpit.local.yaml. |
| `--source STRING` | Show only one source: agent or helper. |
| `-n, --tail N` | Show only the last N lines of each source (0 shows all). |
| `-t, --timestamps` | Start each line with its time. |

Examples:

```console
$ sandpit env logs web
$ sandpit env logs web --follow --tail 20
```

### sandpit env schema

Print the JSON schema of sandpit.yaml.

```text
sandpit env schema
```

Schema prints the JSON schema of an environment file. An editor uses it to
complete the keys and to show errors. An editor with the YAML language server
finds the schema with this line at the start of the file:

  # yaml-language-server: $schema=https://raw.githubusercontent.com/itbm-labs/sandpit/main/internal/envfile/sandpit.schema.json

The file of sandpit init has this line. With no network, write the schema to a
file and give its path in the line.

Examples:

```console
$ sandpit env schema > sandpit.schema.json
```

### sandpit env up

Create and start the sandboxes of sandpit.yaml.

```text
sandpit env up [KEY...] [-f FILE] [--arg NAME=VALUE] [--yes] [--dry-run] [--recreate] [--setup] [flags]
```

Up makes the sandboxes of an environment file as the file tells, and starts
them. Each entry of the file is one sandbox. With KEYs, up works only on
these entries.

Up looks for sandpit.yaml in the current folder, then in each parent
folder. The search stops after the first folder that has .git, or at your
home folder. Give another file with -f FILE.

A file sandpit.local.yaml next to sandpit.yaml holds your own values, for
example other host ports. Up and down merge it with sandpit.yaml. Do not
add this file to version control.

An agent in a sandbox can change the file. So up shows the plan and asks
before it applies a file that is new, or that changed after you accepted
it. A line of the plan that starts with ! widens what a sandbox can do.
Examine these lines. With --yes, up accepts the plan and does not ask.
When up cannot ask (with --no-input, or when stdin is not a terminal) and
you did not give --yes, up stops and changes nothing. With --dry-run, up
shows the plan and changes nothing.

For a sandbox that does not exist, up creates it, defines its custom
secrets, adds its network rules, publishes its ports, defines its MCP
servers and starts it. Then up runs the setup lines of the entry one time,
and starts the agent. For a sandbox that exists, up changes its network
rules, ports, custom secrets and MCP servers as the file tells, starts it
and starts the agent.

When a setup line fails, the sandbox stays. Correct the line and run up
again: up continues with that line. Setup lines that ran do not run again,
also when they change. With --setup, up runs all setup lines again.

The args key of the file declares arguments. Give their values with
--arg NAME=VALUE.

Up defines the MCP servers of the file (the mcp key) in the scope of each
sandbox. The daemon does not approve them. Up shows a warning for each MCP
server that waits for an approval. Check the server and approve it with
"sandpit mcp approve NAME --sandbox SANDBOX". A server keeps its approval
until the file changes it. Up does not change an MCP server of the sandbox
that you added yourself.

Up asks for the value of each custom secret that has no value, with no
echo. The file never holds a secret value, and up never shows one.

A create-time field of the file that is not the same in the sandbox, for
example the template, is drift. Up shows a warning for drift. With
--recreate, up asks, removes each sandbox with drift and creates it again.
Its disk and the changes in it are lost.

The output has one row for each entry: KEY, NAME, STATE and ACTION.

Options:

| Option | Description |
| --- | --- |
| `--allow-sensitive-folders` | Accept a workspace or a mount that is your home folder, that holds it, or that has keys or logins, for example ~/.ssh; a folder that holds a Sandpit folder is never accepted. |
| `--arg STRING` | Value NAME=VALUE of an argument of the file (repeatable). |
| `--dry-run` | Show the plan and change nothing. |
| `-f, --file STRING` | Path of the environment file (default: sandpit.yaml in this folder or in a parent folder). |
| `--no-local` | Ignore the local file, for example sandpit.local.yaml. |
| `--recreate` | Remove each sandbox with drift and create it again, after a question. |
| `--setup` | Run the setup lines again in the sandboxes that exist. |
| `--yes` | Accept the plan and answer yes to each question; up still asks for secret values. |

Examples:

```console
$ sandpit env up
$ sandpit env up --dry-run
$ sandpit env up web -f ~/src/app/sandpit.yaml
$ sandpit env up --yes --format json
$ sandpit env up --arg node=24
$ sandpit env up --recreate
```

### sandpit init

Write a first sandpit.yaml for a project.

```text
sandpit init [--agent AGENT] [DIR] [flags]
```

Init looks at the project in DIR (by default the current folder) and writes a
sandpit.yaml file with comments. It finds the languages, the package managers,
the services and the ports of a compose file, and a devcontainer.json file.
Init reads files of the project and runs nothing.

The new file does not open the network. The hosts that the package managers
use are in a comment, and you decide about them. Ports get only the loopback
address of this computer.

For Go, PHP, Ruby, Java and Rust, the file selects the base template full,
because the default template does not have these languages.

Examine the file, change it, and then run sandpit env up.

Init does not replace a file that exists. To replace it, use --force. To see
the text and write no file, use --stdout.

Options:

| Option | Description |
| --- | --- |
| `--agent STRING` | Agent of the sandbox. The default is `claude`. |
| `--force` | Replace a sandpit.yaml that exists. |
| `--stdout` | Write the text to stdout, and write no file. |

Examples:

```console
$ sandpit init
$ sandpit init --agent codex ~/src/api
$ sandpit init --stdout
```

### sandpit mcp

Manage the MCP servers of agents, and serve sandbox tools over MCP.

```text
sandpit mcp
```

MCP manages the MCP servers that the agents in sandboxes can use. The
daemon has an MCP gateway. The agent of each sandbox gets one MCP server
entry: the gateway at http://mcp.sandpit.internal:8811/mcp. The gateway
sends the requests of the agent to the MCP servers that you add with
"sandpit mcp add".

A remote MCP server has a URL. The gateway connects to it from the host,
and the network policy of the sandbox applies. The gateway adds the
credentials of the server on the host, so the sandbox never gets them. A
local MCP server is a command. It runs in a helper sandbox, never on the
host.

A definition is global, or it is for one sandbox (--sandbox). In a
sandbox, a definition of the sandbox replaces the global definition that
has the same name. The gateway uses only the definitions that are
approved and enabled. A definition that you add is approved at once. A
definition from an environment file (sandpit env up) waits for
"sandpit mcp approve".

The MCP servers give the tool names, the tool descriptions and the error
texts. These texts are untrusted, so the commands show them as escaped
text.

"sandpit mcp serve" is different: it runs the MCP server of Sandpit. An
MCP client on the host, for example an orchestrator agent, uses its tools
to make sandboxes and to give work to the agents in them.

### sandpit mcp add

Add an MCP server definition.

```text
sandpit mcp add NAME URL [flags] | add NAME [flags] -- COMMAND [ARG...]
```

Add adds the definition of an MCP server. The definition is approved at
once. NAME has 1 to 32 lower-case letters, digits and -.

A remote server has a URL: https, or http to an IP address. The default
transport is Streamable HTTP. Use --sse for a server with the old HTTP
transport with server-sent events. The gateway connects to the server from
the host, and the network policy of the sandbox applies.

A local server is a command after --. The daemon runs the command in a
helper sandbox, never on the host, and never with a shell. The helper
sandbox has the image of --image, or the base image of the settings. The
image must have the program of the command.

The gateway adds the credentials on the host, so the sandbox never gets
them:

  - --auth-secret NAME: the value of the secret NAME (a service or a custom
    secret) goes to the remote server. The default is the header
    "Authorization: Bearer VALUE". --auth-kind header --auth-header H
    sends the value in the header H. --auth-kind basic-password sends it as
    the password of basic authentication.
  - --oauth: the gateway uses an OAuth login on the host. Log in with
    "sandpit mcp login NAME" after the add.
  - --secret VAR=NAME: the local server gets the placeholder of the secret
    NAME in the variable VAR. The gateway of the helper sandbox puts the
    value into the requests to the hosts of the secret.

--header and --env take values that are not secret. The daemon refuses
names that look like credentials. Put a credential into a secret, and use
--auth-secret or --secret.

--allow-tool and --deny-tool take glob patterns of tool names. A deny wins
over an allow. --forward lets the server send requests to the agent:
sampling (the server uses the model of the agent) or elicitation (the
server asks the user a question).

The scope is global, or one sandbox with --sandbox. When the definition
exists, add stops. Give --replace to replace it.

Options:

| Option | Description |
| --- | --- |
| `--agent STRING` | An agent that gets the server (repeatable; default: all agents). |
| `--allow-host STRING` | A host that the helper sandbox of a local server can connect to (repeatable). |
| `--allow-tool STRING` | A glob pattern of the tools that agents can use (repeatable; default: all tools). |
| `--auth-header STRING` | The header of --auth-kind header, for example X-Api-Key. |
| `--auth-kind STRING` | How the gateway sends the secret: bearer, header or basic-password (default: bearer). |
| `--auth-secret STRING` | The secret (a service or a custom secret) whose value the gateway sends to the remote server. |
| `--cpus N` | The number of CPUs of the helper sandbox (default: the setting mcp.helper.resources). |
| `--deny-tool STRING` | A glob pattern of the tools that agents cannot use (repeatable). |
| `--disabled` | Add the definition turned off (see: sandpit mcp enable). |
| `--disk STRING` | The disk limit of the helper sandbox, for example 16GiB (default: the setting mcp.helper.resources). |
| `--env STRING` | An environment variable NAME=VALUE of a local server that is not secret (repeatable). |
| `--forward STRING` | Server requests that the gateway passes to the agent: sampling, elicitation (a list with commas). |
| `--header STRING` | A header NAME=VALUE that is not secret (repeatable). |
| `--image STRING` | The template of the helper sandbox of a local server (default: the setting templates.base_image). |
| `--memory STRING` | The memory limit of the helper sandbox, for example 1GiB (default: the setting mcp.helper.resources). |
| `--oauth` | Use an OAuth login on the host (see: sandpit mcp login). |
| `--oauth-client-id STRING` | The OAuth client ID, when the server does not register clients. |
| `--oauth-scope STRING` | An OAuth scope to ask for (repeatable). |
| `--prefix STRING` | A prefix that the gateway adds to each tool name. |
| `--replace` | Replace the definition when it exists. |
| `--sandbox STRING` | Scope: one sandbox (default: global). |
| `--secret STRING` | An environment variable VAR=SECRET of a local server that gets the placeholder of the secret (repeatable). |
| `--sse` | A remote server with the old HTTP transport with server-sent events. |
| `--stdio` | A local server: the command after -- runs in a helper sandbox (the default when a command follows --). |
| `--timeout DURATION` | The time limit of a tool call, at most 1h (default: the setting mcp.call_timeout). |

Examples:

```console
$ sandpit mcp add linear https://mcp.linear.app/mcp --oauth
$ sandpit mcp add github https://api.githubcopilot.com/mcp/ --auth-secret github --deny-tool 'delete_*'
$ sandpit mcp add search https://mcp.example.com/mcp --auth-secret search-key --auth-kind header --auth-header X-Api-Key --sandbox claude-my-app
$ sandpit mcp add fetch --image ghcr.io/example/mcp-fetch:1 -- mcp-server-fetch
$ sandpit mcp add gh --secret GITHUB_PERSONAL_ACCESS_TOKEN=github --allow-host api.github.com -- github-mcp-server stdio
```

### sandpit mcp approve

Approve an MCP server definition.

```text
sandpit mcp approve NAME [--sandbox NAME] [--yes] [flags]
```

Approve approves an MCP server definition, so that the gateway can use it.
A definition from an environment file (sandpit env up) waits for an
approval. A definition that you add is approved at once. A change of
--forward needs a new approval.

Approve shows the definition and asks first. The definition can come from
a file of a project that you do not control: check the URL, the command
and the secrets before you approve. With --yes, approve does not ask. With
--no-input, or when stdin is not a terminal, approve needs --yes.

Options:

| Option | Description |
| --- | --- |
| `--sandbox STRING` | Scope: one sandbox (default: global). |
| `-y, --yes` | Approve and do not ask. |

Examples:

```console
$ sandpit mcp approve linear --sandbox claude-my-app
$ sandpit mcp approve linear --sandbox claude-my-app --yes
```

### sandpit mcp disable

Turn an MCP server definition off.

```text
sandpit mcp disable NAME [--sandbox NAME] [flags]
```

Disable turns an MCP server definition off. The gateway does not use a
definition that is off, and stops the helper sandbox of a local server.

With --sandbox, disable turns the server off for one sandbox. When the
sandbox has no definition with the name NAME, disable adds a copy of the
global definition to the scope of the sandbox, turned off. This copy hides
the global definition in that sandbox only. "sandpit mcp enable NAME
--sandbox" removes the copy again.

Disable does not change a definition from an environment file that waits
for an approval. The gateway does not use such a definition. Approve it
first with "sandpit mcp approve", or remove it with "sandpit mcp rm".

The gateway applies the change at the next request of a sandbox. An agent
can keep its old list of tools until it asks for the list again.

Options:

| Option | Description |
| --- | --- |
| `--sandbox STRING` | Scope: one sandbox (default: global). |

Examples:

```console
$ sandpit mcp disable github
$ sandpit mcp disable github --sandbox claude-my-app
```

### sandpit mcp enable

Turn an MCP server definition on.

```text
sandpit mcp enable NAME [--sandbox NAME] [flags]
```

Enable turns an MCP server definition on. The gateway uses only the
definitions that are on.

With --sandbox, enable turns the server on for one sandbox. When the
sandbox has a definition that "sandpit mcp disable --sandbox" made from the
global definition, enable removes it, so that the sandbox uses the global
definition again.

Enable does not change a definition from an environment file that waits
for an approval. Approve it first with "sandpit mcp approve".

The gateway applies the change at the next request of a sandbox. An agent
can keep its old list of tools until it asks for the list again.

Options:

| Option | Description |
| --- | --- |
| `--sandbox STRING` | Scope: one sandbox (default: global). |

Examples:

```console
$ sandpit mcp enable github
$ sandpit mcp enable github --sandbox claude-my-app
```

### sandpit mcp inspect

Show an MCP server definition.

```text
sandpit mcp inspect NAME [--sandbox NAME] [flags]
```

Inspect shows an MCP server definition. The table shows the names of the
headers and of the environment variables, but not their values. Use
--format json to see all the fields.

Options:

| Option | Description |
| --- | --- |
| `--sandbox STRING` | Scope: one sandbox (default: global). |

### sandpit mcp login

Log in to a remote MCP server with OAuth on the host.

```text
sandpit mcp login NAME [--sandbox NAME] [--method browser|manual] [--no-browser] [--timeout 10m] [flags]
```

Login runs the OAuth login of a remote MCP server on the host. The server
needs a definition with --oauth. The daemon keeps the tokens on the host,
and refreshes them there. A sandbox never gets the tokens: the gateway
adds them to the requests to the server.

The methods are:

  - browser: login opens the sign-in page in a browser on this computer.
    After the sign-in, the page sends the browser to a loopback address of
    the daemon.
  - manual: you open the sign-in page, and after the sign-in you copy the
    full address from the address bar of the browser. Login asks for the
    address with no echo, and never shows it. When stdin is not a
    terminal, login reads the address from the first line of stdin.

The default method is browser. In an SSH session, on Linux with no DISPLAY
and no WAYLAND_DISPLAY, and on a remote host (--host), the default is
manual. The browser method does not work on a remote host. With
--no-browser, login shows the URL and does not open it.

Login waits until the login is complete, at most for the time of
--timeout. With --timeout 0, only the time limit of the daemon applies.
Ctrl-C cancels the login. With --format json, login writes the operation
of the login as one JSON line when the login starts, and again when the
login is complete.

Options:

| Option | Description |
| --- | --- |
| `--method STRING` | The method: browser or manual (default: browser, or manual when this computer has no browser). |
| `--no-browser` | Show the URL, and do not open a browser. |
| `--sandbox STRING` | Scope: one sandbox (default: global). |
| `--timeout DURATION` | The longest time to wait for the login; 0 means the time limit of the daemon. The default is `10m0s`. |

Examples:

```console
$ sandpit mcp login linear
$ sandpit mcp login linear --method manual
$ sandpit mcp login linear --sandbox claude-my-app
```

### sandpit mcp logout

Remove the OAuth tokens of a remote MCP server.

```text
sandpit mcp logout NAME [--sandbox NAME] [flags]
```

Logout removes the OAuth tokens of a remote MCP server from the host. The
definition stays. The gateway cannot use the server until you log in again
with "sandpit mcp login".

Options:

| Option | Description |
| --- | --- |
| `--sandbox STRING` | Scope: one sandbox (default: global). |

### sandpit mcp ls

List the MCP server definitions.

```text
sandpit mcp ls [--sandbox NAME] [flags]
```

Aliases: `list`.

Ls lists the MCP server definitions of all scopes. With --sandbox, ls lists
the definitions that the sandbox can use: the global definitions, and the
definitions of the sandbox in their place.

TARGET is the URL of a remote server, or the command of a local server.
AUTH tells how the gateway authenticates to the server: none, a secret, or
an OAuth login on the host. "(missing)" tells that the secret does not
exist. "(login needed)" tells that you must log in with "sandpit mcp
login".

Options:

| Option | Description |
| --- | --- |
| `--sandbox STRING` | List the definitions that this sandbox can use. |

Examples:

```console
$ sandpit mcp ls
$ sandpit mcp ls --sandbox claude-my-app
```

### sandpit mcp rm

Remove MCP server definitions.

```text
sandpit mcp rm NAME... [--sandbox NAME] [flags]
```

Aliases: `remove`.

Rm removes MCP server definitions. The daemon also removes the helper
sandboxes of a local server, and the OAuth tokens of a remote server. The
sandboxes that run lose the server at their next request to the gateway.

Options:

| Option | Description |
| --- | --- |
| `--sandbox STRING` | Scope: one sandbox (default: global). |

Examples:

```console
$ sandpit mcp rm github
$ sandpit mcp rm fetch --sandbox claude-my-app
```

### sandpit mcp serve

Serve sandbox tools to an MCP client.

```text
sandpit mcp serve [--http ADDR] [--read-only] [--root PATH]... [--tools LIST] [--token-file FILE] [flags]
```

Serve runs an MCP server. Its tools list, make, start, stop and remove
sandboxes. They also run commands and agents in sandboxes, read and write
files, review changes and check the network policy. An MCP client, for
example an orchestrator agent, uses the tools to give work to agents in
sandboxes.

By default, the server uses stdin and stdout. The MCP client starts
"sandpit mcp serve" as a local (stdio) server. The server stops when the
client closes stdin, or at SIGINT or SIGTERM.

With --http ADDR, the server listens for Streamable HTTP at
http://ADDR/mcp until you stop it. ADDR must be a loopback address, for
example 127.0.0.1:8765. Each request needs the header
"Authorization: Bearer TOKEN". With --token-file, TOKEN is the token in the
file. Without --token-file, the server makes a random token and writes it
to stderr one time. The server refuses requests from a web page of another
origin and requests with a Host header that is not a loopback address.

When you give no API token, the server makes a temporary token with the
run scope, or with the read scope for --read-only. The daemon keeps this
token in memory only. The token expires after 24 hours, and the server
makes a new token before then. When the daemon refuses the token, for
example after the daemon restarts, the server makes a new token at once.
The server revokes its tokens when it stops. The server uses a token from --token-file, SANDPIT_TOKEN or a saved
host as it is, and makes no token with it.

The scope of the token selects the tools. A read token gives only the
tools that read. --read-only gives only these tools with all tokens. --tools
limits the tools more. The daemon checks the scope again for each request.
No tool can change the policy or the secrets.

The tools with the read scope: exec_output, policy_check, policy_log,
review_diff, sandbox_get, sandbox_list.

The tools that need the run scope: agent_run, exec_kill, file_read,
file_write, review_apply, sandbox_create, sandbox_exec, sandbox_remove,
sandbox_start, sandbox_stop.

A sandbox that the server makes can use a host folder as its workspace
only when the folder is in a --root folder. With no --root, the server
makes only sandboxes with no workspace. A temporary token gets the same
roots, so the daemon also checks them. With a remote daemon, each root is
an absolute folder on the server.

Command output, file content and other data from a sandbox are untrusted.
An agent in a sandbox can write text that tries to give instructions to
the MCP client.

Options:

| Option | Description |
| --- | --- |
| `--http STRING` | Serve Streamable HTTP on this loopback address (HOST:PORT), not on stdin and stdout. |
| `--read-only` | Give only the tools that read. |
| `--root STRING` | A host folder that sandboxes can use as a workspace (repeat for more). |
| `--token-file STRING` | Read the API token from this file, and use it as the bearer token of --http. |
| `--tools STRING` | Give only these tools (a list with commas). |

Examples:

```console
$ claude mcp add sandpit -- sandpit mcp serve --root ~/src/my-app
$ sandpit mcp serve --read-only
$ sandpit mcp serve --http 127.0.0.1:8765 --tools sandbox_list,sandbox_exec,exec_output
```

### sandpit mcp status

Show the MCP servers of a sandbox and their state.

```text
sandpit mcp status SANDBOX [--check] [flags]
```

Status shows the MCP gateway of a sandbox, and the MCP servers that the
sandbox can use, with their state:

  - ready: the gateway is connected to the server.
  - starting: the gateway connects to the server, or starts its helper
    sandbox.
  - stopped: the gateway has no connection yet. It connects at the first
    request of the agent.
  - failed: the server stopped with an error. ERROR tells why.
  - needs_approval: the definition waits for "sandpit mcp approve".
  - needs_login: the server needs "sandpit mcp login".
  - denied: the network policy denies the server.
  - disabled: the definition is off.

TOOLS is the number of tools that agents can use. HELPER is the helper
sandbox of a local server. The error texts come from the servers, so
status shows them as escaped text.

For a stopped server, LAST RESULT is the last known state and its time,
for example from "sandpit mcp tools". TOOLS and ERROR are then of that
time. With --check, the gateway connects to each server now, which can
take up to 30 seconds. The sandbox must run.

Options:

| Option | Description |
| --- | --- |
| `--check` | Connect to each server now. |

Examples:

```console
$ sandpit mcp status claude-my-app
$ sandpit mcp status claude-my-app --check
```

### sandpit mcp tools

List the MCP tools of a sandbox.

```text
sandpit mcp tools SANDBOX [--server NAME] [flags]
```

Tools lists the tools of the MCP servers of a sandbox that runs. The
gateway connects to each server to list its tools, which can take up to
30 seconds. TOOL is the name that the agent sees, with the prefix of the
server. ALLOWED is no for a tool that --allow-tool or --deny-tool of the
definition blocks.

When a server gives no tools, the command tells why on standard error.

The tool names and descriptions come from the MCP servers, so they are
untrusted. Tools shows them as escaped text, and cuts long descriptions.
Use --format json to see the full descriptions.

Options:

| Option | Description |
| --- | --- |
| `--server STRING` | List only the tools of this MCP server. |

Examples:

```console
$ sandpit mcp tools claude-my-app
$ sandpit mcp tools claude-my-app --server github
```

### sandpit move

Move a sandbox to another host.

```text
sandpit move NAME HOST [--name NEW] [--workspace PATH] [--drop-mounts] [--backend B] [--keep] [--start|--no-start] [--force] [flags]
```

Move copies the sandbox NAME from the daemon of the CLI to the daemon of
HOST. Then it removes the sandbox on the source. The source is the daemon
of --host, SANDPIT_HOST or sandpit host use. HOST is the name of a saved
host (see sandpit host ls), the URL of a saved host, or local for the
daemon on this computer. Move needs the admin scope on both daemons.

Move first asks the target if it can take the sandbox. When the target
finds a problem, move stops and changes nothing. Then move stops the
sandbox, copies it to the target and removes it on the source. When the
copy fails, move starts the sandbox on the source again. The sandbox on
the target starts when it ran on the source. --start and --no-start
change this. With --keep, the sandbox stays on the source, stopped.

These parts move: the disk of the sandbox, the template when the target
does not have it, the labels, the network rules of the sandbox and the
published ports. The sandbox gets a new ID. A sandbox in clone mode
becomes mountless, and keeps the history of the clone.

The folders of the host do not move. A sandbox in direct or review mode
uses the same workspace path on the target, or --workspace PATH. The folder
must exist on the target. Copy it first, for example with git push or
rsync. The extra mounts must also exist on the target. --drop-mounts
leaves them out.

Secret values and OAuth logins never move. The target uses its own
secrets for the services and the custom secrets of the sandbox. Set them
on the target host. A sandbox can have secrets in its own scope. Move
removes these secrets with the sandbox on the source, so move shows their
names and asks first.

The checkpoints of the sandbox do not move. Move removes them with the
sandbox on the source, so move asks first when you made some of them. To
keep them, use --keep.

--force does not ask. With --no-input, move stops and shows the command
with --force.

The CLI connects to HOST with the saved credentials of the host.
SANDPIT_TOKEN, SANDPIT_TLS_BUNDLE and SANDPIT_HEADERS are only for the
source daemon.

Options:

| Option | Description |
| --- | --- |
| `--allow-sensitive-folders` | Accept a workspace or a mount on the target that is the home folder of the user, that holds it, or that has keys or logins. |
| `--backend STRING` | Backend of the sandbox on the target (default: the backend of the sandbox). |
| `--drop-mounts` | Leave out the extra mounts of the sandbox. |
| `--force` | Do not ask before move removes the secrets and the checkpoints of the sandbox on the source. |
| `--keep` | Keep the sandbox on the source, stopped. |
| `--name STRING` | Name of the sandbox on the target (default: the same name). |
| `--no-start` | Do not start the sandbox on the target. |
| `--start` | Start the sandbox on the target (default: when it ran on the source). |
| `--workspace STRING` | Workspace on the target host for direct and review mode: an absolute path of a folder that exists there (default: the same path). |

Examples:

```console
$ sandpit move claude-my-app build
$ sandpit --host build move claude-my-app local
$ sandpit move claude-my-app build --workspace /home/me/src/my-app
$ sandpit move claude-my-app build --keep --no-start
```

### sandpit tui

Open the terminal dashboard.

```text
sandpit tui [flags]
```

Tui opens a dashboard in the terminal. The dashboard has these tabs:
  1. Sandboxes: the sandboxes with their state and their use of CPU and
     memory. The CPU use is a percentage of the CPUs of the sandbox.
  2. Approvals: the requests that wait for an answer.
  3. Network: the network log of all the sandboxes.
  4. Secrets: the names, the scopes and the kinds of the secrets. The
     dashboard never shows a value.
  5. Templates: the templates on the host.
  6. System: the information, the health, the disk use and the settings of
     the daemon.
The events of the daemon update the dashboard live. Each list keeps at most
1000 rows.

Keys in the Sandboxes tab:
  - Up and Down, or k and j: select a sandbox.
  - n: create a sandbox. A form asks for the agent, the folder, the mode,
    the name and the template. The tab shows the progress, and then offers
    to attach. C cancels the create.
  - Enter: show the details of the selected sandbox.
  - a: attach to the agent session of the selected sandbox.
  - c: attach too, but an agent that does not run goes on with its last
    conversation, as sandpit run --continue does.
  - t: open a shell in the selected sandbox.
  - e: open the selected sandbox in an editor, as sandpit editor open does.
  - s: start the selected sandbox.
  - S: stop the selected sandbox.
  - x: remove the selected sandbox. The dashboard asks first.

The details of a sandbox have these parts: Info, Network, Ports, Changes
and MCP. Left and Right, or h and l, go to the previous or the next part.
In the Info part, the keys a, c, t, s and S work as in the Sandboxes tab. The
Network part shows the network log of the sandbox, and has the keys of the
Network tab. In the Ports part, p publishes a port and x removes one. Esc
closes the details. With --sandbox, the dashboard shows the details of that
sandbox first.

The Changes part lists the changes of a sandbox in review mode:
  - Enter: show the patch of the selected change.
  - Space: select the change for apply and discard. * selects all or none.
  - a: apply the selected changes to the host. The dashboard asks first.
  - d: discard the selected changes. The dashboard asks first.
The MCP part lists the MCP servers with their state and their last error,
and shows the command that approves or logs in to a server. Enter connects
to the servers and checks them.

Keys in the Approvals tab:
  - Enter or o: allow the selected request once.
  - s: allow the request for its sandbox. A request for kits cannot be
    allowed for its sandbox.
  - A: allow the request always. The dashboard shows the warning and asks
    first. An SSH signature or a browser request cannot be allowed always.
  - d: deny the request.

Keys in the Network tab:
  - a: allow the host and port of the selected record for its sandbox.
  - A: allow the host and port for all the sandboxes.
  - d: deny the host and port for its sandbox.
  - D: deny the host and port for all the sandboxes.
  - f: stop or start the follow of new records.
  - b: show only the blocked records, or all the records.
Before it adds a rule, the dashboard shows the exact rule and asks. The
rule has no wildcard. A DNS query, a connection to a host port of a kit,
an MCP call or a blocked secret does not give a rule.

Keys in the Secrets tab:
  - n: set a new secret. A form asks for the name, the scope and the value.
  - Enter or s: set the value of the selected secret.
  - x: remove the selected secret. The dashboard asks first.
The form does not show the value: it shows one mask character for each
character. Type the value or paste it. The dashboard overwrites the value
after it sends it. Esc closes the form and sends nothing. While a form is
open, all keys go to the form, and only Ctrl-C quits. A secret from a
credential helper takes no value.

Keys in the Templates tab:
  - p: pull a template. A form asks for the image reference. The tab shows
    the progress of the pull, and of the template operations of other
    clients.
  - x: remove the selected template. The dashboard asks first. A template
    that a sandbox uses cannot be removed.

The System tab reads the daemon when the dashboard starts and when you
press r. Up and Down, or k and j, scroll the text.

An attach or a shell gives the terminal to the session. Press Ctrl-P Ctrl-Q
to go back to the dashboard. The session keeps running. A stopped sandbox
starts first. The setting detach_keys changes these keys.

The key e gives the terminal to sandpit editor open for a short time. It
can ask to add the Include line to ~/.ssh/config. It waits for Enter after
a warning, after an error, and when ~/.ssh/config does not have the
Include line. Press Enter to go back to the dashboard. With no --editor,
the dashboard uses VS Code if it is on this computer, else Cursor.

Keys in all tabs:
  - Tab and Shift-Tab, or 1 to 9: go to a tab.
  - /: filter the rows. Enter keeps the filter, and Esc clears it.
  - r: read the data again.
  - ?: show all the keys.
  - q or Ctrl-C: quit.

The dashboard needs a terminal. It does not start with --no-input. Set
NO_COLOR to a value that is not empty, or set TERM=dumb, to show the
dashboard with no colours.

Options:

| Option | Description |
| --- | --- |
| `--editor STRING` | The editor of the key e: code, cursor, code-insiders, codium, windsurf or zed; the default is the first of these on this computer. |
| `--refresh DURATION` | Time between two reads of the CPU and memory use (at least 500ms). The default is `2s`. |
| `--sandbox STRING` | Show this sandbox first. |

## System

### sandpit cache

Manage the package caches that sandboxes share.

```text
sandpit cache
```

A package cache keeps the packages that a package manager downloaded, so that
another sandbox does not download them again. A sandbox gets a cache only when
you create it with --cache:

  sandpit create claude --cache npm,go

By default, only the sandboxes of the same project share a cache: the same
workspace folder, or the same Git repository with its worktrees. With
--cache-scope all, the sandboxes of all your projects share one cache.

WARNING: a sandbox can write to its caches. A bad program in one sandbox can
change a package in the cache, and another sandbox can then run that package.
Use a cache only for sandboxes that you trust to the same degree. Use
--cache-scope all only when you trust each project that uses it.

Only one running sandbox at a time can use a cargo, maven or gradle cache.

### sandpit cache ls

List the package caches.

```text
sandpit cache ls
```

Aliases: `list`.

### sandpit cache prune

Remove the package caches that no sandbox has.

```text
sandpit cache prune [flags]
```

Prune removes the package caches that no sandbox has. With --all, it also
removes the caches of stopped sandboxes. It never removes a cache that a
running sandbox uses. It asks first.

The filter until=TIME selects only the caches with a last use before TIME. TIME
is an age such as 24h or 7d, or a date such as 2026-05-01.

Options:

| Option | Description |
| --- | --- |
| `-a, --all` | Also remove the caches of stopped sandboxes. |
| `--dry-run` | Show what prune would remove, and remove nothing. |
| `--filter FILTER` | Remove only the caches with a last use before a time: until=TIME. |
| `-f, --force` | Do not ask for a confirmation. |

Examples:

```console
$ sandpit cache prune --dry-run
$ sandpit cache prune --all --filter until=30d
```

### sandpit cache rm

Remove package caches and their files.

```text
sandpit cache rm ID...
```

Aliases: `remove`.

Rm removes package caches and their files. Stop the sandbox first when it uses
the cache. A sandbox that has the cache gets an empty one at its next start.
Remove a cache when you think that a sandbox put a bad package in it.

Examples:

```console
$ sandpit cache rm npm-0123456789abcdef
```

### sandpit completion

Generate the autocompletion script for the specified shell.

```text
sandpit completion
```

Generate the autocompletion script for sandpit for the specified shell.
See each sub-command's help for details on how to use the generated script.

### sandpit completion bash

Generate the autocompletion script for bash.

```text
sandpit completion bash
```

Generate the autocompletion script for the bash shell.

This script depends on the 'bash-completion' package.
If it is not installed already, you can install it via your OS's package manager.

To load completions in your current shell session:

	source <(sandpit completion bash)

To load completions for every new session, execute once:

#### Linux:

	sandpit completion bash > /etc/bash_completion.d/sandpit

#### macOS:

	sandpit completion bash > $(brew --prefix)/etc/bash_completion.d/sandpit

You will need to start a new shell for this setup to take effect.

Options:

| Option | Description |
| --- | --- |
| `--no-descriptions` | Disable completion descriptions. |

### sandpit completion fish

Generate the autocompletion script for fish.

```text
sandpit completion fish [flags]
```

Generate the autocompletion script for the fish shell.

To load completions in your current shell session:

	sandpit completion fish | source

To load completions for every new session, execute once:

	sandpit completion fish > ~/.config/fish/completions/sandpit.fish

You will need to start a new shell for this setup to take effect.

Options:

| Option | Description |
| --- | --- |
| `--no-descriptions` | Disable completion descriptions. |

### sandpit completion powershell

Generate the autocompletion script for powershell.

```text
sandpit completion powershell [flags]
```

Generate the autocompletion script for powershell.

To load completions in your current shell session:

	sandpit completion powershell | Out-String | Invoke-Expression

To load completions for every new session, add the output of the above command
to your powershell profile.

Options:

| Option | Description |
| --- | --- |
| `--no-descriptions` | Disable completion descriptions. |

### sandpit completion zsh

Generate the autocompletion script for zsh.

```text
sandpit completion zsh [flags]
```

Generate the autocompletion script for the zsh shell.

If shell completion is not already enabled in your environment you will need
to enable it.  You can execute the following once:

	echo "autoload -U compinit; compinit" >> ~/.zshrc

To load completions in your current shell session:

	source <(sandpit completion zsh)

To load completions for every new session, execute once:

#### Linux:

	sandpit completion zsh > "${fpath[1]}/_sandpit"

#### macOS:

	sandpit completion zsh > $(brew --prefix)/share/zsh/site-functions/_sandpit

You will need to start a new shell for this setup to take effect.

Options:

| Option | Description |
| --- | --- |
| `--no-descriptions` | Disable completion descriptions. |

### sandpit daemon

Start, stop and check the daemon.

```text
sandpit daemon
```

### sandpit daemon install

Install the daemon as a service of your user, and start it.

```text
sandpit daemon install [--linger] [flags]
```

Install makes the daemon start at each login, and starts it now:

  - Linux: the systemd user unit sandpitd.service. When a package gave the
    unit, install enables it. Else install writes the unit to
    ~/.config/systemd/user. It does not change a unit that you wrote.
  - macOS: a launchd agent in ~/Library/LaunchAgents.
  - Windows: the start-up entry "Sandpit Daemon" of your user.

The service needs no administrator rights, and it is never a service of
root. When the daemon runs in the background already, install stops it and
the service starts a new one. The sandboxes keep running. A second install
changes nothing, or writes the new path of the daemon after it moved.

On Linux, systemd stops the daemon and the sandboxes when your last session
ends. With --linger, they keep running after you log out. Use it on a
server.

The service does not get the variables of your shell. Install refuses to
work when SANDPIT_CONFIG_DIR, SANDPIT_DATA_DIR, SANDPIT_STATE_DIR or
SANDPIT_RUNTIME_DIR is set. On macOS, this is also true for XDG_CONFIG_HOME,
XDG_DATA_HOME, XDG_STATE_HOME and XDG_RUNTIME_DIR, when they give another
folder than the default. On a system with no service manager, for example in
a container, use "sandpit daemon start".

Options:

| Option | Description |
| --- | --- |
| `--linger` | Keep the daemon and the sandboxes running after you log out (Linux with systemd). |

Examples:

```console
$ sandpit daemon install
$ sandpit daemon install --linger
```

### sandpit daemon log-level

Show or change the level of the daemon log.

```text
sandpit daemon log-level [LEVEL]
```

Log-level changes the level of the daemon log: debug, info, warn or error. A
level also has the messages of the higher levels. With no LEVEL, the command
prints the present level.

The level applies at once and until the daemon stops. The daemon starts again
with the level of its flag -log-level, which is info by default. The log can
have the names of hosts and of files at each level.

Examples:

```console
$ sandpit daemon log-level debug
$ sandpit daemon logs --follow
$ sandpit daemon log-level info
```

### sandpit daemon logs

Show the daemon log.

```text
sandpit daemon logs [--follow] [--tail N] [flags]
```

Logs shows the log of the daemon. In a terminal, each line has the time, the
level, the message and the attributes. In a pipe or a file, logs writes the
lines of the log file, which are JSON. --format json always gives the JSON
lines, and --format table always gives the text.

The daemon starts a new log file at 10 MiB and keeps two old files. Logs
shows the old files first.

With systemd, also see: journalctl --user -u sandpitd.

Options:

| Option | Description |
| --- | --- |
| `-f, --follow` | Wait for new lines. |
| `-n, --tail N` | Show only the last N lines (0 shows all). |

### sandpit daemon reload

Make the daemon read its settings and policy again.

```text
sandpit daemon reload
```

Reload makes the daemon read these files again, and shows the result of
each part:

  - settings.yaml, with the event sinks
  - policy.yaml
  - the organisation policy
  - the definitions of the MCP servers

A part with an error keeps its old state, and the other parts reload. An
event sink with an error is disabled, and the other sinks run. When a part
has an error, the exit code is 1.

Some settings apply only when the daemon starts. When one of them has a new
value, reload tells its name and how to restart the daemon.

Reload also works for the daemon of another host (--host). On Linux and
macOS, the signal SIGHUP does the same, and then only the daemon log has
the result.

Examples:

```console
$ sandpit daemon reload
```

### sandpit daemon restart

Restart the daemon (the sandboxes keep running).

```text
sandpit daemon restart [flags]
```

Restart stops sandpitd as "sandpit daemon stop" does, and starts it as
"sandpit daemon start" does. With no daemon, it only starts one. Use it
after an update, after a change of a setting that the daemon reads only at
its start, and for a daemon that does not answer.

The sandboxes and the agents in them keep running. "sandpit run" and
"sandpit attach" connect to the new daemon again.

Options:

| Option | Description |
| --- | --- |
| `--timeout DURATION` | How long to wait for the new daemon. The default is `30s`. |

### sandpit daemon start

Start the daemon.

```text
sandpit daemon start [flags]
```

Start starts sandpitd. When the per-user service of the daemon is
installed, start uses the service manager:

  - Linux: the systemd user unit sandpitd.service, with
    "systemctl --user start sandpitd".
  - macOS: the launchd agent io.github.itbm-labs.sandpit.sandpitd in
    ~/Library/LaunchAgents, with "launchctl bootstrap" and "launchctl
    kickstart".

Else start runs sandpitd in the background, with its output in the daemon
log. On Windows, the start-up entry "Sandpit Daemon" starts the daemon only
at login, so start also runs sandpitd in the background. Start waits until
the daemon answers.

"sandpit daemon install" and the desktop app install the service. A package
or "make install" can also install the systemd user unit.

Start and stop manage only the local daemon of this user, at the socket in
the runtime folder (SANDPIT_RUNTIME_DIR). They refuse another --host or
SANDPIT_HOST.

Options:

| Option | Description |
| --- | --- |
| `--timeout DURATION` | How long to wait for the daemon. The default is `30s`. |

### sandpit daemon status

Show if the daemon runs.

```text
sandpit daemon status
```

### sandpit daemon stop

Stop the daemon (the sandboxes keep running).

```text
sandpit daemon stop
```

Stop stops sandpitd. The sandboxes keep running, and the next daemon
finds them again.

When systemd or launchd runs the daemon as a per-user service, stop uses
the service manager. Else stop asks the daemon to stop over the API (POST
/v1/system/shutdown), and waits until the daemon process ends. A daemon
that does not answer, that does not have this call, or that does not end
in 15 seconds, gets a signal: stop finds its process in the PID file of
the runtime folder. Windows has no signal for this, so there stop ends the
process (TerminateProcess), but only when its program is sandpitd.exe.

An update can change the default runtime folder. Stop then also finds the
daemon of the earlier version, which runs with the earlier folder.

### sandpit daemon uninstall

Remove the service of the daemon.

```text
sandpit daemon uninstall
```

Uninstall removes the service that "sandpit daemon install" or the desktop
app made. The daemon then does not start at login. With systemd and launchd,
uninstall also stops the daemon. The sandboxes keep running, and your
settings, secrets and templates stay.

A systemd unit that a package installed, or that you wrote, stays on the
disk. Uninstall only turns it off. Lingering also stays as it is.

### sandpit df

Show the disk usage of templates, sandboxes, checkpoints and caches.

```text
sandpit df [flags]
```

Df shows the disk space that Sandpit uses on the host.

--verbose also shows each template, the volumes of kits, and the state, the disk
limit and the last use of each sandbox. It helps to find what you can remove:

  sandpit prune                 the stopped sandboxes
  sandpit template prune        the files of pulls that stopped
  sandpit template prune --all  the templates that no sandbox uses
  sandpit template cache prune  the build cache
  sandpit cache prune           the package caches that no sandbox has
  sandpit checkpoint rm         a checkpoint of a sandbox
  sandpit task rm               a task, its results and its sandboxes
  sandpit kit volumes prune     the volumes of sandboxes that you removed

Options:

| Option | Description |
| --- | --- |
| `-v, --verbose` | Show each template and volume, and details of the sandboxes. |

### sandpit doctor

Check the host for Sandpit.

```text
sandpit doctor [flags]
```

Doctor checks that the host can run sandboxes: gVisor (runsc), the
newuidmap and newgidmap helpers, subordinate IDs, user namespaces, the
Ubuntu AppArmor restriction, /dev/kvm, the Windows Hypervisor Platform,
Git and the Git remote helper git-remote-sandpit, the free disk space, the
settings, the daemon, the backends, the resource limits, the organisation
policy, the secret store, the secrets, the registry mirror, the proxy and
the SSH agent of the host. Each check shows ok, warn, fail or info, and a hint.

The last line tells what new sandboxes are, for example "Ready: new
sandboxes are microVMs (libkrun)." Doctor returns exit code 1 when a check
fails or when new sandboxes do not work.

A check fails only when you use the part. You use the backend of new
sandboxes and the backends of your sandboxes. A missing part of another
backend gives an info line. For example, a computer with KVM needs no
runsc. When no daemon runs, the settings and /dev/kvm tell doctor which
backend a daemon selects.

With --json, doctor prints a list of checks. The field "id" of a check
does not change in a later version, so use it in scripts.
See docs/troubleshooting.md for the IDs.

For a bug report, --format markdown prints the text for the bug form, and
--bundle writes an archive with the result of doctor, the versions, the
settings with no secrets, the last lines of the logs and the states of the
sandboxes. Both replace secrets, the name of the user, the names of the
sandboxes and private paths. Doctor sends nothing: look at the result, and
share it yourself. With these flags, the exit code does not tell the result
of the checks.

With --isolation, doctor starts two small sandboxes and tries to leave the
first one as root: it looks for the files, the servers and the kernel of this
computer, the metadata address of a cloud, the other sandbox, a blocked host
and the value of a secret. It prints a table with pass or fail for each
check, and removes the sandboxes. Exit code 1 tells that a check failed. The
result "skip" tells that a check could not prove something. See "Check the
isolation yourself" in docs/security.md.

The libkrun backend needs /dev/kvm, libkrun, the guest kernel (libkrunfw)
and the guest tools of the Sandpit release. The daemon checks them, and
the "backend libkrun" line shows the result. On Linux, the backend auto
selects libkrun when it works, else gVisor. On macOS, the daemon has only
the vz backend. Doctor fails when the daemon does not have the default
backend, for example the backend setting vz on Linux.

On macOS, doctor does not do the checks of runsc, newuidmap, newgidmap,
the subordinate IDs, the user namespaces, AppArmor and /dev/kvm. These
checks are for the Linux backends. The "backend vz" line shows if the vz
backend works.

On Windows, the daemon has only the openvmm backend: OpenVMM on the
Windows Hypervisor Platform (WHP). Doctor does not do the checks of the
Linux backends there. The "whp" line shows if the hypervisor runs. The
"backend openvmm" line shows if the daemon can boot a test VM in the jail
of a helper. The "openvmm", "guest kernel" and "jail" lines show the
openvmm.exe program, the guest kernel and the jail that the daemon uses.
The "pipe" line shows the named pipe of the daemon and the user of the
daemon. The release puts git-remote-sandpit.exe next to sandpit.exe as a
copy, because Windows has no symbolic links for all users.

Clone mode needs git on the host, and git-remote-sandpit in PATH: git
fetch runs it for a remote with a sandpit:: URL. The release packages and
make install add it as a link to sandpit. A missing helper gives a
warning, because only clone mode needs it.

The "disk space" line shows the free space of the disk with the data
folder: the templates and the disks of the sandboxes. Below 10 GiB it is a
warning. When the disk is full, it is a failure: a sandbox cannot start.

The "settings" lines show an error in settings.yaml, each value that is out
of its limits, and each key that Sandpit does not know, with its line
number. Such a key has no effect.

The "notifications" line shows which program tells you that an agent needs
you: the desktop app, the daemon, or only an attached terminal.

The "mirror" line shows if new sandboxes pull container images through
the registry mirror of the daemon, the size of its cache, and if the
mirror uses the registry credentials of the host. The mirror is not
available when its cache does not open. Then the daemon log tells why.

The "network log" line is there only when the daemon could not write some
records of the policy log to the disk. These records are lost.

A "sandbox" line names a sandbox that cannot start before a repair, for
example because the daemon stopped before the create finished, or because
the daemon cannot read the state file of the sandbox. The hint tells what
to do.

The SSH agent check shows the socket that the daemon forwards to sandboxes,
where the daemon found it, and the public keys of the agent. Give a
fingerprint or a comment of a key to run or create with --ssh-key. The
daemon does not read SSH_AUTH_SOCK. When the shell uses another agent,
the hint has the command that sets ssh_agent.socket.

On a remote host (--host), the host checks are for the server, so doctor
runs only the checks of the connection: the daemon, the versions of the
CLI and the daemon, the transport, the scope of the credentials and, for a
tcp:// host, the end dates of the client certificate and of the server
certificate. A certificate that ends in less than 14 days gives a warning.
Run sandpit doctor on the server for the host checks.

Options:

| Option | Description |
| --- | --- |
| `--backend STRING` | Backend of the sandboxes of --isolation (the default is the backend of new sandboxes). |
| `--bundle STRING` | Write the diagnostics for a bug report to this new .tar.gz file, with no secrets. |
| `--format STRING` | Output format: table, json, or markdown for a bug report. The default is `table`. |
| `--isolation` | Start two small sandboxes, and check that the first one cannot reach this computer, the other sandbox, blocked hosts and secrets. |

### sandpit host

Save remote daemons and select the current daemon.

```text
sandpit host
```

Host saves remote daemons with a name, so that --host NAME selects them.
The CLI keeps the name and the URL of each host in the file hosts.yaml in
the configuration folder. It keeps the token, the client bundle and the
values of the extra headers of each host in the keychain, never in the file.

The CLI selects the daemon in this order: --host, then SANDPIT_HOST, then
the current host of "sandpit host use". With none of them, it uses the
local daemon. The name "local" always selects the local daemon.

SANDPIT_TOKEN, SANDPIT_TLS_BUNDLE and SANDPIT_HEADERS replace the saved
credentials of a host.

### sandpit host add

Save a remote daemon with its credentials.

```text
sandpit host add NAME [URL] [--scope SCOPE | --token-stdin | --bundle FILE] [--header HEADER]... [flags]
```

Add saves a remote daemon with the name NAME. Then --host NAME selects it.
Add checks the connection to the daemon.

For an ssh:// URL, add makes a token on the server. It runs this command
on the server through ssh, with your SSH key:

  sandpit --host local token create TOKEN-NAME --scope SCOPE --format json

The token name is the name of this computer, "-" and NAME. Add keeps the
token in the keychain. It never shows the token. The default scope is run.
A run token with no roots makes only sandboxes with no workspace. To give
a token with roots, make it on the server with "sandpit token create NAME
--scope run --root PATH", and give it to add with --token-stdin.
--token-stdin reads the token from stdin. In a terminal, add asks for the
token with no echo.

For a tcp:// daemon, give the client bundle file of
"sandpit system tls client create" with --bundle FILE ("-" reads stdin).
The URL is optional: the bundle has it. On Unix, only you can have access
to the file (mode 0600). After add, delete the file.

For an https:// URL, the daemon is behind a tunnel or a reverse proxy, which
sends the requests to the HTTP listener of the daemon (remote.http.listen).
An http:// URL is only for this computer, for example for an SSH tunnel.
Make a token on the server with "sandpit token create NAME --scope run".
Add asks for the token with no echo. When the server in front of the daemon
needs extra headers, give the name of each one with --header. Add asks for
the values, and keeps them in the keychain. With no terminal, add reads
stdin: the token on the first line, then one value on each line, in the
order of the --header flags.

The server in front of an https:// daemon can read the token and all the
data. Use a run token there, or an admin token only when you trust that
server like the computer of the daemon.

The name has 1 to 64 characters: a to z, 0 to 9, ".", "_" and "-". It
starts with a letter or a digit, and it is not "local".

Options:

| Option | Description |
| --- | --- |
| `--bundle STRING` | The client bundle file of a tcp:// daemon ("-" reads stdin). |
| `--header STRING` | The name of an extra header for the server in front of an https:// daemon; add asks for the value (repeat for more headers). |
| `--scope STRING` | The scope of the token that add makes over ssh: read, run or admin (default run). |
| `--token-stdin` | Read the token from stdin; do not make a token on the server of an ssh:// daemon. |

Examples:

```console
$ sandpit host add build ssh://me@build.example.com
$ sandpit host add build ssh://me@build.example.com --scope admin
$ ssh me@build.example.com sandpit token create laptop --scope run --root /srv/work -q | sandpit host add build ssh://me@build.example.com --token-stdin
$ sandpit host add lab --bundle sandpit-tls-laptop.json
$ sandpit host add home https://sandpit.example.com --header CF-Access-Client-Id --header CF-Access-Client-Secret
$ sandpit host add tunnel http://127.0.0.1:7780
```

### sandpit host ls

List the saved hosts.

```text
sandpit host ls
```

Aliases: `list`.

Ls lists the saved hosts. The column CURRENT marks the current host of
"sandpit host use". AUTH tells how the CLI logs in: with a token, with a
token and extra headers (token+headers), or with a client certificate and a
token (tls). TOKEN is the name of the token on the server. --format json
also has the names of the headers. Ls never shows a credential.

### sandpit host rm

Remove saved hosts and their credentials.

```text
sandpit host rm NAME...
```

Aliases: `remove`.

Rm removes saved hosts, and their credentials from the keychain. When the
current host goes, the local daemon becomes the current host.

Rm does not revoke the token on the server. To revoke it, run this command
on the server: sandpit token rm TOKEN (see the column TOKEN of
"sandpit host ls").

### sandpit host use

Select the daemon of commands with no --host.

```text
sandpit host use NAME|local
```

Use makes a saved host the current host. Commands with no --host and no
SANDPIT_HOST then use it. "sandpit host use local" selects the local daemon
again.

### sandpit reset

Remove all sandboxes, reset the policy and empty the registry mirror.

```text
sandpit reset [flags]
```

Reset removes all sandboxes and their disks. It removes your rules, the
approval rules and the env rules, and sets the balanced preset. It also
empties the cache of the registry mirror, and removes the build cache and the
package caches that sandboxes share. It first stops the tasks, because a task
makes new sandboxes. Secrets, templates and the results of the tasks stay.

Reset asks first. The question gives the changes of review mode that are not
applied, the work in clone mode that is not on the host, and the checkpoints
that you made. This work is lost with the disks.

The conversations of the agents stay, in the history on this computer. Reset
first copies the conversations of the running sandboxes there. To remove
them, run: sandpit history prune --all

With --all, it removes everything: also the templates, the secrets, the
settings, the conversations in the history, the user service of the daemon
and the folders of Sandpit, as sandpit uninstall does.

Options:

| Option | Description |
| --- | --- |
| `--all` | Remove everything of Sandpit, as sandpit uninstall does. |
| `-f, --force` | Do not ask for a confirmation. |

### sandpit settings

Show and change the settings of the daemon.

```text
sandpit settings
```

Settings shows and changes the settings file of the daemon, settings.yaml. A
key has the name of its group and its own name, for example
approvals.timeout. "sandpit settings ls" shows all keys.

A change keeps the comments and the other keys of the file. Sandpit checks
the new value first, and it does not write a file that the daemon cannot
read. Then the daemon reads the file again: you do not have to reload or
restart it. Some keys apply only when the daemon starts, and the command
tells you about them.

The commands also work for the daemon of another host (--host), when your
token has the scope admin. A key that names a program or a file of that
host, or that opens the host to other computers, changes only on the host
itself.

Examples:

```console
$ sandpit settings ls
$ sandpit settings set resources.memory 8GiB
$ sandpit settings unset resources.memory
$ sandpit settings edit
```

### sandpit settings edit

Change the settings file in your editor.

```text
sandpit settings edit
```

Edit opens a copy of the settings file in the editor of $VISUAL or $EDITOR.
With none of them, it uses nano or vi, or Notepad on Windows. When you close
the editor, Sandpit checks the copy, writes it to the settings file and
makes the daemon read it.

When the copy has an error, Sandpit shows the error and asks if you want to
edit the copy again. The settings file does not change until the copy is
good. When you change nothing and the settings file has an error, edit shows
the error and returns exit code 125. An editor that runs in its own window
must wait until you close the file, for example "code --wait".

Edit works only on the computer of the daemon, because the API does not give
the passwords and the tokens of the file.

Examples:

```console
$ sandpit settings edit
$ VISUAL="code --wait" sandpit settings edit
```

### sandpit settings get

Print the value of a setting.

```text
sandpit settings get KEY
```

Get prints the value of one key that the daemon uses. A list has one item on
each line. A map and a list of entries, for example event_sinks, are YAML.

For the local daemon, the output has the full value, also a password in the
URL of the upstream proxy. For the daemon of another host, the output does
not have the passwords and the tokens.

Examples:

```console
$ sandpit settings get approvals.timeout
$ sandpit settings get agents.claude
```

### sandpit settings ls

List the settings with their values.

```text
sandpit settings ls [KEY...] [flags]
```

Ls lists the keys of the settings file with the values that the daemon uses.
SOURCE is the place of the value:

  file          the settings file sets the key
  default       no place sets the key
  environment   a variable of the daemon, for example HTTPS_PROXY
  organisation  the organisation policy does not permit another value

Give a KEY or the name of a group, for example resources, to see only these
keys. When the daemon does not run, the list has only the values of the file
and the defaults.

The table hides the password of the upstream proxy, and it shows only the
names of the event sinks and of the driver plug-ins. The output of --format
json has the full values. For the daemon of another host, no output has the
passwords and the tokens.

Options:

| Option | Description |
| --- | --- |
| `--changed` | Leave out the keys with the source default. |
| `--wide` | Also show the default, when a change applies, and a description. |

Examples:

```console
$ sandpit settings ls
$ sandpit settings ls approvals mcp.helper --wide
$ sandpit settings ls --changed
```

### sandpit settings path

Print the path of the settings file.

```text
sandpit settings path
```

Path prints the path of the settings file on the computer of the daemon. The
file does not exist until something changes a setting.

### sandpit settings set

Change a setting.

```text
sandpit settings set KEY {VALUE... | --value-stdin} [flags]
```

Set writes the value of one key to the settings file, and makes the daemon
read the file again.

Give the items of a list as more than one VALUE. Put -- before a VALUE that
starts with "-". A list of entries, for example event_sinks, is one VALUE in
YAML or JSON. For a long value, use "sandpit settings edit".

A VALUE on the command line stays in the history of your shell, and the other
users of this computer can see it in the list of the processes. So for a value
with a password, for example the URL of a proxy, use --value-stdin: the
command then reads the VALUE from stdin. In a terminal, it asks for the VALUE
with no echo.

An entry of a map has its name after the key, for example
credentials.rate_limits.anthropic. An entry of agents has the keys template
and version: agents.claude.version. The key agents.claude is the template.

Options:

| Option | Description |
| --- | --- |
| `--value-stdin` | Read the VALUE from stdin, or ask for it with no echo in a terminal. |

Examples:

```console
$ sandpit settings set approvals.enabled true
$ sandpit settings set resources.memory 8GiB
$ sandpit settings set hooks.start /usr/local/bin/one /usr/local/bin/two
$ sandpit settings set agents.claude registry.example.com/team/claude-code:1
$ sandpit settings set event_sinks '[{"name": "local", "type": "jsonl", "path": "/home/me/events.jsonl"}]'
$ sandpit settings set network.upstream_proxy --value-stdin
```

### sandpit settings unset

Remove a setting from the file, so that its default applies.

```text
sandpit settings unset KEY...
```

Unset removes one or more keys from the settings file, and makes the daemon
read the file again. Then the defaults of the keys apply. KEY can also be a
group, for example approvals: then unset removes each key of the group.

Examples:

```console
$ sandpit settings unset resources.memory
$ sandpit settings unset approvals agents.claude
```

### sandpit setup

Prepare this computer for the first sandbox, step by step.

```text
sandpit setup [--yes | --no-input] [--agent NAME] [--preset PRESET] [flags]
```

Setup prepares this computer, step by step:

  - host: look for problems that stop the sandboxes. Show the command that
    corrects each problem, and offer to run it.
  - service: install the daemon as a service of your user, and start it.
  - proxy: when your shell uses a proxy, give it to the daemon. A service
    does not get the variables of your shell.
  - linger: on a Linux server, keep the sandboxes after you log out.
  - preset: select the network access of the sandboxes.
  - credentials: find your API keys, and offer to import each one.
  - agent: select an agent, and log in or set its key.
  - template: prepare the template of the agent.
  - completion: turn on the completion of the commands in your shell.
  - updates: turn on a hint when there is a new version of Sandpit. This is
    off by default, because it asks GitHub one time each day.
  - test: start a small sandbox, and remove it.

At the end, setup shows the next command. You can run setup again at any
time: it shows what is good already, and asks only about the rest. Ctrl-C
stops setup, and the finished steps stay.

Setup runs a command with sudo only after it shows the full command and you
answer yes. Do not run setup itself with sudo.

In a script, use one of these flags:

  - --yes: take the default answer of each question. This selects the agent
    that fits this computer, and can download its template (about 450 MB).
    Setup does not run a command with sudo.
  - --no-input: ask nothing, and change only what a flag selects. Setup
    installs and starts the service, and keeps the preset. Setup also works
    like this when it has no terminal.

With --fix, setup also runs the commands that correct the host and does not
ask. They use sudo, which must then need no password.

The exit codes are:

  - 0: each step is good, is skipped, or waits for you ("todo").
  - 1: a step failed, or this computer cannot run a sandbox.
  - 125: a flag is wrong, or setup cannot start.
  - 130: you pressed Ctrl-C.

Options:

| Option | Description |
| --- | --- |
| `--agent STRING` | The agent to prepare, for example claude, or none. |
| `--check-updates` | Ask GitHub for a new version one time each day, and show a hint (updates.check). |
| `--completion` | Turn on the completion of the commands in your shell. |
| `--fix` | Run the commands that correct this computer, also with sudo, and do not ask. |
| `--import` | Import each API key that setup finds, also the GitHub token. |
| `--linger` | Keep the daemon and the sandboxes running after you log out (Linux with systemd). |
| `--preset STRING` | The network preset: allow-all, balanced or deny-all. |
| `--skip STRING` | Steps to skip: host, service, proxy, linger, preset, credentials, agent, template, completion, updates, test. |
| `-y, --yes` | Take the default answer of each question. |

Examples:

```console
$ sandpit setup
$ sandpit setup --yes
$ sandpit setup --no-input --agent claude --preset balanced
$ sandpit setup --no-input --fix --linger --import --agent codex
$ sandpit setup --skip completion,test
```

### sandpit system

Show daemon and host information.

```text
sandpit system
```

### sandpit system dial-stdio

Connect stdin and stdout to the daemon, for a client over SSH.

```text
sandpit system dial-stdio [--socket PATH] [flags]
```

Dial-stdio connects its stdin and its stdout to the socket of the daemon
on this computer. A client with --host ssh://USER@SERVER runs
"sandpit system dial-stdio" on the server through ssh, for each connection.
You do not run this command yourself.

The default socket is the remote socket of the daemon (sandpitd-remote.sock
in the runtime folder). The daemon makes it when the setting remote.ssh is
on, which is the default. Each request on the remote socket needs a token.
When remote.ssh is off, dial-stdio uses the local socket of the daemon,
which needs no token. --socket selects another socket.

Dial-stdio ignores --host and SANDPIT_HOST, so a remote host cannot chain
to another host. It connects only to a daemon of the same user, or of root.
It refuses to run in a terminal.

To let an SSH key run only this command, put this text before the key in
~/.ssh/authorized_keys on the server:

  command="sandpit system dial-stdio",restrict

Options:

| Option | Description |
| --- | --- |
| `--socket STRING` | The socket of the daemon (the default is the remote socket, or the local socket when remote.ssh is off). |

### sandpit system events

Show the events of the daemon as they occur.

```text
sandpit system events [flags]
```

Events shows the events of the daemon as they occur, one JSON object on
each line. It waits for new events until you stop it with Ctrl+C. When the
connection breaks, it connects again and continues after the last event.

With --format sandpit (the default), each line is one event of the events
API (GET /v1/events). With --format ocsf, each line is one OCSF 1.10.0
record, for a SIEM (GET /v1/events?format=ocsf). See docs/network-policy.md
for the OCSF mapping.

Use --type to show only some event types. You can give --type more than one
time, or give a list with commas. The event types are:

  sandbox.state, network.decision, approval.requested, approval.resolved,
  alert, operation, port.state, port.listen, ssh.signature, review,
  oauth.browser, oauth.login, oauth.refresh, token, kit.phase, ssh.session,
  mcp.server, org.policy, display.connected, display.disconnected,
  agent.state, notification.

Options:

| Option | Description |
| --- | --- |
| `--format STRING` | Output format: sandpit or ocsf. The default is `sandpit`. |
| `--sandbox STRING` | Show only the events of this sandbox. |
| `--type STRING` | Show only events of this type (more than one time, or a list with commas). |

Examples:

```console
$ sandpit system events
$ sandpit system events --type network.decision --type alert --sandbox claude-my-app
$ sandpit system events --format ocsf >> sandpit.ocsf.jsonl
```

### sandpit system info

Show daemon and host information.

```text
sandpit system info
```

### sandpit system plugins

List the backend driver plug-ins and their state.

```text
sandpit system plugins
```

Plugins lists the driver plug-ins of the setting drivers.plugins, with
their state. Each plug-in adds a backend with its name. Use that name with
--backend, or as the setting backend.

The state is running, failed or disabled. The ERROR column tells why a
plug-in does not run. The daemon writes the output of each plug-in to
plugins/NAME.log in its data folder. The daemon reads drivers.plugins only
when it starts: restart the daemon after you change it.

-q writes only the names. --format json writes the full list, with the
full SHA-256 digests.

Examples:

```console
$ sandpit system plugins
$ sandpit --format json system plugins
```

### sandpit system profile

Record a performance profile of the daemon for a bug report.

```text
sandpit system profile [cpu|heap|goroutine] [--seconds N] [-o FILE] [flags]
```

Profile records a profile of the daemon and writes it to a file. Attach the
file to a bug report about a daemon that is slow, or that uses too much CPU
time or memory. The kinds are:

  - cpu (the default): the functions that use the CPU, for 30 seconds.
    --seconds gives another time, 1 to 120. Do the slow work during this
    time.
  - heap: the functions that use memory.
  - goroutine: what each thread of the daemon does now. Use it for a daemon
    that hangs.

The file has names of functions of the daemon, and counts. It has no
secrets, no names of sandboxes and no data of yours. To read it, use
"go tool pprof FILE".

The default file is sandpit-KIND-DATE-TIME.pprof in the current folder.
Profile never writes over a file. "-o -" writes the profile to stdout.

Only the local socket of the daemon gives a profile. For a daemon on another
computer, run the command there.

Options:

| Option | Description |
| --- | --- |
| `-o, --output STRING` | The profile file (default sandpit-KIND-DATE-TIME.pprof; "-" writes to stdout). |
| `--seconds N` | The time of a cpu profile, 1 to 120. The default is `30`. |

Examples:

```console
$ sandpit system profile
$ sandpit system profile cpu --seconds 10
$ sandpit system profile heap -o heap.pprof
```

### sandpit system sinks

List the event sinks and set their credentials.

```text
sandpit system sinks
```

Sinks shows the event sinks: the places outside the daemon that get a copy
of the daemon events. The setting event_sinks gives your sinks. The
organisation policy can add sinks. You cannot change or remove a sink of
the organisation policy.

An otlp or http sink can send credential headers, for example an
Authorization header. Set them with "sandpit system sinks credential".

### sandpit system sinks credential

Set the credential headers of an event sink.

```text
sandpit system sinks credential NAME [--header HEADER]... [--value-stdin | --remove] [flags]
```

Credential sets the credential headers that the event sink NAME sends with
each request, for example an Authorization header or the API key of a
collector. Only sinks of type otlp and http send headers. The daemon keeps
the values in its secret store. No command shows a value.

Give the name of each header with --header. With no --header, the command
sets the header Authorization. In a terminal, the command asks for the
value of each header with no echo. Else, or with --value-stdin, it reads
one line for each header from stdin, in the order of the --header flags.
The command line never holds a value, so the value is not in the shell
history or the process list.

A new credential replaces all headers of the old credential. The sink uses
it at its next send. --remove removes the credential.

The credential belongs to the sink that "sandpit system sinks ls" shows
with the name. A sink of the organisation policy can also get a
credential: the organisation policy holds no secrets. An organisation sink
and a sink of the settings with the same name have separate credentials,
so a credential never goes to the endpoint of the other sink.

Options:

| Option | Description |
| --- | --- |
| `--header STRING` | The name of a credential header, for example Authorization (repeat it for more headers). |
| `--remove` | Remove the credential of the sink. |
| `--value-stdin` | Read the values from stdin, one line for each header. |

Examples:

```console
$ sandpit system sinks credential siem
$ sandpit system sinks credential siem --header Authorization --header X-Scope-OrgID
$ printf 'Bearer %s\n' "$TOKEN" | sandpit system sinks credential siem --value-stdin
$ sandpit system sinks credential siem --remove
```

### sandpit system sinks ls

List the event sinks and their state.

```text
sandpit system sinks ls
```

Aliases: `list`.

Ls lists the event sinks with their state. The sinks of the organisation
policy come first. SOURCE is org for a sink of the organisation policy, and
settings for a sink of the setting event_sinks.

The state is ok, failing or disabled. ERROR tells why the last send failed,
or why the sink is disabled. DELIVERED counts the records that the sink
sent. DROPPED counts the events that the sink lost because its queue was
full. FAILED counts the sends that failed. QUEUED is the number of events
that wait.

-q writes only the names. --format json writes the full list. No output
holds a credential value.

Examples:

```console
$ sandpit system sinks ls
$ sandpit --format json system sinks ls
```

### sandpit system tls

Show the TLS listener and make client bundles.

```text
sandpit system tls
```

TLS shows the TLS listener of the daemon, and makes client bundles for it.
A client on another computer connects to the listener with
--host tcp://HOST:PORT, a client certificate and a token. The settings
remote.tls.listen and remote.tls.names turn the listener on.

### sandpit system tls client

Make client bundles for the TLS listener.

```text
sandpit system tls client
```

### sandpit system tls client create

Make a client certificate and a token in a bundle file.

```text
sandpit system tls client create NAME --scope SCOPE [--expires TIME] [--root PATH]... [-o FILE] [flags]
```

Create makes a token and a client certificate for the TLS listener of the
daemon. It writes them, with the private key and the CA certificate of the
daemon, to a bundle file with the mode 0600. The daemon does not keep the
key or the token value.

The default file is sandpit-tls-NAME.json in the current folder. Create
never writes over a file. "-o -" writes the bundle to stdout.

Copy the file to the client computer over a safe channel. On the client,
run "sandpit host add HOST --bundle FILE", then delete the file on both
computers. When the settings give your own client CA, the daemon cannot
sign a certificate.

Options:

| Option | Description |
| --- | --- |
| `--expires STRING` | The time until the token stops, for example 12h, 30d or never (default 90d). |
| `-o, --output STRING` | The bundle file (default sandpit-tls-NAME.json; "-" writes to stdout). |
| `--root STRING` | A host folder that a run token can use as a workspace or a mount (repeat for more). |
| `--scope STRING` | The scope of the token: read, run or admin (required). |

Examples:

```console
$ sandpit system tls client create laptop --scope run --root /srv/work
$ sandpit system tls client create ci --scope read -o ci.json
```

### sandpit system tls info

Show the remote access of the daemon: the remote socket, the TLS listener and the HTTP listener.

```text
sandpit system tls info
```

Info shows the remote access of the daemon: the remote socket for clients
over SSH, the HTTP listener, the TLS listener, its names, the SHA-256 fingerprint of the CA
certificate, the SHA-256 fingerprint of the server certificate and the
expiry of the server certificate. Compare the CA fingerprint with the one
in the client bundle. Compare the server fingerprint with the certificate
that the listener shows to a client.

### sandpit uninstall

Remove all sandboxes, templates, secrets, settings and data.

```text
sandpit uninstall [flags]
```

Uninstall removes all that Sandpit keeps for your user:

  - the sandboxes, their disks and their checkpoints
  - the templates, the kits and their volumes, and the registry mirror
  - the package caches, and the tasks and their results
  - the secrets, also the ones in the keychain
  - the settings, the agent files, the policy, the API tokens and the
    saved hosts
  - the conversation history and the token counts
  - the user service of the daemon, and the Include line of sandpit editor
    in ~/.ssh/config
  - the logs, and the folders of Sandpit

It shows the list and asks one question. --dry-run shows the list only.

The folders of your projects stay. The programs of Sandpit stay too: the
command tells how to remove them. When a variable such as SANDPIT_DATA_DIR
names a folder, only the files of Sandpit in it go, and the user service
stays, because it can belong to the daemon of the default folders.

It also works with files that belong to your subordinate IDs, which "rm"
cannot remove.

Options:

| Option | Description |
| --- | --- |
| `--dry-run` | Show what goes, and remove nothing. |
| `-f, --force` | Do not ask for a confirmation. |

Examples:

```console
$ sandpit uninstall --dry-run
$ sandpit uninstall
```

### sandpit upgrade

Install the latest version of Sandpit on this computer.

```text
sandpit upgrade [--check | --rollback] [--restart] [flags]
```

Upgrade asks GitHub for the latest release of Sandpit, and updates this
computer when the release is newer. The request has no data about you or
about this computer.

The way of the update depends on the install:

  - The installer script or the tarball: upgrade downloads the new version,
    checks its signature and its SHA-256, and exchanges the folder of the
    programs in one step. The old version stays next to it, and
    "sandpit upgrade --rollback" goes back.
  - The .deb or .rpm package: upgrade downloads the new package, checks it
    and shows the command that installs it. In a terminal, upgrade also
    offers to run the command. With the apt or dnf repository of Sandpit,
    "apt upgrade" and "dnf upgrade" also install new versions.
  - Another way, for example Homebrew or winget: upgrade shows the command
    or the steps.

The sandboxes keep running during an update. The daemon uses the old version
until it starts again. Upgrade asks before it starts the daemon again. The
terminals that are open in the sandboxes then connect again. When the new
daemon does not start, upgrade puts the old version of a tarball back.

Upgrade checks the signature with the public key of the project, which is in
the release builds, or with the program cosign. It does not install a
release with no good signature.

To see a hint when there is a new version, set the key updates.check. The
hint is off by default.

Options:

| Option | Description |
| --- | --- |
| `--check` | Only tell if there is a newer version. |
| `--restart` | Start the daemon again after the update, and do not ask. |
| `--rollback` | Go back to the version before the last update (only an install from the tarball). |

Examples:

```console
$ sandpit upgrade --check
$ sandpit upgrade
$ sandpit upgrade --restart
$ sandpit upgrade --rollback
```

### sandpit usage

Show the tokens and the estimated cost of the agents.

```text
sandpit usage [flags]
```

Usage shows how many tokens the agents used, and what they cost.

The gateway of Sandpit counts the tokens in the answers of the model APIs. It
stores only numbers and names, and no text of a request or an answer. The
numbers stay after you remove a sandbox. INPUT has no tokens of the cache of
the provider, and OUTPUT includes the reasoning.

COST is an estimate. It comes from the price table of Sandpit and from
usage.prices in settings.yaml. The invoice of the provider can be different.
A request with the login of a subscription has tokens and no cost.

--since takes a time such as 24h or 7d, a date such as 2026-01-31, or "all".
Sandpit counts in whole hours and keeps the numbers for 400 days.

Options:

| Option | Description |
| --- | --- |
| `--by STRING` | One line for each: sandbox, agent, model or day. The default is `sandbox`. |
| `--json` | Print the usage as JSON (the same as --format json). |
| `--sandbox STRING` | Count only this sandbox (a name or an ID; the sandbox can be removed already). |
| `--since STRING` | The start of the time: 24h, 7d, a date such as 2026-01-31, or all. The default is `30d`. |

Examples:

```console
$ sandpit usage
$ sandpit usage --since 24h --by model
$ sandpit usage --by day --sandbox claude-my-app
$ sandpit usage --since all --json
```

### sandpit usage budget

Show or change the budget of a sandbox.

```text
sandpit usage budget NAME [flags]
```

Budget shows the budget of a sandbox and its use. With an option, it changes
the budget.

A budget has a limit for the tokens, for the estimated cost, or for both. The
tokens include those of the cache. Sandpit sends an alert when the agent used
80% and 100% of the budget. With --action block, Sandpit then also refuses
more requests to the model APIs, and the agent shows the reason. An answer
that already started goes on, so the use can be a bit over the budget.

A cost budget counts only requests with an API key and a known price. For the
login of a subscription, use --tokens.

An option changes only its part of the budget. The budget of a sandbox wins
over usage.budget in settings.yaml, which applies to each other sandbox.

Options:

| Option | Description |
| --- | --- |
| `--action STRING` | What happens after the budget: alert or block. |
| `--cost FLOAT64` | The largest estimated cost in US dollars; 0 means no limit. |
| `--none` | No budget for this sandbox, also when the settings have one. |
| `--period STRING` | When the budget starts again: day, month or total (never). |
| `--reset` | Use the budget of the settings again. |
| `--tokens STRING` | The largest number of tokens, for example 500k or 20M; 0 means no limit. |

Examples:

```console
$ sandpit usage budget claude-my-app
$ sandpit usage budget claude-my-app --tokens 20M --period day
$ sandpit usage budget claude-my-app --cost 10 --action block
$ sandpit usage budget claude-my-app --none
```

### sandpit version

Show the versions of the CLI and the daemon.

```text
sandpit version
```
