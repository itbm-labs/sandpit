# sandpit-sdk

The TypeScript SDK of the Sandpit daemon API. It works with Node.js 20.18.1
or later, and it is an ES module.

The types and the calls come from `api/openapi.yaml`. The SDK adds the
transports, the token, the errors and a helper for each operation.

## Install

This package is not on npm yet. Do not run `npm install sandpit-sdk`
before the project says that the package is there. The package `sandpit` on
npm is another project.

Build the package from the repository. You need Git, Node.js and npm:

```sh
git clone https://github.com/itbm-labs/sandpit.git
cd sandpit/sdk/typescript
npm ci
npm pack
```

`npm pack` writes the file `sandpit-sdk-VERSION.tgz`. Install that file in
your project:

```sh
npm install /path/to/sandpit-sdk-VERSION.tgz
```

## Connect

```ts
import { Sandpit } from "sandpit-sdk";

const sandpit = Sandpit.fromEnv();
const info = await sandpit.systemInfo();
const op = await sandpit.createSandbox({ agent: "claude", workspace: "/home/me/project" });
await sandpit.wait(op.id, { onProgress: (o) => console.log(o.state) });
await sandpit.close();
```

`Sandpit.fromEnv` reads the same variables as the CLI:

| Variable | Use |
| --- | --- |
| `SANDPIT_HOST` | The daemon. Empty selects the local daemon. |
| `SANDPIT_TOKEN` | The API token (`sandpit_...`). |
| `SANDPIT_TLS_BUNDLE` | The client bundle for a `tcp://` host. |
| `SANDPIT_SSH_COMMAND` | The `ssh` program for an `ssh://` host. The default is `ssh` on the `PATH`. |

Use `Sandpit.connect` to give the values in code. An option of
`Sandpit.fromEnv` has priority over its variable.

## Hosts

| Host | Daemon |
| --- | --- |
| empty | The local daemon of this user. |
| `unix:///path/sandpitd.sock` or `/path/sandpitd.sock` | The daemon on that Unix socket. |
| `npipe:////./pipe/NAME` | The daemon on that named pipe (Windows only). |
| `tcp://host:port` | A remote daemon over mutual TLS 1.3. |
| `ssh://[user@]host[:port][/socket]` | A remote daemon over SSH. |

The SDK checks an `ssh://` host with the rules of the CLI. A user or a
host that starts with `-` is not valid, because `ssh` can read it as an
option.

### SSH

For an `ssh://` host, the SDK runs the system `ssh` program, as the CLI
does:

```sh
ssh -o BatchMode=yes [-p PORT] -- [USER@]HOST sandpit system dial-stdio [--socket PATH]
```

The SDK runs the program with an argument list, not with a shell. Each
connection has its own `ssh` process, and a client runs at most 4 of them.
A request waits for a free process. The SDK stops idle connections when an
attach session or an SSH stream needs a process. An open attach session or
SSH stream keeps its process until it ends.

`BatchMode=yes` turns off the password and passphrase prompts. Load your
key into `ssh-agent`, and add the host key of the server to
`~/.ssh/known_hosts` before you connect. Use `~/.ssh/config` for the other
settings of `ssh`.

`SANDPIT_SSH_COMMAND` or the `sshCommand` option replaces the path of the
program only. It cannot add arguments.

A remote daemon needs a token for each request. Make one on the server
with `sandpit token create`, and give it in `SANDPIT_TOKEN` or in the
`token` option.

When `ssh` fails, the SDK gives an `UnreachableError`. Its `cause` is an
`SSHError` with the exit code of `ssh`, the last 64 KiB of its error output
and a `hint`, for example for a host key that `ssh` does not know or a
server with no `sandpit` command.

For the local daemon, the SDK checks the runtime folder and the owner of
the socket file. Node.js cannot read the process at the other end of a
socket, so this check is weaker than the check of the CLI. On Windows,
Node.js cannot check the owner of a named pipe.

## Tokens and TLS

The SDK sends the token in the `Authorization` header of each request, on
all transports. It never puts the token in a URL, a log or an error.

A `tcp://` host needs a client bundle. Make one on the server:

```sh
sandpit system tls client create laptop --scope run -o laptop.json
```

The command writes the bundle with the mode 0600. Copy it to the client
computer over a safe channel. Then give its path in `SANDPIT_TLS_BUNDLE`
or in the `tlsBundle` option. The SDK refuses a bundle that other users
can read, and a bundle that has expired. The bundle has a token: the SDK
uses it when you give no other token. You can also give the certificates
yourself with the `tls` option.

