# sandpit-sdk

The Python SDK of the Sandpit daemon API. It works with Python 3.11 or
later. The name of the package is `sandpit-sdk`, and the import name is
`sandpit_sdk`.

The models and the calls come from `api/openapi.yaml`. The SDK adds the
transports, the token, the errors and a helper for each operation. It has
a sync client and an async client (asyncio, or trio through AnyIO).

## Install

This package is not on PyPI yet. Do not run `pip install sandpit-sdk`
before the project says that the package is there. The package `sandpit` on
PyPI is another project.

Install the SDK from the repository. You need Git and Python 3.11 or later:

```sh
git clone https://github.com/itbm-labs/sandpit.git
pip install ./sandpit/sdk/python
```

To make a wheel for another computer, build it in the clone:

```sh
cd sandpit/sdk/python
python -m pip install build
python -m build --wheel
```

The wheel is then in the folder `dist`.

## Connect

```python
from sandpit_sdk import Client

with Client.from_env() as sp:
    info = sp.system_info()
    op = sp.create_sandbox({"agent": "claude", "workspace": "/home/me/project"})
    sp.wait(op.id, on_progress=lambda o: print(o.state))
```

The async client has the same helpers:

```python
from sandpit_sdk import AsyncClient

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
| `SANDPIT_SSH_COMMAND` | The path of the ssh program for an `ssh://` host. The default is `ssh`. |

Use `Client(host, token=..., tls_bundle=..., ssh_command=...)` to give the
values in code.
A keyword argument of `Client.from_env` has priority over its variable.

A helper takes a model object of `sandpit_sdk.models`, or a mapping with its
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

For an `ssh://` host, each connection is a new process of the system ssh
program. The SDK runs this command, with no shell:

```sh
ssh -o BatchMode=yes [-p PORT] -- [user@]host sandpit system dial-stdio [--socket PATH]
```

The `sandpit` CLI must be on the server, in the `PATH` of an SSH session
with no terminal. ssh must log in with no prompt: use a key in the SSH
agent or in `~/.ssh/config`, and accept the host key of the server once
before. `SANDPIT_SSH_COMMAND` replaces only the path of the program, not
the arguments. A user or a host name that starts with `-` is not valid.
The SDK sends the token in the `Authorization` header, as on the other
transports, and never puts it in the command.

A client runs at most 4 ssh processes at a time, and keeps at most 2 of
them open when they are idle. A request waits at most 30 seconds for a
free connection. When ssh stops before the daemon answers, the SDK raises
an `UnreachableError` whose `__cause__` is an `SSHError`. The `SSHError`
has the exit code, the end of the stderr of ssh, and a `hint` for the
known problems, for example a host key that ssh does not know.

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
certificates yourself with the `tls` argument (`sandpit_sdk.TLSOptions`).

## Streams

Some helpers send or return a tar stream, a file or a stream of lines:

| Helper | Stream |
| --- | --- |
| `daemon_profile` | Returns a performance profile of the daemon (only on the local socket). |
| `export_sandbox` | Returns the move bundle of a stopped sandbox. |
| `export_template` | Returns a template as an image archive. |
| `history_files` | Returns the files of a conversation in the history as a tar stream. |
| `history_transcript` | Returns a conversation in the history as Markdown. |
| `import_sandbox` | Sends a move bundle, and returns the operation. |
| `import_template` | Sends the output of `docker save` or an OCI layout, and returns the operation. |
| `add_skill` | Sends the tar stream of a skill, and returns the skill. |
| `policy_log_ocsf` | Returns the network log as OCSF records, one JSON object on each line. |
| `sandbox_patch` | Returns the patch of a sandbox in review or clone mode. |

A returned stream is a `ByteStream` (`AsyncByteStream` for the async
client). Read it with `iter_bytes` or `read`, and close it, or use it in
a `with` statement. A body to send can be bytes, a binary file or an
iterable of bytes. The async client also takes an async iterable, and it
reads a file in a worker thread. An import does not send its stream again
when the connection breaks.

`sandbox_patch_text` reads the whole patch as text, up to 64 MiB. A JSON
answer has a limit of 64 MiB (see `max_response_bytes`).

