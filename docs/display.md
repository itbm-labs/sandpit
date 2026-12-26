# Show the screen of a sandbox

This page explains the virtual screen (the display) of a sandbox. It tells
how to turn on the display, how to see the screen with a VNC viewer, the
limits, the security rules and how to correct problems.

## How the display works

A sandbox has no display by default. When you make a sandbox with
`--display`, the guest agent starts a virtual X server with a VNC server in
the sandbox:

- The X server is display `:99`. The agent session, `sandpit exec` and the
  hooks of kits get `DISPLAY=:99`, so graphical programs open their windows
  on this screen.
- The VNC server listens only on `127.0.0.1:5999` in the sandbox, and asks
  for no password. No network port opens on this computer or in the
  network of the sandbox.
- The daemon carries each viewer connection over its API. Your access to
  the daemon API controls who can see the screen.
- The VNC server does not take clipboard text from a viewer, and does not
  send clipboard text to a viewer. A viewer cannot change the size of the
  screen.
- When the template has the window manager Openbox (`/usr/bin/openbox` or
  `/usr/local/bin/openbox`), the guest agent starts it with the X server.
  A new window then has a title bar and uses the full screen. A dialog
  keeps its size. In a template with no Openbox, windows open at the
  top-left corner and have no title bar.
- When the X server or the VNC server stops, the guest agent starts it
  again after a wait. The wait is 1 second, and it doubles after each quick
  stop, up to 30 seconds.

The size of the screen is fixed when you make the sandbox. The sandbox
keeps its display when it stops and starts, when you recreate it with
`sandpit recreate`, and when you move it to another host with
`sandpit move`.

## Before you start

You need these items:

