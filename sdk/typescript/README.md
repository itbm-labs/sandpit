# sandpit-sdk

The TypeScript SDK of the Sandpit daemon API. It works with Node.js 20.18.1
or later, and it is an ES module.

The types and the calls come from `api/openapi.yaml`. The SDK adds the
transports, the token, the errors and a helper for each operation.

## Install

```sh
npm install sandpit-sdk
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

The SDK checks an `ssh://` host with the rules of the CLI. This version
does not have the SSH transport, so `Sandpit.connect` refuses an `ssh://`
host. Use a `tcp://` host or the `sandpit` CLI for now.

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

## Streams

Some helpers send or return a tar stream or a stream of lines:

| Helper | Stream |
| --- | --- |
| `exportSandbox` | Returns the move bundle of a stopped sandbox. |
| `importSandbox` | Sends a move bundle, and returns the operation. |
| `importTemplate` | Sends the output of `docker save` or an OCI layout, and returns the operation. |
| `policyLogOCSF` | Returns the network log as OCSF records, one JSON object on each line. |
| `sandboxPatch` | Returns the patch of a sandbox in review mode. |

A returned stream is a web `ReadableStream`. Read it to the end, or cancel
it. An import does not send its stream again when the connection breaks.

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
```

Commit the files in `src/generated`. `make sdk-check` fails when they are
not up to date.