## Events

`events` returns the events of the daemon as an iterator of `Event`
models. `ocsf_events` returns the same events as OCSF records (dicts).

```python
with sp.events(types=["network.decision"], sandbox="my-box") as stream:
    for event in stream:
        print(event.type, stream.last_event_id)
```

Some JSON names are also names of Python, for example `type` and `format`.
The field of the model then ends with `_`, for example `type_`. To read the
value, you can use both names. To make a model or to change the value, use
the name with `_`.

When the connection breaks, the stream connects again after a short wait
(200 ms, doubled up to 5 s). It sends the ID of the last event, so the
daemon sends the events that you did not get, if it still keeps them.
Set `reconnect=False` to stop at the first break. `on_reconnect` is
called before each new connection. Give `last_event_id` to start after a
known event. The first connection is made in the call, so an error of the
daemon, for example a missing scope, raises there.

To know what an agent does now, read `agent_status` of a sandbox. It is not
set when the daemon does not know the state. An `agent.state` event tells
each change:

```python
with sp.events(types=["agent.state"], sandbox="my-box") as stream:
    for event in stream:
        if event.data["state"] in ("finished", "failed", "waiting-input", "waiting-permission"):
            break
```

The stream has no read time limit. A line of the stream can have at most
1 MiB, an event at most 4 MiB, and an OCSF record at most 4 MiB. Close the
stream from any thread to stop a loop that waits. The events hold data
from sandboxes, for example host names: do not trust them.

## Logs of a sandbox

`sandbox_logs` returns the output of the agent and the log of the helper
process as an iterator of `SandboxLogEntry` models:

```python
with sp.sandbox_logs("my-box", tail=100) as logs:
    for entry in logs:
        print(entry.source, entry.message)
```

The daemon keeps the logs after the sandbox stops, and removes them with
the sandbox. Set `source` to `"agent"` or `"helper"` to get one of the two
logs. With `follow=True`, the stream waits for new entries until the
sandbox stops, and it has no read time limit. Close the stream from any
thread to stop a loop that waits. The stream does not connect again when
the connection breaks. A line of the stream can have at most 1 MiB.

The messages come from the sandbox. The daemon removes the control
characters from them. Do not trust the text.

## Attach

`attach` connects to a command session that `create_exec` made:

```python
import sys

import sandpit_sdk

ex = sp.create_exec("my-box", {"cmd": ["bash"], "tty": True, "stdin": True})
with sp.attach(ex.id, cols=80, rows=24) as session:
    code = session.run(stdin=sys.stdin.buffer, stdout=sys.stdout.buffer, detach_keys=sandpit_sdk.DEFAULT_DETACH_KEYS)
```

The async client runs a command and reads its output like this:

```python
import io

ex = await sp.create_exec("my-box", {"cmd": ["npm", "test"]})
async with sp.attach(ex.id) as session:
    output = io.BytesIO()
    code = await session.run(stdout=output)
```

You can also await the call: `session = await sp.attach(ex.id)`. Then close
the session with `aclose`. The other calls that open a stream or a session
work in the same way, for example `events` and `copy_from`.

`run` copies stdin and the output until the command exits, and returns
the exit code. The detach keys (Ctrl-P Ctrl-Q) end the attach and leave
the command running: `run` then raises a `DetachedError`. You can also
use `recv`, `write`, `resize`, `signal` and `close_stdin`. A frame of the
attach stream can have at most 1 MiB. The output comes from the sandbox:
do not trust it.

## SSH to a sandbox

`dial_ssh` opens a byte stream to the SSH server of a running sandbox.
Run an SSH client over it, and check the host key against
`sandbox_ssh(name).host_key`. The sync form has the socket methods that
an SSH client needs (`recv`, `send`, `sendall`, `settimeout`, `close`),
for example for `paramiko.Transport(conn)`. The async form is an AnyIO
byte stream. A message of the stream can have at most 1 MiB.

## Connect to a port of a sandbox

