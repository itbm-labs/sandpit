# Local API

This page explains the REST API of the Sandpit daemon: the transport, the
access rules, the main endpoints with `curl` examples, the event stream and
the Go SDK. Editors, orchestrators, CI systems and other agents can use this
API to control sandboxes.

## Transport and access

- The API is HTTP with JSON over a Unix socket. The default socket is
  `$XDG_RUNTIME_DIR/sandpit/sandpitd.sock`, for example
  `/run/user/1000/sandpit/sandpitd.sock`.
- The socket has mode 0600. The daemon also checks the peer credentials of
  each connection. It accepts only processes of the same user, and root.
- The Go SDK and the CLI check the peer credentials of the socket too. They
  send nothing to a process of another user, for example one that made
  `/tmp/sandpit-<uid>` first. A client in another language should do the
  same check (`SO_PEERCRED` on Linux).
- The daemon ignores the host name in the URL. The examples use
  `http://sandpitd`.
- All paths start with `/v1`. A breaking change needs `/v2`.
- No guest can reach the socket. The daemon never mounts it in a sandbox,
  and the gateway has no route to it.
- The CLI, the desktop app (phase 3) and the SDKs use only this API.

Other processes of your user can use the API, as with the Docker socket.

Remote daemons over SSH or mutual TLS, and scoped tokens (`read`, `run` and
`admin`), come in phase 4.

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

### Long operations

Create, start, stop and remove of a sandbox, and a template pull, are long
operations. The daemon returns `202 Accepted` with an operation object:

```json
{"id": "<operation id>", "kind": "sandbox.create", "state": "running", "created_at": "2026-11-28T10:15:02Z"}
```

The `state` of an operation is `pending`, `running`, `succeeded` or
`failed`. Poll `GET /v1/operations/{id}`, or read the `operation` events of
the event stream. The daemon keeps a finished operation for 1 hour.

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
`mode` (`direct`, `mountless` or `clone`), `template`, `backend`,
`resources`, `mounts`, `shadows`, `worktree`, `ssh_agent`, `env`,
`agent_args` and `start` (default `true`). If a sandbox for the same
workspace and agent exists, the operation returns it.

- `agent` is `claude`, `codex`, `gemini`, `copilot`, `opencode`, `kiro` or
  `shell`.
- `backend` is `auto`, `gvisor`, `libkrun`, `vz` or `microvm`. With no
  `backend`, the daemon uses the `backend` setting. `auto` selects the
  first backend that works on the host: `libkrun`, then `vz`, then
  `gvisor`. `microvm` is `libkrun` on Linux and `vz` on macOS. `krun` is
  another name for `libkrun`. A backend that does not work on the host, or
  a backend of another operating system, gives `503 unavailable` with the
  reason. `openvmm` gives `501 not_implemented`.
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
| List sandboxes | `GET /v1/sandboxes` (filters: `workspace`, `agent`) |
| Get a sandbox | `GET /v1/sandboxes/{id}` (an ID or a name) |
| Start | `POST /v1/sandboxes/{id}/start` |
| Stop | `POST /v1/sandboxes/{id}/stop?timeout=10` |
| Remove | `DELETE /v1/sandboxes/{id}?force=true` |

```console
$ curl --unix-socket "$SOCK" -X POST http://sandpitd/v1/sandboxes/claude-my-app/stop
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
| `memory_usage_bytes` | The memory that a running sandbox uses on the host, in bytes. Only `GET /v1/sandboxes/{id}` sets it, not the list. The field is not there for a sandbox that does not run, or when the daemon cannot measure the memory. See below. |

The helper of the sandbox measures `memory_usage_bytes`. On libkrun, the
value is the resident memory (RSS) of the helper process, which holds the
memory of the guest. The vz backend gives no value, because the memory of
the guest is in a process of Virtualization.framework. On gVisor, the
helper uses one of these sources:

- The memory counter of the cgroup of the sandbox, when the sandbox has its
  own cgroup. This is the case when the daemon runs as root, or rootless
  with a systemd user scope for each sandbox.
- Else, the sum of the proportional set sizes (PSS) of the runsc sandbox
  and gofer processes. This value is lower: it does not count the kernel
  memory of the sandbox, or the page cache of the host for its files.

The value includes the page cache of the guest. The daemon waits at most
2 seconds for the helper. When the helper does not answer in time, the
field is not there.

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
| List the built-in services | `GET /v1/services` |

The scope is `global` or a sandbox name. The name is a service name, for
example `anthropic`, or the name of a custom secret.

- `GET /v1/secrets` gives the `kind` of each secret (`service` or
  `custom`), its `hosts` and its guest variables (`env`).
- `GET /v1/services` gives `available` for each service. It is `true` when
  this daemon supports the service. `phase` tells the roadmap phase that
  added the service.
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

`scope` is `once` (the default), `sandbox` or `always`:

- For `network`, `sandbox` and `always` also add an allow rule.
- For `ssh-sign`, `sandbox` allows all signatures with the key until the
  sandbox stops, and adds no rule. `always` gives `400 invalid_argument`.
- A deny blocks the request only and adds no rule, so its scope must be
  `once`.

## Templates and system

| Task | Request |
| --- | --- |
| List the templates | `GET /v1/templates` |
| Pull a template | `POST /v1/templates/pull` with `{"ref": "ghcr.io/sandpit/base:1"}`. The daemon does not pull or build an official agent template (`sandpit.invalid/...`): the CLI builds it (see [Templates](templates.md#agent-templates-on-first-use)). |
| Remove a template | `DELETE /v1/templates/{id}` (an ID, a digest or a reference) |
| Daemon and host information | `GET /v1/system/info` |
| Health | `GET /v1/system/health` |
| Disk use | `GET /v1/system/df` |

`GET /v1/templates` gives `size_bytes`, the disk space of the unpacked
files of the gVisor backend, and `base_disk_bytes`, the disk space of the
base disk of the microVM backends. A template with no base disk has no
`base_disk_bytes`. A template with only a base disk has `size_bytes` 0.

`GET /v1/system/info` gives `backends` and `default_backend`:

- `backends` has one object for each backend of the daemon: `name`, `kind`
  (`microvm` or `gvisor`), `available`, `reason` (why the backend does not
  work), `limited` and `details`. The Linux daemon always lists `gvisor`
  and `libkrun`, also on a host with no `/dev/kvm`. The macOS daemon lists
  `vz`.
- `default_backend` is the backend that a create with no `backend` gets
  now. With the setting `auto`, it is the backend that `auto` selects.

`GET /v1/system/info` also has `ssh_agent`: the SSH agent of the host that
the daemon forwards to sandboxes. It has `available`, `socket`, `source`,
`error` and `keys` (`fingerprint`, `type` and `comment` of each key). There
is no separate SSH agent endpoint.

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

The `approval.requested` and `approval.resolved` events have the `kind` of
the approval: `network` or `ssh-sign`.

The alert kinds are `credential-misuse`, `git-hook-restored`, `git-config`,
`hard-link`, `network-folder` and `disk-limit`.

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
socket, and it has helpers for long operations, the attach WebSocket, the
event stream and file copy.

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

	// An empty host means the local daemon of this user.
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
`PutCustomSecret` for custom secrets.

An API error is a `*client.Error` with the HTTP status, the code, the
message and the hint. A `ssh://` or `tcp://` host gives
`client.ErrRemoteHost`, because remote daemons come in phase 4.

See the package documentation for all helpers:

```console
$ go doc github.com/itbm/sandpit/pkg/client
```