## Events

`events` returns an `EventStream`. Read it with `for await`:

```ts
const events = await sandpit.events({ types: ["network.decision"] });
for await (const ev of events) {
  console.log(ev.seq, ev.type, ev.sandbox);
}
```

When the connection breaks, the stream connects again after a short wait.
It sends the ID of the last event in the `Last-Event-ID` header, so it
loses no event. Set `noReconnect` to stop at the first error. When the
daemon refuses the new connection with a 4xx status, the stream throws the
error and closes. Call `close`, stop the loop, or abort the `signal` to end
the stream. `Sandpit.close` also ends each open event stream with a
`RequestError`.

To know what an agent does now, read `agent_status` of a sandbox. It is not
set when the daemon does not know the state. An `agent.state` event tells
each change:

```ts
const states = await sandpit.events({ types: ["agent.state"], sandbox: "my-box" });
for await (const ev of states) {
  if (["finished", "failed", "waiting-input", "waiting-permission"].includes(String(ev.data.state))) {
    break;
  }
}
```

The SDK refuses a line longer than 1 MiB and event data larger than 4 MiB.

`ocsfEvents` returns the same events as OCSF records. It takes `types`,
`sandbox`, `lastEventId` and `signal`, and returns a web `ReadableStream`
with one JSON object on each line:

```ts
const stream = await sandpit.ocsfEvents({ types: ["network.decision"] });
```

Skip empty lines: the daemon sends them to keep the connection open. The
`metadata.sequence` of a record is the sequence number of its event. This
stream does not connect again when the connection breaks. To continue,
call `ocsfEvents` again with `lastEventId` set to the `metadata.sequence`
of the last record. The SDK does not limit the length of a line. An
answer that is not JSON lines, for example from an older daemon, gives a
`RequestError`. Cancel the stream or abort the `signal` to end it.
`Sandpit.close` also ends it.

## Attach

`attach` connects to a command session of `createExec`:

```ts
import { DEFAULT_DETACH_KEYS } from "sandpit-sdk";

const exec = await sandpit.createExec("my-box", { cmd: ["sh"], tty: true, stdin: true });
const session = await sandpit.attach(exec.id, {
  stdin: process.stdin,
  stdout: process.stdout,
  detachKeys: DEFAULT_DETACH_KEYS,
  cols: process.stdout.columns,
  rows: process.stdout.rows,
});
const code = await session.wait();
```

`stdout` and `stderr` can be a Node.js stream, a web `WritableStream` or a
function. `stdin` can be a Node.js stream, a web `ReadableStream` or an
async iterable. When the attach ends, the SDK stops the `stdin` stream:
it destroys a Node.js stream such as `process.stdin`. To keep the stream
open, leave `stdin` unset, and copy from the stream with `write`. You can
also send input with `write`, and end it with `closeStdin`. `resize` sets
the terminal size, and `signal` sends a signal, for example `SIGINT`.

With no `detachKeys`, detach is off. `DEFAULT_DETACH_KEYS` is Ctrl-P
Ctrl-Q, as in Docker. After the detach keys or `close`, `wait` throws
`DetachedError`. The command keeps running in the
sandbox. When the connection closes before the command exits, `wait`
throws `NoExitCodeError`.

Each attach frame is at most 1 MiB.

## Logs of a sandbox

`sandboxLogs` returns the output of the agent and the log of the helper
process as a `LogStream`. Read it with `for await`:

```ts
for await (const entry of await sandpit.sandboxLogs("my-box", { tail: 100 })) {
  console.log(entry.source, entry.message);
}
```

The daemon keeps the logs after the sandbox stops, and removes them with
the sandbox. Set `source` to `"agent"` or `"helper"` to get one of the two
logs. With `follow`, the stream waits for new entries until the sandbox
stops. Call `close`, stop the loop, or abort the `signal` to end it. The
stream does not connect again when the connection breaks. A line of the
stream is at most 1 MiB.

The messages come from the sandbox. The daemon removes the control
characters from them. Do not trust the text.

## SSH streams

`dialSSH` opens an SSH connection to a sandbox. It returns a Node.js
`Duplex` stream. Give it to an SSH client library, and check the host key
of the server against the key of `sandboxSSH`. The sandbox must run. Each
WebSocket message of the stream is at most 1 MiB.