- A template with a VNC X server. The guest agent looks for TigerVNC
  `Xvnc` at `/usr/bin/Xvnc`, `/usr/bin/Xtigervnc` or `/usr/local/bin/Xvnc`.
  It also accepts `Xvfb` together with `x11vnc` in `/usr/bin` or
  `/usr/local/bin`. The [base template](templates.md#base-templates) `full`
  has TigerVNC, Openbox, `xauth`, `x11-xserver-utils`, `x11-apps`, `xdotool`
  and the DejaVu fonts. With `--display` and no `--template`, the sandbox uses this
  base template. It is a larger download than the default one.
- A VNC viewer on this computer, for example TigerVNC Viewer or Remmina.
  On macOS, Screen Sharing is a VNC viewer.

An organisation policy can turn off the display. See
[Organisation policy](org-policy.md).

## Make a sandbox with a display

1. Make the sandbox with `--display`. Without a size, the screen is
   1280x800 pixels:

   ```console
   $ sandpit run --display claude ~/src/my-app
   ```

2. To give another size, write it after `=`. The width is from 640 to
   3840 pixels. The height is from 480 to 2160 pixels:

   ```console
   $ sandpit create --display=1920x1080 claude ~/src/my-app
   ```

3. Make sure that the sandbox has the display:

   ```console
   $ sandpit inspect claude-my-app
   ...
   Display:        1920x1080 (connect with: sandpit display claude-my-app)
   ```

Write the size after `=`. `--display 1920x1080` with a space reads
`1920x1080` as the next argument, not as the size.

To change the size, remove the sandbox and make it again. When the sandbox
exists, `sandpit run` does not change its display, and tells you so.

In an [environment file](environment-files.md), the key `display` gives an
entry a display: `display: true` for the default size, or a size such as
`display: 1920x1080`.

## See the screen

`sandpit display` opens a viewer port on this computer and prints its
address and a password.

1. Start the viewer port:

   ```console
   $ sandpit display claude-my-app
   VNC address: vnc://127.0.0.1:40213
   Password:    k7Pq2wXz
   ```

2. Open the address in your VNC viewer. For example, TigerVNC Viewer
   needs two colons before a port number:

   ```console
   $ vncviewer 127.0.0.1::40213
   ```

3. Give the password when the viewer asks for it.

4. To stop, push Ctrl-C in the terminal of `sandpit display`. This closes
   the viewer connections.

The password is new each time that you run `sandpit display`. It works only
while the command runs. The command never writes the password to a log or
to stderr.

These options change the command:

| Option | What it does |
| --- | --- |
| `--listen 127.0.0.1:5901` | Uses this loopback address and port. The default port 0 picks a free port. The address must be a loopback address. |
| `--open` | Opens the address in the VNC viewer of the system: `xdg-open` on Linux, `open` (Screen Sharing) on macOS, the URL handler on Windows. The viewer asks for the password. |
| `--format json` | Writes one JSON line with `sandbox`, `url`, `address`, `password`, `width` and `height`, for a script. |

`sandpit display` uses the API, so it also works with a remote host
(`--host`). The viewer port is always on this computer.

The dashboard (`sandpit tui`) shows the state of the display in the detail
view of a sandbox, and the command to use.

The desktop app shows the screen in the **Display** tab of a sandbox. See
[The Display tab](desktop.md#the-display-tab).

## Run a program on the screen

Graphical programs in the sandbox use the screen. For example, to show a
clock:

```console
$ sandpit exec -d claude-my-app -- xclock
```

To make a screenshot in the sandbox, use a program of the template, for
example `xwd -root -out /tmp/screen.xwd` from `x11-apps`.

The clipboard of the viewer does not go to the sandbox. To type text in
the window that has the focus, use `xdotool` of the template:

```console
$ sandpit exec claude-my-app -- xdotool type 'some text'
```

To use another window manager, install it in the sandbox and start it with
its option to replace the current one, for example:

```console
$ sandpit exec -d claude-my-app -- xfwm4 --replace
```

The guest agent starts Openbox again at most 3 times after it stops. It
then leaves the screen to your window manager.

## The display API

| Endpoint | Scope | What it does |
| --- | --- | --- |
| `GET /v1/sandboxes/{id}/display` | `read` | Gives the size, the state (`off`, `starting`, `ready` or `failed`) and the number of open viewers. |
| `GET /v1/sandboxes/{id}/display/connect` | `run` | Opens a WebSocket that carries one VNC connection (RFB, RFC 6143) as binary messages. |

The VNC server in the sandbox offers the security type None. Each viewer
connection makes the events `display.connected` and
`display.disconnected`, with the name of the API client. See
[API](api.md#display).

The SDKs have the same calls: `SandboxDisplay` and `DialDisplay` in Go,
`sandboxDisplay` and `dialDisplay` in TypeScript, `sandbox_display` and
`dial_display` in Python. A program that gives the connection to a VNC
viewer must keep its viewer port private, or ask for a password as
`sandpit display` does.

## Limits

- A sandbox has at most 4 open viewer connections. One more connection
  fails with `too_many_requests` (HTTP 429).
- `sandpit display` runs at most 2 password checks at the same time. It
  closes a connection that comes when both are in use.
- A viewer has 30 seconds to give the password. After a wrong password,
  `sandpit display` keeps that check in use for 1 more second.
- The daemon carries messages of at most 1 MiB on the WebSocket.
- The screen has a colour depth of 24 bits.

## Security

- The VNC server in the sandbox has no password. It listens only on the
  loopback address of the sandbox. The daemon API is the only way to it
  from outside the sandbox.
- `sandpit display` listens only on a loopback address. Other users of
  this computer can connect to a loopback port, so the command asks each
  viewer for its password (VNC authentication). It speaks the security
  type None to the sandbox.
- The VNC server in the sandbox does not exchange clipboard text with a
  viewer. Text that you copy on this computer does not go to the sandbox,
  and the VNC server does not put text in your clipboard.
- VNC authentication protects the password, but not the screen data. The
  viewer port is on this computer, so the screen data does not go over a
  network. From a remote host, the data goes over the API connection
  (SSH, TLS or HTTPS).
- The organisation policy can turn off the display. The daemon checks the
  policy at create, at start, at a move, and for each viewer connection.

Risks that stay:

- The screen comes from the sandbox, so do not trust it.
- A program in the sandbox can stop the VNC server and start its own
  server, with clipboard sharing on. Most VNC viewers share the clipboard
  with the server, so turn off clipboard sharing in your viewer. For
  TigerVNC Viewer, use `-AcceptClipboard=0 -SendClipboard=0 -SendPrimary=0`.
- Keys that you type in the viewer go to the sandbox. Do not type a
  password of this computer in the viewer.

## Correct problems

| Problem | What to do |
| --- | --- |
| `sandbox NAME has no display` (`display_off`) | The display is fixed at create. Make a new sandbox with `--display`. |
| `sandbox NAME is not running` | Start the sandbox with `sandpit start NAME`. |
| Windows have no title bar | The template has no Openbox. Install `openbox` in the template, or use a template that is based on the base template `full`. Then stop and start the sandbox. |
| The state is `failed` | The template has no VNC X server, or the server does not start. Read its log in the sandbox: `sandpit exec NAME -- cat /var/log/sandpit-display.log`. Install TigerVNC in the template, or use a template that is based on the base template `full` (`ghcr.io/itbm-labs/sandpit/base:1`). |
| `the base template slim has no display` | `--template slim` and `--template docker` have no VNC X server. Use `--template full`, or no `--template`. |
| `the guest agent of sandbox NAME has no display` | The guest agent of the sandbox is old. Stop and start the sandbox. |
| `the organisation policy does not allow a display` (`org_locked`) | Make the sandbox without a display, or ask your administrator. |
| `too_many_requests` | Close a viewer. A sandbox has at most 4 viewers. |
| The viewer says that the password is not correct | Copy the password again from the output of `sandpit display`. Each run makes a new password. |
| `--open` does nothing | The system has no program for `vnc://` URLs. Open the address in your viewer yourself. |
