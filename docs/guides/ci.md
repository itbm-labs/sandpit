# Use Sandpit in CI and in scripts

This guide shows how to give an agent a task with nobody at the terminal: in a
script, in a CI job, or at a fixed time each night. The agent works in a
sandbox. You get its changes as commits or as a patch.

## Before you start

- The computer needs a running daemon. `sandpit doctor` must show no `fail`.
- The agent needs a credential. In a script, give it on stdin:

  ```console
  $ printf '%s' "$ANTHROPIC_API_KEY" | sandpit secret set anthropic --value-stdin
  ```

- Leave approvals off (this is the default). With approvals on, a connection
  to an unknown host waits until the time is over.

## Rules for a script

| Rule | Why |
| --- | --- |
| Add `--no-input` to each command. | The command then never waits for an answer. It stops, and shows the command that you must run. |
| Give each sandbox a `--name`. | The next commands need the name. |
| Give the task with `--prompt`. | The agent does one task with no terminal, and ends. |
| Use `--mode clone` or `--mode review`. | The agent cannot change the folder of the job. |
| Use `--json` for the output that a program reads. | The tables can change. |
| Remove the sandbox at the end, also after an error. | Its disk stays until you remove it. |

`sandpit run --prompt` returns the exit code of the agent:

| Code | Meaning |
| --- | --- |
| 0 | The agent ended with no error. This does not tell that its work is good, so run your tests. |
| 125 | An error of Sandpit: for example, a wrong option, or no connection to the daemon. The agent did not run, or Sandpit lost its session. |
| 126, 127 | The command in the sandbox cannot run, or does not exist. |
| 130, 143 | A signal stopped `sandpit run`: Ctrl-C, or SIGTERM from the CI system. |
| Other | The exit code of the agent. |

See [Exit codes of the CLI](../troubleshooting.md#exit-codes-of-the-cli).

## A script for one task

This script lets an agent work in a clone, and keeps the result as a branch:

```sh
#!/bin/sh
# nightly.sh: updates the dependencies of my-app in a sandbox.
set -eu
cd "$HOME/src/my-app"
name="nightly-$(date +%Y%m%d)"
trap 'sandpit stop "$name"' EXIT
sandpit run claude --no-input --name "$name" --mode clone \
  --prompt "Update the dependencies. Run the tests. Commit the result." </dev/null
```

At the stop, Sandpit brings the commits into your repository, in a branch of
the sandbox. Your own branches do not change:

```text
stop nightly-20261225: getting the commits of the sandbox
```

In the morning, read the commits, merge them and remove the sandbox:

```console
$ git log -p main..sandpit-nightly-20261225/main
$ git merge sandpit-nightly-20261225/main
$ sandpit rm nightly-20261225
```

## A job on a hosted runner

A usual Linux runner of GitHub can run Sandpit with the gVisor backend, which
needs no KVM. The tests of Sandpit run in this way. The job must prepare four
things before `sandpit daemon start`:

1. Install `uidmap`, which has `newuidmap` and `newgidmap`.
2. Give the user a range of 65536 IDs in `/etc/subuid` and `/etc/subgid`.
3. On Ubuntu, permit unprivileged user namespaces:

   ```console
   $ sudo sysctl -w kernel.apparmor_restrict_unprivileged_userns=0
   ```

4. Put `runsc` and `sandpit` in the `PATH`.

The example [ci-agent](../../examples/ci-agent/README.md) is a complete
workflow with these steps. It gives a task to Claude Code in review mode, and
keeps the changes as a patch that a person examines.

- The runner is a new computer for each job, so the job makes the template of
  the agent each time. To save this time, push your template to a registry,
  and use `--template`.
- Do not use the text of an issue or of a pull request as the task. Another
  person can write instructions for the agent into it.
- Do not give the job write access to the repository. Let a person apply the
  patch.

## At a fixed time on Linux

With a systemd user timer, the job runs when you are not logged in.

1. Save the script as `~/bin/nightly.sh`.

2. Write `~/.config/systemd/user/my-app-nightly.service`:

   ```ini
   [Unit]
   Description=Nightly agent for my-app
   Wants=sandpitd.service
   After=sandpitd.service

   [Service]
   Type=oneshot
   ExecStart=/bin/sh %h/bin/nightly.sh
   TimeoutStartSec=2h
   ```

   `TimeoutStartSec` stops a run that takes too long. When `sandpit` is not in
   `/usr/bin` or `/usr/local/bin`, add its folder to `[Service]`, for example
   `Environment=PATH=%h/.local/bin:/usr/local/bin:/usr/bin:/bin`.

3. Write `~/.config/systemd/user/my-app-nightly.timer`:

   ```ini
   [Unit]
   Description=Start the nightly agent for my-app

   [Timer]
   OnCalendar=*-*-* 02:30
   Persistent=true

   [Install]
   WantedBy=timers.target
   ```

4. Start the timer, and let your services run after you log out:

   ```console
   $ systemctl --user daemon-reload
   $ systemctl --user enable --now my-app-nightly.timer
   $ loginctl enable-linger "$(id -un)"
   ```

5. Start one run by hand, and read its output:

   ```console
   $ systemctl --user start my-app-nightly.service
   $ journalctl --user -u my-app-nightly.service
   ```

With cron, use this line. cron has a short `PATH`, so give the folder of
`sandpit`:

```text
30 2 * * * PATH=/usr/local/bin:/usr/bin:/bin sh $HOME/bin/nightly.sh >>$HOME/nightly.log 2>&1
```

## At a fixed time on macOS

Write `~/Library/LaunchAgents/com.example.my-app-nightly.plist`. Put your home
folder in place of `/Users/me`:

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>com.example.my-app-nightly</string>
  <key>ProgramArguments</key>
  <array><string>/bin/sh</string><string>/Users/me/bin/nightly.sh</string></array>
  <key>EnvironmentVariables</key>
  <dict><key>PATH</key><string>/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin</string></dict>
  <key>StartCalendarInterval</key>
  <dict><key>Hour</key><integer>2</integer><key>Minute</key><integer>30</integer></dict>
  <key>StandardOutPath</key><string>/Users/me/Library/Logs/my-app-nightly.log</string>
  <key>StandardErrorPath</key><string>/Users/me/Library/Logs/my-app-nightly.log</string>
</dict>
</plist>
```

Then load it:

```console
$ launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.example.my-app-nightly.plist
```

launchd runs this job only while you are logged in.

## What was tested

The script ran with the agent `shell` in place of Claude Code. systemd checked
the two unit files, but nobody let the timer run. Nobody ran the cron line and
the launchd file. If one of them is wrong, please
[tell us](../../SUPPORT.md).

## When it does not work

| What you see | What to do |
| --- | --- |
| `this command needs a confirmation` | Add the option that the hint names, for example `-f`. |
| `cannot connect to the Sandpit daemon` | Start it with `sandpit daemon start`. On a runner, do this in the same job. |
| The job hangs | An agent with no `--prompt` waits for a terminal. Add `--prompt`, and `</dev/null`. |
| The agent ends at once with a login error | Set the secret before `sandpit run`. |
| Packages do not install | Look for a blocked host with `sandpit policy log --decision deny`. See [Network rules](network-rules.md). |

## More information

- [SDKs](../sdks.md) and the [local API](../api.md): start sandboxes from a
  program.
- [Environment files](../environment-files.md): the sandbox of a project in one
  file, for `sandpit env up --yes`.
