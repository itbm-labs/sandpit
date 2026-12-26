# Parallel agents and pull requests

This page explains how to run one prompt in more than one sandbox at the same
time, how to compare the results, and how to open a pull request with the best
one. It also explains how to open a pull request with the work of any sandbox.

- A **task** is a prompt that runs with one or more agents, one or more
  times, in the background. Each run is an **attempt**. An attempt has a
  sandbox of its own, and its commits do not go into your repository while the
  task runs. So the attempts do not see each other.
- `sandpit pr` makes a Git branch from the work of a sandbox, shows it to you,
  and pushes it with your own Git credentials after your yes. The sandbox
  never gets these credentials.

## A complete example

This example asks two agents, two times each, to fix a test. It then compares
the four results, takes the best one, and opens a pull request.

1. Store the API keys of the agents, if you did not do this before:

   ```console
   $ sandpit secret set anthropic
   $ sandpit secret set openai
   ```

2. Go to your repository, and make sure that your changes are in a commit. The
   attempts start from the commit of `HEAD`:

   ```console
   $ cd ~/src/my-app
   $ git status
   ```

3. Start the task:

   ```console
   $ sandpit task run -n 2 --agent claude,codex --name fix-login \
       --check "npm ci && npm test" \
       "The login test fails when the password has a space. Find the cause, fix it, and add a test."
   Task fix-login has 4 attempts from the commit 4f2a9c1b7e.
   See the results with: sandpit task ls fix-login
   Follow an attempt with: sandpit task logs -f fix-login 1
   ```

   The command returns at once. The daemon runs the attempts in the
   background. You can close the terminal. When the last attempt ended, you
   get one [notification](agent-status.md#notifications).

4. Compare the attempts:

   ```console
   $ sandpit task ls fix-login
   Task:       fix-login
   Prompt:     The login test fails when the password has a space. Find the cause, fix it, and add a test.
   Repository: /home/me/src/my-app at 4f2a9c1b7e
   Check:      npm ci && npm test

   #   AGENT    STATE       TIME    COMMITS   FILES   LINES     CHECK        SANDBOX       BRANCH
   1   claude   succeeded   4m12s   1         2       +18 -3    passed       fix-login-1   -
   2   codex    succeeded   3m5s    1         1       +2 -1     failed (1)   fix-login-2   -
   3   claude   succeeded   6m40s   2         5       +97 -41   passed       fix-login-3   -
   4   codex    running     2m50s   -         -       -         -            fix-login-4   -
   ```

5. Read the output of an attempt, and the output of its check:

   ```console
   $ sandpit task logs fix-login 1
   $ sandpit task logs --check fix-login 2
   ```

6. Read the changes of an attempt. Then compare two attempts with each other:

   ```console
   $ sandpit task diff fix-login 1
   $ sandpit task diff fix-login 1 3
   ```

7. Open a pull request with the work of the best attempt:

   ```console
   $ sandpit pr fix-login-1 --branch fix-login
   ```

   `sandpit pr` takes the saved result of the attempt. It shows the commits and
   the files, then asks you. When you answer `y`, it pushes the branch and opens
   the pull request. When you want
   only a local branch, use this command in place of `sandpit pr`:

   ```console
   $ sandpit task pick fix-login 1 --branch fix-login
   $ git merge fix-login
   ```

8. Remove the task, its results and its sandboxes. The branch stays:

   ```console
   $ sandpit task rm fix-login
   ```

## Run a task

`sandpit task run` has these important options:

| Option | What it does |
| --- | --- |
| `-n`, `--count` | The number of attempts for each agent. A task has at most 16 attempts. |
| `--agent` | One agent, or a list with commas. The default is `claude`. |
| `--check` | A shell command that runs in each sandbox after its agent, for example the tests. |
| `--parallel` | The largest number of attempts of this task that run at the same time. |
| `--timeout` | The time limit of the agent, and also of the check. The default is 2 hours, and the maximum is 24 hours. |
| `--mode` | `clone` (the default) or `review`. See [What an attempt sees](#what-an-attempt-sees). |
| `--keep-running` | Does not stop the sandboxes after the end. |
| `--wait` | Waits for the end, then prints the comparison. The command has the exit code 1 when no agent succeeded, or when no attempt passed the check. |

To read a long prompt from a file, use `-` as the prompt:

```console
$ sandpit task run -n 3 - < prompt.md
```

Arguments after `--` go to the agent. For all options, see
[sandpit task run](cli.md#sandpit-task-run).

The agent runs with no terminal, so it cannot ask you a question. In the
prompt, tell it what to do when something is not clear. The agent has all its
tools in the sandbox. The [network policy](network-policy.md) and the
[secrets](credentials.md) apply, as for each other sandbox.

### What an attempt sees

| Mode | The files of the attempt | Commits of the agent |
| --- | --- | --- |
| `clone` | A clone of your repository at the commit of `HEAD`. It does not have the files that are not in a commit. | They are in the result. |
| `review` | Your folder as it is now, with the files that are not in a commit. The writes stay in the sandbox. | The result has the files, but not the commits. |

In clone mode, all the attempts of a task start from the same commit, also
when you make a new commit before the last attempt starts. In review mode, an
attempt sees the changes that you make in your folder while it runs. So do not
work in the folder until the task ends.

When you start the task in a subfolder of the repository, the agent and the
check run in the same subfolder, also in a clone. In clone mode, the commit of
`HEAD` must have this subfolder.

An attempt can read your repository, also in clone mode (at
`/run/sandbox/source`). So Sandpit does not get the commits of an attempt into
your repository while an attempt of the task runs, also when the setting
[`clone.auto_fetch`](configuration.md#keys) is on. The task keeps the results in
a folder of its own. When you run `sandpit task pick`, `sandpit pr` or
`git fetch` for one attempt before the end of the task, the attempts that run
can read that work. To compare the agents, wait until the task ends.

A task needs a Git repository. It never changes your files.

### Attempts that run at the same time

Each attempt needs the CPU and the memory of a sandbox. So the daemon runs
only some attempts at the same time, and the others wait in the state
`queued`. The limit is for all tasks together. The default is half of the
CPUs of the host, from 1 to 4. To change it, set `tasks.parallel` in
[`settings.yaml`](configuration.md):

```yaml
tasks:
  parallel: 6
```

To give each attempt less memory, use `--memory` and `--cpus`. To share the
downloads of the package managers between the attempts, use a
[package cache](package-caches.md).

### The states of an attempt

| State | Meaning |
| --- | --- |
| `queued` | The attempt waits for its turn. |
| `starting` | The daemon makes and starts the sandbox. |
| `running` | The agent works. |
| `saving` | The daemon copies the result from the sandbox. |
| `checking` | The command of `--check` runs. |
| `succeeded` | The agent ended with the exit code 0. The check can pass or fail. |
| `failed` | The agent ended with an error or at its time limit, the sandbox did not start, or you removed the sandbox before the agent ended. `sandpit task ls TASK` shows the error. |
| `stopped` | You stopped the attempt. |

A failed attempt can also have a result: the work until the error.

When the daemon stops, the sandboxes run on. The next daemon goes on with the
attempts. The guest keeps the last 256 KiB of the output for the log. When an
agent writes more while no daemon runs, a line in the log tells that some lines
can be missing.

## Compare the results

- `sandpit task ls` lists the tasks. `sandpit task ls TASK` compares the
  attempts of one task. A `TASK` is a name or the start of an ID.
- `sandpit task logs TASK ATTEMPT` shows the output of the agent. With `-f`,
  it follows the output, also when the daemon restarts. With `--check`, it
  shows the output of the check. The daemon keeps at most 32 MiB of each
  output: the start and the end.
- `sandpit task diff TASK ATTEMPT` shows the changes as a patch.
  `sandpit task diff TASK ATTEMPT OTHER` compares the results of two attempts.
- The **Tasks** tab of [`sandpit tui`](tui.md#the-tasks-tab) and the
  [**Tasks** screen of the desktop app](desktop.md#tasks) show the comparison
  while the attempts run. In the app, you can also start a task and pick an
  attempt.

The daemon takes the result before it runs the check. So the files that a
check makes, for example a build folder, are not in the result. They stay in
the sandbox. The check runs
in the sandbox, with the rules of the sandbox. A check that passes does not
tell that the changes are correct or safe: the agent can change the tests. Read
the changes.

The daemon keeps the results until you remove the task, also when you remove a
sandbox. It keeps at most 200 tasks. `sandpit df` shows the space of all logs
and results.

## Take a result

`sandpit task pick TASK ATTEMPT` makes a branch in your repository. The
default name is `sandpit/` and the name of the sandbox. The branch has the
commits of the agent, and one more commit with the files that are not in a
commit. Pick does not change your files or the branch that you use.

To give the agent more work in the same sandbox, attach to the sandbox. The
saved result does not get this work. So tell `sandpit pr` to use the files that
the sandbox has now:

```console
$ sandpit attach fix-login-1
$ sandpit pr fix-login-1 --branch fix-login --from sandbox
```

When you then use the saved result for the same branch, the branch keeps this
newer work. `sandpit task pick` shows a warning. `sandpit pr` without
`--from sandbox` stops with an error and pushes nothing. To get the files of the
saved result, give another name with `--branch`.

With `--from sandbox`, the branch also has the files that the check made, when
Git does not ignore them. To leave out all files that are not in a commit, add
`--committed`.

## Stop and remove a task

- `sandpit task stop TASK` stops all the attempts that did not end.
  `sandpit task stop TASK ATTEMPT` stops one attempt. The logs and the
  sandboxes stay.
- `sandpit task rm TASK` removes the task, its logs, its results and its
  sandboxes. The branches that `sandpit task pick` and `sandpit pr` made stay.
  With `--force`, it asks no question and first stops the attempts that did not
  end.

## Open a pull request with the work of a sandbox

`sandpit pr` works for each sandbox with a Git repository, not only for the
sandboxes of a task:

```console
$ sandpit pr claude-my-app --branch fix-login
Repository: /home/me/src/my-app
Branch:     fix-login (is new)

1 commit after 4f2a9c1b7e:
  9b31c0de52 Accept a space in the password (Me)

  modified     src/login.js (+4 -3)
  modified     test/login.test.js (+14 -0)
2 files, +18 -3 lines
Title:  Accept a space in the password
Push:   fix-login to origin (https://github.com/example/my-app.git)
Push the branch and open a pull request? [y/N/d, d shows the patch]
```

The command does these steps:

1. It makes a branch in your repository from the work of the sandbox.

   | Workspace mode | What the branch has |
   | --- | --- |
   | `clone` | The commits of the agent, and one commit with the files that are not in a commit. |
   | `review` | One commit with the changes that wait for a review. |
   | `direct` | The commits after the branch started, and one commit with the files that are not in a commit. |

   For the sandbox of a task, the branch has the
   [saved result](#take-a-result) of the attempt.
2. It shows the commits and the changes that the pull request gets. Answer `d`
   to see the patch. When your local branch has commits that the remote does not
   have, the pull request gets these commits too. A warning tells you. The
   comparison uses the state of the remote at your last `git fetch`.
3. After your yes, it pushes the branch with your Git credentials. When you give
   `--base`, it checks first that the remote has this branch. If not, it pushes
   nothing. When Git must ask you for a login or for a host key, `sandpit pr`
   does not make this check, and a message tells you. Thus Git asks only one
   time, at the push. When the repository has no remote for the push, the
   command stops with an error, and the branch of step 1 stays. Add the remote,
   then run the command again.
4. It opens the pull request with [`gh`](https://cli.github.com), when `gh` is
   installed and has a login for the host. Else, it prints the URL of the page
   for a new pull request on GitHub, GitLab or Bitbucket.

When the agent made no commit, there is no good text for the title. Then
`sandpit pr` asks you for a title.

When the agent did more work, run the command again. The branch moves forward,
and an open pull request gets the new commits. `sandpit pr` never pushes with
force. When the remote branch has other commits, the push fails. Then give
another name with `--branch`.

These options are useful:

| Option | What it does |
| --- | --- |
| `--title`, `--body`, `--body-file` | Set the text of the pull request. The default comes from the commits. |
| `--message` | Sets the message of the commit with the files that are not in a commit. |
| `--base` | Sets the branch that gets the changes. The remote must have this branch. |
| `--draft` | Opens the pull request as a draft. |
| `--remote` | Selects the Git remote for the push, for example your fork. The URL of the remote must be HTTPS, SSH or an absolute path. |
| `--committed` | Leaves out the files that are not in a commit. |
| `--from` | For the sandbox of a task: `result` (the saved result) or `sandbox` (the files that the sandbox has now). |
| `--no-push` | Only makes the branch. With `--json`, the output also has the commits, the files, the remote and the warnings of the pull request. |
| `--expect` | Pushes only when the branch has this commit. |
| `--expect-remote` | Pushes only when the remote for the push has this URL. |
| `--expect-target` | Pushes only when the remote for the pull request has this URL. |
| `--yes` | Asks no question. Use it only when you trust the work. |

To let a program ask the question:

1. Run `sandpit --json pr` with `--no-push`.
2. Show the preview to the user. The preview is in the field `pull_request`.
3. After a yes, run the command again with `--yes` and with these values of the
   preview:
   - `--expect` with `work.commit`
   - `--expect-remote` with `pull_request.remote.url`
   - `--expect-target` with `pull_request.target.url`

Always give the three values. The agent can make new commits after the preview,
and in direct mode it can also change the remotes of the repository. The
[desktop app](desktop.md#pull-requests) works in this way.

`sandpit pr` works only with the daemon on your own computer, because your Git
credentials are there.

## Security

The work of an agent is untrusted data. These rules apply to `task pick`,
`task diff` and `pr`:

- The sandbox gets no Git credential, and it takes no part in the push. Git on
  the host does the push.
- An agent in direct mode can change the hooks and the configuration of your
  repository. So Sandpit runs no hook, no filter and no command of the
  repository. The push uses only your own Git configuration and the
  configuration of the system. When the repository changes the URL of a push or
  its credentials, `sandpit pr` ignores this and tells you.
- Git checks each object from a sandbox before the object goes into your
  repository. Sandpit changes only the one branch, and only forward. It never
  changes a branch that a work tree uses.
- `sandpit pr` warns you about files that a CI service or a tool on your
  computer can run, for example `.github/workflows/test.yml`. A CI service can
  run such a file with secrets when you push it. Read these files first.

Read the changes before you push or merge them, as for each other
contributor. See also [Security model](security.md#tasks-and-pull-requests).

## Limits

- A result has at most 1 GiB of new Git objects. A commit from review mode or
  direct mode has at most 2 GiB of changed files.
- The files of submodules and of other Git repositories in the workspace are
  not in a result. For a new commit in one of them, a result has only the ID
  of the commit. A warning names these folders. Push their commits to their own
  remotes, or copy the files with [`sandpit cp`](cli.md#sandpit-cp).
- Git LFS and other filters of a repository do not run on the host. In review
  mode and direct mode, a file with such a filter gives an error, so make the
  commit yourself. In clone mode, a result has only the pointer files of Git
  LFS, and their content stays in the sandbox. A warning names these files. Copy
  them with `sandpit cp` before you remove the sandbox.
- The kits and the worktrees of `sandpit run` do not work in a task.

## Use tasks from a program

The API has the same functions. See [Tasks and branches](api.md#tasks-and-branches).
