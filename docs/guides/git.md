# Work with Git

This guide helps you to select how an agent works with your Git repository.
Then it shows how to get the commits, push a branch, and use hooks, SSH keys
and signed commits.

## Select a mode

| Mode | Where the changes go | Use it when |
| --- | --- | --- |
| Direct (the default) | Into your folder, at once. | You work together with one agent, and you look at the changes with `git diff`. |
| Worktree (`--worktree BRANCH`) | Into a new folder with its own branch. | You want to continue your work while an agent works. |
| Clone (`--mode clone`) | Into a clone in the sandbox. You get the commits with `git fetch`. | Your repository must stay as it is until you merge, or your project is large and file access is slow. |
| Review (`--mode review`) | Into a layer over your folder. You accept each change with `sandpit apply`. | You do not trust the task, or the agent makes no commits. |

The mode is fixed when you make the sandbox. In direct mode, the agent can
also change `.git`, so it can change or delete commits that you did not push.

## Clone mode

1. Go to the top folder of the repository. Commit the changes that the agent
   needs, because a clone has only commits:

   ```console
   $ cd ~/src/my-app
   $ sandpit run claude --mode clone
   ```

   For files that Git does not track, add `--include .env`. For your changes
   that are not committed, add `--include-uncommitted`.

2. Let the agent work, and tell it to commit. Then see the result:

   ```console
   $ sandpit diff claude-my-app --stat
    README.md | 1 +
    new.txt   | 1 +
    2 changes, 2 insertions(+)
   The clone has 1 commit of the branch main, after the commit 430f92a75214.
   The clone also has 1 file that is not committed. To merge it with Git, commit it in the sandbox first.
   ```

3. Read the commits, and merge them:

   ```console
   $ git fetch sandpit-claude-my-app
   $ git log -p main..sandpit-claude-my-app/main
   $ git merge sandpit-claude-my-app/main
   ```

4. Stop the sandbox, and remove it. `sandpit rm` asks first when the clone has
   work that is not on the host:

   ```console
   $ sandpit stop claude-my-app
   $ sandpit rm claude-my-app
   ```

## A worktree for each agent

```console
$ sandpit run claude --worktree fix-parser
$ sandpit run codex --worktree new-api
```

Sandpit makes the folder `my-app.worktrees/fix-parser` next to your
repository, and a branch with the same name. The commits are in your
repository at once. After you merge the branch, remove the sandbox, the
worktree and the branch:

```console
$ git merge fix-parser
$ sandpit stop claude-fix-parser
$ sandpit rm --worktree claude-fix-parser
```

`sandpit rm --worktree` removes nothing when work is lost, for example a file
that is not committed.

The sandbox can write the Git directory of the main repository. When you do
not want this, use clone mode.

## Review mode

```console
$ sandpit run claude --mode review
$ sandpit diff claude-my-app
$ sandpit apply claude-my-app src/parser.go
```

Then commit on the host. In this mode, `git mv` of a folder fails, because a
rename cannot go from your folder to the layer. Tell the agent to use `mv`,
and then `git add -A`.

## Push a branch

The safest way is to push from the host, after you read the commits. The
sandbox then needs no credentials.

To let the agent push over HTTPS:

1. Set a GitHub token. Use a fine-grained token for one repository, because
   the agent can do all that the token permits:

   ```console
   $ sandpit secret set github
   ```

2. Use an `https://` remote. The gateway adds the token to the requests, and
   the sandbox never gets it. In clone mode, the clone has the remote `origin`
   of your repository.

For another Git server, see
[Git over HTTPS](../credentials.md#git-over-https).

## Use an SSH key

SSH agent forwarding lets a sandbox sign with a key of your SSH agent. The
private key stays on the host.

1. Add the key to your SSH agent, and find its fingerprint:

   ```console
   $ ssh-add -l
   $ sandpit doctor
   ```

2. Make the sandbox with this key only:

   ```console
   $ sandpit run claude --ssh-agent --ssh-key ~/.ssh/id_ed25519.pub
   ```

3. Allow SSH to the server:

   ```console
   $ sandpit policy allow network github.com:22 --sandbox claude-my-app
   ```

4. Answer the question for each signature in a second terminal:

   ```console
   $ sandpit approvals --follow
   ```

For an unattended agent, `--ssh-confirm=false` turns the questions off. The
agent can then use the key at any time while the sandbox runs.

## Sign commits

With the same forwarding, Git in the sandbox can sign commits with the SSH
key. Run these commands in the sandbox:

```console
$ git config --global gpg.format ssh
$ git config --global user.signingkey "key::$(ssh-add -L | head -n 1)"
$ git config --global commit.gpgsign true
```

A signature then tells that the agent had your permission. It does not tell
that you read the commit. To sign only what you read, let the agent commit
with no signature. Then sign its commits on the host:

```console
$ git switch -c fix-parser sandpit-claude-my-app/main
$ git rebase --force-rebase -S main
```

GPG agent forwarding does not exist. Use an SSH key, or sign on the host.

## Hooks

A Git hook is a program that runs on your host. Sandpit thus removes a hook
that somebody adds while a sandbox runs, and restores a changed hook. This is
also so when you run `pre-commit install` on the host:

```console
$ sandpit guard ls
ID           SANDBOX         ACTION    WHAT                                       LAST
g-e829f73d   claude-my-app   removed   /home/me/src/my-app/.git/hooks/pre-commit  just now
$ sandpit guard show g-e829f73d
$ sandpit guard restore g-e829f73d
```

Read the hook before you restore it. In clone mode, hooks of the agent stay in
the clone.

## When it does not work

| What you see | What to do |
| --- | --- |
| `git: 'remote-sandpit' is not a git command` | Put the link `git-remote-sandpit` in `PATH`. See [A fetch from a sandbox in clone mode fails](../troubleshooting.md#a-fetch-from-a-sandbox-in-clone-mode-fails). |
| `Invalid cross-device link` | See [A rename fails in review mode](../troubleshooting.md#a-rename-fails-in-review-mode). |
| `CONNECT tunnel failed, response 403` | The policy blocks the Git server. See [Network rules](network-rules.md). |
| `Permission denied (publickey)` | See [SSH agent forwarding does not work](../troubleshooting.md#ssh-agent-forwarding-does-not-work). |
| `Sandpit removed the Git hook` | See [Hooks](#hooks). |

## More information

- [Workspaces](../workspaces.md): each mode, with its limits.
- [Protected Git paths](../workspaces.md#protected-git-paths): what Sandpit
  checks in `.git`.
- [SSH agent forwarding](../credentials.md#ssh-agent-forwarding): keys and
  approvals.