`dial_port` opens a byte stream to a TCP port on the loopback address of a
running sandbox. The port needs no published port. The sync form has the
methods `recv`, `send`, `sendall`, `settimeout` and `close`, and the async
form is an AnyIO byte stream. `send_eof` tells the server that no more data
comes, and the stream still gives the answer. A port with no server gives
the reason `port_closed`.

## Files

`copy_from` returns a tar stream of a path in a sandbox. `copy_to` sends
a tar stream that the guest extracts into a folder. `stat` returns the
tar header of a path, with no file data.

The stream of `copy_from` comes from the guest, so do not trust it. Write
it to the host only with `extract_tar` (`extract_tar_async` for the async
client), and set `rename` to the expected top name. The target folder must
exist:

```python
import sandpit_sdk

with sp.copy_from("my-box", "/home/agent/project/out") as stream:
    sandpit_sdk.extract_tar(stream, "/home/me/results", rename="out")
```

`extract_tar` keeps to the rules of the Go SDK:

- It refuses absolute names, names with `..` and names with a NUL byte.
- It refuses a symbolic link with an absolute target, or with a target
  that points out of the target folder.
- It refuses a hard link to anything but a regular file of the same
  stream.
- It never writes through a link: each parent must be a real folder.
- It refuses device files, FIFOs, sparse files and unknown entry types.
- It removes the setuid, setgid and sticky bits, and does not change
  owners.
- It replaces a file or a link, but never a folder with a file, or a file
  with a folder.
- It does not change the mode or the times of a folder that was there
  before the stream.
- It stops at 64 GiB of file data and at 1048576 entries (see
  `max_bytes` and `max_entries`). A tar header can have at most 1 MiB,
  and an entry can have at most 8 PAX headers and GNU long names.
- It skips PAX global headers, as the Go SDK does.

On Windows, it also refuses names that Windows cannot keep (see
`check_windows_name`). On Python 3.11.4 or later, it also checks each
entry with `tarfile.data_filter`. Give `on_refused` to skip the refused
entries and go on.

`copy_to` takes bytes, a binary file or an iterable of bytes. Make the
stream with `tarfile`, for example in a `BytesIO`. The call does not send
the stream again when the connection breaks.

## Calls with no helper

`Client.raw` is the client that `openapi-python-client` generated. Use it
with the functions of `sandpit_sdk._generated.api`. It uses the connections,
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
| `SSHError` | ssh stopped before the daemon answered (the `__cause__` of an `UnreachableError`). |
| `DetachedError` | The attach ended with the detach keys or with `close`. The command keeps running. |
| `UnsafeEntryError` | `extract_tar` refused an entry. Use `name` and `reason`. |
| `TarStreamError` | The tar stream is not valid, or it is over a limit. |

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
and the value of the daemon. Use `sandpit_sdk.is_known(member)` to find these
values.

## Text from a sandbox

Some text comes from a guest, for example the output of a command, a
patch or the name of a file. Do not trust it. Remove the control
characters before you show it on a terminal, for example with
`sandpit_sdk.clean_text`. The SDK removes them from the messages of its
errors.

## Development

```sh
make sdk-fake        # builds bin/sandpit-sdk-fake, a fake daemon for the tests
make sdk-generate    # writes src/sandpit_sdk/_generated from api/openapi.yaml
make sdk-check       # generates the code and runs ruff, mypy and pytest
make sdk-test        # runs pytest against the fake daemon
python -m pytest e2e # runs the e2e tests against the daemon of SANDPIT_HOST
```

Run the e2e tests in `sdk/python`, with the packages of
`requirements-dev.txt` and `src` in `PYTHONPATH`. The e2e tests make one
mountless sandbox from `SANDPIT_E2E_TEMPLATE` (the default is
`alpine:3.22`), and remove it at the end. They skip when `SANDPIT_HOST` is
not set. With `SANDPIT_E2E_REQUIRE=1`, a missing `SANDPIT_HOST` is a
failure. `make sdk-test` does not run them.

The Makefile installs the tools of `requirements-dev.txt` in
`.cache/sdk-venv`. Commit the files in `src/sandpit_sdk/_generated`.
`make sdk-check` fails when they are not up to date.
