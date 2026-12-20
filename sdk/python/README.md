# sandpit-sdk

The Python SDK of the Sandpit daemon API. It works with Python 3.11 or
later. The import name is `sandpit`.

The models and the calls come from `api/openapi.yaml`. The SDK adds the
transports, the token, the errors and a helper for each operation. It has
a sync client and an async client (asyncio, or trio through AnyIO).

## Install

```sh
pip install sandpit-sdk
```

## Connect

```python
from sandpit import Client

with Client.from_env() as sp:
    info = sp.system_info()
    op = sp.create_sandbox({"agent": "claude", "workspace": "/home/me/project"})
    sp.wait(op.id, on_progress=lambda o: print(o.state))
```

The async client has the same helpers:

```python
from sandpit import AsyncClient

async with AsyncClient.from_env() as sp:
    op = await sp.create_sandbox({"agent": "claude", "workspace": "/home/me/project"})
    await sp.wait(op.id)
```

`Client.from_env` reads the same variables as the CLI:

| Variable | Use |
| --- | --- |
| `SANDPIT_HOST` | The daemon. Empty selects the local daemon. |
| `SANDPIT_TOKEN` | The API token (`sandpit_...`). |
| `SANDPIT_TLS_BUNDLE` | The client bundle for a `tcp://` host. |

Use `Client(host, token=..., tls_bundle=...)` to give the values in code.
A keyword argument of `Client.from_env` has priority over its variable.

A helper takes a model object of `sandpit.models`, or a mapping with its
JSON fields. It returns model objects. The client does not connect until
the first call. Close it at the end, or use it in a `with` statement.

## Hosts

| Host | Daemon |
| --- | --- |
| empty | The local daemon of this user. |
| `unix:///path/sandpitd.sock` or `/path/sandpitd.sock` | The daemon on that Unix socket. |
| `npipe:////./pipe/NAME` | The daemon on that named pipe (Windows only). |
| `tcp://host:port` | A remote daemon over mutual TLS 1.3. |
| `ssh://[user@]host[:port][/socket]` | A remote daemon over SSH. |

The SDK checks an `ssh://` host with the rules of the CLI. This version
does not have the SSH transport, so the client refuses an `ssh://` host
with a `HostError`. Use a `tcp://` host or the `sandpit` CLI for now.

For the local daemon, the SDK checks the runtime folder first. Then it
checks the process at the other end of each new connection, as the CLI
does. On Linux and macOS, the process must have the user ID of this
process, or be root. On Windows, the process on the named pipe must be
this user, with all the access of the user. The SDK sends nothing to a
process that fails the check, and raises a `ForeignDaemonError`.

## Tokens and TLS

The SDK sends the token in the `Authorization` header of each request, on
all transports. It never puts the token in a URL, a log or an error, and
the text form of a client does not show it.

A `tcp://` host needs a client bundle. Make one on the server:

```sh
sandpit system tls client create laptop --scope run -o laptop.json
```

The command writes the bundle with the mode 0600. Copy it to the client
computer over a safe channel. Then give its path in `SANDPIT_TLS_BUNDLE`
or in the `tls_bundle` argument. The SDK refuses a bundle that other
users can read, and a bundle that has expired. The bundle has a token:
the SDK uses it when you give no other token. You can also give the
certificates yourself with the `tls` argument (`sandpit.TLSOptions`).

## Streams

Some helpers send or return a tar stream or a stream of lines:

| Helper | Stream |
| --- | --- |
| `export_sandbox` | Returns the move bundle of a stopped sandbox. |
| `import_sandbox` | Sends a move bundle, and returns the operation. |
| `import_template` | Sends the output of `docker save` or an OCI layout, and returns the operation. |
| `policy_log_ocsf` | Returns the network log as OCSF records, one JSON object on each line. |
| `sandbox_patch` | Returns the patch of a sandbox in review mode. |

A returned stream is a `ByteStream` (`AsyncByteStream` for the async
client). Read it with `iter_bytes` or `read`, and close it, or use it in
a `with` statement. A body to send can be bytes, a binary file or an
iterable of bytes. The async client also takes an async iterable, and it
reads a file in a worker thread. An import does not send its stream again
when the connection breaks.

`sandbox_patch_text` reads the whole patch as text, up to 64 MiB. A JSON
answer has a limit of 64 MiB (see `max_response_bytes`).

## Calls with no helper

`Client.raw` is the client that `openapi-python-client` generated. Use it
with the functions of `sandpit._generated.api`. It uses the connections,
the token and the limits of the `Client`. `Client.request` and
`Client.stream` send a request to a path of the API.

## Web browsers

The daemon refuses the requests of web browsers. The SDK removes the
`Origin` header and the `Sec-Fetch-*` headers from each request. The
transports send each request to the daemon only: they refuse a URL with
another host.

## Errors

| Error | Meaning |
| --- | --- |
| `SandpitError` | The daemon answered with an error. Use `code` and `reason`, not the message. |
| `UnreachableError` | The SDK cannot connect to the daemon. |
| `ForeignDaemonError` | The process on the daemon socket is another user. |
| `RequestError` | The connection broke, or the answer is not valid. |
| `HostError` | The host value is not valid. |
| `TLSBundleError` | The client bundle or the TLS settings are not valid. |
| `UnsafeDirError` | Other users can change the runtime folder. |

All of them are subclasses of `SDKError`. Functions such as
`is_not_found(err)` and `is_forbidden(err)` read the code. For a failed
long operation, `wait` raises a `SandpitError` with the error of the
operation, and the operation in its `operation` attribute.

When the connection breaks, a call with an `Idempotency-Key` sends its
request again, at most three times. Each attempt has the same key, so the
daemon does the change once. The default key is a new random key; give
your own key in the `idempotency_key` argument. A call with no key, for
example `create_token` or an import, does not send its request again.

An ID or a name in a request path must not be empty, `.` or `..`: the
client raises a `ValueError` and sends nothing.

## Unknown enum values

A newer daemon can send a value that this SDK does not know, for example
a new state. The SDK keeps the value: the member has the name `UNKNOWN`
and the value of the daemon. Use `sandpit.is_known(member)` to find these
values.

## Text from a sandbox

Some text comes from a guest, for example the output of a command, a
patch or the name of a file. Do not trust it. Remove the control
characters before you show it on a terminal, for example with
`sandpit.clean_text`. The SDK removes them from the messages of its
errors.

## Development

```sh
make sdk-fake        # builds bin/sandpit-sdk-fake, a fake daemon for the tests
make sdk-generate    # writes src/sandpit/_generated from api/openapi.yaml
make sdk-check       # generates the code and runs ruff, mypy and pytest
make sdk-test        # runs pytest against the fake daemon
```

The Makefile installs the tools of `requirements-dev.txt` in
`.cache/sdk-venv`. Commit the files in `src/sandpit/_generated`.
`make sdk-check` fails when they are not up to date.
