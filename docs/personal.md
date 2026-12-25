# Your personal setup

This page explains how to give each new sandbox your own dotfiles, packages,
shell, Git identity and environment values. It also covers the clipboard:
how to copy text from a sandbox, and how to paste an image into an agent.

## Set up your sandboxes

Add the key `personal` to the [settings file](configuration.md#the-settings-file)
of the daemon:

```yaml
personal:
  dotfiles: https://github.com/me/dotfiles
  packages: [ripgrep, fd-find, neovim]
  shell: zsh
  git:
    name: Maria Silva
    email: maria@example.com
    sign: true
  env:
    EDITOR: nvim
```

Then make a sandbox. You do not need to restart the daemon:

```console
$ sandpit run claude
```

The first sandbox takes longer, because the daemon installs your packages
and your dotfiles. The daemon keeps the result as an image. The next
sandboxes start from this image, and they start as fast as before.

| Key | What it does |
| --- | --- |
| `personal.enabled` | `false` turns your personal setup off, and keeps the other keys. The default is `true`. |
| `personal.dotfiles` | A Git repository, or a folder of the daemon host as an absolute path or a path that starts with `~/`. The files go to `~/.dotfiles` in the sandbox. |
| `personal.install` | A shell command that installs the dotfiles. It runs as the agent user in `~/.dotfiles`. With no `dotfiles`, it runs in the home folder. |
| `personal.packages` | Packages of the Linux distribution of the template. Sandpit knows `apt-get`, `dnf`, `apk`, `zypper` and `pacman`. |
| `personal.shell` | The login shell, for example `zsh`. Sandpit installs the package with this name if the template does not have the shell. |
| `personal.git.name`, `personal.git.email` | Your Git identity. An empty value takes the value of the Git configuration of the daemon host. |
| `personal.git.sign` | `true` signs your commits and tags with the first key of your SSH agent. It has an effect only in a sandbox with [SSH agent forwarding](credentials.md#ssh-agent-forwarding). |
| `personal.env` | Environment variables. A variable that you give to a sandbox wins. |

Do not put a secret in `personal`. Each program in a sandbox can read these
values. For an API key, use a [credential](credentials.md).

### How Sandpit installs the dotfiles

Sandpit uses the first of these that it finds:

1. The command of `personal.install`.
2. An install script in the dotfiles: `install.sh`, `install`,
   `bootstrap.sh`, `bootstrap`, `script/bootstrap`, `setup.sh`, `setup` or
   `script/setup`.
3. With no script, a link in the home folder for each file and folder of
   the dotfiles whose name starts with a period.

A folder of the host can have at most 10,000 files and 64 MiB. Sandpit
leaves out `.git`, the files with a usual name of a login or a key, and the
links that lead out of the folder. A warning names the files that stay out.

### When a change applies

- The dotfiles, the packages and the shell are part of the image of a
  sandbox. A change applies to new sandboxes. To give a sandbox the new
  setup, remove it and make it again. For a sandbox with kits, use
  `sandpit recreate NAME`.
- For a Git repository, the daemon asks for the newest commit at each
  create. When the server gives no answer, the daemon uses the last commit
  that it knows.
- The Git identity and the variables apply at the next start of a sandbox.

### Make a sandbox without the setup

```console
$ sandpit run claude --no-personal
```

These sandboxes never get your personal setup:

- The builder sandboxes of `sandpit template build`.
- The helper sandboxes of the MCP gateway.
- The sandboxes with a workload kit. The kit selects the image.

### When the setup fails

A setup that fails does not stop a create. Sandpit makes the sandbox
without your dotfiles, packages and shell, and shows a warning with the
last lines of the output. The usual causes are:

- The network policy blocks a host that the install command needs. Look at
  the policy log, and allow the host for all sandboxes. See
  [network-policy.md](network-policy.md).
- The distribution of the template has another name for the package. For
  example, `fd` is `fd-find` in Debian.
- The backend cannot save a sandbox as a template.

The next create tries the setup again.

### Security of the setup

The install command runs in a sandbox, never on your computer. This sandbox
has the network policy of a usual sandbox, and no workspace. The daemon
scans the result for secrets, as for
[a saved template](security.md#template-saves).

## Copy text from a sandbox

Programs in a sandbox, for example Claude Code and Neovim, copy text with
the terminal sequence OSC 52. When a program copies text in a session of
`sandpit run`, `sandpit attach` or `sandpit exec -it`, the last line of
your terminal shows an offer:

```text
Sandpit: press Ctrl-Y to copy 42 characters to your clipboard: "git push..."
```

Press Ctrl-Y in 30 seconds to copy the text. Each other key goes to the
program.

To copy with no question, change the settings file of the computer on which
you run the CLI:

```yaml
clipboard:
  copy: on
```

| Value | What occurs |
| --- | --- |
| `ask` | Ctrl-Y copies the text. This is the default. |
| `on` | The text goes to your clipboard at once. |
| `off` | Sandpit drops the text. |

Sandpit writes to the clipboard with `pbcopy`, `wl-copy`, `xclip` or
PowerShell. So this also works in a terminal that does not know OSC 52.
With no such program, or when you use the CLI in an SSH session, Sandpit
sends the text to your terminal as OSC 52.

These limits apply to each value:

- A text has at most 1 MiB. Sandpit drops a larger text.
- A program can copy only in the 15 seconds after your last input.
- Sandpit removes the control characters, except tabs and line ends.

## Paste an image into an agent

There is no clipboard in a sandbox, so an agent cannot read your image
itself. Sandpit does the paste:

1. Copy an image, for example a screenshot.
2. In the session of the agent, press Ctrl-V.

Sandpit copies the image to `/tmp` in the sandbox and pastes the path of the
file. The agent then reads the file. With no image in the clipboard, Ctrl-V
goes to the agent.

On Linux, install `wl-clipboard` (Wayland) or `xclip` (X11) on your
computer. This also works with a remote daemon: the image comes from the
computer on which you run the CLI. It does not work when you use the CLI in
an SSH session, because then the clipboard is on another computer.

To turn this off:

```yaml
clipboard:
  paste_images: false
```

## Security of the clipboard

A sandbox can never read your clipboard:

- Sandpit removes each request to read the clipboard from the output of a
  session. Some terminals answer these requests with no question.
- Only Ctrl-V and the paste of your terminal start a read, in the session
  of an agent. Sandpit reads only an image, and never text.

A sandbox can offer a text that is not the text that you see on the screen.
Look at a text from the clipboard before you run it in a shell of your
computer.

The terminal of the desktop app does not take text from OSC 52, and it does
not paste images.
