# Your first run

This page takes you from the source code of Sandpit to the first change that
you apply. It uses a small image and a small script in place of an agent, so
you need no API key. The last part starts a real agent.

There is no release yet, so you build Sandpit from source. You need Linux on
x86-64 or Arm64. For other systems, see [Status](../status.md).

## The downloads

| Step | Download | Space on the disk |
| --- | --- | --- |
| Get the source code | 37 MB | 80 MB |
| Build: the Go modules | 98 MB | 1 GB, with the build cache of Go |
| Setup: gVisor | 65 MB, or 85 MB with no `zstd` | 0.3 GB |
| Test: the image `alpine:3.22` | 4 MB | 13 MB |
| Optional: Claude Code with its base template | about 440 MB | 1.9 GB |

These are the sizes for x86-64 on 25 December 2026. A later version can need
more or less.

## Build Sandpit

1. Install the tools. On Debian and Ubuntu:

   ```console
   $ sudo apt-get install build-essential git curl zstd uidmap
   ```

   On Fedora and RHEL, install `gcc`, `glibc-devel`, `make`, `git`, `curl`,
   `zstd` and `shadow-utils`.

2. Install [Go](https://go.dev/dl/). The file `go.mod` names the version.

3. Get the source code and build it:

   ```console
   $ git clone https://github.com/itbm-labs/sandpit.git
   $ cd sandpit
   $ make build
   ```

   The first build takes some minutes. The programs are then in the folder
   `bin`. Do not move this folder, because the daemon runs from it.

4. Add the folder to the `PATH` of this terminal:

   ```console
   $ export PATH="$PWD/bin:$PATH"
   ```

   To use `sandpit` in each new terminal, add the line to `~/.profile`, with
   the full path in place of `$PWD`.

## Set up your computer

This build has no files for microVMs. So gVisor isolates the sandboxes, also on
a computer with KVM.

1. Run setup in the same folder, as your own user and not with `sudo`:

   ```console
   $ sandpit setup
   ```

2. Answer the questions. Setup asks only the questions that your computer
   needs. You can run setup again at any time, and change each answer later.

   | Question | Answer for this page |
   | --- | --- |
   | A command that corrects a problem, for example the download of gVisor | Read the command, then type `y`. |
   | Start the daemon at each login, or keep it after you log out | Your choice. With `n`, the daemon still runs now. |
   | Write the proxy of your terminal to the settings | Press Enter for yes. |
   | Which hosts can the sandboxes open? | Press Enter for `balanced`. |
   | Import an API key that setup finds | Your choice. This page needs no key. |
   | Which agent do you want to prepare? | Type the number of `none`. |
   | Complete the commands with the Tab key | Your choice. |

3. Look at the end of the output. Setup starts a test sandbox and removes it:

   ```text
   ok    test: a sandbox started and ran a command in 2.1 seconds
   ```

   When a line starts with `fail`, see
   [When a step fails](#when-a-step-fails).

## Make a small project

1. Make a folder:

   ```console
   $ mkdir ~/hello-web
   $ cd ~/hello-web
   ```

2. Write the file `index.html`:

   ```html
   <h1>Helo, world</h1>
   ```

3. Write the file `agent.sh`. This script stands in for a coding agent. It
   changes a file, and it opens a web page:

   ```sh
   #!/bin/sh
   set -e
   echo "agent: correct index.html"
   sed -i 's/Helo/Hello/' index.html
   echo "agent: copy the title of https://example.com"
   wget -qO- https://example.com | grep -o '<title>.*</title>' > title.html
   echo "agent: done"
   ```

4. Make the script executable:

   ```console
   $ chmod +x agent.sh
   ```

## Run the script in a sandbox

1. Make a sandbox in review mode, and run the script in it:

   ```console
   $ sandpit run shell --name hello --mode review --template alpine:3.22 -- ./agent.sh
   ```

   The script stops, because the network policy blocks `example.com`:

   ```text
   agent: correct index.html
   agent: copy the title of https://example.com
   wget: server returned error: HTTP/1.1 403 Forbidden
   Sandbox hello has 2 changes that are not on the host. See them with: sandpit diff hello. Apply them with: sandpit apply hello
   The agent ended. Sandbox hello still runs. Stop it with: sandpit stop hello
   Sandpit blocked 1 host in this session:
     example.com:443 (1 time). To allow it, run: sandpit policy allow network example.com:443 --sandbox hello
   ```

   On gVisor, a warning can also say that features such as `docker` work only
   partly. This page does not use them.

2. Look at the decisions of the network policy:

   ```console
   $ sandpit policy log --sandbox hello
   ```

   The rule `preset:default-deny` denied the connection: no rule of the preset
   `balanced` allows this host.

3. Allow the host for this sandbox only:

   ```console
   $ sandpit policy allow network example.com:443 --sandbox hello
   ```

4. Run the script again in the same sandbox:

   ```console
   $ sandpit exec hello ./agent.sh
   ```

   Now the last line is `agent: done`.

## Review and apply the changes

1. Look at your own file. It did not change:

   ```console
   $ cat index.html
   <h1>Helo, world</h1>
   ```

2. Show the changes of the sandbox:

   ```console
   $ sandpit diff hello
   ```

3. Copy the changes to your folder. The command asks first:

   ```console
   $ sandpit apply hello
   Apply 2 changes to /home/me/hello-web? [y/N] y
   applied   write    index.html
   applied   write    title.html
   Applied 2 changes to /home/me/hello-web.
   ```

   One more line can show the command that undoes the apply.

4. Remove the sandbox. Your files stay:

   ```console
   $ sandpit rm --force hello
   ```

## Run a real agent

1. Go to one of your projects:

   ```console
   $ cd ~/src/my-app
   ```

2. Start the agent, for example Claude Code:

   ```console
   $ sandpit run claude --mode review
   ```

   When the agent has no credential, the command asks you to log in with your
   account or to give an API key. The first run of an agent makes its template,
   so it needs the large download of the table.

3. Give a task to the agent. Then use `sandpit diff` and `sandpit apply` with
   the name of the sandbox, as in the steps before. `sandpit ls` shows the
   name.

With no `--mode review`, the agent changes the files in your folder directly.

## When a step fails

| Problem | What to do |
| --- | --- |
| `make build` tells that `go.mod` needs a later version of Go | Install the version that the message names. |
| `make build` tells that it does not find `gcc` or `cc` | Install the C compiler of [Build Sandpit](#build-sandpit). |
| The download of gVisor fails | Setup shows the message of `scripts/fetch-runsc.sh`, for example `curl is not installed`. Correct the cause, and run `sandpit setup` again. |
| Your computer uses a proxy | Set `HTTPS_PROXY` in the terminal, and for the certificates of the proxy `SSL_CERT_FILE`. Then run `sandpit setup` again. See [A company proxy](../install.md#a-company-proxy). |
| Setup tells that your user has no subordinate IDs | Let setup run its command, or see [Add subordinate IDs](../install.md#add-subordinate-ids). |
| Ubuntu blocks the user namespaces | Let setup install the AppArmor profile, or see [AppArmor on Ubuntu](../install.md#apparmor-on-ubuntu). |
| A new terminal does not find `sandpit` | Do step 4 of [Build Sandpit](#build-sandpit) again. |
| The sandbox does not start | Run `sandpit doctor`. Each problem has a hint. |

For other problems, read [Troubleshooting](../troubleshooting.md). To ask a
question, see [Get help](../../SUPPORT.md).

## Next steps

- [Quickstart](../quickstart.md) shows the daily work with an agent.
- [Agents](../agents.md) lists the agents and their logins.
- [Workspaces](../workspaces.md) explains review mode, clone mode and
  worktrees.
- [Install from source](../install.md#install-from-source) installs Sandpit
  for all users of the computer. It also tells how to use microVMs on a
  computer with KVM.
- [Security](../security.md) tells what Sandpit protects, and what it does not
  protect.
