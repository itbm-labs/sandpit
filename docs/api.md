# Local API

This page explains the REST API of the Sandpit daemon: the transports, the
tokens and the access rules, the main endpoints with `curl` examples, the
event stream and the SDKs. Editors, orchestrators, CI systems and other
agents can use this API to control sandboxes.

## Transport and access

- On Linux and macOS, the API is HTTP with JSON over a Unix socket. The
  default socket is `$XDG_RUNTIME_DIR/sandpit/sandpitd.sock`, for example
  `/run/user/1000/sandpit/sandpitd.sock`. On macOS, it is
  `~/.sandpit/run/sandpitd.sock`.
- The socket has mode 0600. The daemon also checks the peer credentials of
  each connection. It accepts only processes of the same user, and root.
- The Go SDK and the CLI check the peer credentials of the socket too. They
  send nothing to a process of another user, for example one that made
  `/tmp/sandpit-<uid>` first. A client in another language should do the
  same check (`SO_PEERCRED` on Linux).
- On Windows, the API is HTTP with JSON over a named pipe. See
  [The named pipe on Windows](#the-named-pipe-on-windows).
- The daemon ignores the host name in the URL. The examples use
  `http://sandpitd`.
- All paths start with `/v1`. A breaking change needs `/v2`.
- No guest can reach the socket or the pipe. The daemon never mounts it in
  a sandbox, and the gateway has no route to it.
- The CLI, the desktop app, the terminal dashboard and the SDKs use only
  this API.

Other processes of your user can use the API, as with the Docker socket.

Clients on other computers can use the API over SSH, over mutual TLS, or
over HTTP through a tunnel or a reverse proxy. Each of their requests needs a
token. See
[Remote access](#remote-access) and [Tokens and scopes](#tokens-and-scopes).

### The named pipe on Windows

- The name of the pipe is `\\.\pipe\sandpitd-<SID>-<hash>`. `<SID>` is the
  security identifier (SID) of your user. `<hash>` is the first 8 hex
  digits of the SHA-256 of the runtime folder, in lower case. So two
  daemons of one user with two runtime folders get two pipes.
- The access list of the pipe gives access only to your user and to
  LocalSystem. The pipe refuses connections from other computers.
- The daemon checks the process at the other end of each connection. It
  accepts only a process of your user that has all the access of your
  user: its token is not restricted, it is not in an AppContainer, and its
  integrity level is Medium or higher. So the jailed helper of a sandbox
  cannot use the API.
- The Go SDK and the CLI check the daemon process in the same way before
  they send a request.
- `curl` cannot connect to a named pipe. On Windows, use the Go SDK or
  another HTTP client that can use a named pipe.

### Remote access

The daemon has three more ways in, for clients on other computers:

| Way in | Address | Setting |
| --- | --- | --- |
| The remote socket | `$XDG_RUNTIME_DIR/sandpit/sandpitd-remote.sock`, or the named pipe `\\.\pipe\sandpitd-remote-<SID>-<hash>` on Windows. | `remote.ssh`. It is on by default. |
| The TLS listener | The TCP address of the setting. | `remote.tls.listen`. It is off by default. |
| The HTTP listener | The TCP address of the setting. It is always a loopback address. | `remote.http.listen`. It is off by default. |

- A client gets to the remote socket over SSH. It runs
  `sandpit system dial-stdio` on the server, and that command connects to
  the remote socket. The remote socket accepts only processes of the
  same user, as the local socket does.
- The TLS listener accepts only TLS 1.3. Each client needs a certificate
  from the client CA of the daemon, and a token.
- The HTTP listener has no encryption. A tunnel or a reverse proxy on the
  same computer brings the requests of other computers to it. See
  [Connect over HTTP](remote.md#connect-over-http).
- Each request on the remote socket, on the TLS listener or on the HTTP
  listener needs a token.
- `GET /v1/system/remote` shows the state of these ways in. For the TLS
  listener, it shows the address and the names of the server certificate.
  It also shows the SHA-256 fingerprint of the client CA, and the expiry
  and the SHA-256 fingerprint of the server certificate. For the HTTP
  listener, it shows the address. An earlier daemon does not send `http`.
- `POST /v1/system/remote/tls-clients` makes a client bundle for the TLS
  listener. See [Tokens and remote access](#tokens-and-remote-access).

See [Remote daemons](remote.md) to prepare the server and the clients.

### Tokens and scopes

A client sends a token in the `Authorization` header:

```text
Authorization: Bearer sandpit_<id>_<secret>
```

The daemon never reads a token from a query, so do not put a token in a
URL.

Each token has one scope:

| Scope | What a client can do |
| --- | --- |
| `read` | Read the state of the daemon and of the sandboxes. |
| `run` | Also make, start, stop and remove sandboxes, run commands and copy files. |
| `admin` | Also change the policy, the secrets, the tokens and the daemon settings, and answer approvals. |

- `run` includes `read`, and `admin` includes `run`.
- [API token scopes](api-scopes.md) lists the scope of each operation. The
  extension `x-sandpit-scope` of each operation in `api/openapi.yaml`
  gives the same scope.
- A request on the local socket with no token has the `admin` scope. A
  request on the local socket with a token has the scope of the token.
- A `run` token can use only the host folders in its roots. A `run` token
  with no roots can make only mountless sandboxes. See
  [Tokens and scopes](remote.md#tokens-and-scopes) for its other limits.
- A missing token, a bad token, an expired token or a revoked token gives
  `401 unauthenticated`. The answer has the header
  `WWW-Authenticate: Bearer realm="sandpit"`.
- A scope that is too low gives `403 forbidden` with the reason
  `insufficient_scope`.
- On the TLS listener, a client certificate can name a token. Then the
  request must send that token, else the answer is
  `401 unauthenticated`.
- After 20 failed authentications in one minute from one source, the
  daemon refuses that source for 30 seconds. The answer is
  `503 unavailable` with a `Retry-After` header, and the event stream gets
  an `alert` of the kind `auth-blocked`. Each address of the TLS listener
  is one source. The remote socket is one source. The local socket has no
  limit. The HTTP listener is one source, and there a request with a valid
  token also works during a block.
- On the HTTP listener, the daemon sends a WebSocket ping each 30 seconds,
  so that a tunnel or a proxy does not close a quiet connection. A client
  can answer it, but it does not have to. The event stream has a comment line
  each 15 seconds.
- The answers of some operations show less to a token below `admin`. For
  example, an operation has no `login` field, and a `browser` approval has
  the URL with no query.

### Select the daemon

With no host, the CLI, the desktop app and the SDKs use the local daemon of
your user. To select another daemon, give a host: `--host` or
`SANDPIT_HOST` for the CLI, `sandpit-desktop --host` for the desktop app,
and the argument of `client.New` for the Go SDK. The desktop app accepts
only a socket or a named pipe on this computer.

| Host | Daemon |
| --- | --- |
| `unix:///path/to/sandpitd.sock`, or `/path/to/sandpitd.sock` | The daemon on that Unix socket. |
| `npipe:////./pipe/NAME`, or `npipe://./pipe/NAME` | The daemon on the named pipe `\\.\pipe\NAME`. Windows only. |
| `ssh://[USER@]HOST[:PORT][/SOCKET]` | A daemon over SSH. The client runs the system `ssh` program with `sandpit system dial-stdio`. `/SOCKET` selects another socket on the server. |
| `tcp://HOST:PORT` | The TLS listener of a daemon. The client needs a client bundle. |
| `https://HOST[:PORT]` | The HTTP listener of a daemon, behind a tunnel or a reverse proxy. The CLI and the Go SDK accept it. |
| `http://127.0.0.1:PORT` | The HTTP listener of a daemon on this computer, or an SSH tunnel to it. The CLI and the Go SDK accept it, and only for a loopback address. |
| `NAME` | A host that `sandpit host add` saved. Only the CLI accepts a saved host. The name `local` always selects the local daemon. |

These variables give the credentials of a remote host:

| Variable | Use |
| --- | --- |
| `SANDPIT_TOKEN` | The token. |
| `SANDPIT_TLS_BUNDLE` | The path of the client bundle file of a `tcp://` host. |
| `SANDPIT_HEADERS` | The extra headers of an `https://` or an `http://` host, with one `Name: value` on each line. The CLI and the Go SDK read it. |
| `SANDPIT_SSH_COMMAND` | Another `ssh` program. |

- In an `npipe://` host, `NAME` must not be empty. It must not have a
  slash, a backslash or a control character. The full name
  `\\.\pipe\NAME` has at most 256 characters.
- Only a pipe on this computer works.
- On Linux and macOS, an `npipe://` host gives the error "a named pipe
  (npipe://) works only on Windows".
- `GET /v1/system/info` shows the address of the API in `api_address`, for
  example `unix:///run/user/1000/sandpit/sandpitd.sock`, or
  `npipe:////./pipe/NAME` on Windows. It also shows `client`, the access
  of the request: the transport (`local`, `ssh`, `tls` or `http`) and the scope.
  For a request with a token, `client` also has the ID and the name of the
  token. On the TLS listener, it also has the subject of the client
  certificate.

## The OpenAPI file

The file `api/openapi.yaml` in the repository defines the API (OpenAPI
3.1). Use it to make a client in another language. The Go SDK is generated
from it, and the types and calls of the TypeScript and Python SDKs come
from it. See [SDKs for TypeScript and Python](sdks.md).

- The list endpoints that this version added answer an object with
  `items`, for example `{"items": [...]}` for `GET /v1/kits`. The older
  list endpoints, for example `GET /v1/sandboxes`, answer an array.
- Text that comes from a guest, a kit, an MCP server, a plug-in or a
  credential helper is untrusted. Show it only as escaped text.

## Use the API with curl

Set a variable for the socket:

```console
$ SOCK="$XDG_RUNTIME_DIR/sandpit/sandpitd.sock"
```

On macOS, use this command:

```console
$ SOCK="$HOME/.sandpit/run/sandpitd.sock"
```

Check that the daemon works:

```console
$ curl --unix-socket "$SOCK" http://sandpitd/v1/system/health
{"status":"ok"}
```

Get information about the daemon and the host:

```console
$ curl --unix-socket "$SOCK" http://sandpitd/v1/system/info
```

## Requests and responses

### Errors

An error has a JSON body with a stable code:

```json
{"code": "not_found", "message": "<what went wrong>", "hint": "<what to do>"}
```

| Code | HTTP status | Meaning |
| --- | --- | --- |
| `invalid_argument` | 400 | The request is not valid. |
| `unauthenticated` | 401 | The request has no valid token. See [Tokens and scopes](#tokens-and-scopes). |
| `forbidden` | 403 | The request is not permitted. |
| `not_found` | 404 | The object does not exist. |
| `conflict` | 409 | The request conflicts with the current state. |
| `too_many_requests` | 429 | A limit of open connections is reached, for example 4 viewers of a display. Try again when a connection closes. |
| `internal` | 500 | An error in the daemon. |
| `not_implemented` | 501 | This version of Sandpit does not have the feature. The message is "FEATURE is not available in this version of Sandpit." |
| `unavailable` | 503 | A part of the daemon or of the host is not available. |

`hint`, when it is present, gives a command or an action that can correct
the error.

Some errors also have `reason`, a stable detail code. Use it together with
`code`, because one reason can come with more than one code:

| Reason | Meaning |
| --- | --- |
| `insufficient_scope` | The token does not have the scope that the operation needs. The code is `forbidden`. |
| `org_locked` | The organisation policy does not allow the change. |
| `org_policy_invalid` | The organisation policy is not valid or has expired, so the daemon refuses the request. |
| `kit_invalid` | A kit is not valid. |
| `kit_too_large` | A kit is larger than a limit. |
| `kit_capability_unsupported` | A kit needs a capability type that this daemon does not support. The message names the type. |
| `kit_approval_required` | The kits ask for more than their grant, and the daemon cannot ask for an approval. The hint gives the kits to approve. |
| `kit_credential_missing` | A kit needs a credential that has no secret. |
| `port_closed` | No server listens on the port of the sandbox. The code is `conflict`. |
| `display_off` | The sandbox has no display. The code is `conflict`. |
| `host_only` | Only a client on the computer of the daemon can change the setting. The code is `forbidden`. |
| `sensitive_folder` | The workspace or a mount is the home folder of the user, holds it, or has keys or logins. The code is `forbidden`. The message names what an agent can read there. Ask the user, then send the request again with `allow_sensitive_folders`. See [Sensitive folders](workspaces.md#sensitive-folders). |
| `agent_running` | The agent session runs already, so the request cannot give it arguments or an earlier conversation. The code is `conflict`. Attach to the session with no `agent_args` and no `resume`, or wait until the agent ends. |

### The terminal of the client

The requests that can start a session accept a `Sandpit-Terminal` header:
the create, the start and the recreate of a sandbox, and
`POST /v1/sandboxes/{id}/exec`. It tells the programs in the sandbox which
colours and features the terminal of the user has:

```text
Sandpit-Terminal: COLORTERM=truecolor; TERM_PROGRAM=iTerm.app; TERM_PROGRAM_VERSION=3.5.0
```

- The names are `COLORTERM`, `TERM_PROGRAM` and `TERM_PROGRAM_VERSION`. A
  value has 1 to 64 letters, digits, spaces and characters of `._+:/()-`.
  The daemon ignores each other name and value.
- The agent session gets the variables when it starts. A session of `exec`
  gets them when `tty` is `true`.
- A variable of `env`, of the sandbox or of the session, has priority.
- With no header, an agent session keeps the variables of the last client.
  When the terminal of the user has none of the variables, send the value
  `none`. Then the agent does not get those of an earlier terminal.
- In the Go SDK, use the option `client.WithTerminal`. The CLI sends the
  values of its environment, or `none` in a terminal that has none.

### Idempotency

`POST` requests accept an `Idempotency-Key` header. If you send the same
key, method and path again in 24 hours, the daemon returns the first
response again. Use a new random key for each operation, and the same key
when you send the request again after a network error.

- A response that the daemon sends again has the header
  `Idempotent-Replayed: true`.
- The daemon keeps a response for the caller that sent it: its token, or
  the local socket with no token. Another caller with the same key gets
  its own response.
- The same key with another query or another body gives `409 conflict`.
- A request that comes while the first request with its key still runs
  waits for the first response, for up to 2 minutes. After that, it gives
  `409 conflict`.
- `POST /v1/templates/import` and `POST /v1/sandboxes/import` send a tar
  stream. The daemon keeps no response for them, so the same key runs the
  request again.
- `POST /v1/tokens` and `POST /v1/system/remote/tls-clients` return a
  secret once. The daemon keeps no response for them. The same key after a
  `2xx` response gives `409 conflict`, so that a retry does not make a
  second token or bundle. The same key after an error runs the request
  again.
- The daemon ignores the header on a `PUT`. A `PUT` replaces a value, so
  the same `PUT` again has the same result.
- The daemon does not keep a response with a `5xx` status, or a response
  body larger than 256 KiB. A request with the same key then runs again.
- The daemon does not check the current state when it sends a kept
  response again. For example, `POST /v1/sandboxes/{id}/ports` with the
  key of an earlier publish gives the first `201` again, also after you
  removed the port. Use a new key for each new publish.
- A login request with the key of an earlier login gives the operation of
  that login. It does not start a new login, which would replace the first
  one.

### Long operations

Some requests start a long operation. The daemon returns `202 Accepted`
with an operation object:

```json
{"id": "<operation id>", "kind": "sandbox.create", "state": "running", "created_at": "2026-11-28T10:15:02Z"}
```

| Kind | Request | `target` |
| --- | --- | --- |
| `sandbox.create` | `POST /v1/sandboxes` | The sandbox ID. |
| `sandbox.start` | `POST /v1/sandboxes/{id}/start` | The sandbox ID. |
| `sandbox.stop` | `POST /v1/sandboxes/{id}/stop` | The sandbox ID. |
| `sandbox.restart` | `POST /v1/sandboxes/{id}/restart` | The sandbox ID. |
| `sandbox.remove` | `DELETE /v1/sandboxes/{id}` | The sandbox ID. |
| `template.pull` | `POST /v1/templates/pull` | The template reference. For the template of an agent, it can be the name of the agent. |
| `template.save` | `POST /v1/templates/save` | The full reference of the new template, for example `docker.io/library/my-template:1`. |
| `secret.login` | `POST /v1/secrets/{scope}/{name}/login` | The secret, as `<scope>/<name>`. |
| `template.import` | `POST /v1/templates/import` | The reference of the new template. |
| `template.push` | `POST /v1/templates/push` | The full reference in the registry. |
| `builder.release` | `POST /v1/sandboxes/{id}/release` | The ID of the builder sandbox. |
| `kit.pull` | `POST /v1/kits/pull` | The kit reference. |
| `sandbox.recreate` | `POST /v1/sandboxes/{id}/recreate` | The sandbox ID. |
| `sandbox.import` | `POST /v1/sandboxes/import` | The name of the new sandbox. |
| `checkpoint.create` | `POST /v1/sandboxes/{id}/checkpoints` | The sandbox ID. |
| `checkpoint.restore` | `POST /v1/sandboxes/{id}/checkpoints/{checkpoint}/restore` | The sandbox ID. |
| `sandbox.fork` | `POST /v1/sandboxes/{id}/fork` | The name of the new sandbox. |
| `mcp.login` | `POST /v1/mcp/servers/{scope}/{name}/login` | The server, as `<scope>/<name>`. |
| `agent.update` | `POST /v1/agents/{name}/update` | The agent. |

The `state` of an operation is `pending`, `running`, `succeeded` or
`failed`. Read `GET /v1/operations/{id}`, or read the `operation` events of
the event stream. The daemon keeps a finished operation for 1 hour.

To follow an operation, let the daemon wait for the next change:

1. Send `GET /v1/operations/{id}?wait=30`. The answer comes at once.
2. Read `revision` in the answer.
3. Send `GET /v1/operations/{id}?wait=30&revision=<revision>`. The answer
   comes when the state, the progress text or the login changes, and after
   30 seconds at the latest.
4. Do steps 2 and 3 again until the state is `succeeded` or `failed`.

`wait` is a number of seconds from 0 to 60. An older daemon ignores `wait`
and answers at once, and its operation has no `revision`. Then wait for some
time between two requests. The SDKs do all of this in their `wait` function.


- A failed operation has `error`, with the fields of an error answer.
- When it ends, an operation has `sandbox` with the sandbox, and a
  `template.pull`, a `template.save`, a `template.import`, a
  `template.push` or an `agent.update` has `template` with the template.
  A `checkpoint.create` or a `checkpoint.restore` has `checkpoint`. See
  [Checkpoints and forks](#checkpoints-and-forks).
- `warnings` tells what is special in the result. For example, the registry
  does not have the base image, and the daemon used another one. The warnings
  of a new sandbox are in `sandbox.warnings`.
- While an operation downloads the layers of a template, it has `download`
  with `done_bytes` and `total_bytes`. The layers that the host has already
  do not count. The `operation` events never have it, so ask for
  `GET /v1/operations/{id}` to show the progress of a download.
- A `secret.login` or an `mcp.login` has `login`, which tells you what to
  do. Only the answers of the API have `login`, and only for a caller with
  the `admin` scope. The `operation` events never have it. See
  [OAuth logins](#oauth-logins).
- `DELETE /v1/operations/{id}` cancels an operation of these kinds that
  has not ended: `sandbox.create`, `secret.login`, `mcp.login`,
  `template.pull`, `template.save`, `template.push`, `template.import`,
  `kit.pull`, `sandbox.import`, `agent.update`, `checkpoint.create`,
  `checkpoint.restore` and `sandbox.fork`. A cancel of a login or of an agent
  update needs the `admin` scope. The answer is `202` with the operation.
  The operation then ends in the state `failed`, with the code `conflict`
  and the message "the operation was cancelled". An operation of another
  kind, or an operation that has ended, gives `409 conflict`.
- The cancel of a `sandbox.create` removes the new sandbox. When the create
  found a sandbox that exists, the sandbox stays, and only its start stops.
  `DELETE /v1/sandboxes/{id}?force=true` also stops the create of the
  sandbox, and the pull of its template.

## Sandboxes

Make a sandbox for a workspace and start it:

```console
$ curl --unix-socket "$SOCK" -X POST \
    -H 'Content-Type: application/json' \
    -H "Idempotency-Key: $(uuidgen)" \
    -d '{"agent": "claude", "workspace": "/home/me/src/my-app"}' \
    http://sandpitd/v1/sandboxes
```

The request accepts these fields: `agent` (required), `name`, `workspace`,
`mode` (`direct`, `mountless`, `clone` or `review`), `template`, `backend`,
`resources`, `mounts`, `shadows`, `worktree`, `worktree_from`, `include`,
`include_uncommitted`, `clone_origin`, `ssh_agent`, `env`, `agent_args`,
`agent_config`, `personal`, `allow_sensitive_folders`, `ports`, `workdir`,
`pull`, `allow_network`, `deny_network`, `labels`, `kits`, `reject_capabilities`,
`kit_options`, `mcp`, `credentials`, `accounts`, `restart_policy`,
`idle_timeout_seconds`, `auto_remove`, `model`, `ask`, `start` (default
`true`) and `start_agent` (default `true`). If a sandbox for the same
workspace, agent and mode exists, the operation returns it.

- `agent` is `claude`, `codex`, `gemini`, `antigravity`, `copilot`,
  `cursor`, `droid`, `goose`, `grok`, `kiro`, `opencode`, `pi`,
  `docker-agent`, `shell`, or the name of an agent of your own. See
  [Agents](agents.md). `GET /v1/agents` lists the agents.
- `backend` is `auto`, `gvisor`, `libkrun`, `vz`, `openvmm` or `microvm`,
  or the name of a [driver plug-in](plugins.md). With no `backend`, the
  daemon uses the `backend` setting. `auto` selects the first backend that
  works on the host: `libkrun`, then `vz`, then `openvmm`, then `gvisor`.
  It never selects a plug-in. `microvm` is `libkrun` on Linux, `vz` on
  macOS and `openvmm` on Windows. `krun` is another name for `libkrun`. A
  backend that does not work on the host, or a backend of another
  operating system, gives `503 unavailable` with the reason. For example,
  `openvmm` on Linux gives "the openvmm backend needs Windows".
- `mounts` lists the extra folders. A `destination` is an absolute path in
  the sandbox, or a path that starts with `~/`, for the home folder of the
  sandbox user. The sandbox object shows the absolute path.
- `agent_args` are the arguments that the sandbox keeps for each start of
  its agent. For the arguments of one run, see
  [Run an agent](#run-an-agent).
- `start_agent: false` starts the sandbox with no agent session. The next
  start of the sandbox starts the agent again.
- `agent_config` gives the sandbox a read-only copy of the user's own
  instructions, skills and commands for the agent, or leaves them out. The
  default is the setting `agent_config`. It needs the `admin` scope. A
  sandbox with a workload kit, and an agent with no such files (`shell`),
  give `400 invalid_argument`. See
  [Share your configuration of an agent](agents.md#share-your-configuration-of-an-agent).
- `personal: false` makes the sandbox without the personal setup of the
  settings. The default is `true`. The sandbox then has `personal: false`.
  See [Your personal setup](personal.md).
- `allow_sensitive_folders` accepts a home folder, or a folder with keys or
  logins. It needs the `admin` scope. See
  [Sensitive folders](workspaces.md#sensitive-folders).
- `kits` lists at most 32 kits, the workload kit first. Each item has
  `ref` and `args`, the arguments of the kit. With no workload kit, the
  kits add to the template of the agent, or to `template`. A sandbox with a
  workload kit cannot have a `template`. `reject_capabilities` lists the optional capability
  types to turn off, for example `clipboard@1`. `kit_options` gives host
  values for some capability types, for example `ssh_agent_socket`. A
  kit option that is a host path needs the `admin` scope. See
  [Make a sandbox from kits](kits.md#make-a-sandbox-from-kits).
- `mcp: false` turns off the MCP gateway for this sandbox. The default is
  `true`: the sandbox gets the gateway when the setting `mcp.gateway` is
  on. See [MCP servers](#mcp-servers).
- `credentials: false` gives the sandbox no credentials: no service of its
  agent and no custom secret. The gateway then adds no secret to its
  requests. The default is `true`. The value does not change the
  credentials of the kits. A sandbox keeps the value that it got at the
  create, also after a move. When a sandbox with credentials exists for the
  request, the answer is `409 conflict`.
- `mode: "review"` needs a `workspace`. Each entry of `mounts` must have
  `read_only: true`, else the request gives `400 invalid_argument`. See
  [Review mode](#review-mode).
- `ports` lists the ports to publish, at most 32, for example
  `[{"host_port": 8080, "guest_port": 3000}]`. The items are the same as the
  body of a [port publish](#published-ports). The daemon reserves the host
  ports before the operation starts: a host port in use gives
  `409 conflict`, and the daemon makes no sandbox. For an existing sandbox,
  the daemon publishes the ports that the sandbox does not have.
- `workdir` is the folder where the agent and the commands start: a path in
  the workspace, for example `packages/api`, or an absolute path in the
  sandbox. See [Working folder](workspaces.md#working-folder).
- `pull` is `missing` (the default), `always` or `never`. See
  [When a new sandbox pulls its template](templates.md#when-a-new-sandbox-pulls-its-template).
- `allow_network` and `deny_network` are lists of
  [host patterns](network-policy.md#host-patterns), at most 128 together.
  The daemon adds one network rule of the sandbox for each host before the
  first start. A rule that is not correct gives `400 invalid_argument`, and
  the daemon makes no sandbox. `allow_network` needs the `admin` scope.
- `labels` are key and value pairs for tools, for example
  `{"io.sandpit.env.key": "web"}`. A sandbox has at most 32 labels. A key
  has 1 to 128 characters: lower-case letters, digits, `.`, `_`, `/` and
  `-`. It starts and ends with a letter or a digit. A value has at most
  512 bytes of printable text. A create with other labels for an existing
  sandbox gives `409 conflict`: "sandbox NAME exists with other labels". To
  change labels, see [Change a sandbox](#change-a-sandbox).
- `base_image` is the registry reference of an image of your own, for example
  the image of a dev container. The daemon makes the official template of the
  agent on this image. It does not work with `template`. The daemon needs the
  function `base-image`.
- `mode: "clone"` needs a `workspace` that is the top folder of a Git
  repository, and no `shadows` and no `worktree`. Otherwise the request
  gives `400 invalid_argument`. When the host repository has a remote
  `sandpit-<name>` with another URL, the request gives `409 conflict`. The
  clone gets the remote `origin` of the host repository, unless
  `clone_origin` is `false` or the setting `clone.origin` is off. See
  [Clone mode](workspaces.md#clone-mode).
- `worktree` makes a Git worktree with this branch on the host. The new branch
  starts at `worktree_from` (a commit, a branch or a tag), or at the current
  commit of the workspace.
- `include` and `include_uncommitted` copy host files that Git does not have
  into the clone or the new worktree. `include` has at most 100 patterns in
  the syntax of `.gitignore`. A request with one of them needs
  `mode: "clone"` or `worktree`, else it gives `400 invalid_argument`. See
  [Copy files that Git does not have](workspaces.md#copy-files-that-git-does-not-have).
- `ssh_agent` turns on SSH agent forwarding, for example
  `{"enabled": true, "keys": ["SHA256:..."], "confirm": true}`. With
  `enabled`, `keys` must have at least one key. `confirm` (an approval for
  each signature) defaults to `true`. The settings are fixed when the
  sandbox is made. A request with other `ssh_agent` settings for an
  existing sandbox gives `409 conflict`. See
  [SSH agent forwarding](credentials.md#ssh-agent-forwarding).
- `accounts` gives the name of an account for a service, for example
  `{"github": "work"}`. The sandbox then uses the secret of the scope
  `account_work` for `github`, and never the global secret. The secret must
  exist. The accounts are fixed when the sandbox is made. See
  [Accounts](credentials.md#accounts).
- `restart_policy` is `no` (the default) or `unless-stopped`.
  `idle_timeout_seconds` is 0 (off, the default) or 60 or more.
  `auto_remove` removes the sandbox when it stops. It does not work with
  `unless-stopped`. See [Restart policy](concepts.md#restart-policy),
  [Idle timeout](concepts.md#idle-timeout) and
  [Automatic removal](concepts.md#automatic-removal).
- `model` is the model server that the agent uses, for example
  `{"provider": "ollama", "name": "my-model"}`. The other keys are
  `base_url` and `context_window`. With no `model`, the setting
  `agent_models` applies. The provider `none` selects the model service of
  the agent. The value is fixed when the sandbox is made. A server that is
  not OpenRouter with its usual URL needs the `admin` scope. To check a
  server before the create, use `POST /v1/models/check`. See
  [Local models](local-models.md).
- `ask: true` keeps the permission prompts of the agent. With no `ask`, a
  new sandbox gets the value of the setting `agent_ask`, and an existing
  sandbox keeps its value. See [Permission prompts](agents.md#permission-prompts).
- When the host does not have the official template of the agent, the
  daemon makes it. The operation shows the progress, as for a pull. See
  [Agent templates on first use](templates.md#agent-templates-on-first-use).
- A `template` with the value `slim`, `docker` or `full` selects a
  [base template](templates.md#base-templates). For an agent with an
  official template, the sandbox gets that agent on the base template. The
  sandbox of the answer then has `template.base`, the name of its base
  template. A daemon that knows these names has `base-templates` in the
  `features` of `GET /v1/system/info`. An older daemon pulls an image with
  this name from Docker Hub, so look for the feature first.
- When a sandbox exists for the request and its base template does not have
  all that the `template` of the request has, the answer is
  `409 conflict`.
- A `template` with the official name of another Sandpit version or of
  another base template gives `404 not_found` with a hint, when the host
  does not have it.

Read the operation (see [Long operations](#long-operations)):

```console
$ curl --unix-socket "$SOCK" "http://sandpitd/v1/operations/OPERATION_ID?wait=30&revision=1"
```

Other calls:

| Task | Request |
| --- | --- |
| List sandboxes | `GET /v1/sandboxes` (filters: `workspace`, `agent`, `label`; and `usage` and `helpers`) |
| Get a sandbox | `GET /v1/sandboxes/{id}` (an ID or a name) |
| Start | `POST /v1/sandboxes/{id}/start` (`start_agent=false` starts it with no agent session) |
| Stop | `POST /v1/sandboxes/{id}/stop?timeout=10` |
| Restart | `POST /v1/sandboxes/{id}/restart?timeout=10` |
| Change the settings | `PATCH /v1/sandboxes/{id}`. See [Change a sandbox](#change-a-sandbox). |
| Read the logs | `GET /v1/sandboxes/{id}/logs?tail=100&follow=true`. See [Logs of a sandbox](#logs-of-a-sandbox). |
| Remove | `DELETE /v1/sandboxes/{id}?force=true`. With `worktree=true`, also the Git worktree that is the workspace: a worktree with work that is lost gives `409 conflict`, also with `force`. |
| Check the clone of a sandbox in clone mode | `POST /v1/sandboxes/{id}/clone/check` |
| Make a kit sandbox again from its kits | `POST /v1/sandboxes/{id}/recreate`. See [Kits](#kits). |

```console
$ curl --unix-socket "$SOCK" -X POST http://sandpitd/v1/sandboxes/claude-my-app/stop
```

The list accepts these query parameters:

- `label=key=value` shows only the sandboxes with that label. Repeat the
  parameter for more labels, at most 32. A sandbox must have all of them.
  A label that is not valid gives `400 invalid_argument`, never the full
  list.
- `usage=true` measures the CPU and memory use of each running sandbox, in
  `cpu_usage_ns` and `memory_usage_bytes`. The answer is then slower: the
  daemon asks at most 8 helpers at the same time, and waits at most
  2 seconds for each.
- `helpers=true` also shows the helper sandboxes, which run local MCP
  servers or make the template of an agent file. The daemon makes and
  removes these sandboxes. They have the field `helper`.

```console
$ curl --unix-socket "$SOCK" 'http://sandpitd/v1/sandboxes?label=io.sandpit.env.key=web&usage=true'
```

The operation of a stop has no `sandbox` at its end when the daemon removed the
sandbox because of its `auto_remove`.

### Logs of a sandbox

`GET /v1/sandboxes/{id}/logs` gives the output of the agent session and the log
of the helper process. The daemon keeps the logs after a stop. The answer has
the type `application/x-ndjson`, with one JSON object on each line:

```console
$ curl --unix-socket "$SOCK" 'http://sandpitd/v1/sandboxes/claude-my-app/logs?tail=2'
{"message":"All tests pass.","source":"agent","time":"2026-05-01T12:00:00.123Z"}
{"message":"level=INFO msg=\"the guest agent is ready\"","source":"helper","time":"2026-05-01T12:00:01.456Z"}
```

| Parameter | Meaning |
| --- | --- |
| `source` | `agent` or `helper`. Without it, the answer has both. |
| `tail` | The number of the last entries of each source. Without it, the answer has all entries. |
| `follow` | With `true`, the answer stays open and gives the new entries. It ends when the sandbox stops, or when the daemon stops. |

- `message` is one line of text with no control characters. It is untrusted data
  of the sandbox. Escape it before you show it in a web page.
- With `follow`, the daemon sends an empty line each 15 seconds when there is no
  new entry. Skip the empty lines.
- A client that reads too slowly misses entries. Then one entry tells how many.

The scope is `run`, and not `read`, because the output of an agent can hold
private data.

### Change a sandbox

`PATCH /v1/sandboxes/{id}` changes the settings in the body. The other settings
stay. The answer is the sandbox:

```console
$ curl --unix-socket "$SOCK" -X PATCH \
    -H 'Content-Type: application/json' \
    -d '{"resources": {"memory_bytes": 8589934592}, "remove_env": ["DEBUG"], "idle_timeout_seconds": 7200}' \
    http://sandpitd/v1/sandboxes/claude-my-app
```

The body accepts `resources`, `env`, `remove_env`, `add_mounts`,
`remove_mounts`, `allow_sensitive_folders`, `add_shadows`, `remove_shadows`,
`restart_policy`, `idle_timeout_seconds`, `auto_remove`, `labels` and
`remove_labels`.

- `restart_policy`, `idle_timeout_seconds`, `auto_remove`, `labels` and
  `remove_labels` apply at once. The other settings apply at the next start.
  While the sandbox runs, `pending` has the settings that wait, with only the
  names of the environment variables.
- The disk limit of a microVM can only grow: a smaller `disk_bytes` gives
  `400 invalid_argument`.
- `add_mounts` replaces the extra mount with the same `destination`.
  `remove_mounts` lists guest paths. Neither can change the workspace. A
  folder in `add_mounts` that is a home folder, or that has keys or logins,
  needs `allow_sensitive_folders` and the `admin` scope, as at a create.
- `add_shadows` takes the same paths and patterns as `shadows` of a create. A
  pattern gives a shadow to each path that matches at the update.
  `remove_shadows` takes paths only.
- The mounts and the shadows of a sandbox with kits cannot change.
- `labels` sets the labels in the body, and the other labels stay.
  `remove_labels` lists keys. The daemon needs the function `update-labels`.

### The sandbox object

A sandbox object has these fields, and others:

| Field | Value |
| --- | --- |
| `state` | `creating`, `stopped`, `starting`, `running`, `stopping`, `removing` or `error`. |
| `error` | In the state `error`, the cause. |
| `repair` | In the state `error`, what the sandbox needs before it can start: `create`, `recreate`, `remove` or `state-file`. See below. With no `repair`, a start tries again. |
| `backend` | The backend of the sandbox, for example `libkrun` or `gvisor`. It does not change after the create. |
| `limited` | The features that work only partly: for example `docker`, `docker-network`, `file-events`, `resource-limits`, `helper-jail` and `file-ownership`. |
| `ports` | The [published ports](#published-ports), with their live state. The field is not there when the sandbox has no published ports. |
| `listening_ports` | The TCP ports that programs in the running sandbox listen on, also the ports that are not published. See [Published ports](#published-ports). |
| `clone` | In clone mode: `source` (the host repository), `remote` (`sandpit-<name>`), `path` (the clone in the guest), `ready` (true when the clone is complete) and `origin` (the URL of the remote `origin`). After the first check of the clone, also the time (`checked_at`), the number of commits that only the sandbox has (`unfetched_commits`), the number of commits that you did not merge (`unmerged_commits`), `uncommitted_files`, `stashes`, `branch`, `head` and `branches`. `unchecked` is true when the clone can have more work than these numbers tell. `note` tells why a check or an automatic fetch did not work. To check a running sandbox, use `POST /v1/sandboxes/{id}/clone/check`. |
| `worktree` | Only for a sandbox that made its workspace with `worktree`: `repository` (the main work tree), `branch` and `new_branch` (true when Sandpit made the branch). |
| `copied_files` | The host files that Sandpit copied into the clone or the worktree: `count`, and the first 20 `names`. |
| `shared_with` | The names of the other running sandboxes that write to the workspace, for a sandbox in direct mode. |
| `ssh_agent` | `{"enabled": false}` with no forwarding. Else `enabled`, `keys` and `confirm`. |
| `services` | The credential services with a placeholder in the sandbox. |
| `accounts` | The name of the account of each service that does not use the global secret. |
| `mode` | `direct`, `mountless`, `clone` or `review`. |
| `mounts` | The folders of the host in the sandbox. Each `source` is a real path, with no symbolic links. When the sandbox has a workspace, the first mount is the workspace. In review mode, the workspace mount has `review: true`: it is the read-only lower layer of the overlay. The daemon ignores `review` in a request. |
| `review` | Only in review mode. `pending` is the number of changes that are not applied, at the last check. `files` is the number of these changes without the folders that only hold other changes. `checked_at` is the time of that check. `applied_at` is the time of the last apply or discard. |
| `guard` | The open [workspace alerts](#workspace-alerts): `open` (the number) and `alerts` (the newest 20). The field is not there when the sandbox has no open alert. |
| `labels` | The labels of the sandbox. The field is not there when the sandbox has no labels. |
| `checkpoints` | The number of the [checkpoints](#checkpoints-and-forks) of the sandbox. The field is not there when the sandbox has none. |
| `forked_from` | Only for a fork: the `id` and the `name` of its source, and `checkpoint` when the fork started from a checkpoint. The source can be gone. |
| `pending` | The settings of an update that wait for the next start: `resources`, `mounts`, `shadows`, `shadow_files` (the items of `shadows` that are files) and `env` (only names). |
| `restart_policy`, `idle_timeout_seconds`, `auto_remove` | See [Restart policy](concepts.md#restart-policy), [Idle timeout](concepts.md#idle-timeout) and [Automatic removal](concepts.md#automatic-removal). |
| `last_used_at` | The last use of the sandbox. The daemon measures it about each 30 seconds. |
| `network_received_bytes`, `network_sent_bytes` | The network data of the sandbox since the daemon connected to this run. |
| `memory_usage_bytes` | The memory that a running sandbox uses, in bytes. On vz and openvmm, the guest reports it. `GET /v1/sandboxes/{id}` sets it, and the list with `usage=true`. The field is not there for a sandbox that does not run, or when the daemon cannot measure the memory. See below. |
| `memory_kill` | Only on gVisor, for a running sandbox: the processes that the kernel of the host stopped because of the memory, since the sandbox started. `count` is their number, `at` is the time of the last one, and `reason` is `memory-limit` (the sandbox needed more than its limit) or `host-memory` (the host had no free memory). The sandbox continues to run. `GET /v1/sandboxes/{id}` sets it, and the list with `usage=true`. The field is not there when there is no such process. |
| `cpu_usage_ns` | The CPU time that a running sandbox used since its start, in nanoseconds. On vz and openvmm, the guest reports it. `GET /v1/sandboxes/{id}` sets it, and the list with `usage=true`. The field is not there when the daemon cannot measure it. |
| `operation` | The ID of the operation that works on the sandbox now, for example the create of another client. Only `GET /v1/sandboxes/{id}` sets it, and only in the states `creating`, `starting`, `stopping` and `removing`. |
| `kit` | Only for a sandbox with kits: `refs` (the kit references) and `phase` (`install` or `runtime`). `GET /v1/sandboxes/{id}/kit` gives the full kit state. |
| `helper` | Only for a helper sandbox: `kind` (`mcp` for a local MCP server, `build` for the template of an agent file), `parent` (the sandbox that uses it) and `server` (the name of the MCP server). |
| `agent_status` | What the agent of a running sandbox does now. See [The state of the agent](#the-state-of-the-agent). |
| `agent_changed` | True when the [agent file](agents.md#where-sandpit-keeps-the-files) of the agent changed after the create. The sandbox keeps the earlier values. Only `GET /v1/sandboxes/{id}` sets it. |

A sandbox with `repair` is not complete, because an operation on it did not
end. A request that starts, saves or exports it gives `409 conflict`, with
a hint. The values of `repair` are:

- `create`: the create did not end. Send the create request again. The
  sandbox keeps its ID and its name, and gets the settings of the new
  request.
- `recreate`: the recreate of a sandbox with kits did not end. Send the
  recreate request again.
- `remove`: the remove did not end. Remove the sandbox again.
- `state-file`: the daemon cannot read the state file of the sandbox. Only
  a remove with `force=true` is possible. The name is the ID when the file
  gives no name.

A newer daemon can have more values. Show the text of `error` for a value
that you do not know.

The helper of the sandbox measures `memory_usage_bytes` and
`cpu_usage_ns`. On libkrun, the memory is the resident memory (RSS) of the
helper process, which holds the memory of the guest. The CPU time is the
CPU time of the helper process. On vz and openvmm, the helper cannot
measure the guest, so the values come from the guest agent: the memory that
programs in the sandbox use, with no page cache, and the time that its CPUs
did work. The microVM can use more memory on the host than this value. On
gVisor, the helper uses one of these sources for the memory:

- The memory counter of the cgroup of the sandbox, when the sandbox has its
  own cgroup. This is the case when the daemon runs as root, or rootless
  with a systemd user scope for each sandbox.
- Else, the sum of the proportional set sizes (PSS) of the runsc sandbox
  and gofer processes. This value is lower: it does not count the kernel
  memory of the sandbox, or the page cache of the host for its files.

On libkrun and gVisor, the memory includes the page cache of the guest. On
gVisor, the CPU time comes from the cgroup of the sandbox, or else from the
runsc processes. The daemon waits at most 2 seconds for the helper. When the
helper does not answer in time, the fields are not there.

### The state of the agent

`agent_status` tells what the agent of a running sandbox does now:

```json
{
  "state": "waiting-permission",
  "since": "2026-11-28T10:15:02Z",
  "source": "hook",
  "guess": false,
  "message": "Permission to use Bash"
}
```

| Field | Value |
| --- | --- |
| `state` | `starting`, `working`, `waiting-input`, `waiting-permission`, `finished`, `failed` or `idle`. See [The states](agent-status.md#the-states). |
| `since` | The start of the state. |
| `source` | How Sandpit knows the state: `hook`, `terminal`, `process` or `output`. See [How Sandpit finds the state](agent-status.md#how-sandpit-finds-the-state). |
| `guess` | True when the state can be wrong. A `waiting-permission` that is a guess tells that a hook of the user can still allow the tool call. |
| `message` | A short text of the agent in one line, at most 200 characters. The field is not there when there is no text. |

- The field is not there for a sandbox that does not run, before the agent
  starts, for a helper sandbox, and for a sandbox that started with an
  older version of Sandpit.
- A later version can add states. Treat a state that your client does not
  know as no state.
- The data comes from programs in the sandbox. Do not trust it, and escape
  the message before you show it as HTML.
- To follow the changes, read the events `agent.state`. Read the sandbox
  first, or after you open the stream: the stream does not send the present
  state.

`agent.state` also comes when only the source, the guess or the message of
a state changed. `previous` is then the same as `state`.

## Review mode

In review mode, the writes of the sandbox go to an overlay. The host
workspace changes only when you apply the changes. See
[Review mode](workspaces.md#review-mode).

| Task | Request |
| --- | --- |
| List the changes | `GET /v1/sandboxes/{id}/diff` (filters: `path`, `git` and `ignored`; and `stat`) |
| Get the changes as a patch | `GET /v1/sandboxes/{id}/diff/patch` (filters: `path` and `ignored`; and `context` and `binary`) |
| Get the patch of the changes that you saw | `POST /v1/sandboxes/{id}/diff/patch` |
| Apply or discard changes | `POST /v1/sandboxes/{id}/apply` |

List the changes, with the number of added and deleted lines:

```console
$ curl --unix-socket "$SOCK" 'http://sandpitd/v1/sandboxes/claude-review/diff?stat=true'
```

Get the patch of one folder:

```console
$ curl --unix-socket "$SOCK" 'http://sandpitd/v1/sandboxes/claude-review/diff/patch?path=src/&context=5'
```

Apply two changes:

```console
$ curl --unix-socket "$SOCK" -X POST \
    -H 'Content-Type: application/json' \
    -d '{"paths": ["src/main.go", "docs/"]}' \
    http://sandpitd/v1/sandboxes/claude-review/apply
```

The diff and the patch also work in clone mode. They compare the clone with the
newest commit that the host repository also has. The diff then has the field
`clone`: `base` and `head` (the commits), `branch`, `commits` (the number of
commits from `base` to `head`) and `uncommitted` (true when `changes` also has
the files that are not committed; false for a stopped sandbox). It has no `git`
and no `ignored`, the changes have no digests and no sizes, and an apply gives
`400 invalid_argument`. A diff gets no commits into the host repository: for
this, use `POST /v1/sandboxes/{id}/clone/check`.

- `path` selects the changes at a path, or in a folder. A path is relative
  to the workspace, or absolute in the workspace. Repeat the parameter for
  more paths. With no `path`, the request selects all changes.
- The changes in `.git` folders and of the paths that `.gitignore` ignores
  are not in `changes`. The diff and the answer of an apply count them in
  `git` and `ignored`. `git` also has `commits`, the number of commits that
  the host does not have. With `git=true` or `ignored=true`, or with a `path`
  that is in a `.git` folder or that is ignored, the changes are in
  `changes`. See [Git data and ignored
  paths](workspaces.md#git-data-and-ignored-paths). An older daemon has no
  `git` and no `ignored` in its answers, and lists all changes.
- The diff has `changes`, `totals`, `truncated`, `hidden`, `git`, `ignored`
  and `warnings`.
  Each change has `path`, `kind` (`added`, `modified`, `deleted` or
  `type_changed`), `old` (the host entry), `new` (the sandbox entry),
  `binary`, `conflict`, `refused`, `notes`, `old_digest` and `new_digest`.
  With `stat=true`, it also has `lines_added` and `lines_deleted`.
- A digest is `sha256:<hex>`, of the content of a file or of the target
  of a symbolic link. It is `dir` for a folder, `other` for another type of
  entry, and `absent` when the entry does not exist.
- The notes are `mode`, `executable`, `setuid-dropped`, `host-code`,
  `host-edited` and `large`. Examine a change with notes before you apply it.
- The paths, the link targets and the patch come from the guest. They are
  untrusted data. Show them only as escaped text.
- The patch has the format of `git diff`, with the content type
  `text/x-diff; charset=utf-8`. `context` is from 0 to 100. The default is
  3. The patch shows a file as binary when the file has a zero byte in its
  first 8000 bytes, or more than 8 MiB. A patch has at most 256 MiB.
- The daemon finds the changes and reads the first 4 MiB of the patch
  before it sends the status. So an error in this part comes as a normal
  error answer. When a larger patch fails after the status, the daemon
  breaks the connection. Do not use a patch that you could not read to
  the end.
- `POST /v1/sandboxes/{id}/apply` takes `paths` (empty means all changes,
  at most 100000), `discard`, `dry_run`, `overwrite`, `merge`,
  `conflict_markers`, `skip_conflicts`, `ignored` and `expect`. Its
  request body can have at most 8 MiB. The body of the other JSON requests
  can have at most 1 MiB.
- The answer of an apply is `200` also when changes are refused or in
  conflict. Each item has `path`, `action` (`write`, `merge`, `delete`,
  `mkdir`, `symlink`, `chmod` or `discard`), `status` (`applied`, `planned`,
  `skipped`, `refused` or `conflict`) and `reason`. The answer also has
  the counts `applied`, `refused` and `conflicts`. When the setting
  `checkpoints.before_apply` is on, `checkpoint` is the ID of the checkpoint
  of the workspace from before the apply. A restore of it undoes the apply.
  `checkpoint_warning` tells which changes the restore does not undo, or why
  there is no checkpoint.
- One change in conflict stops the apply: the daemon writes nothing, and the
  other items have the status `skipped`. These options change this rule:
  - `overwrite` writes the sandbox version over the host version.
  - `merge` merges the text files that the host and the sandbox changed. Such
    an item has the action `merge`. A file with changes to the same lines
    stays in conflict.
  - `conflict_markers`, with `merge`, writes also such a file, with conflict
    markers. The item then has the number of conflicts in `merge_conflicts`.
  - `skip_conflicts` leaves out only the changes in conflict and the changes
    that need them.
  `overwrite` does not work with `merge` and `skip_conflicts`. See [Conflicts
  with the host](workspaces.md#conflicts-with-the-host).
- `dry_run` checks the changes and writes nothing. The items then have the
  status `planned`.
- One apply writes at most 64 GiB of file data.
- `expect` lists the digests that the client saw, for each path:
  `{"path": "README.md", "old_digest": "...", "new_digest": "..."}`. When
  a digest is not the digest now, the change is in conflict. When the
  sandbox file of a change with an `expect` item has no SHA-256 digest,
  apply refuses the change, because it cannot check that the file is the
  file that you saw. The guest agent hashes at most 16 GiB of files for
  one list, so a very large diff can have files with no digest. Apply
  such a file with its path and no `expect` item.
- `POST /v1/sandboxes/{id}/diff/patch` takes `paths`, `context` and
  `expect` in the body, at most 8 MiB. With `expect`, each change of the
  patch must have an `expect` item with the same digests, and each item
  must name a change of the patch. Else the answer is `409 conflict`, and
  there is no patch. The guest reads the files again for the patch, and
  the daemon checks each file against its digest. Send the same `expect`
  items to apply: the apply then writes only the content that the patch
  showed. `sandpit apply -i` and the desktop app do this.
- `discard` removes the selected changes from the diff, and does not copy
  them. The next start of the sandbox removes them from the overlay.
- When the diff is truncated, an apply of all changes needs `paths`.

Errors:

| Case | Answer |
| --- | --- |
| The sandbox is not in review mode. | `400 invalid_argument` |
| A path that is not valid, or a `context` out of range. | `400 invalid_argument` |
| A stopped sandbox on a microVM backend. A stopped gVisor sandbox works. | `409 conflict`, with the hint "Start the sandbox: sandpit start NAME" |
| A patch with `expect`, and the changes are not the changes of `expect`. | `409 conflict`. Get the diff again. |
| The guest agent of the sandbox does not have review mode. | `503 unavailable`. Stop and start the sandbox. |

## Workspace alerts

The daemon makes an alert when a sandbox changes something that can run code
on the host. See [Protected Git paths](workspaces.md#protected-git-paths).

| Method and path | Task |
| --- | --- |
| `GET /v1/guard/alerts` | List the alerts, the newest first. `sandbox` selects a sandbox by ID or name, also a removed one. `closed=true` adds the closed alerts. |
| `GET /v1/guard/alerts/{id}` | Get an alert with its change as a unified diff. |
| `POST /v1/guard/alerts/{id}/restore` | Put the copy back. |
| `POST /v1/guard/alerts/{id}/accept` | Close the alert, and change no file. |
| `DELETE /v1/guard/alerts/{id}` | Delete the alert and its copy. |
| `POST /v1/sandboxes/{id}/guard/check` | Compare the files with the start of the session. Get the open alerts that no earlier call of this operation returned. |

- The list needs the scope `read`. The diff and the check need `run`, because
  they have text of the workspace. The other calls need `admin`: a hook that you
  restore runs on the host.
- `kind` is `git-hook-restored`, `git-config` or `host-file`. `action` tells
  what Sandpit did. `command` is the command line that undoes it.
- The paths, the messages and the diff have text of the sandbox. They are
  untrusted data. Show them only as escaped text.
- A restore of an alert with no copy gives `409 conflict`. `restorable` tells if
  there is one.
- A restore never deletes a file. When another file is in the place, the daemon
  keeps it as a closed alert with the action `replaced`.

## Published ports

A published port makes a TCP port of the guest available on a host
address. See [Published ports](ports.md) for the rules and the limits.

| Task | Request |
| --- | --- |
| List the published ports | `GET /v1/sandboxes/{id}/ports` |
| Publish a port | `POST /v1/sandboxes/{id}/ports` with `{"host_ip": "127.0.0.1", "host_port": 8080, "guest_port": 3000}` |
| Remove the port on all host addresses | `DELETE /v1/sandboxes/{id}/ports?host_port=8080` |
| Remove the port on one host address | `DELETE /v1/sandboxes/{id}/ports?host_port=8080&host_ip=::1` |

Publish a port:

```console
$ curl --unix-socket "$SOCK" -X POST \
    -H 'Content-Type: application/json' \
    -d '{"host_port": 8080, "guest_port": 3000}' \
    http://sandpitd/v1/sandboxes/claude-my-app/ports
```

- `host_ip` is optional. The default is `127.0.0.1`. It is an IP address or
  `localhost`, which is `127.0.0.1`. Other host names give
  `400 invalid_argument`.
- `host_port` 0 selects a free host port. The answer has the host port. See
  [Free host ports](ports.md#free-host-ports).
- `protocol` is optional. Only `tcp` is valid.
- The answer is `201` with the port. It has the read-only fields `sandbox`,
  `state` (`listening`, `stopped` or `failed`), `error`, `created_at`,
  `connections` and `auto`. The daemon ignores these fields in a request.
- When the sandbox runs, the daemon opens the host port at once. When the
  sandbox is stopped, or while the daemon makes the sandbox, the daemon
  keeps the port with the state `stopped` and opens it at the next start.
  If the create of the sandbox fails, the daemon releases the host address.
- A publish that is the same as a published port also gives `201`, with
  the same `created_at`. For a port with the state `failed`, the daemon
  tries to open the host port again.
- Errors: `400` for a port out of range, another protocol or a host
  address that is not valid; `403 forbidden` when the daemon cannot listen
  on the port, for example below 1024; `404` for an unknown sandbox; `409
  conflict` when another program or another sandbox uses the host address,
  when this sandbox has the host address for another guest port, when the
  sandbox has 32 ports, or when the daemon removes the sandbox.
- A `DELETE` gives `204`. With no published port on that host port, it
  gives `404` with the hint `List the published ports with: sandpit port ls
  NAME`.
- See [Idempotency](#idempotency) before you send a publish again with the
  same `Idempotency-Key`.

`GET /v1/sandboxes` and `GET /v1/sandboxes/{id}` also show the published
ports of each sandbox in `ports`.

A sandbox object also has `listening_ports`: the TCP ports that programs in
the running sandbox listen on, at most 64. Use it to show the user a port
that is not published yet. Each item has these fields:

| Field | Value |
| --- | --- |
| `guest_port` | The TCP port in the guest. |
| `process` | The name of the program, for example `node`. The field is not there when the guest agent cannot tell it. |
| `agent` | True when the coding agent itself listens on the port, for example for its login. |
| `published` | True when the sandbox publishes the guest port. |

The list comes from the guest. Do not trust it, and do not publish a port
because of it without the user. The field is not there when no program
listens, and when the guest agent of the sandbox is too old to report the
ports. A `port.listen` event tells each change.

With the setting `ports.auto_publish: on`, the daemon publishes the ports
itself. Such a port has `auto: true` in `ports`. A `POST` of the same port
keeps it. See
[Ports that programs listen on](ports.md#ports-that-programs-listen-on).

## Commands

`POST /v1/sandboxes/{id}/exec` makes a command session. With `"agent":
true`, it returns the agent session of the sandbox, and starts the agent if
it does not run.

```console
$ curl --unix-socket "$SOCK" -X POST \
    -H 'Content-Type: application/json' \
    -d '{"cmd": ["make", "test"], "detach": true}' \
    http://sandpitd/v1/sandboxes/claude-my-app/exec
```

- With `"detach": true`, the command starts at once. Its output goes to a
  buffer until a client attaches.
- With `"detach": false` (the default), the command starts when the first
  client attaches.
- `GET /v1/execs/{id}` shows if the command runs, and its exit code.

### Run an agent

With `"agent": true`, a request can change how the agent starts. The fields
are for one run, and the sandbox does not keep them:

| Field | Effect |
| --- | --- |
| `agent_args` | The arguments of the agent. They take the place of the `agent_args` of the sandbox. An empty list gives no arguments. At most 256. |
| `resume` | The agent goes on with its last conversation. When it has none, it starts a new one. |
| `prompt` | The agent does this one task and ends. At most 64 KiB. An agent with no command for a task, for example `shell`, gives `400 invalid_argument`. |
| `headless` | The start command of the agent runs with no terminal. |

There are two kinds of run:

- **The agent session.** With no `prompt` and no `headless`, the request
  returns the terminal session of the agent. When the agent runs already, a
  request with `agent_args` or `resume` gives `409 conflict` with the reason
  `agent_running`.
- **A headless run.** With `prompt` or `headless`, the agent runs as a
  command of its own, beside the agent session. It has no terminal, so stdout
  and stderr are separate, and a client can send the input. The exit code is
  the exit code of the agent.

For example, give the agent one task that goes on with its last
conversation:

```console
$ curl --unix-socket "$SOCK" -X POST \
    -H 'Content-Type: application/json' \
    -d '{"agent": true, "prompt": "fix the failing test", "resume": true, "detach": true}' \
    http://sandpitd/v1/sandboxes/claude-my-app/exec
```

The answer has these fields, only with `agent`:

- `started`: true when the request started the agent, and false when the
  agent session ran already.
- `resumed`: true when the agent goes on with its last conversation.
- `conversation`: true when the agent started, and the sandbox has an
  earlier conversation of the agent. A later `resume` can continue it.
- `prompt_conversation`: true when a request with `resume` and no `prompt`
  found only a conversation that comes from a `prompt`, and the agent cannot
  open it in a terminal. A request with `prompt` and `resume` continues it.

The daemon starts the agent with the start of the sandbox. To give the
arguments of a run to an agent of a stopped sandbox, start the sandbox with
`start_agent=false` first.

An older daemon refuses the fields that it does not know. Look for these
names in `features` of `GET /v1/system/info` before you use them:

| Feature | Fields |
| --- | --- |
| `agent-run` | `agent_args`, `resume`, `prompt` and `headless` of an exec, and `start_agent` of a create and a start |
| `sensitive-folders` | `allow_sensitive_folders` of a create and an update |
| `agent-config` | `agent_config` of a create |
| `personal` | `personal` of a create |
| `package-caches` | `caches` and `cache_scope` of a create |

### Attach

`GET /v1/execs/{id}/attach` upgrades the connection to a WebSocket. Each
binary message is one frame. The first byte is the frame type:

| Type | Name | Direction | Payload |
| --- | --- | --- | --- |
| 0 | stdin | client to daemon | Raw bytes |
| 1 | stdout | daemon to client | Raw bytes |
| 2 | stderr | daemon to client | Raw bytes |
| 3 | resize | client to daemon | JSON `{"cols": 80, "rows": 24}` |
| 4 | exit | daemon to client | JSON `{"exit_code": 0}`. The daemon then closes the WebSocket. |
| 5 | close-stdin | client to daemon | Empty. Closes stdin of the command. |
| 6 | signal | client to daemon | JSON `{"signal": "SIGINT"}` |

For a TTY session, all output is stdout.

A client that reads slowly, for example a pager, never makes the daemon
lose output: the daemon waits for the client, with no time limit. What the
command does depends on the session:

| Session | A client that reads slowly |
| --- | --- |
| `"detach": false` and no TTY | The command waits for the client, as with a pipe. The first client gets all the output. |
| TTY, also the agent session | The command does not wait. A client that is more than 8 MiB behind misses old output, and goes on with the last 256 KiB. |
| `"detach": true` and no TTY, and each extra client | The command does not wait. The guest disconnects a client that is more than 8 MiB behind, or that reads nothing for 2 minutes. |

After such a disconnect, the daemon closes the WebSocket with no exit
frame. `GET /v1/execs/{id}` then gives the exit code, but the client did
not get all the output. A sandbox that an older version of Sandpit started
disconnects a slow client of each session.

## Files

`GET /v1/sandboxes/{id}/files?path=` returns a tar stream of a path in a
running sandbox. `PUT` with a tar body extracts the stream into a folder of
the sandbox.

```console
$ tar -c -C ./data . | curl --unix-socket "$SOCK" -X PUT \
    -H 'Content-Type: application/x-tar' --data-binary @- \
    'http://sandpitd/v1/sandboxes/claude-my-app/files?path=/home/agent/workspace/data'
```

A tar stream from a sandbox is untrusted data. A client must refuse paths
that go out of the target folder, and links that point out of it.
`sandpit cp` does these checks for you.

For a `PUT`, the guest refuses entries that go out of the target folder and
never writes through a symbolic link. It keeps symbolic links as they are,
also links that point out of the target folder, as tar does.

## SSH connections

The guest agent of each sandbox has an SSH server. Editors such as VS Code
and Cursor use it for remote sessions. The SSH server has no network port:
a client reaches it only through the API. See
[Open sandboxes in an editor](editors.md).

| Task | Request |
| --- | --- |
| Get the SSH users and the host key | `GET /v1/sandboxes/{id}/ssh` |
| Open an SSH connection | `GET /v1/sandboxes/{id}/ssh/connect` (a WebSocket) |

- `GET /v1/sandboxes/{id}/ssh` gives `user` (the agent user), `users` (at
  most 4 user names), `workdir`, `host_key`, `host_key_fingerprint` and
  `running`.
- `GET /v1/sandboxes/{id}/ssh/connect` needs the `run` scope. It upgrades
  the connection to a WebSocket. Each binary message carries bytes of one
  SSH connection, in each direction. A text message closes the WebSocket
  with the status 1003.
- The daemon does not read the SSH data. It is encrypted from end to end
  between the SSH client and the guest agent.
- A sandbox that does not run gives `409 conflict`. An old guest agent, or
  a sandbox with 32 open SSH connections, gives `503 unavailable`. For an
  old guest agent, stop and start the sandbox.
- The event stream gets an `ssh.session` event when a connection opens and
  when it closes.

## Connections to a port of a sandbox

A client can connect to a TCP port of a running sandbox with no
[published port](#published-ports). `sandpit port forward` uses this
request. See
[Forward a port to your computer](ports.md#forward-a-port-to-your-computer).

| Task | Request |
| --- | --- |
| Open a connection to a port | `GET /v1/sandboxes/{id}/guest-ports/{port}/connect` (a WebSocket) |

- The request needs the `run` scope. It upgrades the connection to a
  WebSocket. Each WebSocket is one TCP connection.
- The guest agent connects to the port on `127.0.0.1`, then on `[::1]`.
- Each binary message carries bytes of the connection, in each direction.
  A message has at most 1 MiB. A text message closes the WebSocket with the
  status 1003.
- An empty binary message tells that the sender sends no more data. The
  other direction stays open.
- The status 1000 after the end of both directions tells that all data
  arrived. Any other end is a reset of the connection.
- A port with no server gives `409 conflict` with the reason
  `port_closed`. A sandbox that does not run gives `409 conflict`. A
  sandbox with 128 open connections gives `429 too_many_requests`. An old
  guest agent gives `503 unavailable`: stop and start the sandbox.
- A request with no WebSocket upgrade does not connect. It checks the
  sandbox, and gives `400 invalid_argument` when a connection is possible.
- The daemon does not keep or log the data.

## Display

A sandbox that you make with a display has a virtual X server with a VNC
server. The VNC server has no network port: a viewer reaches it only
through the API. See [Show the screen of a sandbox](display.md).

| Task | Request |
| --- | --- |
| Make a sandbox with a display | `POST /v1/sandboxes` with `"display": {"width": 1280, "height": 800}` |
| Get the state of the display | `GET /v1/sandboxes/{id}/display` |
| Open a VNC viewer connection | `GET /v1/sandboxes/{id}/display/connect` (a WebSocket) |

- `display` in a create request gives the screen size in pixels: the width
  is from 640 to 3840, the height from 480 to 2160. Another size gives
  `400 invalid_argument`. The size is fixed at create. The sandbox object
  has the same `display` field.
- `GET /v1/sandboxes/{id}/display` needs the `read` scope. It gives
  `enabled`, `width`, `height`, `state` (`off`, `starting`, `ready` or
  `failed`), `viewers` (the open viewer connections), `server` (the
  programs, for example `Xvnc`), `restarts` and `error`. A sandbox with no
  display gives `enabled` false and the state `off`.
- `GET /v1/sandboxes/{id}/display/connect` needs the `run` scope. It
  upgrades the connection to a WebSocket. Each binary message carries bytes
  of one RFB connection (RFC 6143), in each direction. The VNC server
  offers the security type None. A message is at most 1 MiB.
- The daemon does not read the RFB data.
- A sandbox with no display gives `409 conflict` with the reason
  `display_off`. A sandbox that does not run gives `409 conflict`. A
  sandbox with 4 open viewers gives `429 too_many_requests`. An
  organisation policy that does not allow the display gives
  `403 forbidden` with the reason `org_locked`. A VNC server that is not
  ready, or an old guest agent, gives `503 unavailable`.
- The event stream gets a `display.connected` event when a viewer connects,
  and a `display.disconnected` event when it disconnects.

## Policy

| Task | Request |
| --- | --- |
| Get the preset and the approval settings | `GET /v1/policy` |
| Change the preset or the approval settings | `PUT /v1/policy` |
| List the rules | `GET /v1/policy/rules?sandbox=NAME&include_preset=true` |
| Add a rule | `POST /v1/policy/rules` |
| List the groups of hosts for common tools | `GET /v1/policy/groups` |
| Remove one rule | `DELETE /v1/policy/rules?id=RULE_ID` |
| Remove all user rules of a scope | `DELETE /v1/policy/rules?sandbox=NAME` |
| Check a destination | `POST /v1/policy/check` |
| Read the policy log | `GET /v1/policy/log?sandbox=NAME&decision=deny&limit=100` |
| Read the policy log for one host or one rule | `GET /v1/policy/log?host=*.example.com`, `GET /v1/policy/log?rule=RULE_ID` |
| List the open connections | `GET /v1/policy/connections?sandbox=NAME` |
| Read the policy log as OCSF records | `GET /v1/policy/log/ocsf?sandbox=NAME&decision=deny&limit=1000` |
| Get the organisation policy | `GET /v1/policy/org` |
| Read the organisation policy bundle again | `POST /v1/policy/org/reload` |

Add a rule:

```console
$ curl --unix-socket "$SOCK" -X POST \
    -H 'Content-Type: application/json' \
    -d '{"decision": "allow", "kind": "network", "hosts": ["api.stripe.com"], "sandbox": "claude-my-app"}' \
    http://sandpitd/v1/policy/rules
```

The answer is the rule. `existed` is true when the policy had the same rule
already. `warnings` has the reasons why the rule has no effect, for example
a deny rule for the same host.

Allow a [group of hosts](network-policy.md#groups-of-hosts):

```console
$ curl --unix-socket "$SOCK" -X POST \
    -H 'Content-Type: application/json' \
    -d '{"decision": "allow", "kind": "group", "hosts": [], "groups": ["playwright"], "sandbox": "claude-my-app"}' \
    http://sandpitd/v1/policy/rules
```

Check a URL:

```console
$ curl --unix-socket "$SOCK" -X POST \
    -H 'Content-Type: application/json' \
    -d '{"url": "https://api.github.com/user", "sandbox": "claude-my-app"}' \
    http://sandpitd/v1/policy/check
```

The result has the `decision` (`allow`, `deny` or `ask`), the `rule_id` and
the `reason`. `intercept` is true when the gateway decrypts TLS for the host.
With no `sandbox`, `intercept` counts the global custom secrets. `org` is
true when a rule of the organisation policy made the decision. When
`credentials.only_injected` applies to the host, `reason` tells this.

Each rule has a `source`: `user`, `preset`, `template`, `approval`, `org`,
`env` or `kit`.

- An `env` rule comes from an environment file (`sandpit env up`). It
  always has a `sandbox`. A request for an `env` rule with no `sandbox`
  gives `400 invalid_argument`: "a rule with the source env must have a
  sandbox". See [Environment files](environment-files.md#network-rules).
- An `org` rule comes from the organisation policy. It has
  `locked: true`. A request to remove or change a locked rule gives
  `403 forbidden` with the reason `org_locked`. See
  [Organisation policy](org-policy.md).
- A `kit` rule comes from a kit of the sandbox. Its `kit_phase` is
  `install` (only while the install hooks of the kits run) or `runtime`.
  See [Kit rules](network-policy.md#kit-rules).

The path type of a record in the policy log tells how the connection
reached the gateway:

- `mirror` is a request of the guest to the registry mirror
  (`registry.sandpit.internal:5000`).
- `mcp` is a record of the MCP gateway. It is a connection of the daemon
  to a remote MCP server for the sandbox. Or it is a record of the kind
  `mcp-call` for a tool call, a prompt or a resource read. These records
  also have `mcp_server` (as `<scope>/<name>`), `mcp_method` and
  `mcp_tool`.
- `host-port` is a connection from a guest port to a host port of a kit
  (`host-port@1`).

A record with `count` is a summary record. It stands for `count` records
since the time `since`, that the log does not have. Its host is `*` when
these records are for more than one host. A client that does not know these
fields can show the record as usual, because the `reason` also tells the
number. See [Many records](network-policy.md#many-records).

`GET /v1/policy/log/ocsf` gives the same records as JSON lines
(`application/x-ndjson`), one OCSF 1.10.0 record on each line, oldest
first. It takes `sandbox`, `decision`, `since`, `until`, `host`, `rule` and
`limit` (the default is 1000, and the largest is 100000). See
[OCSF export](network-policy.md#ocsf-export).

The check uses the policy rules only. It does not know the published ports.
For a destination that is the host address of a published port, for example
`host.sandpit.internal:8080`, the check can give `allow`, but the gateway
refuses the connection with `builtin:published-port`. See
[Published ports of other sandboxes](network-policy.md#published-ports-of-other-sandboxes).

Change the preset:

```console
$ curl --unix-socket "$SOCK" -X PUT \
    -H 'Content-Type: application/json' \
    -d '{"default": "deny-all"}' \
    http://sandpitd/v1/policy
```

## Secrets

No endpoint returns a secret value.

| Task | Request |
| --- | --- |
| List the names and scopes | `GET /v1/secrets` |
| Set a secret | `PUT /v1/secrets/{scope}/{name}` with `{"value": "..."}` |
| Make or replace a custom secret | `PUT /v1/secrets/{scope}/{name}` with `{"value": "...", "custom": {"hosts": ["api.stripe.com"], "env": ["STRIPE_API_KEY"], "prefix": "sk_test_"}}` |
| Change a custom secret and keep its value | `PUT /v1/secrets/{scope}/{name}` with `{"value": "", "keep_value": true, "custom": {"places": ["header", "body"]}}` |
| Check a value and change nothing | `PUT /v1/secrets/{scope}/{name}?dry_run=true` |
| Ask the server of a service if it accepts the secret | `POST /v1/secrets/{scope}/{name}/verify` |
| Remove a secret | `DELETE /v1/secrets/{scope}/{name}` |
| Get the value of a secret from a credential helper | `PUT /v1/secrets/{scope}/{name}/helper` with `{"helper": "vault", "key": "...", "cache_seconds": 300}` |
| List the credential helpers | `GET /v1/secret-helpers` |
| List the keys of a credential helper | `GET /v1/secret-helpers/{name}/keys` |
| Start an OAuth login on the host | `POST /v1/secrets/{scope}/{name}/login` with `{"method": "browser"}` |
| Give the code of a manual login | `POST /v1/operations/{id}/code` with `{"code": "..."}` |
| Cancel a login | `DELETE /v1/operations/{id}` |
| List the built-in services | `GET /v1/services` |

The scope is `global`, a sandbox name, or `account_<name>` for an
[account](credentials.md#accounts), for example `account_work`. The name is
a service name, for example `anthropic`, or the name of a custom secret.

- `GET /v1/secrets` gives the `kind` of each secret (`service` or
  `custom`), its `hosts`, its guest variables (`env`) and its `store`. A
  custom secret also has `places`.
- `status` tells if a secret works. It is absent when the daemon knows
  nothing about the value. The daemon keeps it only in memory. Its `state`
  is one of these:
  - `ok`: the credential helper gave the value, or a server accepted the
    value in a check.
  - `rejected`: a server refused the value. `host`, `http_status` and
    `sandbox` tell where.
  - `helper_failed`: the credential helper did not give the value.

  `message` tells what happened, and `hint` tells what to do. The `host`
  can come from a sandbox. Do not trust it.
- `store` is `keychain`, `file`, `file+systemd-creds`, or `file+dpapi` on
  Windows. See [Secret store](credentials.md#secret-store). For a secret
  that a credential helper gives, `store` is `helper:<name>`, and `helper`
  gives the name of the helper.
- A secret of an OAuth login has `oauth`. No field of it has a token:
  - `provider`, `account_email` and `refreshed_at`,
  - `expires_at`: when the access token expires,
  - `origin`: `host` for a login on the host, `sandbox` for a login of the
    agent in the sandbox,
  - `needs_login`: true when the tokens do not work any more.
- `GET /v1/services` gives `available` for each service. It is `true` when
  this version of the daemon supports the service, and `false` when this
  version cannot use it. `login_methods` lists the OAuth login methods of
  the service: `browser` and `manual` for `anthropic` and `google`, and
  `browser` and `device` for `openai`. It is empty for a service with no
  OAuth login.
- A `DELETE` of a secret of an `openai` OAuth login also revokes the tokens
  at the provider, for at most 15 seconds. When the revoke fails, the
  daemon still removes the secret. The other providers get no revoke.
- For a custom secret, `custom.hosts` has 1 to 32 hosts. A host is a host
  name or an IP address, with an optional `:port`. A name can start with
  `*.` or `**.`. See
  [Hosts with a wildcard](credentials.md#hosts-with-a-wildcard). An older
  client sends one name in `custom.host`. The daemon still accepts it.
- `custom.places` tells where in a request the value can go: `header`,
  `query` and `body`. The default is only `header`. See
  [Places of a custom secret](credentials.md#places-of-a-custom-secret).
- `env` and `prefix` are optional. The value must have at least 8 bytes.
  See [Custom secrets](credentials.md#custom-secrets).
- A `PUT` to the name of a custom secret with no `custom` changes only the
  value.
- With `keep_value`, a `PUT` changes only the definition. Send an empty
  `value`. A field that `custom` does not have stays as it is. A new host
  gets the value that the secret has.
- With `dry_run=true`, a `PUT` checks the scope, the name, `custom` and the
  value, and changes nothing. An older daemon ignores the parameter and
  stores the value. So first send a `dry_run` with an empty value. Send the
  value only when that request gives no error.
- The answer of a `PUT` has `warnings` when the value does not look like a
  value of the service. The daemon stores the value also with a warning.
- `POST /v1/secrets/{scope}/{name}/verify` sends one request with the value
  to the server of the service. The request costs nothing. `result` is
  `accepted`, `refused` or `unknown`. A service with no such request, an
  OAuth login and a custom secret give `501 not_implemented`. See
  [Check a secret](credentials.md#check-a-secret).
- When the custom secret does not exist, a `PUT` with no `custom` stores a
  kit secret if a kit credential uses the name. In the scope of a sandbox,
  the kit credential must belong to that sandbox. In the global scope, it
  can belong to a sandbox or to a kit on the host. A kit secret has the
  kind `custom`, no host and no guest variable. Its value must have at
  least 8 bytes. Only the kit credential with this name sends the value.
  See [Kit credentials](credentials.md#kit-credentials).
- Else a `PUT` with no `custom` to a name with no definition gives
  `400 invalid_argument` with the hint `sandpit secret set-custom`.
- The answer of a `PUT` has `sandboxes`: the running sandboxes that use the
  secret, each with a `name` and a `restart` field. With `none`, the agent
  can use the secret now. With `agent`, the agent runs since before the
  change: exit it and start it again. With `sandbox`, only the next start
  of the sandbox has the secret. A sandbox that does not run is not in the
  list. The answer of an earlier version of the daemon has no `sandboxes`.
  The daemon waits at most 10 seconds for the sandboxes. See
  [New credentials and running sandboxes](credentials.md#new-credentials-and-running-sandboxes).
- `PUT /v1/secrets/{scope}/{name}/helper` makes a helper secret. The daemon
  runs the program `sandpit-credential-<helper>` with `key` when it needs
  the value. It keeps the value in memory for `cache_seconds`; 0 means the
  setting `credential_helpers.cache_ttl`. The daemon runs the helper one
  time before it answers. When the helper fails, the daemon keeps the
  link, and `status` has the state `helper_failed` and the error of the
  helper. A later `PUT` of a value to the
  same secret gives `409 conflict`: remove the secret first. See
  [Credential helpers](credentials.md#credential-helpers).
- `GET /v1/secret-helpers` lists the helpers that the daemon finds, with
  `name`, `path` and `version`. For a program that is not safe, `problem`
  tells why the daemon does not run it. Only the `admin` scope gets a
  `problem` with the paths of the host. `GET /v1/secret-helpers/{name}/keys`
  runs the helper with the verb `list`. It needs the `admin` scope, because
  the names of the keys can tell what the secrets are. No answer has a value.
- The value of the `aws` service is JSON in the `credential_process` format
  of the AWS CLI. See [Amazon Bedrock](credentials.md#amazon-bedrock).

Do not put a secret on the command line, because other users can see the
arguments of a process. Read the value into a shell variable, and send it on
stdin:

```console
$ read -rs KEY
$ printf '{"value":"%s"}' "$KEY" | curl --unix-socket "$SOCK" -X PUT \
    -H 'Content-Type: application/json' --data-binary @- \
    http://sandpitd/v1/secrets/global/anthropic
$ unset KEY
```

### OAuth logins

A login on the host gets OAuth tokens for a service, for example
`anthropic`. The tokens stay on the host, in the secret store. The
sandboxes get only placeholders. See
[OAuth logins](credentials.md#oauth-logins).

1. Start the login:

   ```console
   $ curl --unix-socket "$SOCK" -X POST \
       -H 'Content-Type: application/json' \
       -H "Idempotency-Key: $(uuidgen)" \
       -d '{"method": "manual"}' \
       http://sandpitd/v1/secrets/global/anthropic/login
   ```

2. Open `login.authorize_url` of the answer in a browser, and sign in.
3. Give the code that the page shows:

   ```console
   $ read -rs CODE
   $ printf '{"code":"%s"}' "$CODE" | curl --unix-socket "$SOCK" -X POST \
       -H 'Content-Type: application/json' --data-binary @- \
       http://sandpitd/v1/operations/OPERATION_ID/code
   $ unset CODE
   ```

4. Follow the operation until its state is `succeeded` or `failed` (see
   [Long operations](#long-operations)).

The answer is `202` with an operation of the kind `secret.login`. Its
`login` field tells you what to do:

| Method | What the client does |
| --- | --- |
| `browser` | Open `login.authorize_url` in a browser on the host. The provider sends the browser back to `login.redirect_uri`, a loopback address of the daemon. |
| `manual` | Open `login.authorize_url` in any browser. Then give the code that the provider shows with `POST /v1/operations/{id}/code`. |
| `device` | Open `login.verification_uri` in any browser, and type `login.user_code`. |

- `login` also has `method`, `scope`, `service`, `expires_at` (when the
  login stops) and, after the login, `account_email`. No field has a
  token.
- The `authorize_url` holds the state value of the login. So only the
  answers of the API have `login`, and the `operation` events never have
  it.
- A service with no OAuth login, or a method that the service does not
  have, gives `400 invalid_argument`.
- A new login for the same scope and service cancels the login that still
  waits. The daemon runs at most 16 logins on the host at the same time.
- The daemon stops a browser or a manual login after 10 minutes, and a
  device login after 15 minutes.
- The code has 1 to 4096 bytes. For `anthropic`, give all the text that
  the page shows (the code, `#` and the state value). For `google`, give
  the code only.
- Only a manual login that waits for a code takes a code. Another
  operation gives `409 conflict`. A code of the wrong form gives
  `400 invalid_argument`, and the login continues to wait.
- The daemon never puts the code in a log, an event or an error.
- After the login, the daemon sends the agent files with the new
  placeholders to the running sandboxes that use the login. `login` then
  has `sandboxes`, with the same fields as the answer of a `PUT` of a
  secret.

## Approvals

| Task | Request |
| --- | --- |
| List the requests that wait | `GET /v1/approvals` |
| Answer an approval | `POST /v1/approvals/{id}` with `{"decision": "allow", "scope": "once"}` |

An approval has a `kind`:

- `network`: a connection that no rule matches. `host` and `port` give the
  destination.
- `ssh-sign`: a signature through the forwarded SSH agent. `host` is empty
  and `port` is `0`. `ssh` has `key_fingerprint`, `key_type`,
  `key_comment`, `purpose` (`ssh-auth`, `sshsig` or `unknown`), `user`,
  `namespace` and `server_host_key`. The guest supplies `purpose`, `user`,
  `namespace` and `server_host_key`, so do not trust them fully.
- `browser`: a URL that a program in the sandbox wants to open in a
  browser on the host, and that is not a known login URL. `host` is the
  host of the URL. `browser` has `url`, `host`, `path` and `login`. The URL
  comes from the guest, so show it only as escaped text. See
  [Approvals of URLs](network-policy.md#approvals-of-urls). Below the
  `admin` scope, the URL has no query.
- `kit`: the kits of a new or recreated sandbox ask for more than their
  grant. `host` is empty and `port` is `0`. `kit` has `identity`,
  `display_name`, `refs`, `widenings` (each with `kind`, `type`, `detail`
  and `warning`), `optional` (the optional capabilities that the answer
  can turn off) and `retained_volumes` (the kept volumes that the sandbox
  gets again, with their data). The text comes partly from the kits, so
  show it only as escaped text. See
  [Permissions: grants and approvals](kits.md#permissions-grants-and-approvals).

`scope` is `once` (the default), `sandbox` or `always`:

- For `network`, `sandbox` and `always` also add an allow rule.
- For `ssh-sign`, `sandbox` allows all signatures with the key until the
  sandbox stops, and adds no rule. `always` gives `400 invalid_argument`.
- For `browser`, `once` opens this URL only. `sandbox` also opens the
  later URLs of the sandbox to the same host, until the sandbox stops. It
  adds no rule. `always` gives `400 invalid_argument`: "a browser approval
  takes the scope once or sandbox, not always".
- For `kit`, `once` allows this create or recreate only. `always` also
  stores a grant for the kits. `sandbox` gives `400 invalid_argument`. An
  allow can have `reject`, a list of at most 128 optional capability types
  to turn off. `reject` is not valid for the other kinds.
- A deny blocks the request only and adds no rule, so its scope must be
  `once`.
- To answer an approval, a token needs the `admin` scope.

## Agents

| Task | Request |
| --- | --- |
| List the built-in agents and your own agents, with their versions | `GET /v1/agents` |
| Get one agent | `GET /v1/agents/{name}` |
| Add an agent file, or replace it | `POST /v1/agents` with `{"definition": "version: 1\nname: my-agent\n...", "replace": false}` |
| Remove an agent file | `DELETE /v1/agents/{name}` |
| Give new sandboxes another version of an agent | `POST /v1/agents/{name}/update` with `{"version": "latest"}` |

The `definition` is the text of an [agent file](agents.md#your-own-agents).
`origin` tells where the file comes from, for example its URL. The daemon
writes it into a comment at the start of the file.

An agent has these fields, and others:

| Field | Value |
| --- | --- |
| `source` | `builtin`, or `user` for an agent with an agent file. |
| `overrides` | True when the agent file changes a built-in agent. |
| `error` | Why the agent file is not valid. A create with the agent then fails. |
| `template`, `template_ready` | The template of a new sandbox, and if the host has it. The first sandbox makes or pulls a template that is not there. See [Agent templates on first use](templates.md#agent-templates-on-first-use). |
| `template_bases` | The base templates (`slim`, `docker`, `full`) on which the host has the template with this version. When the registry has only `full`, a new sandbox uses the template on `full`, and `template_ready` stays false. |
| `custom_template` | True when the settings or the agent file give the template. |
| `version` | The version of the agent in a new sandbox. It is not set when the daemon does not know it, for example with the setting `latest` before the first check. |
| `version_setting` | The setting `agents.<name>.version`. |
| `pinned_version` | The version that the Sandpit project tested. |
| `latest_version`, `checked_at` | The newest version at the last check. |
| `command`, `prompt`, `resume`, `permission_flags`, `env`, `services`, `hosts` | The values that a new sandbox gets. |
| `definition` | The text of the agent file. The list does not have it. |

With `check=true`, the daemon first asks the vendors for the newest
versions, which can take up to one minute. A token then needs the `run`
scope. An agent whose vendor does not answer has `check_error`.

`POST /v1/agents/{name}/update` needs the `admin` scope, because it changes
the settings of the daemon. `version` is `pinned`, `latest` or a version
number. With the body `{}`, the agent gets the newest version. The daemon
makes the template first, and then changes the setting. See
[Agent versions](templates.md#agent-versions). A daemon with the
requests of this section has `agent-versions` in the `features` of
`GET /v1/system/info`.

The daemon does not ask the user before it adds an agent file. A client that
gets the file from another person must show the commands, the credentials, the
hosts and the content of the files, and ask, as `sandpit agent add` does. The
texts of an agent file are untrusted, so show them only as escaped text.

An older daemon answers `404` to these requests.

## Templates and system

| Task | Request |
| --- | --- |
| List the templates | `GET /v1/templates` |
| Pull a template | `POST /v1/templates/pull` with `{"ref": "registry.example.com/team/tools:2"}`. The names `slim`, `docker` and `full` get the newest build of a [base template](templates.md#base-templates). For the name of an official agent template (`sandpit.invalid/...`), the daemon makes the template (see [Templates](templates.md#agent-templates-on-first-use)). |
| Make the template of an agent again | `POST /v1/templates/pull` with `{"ref": "", "agent": "claude"}`. The daemon uses the newest base image, and the version of the agent that the settings select. To select the base image, set `ref` to `slim`, `docker` or `full`. |
| Save a sandbox as a template | `POST /v1/templates/save` with `{"sandbox": "claude-my-app", "ref": "my-template:1"}` |
| Export a template as a tar stream | `GET /v1/templates/{id}/archive` |
| Push a template to a registry | `POST /v1/templates/push` with `{"template": "my-template:1", "destination": "ghcr.io/acme/my-template:1"}` |
| Import a template from a tar stream | `POST /v1/templates/import?format=docker-archive&tag=my-template:1` with an `application/x-tar` body |
| Remove a template | `DELETE /v1/templates/{id}` (an ID, a digest or a reference) |
| Remove the templates that no sandbox uses | `POST /v1/templates/prune` with `{"all": true, "dry_run": true}` |
| Daemon and host information | `GET /v1/system/info` |
| Health | `GET /v1/system/health` |
| Disk use | `GET /v1/system/df` |
| Record a performance profile of the daemon | `GET /v1/system/profile` |
| Empty the cache of the registry mirror | `DELETE /v1/system/mirror` |
| Remove the build cache | `DELETE /v1/system/build-cache` |
| Get the defaults of new sandboxes | `GET /v1/system/settings` |
| Change the defaults of new sandboxes | `PUT /v1/system/settings` |
| List all keys of the settings file | `GET /v1/system/settings/keys` |
| Change keys of the settings file | `PATCH /v1/system/settings/keys` |
| Read the settings and the policy again | `POST /v1/system/reload` |
| Change the level of the daemon log | `PUT /v1/system/log-level` |
| List the event sinks and their state | `GET /v1/system/sinks` |
| Set the credential headers of an event sink | `PUT /v1/system/sinks/{name}/credential` |
| List the driver plug-ins and their state | `GET /v1/system/plugins` |
| Get the state of the remote socket, the TLS listener and the HTTP listener | `GET /v1/system/remote` |
| Stop the daemon | `POST /v1/system/shutdown` |

`GET /v1/templates` gives `agent_version`, the version of the agent, when
the template tells it. It also gives these sizes:

- `disk_bytes` is all the disk space of the template: the downloaded layers,
  the unpacked files and the base disks.
- `shared_bytes` is the part of `disk_bytes` that other templates or kits
  also use. A removal of the template frees `disk_bytes` minus
  `shared_bytes`.
- `signed_by` has the fingerprints of the keys whose signatures the daemon
  checked at the pull. It is not there when no rule asked for a signature.
  A kit has this field too. See [Signatures](configuration.md#signatures).
- `shares` lists the parts of `shared_bytes`. The templates that use the same
  part have it with the same `id`. For the disk space of all templates, add
  `disk_bytes` minus `shared_bytes` of each template, and the `bytes` of each
  `id` one time.
- `size_bytes` is the disk space of the unpacked files of the gVisor backend.
  It is 0 for a template with only a base disk.
- `base_disk_bytes` is the disk space of the base disks of the microVM
  backends. A template with no base disk does not have it.

`ref` is the newest name of the template, and `refs` has all its names.

`POST /v1/templates/prune` with `{}` removes the templates that lost their
reference, and the files that a pull left when it stopped. With `"all": true`,
it also removes each template that no sandbox uses. Kits stay. The answer has
`templates`, `freed_bytes` and `leftover_bytes`, the part of `freed_bytes` that
no template used. With `"dry_run": true`, the daemon removes nothing. While a
pull, a create, a recreate or an import runs, the answer is `409 conflict`.

`GET /v1/system/info` gives `backends` and `default_backend`:

- `backends` has one object for each backend of the daemon: `name`, `kind`
  (`microvm`, `gvisor` or `plugin`), `available`, `reason` (why the
  backend does not work), `limited` and `details`. The Linux daemon always
  lists `gvisor` and `libkrun`, also on a host with no `/dev/kvm`. The
  macOS daemon lists `vz`. The Windows daemon lists `openvmm`, with the
  kind `microvm`. Each [driver plug-in](plugins.md) of the settings adds a
  backend with the kind `plugin`.
- `default_backend` is the backend that a create with no `backend` gets
  now. With the setting `auto`, it is the backend that `auto` selects.

`GET /v1/system/info` also has these fields:

- `ssh_agent`: the SSH agent of the host that the daemon forwards to
  sandboxes. It has `available`, `socket`, `source`, `error` and `keys`
  (`fingerprint`, `type` and `comment` of each key). There is no separate
  SSH agent endpoint.
- `mirror`: the registry mirror. It has `enabled` (the setting
  `mirror.enabled`), `url` (`http://registry.sandpit.internal:5000`),
  `bytes` (the size of the cache), `max_bytes` (the setting
  `mirror.max_size`) and `host_credentials` (the setting
  `mirror.host_credentials`). The field is not there when the cache of
  the mirror did not open when the daemon started. See
  [Registry mirror](templates.md#registry-mirror).
- `api_address`: the address of the API, for example
  `unix:///run/user/1000/sandpit/sandpitd.sock`, or
  `npipe:////./pipe/NAME` on Windows.
- `uid`: the user ID of the daemon on Linux and macOS. On Windows, the
  daemon has no user ID, and `user_sid` gives the SID of its user.
- `daemon_id`: a random ID of this daemon. It does not change when the
  daemon restarts. `client.Move` uses it to refuse a move to the same
  daemon.
- `client`: the access of the request. See
  [Select the daemon](#select-the-daemon).
- `features`: the names of the functions that a client can look for before
  it uses them. An old daemon does not send the field.
  `official-templates` tells that the daemon makes the official agent
  templates. `base-templates` tells that it knows the names of the
  [base templates](templates.md#base-templates).
- `kit_capabilities`: the capability types of kits that this daemon
  supports, for example `network-policy@2`. `kit_spec_version` is the
  version of the Kit Specification that the daemon uses, for example
  `3.0.0-m.14`.
- `mcp`: `gateway` (true when new sandboxes get the MCP gateway) and
  `servers` (the number of MCP server definitions).
- `org_policy`: the `state` (`none`, `active`, `invalid` or `expired`) and
  the `name` of the organisation policy.
- `notifications`: how you hear about the agents. `shown_by` tells which
  program shows the next notification: `app` (the desktop app), `desktop`
  (the daemon) or `none`. For `none`, `reason` tells why. `events` has the
  events that cause a notification. An older daemon does not send this
  field.

`GET /v1/system/df` gives `templates_bytes`, `sandboxes` (the disk use of
each sandbox) and `total_bytes`. `mirror_bytes` is the size of the cache of
the registry mirror, and `build_cache_bytes` is the size of the builder
sandboxes. `package_cache_bytes` is the size of the package caches, and
`task_bytes` is the size of the logs and the results of the tasks.
`checkpoint_bytes` of a sandbox is the size of its checkpoints. `total_bytes`
includes all of them. `sandboxes` does not have the builder sandboxes. The
answer also has these details:

- `templates` has the templates, as in `GET /v1/templates`.
- `leftover_bytes` is the size of the files that a pull left when it stopped.
  `templates_bytes` includes them. The field is not there while a pull runs.
- `volumes` has the `name`, the `sandbox` and the `bytes` of each volume of a
  kit. `total_bytes` includes them.
- Each item of `sandboxes` has its `state`, `last_used_at` and `limit_bytes`,
  the disk limit.

### Save a sandbox as a template

`POST /v1/templates/save` makes a template from a sandbox: the template of
the sandbox, plus one layer with the changes of the sandbox to its file
system. See
[Save a sandbox as a template](templates.md#save-a-sandbox-as-a-template).

```console
$ curl --unix-socket "$SOCK" -X POST \
    -H 'Content-Type: application/json' \
    -H "Idempotency-Key: $(uuidgen)" \
    -d '{"sandbox": "claude-my-app", "ref": "my-claude:1", "stop": true, "exclude": ["~/.cache"]}' \
    http://sandpitd/v1/templates/save
```

| Field | Value |
| --- | --- |
| `sandbox` | The sandbox ID or name. Required. |
| `ref` | The reference of the new template, for example `my-claude:1`. Required. |
| `stop` | `true` stops a running sandbox first, and starts it again after the save. The default is `false`. |
| `include_workspace` | `true` also saves the workspace. Only for a sandbox in mountless or clone mode. The default is `false`. |
| `exclude` | At most 64 guest paths to leave out. A path is absolute, or starts with `~/`. |

- The answer is `202` with an operation of the kind `template.save`. When
  the operation succeeds, it has `template` with the new template, and
  `sandbox`.
- A running sandbox with no `stop` gives `409 conflict`, with the hint
  "Stop it first, or use --stop."
- These requests give `400 invalid_argument`:
  - a reference that is not valid, or that has a digest,
  - an `oci-layout:` or `docker-archive:` reference,
  - the name of an official template or of a base template,
  - `include_workspace` for a sandbox in another mode,
  - a bad `exclude` path.
- When the new layer holds secret material, the operation fails with
  `conflict`. The error names at most 20 files and the kind of material.
  It never shows a value.
- The daemon needs free disk space for the disk use of the sandbox and
  1 GiB more. With less space, the operation fails with `unavailable`.
- A save can take at most 3 hours. After that, the operation fails with
  `unavailable`.
- `DELETE /v1/operations/{id}` cancels the save. When the save stopped the
  sandbox, the daemon starts it again.

### Import a template

`POST /v1/templates/import` reads an image as a tar stream, and keeps it as
a template. On a remote host, `sandpit template pull` with an
`oci-layout:` or a `docker-archive:` reference uses it to send the image
from your computer to the server.

```console
$ docker save my-template:1 | curl --unix-socket "$SOCK" -X POST \
    -H 'Content-Type: application/x-tar' --data-binary @- \
    'http://sandpitd/v1/templates/import?format=docker-archive&tag=my-template:1'
```

- `format` is required: `docker-archive` (the output of `docker save`) or
  `oci-layout` (an OCI image layout in a tar stream). `tag` gives the
  reference of the new template.
- The answer is `202` with an operation of the kind `template.import`. You
  can cancel it.
- The stream is untrusted data. The daemon checks each digest and size.
- A `run` token must give `tag`. An `admin` token can use the names in
  the image.

### Export and push a template

`GET /v1/templates/{id}/archive` gives an `application/x-tar` stream that is
an OCI image layout and also a Docker archive. `POST /v1/templates/push`
copies the template to a registry with the registry credentials of the daemon
host. The answer is `202` with an operation of the kind `template.push`, which
you can cancel. The two need the scope `admin`, because the image and the
registry credentials belong to the host user.

First, the daemon looks for the stored secrets and the placeholders in the
image. When it finds one, the answer of the export is `409 conflict` with the
names of the files, and the push operation fails with the same error. An
error in the middle of the export breaks the connection.

### The registry mirror

`DELETE /v1/system/mirror` removes all data from the cache of the
registry mirror. The answer is `200` with `freed_bytes`, the bytes that
the daemon removed. When the daemon has no mirror, the answer is
`503 unavailable`.

```console
$ curl --unix-socket "$SOCK" -X DELETE http://sandpitd/v1/system/mirror
{"freed_bytes":1073741824}
```

### Package caches

`caches` in the body of `POST /v1/sandboxes` gives the sandbox
[package caches](package-caches.md), for example `["npm", "go"]`.
`cache_scope` is `project` (the default) or `all`. Both are fixed at create.
The scope `all` needs a token with the scope `admin`.
`caches` of a sandbox shows them. Its `skipped` has the caches that the last
start could not give, with the reason. `warnings` has the same as text.

| Task | Endpoint | Scope |
| --- | --- | --- |
| List the package caches | `GET /v1/caches` | `read` |
| Remove a package cache and its files | `DELETE /v1/caches/{cache}` | `run` |

`{cache}` is the `id` of the list, for example `npm-0123456789abcdef`. A cache
that a running sandbox uses gives `409 conflict`. The daemon counts the files
of each cache for the list, so the answer can take some seconds.

### The history of the conversations

The daemon keeps the conversations of the agents after a sandbox stops or
goes. See [Conversation history](history.md).

| Task | Request |
| --- | --- |
| List the conversations | `GET /v1/history`, with the filters `workspace`, `agent` and `sandbox` |
| Read a conversation as Markdown | `GET /v1/history/{id}/transcript` |
| Get the files of a conversation | `GET /v1/history/{id}/files` |
| Copy a conversation to a running sandbox | `POST /v1/history/{id}/restore` with `{"sandbox": "claude-my-app"}` |
| Remove a conversation | `DELETE /v1/history/{id}` |

- All these operations need the scope `run`, also the list, because a
  title can have the text of a user. A `run` token can read the
  conversations of all sandboxes. This includes the sandboxes that are gone,
  and the sandboxes with a workspace outside the roots of the token.
- `id` can be the start of an ID, with at least 4 characters. When more
  than one ID starts with it, the answer is `400 invalid_argument`.
- The titles, the Markdown and the files come from sandboxes, so do not
  trust them. The files are a tar stream with the original content.
- The transcript of an agent that Sandpit cannot read as text gives
  `501 not_implemented`.
- `restore` gives `409 conflict` when the sandbox has another agent or has
  the conversation already.
- A stopped sandbox has the field `history_gap` when the history can miss
  conversations of its agent. The value is a sentence for the user. Show it
  before you remove the sandbox. See
  [When the history can miss conversations](history.md#when-the-history-can-miss-conversations).

### The tokens and the cost of the agents

The daemon counts the tokens of the agents. See
[Tokens, cost and budgets](usage.md).

| Task | Request |
| --- | --- |
| Get the tokens and the estimated cost | `GET /v1/usage`, with the parameters `since`, `by` (`sandbox`, `agent`, `model` or `day`) and `sandbox` |
| Get the budget of a sandbox and its use | `GET /v1/sandboxes/{id}/budget` |
| Give a sandbox its own budget | `PUT /v1/sandboxes/{id}/budget`, for example with `{"tokens": 20000000, "period": "day", "action": "block"}` |
| Use the budget of the settings again | `DELETE /v1/sandboxes/{id}/budget` |

- The `GET` operations need the scope `read`. The two others need `run`.
- `cost_usd` is an estimate. It is missing when no request has a price.
  `unpriced_models` has the models with no price, and
  `subscription_tokens` the tokens that a subscription paid.
- `incomplete_requests` counts the answers that did not give all their
  numbers. `unread` names the sandboxes and the providers whose traffic the
  gateway does not read.
- A `PUT` replaces the whole budget. A budget with no limit turns the budget
  of the settings off for this sandbox.
- An older daemon answers `404 not_found`. In the Go SDK, use
  `client.IsUnknownCall`.

### Builder sandboxes and the build cache

A client that builds an image can ask for a builder sandbox: a mountless
sandbox with no credentials that the daemon removes, or keeps with its build
cache. `sandpit template build` and `sandpit kit build` use it.

1. Send `POST /v1/sandboxes` with `agent` `shell`, a `template` that has
   Docker, and `builder`:

   ```json
   {"agent": "shell", "template": "ghcr.io/itbm-labs/sandpit/base:1",
    "builder": {"cache": "docker-my-app", "lease_id": "<32 random hex digits>",
                "lease_seconds": 60, "local_images": true}}
   ```

   `cache` is the key of the build cache. The daemon gives a builder sandbox
   that it kept for the same key, template and backend, or makes a new one.
   A build can change the cache for the next build with the same key, so use
   one key for each project.
   With no `cache`, the builder goes at the end. With `local_images`, the
   registry mirror serves the templates of the host. The error reason
   `builder_lost` tells that the kept builder does not start: send the
   request again one time.
2. During the build, send `POST /v1/sandboxes/{id}/lease` with
   `{"lease_id": "..."}` at least three times in each `lease_seconds`. The
   `target` of the create operation has the ID. When the daemon gets no
   request in this time, it ends the build. The answer `409 conflict` tells
   that the lease ended.
3. At the end, send `POST /v1/sandboxes/{id}/release` with `lease_id`. With
   `"keep": true`, the builder becomes an ordinary sandbox. You do not have to
   wait for the operation `builder.release`.

The `lease_id` is a secret of the client. No answer and no log has it.
`GET /v1/sandboxes` shows the builder sandboxes only with `helpers=true`.
They have the field `builder`. Its `cache_limit_bytes` is the setting
`templates.build_cache_size`: make the cache of your tools smaller before the
release, because the daemon can only remove a complete builder.

`DELETE /v1/system/build-cache` removes the kept builder sandboxes that no
build uses. The answer is `200` with `removed`, `freed_bytes` and `in_use`,
the number of builders that a build uses.

### Daemon settings

`GET /v1/system/settings` gives the defaults of new sandboxes: `backend`,
`resources` (`cpus`, `memory_bytes` and `disk_bytes`) and `file`, the path
of the settings file. A resource that the file does not set shows the
default of the host. The answer also has these fields:

- `mcp_gateway`: true when new sandboxes get the MCP gateway (the setting
  `mcp.gateway`). A `PUT` can change it.
- `ports_auto_publish`: `off`, `ask` or `on` (the setting
  `ports.auto_publish`). With `ask`, a client asks the user before it
  publishes a port that a program listens on. It is read-only.
- `agent_config`: `share` when the sandboxes get the user's own
  configuration of the agent, else `off` (the setting `agent_config`). The
  field is not there when the settings file has no value. A `PUT` can change
  it, and the change applies at the next start of a sandbox. See
  [Share your configuration of an agent](agents.md#share-your-configuration-of-an-agent).
- `templates_base_image`: the base image of the templates (the setting
  `templates.base_image`, or the default). It is read-only.
- `agents`: the template of each agent whose template the settings change
  (the setting `agents.<name>.template`), as agent name and template
  reference. It is read-only. For the versions of the agents, use
  `GET /v1/agents`.

`PUT /v1/system/settings` changes the defaults:

```console
$ curl --unix-socket "$SOCK" -X PUT \
    -H 'Content-Type: application/json' \
    -d '{"backend": "gvisor", "resources": {"cpus": 4, "memory_bytes": 8589934592}}' \
    http://sandpitd/v1/system/settings
```

- The daemon writes the changes to the settings file, and keeps its
  comments. It writes a size in a form such as `8GiB`.
- A field that the request does not have does not change. A request with
  no fields writes nothing.
- A resource with the value 0 removes its key from the file, so the
  default of the host applies.
- A change applies at once to the sandboxes that you make after it.
- The answer is `200` with the new settings.

| Value | Answer |
| --- | --- |
| `backend` that is not `auto`, `gvisor`, `libkrun`, `vz`, `microvm` or `openvmm` | `400 invalid_argument` |
| `cpus` below 0 or above 256 | `400 invalid_argument` |
| `memory_bytes` that is not 0 and is below 256 MiB | `400 invalid_argument` |
| `disk_bytes` that is not 0 and is below 1 GiB | `400 invalid_argument` |
| `memory_bytes` or `disk_bytes` above 1 PiB (1125899906842624 bytes) | `400 invalid_argument` |
| A settings file that has an error | `409 conflict`, with the hint "Fix the error in the settings file, then try again." The daemon does not change the file. |

### Keys of the settings file

`GET /v1/system/settings/keys` gives each key of
[`settings.yaml`](configuration.md): its value, its default, the source of
the value, and the time at which a change applies. `PATCH` changes keys:

```console
$ curl --unix-socket "$SOCK" -X PATCH \
    -H 'Content-Type: application/json' \
    -d '{"set": [{"key": "approvals.timeout", "values": ["2m"]}], "unset": ["docker"]}' \
    http://sandpitd/v1/system/settings/keys
```

- Both requests need the `admin` scope.
- The daemon writes all changes in one step, and keeps the comments and the
  order of the file. When one value is not valid, no key changes.
- `values` has one text, or the items of a list. A list or a map can also be
  one text in YAML or JSON.
- The daemon then reads its files again, as with `POST /v1/system/reload`.
  The answer has the new values, and the result in `reload`.
- No answer has a password or a token. The daemon writes `[hidden]` in their
  place. Do not send such a value back.
- The daemon refuses a change of a key with `host_only` when the client is
  on another computer.
- When `settings.yaml` has an error, `GET` gives the error in `error`, and
  the settings from before the error. `GET /v1/system/info` has the same
  error in `settings_error`.

### Reload the daemon

`POST /v1/system/reload` makes the daemon read these files again: the
settings, the policy, the organisation policy and the MCP server
definitions. It also applies the event sinks. `SIGHUP` does the same.

- The answer is `200` also when a part has an error. Then `ok` is false, and
  the part in `parts` has `error`. The old state of that part stays, and the
  other parts have their new state.
- `restart_keys` has the settings with a new value that applies only after a
  restart of the daemon.

### Level of the daemon log

`PUT /v1/system/log-level` with `{"level": "debug"}` changes the level of the
daemon log until the daemon stops. The levels are `debug`, `info`, `warn` and
`error`. `GET /v1/system/info` has the present level in `log_level`.

### Event sinks

An event sink sends the events of the daemon to a file, to syslog, to an
OpenTelemetry collector or to an HTTP endpoint. You add sinks in the
setting `event_sinks`. See [Event sinks](event-sinks.md).

- `GET /v1/system/sinks` gives `items`. Each sink has `name`, `type`
  (`jsonl`, `syslog`, `otlp` or `http`), `protocol`, `format` (`sandpit`
  or `ocsf`), `types`, `state` (`ok`, `failing` or `disabled`), `locked`
  (true for a sink of the organisation policy) and the counters
  `delivered`, `dropped`, `failed` and `queued`. It also has `last_error`
  and `last_success`.
- `PUT /v1/system/sinks/{name}/credential` with
  `{"headers": {"Authorization": "..."}}` puts the header values of a sink
  in the keychain. The sink sends them with each request. At most 16
  headers. An empty `headers` object removes the credential. The answer is
  `204`. No endpoint returns the values.

### Driver plug-ins

`GET /v1/system/plugins` gives `items`. Each plug-in has `name` (its
backend name), `path`, `sha256`, `state` (`running`, `failed` or
`disabled`), `error`, `capabilities` and `kind`. See
[Driver plug-ins](plugins.md).

### Record a profile of the daemon

`GET /v1/system/profile` records a performance profile of the daemon
process. The answer is a file in the format of the Go tool `pprof`:

```console
$ curl --unix-socket "$SOCK" -o heap.pprof 'http://sandpitd/v1/system/profile?kind=heap'
$ go tool pprof -top heap.pprof
```

- `kind` is `cpu` (the default), `heap` or `goroutine`.
- `seconds` is the time of a CPU profile: 1 to 120, 30 by default. The
  answer comes after this time.
- The daemon records one CPU profile at a time. During this time, another
  one gives `409 conflict`.
- Only the local socket has this endpoint. On the remote socket, on the TLS
  listener and on the HTTP listener, the answer is `403 forbidden`, also for
  an `admin` token.
- The profile has names of functions of the daemon, and counts. It has no
  secrets, no names of sandboxes and no data of users.

`sandpit system profile` uses this endpoint.

### Stop the daemon

`POST /v1/system/shutdown` stops the daemon, as `SIGTERM` does. The daemon
sends the answer first: `202` with `{"status":"stopping"}`. The sandboxes
keep running.

```console
$ curl --unix-socket "$SOCK" -X POST http://sandpitd/v1/system/shutdown
{"status":"stopping"}
```

- When the server cannot stop the daemon, the answer is
  `503 unavailable`.
- `sandpit daemon stop` uses this endpoint. When the daemon does not have
  the endpoint (`404`, `405` or `501`), the CLI stops the process in the
  PID file. It also does this when the daemon does not stop in time.

## Kits

A kit is an OCI image with a kit descriptor. A sandbox can get its image
and its permissions from kits. See [Kits](kits.md) for the concepts and
the commands.

| Task | Request | Scope |
| --- | --- | --- |
| List the kits on the host | `GET /v1/kits` | `read` |
| Pull a kit | `POST /v1/kits/pull` with `{"ref": "ghcr.io/acme/agent-kit:1"}` | `run` |
| Show the capabilities and the permissions of kits | `POST /v1/kits/inspect` with `{"kits": [{"ref": "..."}]}` | `read` |
| Remove a kit that no sandbox uses | `DELETE /v1/kits/{id}` (an ID, a digest or a reference) | `run` |
| List the kit grants | `GET /v1/kits/grants` | `read` |
| Store a grant for kits | `PUT /v1/kits/grants` with `{"kits": [...]}` | `admin` |
| Remove a kit grant | `DELETE /v1/kits/grants/{id}` | `admin` |
| List the host folders of kits | `GET /v1/kits/host-mounts?ref=REF` | `read` |
| Remove a host folder of a kit and its content | `DELETE /v1/kits/host-mounts/{id}` | `run` |
| List the volumes of kits | `GET /v1/volumes?sandbox=NAME&name=VOLUME` | `read` |
| Remove a volume and its data | `DELETE /v1/volumes/{name}?sandbox=NAME` | `run` |
| Get the kit state of a sandbox | `GET /v1/sandboxes/{id}/kit` | `read` |
| Make a kit sandbox again | `POST /v1/sandboxes/{id}/recreate` | `run` |

- The text of a kit, for example its display name and its description,
  comes from the kit descriptor. Show it only as escaped text.
- `POST /v1/kits/pull` starts an operation of the kind `kit.pull`. You can
  cancel it. A `run` token can pull only a registry reference. An
  `oci-layout:PATH[:TAG]` reference on the daemon host needs the `admin`
  scope.
- `POST /v1/kits/inspect` composes the kits as a create does, and compares
  the permission surface with the stored grant. It makes nothing and
  stores nothing. The answer has `kits`, `capabilities`, `surface`,
  `widenings`, `unsupported` and `warnings`. With the `read` scope, a kit
  that is not on the host gives `404 not_found`. With the `run` or `admin`
  scope, the daemon reads such a kit from its registry and does not keep
  it.
- `PUT /v1/kits/grants` stores a grant, as an `always` answer to a `kit`
  approval does. `accept` can list the capability types that the user saw.
  When the surface needs a type that is not in `accept`, the daemon stores
  no grant, and the answer is `409 conflict`.
- A kit, a host folder or a volume that a sandbox uses gives
  `409 conflict` on a `DELETE`. For a volume, only a running sandbox
  counts.
- A block volume stays when you remove its sandbox. A new sandbox with the
  same name gets the volume again when one of its kits asks for a volume
  at the same guest path.
- `GET /v1/sandboxes/{id}/kit` gives `refs`, `lock`, `selection`,
  `surface`, `phase` and `retained_volumes`. A sandbox with no kits gives
  `404 not_found`.
- `POST /v1/sandboxes/{id}/recreate` starts an operation of the kind
  `sandbox.recreate`. The optional body has `kits`, `reject_capabilities`
  and `kit_options`. The sandbox keeps its ID, its name, its workspace and
  its kit volumes. See
  [Make a sandbox again](kits.md#make-a-sandbox-again-recreate).

## Skills

The daemon keeps the skills that `sandpit skill add` sends, and gives them to
the sandboxes. See [Skills](skills.md).

| Task | Request | Scope |
| --- | --- | --- |
| List the skills | `GET /v1/skills` | `read` |
| Add or replace a skill | `POST /v1/skills?source=SOURCE` with a tar stream | `admin` |
| Remove a skill | `DELETE /v1/skills/{skill}?scope=user` | `admin` |

- The body of `POST /v1/skills` is a tar stream (`application/x-tar`) with
  the files of one skill. `SKILL.md` is in its top folder. The daemon reads
  the name, the description and the license from the files. It refuses a link
  and a path that leaves the skill.
- `source` names the folder or the Git URL. `commit`, `ref` and `path` are the
  other fields of a Git source. The daemon does not get the source itself.
- `scope` is `user` (the default) or `project`. The scope `project` needs
  `workspace`, an absolute path on the daemon host.
- `agents` lists the agents with commas. The default is all agents.
- A skill with the same name in the same scope gives `409 conflict`. With
  `replace=true`, the new skill replaces it.
- The name, the description and the license come from the author of the skill.
  Show them only as escaped text.

## MCP servers

The MCP gateway gives the agents in a sandbox the tools of MCP servers.
The gateway runs in the daemon. The guest reaches it at
`http://mcp.sandpit.internal:8811/mcp`. The credentials of the servers stay
on the host. See [MCP servers](mcp.md).

| Task | Request | Scope |
| --- | --- | --- |
| List the server definitions | `GET /v1/mcp/servers?scope=SCOPE` or `GET /v1/mcp/servers?sandbox=NAME` | `read` |
| Get a server definition | `GET /v1/mcp/servers/{scope}/{name}` | `read` |
| Make or replace a server definition | `PUT /v1/mcp/servers/{scope}/{name}` | `admin` |
| Remove a server definition | `DELETE /v1/mcp/servers/{scope}/{name}` | `admin` |
| Approve a server definition | `POST /v1/mcp/servers/{scope}/{name}/approve` | `admin` |
| Start the OAuth login of a remote server | `POST /v1/mcp/servers/{scope}/{name}/login` with `{"method": "browser"}` | `admin` |
| Remove the OAuth tokens of a remote server | `DELETE /v1/mcp/servers/{scope}/{name}/login` | `admin` |
| Get the MCP state of a sandbox | `GET /v1/sandboxes/{id}/mcp?tools=true` | `read` |

Add a remote server for all sandboxes:

```console
$ curl --unix-socket "$SOCK" -X PUT \
    -H 'Content-Type: application/json' \
    -d '{"transport": "http", "url": "https://mcp.example.com/mcp", "auth": {"secret": "example-token"}}' \
    http://sandpitd/v1/mcp/servers/global/example
```

- The scope is `global` or a sandbox name. A name has 1 to 32 lower-case
  letters, digits and `-`, and starts with a letter or a digit.
- The `transport` of a server is `http`, `sse` or `stdio`. A remote server
  (`http` or `sse`) has `url`, `headers` and `auth`. `auth.secret` names a
  secret of the secret store. It never holds a value. A local server
  (`stdio`) has `command` and `image`, and runs in a helper sandbox.
- Other fields of a definition: `env`, `secrets`, `network_allow`,
  `resources`, `tools_allow`, `tools_deny`, `tool_prefix`,
  `timeout_seconds` (0 to 3600), `agents`, `enabled` and `forward`
  (`sampling` and `elicitation`).
- A definition from `PUT` has the source `user`, and is approved at once.
  A definition from an environment file has the source `env`. It waits for
  an approval, unless it replaces an approved definition with the same
  spec. A change of `forward` needs a new approval. The gateway never
  serves a server that is not approved.
- A server has `auth_state`: `none`, `secret`, `missing`, `oauth`,
  `login_needed` or `login_expired`.
- The OAuth login of a server is an operation of the kind `mcp.login`. Its
  `login` field tells what to do, as for a secret login. See
  [OAuth logins](#oauth-logins).
- A `DELETE` of a definition also stops and removes the helper sandboxes
  of the server, and removes its OAuth tokens.
- `GET /v1/sandboxes/{id}/mcp` gives `gateway_url`, `enabled`, `servers`
  and `tools`. Each server has a `state`: `ready`, `starting`, `stopped`,
  `failed`, `needs_approval`, `needs_login`, `denied` or `disabled`. With
  `tools=true`, the daemon also lists the tools of each server that is
  ready. This can take up to 30 seconds. The names and the descriptions of
  the tools come from the MCP servers, so show them only as escaped text.

The CLI command `sandpit mcp serve` is another thing: it is an MCP server
on your computer that gives the tools of Sandpit to an MCP client, for
example an orchestrator agent. It uses this API. See
[Serve sandbox tools to an MCP client](mcp.md#serve-sandbox-tools-to-an-mcp-client).

## Tokens and remote access

| Task | Request | Scope |
| --- | --- | --- |
| List the tokens | `GET /v1/tokens` | `admin` |
| Make a token | `POST /v1/tokens` | `admin` |
| Revoke a token | `DELETE /v1/tokens/{id}` (an ID or a name) | `admin` |
| Get the state of the remote socket, the TLS listener and the HTTP listener | `GET /v1/system/remote` | `read` |
| Make a client bundle for the TLS listener | `POST /v1/system/remote/tls-clients` | `admin` |

Make a token for a CI system:

```console
$ curl --unix-socket "$SOCK" -X POST \
    -H 'Content-Type: application/json' \
    -d '{"name": "ci", "scope": "read", "expires_in": 2592000}' \
    http://sandpitd/v1/tokens
```

- The request has `name` (1 to 64 characters: lower-case letters, digits,
  `.`, `_` and `-`), `scope`, `description` (at most 200 characters),
  `expires_in`, `roots` and `ephemeral`.
- `expires_in` is in seconds. The default is 7776000 (90 days). 0 means
  that the token never expires.
- `roots` lists at most 16 host folders. Only a `run` token can have
  roots.
- The answer is `201` with `token` and `value`. This is the only time that
  the daemon gives the value: it keeps only a hash. No other answer has a
  token value.
- A revoke stops the token at once, also for the requests that use it now.
  The answer is `204`.
- `POST /v1/system/remote/tls-clients` takes `name`, `scope`, `expires_in`
  and `roots`. It makes a token and a client certificate that the CA of
  the daemon signs. The answer is `201` with a client bundle in the format
  `sandpit-tls-client/1`: `host` (`tcp://HOST:PORT`), `ca_pem`, `cert_pem`,
  `key_pem`, `not_after` and `token`. Keep the bundle in a file that only
  you can read. The daemon keeps no copy of the key or of the token value.
- When the settings give your own client CA, the daemon cannot sign a
  certificate. The answer is then `409 conflict`.
- The event stream gets a `token` event when a token is made, revoked or
  refused. The event never has the token value.

See [Remote daemons](remote.md).

## Checkpoints and forks

A checkpoint is a saved state of a sandbox: its disk, and the files of its
host workspace. A fork is a new sandbox with a copy of the disk of another
one. See [Checkpoints and forks](checkpoints.md).

| Task | Request | Scope |
| --- | --- | --- |
| List the checkpoints of a sandbox, the oldest first | `GET /v1/sandboxes/{id}/checkpoints` | `read` |
| Make a checkpoint | `POST /v1/sandboxes/{id}/checkpoints` | `run` |
| Get a checkpoint | `GET /v1/sandboxes/{id}/checkpoints/{checkpoint}` | `read` |
| Remove a checkpoint | `DELETE /v1/sandboxes/{id}/checkpoints/{checkpoint}` | `run` |
| Go back to a checkpoint | `POST /v1/sandboxes/{id}/checkpoints/{checkpoint}/restore` | `run` |
| Compare a checkpoint with another state | `GET /v1/sandboxes/{id}/checkpoints/{checkpoint}/diff` (parameters: `to`, `parts` and `patch`) | `run` |
| Make a fork | `POST /v1/sandboxes/{id}/fork` | `run` |

Make a checkpoint, then go back to it:

```console
$ curl --unix-socket "$SOCK" -X POST \
    -H 'Content-Type: application/json' \
    -d '{"name": "before-refactor"}' \
    http://sandpitd/v1/sandboxes/claude-my-app/checkpoints
$ curl --unix-socket "$SOCK" -X POST \
    -H 'Content-Type: application/json' -d '{}' \
    http://sandpitd/v1/sandboxes/claude-my-app/checkpoints/before-refactor/restore
```

- `{checkpoint}` is the ID of a checkpoint, its name, or `latest` for the
  newest one.
- `parts` is a list of `disk` and `workspace`. With no `parts`, a request
  uses each part that it can. But a restore in review mode then changes only
  the disk, when the checkpoint has one.
- A checkpoint has `id`, `name`, `created_at`, `reason` (`manual`, `run`,
  `apply` or `restore`), `disk` (`bytes`, `shared` and `paused_ms`),
  `workspace` (`path`, `files`, `bytes`, `head`, `branch` and `skipped`) and
  `warnings`.
- A create, a restore and a fork start a [long operation](#long-operations).
  You can cancel it. A restore that changes the sandbox already goes on to
  its end.
- A create that ends gives the new checkpoint in `checkpoint`. A restore
  gives the checkpoint with the state from before the restore. To undo the
  restore, restore that checkpoint.
- The `warnings` of the `sandbox` of the operation tell what a restore or a
  fork did not do, for example a file that changed during the restore.
- The comparison has `disk`, `review` and `workspace`. Each has `changes`,
  with at most 2000 paths, and `truncated`. `to` is another checkpoint or
  `current`, the default. With `patch=true`, `patch` has the changes of the
  workspace in the format of `git diff`, at most 4 MiB. The paths and the
  patch are untrusted data.
- A fork takes `name`, `checkpoint`, `workspace`, `worktree` and `start`
  (default `false`). `workspace` is an absolute path of a new or empty
  folder on the host. `worktree` is the name of a new branch. A token with
  roots can only make a folder or a worktree in its roots.

Errors:

| Case | Answer |
| --- | --- |
| A part that the sandbox or the checkpoint does not have, or a name that is not valid. | `400 invalid_argument` |
| No sandbox or no checkpoint with this ID or name. | `404 not_found` |
| A name in use, 100 checkpoints of a user already, a disk of another template or backend, or a folder or a branch that exists. | `409 conflict` |
| A backend that cannot copy a disk, for example a driver plug-in. | `501 not_implemented` |
| Too little disk space, a template that is not on the host, or an old guest agent. | `503 unavailable`, or an operation that fails with this code |

## Tasks and branches

A task runs one prompt in more than one sandbox. A branch operation makes a
Git branch of the host repository from the work of a sandbox. See
[Parallel agents and pull requests](parallel-agents.md).

| Task | Request | Scope |
| --- | --- | --- |
| Make a branch from the work of a sandbox | `POST /v1/sandboxes/{id}/branch` | `run` |
| List the tasks, the newest first | `GET /v1/tasks` | `read` |
| Start a task | `POST /v1/tasks` | `run` |
| Get a task | `GET /v1/tasks/{task}` | `read` |
| Remove a task, its results and its sandboxes | `DELETE /v1/tasks/{task}` (parameter: `force`) | `run` |
| Stop a task, or one attempt | `POST /v1/tasks/{task}/stop` (parameter: `attempt`) | `run` |
| Read the log of an attempt | `GET /v1/tasks/{task}/attempts/{attempt}/log` (parameters: `check` and `offset`) | `run` |
| Get the changes of an attempt as a patch | `GET /v1/tasks/{task}/attempts/{attempt}/diff` (parameter: `to`) | `run` |
| Make a branch from the result of an attempt | `POST /v1/tasks/{task}/attempts/{attempt}/pick` | `run` |

Start a task with two agents, two times each:

```console
$ curl --unix-socket "$SOCK" -X POST \
    -H 'Content-Type: application/json' \
    -d '{"name": "fix-login", "prompt": "Fix the login test", "agents": ["claude", "codex"],
         "count": 2, "check": "npm test",
         "sandbox": {"agent": "claude", "workspace": "/home/me/src/my-app", "mode": "clone"}}' \
    http://sandpitd/v1/tasks
```

- `{task}` is the name of a task, its ID, or the first 4 or more characters of
  the ID. `{attempt}` is the number of an attempt, from 1.
- `sandbox` is the request of a [new sandbox](#sandboxes). The daemon uses it
  for each attempt, with the agent and the name of the attempt. The mode is
  `clone` or `review`.
- `resources` and `keep_running` of a task are the values of the request. They
  are not set when the request did not have them.
- The request for a task answers at once. There is no operation for a task: read
  the task again until `active` is `false`. When the settings permit
  notifications, a `notification` [event](#events) also tells the end.
- The state of an attempt is `queued`, `starting`, `running`, `saving`,
  `checking`, `succeeded`, `failed` or `stopped`. `result` has the files, the
  lines and the `work`: the base commit, the newest commit and at most 100
  `commits`. `check` has `passed`, `exit_code` and `duration_ms`.
- To follow a log, give the number of bytes that you have in `offset`.
- The branch request starts a [long operation](#long-operations). Its `branch`
  has the name of the branch and the `work`. The name is empty when the
  sandbox has no work.
- The logs, the patches, the commits and the paths are untrusted data.

Errors:

| Case | Answer |
| --- | --- |
| A folder with no Git repository, or a value that is not valid. | `400 invalid_argument` |
| No sandbox, no task or no attempt with this name. | `404 not_found` |
| A name in use, a branch that a work tree uses, or a branch with other commits. Also an attempt with no result, or the remove of a task that runs, with no `force`. | `409 conflict` |

## Move a sandbox

A move copies a stopped sandbox to another daemon: its disk, its template,
its rules and its settings. Secrets and checkpoints do not move. `sandpit move` and
`client.Move` use these calls. See
[Move a sandbox to another host](remote.md#move-a-sandbox-to-another-host).

| Task | Request | Scope |
| --- | --- | --- |
| Get the move manifest of a sandbox | `GET /v1/sandboxes/{id}/export/manifest` | `admin` |
| Export a stopped sandbox as a move bundle | `GET /v1/sandboxes/{id}/export?template=true&disk=rootfs-layer` | `admin` |
| Check if this daemon can import a sandbox | `POST /v1/sandboxes/import/check` | `admin` |
| Import a sandbox from a move bundle | `POST /v1/sandboxes/import?name=NAME&workspace=PATH&start=false` with an `application/x-tar` body | `admin` |

1. The client gets the manifest from the source daemon.
2. The client sends the manifest to `POST /v1/sandboxes/import/check` on
   the target daemon, with `name`, `workspace`, `drop_mounts` and
   `backend`. The answer is a plan: `ok`, `name`, `backend`, `mode`,
   `disk_format`, `needs_template`, `problems` and `warnings`. Each
   problem stops the import.
3. The client streams the export of the source into the import of the
   target.
4. The client waits for the import operation.

- The bundle is a tar stream in the format `sandpit-move/1`. The first
  member is `sandpit-move.json`, the manifest. Then come the template
  blobs (with `template=true`, the default) and the disk.
- `disk` is `rootfs-layer` (the changes to the file system as a layer) or
  `disk-image` (a sparse disk image, for the microVM backends). The
  default comes from the backend.
- An export of a sandbox that is not stopped gives `409 conflict`.
- The manifest and the bundle have secret names, never secret values. Set
  the secrets again on the target host.
- The import starts an operation of the kind `sandbox.import`. You can
  cancel it. `start=true` starts the sandbox after the import. The default
  is `false`. The bundle is untrusted data: the daemon checks the name,
  the size and the digest of each member.
- The problem codes are `name_taken`, `workspace_missing`,
  `workspace_in_use`, `mount_missing`, `agent_unknown`,
  `backend_unavailable`, `review_changes`, `format_unknown`, `no_space`,
  `kit_missing`, `kit_approval_required` and `sensitive_folder`.

## Events

`GET /v1/events` sends events as server-sent events (SSE).

```console
$ curl -N --unix-socket "$SOCK" 'http://sandpitd/v1/events?types=network.decision,alert'
```

Each message has an `id` (the sequence number), an `event` (the event type)
and `data` (the event as JSON):

```text
id: 42
event: network.decision
data: {"seq":42,"time":"2026-11-28T10:15:02Z","type":"network.decision","sandbox":"claude-my-app","data":{"host":"api.stripe.com","port":443,"decision":"deny","rule_id":"preset:default-deny",...}}
```

| Event type | Data |
| --- | --- |
| `sandbox.state` | The `id`, `name`, `state` and `error` of a sandbox. |
| `network.decision` | A policy log record. |
| `approval.requested` | An approval that waits. |
| `approval.resolved` | An approval with its answer, or an expired approval. |
| `alert` | A security alert with a `kind`, a `message` and `details`. |
| `operation` | A long operation that changed its state. |
| `port.state` | A published port changed its state: `sandbox`, `host_ip`, `host_port`, `guest_port`, `protocol`, `state` (`listening`, `stopped`, `failed` or `removed`) and `error`. |
| `port.listen` | A program in a sandbox started or stopped to listen on a TCP port: `sandbox`, `guest_port`, `state` (`open` or `closed`), `process` and `agent`. The port is not published because of it. The data comes from the guest. |
| `ssh.signature` | The result of a signature request through the forwarded SSH agent: `sandbox`, `fingerprint`, `comment`, `purpose`, `decision` (`allowed`, `denied` or `failed`) and `scope`. It never has the data to sign or the signature. |
| `review` | The daemon applied or discarded changes of a sandbox in review mode: `sandbox`, `action` (`apply` or `discard`), `applied`, `discarded`, `refused` and `conflicts`. It never has the content of a file or a link target. |
| `oauth.browser` | What the daemon did with a URL that a program in a sandbox wanted to open in a browser on the host: `sandbox`, `decision` (`opened`, `not-opened`, `denied` or `asked`), `reason`, `host`, `path`, `login` (true for a login URL of a known provider) and `redirect_port`. `url` is there only when `decision` is `not-opened` and `login` is true, so that the desktop app can open the URL. |
| `oauth.login` | The state of an OAuth login: `id` (the operation of a login on the host), `origin` (`host` or `sandbox`), `scope`, `service`, `state` (`started`, `succeeded`, `failed` or `cancelled`), `error` and `account_email`. |
| `oauth.refresh` | The result of a token refresh on the host: `scope`, `service`, `ok` and `error`. |
| `token` | The daemon made, revoked or refused an API token: `action` (`created`, `revoked` or `refused`), `id`, `name`, `scope` and `transport` (`local`, `ssh`, `tls` or `http`). It never has the value of a token. |
| `kit.phase` | A step of the kits of a sandbox started or ended: `sandbox`, `phase` (`install` or `runtime`), `step`, `state` (`started`, `done` or `failed`) and `error`. |
| `ssh.session` | An SSH connection to a sandbox opened or closed: `sandbox`, `session`, `state` (`opened` or `closed`), `bytes_in`, `bytes_out`, `duration_ms` and `error`. It never has the data of the session. |
| `display.connected` | A VNC viewer connected to the display of a sandbox: `sandbox`, `viewer` (the ID of the connection), `client` (the token name, the certificate subject or the transport) and `viewers` (the open connections). |
| `display.disconnected` | A VNC viewer connection closed: the fields of `display.connected`, and `bytes_in`, `bytes_out`, `duration_ms` and `error`. It never has the data of the connection. |
| `mcp.server` | An MCP server of a sandbox changed its state: `sandbox`, `server`, `state` and `error`. |
| `org.policy` | The daemon loaded the organisation policy, or its state changed: `state` (`none`, `active`, `invalid` or `expired`), `name`, `serial` and `error`. |
| `agent.state` | The state of the agent of a sandbox changed: `sandbox`, `agent`, `previous` (the state before it), and the fields of `agent_status`. See [The state of the agent](#the-state-of-the-agent). |
| `notification` | The daemon tells the user about an agent, an approval or the end of a task: `sandbox`, or `task` (the name of the task) for the end of a task, `agent`, `event` (a value of the setting `notifications.events`), `title`, `message`, `shown_by` (`app`, `desktop` or `none`) and `terminal` (true when a terminal that is attached to the agent must show it). See [Notifications](agent-status.md#notifications). |

The `approval.requested` and `approval.resolved` events have the `kind` of
the approval: `network`, `ssh-sign`, `browser` or `kit`. The
`approval.requested` event of an approval always comes before its
`approval.resolved` event.

These are the alert kinds:

| Kind | Meaning |
| --- | --- |
| `credential-misuse` | Sandpit blocked a request that sent a credential to a host outside its binding. |
| `git-hook-restored` | Sandpit removed or restored a Git hook. |
| `git-config` | The Git guard found or removed a dangerous Git setting, or it cannot watch a Git folder. |
| `host-file` | A file in the workspace changed that can run code on the host, for example `.vscode/tasks.json`. |
| `hard-link` | A file in the workspace has more than one hard link. |
| `network-folder` | The workspace is on network storage or in a cloud-synced folder. |
| `disk-usage` | The disk of a sandbox uses 80 or 90 percent of its limit, or a sandbox above its limit starts. `details` has `sandbox`, `bytes`, `limit` and `percent`. |
| `disk-limit` | A sandbox is over its disk limit. The daemon stops the sandbox. `details` has the same fields as for `disk-usage`. |
| `host-disk` | The disk of the host with the data folder has less than 10 GiB free. The daemon sends the alert one time, and again only after the free space was good. `sandbox` is empty. `details` has `free` and `limit` in bytes, and `sandboxes`: the names of the largest sandboxes, at most 3, with a comma between them. |
| `memory-usage` | A sandbox on gVisor uses 90 percent of its memory limit. The file cache that the kernel can free does not count. `details` has `sandbox`, `bytes`, `limit` and `percent`. |
| `memory-limit` | The kernel of the host stopped a sandbox, or processes in it, because of the memory. `details` has `sandbox`, `limit` and `reason`: `memory-limit` (the sandbox needed more than its limit) or `host-memory` (the host had no free memory). With `processes` in `details`, the kernel stopped this number of processes since the start of the sandbox, and the sandbox continues to run. |
| `oauth-needs-login` | The tokens of an OAuth login do not work any more. Sign in again. |
| `org-policy` | The organisation policy is not valid or has expired, or it expires in less than 7 days. |
| `event-sink` | An event sink failed for 5 minutes. |
| `credential-helper` | A credential helper failed or did not answer in time. |
| `driver-plugin` | A driver plug-in stopped or failed its health check. |
| `auto-remove` | The daemon did not remove a sandbox with `auto_remove` after its stop, because of changes of review mode that are not applied, because of work of clone mode that is not on the host, or because of an error. |
| `auth-blocked` | The daemon blocks a source after 20 failed authentications in one minute. |
| `credential-rate` | A credential binding of a sandbox is over its rate limit. See [Rate limits](credentials.md#rate-limits). |
| `usage-budget` | A sandbox used 80% or 100% of its budget, or a cost budget does not count a model with no price. See [Budgets](usage.md#budgets). |
| `credential-rejected` | A server refused a credential that Sandpit wrote into a request. See [When a server refuses a secret](credentials.md#when-a-server-refuses-a-secret). |
| `own-credential` | A sandbox used a credential that is not from the secret store, and `credentials.only_injected` is on. See [Keys that are not yours](network-policy.md#keys-that-are-not-yours). |

No event has a token, an authorisation code, a PKCE verifier, the state
value of a login or the content of a file. The `operation` events of a
`secret.login` and of an `mcp.login` do not have `login`. Below the scope
`admin`, an `oauth.browser` event gives only the host of the URL.

- The `types` parameter selects event types (comma-separated). The
  `sandbox` parameter selects the events of one sandbox.
- With `shows_notifications=true`, your client tells the daemon that it
  shows the notifications to the user. While the stream is open, the
  daemon shows none on the desktop, and the `notification` events have
  `shown_by` `app`. Show only the events with this value. The parameter
  has an effect only on the local socket or named pipe: a client on
  another computer cannot turn off the notifications of this computer.
- To continue after a lost connection, send the `Last-Event-ID` header with
  the last `id` that you received. The daemon sends the events that you
  missed from its history.
- The `id` values go up, also across daemon restarts. After a restart, an
  `id` of the old daemon replays the whole history of the new daemon, which
  starts when that daemon started.
- The daemon sends a comment line every 15 seconds to keep the connection
  open.
- A client that reads too slowly loses events. Use `Last-Event-ID` to get
  them again.
- With `format=ocsf`, the answer is not SSE. It is `application/x-ndjson`,
  with one OCSF 1.10.0 record on each line. The `types`, `sandbox` and
  `Last-Event-ID` parameters work in the same way. The stream stays open.
  An event that has no OCSF record is not sent. See
  [OCSF export](network-policy.md#ocsf-export).

## Go SDK

The Go SDK is the package `github.com/itbm-labs/sandpit/pkg/client`. The types
of the API are in `github.com/itbm-labs/sandpit/pkg/api`. The SDK uses the local
socket, the named pipe on Windows, SSH, mutual TLS, or HTTPS to a tunnel or a
reverse proxy in front of the daemon. It has helpers for long operations, the attach WebSocket, the SSH WebSocket, the event stream,
file copy and moves between daemons.

For TypeScript and Python, see [SDKs for TypeScript and Python](sdks.md).

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/itbm-labs/sandpit/pkg/api"
	"github.com/itbm-labs/sandpit/pkg/client"
)

func main() {
	ctx := context.Background()

	// An empty host means the local daemon of this user: its Unix socket,
	// or its named pipe on Windows.
	c, err := client.New("")
	if err != nil {
		log.Fatal(err)
	}

	dir := "/home/me/src/my-app"
	op, err := c.CreateSandbox(ctx, api.SandboxCreate{Agent: "claude", Workspace: &dir})
	if err != nil {
		log.Fatal(err)
	}

	// Wait for the operation to finish.
	op, err = c.Wait(ctx, op.Id)
	if err != nil {
		log.Fatal(err)
	}
	if op.Sandbox != nil {
		fmt.Println("sandbox", op.Sandbox.Name, "is", op.Sandbox.State)
	}
}
```

`Client.Attach` reads `AttachOptions.Stdin` in its own goroutine until the
reader returns EOF or an error. That goroutine can still wait in a read
after the attach ends, and it drops the bytes of that read. To use one
reader such as `os.Stdin` for several attaches, leave `Stdin` nil and copy
from the reader to `Session.Write` yourself.

`client.WithIdempotencyKey` sets the `Idempotency-Key` of each `POST` that
uses the context, or a context made from it. Make a new context with a new
key for each operation. `ImportTemplate`, `ImportSandbox`, `CreateToken`
and `CreateTLSClient` send no `Idempotency-Key`, and they do not send a
request again after a network error. After a network error of
`CreateToken`, list the tokens and remove the token that you cannot use.

### Connect to a remote daemon

`client.New(host, options...)` takes the same hosts as `--host`. See
[Select the daemon](#select-the-daemon).

- An `ssh://` host runs the system `ssh` program with
  `sandpit system dial-stdio` on the server. `ssh` runs with
  `BatchMode=yes`, so it cannot ask for a password. Use a key in the SSH
  agent or in the SSH configuration. `client.WithSSHCommand` sets another
  `ssh` program.
- A `tcp://` host uses mutual TLS 1.3. Give the client bundle file with
  `client.WithTLSBundle(path)`, or give a `*tls.Config` with
  `client.WithTLSConfig`. `client.ParseTLSBundle` reads a bundle of at most
  `client.MaxTLSBundleSize` bytes (64 KiB).
- `client.WithToken` sets the API token. The client sends it in the
  `Authorization` header of each request, also for the event stream and
  the WebSocket upgrades. It never puts the token in a URL. A remote daemon
  refuses a request with no token. With a bundle, the token of the bundle
  is the default.
- `client.WithHeaders` sets the extra headers for the server in front of an
  `https://` or an `http://` host. The client sends them only to the host.
  When that server answers in place of the daemon, for example with a login
  page, the error is a `client.GatewayError`.
- `client.NewFromEnv` reads `SANDPIT_HOST`, `SANDPIT_TOKEN`,
  `SANDPIT_TLS_BUNDLE`, `SANDPIT_HEADERS` and `SANDPIT_SSH_COMMAND`. An option that you give
  replaces the option from a variable.
- A host with another scheme gives an error that matches
  `client.ErrRemoteHost`. `client.IsRemoteHost` tells if a host is an
  `ssh://`, a `tcp://`, an `https://` or an `http://` host. `Client.Remote` and `Client.Host` tell this
  for a client.

```go
c, err := client.New("ssh://me@build.example.com",
	client.WithToken(os.Getenv("SANDPIT_TOKEN")))
```

### SDK errors

An API error is a `*client.Error` with `Status` (the HTTP status), `Code`,
`Message`, `Hint` and `Reason`. Use `Code` and `Reason` in your code, not
the message. The package has a constant for each reason, for example
`client.ReasonInsufficientScope` and `client.ReasonOrgLocked`. These
helpers test the code of an error:

- `client.IsUnauthenticated`: the request needs a valid token (HTTP 401).
- `client.IsForbidden`: the daemon refuses the request (HTTP 403).
  `Reason` tells why, for example `insufficient_scope` or `org_locked`.
- `client.IsNotFound`, `client.IsConflict`, `client.IsNotImplemented` and
  `client.IsUnknownCall`.

An `npipe://` host works only on Windows.

### Calls

The SDK has a call for each endpoint, for example `PublishPort`,
`UnpublishPort` and `UnpublishPortAddr` for published ports, and
`PutCustomSecret` for custom secrets. These calls are for the newer
endpoints:

| Task | Call |
| --- | --- |
| List sandboxes with a label filter or with their use | `ListSandboxes(ctx, &api.ListSandboxesParams{Label: ..., Usage: ...})` |
| List the changes of a review sandbox | `SandboxDiff(ctx, sandbox, &client.DiffOptions{Paths: ..., Stat: true})` |
| Get the patch of a review sandbox | `SandboxPatch(ctx, sandbox, &client.PatchOptions{Paths: ..., Context: ...})` |
| Apply or discard changes | `ApplySandboxChanges(ctx, sandbox, api.ReviewApply{...})` |
| List the workspace alerts, show, restore, accept or delete one | `GuardAlerts(ctx, sandbox, closed)`, `GuardChange(ctx, id)`, `RestoreGuardAlert(ctx, id)`, `AcceptGuardAlert(ctx, id)`, `DeleteGuardAlert(ctx, id)` |
| Get the new workspace alerts of a sandbox | `CheckGuards(ctx, sandbox)` |
| Start an OAuth login | `StartSecretLogin(ctx, scope, name, api.SecretLoginRequest{Method: api.SecretLoginMethodManual})` |
| Give the code of a manual login | `SubmitOperationCode(ctx, operationID, code)` |
| Cancel a create, a login, a template save, an import or a kit pull | `CancelOperation(ctx, operationID)` |
| Save a sandbox as a template | `SaveTemplate(ctx, api.TemplateSave{...})` |
| Empty the cache of the registry mirror | `ClearMirror(ctx)`, which returns the freed bytes |
| Get or change the defaults of new sandboxes | `DaemonSettings(ctx)`, `UpdateDaemonSettings(ctx, api.DaemonSettingsUpdate{...})` |
| List or change the keys of the settings file | `Settings(ctx)`, `ChangeSettings(ctx, api.SettingsChange{...})` |
| Read the settings and the policy again | `ReloadDaemon(ctx)` |
| Change the level of the daemon log | `SetLogLevel(ctx, api.LogLevelDebug)` |
| Stop the daemon | `ShutdownDaemon(ctx)` |
| Export a template as a tar stream | `ExportTemplate(ctx, id)` |
| Push a template to a registry | `PushTemplate(ctx, id, destination)` |
| Renew and release a builder sandbox, and remove the build cache | `RenewLease(ctx, id, lease)`, `ReleaseBuilder(ctx, id, lease, keep)`, `ClearBuildCache(ctx)` |
| Import a template from a tar stream | `ImportTemplate(ctx, r, client.ImportTemplateOptions{Format: ..., Tag: ...})` |
| List, get, add and remove agents | `ListAgents(ctx)`, `Agent(ctx, name)`, `AddAgent(ctx, api.AgentAdd{...})`, `RemoveAgent(ctx, name)` |
| Check a model server, or list its models | `CheckModel(ctx, api.ModelCheck{...})` |
| List, pull, inspect and remove kits | `ListKits(ctx)`, `PullKit(ctx, ref)`, `InspectKit(ctx, api.KitInspectRequest{...})`, `RemoveKit(ctx, id)` |
| List, give and remove kit grants | `ListKitGrants(ctx)`, `PutKitGrant(ctx, api.KitGrantRequest{...})`, `DeleteKitGrant(ctx, id)` |
| List and remove the volumes and host folders of kits | `ListVolumes(ctx, params)`, `RemoveVolume(ctx, name, params)`, `ListHostMounts(ctx, params)`, `RemoveHostMount(ctx, id)` |
| Get the kit state of a sandbox, or make it again | `SandboxKit(ctx, id)`, `RecreateSandbox(ctx, id, api.SandboxRecreate{...})` |
| List, add and remove skills | `ListSkills(ctx)`, `AddSkill(ctx, api.AddSkillParams{Source: ...}, files)`, `DeleteSkill(ctx, name, scope, workspace)` |
| Manage MCP servers | `ListMCPServers(ctx, params)`, `MCPServer(ctx, scope, name)`, `PutMCPServer(ctx, scope, name, api.McpServerSpec{...})`, `DeleteMCPServer(ctx, scope, name)`, `ApproveMCPServer(ctx, scope, name)` |
| Start or remove the OAuth login of an MCP server | `StartMCPLogin(ctx, scope, name, api.McpLoginRequest{...})`, `DeleteMCPLogin(ctx, scope, name)` |
| Get the MCP state of a sandbox | `SandboxMCP(ctx, id, tools)` |
| Get the SSH state of a sandbox, or open an SSH connection | `SandboxSSH(ctx, id)`, `DialSSH(ctx, id)` |
| Open a connection to a TCP port of a sandbox | `DialPort(ctx, id, port)`, `CheckPortConnect(ctx, id)` |
| Get the display state of a sandbox, or open a VNC viewer connection | `SandboxDisplay(ctx, id)`, `DialDisplay(ctx, id)` |
| Manage API tokens | `ListTokens(ctx)`, `CreateToken(ctx, api.TokenCreate{...})`, `DeleteToken(ctx, id)` |
| Get the remote access state, or make a TLS client bundle | `RemoteAccess(ctx)`, `CreateTLSClient(ctx, api.TLSClientCreate{...})` |
| Export and import a sandbox | `ExportManifest(ctx, id)`, `ExportSandbox(ctx, id, client.ExportOptions{...})`, `CheckImport(ctx, api.SandboxImportCheck{...})`, `ImportSandbox(ctx, r, client.ImportOptions{...})` |
| Move a sandbox to another daemon | `client.Move(ctx, src, dst, name, client.MoveOptions{...})` |
| List, get and remove checkpoints | `ListCheckpoints(ctx, sandbox)`, `GetCheckpoint(ctx, sandbox, client.CheckpointLatest)`, `RemoveCheckpoint(ctx, sandbox, checkpoint)` |
| Make a checkpoint, or go back to one | `CreateCheckpoint(ctx, sandbox, api.CheckpointCreate{...})`, `RestoreCheckpoint(ctx, sandbox, checkpoint, api.CheckpointRestore{...})` |
| Compare a checkpoint with another state | `DiffCheckpoint(ctx, sandbox, checkpoint, &api.DiffCheckpointParams{...})` |
| Fork a sandbox | `ForkSandbox(ctx, sandbox, api.SandboxFork{...})` |
| Get or load again the organisation policy | `OrgPolicy(ctx)`, `ReloadOrgPolicy(ctx)` |
| List the open connections | `PolicyConnections(ctx, sandbox)` |
| List the groups of hosts | `PolicyGroups(ctx)` |
| Read the policy log or the events as OCSF | `PolicyLogOCSF(ctx, params)`, `OCSFEvents(ctx, filter)` |
| List the event sinks, or set the credential of a sink | `EventSinks(ctx)`, `PutEventSinkCredential(ctx, name, api.EventSinkCredential{...})` |
| Use a credential helper | `SetSecretHelper(ctx, scope, name, api.SecretHelperRef{...})`, `SecretHelpers(ctx)`, `SecretHelperKeys(ctx, name)` |
| List the driver plug-ins | `DriverPlugins(ctx)` |

`SandboxPatch`, `ExportSandbox`, `ExportTemplate` and `PolicyLogOCSF` return a stream. Close
it after use. When a read of the stream returns an error, the data is not
complete: do not use it.

`DialSSH` returns a `net.Conn` that carries one SSH connection. Give it to
an SSH client, for example `golang.org/x/crypto/ssh.NewClientConn`. The
context limits only the dial. When `DialSSH` has returned, the end of the
context does not close the connection. Close the connection at the end.

`DialPort` returns a `client.PortConn`, a `net.Conn` with `CloseWrite`, in
the same way. It needs no published port. `CheckPortConnect` tells if the
daemon and the sandbox can do it, before the first connection. With an
`ssh://` host, each open connection uses one `ssh` process, and a client runs
at most 4 of them. Set another limit with `client.WithSSHConnections(n)`.

`DialDisplay` returns a `net.Conn` that carries one RFB connection, in the
same way. The VNC server of the sandbox asks for no password. A program
that gives the connection to a VNC viewer must keep its viewer port
private, or ask for a password as `sandpit display` does.

`client.Move` needs the scope `admin` on both daemons. It does the steps
of [Move a sandbox](#move-a-sandbox) in order. A move to the same daemon
gives an error that matches `client.ErrSameDaemon`. A problem of the
import check gives a `*client.MoveCheckError`. A sandbox with secrets in
its own scope gives an error that matches `client.ErrSecretsStay`, unless
`MoveOptions` keeps the source or forces the move. In the same way, a sandbox
with checkpoints that a user made gives an error that matches
`client.ErrCheckpointsStay`.
`MoveResult.WarningDetails` gives each warning a kind, for example
`client.MoveWarningSourceStopped`, so that your program can show the next
step. `MoveResult.Warnings` has the same texts.

See the package documentation for all helpers:

```console
$ go doc github.com/itbm-labs/sandpit/pkg/client
```
