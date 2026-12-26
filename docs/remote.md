# Remote daemons

This page tells how to use a Sandpit daemon on another computer. It
explains how to prepare the server and how to connect over SSH, TLS or
HTTP.
It also explains tokens and scopes, and what changes with a remote
daemon. The last part tells how to move a sandbox to another computer.

## How remote access works

The daemon has four ways in:

| Way in | Who uses it | Credentials |
|---|---|---|
| The local socket (on Windows, a named pipe) | The user of the daemon on the same computer | None. A request with no token has the `admin` scope. |
| The remote socket, `<runtime>/sandpitd-remote.sock` | A client over SSH. The client runs `sandpit system dial-stdio` on the server, and that command connects to the remote socket. | A token for each request. |
| The TLS listener (`remote.tls.listen`) | A client over the network | A client certificate of the daemon CA and a token for each request. |
| The HTTP listener (`remote.http.listen`) | A tunnel or a reverse proxy on the same computer, which brings the requests of clients on other computers | A token for each request. The server in front of the daemon can ask for its own credentials in extra headers. |

The remote socket is on by default (the setting `remote.ssh`). The TLS
listener is off until you set `remote.tls.listen`, and the HTTP listener is
off until you set `remote.http.listen`. See
[Configuration](configuration.md#keys) for the `remote.*` settings.

The CLI selects the daemon in this order:

1. `--host`.
2. The variable `SANDPIT_HOST`.
3. The current host of `sandpit host use`.
4. The local daemon.

A value of `--host` or `SANDPIT_HOST` is one of these:

| Value | Daemon |
|---|---|
| `NAME` | A saved host (see [Save a host](#connect-over-ssh)). `local` always selects the local daemon. |
| `ssh://[USER@]HOST[:PORT][/SOCKET]` | A daemon over SSH. `/SOCKET` selects another socket on the server. |
| `tcp://HOST:PORT` | The TLS listener of a daemon. |
| `https://HOST[:PORT]` | The HTTP listener of a daemon, behind a tunnel or a reverse proxy. |
| `http://127.0.0.1:PORT` | The HTTP listener of a daemon on this computer, or an SSH tunnel to it. The CLI refuses `http://` for another computer. |
| `unix:///PATH`, `npipe:////./pipe/NAME` | A local socket or a named pipe. |

These variables replace the saved credentials of a host:

| Variable | Use |
|---|---|
| `SANDPIT_TOKEN` | The token of the daemon. |
| `SANDPIT_TLS_BUNDLE` | The client bundle file of a `tcp://` daemon. |
| `SANDPIT_HEADERS` | The extra headers for the server in front of an `https://` or an `http://` daemon, with one `Name: value` on each line. |
| `SANDPIT_SSH_COMMAND` | Another ssh program. |

## Prepare the server

Do these steps on the server.

1. Install Sandpit. See [Install Sandpit](install.md).

2. Prepare the server and start the daemon as a systemd user service:

   ```console
   $ sandpit setup --linger
   ```

   See [Set up Sandpit](install.md#set-up-sandpit).

3. Check that lingering is on, so that the daemon runs when you are not
   logged in. The output must be `Linger=yes`:

   ```console
   $ loginctl show-user "$(id -un)" --property=Linger
   ```

   Without lingering, systemd stops the daemon and the sandboxes when your
   last session on the server ends.

4. On your computer, make sure that a non-interactive SSH session finds
   `sandpit`:

   ```console
   $ ssh me@build.example.com command -v sandpit
   ```

   The output must be the path of `sandpit`. The packages install it in
   `/usr/bin`. For a tarball, put a link in `/usr/local/bin`. A shell
   start-up file that only an interactive shell reads does not change
   this `PATH`.

5. Make sure that the daemon makes the remote socket:

   ```console
   $ sandpit system tls info
   ```

The client connects to the remote socket through SSH. The server thus
needs no open port other than the port of SSH. Open the TLS port only when
you use the TLS listener, and only for the addresses of your clients.

### Limit an SSH key to Sandpit

You can give an SSH key access to the daemon only. Put this text before
the key in `~/.ssh/authorized_keys` on the server:

```text
command="sandpit system dial-stdio",restrict ssh-ed25519 AAAA... laptop
```

With an absolute path in `command`, the key does not need `sandpit` in the
`PATH`. With this key, `sandpit host add` cannot make a token on the
server. Make the token on the server, and give it to `host add` with
`--token-stdin` (see [Connect over SSH](#connect-over-ssh)). The server
also ignores the `/SOCKET` part of an `ssh://` URL for this key.

`dial-stdio` connects only to a daemon of the same user or of root. It
ignores `--host` and `SANDPIT_HOST`, so a server cannot send you on to
another server.

## Connect over SSH

The CLI runs `ssh` for each connection to the daemon. It runs `ssh` with
`BatchMode=yes`, so `ssh` cannot ask for a password or a host key. Use a
key in the SSH agent or in `~/.ssh/config`.

1. Connect to the server once. Check and accept its host key:

   ```console
   $ ssh me@build.example.com true
   ```

2. Save the host:

   ```console
   $ sandpit host add build ssh://me@build.example.com
   ```

   `host add` makes a token on the server through `ssh`, and keeps it in
   the keychain of your computer. The default scope is `run`. Add
   `--scope admin` for a token with the `admin` scope.

3. Use the host:

   ```console
   $ sandpit --host build ls
   ```

4. To use the host for each command with no `--host`, make it the current
   host:

   ```console
   $ sandpit host use build
   ```

A `run` token that `host add` makes has no roots. It can make only
sandboxes with no workspace. To use folders of the server, make a token
with roots on the server, and give it to `host add`:

```console
$ ssh me@build.example.com sandpit token create laptop --scope run --root /srv/work -q | sandpit host add build ssh://me@build.example.com --token-stdin
```

`sandpit host ls` shows the saved hosts and the name of the token of each
host. `sandpit host rm NAME` removes a host and its credentials from your
computer. It does not revoke the token on the server. To revoke it, run
`sandpit token rm TOKEN` on the server.

## Connect over TLS

The TLS listener uses TLS 1.3 only. Each client needs a client certificate
of the daemon CA and a token. A client bundle file holds both, with the
private key and the CA certificate of the daemon.

Do these steps on the server:

1. Set the address of the listener and the names of the server:

   ```console
   $ sandpit settings set remote.tls.listen 0.0.0.0:7443
   $ sandpit settings set remote.tls.names build.example.com
   ```

2. Restart the daemon. The TLS settings apply at the start of the daemon:

   ```console
   $ sandpit daemon restart
   ```

3. Show the listener, the fingerprint of the CA certificate and the
   fingerprint of the server certificate:

   ```console
   $ sandpit system tls info
   ```

4. Make a client bundle:

   ```console
   $ sandpit system tls client create laptop --scope run --root /srv/work
   ```

   The command writes `sandpit-tls-laptop.json` with the mode 0600. The
   daemon does not keep the private key or the token value.

5. Copy the file to your computer over a safe channel, for example with
   `scp`.

Do these steps on your computer:

1. Save the host:

   ```console
   $ sandpit host add lab --bundle sandpit-tls-laptop.json
   ```

2. Delete the bundle file on both computers.

3. Show the remote access of the daemon through the new host:

   ```console
   $ sandpit --host lab system tls info
   ```

   The fingerprints of the CA certificate and of the server certificate
   must be the same as on the server.

4. Use the host:

   ```console
   $ sandpit --host lab ls
   ```

For a script or a CI job, give the bundle with `SANDPIT_TLS_BUNDLE=FILE`
and `--host tcp://HOST:PORT`. Keep the file private.

The daemon makes its own CA (valid for 10 years) and server certificate
(valid for 365 days). It makes a new server certificate when less than 30
days are left. A client certificate ends with its token. `sandpit doctor`
on a `tcp://` host shows the end dates of both certificates. It gives a
warning when less than 14 days are left. The listener accepts at most 64
connections at a time.

You can give your own server certificate (`remote.tls.cert_file` and
`remote.tls.key_file`) or your own client CA
(`remote.tls.client_ca_file`). With your own client CA, the daemon cannot
make client bundles.

## Connect over HTTP

The HTTP listener gives the API to a tunnel or a reverse proxy on the
computer of the daemon. Use it when a client cannot use SSH or a client
certificate, for example behind Cloudflare Tunnel.

The listener has no encryption, so the daemon accepts only a loopback
address for it. The tunnel or the reverse proxy gives the encryption: a
client on another computer always uses an `https://` address.

Do these steps on the server:

1. Set the address of the listener:

   ```console
   $ sandpit settings set remote.http.listen 127.0.0.1:7780
   ```

2. Restart the daemon. The sandboxes continue to run:

   ```console
   $ sandpit daemon restart
   ```

3. Check that the listener runs. The line `HTTP listener` must have the
   address:

   ```console
   $ sandpit system tls info
   ```

4. Make a token. Copy its value:

   ```console
   $ sandpit token create laptop --scope run --root /srv/work
   ```

5. Start one of the servers of the next section in front of the listener.

Do these steps on your computer:

1. Update each `sandpit` on the computer. An earlier version stops with an
   error when `hosts.yaml` has an `https://` or an `http://` host.

2. Save the host. The command asks for the token with no echo:

   ```console
   $ sandpit host add home https://sandpit.example.com
   ```

   When the server in front of the daemon needs extra headers, give the
   name of each one. The command asks for the values too:

   ```console
   $ sandpit host add home https://sandpit.example.com --header CF-Access-Client-Id --header CF-Access-Client-Secret
   ```

3. Check the connection:

   ```console
   $ sandpit --host home doctor
   ```

4. Use the host:

   ```console
   $ sandpit --host home ls
   ```

The CLI sends the token and the extra headers only to the address of the
host. It does not follow a redirect to another address.

An extra header cannot be `Authorization`, because this header has the
token of the daemon. So the server in front of the daemon cannot use HTTP
basic authentication. It also cannot be a header that HTTP or the daemon
uses, for example `Host` or `Content-Type`.

For a script, give the token in `SANDPIT_TOKEN` and the headers in
`SANDPIT_HEADERS`, with one `Name: value` on each line. With no terminal,
`host add` reads stdin: the token on the first line, then the value of each
header on its own line.

### Servers in front of the listener

| Server | What you set up | Extra headers | Who else can read the token and the data |
|---|---|---|---|
| Cloudflare Tunnel with Access | A tunnel to `http://127.0.0.1:7780`, and an Access application | `CF-Access-Client-Id` and `CF-Access-Client-Secret` of a service token | Cloudflare, and each person who controls your Cloudflare account |
| Tailscale Serve | `tailscale serve --bg 7780` | None | Nobody |
| A reverse proxy on the server, for example Caddy | A domain name, a certificate and an open port | Your choice, but not HTTP basic authentication | Nobody |
| An SSH tunnel | `ssh -N -o ExitOnForwardFailure=yes -L 7780:127.0.0.1:7780 me@build.example.com` on your computer, and the host `http://127.0.0.1:7780` | None | Nobody |

The server must send all paths of the address to the listener, and it must
let WebSockets through. The daemon sends data on a quiet terminal, a quiet
log stream and a quiet event stream at least each 30 seconds, so that the
server does not close them.

### Cloudflare Tunnel with Access

1. Make the Access application for the address first, and then the tunnel.
   In the other order, the address is open with only the token of the
   daemon.
2. Make a [service token](https://developers.cloudflare.com/cloudflare-one/access-controls/service-credentials/service-tokens/),
   and add a policy with the action **Service Auth** for it to the
   application. With another action, Access asks for a login page, and the
   CLI cannot log in.
3. Turn on **Protect with Access** in the
   [settings of the tunnel](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/configure-tunnels/origin-parameters/#access).
   Then the tunnel program on the server refuses a request that did not
   come through Access.

Know these limits:

- Cloudflare refuses an upload of more than 100 MB on the Free and the Pro
  plans. For larger copies, templates and moves, use an `ssh://` host.
- A service token ends after one year by default. Then the CLI tells you
  that the server asks for a login.

### Security of the HTTP listener

- Each program on the computer of the daemon, also of another user, can
  connect to the listener. A request with no valid token gets only an error.
- While the daemon does not run, another program on the computer can take
  the port. Then it gets the tokens that the clients send. The same is true
  for the local port of an SSH tunnel on your computer, while the tunnel
  does not run. On a computer with users that you do not trust, use an
  `ssh://` host or TLS.
- The server in front of the daemon can read the token. Prefer a `run`
  token. An `admin` token there is almost as strong as a login on the
  server.
- The daemon refuses the requests of web pages.
- A sandbox cannot connect directly to the listener, and it cannot publish a
  port on the address of the listener (see
  [Remote access](security.md#remote-access)). But when the policy allows
  the address of the tunnel or the reverse proxy, a sandbox can send
  requests to that server. Then only the login of the server and the token
  stop it. To refuse the address for all sandboxes, add a deny rule:
  `sandpit policy deny network sandpit.example.com`.

## Tokens and scopes

A token has one of three scopes:

| Scope | What a client can do |
|---|---|
| `read` | List and inspect the sandboxes, the templates and the policy, and read the policy log. |
| `run` | Also make, start, stop and remove sandboxes, run commands, copy files and read the logs of a sandbox. |
| `admin` | Also change the policy, the secrets, the tokens and the settings, and answer approvals. |

A local request with no token has the `admin` scope. A request on the
remote socket, on the TLS listener or on the HTTP listener always needs a
token. [API token scopes](api-scopes.md) lists the scope of each API operation.

Manage the tokens on the server:

```console
$ sandpit token create ci --scope read --expires 30d
$ sandpit token ls
$ sandpit token rm ci
```

The daemon shows a token value only once, when it makes the token. It
keeps only a hash of each token. The default expiry is 90 days. A revoked
token stops at once.

A `run` token has more limits:

- Each host folder must be in the roots of the token. These folders are
  the workspace, the source of each mount and the folder of a new
  worktree. The real path,
  with the symbolic links resolved, must also be in a root.
- A `run` token with no roots can make only mountless sandboxes.
- It cannot forward the SSH agent of the server.
- It can use only registry templates and kits, not files of the server.
- It cannot give kit options that are host paths.
- It cannot use `--cache-scope all`. The [package caches](package-caches.md)
  of this scope belong to the sandboxes of all projects.
- It can publish a port on a loopback address only.
- It can make a sandbox with network deny rules, but not with allow rules.
- It can send a template from your computer only with `--tag` (see
  [Templates](#templates)).

The client keeps the token, the client bundle and the values of the extra
headers of each saved host in the keychain of the user. The file
`hosts.yaml` holds only the name and the URL of each host, and the names of
the headers.

## What changes with a remote daemon

### Settings

With the `admin` scope, you can show and change the settings of the server
with `sandpit --host NAME settings`. Some keys change only on the server
itself. See
[Change the settings of a remote daemon](configuration.md#change-the-settings-of-a-remote-daemon).

### Folders

`PATH` and the source of `--mount` are folders on the server. Give
absolute paths. When you give no `PATH`, the CLI makes a mountless
sandbox and tells you so:

```text
The daemon is on a remote host and you gave no PATH, so the sandbox is mountless. To use a folder of the server, give its path as PATH.
```

### Ports

A published port opens on the server, not on your computer. The default
host address `127.0.0.1` is the loopback address of the server.

To open a port of a sandbox on your computer, forward it. The port needs no
published port, and the command works with each remote host:

```console
$ sandpit port forward claude-my-app 8080:3000
127.0.0.1:8080 -> 3000/tcp
Forwarding to sandbox claude-my-app. Press Ctrl-C to stop.
```

Then open `http://127.0.0.1:8080` on your computer. See
[Forward a port to your computer](ports.md#forward-a-port-to-your-computer).

### Secrets and logins

`sandpit secret set` reads the value on your computer, from the terminal,
from stdin or from `--from-file FILE`. Then it sends the value to the
daemon on the server.

`sandpit secret login` cannot use the browser method on a remote host. It uses
the manual or the device method. The tokens of the login stay on the
server.

### Environment files

`sandpit env up` and `sandpit env down` stop with an error on a remote
host. The environment file and its folders are on your computer. Run these
commands on the server.

### Templates

`sandpit template pull REF` with a registry reference makes the server pull
the image. With a local file (`oci-layout:` or `docker-archive:`), your
computer sends the image to the server, and the CLI tells you so:

```text
This computer sends the image to the server.
```

An `admin` token can use the names in the image. A `run` token must name
the template with `--tag`:

```console
$ sandpit --host build template pull --tag my-template:1 oci-layout:./out:1
```

### Doctor

On a remote host, `sandpit doctor` checks only the connection. It checks
the daemon, the versions of the CLI and the daemon, the transport and the
scope of the credentials. For a `tcp://` host, it also checks the end dates of the
client certificate and the server certificate. A certificate that ends in
less than 14 days gives a warning. The last line tells what new sandboxes on
the server are. Run `sandpit doctor` on the server for the host checks.

## Move a sandbox to another host

`sandpit move NAME HOST` moves the sandbox `NAME` from the daemon of the
CLI to the daemon of `HOST`. `HOST` is a saved host or `local`. The move
needs the `admin` scope on both daemons.

1. Save the target host with an `admin` token:

   ```console
   $ sandpit host add build ssh://me@build.example.com --scope admin
   ```

2. Move the sandbox:

   ```console
   $ sandpit move claude-my-app build
   ```

3. To move it back, use the target as the source:

   ```console
   $ sandpit --host build move claude-my-app local
   ```

The move does these steps:

1. It asks the target if it can take the sandbox. When the target finds a
   problem, the move stops and changes nothing.
2. It stops the sandbox on the source.
3. It copies the sandbox to the target. When the copy fails, the move
   starts the sandbox on the source again.
4. It starts the sandbox on the target when it ran on the source. `--start`
   and `--no-start` change this.
5. It removes the sandbox on the source. With `--keep`, the sandbox stays
   on the source, stopped. The warning at the end shows the command that
   starts it, with the `--host` of the source.

The sandbox gets a new ID on the target. `--name NEW` gives it another
name.

### Workspace modes

| Mode on the source | Mode on the target |
|---|---|
| Mountless | Mountless. |
| Clone | Mountless. The clone stays on the disk of the sandbox at the same path, with its history. The Git remote to the repository of the source host does not work on the target. |
| Direct, review | The same mode, with the same workspace path or `--workspace PATH`. The folder must exist on the target, and no sandbox of the same agent may use it. Copy the folder first, for example with `git push` or `rsync`. |

A sandbox in review mode with changes that you did not apply cannot move.
Apply or discard the changes on the source first (see `sandpit diff` and
`sandpit apply`). The Git data and the ignored files of the sandbox do not
stop a move. They move with the disk of the sandbox.

The extra mounts keep their host paths, and each one must exist on the
target. `--drop-mounts` leaves them out.

### What moves

- The disk of the sandbox. Between two microVM backends of the same
  architecture, the whole disk image moves. Else the changes of the sandbox
  move as one layer on its template (see the next section).
- The template, when the target does not have it.
- The labels, except the labels of an environment file
  (`io.sandpit.env.*`).
- The network rules of the sandbox scope. A rule of an environment file
  becomes a user rule.
- The published ports. The target publishes them again.
- The kits, with their arguments and their lock. The target pulls each kit
  by its digest.
- The [model server](local-models.md) of the agent: its URL and the name of
  the model. The server itself does not move. When the server is on
  `localhost`, the target needs its own server at the same port. The target
  does not use its setting `agent_models` for the sandbox.
- The permission prompts of the agent (`--ask`). When the sandbox has none,
  the target uses its setting `agent_ask`.

### What does not move

- Secret values and OAuth logins. The target uses its own secrets. Set
  them on the target host. A sandbox can have secrets in its own scope:
  the move removes them with the sandbox on the source. So the move shows
  their names and asks first. `--force` does not ask.
- The [checkpoints](checkpoints.md) of the sandbox. The move removes them
  with the sandbox on the source. When you made some of them, the move asks
  first. `--force` does not ask. To keep them, use `--keep`.
- The [package caches](package-caches.md) of the sandbox. The sandbox on
  the target has no package caches.
- The MCP servers of the sandbox scope. Add them again on the target.
- The [agent file](agents.md#your-own-agents) of an agent of your own, or of
  a built-in agent that you changed. Add it on the target before the move.
  `sandpit agent show NAME --yaml` prints it. Without the file, the move
  stops with `agent_unknown`. When the target has another file for the
  agent, the move shows a warning, and the sandbox uses the file of the
  target.
- The host folders: the workspace of a direct or review sandbox and the
  extra mounts.
- The locked rules of an [organisation policy](org-policy.md).
- Kit volumes, kit host-mount folders and kit options, for example the
  host files of the SSH agent or the Git identity.
- An MCP helper sandbox cannot move.

A sandbox that was created through the API with `credentials: false` or
`mcp: false` keeps this value on the target. A target with an earlier version
of Sandpit refuses the move of such a sandbox.

When only the changes move as a layer, these parts also stay behind:

- The files in `/tmp`, `/var/tmp` and `/run`.
- The Docker data. Docker in the sandbox starts with no images and no
  containers.
- The shadow folders and files. They start empty.

The target keeps the changes as the template
`sandpit.invalid/moved-NAME:ID`, where `ID` is the start of the new
sandbox ID. When the whole disk image moves and the target does not have the
template, the target keeps the unchanged template of the source with such a
name. `sandpit rm` removes this template with the sandbox.

### Kits

A kit sandbox needs a grant or an approval for its permissions on the
target. Store a grant on the target before the move:

```console
$ sandpit --host build kit grant ghcr.io/acme/agent-kit:1
```

When no grant covers the permissions and approvals are on, the target
asks for an approval during the move. Find the request with
`sandpit --host build approvals`. Answer it with
`sandpit --host build approve ID`. When approvals are off, the move stops
with the problem `kit_approval_required`.

The target cannot get a kit from an OCI layout folder or a local build.
Push such a kit to a registry first, else the move stops with the problem
`kit_missing`.

### Problems

When the target cannot take the sandbox, the move shows each problem with
its code and a hint, and changes nothing:

| Code | Problem |
|---|---|
| `name_taken` | A sandbox on the target has the name. Use `--name`. |
| `workspace_missing` | The workspace folder is not on the target. |
| `workspace_in_use` | A sandbox of the same agent on the target uses the workspace. |
| `mount_missing` | The source of an extra mount is not on the target. Use `--drop-mounts`. |
| `review_changes` | The sandbox has changes in review mode that you did not apply. |
| `agent_unknown` | The target does not know the agent of the sandbox, or it has no agent file for a built-in agent that you changed on the source. Add the agent file on the target. |
| `backend_unavailable` | The backend does not work on the target. Use `--backend`. |
| `format_unknown` | The target cannot read the form of the disk, or its version of Sandpit does not know a part of the sandbox. |
| `no_space` | The target does not have enough free disk space. |
| `kit_missing` | The target cannot pull a kit of the sandbox. |
| `kit_approval_required` | No grant on the target covers the permissions of the kits, and approvals are off. |
| `sensitive_folder` | The workspace or a mount on the target is the home folder of the user, holds it, or has keys or logins. Use `--workspace` or `--drop-mounts`, or accept the folder with `--allow-sensitive-folders`. See [Sensitive folders](workspaces.md#sensitive-folders). |

## Correct problems

| Problem | What to do |
|---|---|
| `Host key verification failed` | Connect to the server once with `ssh`. Check and accept its host key. |
| `Permission denied` | Add your SSH key to the SSH agent with `ssh-add`, or set the key in `~/.ssh/config`. |
| ssh exits with code 127 | Install Sandpit on the server. Make sure that a non-interactive SSH session finds `sandpit` (see [Prepare the server](#prepare-the-server)). |
| The daemon refuses the request with HTTP 401 | Give a valid token: save the host with `sandpit host add`, or set `SANDPIT_TOKEN`. A token that expired or that was revoked does not work: make a new token on the server, and save the host again. |
| The daemon refuses the request with HTTP 403 and `insufficient_scope` | Use a token with the scope that the message names. |
| "the server in front of the Sandpit daemon at HOST asks for a login" | The tunnel or the reverse proxy refuses the request before it gets to the daemon. Give its headers with `--header` (see [Connect over HTTP](#connect-over-http)). If you gave them, check their values and the policy of that server. A service token can have expired. |
| The server in front of the daemon answers HTTP 502, 503 or 530 | The tunnel or the reverse proxy does not reach the daemon. On the server, check that the daemon runs, and that the server sends the requests to the address of `remote.http.listen`. |
| The connection to an `http://127.0.0.1` host fails | Run `sandpit doctor` on the computer of the daemon. When the line `HTTP listener` has a warning, another program can have the port. Check the SSH tunnel, if you use one. |
| The connection to a `tcp://` host fails | Check the address, the port and the setting `remote.tls.listen` on the server. When the client certificate has expired, or the server has a new CA certificate, make a new client bundle on the server. |
