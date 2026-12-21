# Local API

This page explains the REST API of the Sandpit daemon: the transport, the
access rules, the main endpoints with `curl` examples, the event stream and
the Go SDK. Editors, orchestrators, CI systems and other agents can use this
API to control sandboxes.

## Transport and access

- On Linux and macOS, the API is HTTP with JSON over a Unix socket. The
  default socket is `$XDG_RUNTIME_DIR/sandpit/sandpitd.sock`, for example
  `/run/user/1000/sandpit/sandpitd.sock`.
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
- The CLI, the desktop app and the SDKs use only this API.

Other processes of your user can use the API, as with the Docker socket.

Remote daemons over SSH or mutual TLS, and scoped tokens (`read`, `run` and
`admin`), come in phase 4.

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

### Select the daemon

With no host, the CLI, the desktop app and the Go SDK use the local daemon
of your user. To select another daemon, give a host: `--host` or
`SANDPIT_HOST` for the CLI, `sandpit-desktop --host` for the desktop app,
and the argument of `client.New` for the Go SDK.

| Host | Daemon |
| --- | --- |
| `unix:///path/to/sandpitd.sock`, or `/path/to/sandpitd.sock` | The daemon on that Unix socket. |
| `npipe:////./pipe/NAME`, or `npipe://./pipe/NAME` | The daemon on the named pipe `\\.\pipe\NAME`. Windows only. |
| `ssh://...`, `tcp://...` | A remote daemon. Remote daemons come in phase 4. |

- In an `npipe://` host, `NAME` must not be empty. It must not have a
  slash, a backslash or a control character. The full name
  `\\.\pipe\NAME` has at most 256 characters.
