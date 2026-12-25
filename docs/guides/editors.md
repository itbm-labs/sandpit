# Use an editor or another app

This guide shows how to open a sandbox in VS Code, Cursor or a plain SSH
client. It also tells what is known about desktop apps for agents, and how an
agent can start a build in Xcode on a Mac.

A sandbox opens no SSH port. Sandpit adds an entry to your SSH configuration,
and `ssh` then goes through the daemon. So each program that uses the `ssh`
program of your computer and your `~/.ssh/config` can connect.

## Open a sandbox in VS Code or Cursor

You need the SSH extension of the editor, for example **Remote - SSH** in
VS Code.

1. Open the sandbox:

   ```console
   $ sandpit editor open claude-my-app
   ```

   For Cursor, add `--editor cursor`. For the other editors, see
   [Before you start](../editors.md#before-you-start).

2. The first time, Sandpit asks to add one `Include` line to
   `~/.ssh/config`. Type `y`.

3. When a warning names blocked hosts, allow them. The editor downloads its
   server into the sandbox. See
   [The server download](../editors.md#the-server-download).

The editor shows the files of the sandbox. Its extensions and its terminal run
in the sandbox, with the network policy of the sandbox.

For the sandboxes of a server, add `--host`:

```console
$ sandpit --host build editor open claude-my-app
```

## Use a plain SSH client

1. Write the entries of all sandboxes:

   ```console
   $ sandpit editor setup
   ```

   Run this command again after you make a sandbox.

2. Connect with the name of the sandbox and `.sandpit`:

   ```console
   $ ssh claude-my-app.sandpit
   $ ssh claude-my-app.sandpit -- git status --short
   $ sftp claude-my-app.sandpit
   $ ssh -N -L 127.0.0.1:8080:127.0.0.1:3000 claude-my-app.sandpit
   ```

A stopped sandbox starts when you connect. The server refuses `ssh -A`,
`ssh -R` and X11.

For Vim, Emacs or Zed on your computer, you can also open the project folder on
the host. In direct mode, the agent and the editor see the same files. But
programs that the editor starts then run on the host, for example a language
server or a task of the project. The agent can change the files that these
programs read.

## Desktop apps for agents

Two vendors document that their desktop app can use a computer over SSH.
Nobody tested these apps with a sandbox, so we do not know if they work. This
is what their documentation says on 25 December 2026:

- **Claude Desktop** takes a name from `~/.ssh/config`, and runs the `ssh`
  program of your computer. The other computer needs SFTP and about 1 GB in
  the home folder. The app installs Claude Code there, and signs it in with
  your account. See
  [SSH sessions in Claude Desktop](https://code.claude.com/docs/en/desktop-ssh).
- **Codex in the ChatGPT desktop app** reads the host names in
  `~/.ssh/config`. The other computer needs the `codex` command and a login
  there. See
  [Remote connections](https://learn.chatgpt.com/docs/remote-connections).

Before you try one of them, know these two risks:

- The login of the app goes into the sandbox. Sandpit cannot keep it on the
  host, as it does for `sandpit secret login`.
- The documentation of Claude Desktop warns you: a person who controls the
  other computer can act as you, and can use some tools on your own computer.
  A sandbox with an agent that you do not trust is such a computer.

To follow an agent in a window with no SSH, use the
[desktop app of Sandpit](../desktop.md).

## Build with Xcode on a Mac

**An Xcode build runs on your Mac, with no sandbox.** A sandbox is a Linux
system, so it has no Xcode and no simulator. The build scripts of the project
run with all your rights, and the agent can change these scripts. Do this only
for a project and a task that you trust.

An agent can start such a build through an MCP server that you run on the Mac:

1. Start an MCP server for Xcode that uses HTTP and listens on `127.0.0.1`.
   This example uses port 9123. Select a server with a small list of tools,
   and with no tool that runs any command. The agent can use each tool of the
   server, also when you filter the tools in step 3.

2. Allow this address for one sandbox:

   ```console
   $ sandpit policy allow network 127.0.0.1:9123 --sandbox claude-my-app
   ```

   The command shows a warning: a program in the sandbox that connects to
   `127.0.0.1` reaches the sandbox itself. For the MCP gateway of Sandpit, it
   is the address of your Mac, so the rule is correct here. The rule also
   opens this port for each program in the sandbox that asks the network proxy
   for it.

3. Add the server for this sandbox, and show the agent only the tools that it
   needs:

   ```console
   $ sandpit mcp add xcode http://127.0.0.1:9123/mcp --sandbox claude-my-app --allow-tool 'build*'
   ```

4. Check that the agent sees the tools:

   ```console
   $ sandpit mcp tools claude-my-app
   SERVER                TOOL    ALLOWED   DESCRIPTION
   claude-my-app/xcode   build   yes       Build the app
   ```

The calls through the MCP gateway are in the policy log. `--allow-tool` helps
the agent to use the correct tools, but it does not stop hostile code: a
program in the sandbox can connect to the port with no filter. When the server
can ask for a token, turn this on, and give the token to the gateway with
[`--auth-secret`](../mcp.md#keys-and-tokens-of-remote-servers). A program in
the sandbox then has no token. We tested these commands on Linux with a small
MCP server with no token, and not with Xcode.

## When it does not work

| What you see | What to do |
| --- | --- |
| `Could not resolve hostname claude-my-app.sandpit` | Run `sandpit editor setup`. The `Include` line must be at the top of `~/.ssh/config`. |
| `Host key verification failed` | A new sandbox has the old name. Run `sandpit editor setup` again. |
| The editor stops while it downloads its server | Allow the hosts of [the server download](../editors.md#the-server-download). |
| `sandpit mcp tools` shows the state `denied` | The rule for the address of the MCP server is missing. |
| The state is `failed` | Make sure that the MCP server runs, and that it answers `POST` on this path. |

## More information

- [Open sandboxes in VS Code and Cursor](../editors.md): all options, the SSH
  files and the security rules.
- [MCP servers](../mcp.md): tools, filters and credentials.
- [Published ports](../ports.md): open a server of the sandbox in your browser.