## Connections to a port

`dialPort` connects to a TCP port on the loopback address of a running
sandbox. The port needs no published port. It returns a Node.js `Duplex`
stream. `end` tells the server that no more data comes, and the stream
still gives the answer. After the `end` event of the stream, call `end`
too. A port with no server gives the reason `port_closed`.

## Files

`copyFrom` returns a tar stream of a path in a sandbox. `copyTo` sends a
tar stream into a folder of a sandbox. The SDK does not read or write tar
entries. A tar stream from a sandbox can have entries with `..`, absolute
paths or links that point out of the target folder. Refuse such entries
before you write them to the host.

## Other streams

Some helpers send or return a tar stream, a file or a stream of lines:

| Helper | Stream |
| --- | --- |
| `daemonProfile` | Returns a performance profile of the daemon (only on the local socket). |
| `exportSandbox` | Returns the move bundle of a stopped sandbox. |
| `exportTemplate` | Returns a template as an image archive. |
| `historyFiles` | Returns the files of a conversation in the history as a tar stream. |
| `historyTranscript` | Returns a conversation in the history as Markdown. |
| `importSandbox` | Sends a move bundle, and returns the operation. |
| `importTemplate` | Sends the output of `docker save` or an OCI layout, and returns the operation. |
| `addSkill` | Sends the tar stream of a skill, and returns the skill. |
| `ocsfEvents` | Returns the event stream as OCSF records, one JSON object on each line. The stream stays open. See [Events](#events). |
| `policyLogOCSF` | Returns the network log as OCSF records, one JSON object on each line. |
| `sandboxPatch` | Returns the patch of a sandbox in review or clone mode. |

A returned stream is a web `ReadableStream`. Read it to the end, or cancel
it. An import does not send its stream again when the connection breaks.

## IDs and names in a path

The SDK puts IDs and names in the request path. The URL parser removes a
path segment `.` or `..`, so the request would go to another path. The SDK
refuses an empty ID or name, `.` and `..` with a `TypeError` before it
sends the request. `fetch` uses the same rule.

## Web browsers

The daemon refuses the requests of web browsers. The fetch of undici adds
the `Sec-Fetch-Mode` header to each request, so the SDK removes the
`Origin` header and the `Sec-Fetch-*` headers. The SDK does not work in a
web browser.

## Errors

| Error | Meaning |
| --- | --- |
| `SandpitError` | The daemon answered with an error. Use `code` and `reason`, not the message. |
| `UnreachableError` | The SDK cannot connect to the daemon. |
| `RequestError` | The connection broke, or the answer is not valid. |
| `HostError` | The host value is not valid. |
| `TLSBundleError` | The client bundle is not valid. |
| `UnsafeDirError` | Other users can change the runtime folder. |
| `SSHError` | The `ssh` program failed. It is the `cause` of an `UnreachableError`. |
| `WebSocketCloseError` | An attach session or an SSH stream closed with an error code. |
| `WebSocketProtocolError` | The daemon broke the WebSocket protocol. |
| `DetachedError` | The attach session ended with the detach keys or `close`. |
| `NoExitCodeError` | The attach connection closed before the command exited. |

Helpers such as `isNotFound(err)` and `isForbidden(err)` read the code.

When the connection breaks, a call that changes state sends its request
again, at most three times. Each attempt has the same `Idempotency-Key`,
so the daemon does the change once.

## Text from a sandbox

Some text comes from a guest, for example the output of a command, a
patch or the name of a file. Do not trust it. Remove the control
characters before you show it on a terminal. The SDK removes them from
the messages of its errors.

## Development

```sh
make sdk-fake        # builds bin/sandpit-sdk-fake, a fake daemon for the tests
make sdk-check       # generates the code and runs typecheck, lint and test
npm run generate     # writes src/generated from api/openapi.yaml
npm run test:e2e     # runs the e2e tests against the daemon of SANDPIT_HOST
```

The e2e tests make one mountless sandbox from `SANDPIT_E2E_TEMPLATE` (the
default is `alpine:3.22`), and remove it at the end. They skip when
`SANDPIT_HOST` is not set. With `SANDPIT_E2E_REQUIRE=1`, a missing
`SANDPIT_HOST` is a failure.

Commit the files in `src/generated`. `make sdk-check` fails when they are
not up to date.