- Only a pipe on this computer works.
- On Linux and macOS, an `npipe://` host gives the error "a named pipe
  (npipe://) works only on Windows".
- `GET /v1/system/info` shows the address of the API in `api_address`, for
  example `unix:///run/user/1000/sandpit/sandpitd.sock`, or
  `npipe:////./pipe/NAME` on Windows.

## The OpenAPI file

The file `api/openapi.yaml` in the repository defines the API (OpenAPI
3.1). Use it to make a client in another language. The Go SDK is generated
from it. TypeScript and Python SDKs come in phase 4.

## Use the API with curl

Set a variable for the socket:

```console
$ SOCK="$XDG_RUNTIME_DIR/sandpit/sandpitd.sock"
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
| `forbidden` | 403 | The request is not permitted. |
| `not_found` | 404 | The object does not exist. |
| `conflict` | 409 | The request conflicts with the current state. |
| `internal` | 500 | An error in the daemon. |
| `not_implemented` | 501 | The feature comes in a later phase. The message gives the phase. |
| `unavailable` | 503 | A part of the daemon or of the host is not available. |

`hint`, when it is present, gives a command or an action that can correct
the error.

### Idempotency

`POST` requests accept an `Idempotency-Key` header. If you send the same
key, method and path again in 24 hours, the daemon returns the first
response again. Use a new random key for each operation, and the same key
when you send the request again after a network error.

- A response that the daemon sends again has the header
  `Idempotent-Replayed: true`.
- The same key with another query or another body gives `409 conflict`.
- A request that comes while the first request with its key still runs
  waits for the first response, for up to 2 minutes.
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
| `sandbox.remove` | `DELETE /v1/sandboxes/{id}` | The sandbox ID. |
| `template.pull` | `POST /v1/templates/pull` | The template reference. |
| `template.save` | `POST /v1/templates/save` | The full reference of the new template, for example `docker.io/library/my-template:1`. |
| `secret.login` | `POST /v1/secrets/{scope}/{name}/login` | The secret, as `<scope>/<name>`. |

The `state` of an operation is `pending`, `running`, `succeeded` or
`failed`. Poll `GET /v1/operations/{id}`, or read the `operation` events of
the event stream. The daemon keeps a finished operation for 1 hour.

- A failed operation has `error`, with the fields of an error answer.
- When it ends, an operation has `sandbox` with the sandbox, and a
  `template.pull` or a `template.save` has `template` with the template.
- A `secret.login` has `login`, which tells you what to do. Only the
  answers of the API have `login`. The `operation` events never have it.
  See [OAuth logins](#oauth-logins).
- `DELETE /v1/operations/{id}` cancels a `secret.login` or a
  `template.save` that has not ended. The answer is `202` with the
  operation. The operation then ends in the state `failed`, with the code
  `conflict` and the message "the operation was cancelled". An operation
  of another kind, or an operation that has ended, gives `409 conflict`.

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
`resources`, `mounts`, `shadows`, `worktree`, `ssh_agent`, `env`,
`agent_args`, `labels` and `start` (default `true`). If a sandbox for the
same workspace, agent and mode exists, the operation returns it.

- `agent` is `claude`, `codex`, `gemini`, `copilot`, `opencode`, `kiro`,
  `docker-agent` or `shell`.
- `backend` is `auto`, `gvisor`, `libkrun`, `vz`, `openvmm` or `microvm`.
  With no `backend`, the daemon uses the `backend` setting. `auto` selects
  the first backend that works on the host: `libkrun`, then `vz`, then
  `openvmm`, then `gvisor`. `microvm` is `libkrun` on Linux, `vz` on macOS
  and `openvmm` on Windows. `krun` is another name for `libkrun`. A backend
  that does not work on the host, or a backend of another operating system,
  gives `503 unavailable` with the reason. For example, `openvmm` on Linux
  gives "the openvmm backend needs Windows".
- `mode: "review"` needs a `workspace`. Each entry of `mounts` must have
  `read_only: true`, else the request gives `400 invalid_argument`. See
  [Review mode](#review-mode).
- `labels` are key and value pairs for tools, for example
  `{"io.sandpit.env.key": "web"}`. A sandbox has at most 32 labels. A key
  has 1 to 128 characters: lower-case letters, digits, `.`, `_`, `/` and
  `-`. It starts and ends with a letter or a digit. A value has at most
  512 bytes of printable text. The labels are fixed when the sandbox is
  made. A request with other labels for an existing sandbox gives
  `409 conflict`: "sandbox NAME exists with other labels".
- `mode: "clone"` needs a `workspace` that is the top folder of a Git
  repository, and no `shadows` and no `worktree`. Otherwise the request
  gives `400 invalid_argument`. When the host repository has a remote
  `sandpit-<name>` with another URL, the request gives `409 conflict`. See
  [Clone mode](workspaces.md#clone-mode).
- `ssh_agent` turns on SSH agent forwarding, for example
  `{"enabled": true, "keys": ["SHA256:..."], "confirm": true}`. With
  `enabled`, `keys` must have at least one key. `confirm` (an approval for
  each signature) defaults to `true`. The settings are fixed when the
  sandbox is made. A request with other `ssh_agent` settings for an
  existing sandbox gives `409 conflict`. See
  [SSH agent forwarding](credentials.md#ssh-agent-forwarding).
- An official agent template that the host does not have gives
  `404 not_found` with a hint. The daemon does not build templates: the CLI
  builds them. See [Agent templates on first use](templates.md#agent-templates-on-first-use).

Poll the operation:

```console
$ curl --unix-socket "$SOCK" http://sandpitd/v1/operations/OPERATION_ID
```

Other calls:

| Task | Request |
| --- | --- |
| List sandboxes | `GET /v1/sandboxes` (filters: `workspace`, `agent`, `label`; and `usage`) |
| Get a sandbox | `GET /v1/sandboxes/{id}` (an ID or a name) |
| Start | `POST /v1/sandboxes/{id}/start` |
| Stop | `POST /v1/sandboxes/{id}/stop?timeout=10` |
| Remove | `DELETE /v1/sandboxes/{id}?force=true` |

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

```console
$ curl --unix-socket "$SOCK" 'http://sandpitd/v1/sandboxes?label=io.sandpit.env.key=web&usage=true'
```

### The sandbox object

A sandbox object has these fields, and others:

| Field | Value |
| --- | --- |
| `state` | `creating`, `stopped`, `starting`, `running`, `stopping`, `removing` or `error`. |
| `backend` | The backend of the sandbox, for example `libkrun` or `gvisor`. It does not change after the create. |
| `limited` | The features that work only partly: for example `docker`, `docker-network`, `file-events`, `resource-limits`, `helper-jail` and `file-ownership`. |
| `ports` | The [published ports](#published-ports), with their live state. The field is not there when the sandbox has no published ports. |
| `clone` | In clone mode: `source` (the host repository), `remote` (`sandpit-<name>`), `path` (the clone in the guest) and `ready` (true when the clone is complete). |
| `ssh_agent` | `{"enabled": false}` with no forwarding. Else `enabled`, `keys` and `confirm`. |
| `services` | The credential services with a placeholder in the sandbox. |
| `mode` | `direct`, `mountless`, `clone` or `review`. |
| `mounts` | The folders of the host in the sandbox. Each `source` is a real path, with no symbolic links. When the sandbox has a workspace, the first mount is the workspace. In review mode, the workspace mount has `review: true`: it is the read-only lower layer of the overlay. The daemon ignores `review` in a request. |
| `review` | Only in review mode. `pending` is the number of changes that are not applied, at the last check. `checked_at` is the time of that check. `applied_at` is the time of the last apply or discard. |
| `labels` | The labels of the sandbox. The field is not there when the sandbox has no labels. |
| `memory_usage_bytes` | The memory that a running sandbox uses on the host, in bytes. `GET /v1/sandboxes/{id}` sets it, and the list with `usage=true`. The field is not there for a sandbox that does not run, or when the daemon cannot measure the memory. See below. |
| `cpu_usage_ns` | The CPU time that a running sandbox used on the host since its start, in nanoseconds. `GET /v1/sandboxes/{id}` sets it, and the list with `usage=true`. The field is not there when the daemon cannot measure it. |

The helper of the sandbox measures `memory_usage_bytes` and
`cpu_usage_ns`. On libkrun, the memory is the resident memory (RSS) of the
helper process, which holds the memory of the guest. The CPU time is the
CPU time of the helper process. The vz and openvmm backends give no
values. On vz, the guest runs in a process of Virtualization.framework. On
gVisor, the helper uses one of these sources for the memory:

- The memory counter of the cgroup of the sandbox, when the sandbox has its
  own cgroup. This is the case when the daemon runs as root, or rootless
  with a systemd user scope for each sandbox.
- Else, the sum of the proportional set sizes (PSS) of the runsc sandbox
  and gofer processes. This value is lower: it does not count the kernel
  memory of the sandbox, or the page cache of the host for its files.

The value includes the page cache of the guest. On gVisor, the CPU time
comes from the cgroup of the sandbox, or else from the runsc processes.
The daemon waits at most 2 seconds for the helper. When the helper does
not answer in time, the fields are not there.

## Review mode

In review mode, the writes of the sandbox go to an overlay. The host
workspace changes only when you apply the changes. See
[Review mode](workspaces.md#review-mode).

| Task | Request |
| --- | --- |
| List the changes | `GET /v1/sandboxes/{id}/diff` (filters: `path`; and `stat`) |
| Get the changes as a patch | `GET /v1/sandboxes/{id}/diff/patch` (filters: `path`; and `context`) |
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

- `path` selects the changes at a path, or in a folder. A path is relative
  to the workspace, or absolute in the workspace. Repeat the parameter for
  more paths. With no `path`, the request selects all changes.
- The diff has `changes`, `totals`, `truncated`, `hidden` and `warnings`.
  Each change has `path`, `kind` (`added`, `modified`, `deleted` or
  `type_changed`), `old` (the host entry), `new` (the sandbox entry),
  `binary`, `conflict`, `refused`, `notes`, `old_digest` and `new_digest`.
  With `stat=true`, it also has `lines_added` and `lines_deleted`.
- A digest is `sha256:<hex>`, of the content of a file or of the target
  of a symbolic link. It is `dir` for a folder, `other` for another type of
  entry, and `absent` when the entry does not exist.
- The notes are `mode`, `executable`, `setuid-dropped`, `host-code` and
  `large`. Examine a change with notes before you apply it.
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
  at most 100000), `discard`, `dry_run`, `overwrite` and `expect`. Its
  request body can have at most 8 MiB. The body of the other JSON requests
  can have at most 1 MiB.
- The answer of an apply is `200` also when changes are refused or in
  conflict. Each item has `path`, `action` (`write`, `delete`, `mkdir`,
  `symlink`, `chmod` or `discard`), `status` (`applied`, `planned`,
  `skipped`, `refused` or `conflict`) and `reason`. The answer also has
  the counts `applied`, `refused` and `conflicts`.
- With no `overwrite`, one change in conflict stops the apply: the daemon
  writes nothing, and the other items have the status `skipped`.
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

- `host_ip` is optional. The default is `127.0.0.1`. It must be an IP
  address: `localhost` and other host names give `400 invalid_argument`.
- `protocol` is optional. Only `tcp` is valid.
- The answer is `201` with the port. It has the read-only fields `sandbox`,
  `state` (`listening`, `stopped` or `failed`), `error`, `created_at` and
  `connections`. The daemon ignores these fields in a request.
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

A client that reads slowly, for example a pager, slows the command output
down: the daemon waits for the client, with no time limit. The guest drops
a client that reads nothing for 2 minutes, or that is more than 8 MiB of
output behind. Then the daemon closes the WebSocket with no exit frame.
`GET /v1/execs/{id}` then gives the exit code, but the client did not get
all the output.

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

## Policy

| Task | Request |
| --- | --- |
| Get the preset and the approval settings | `GET /v1/policy` |
| Change the preset or the approval settings | `PUT /v1/policy` |
| List the rules | `GET /v1/policy/rules?sandbox=NAME&include_preset=true` |
| Add a rule | `POST /v1/policy/rules` |
| Remove one rule | `DELETE /v1/policy/rules?id=RULE_ID` |
| Remove all user rules of a scope | `DELETE /v1/policy/rules?sandbox=NAME` |
| Check a destination | `POST /v1/policy/check` |
| Read the policy log | `GET /v1/policy/log?sandbox=NAME&decision=deny&limit=100` |

Add a rule:

```console
$ curl --unix-socket "$SOCK" -X POST \
    -H 'Content-Type: application/json' \
    -d '{"decision": "allow", "kind": "network", "hosts": ["api.stripe.com"], "sandbox": "claude-my-app"}' \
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
With no `sandbox`, `intercept` counts the global custom secrets.

Each rule has a `source`: `user`, `preset`, `template`, `approval`, `org` or
`env`. An `env` rule comes from an environment file (`sandpit env up`). It
always has a `sandbox`. A request for an `env` rule with no `sandbox` gives
`400 invalid_argument`: "a rule with the source env must have a sandbox".
See [Environment files](environment-files.md#network-rules).

In the policy log, the path type `mirror` is a request of the guest to the
registry mirror (`registry.sandpit.internal:5000`).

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
| Make or replace a custom secret | `PUT /v1/secrets/{scope}/{name}` with `{"value": "...", "custom": {"host": "api.stripe.com", "env": ["STRIPE_API_KEY"], "prefix": "sk_test_"}}` |
| Remove a secret | `DELETE /v1/secrets/{scope}/{name}` |
| Start an OAuth login on the host | `POST /v1/secrets/{scope}/{name}/login` with `{"method": "browser"}` |
| Give the code of a manual login | `POST /v1/operations/{id}/code` with `{"code": "..."}` |
| Cancel a login | `DELETE /v1/operations/{id}` |
| List the built-in services | `GET /v1/services` |

The scope is `global` or a sandbox name. The name is a service name, for
example `anthropic`, or the name of a custom secret.

- `GET /v1/secrets` gives the `kind` of each secret (`service` or
  `custom`), its `hosts`, its guest variables (`env`) and its `store`.
- `store` is `keychain`, `file`, `file+systemd-creds`, or `file+dpapi` on
  Windows. See [Secret store](credentials.md#secret-store).
- A secret of an OAuth login has `oauth`. No field of it has a token:
  - `provider`, `account_email` and `refreshed_at`,
  - `expires_at`: when the access token expires,
  - `origin`: `host` for a login on the host, `sandbox` for a login of the
    agent in the sandbox,
  - `needs_login`: true when the tokens do not work any more.
- `GET /v1/services` gives `available` for each service. It is `true` when
  this daemon supports the service. `phase` tells the roadmap phase that
  added the service. `login_methods` lists the OAuth login methods of the
  service: `browser` and `manual` for `anthropic` and `google`, and
  `browser` and `device` for `openai`. It is empty for a service with no
  OAuth login.
- A `DELETE` of a secret of an `openai` OAuth login also revokes the tokens
  at the provider, for at most 15 seconds. When the revoke fails, the
  daemon still removes the secret. The other providers get no revoke.
- For a custom secret, `custom.host` is one host name or IP address, with
  an optional `:port`, and no `*` or `**`. `env` and `prefix` are
  optional. The value must have at least 8 bytes. See
  [Custom secrets](credentials.md#custom-secrets).
- A `PUT` to the name of a custom secret with no `custom` changes only the
  value. When the custom secret does not exist, it gives
  `400 invalid_argument` with the hint `sandpit secret set-custom`.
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

4. Poll the operation until its state is `succeeded` or `failed`.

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
  placeholders to the running sandboxes that use the login.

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
  [Approvals of URLs](network-policy.md#approvals-of-urls).

`scope` is `once` (the default), `sandbox` or `always`:

- For `network`, `sandbox` and `always` also add an allow rule.
- For `ssh-sign`, `sandbox` allows all signatures with the key until the
  sandbox stops, and adds no rule. `always` gives `400 invalid_argument`.
- For `browser`, `once` opens this URL only. `sandbox` also opens the
  later URLs of the sandbox to the same host, until the sandbox stops. It
  adds no rule. `always` gives `400 invalid_argument`: "a browser approval
  takes the scope once or sandbox, not always".
- A deny blocks the request only and adds no rule, so its scope must be
  `once`.

## Templates and system

| Task | Request |
| --- | --- |
| List the templates | `GET /v1/templates` |
| Pull a template | `POST /v1/templates/pull` with `{"ref": "ghcr.io/sandpit/base:1"}`. The daemon does not pull or build an official agent template (`sandpit.invalid/...`): the CLI builds it (see [Templates](templates.md#agent-templates-on-first-use)). |
| Save a sandbox as a template | `POST /v1/templates/save` with `{"sandbox": "claude-my-app", "ref": "my-template:1"}` |
| Remove a template | `DELETE /v1/templates/{id}` (an ID, a digest or a reference) |
| Daemon and host information | `GET /v1/system/info` |
| Health | `GET /v1/system/health` |
| Disk use | `GET /v1/system/df` |
| Empty the cache of the registry mirror | `DELETE /v1/system/mirror` |
| Get the defaults of new sandboxes | `GET /v1/system/settings` |
| Change the defaults of new sandboxes | `PUT /v1/system/settings` |
| Stop the daemon | `POST /v1/system/shutdown` |

`GET /v1/templates` gives `size_bytes`, the disk space of the unpacked
files of the gVisor backend, and `base_disk_bytes`, the disk space of the
base disk of the microVM backends. A template with no base disk has no
`base_disk_bytes`. A template with only a base disk has `size_bytes` 0.

`GET /v1/system/info` gives `backends` and `default_backend`:

- `backends` has one object for each backend of the daemon: `name`, `kind`
  (`microvm` or `gvisor`), `available`, `reason` (why the backend does not
  work), `limited` and `details`. The Linux daemon always lists `gvisor`
  and `libkrun`, also on a host with no `/dev/kvm`. The macOS daemon lists
  `vz`. The Windows daemon lists `openvmm`, with the kind `microvm`.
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

`GET /v1/system/df` gives `templates_bytes`, `sandboxes` (the disk use of
each sandbox) and `total_bytes`. `mirror_bytes` is the size of the cache of
the registry mirror. `total_bytes` includes it.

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
  - the name of an official template or of the base template,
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

### The registry mirror

`DELETE /v1/system/mirror` removes all data from the cache of the
registry mirror. The answer is `200` with `freed_bytes`, the bytes that
the daemon removed. When the daemon has no mirror, the answer is
`503 unavailable`.

```console
$ curl --unix-socket "$SOCK" -X DELETE http://sandpitd/v1/system/mirror
{"freed_bytes":1073741824}
```

### Daemon settings

`GET /v1/system/settings` gives the defaults of new sandboxes: `backend`,
`resources` (`cpus`, `memory_bytes` and `disk_bytes`) and `file`, the path
of the settings file. A resource that the file does not set shows the
default of the host.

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
| `ssh.signature` | The result of a signature request through the forwarded SSH agent: `sandbox`, `fingerprint`, `comment`, `purpose`, `decision` (`allowed`, `denied` or `failed`) and `scope`. It never has the data to sign or the signature. |
| `review` | The daemon applied or discarded changes of a sandbox in review mode: `sandbox`, `action` (`apply` or `discard`), `applied`, `discarded`, `refused` and `conflicts`. It never has the content of a file or a link target. |
| `oauth.browser` | What the daemon did with a URL that a program in a sandbox wanted to open in a browser on the host: `sandbox`, `decision` (`opened`, `not-opened`, `denied` or `asked`), `reason`, `host`, `path`, `login` (true for a login URL of a known provider) and `redirect_port`. `url` is there only when `decision` is `not-opened` and `login` is true, so that the desktop app can open the URL. |
| `oauth.login` | The state of an OAuth login: `id` (the operation of a login on the host), `origin` (`host` or `sandbox`), `scope`, `service`, `state` (`started`, `succeeded`, `failed` or `cancelled`), `error` and `account_email`. |
| `oauth.refresh` | The result of a token refresh on the host: `scope`, `service`, `ok` and `error`. |

The `approval.requested` and `approval.resolved` events have the `kind` of
the approval: `network`, `ssh-sign` or `browser`.

The alert kinds are `credential-misuse`, `git-hook-restored`, `git-config`,
`hard-link`, `network-folder`, `disk-limit` and `oauth-needs-login`. An
`oauth-needs-login` alert tells that the tokens of an OAuth login do not
work any more. Sign in again.

No event has a token, an authorisation code, a PKCE verifier, the state
value of a login or the content of a file. The `operation` events of a
`secret.login` do not have `login`.

- The `types` parameter selects event types (comma-separated). The
  `sandbox` parameter selects the events of one sandbox.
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

## Go SDK

The Go SDK is the package `github.com/itbm/sandpit/pkg/client`. The types
of the API are in `github.com/itbm/sandpit/pkg/api`. The SDK uses the local
socket, or the named pipe on Windows. It has helpers for long operations,
the attach WebSocket, the event stream and file copy.

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/itbm/sandpit/pkg/api"
	"github.com/itbm/sandpit/pkg/client"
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
key for each operation.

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
| Start an OAuth login | `StartSecretLogin(ctx, scope, name, api.SecretLoginRequest{Method: api.SecretLoginMethodManual})` |
| Give the code of a manual login | `SubmitOperationCode(ctx, operationID, code)` |
| Cancel a login or a template save | `CancelOperation(ctx, operationID)` |
| Save a sandbox as a template | `SaveTemplate(ctx, api.TemplateSave{...})` |
| Empty the cache of the registry mirror | `ClearMirror(ctx)`, which returns the freed bytes |
| Get or change the defaults of new sandboxes | `DaemonSettings(ctx)`, `UpdateDaemonSettings(ctx, api.DaemonSettingsUpdate{...})` |
| Stop the daemon | `ShutdownDaemon(ctx)` |

`SandboxPatch` returns a stream. Close it after use. When a read of the
stream returns an error, the patch is not complete: do not use it.

An API error is a `*client.Error` with the HTTP status, the code, the
message and the hint. A `ssh://` or `tcp://` host gives
`client.ErrRemoteHost`, because remote daemons come in phase 4. An
`npipe://` host works only on Windows. See
[Select the daemon](#select-the-daemon).

See the package documentation for all helpers:

```console
$ go doc github.com/itbm/sandpit/pkg/client
```
