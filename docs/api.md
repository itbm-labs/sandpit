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
`mode` (`direct` or `mountless`), `template`, `backend`, `resources`,
`mounts`, `shadows`, `worktree`, `env`, `agent_args` and `start` (default
`true`). If a sandbox for the same workspace and agent exists, the
operation returns it.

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
| Remove a secret | `DELETE /v1/secrets/{scope}/{name}` |
| List the built-in services | `GET /v1/services` |

The scope is `global` or a sandbox name. The name is a service name, for
example `anthropic`.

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
| List the connections that wait | `GET /v1/approvals` |
| Answer an approval | `POST /v1/approvals/{id}` with `{"decision": "allow", "scope": "once"}` |

`scope` is `once` (the default), `sandbox` or `always`. `sandbox` and
`always` also add an allow rule. A deny blocks the connection only and adds
no rule, so its scope must be `once`.

## Templates and system

| Task | Request |
| --- | --- |
| List the templates | `GET /v1/templates` |
| Pull a template | `POST /v1/templates/pull` with `{"ref": "ghcr.io/sandpit/base:1"}`. The daemon does not pull or build an official agent template (`sandpit.invalid/...`): the CLI builds it (see [Templates](templates.md#agent-templates-on-first-use)). |
| Remove a template | `DELETE /v1/templates/{id}` (an ID, a digest or a reference) |
| Daemon and host information | `GET /v1/system/info` |
| Health | `GET /v1/system/health` |
| Disk use | `GET /v1/system/df` |
| Published ports | `GET`, `POST` and `DELETE /v1/sandboxes/{id}/ports` (phase 2: `POST` returns 501) |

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

An API error is a `*client.Error` with the HTTP status, the code, the
message and the hint. A `ssh://` or `tcp://` host gives
`client.ErrRemoteHost`, because remote daemons come in phase 4.

See the package documentation for all helpers:

```console
$ go doc github.com/itbm/sandpit/pkg/client
```
