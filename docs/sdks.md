# SDKs for TypeScript and Python

This page tells how to use the TypeScript and Python SDKs of the Sandpit
daemon API. It tells how to install them, how to connect to a daemon and
how to run their tests. The last part tells how the maintainers publish
the packages.

The SDKs use the REST API of the daemon. See [Local API](api.md). The
README of each SDK has the full reference:

- [The TypeScript SDK](../sdk/typescript/README.md)
- [The Python SDK](../sdk/python/README.md)

For the Go SDK, see [Go SDK](api.md#go-sdk).

## The packages

| | TypeScript | Python |
| --- | --- | --- |
| Source folder | `sdk/typescript` | `sdk/python` |
| Package | `sandpit-sdk` on npm | `sandpit-sdk` on PyPI |
| Import | `import { Sandpit } from "sandpit-sdk"` | `import sandpit_sdk` |
| Runtime | Node.js 20.18.1 or later, as an ES module | Python 3.11 or later |
| Clients | `Sandpit`, with promises | `Client` (sync) and `AsyncClient` (asyncio, or trio through AnyIO) |

The types and the calls of both SDKs come from `api/openapi.yaml`. Each
SDK adds the transports, the token, the errors and a helper for each
operation.

An SDK package has the version of the Sandpit release. npm and Python
write a pre-release version in different forms:

| Git tag | npm version | Python version |
| --- | --- | --- |
| `v1.2.0` | `1.2.0` | `1.2.0` |
| `v1.2.0-rc.1` | `1.2.0-rc.1` | `1.2.0rc1` |
| `v1.2.0-beta.2` | `1.2.0-beta.2` | `1.2.0b2` |

A final release has the npm dist-tag `latest`. A pre-release has the npm
dist-tag `next`, so `npm install sandpit-sdk` does not install it. pip
installs a pre-release only with `--pre` or with the exact version.

## Install the SDKs

The packages are not on npm or PyPI yet. The jobs that publish them are
off (see [Publish the packages](#publish-the-packages)). Do not install a
package with the name `sandpit-sdk` from a registry before this page says
that it is there. The packages with the name `sandpit` on npm and PyPI are
other projects.

Install the SDKs from the repository. First get the code:

```console
$ git clone https://github.com/itbm-labs/sandpit.git
$ cd sandpit
```

To install the TypeScript package:

1. Build the package in the repository:

   ```console
   $ cd sdk/typescript
   $ npm ci
   $ npm pack
   ```

   `npm pack` writes the file `sandpit-sdk-VERSION.tgz`.

2. Install the file in your project:

   ```console
   $ npm install /path/to/sandpit-sdk-VERSION.tgz
   ```

To install the Python package, run `pip` in the root folder of the
repository:

```console
$ pip install ./sdk/python
```

The import name of the Python package is `sandpit_sdk`. The name `sandpit`
belongs to another package on PyPI, so the two packages can be in one
virtual environment.

## Connect to a daemon

The SDKs read the same variables as the CLI:

| Variable | Use |
| --- | --- |
| `SANDPIT_HOST` | The daemon. Empty selects the local daemon. |
| `SANDPIT_TOKEN` | The API token (`sandpit_...`). |
| `SANDPIT_TLS_BUNDLE` | The client bundle for a `tcp://` host. |
| `SANDPIT_SSH_COMMAND` | The path of the `ssh` program for an `ssh://` host. The default is `ssh` in `PATH`. |

`Sandpit.fromEnv()` (TypeScript) and `Client.from_env()` (Python) read
these variables. You can also give the values in code. See the README of
the SDK.

A host is one of these values:

| Host | Daemon |
| --- | --- |
| empty | The local daemon of this user. |
| `unix:///PATH` or `/PATH` | The daemon on that Unix socket. |
| `npipe:////./pipe/NAME` | The daemon on that named pipe (Windows only). |
| `tcp://HOST:PORT` | A remote daemon over mutual TLS 1.3. |
| `ssh://[USER@]HOST[:PORT][/SOCKET]` | A remote daemon over SSH. |

The TypeScript and Python SDKs do not support an `https://` or an
`http://` host (see [Connect over HTTP](remote.md#connect-over-http)). Only
the Go SDK and the CLI support them.

The SDKs do not read the saved hosts of `sandpit host add`. A host name
such as `build` is not valid. Give the URL of the host.

A remote daemon needs a token for each request. Make a token on the
server, for example with the scope `run`:

```console
$ sandpit token create laptop --scope run
```

Give the token in `SANDPIT_TOKEN`. See
[Tokens and scopes](remote.md#tokens-and-scopes). The SDKs send the token
in the `Authorization` header only. They never put it in a URL, a log or
an error.

### Connect over SSH

For an `ssh://` host, the SDK runs the system `ssh` program with this
argument list, and with no shell:

```sh
ssh -o BatchMode=yes [-p PORT] -- [USER@]HOST sandpit system dial-stdio [--socket PATH]
```

The CLI uses the same command. Before you connect, do these steps:

1. Install Sandpit on the server, and start the daemon. See
   [Prepare the server](remote.md#prepare-the-server).
2. Load your SSH key into `ssh-agent`, or set it in `~/.ssh/config`.
   `BatchMode=yes` turns off the password and passphrase prompts.
3. Connect to the server one time with `ssh`, and accept its host key.
4. Make sure that `sandpit` is in the `PATH` of an SSH session with no
   terminal.

When `ssh` fails, the SDK gives an `UnreachableError`. Its cause is an
`SSHError` with the exit code of `ssh`, the end of its error output and a
hint.

## A first program

These programs make a mountless sandbox, run a command in it, and remove
the sandbox. A mountless sandbox has no workspace folder of the host.

TypeScript:

```ts
import { Sandpit } from "sandpit-sdk";

const sp = Sandpit.fromEnv();
try {
  const op = await sp.createSandbox({ agent: "shell", name: "sdk-demo", mode: "mountless", start: true });
  await sp.wait(op.id);
  const ex = await sp.createExec("sdk-demo", { cmd: ["echo", "hello"] });
  const session = await sp.attach(ex.id, { stdout: process.stdout });
  console.log("exit code", await session.wait());
  await sp.wait((await sp.removeSandbox("sdk-demo", { force: true })).id);
} finally {
  await sp.close();
}
```

Python:

```python
import sys

import sandpit_sdk

with sandpit_sdk.Client.from_env() as sp:
    op = sp.create_sandbox({"agent": "shell", "name": "sdk-demo", "mode": "mountless", "start": True})
    sp.wait(op.id)
    ex = sp.create_exec("sdk-demo", {"cmd": ["echo", "hello"]})
    with sp.attach(ex.id) as session:
        print("exit code", session.run(stdout=sys.stdout.buffer))
    sp.wait(sp.remove_sandbox("sdk-demo", force=True).id)
```

The async client of the Python SDK has the same helpers. Use it with
`async with sandpit_sdk.AsyncClient.from_env() as sp:`.

For a larger program, see
[examples/python-sdk](../examples/python-sdk/README.md). It runs a command on
a folder in review mode, and lists the changes.

## Change, restart and watch a sandbox

These helpers do the work of `sandpit update`, `sandpit restart`,
`sandpit logs` and `sandpit template prune`:

| TypeScript | Python | Result |
| --- | --- | --- |
| `updateSandbox` | `update_sandbox` | The sandbox with the new settings. A setting that waits for the next start is in `pending`. |
| `restartSandbox` | `restart_sandbox` | The operation that stops the sandbox and starts it again. |
| `sandboxLogs` | `sandbox_logs` | A stream of log entries. The daemon keeps the logs after the sandbox stops. |
| `pruneTemplates` | `prune_templates` | The templates and the bytes that the daemon removed. |

An older daemon does not have these calls. It answers with the status 404
or 405.

## Give an agent one task

An agent can do one task with no terminal, and then end. The prompt goes to
`createExec` or `create_exec` with `agent`. The daemon selects the right
command for each agent. The exit code of the session is the exit code of
the agent.

TypeScript:

```ts
const op = await sp.createSandbox({ agent: "claude", workspace: "/home/me/src/app", start: true, start_agent: false });
const name = (await sp.wait(op.id)).sandbox!.name;
const task = await sp.createExec(name, { agent: true, prompt: "fix the failing test" });
const session = await sp.attach(task.id, { stdout: process.stdout, stderr: process.stderr });
console.log("exit code", await session.wait());
```

Python:

```python
op = sp.create_sandbox(
    {"agent": "claude", "workspace": "/home/me/src/app", "start": True, "start_agent": False}
)
name = sp.wait(op.id).sandbox.name
task = sp.create_exec(name, {"agent": True, "prompt": "fix the failing test"})
with sp.attach(task.id) as session:
    print("exit code", session.run(stdout=sys.stdout.buffer, stderr=sys.stderr.buffer))
```

- `start_agent: false` starts the sandbox with no agent session in a
  terminal. To start a stopped sandbox in this way, use
  `startSandbox(id, { startAgent: false })` or
  `start_sandbox(id, start_agent=False)`.
- With `resume: true`, the agent goes on with its last conversation. If
  there is none, the agent starts a new one, and `resumed` of the answer is
  false.
- A daemon that has these fields has `agent-run` in the `features` of
  `systemInfo` or `system_info`. A daemon of an earlier version refuses
  them.

See [Run an agent](api.md#run-an-agent) for all the fields.

## Checkpoints and forks

A checkpoint is a saved state of a sandbox. A fork is a new sandbox that
starts from the state of another one. See
[Checkpoints and forks](checkpoints.md).

These programs save a state, run a command, go back to the state, and make a
fork.

TypeScript:

```ts
await sp.wait((await sp.createCheckpoint("sdk-demo", { name: "before" })).id);
await sp.createExec("sdk-demo", { cmd: ["rm", "-rf", "/home/agent/work"], detach: true });
await sp.wait((await sp.restoreCheckpoint("sdk-demo", "before")).id);
await sp.wait((await sp.forkSandbox("sdk-demo", { name: "sdk-try", start: true })).id);
```

Python:

```python
sp.wait(sp.create_checkpoint("sdk-demo", {"name": "before"}).id)
sp.create_exec("sdk-demo", {"cmd": ["rm", "-rf", "/home/agent/work"], "detach": True})
sp.wait(sp.restore_checkpoint("sdk-demo", "before").id)
sp.wait(sp.fork_sandbox("sdk-demo", {"name": "sdk-try", "start": True}).id)
```

## Tasks and branches

A task runs one prompt in more than one sandbox. See
[Parallel agents and pull requests](parallel-agents.md).

These programs start a task with two agents, wait for the end, and make a
branch from the first attempt whose check passed.

TypeScript:

```ts
let task = await sp.createTask({
  prompt: "Fix the login test",
  agents: ["claude", "codex"],
  check: "npm test",
  sandbox: { agent: "claude", workspace: "/home/me/src/my-app", mode: "clone" },
});
while (task.active) {
  await new Promise((done) => setTimeout(done, 5000));
  task = await sp.getTask(task.id);
}
const best = task.attempts.find((a) => a.check?.passed);
if (best) {
  console.log((await sp.pickTaskAttempt(task.id, best.number)).branch);
}
```

Python:

```python
task = sp.create_task(
    {
        "prompt": "Fix the login test",
        "agents": ["claude", "codex"],
        "check": "npm test",
        "sandbox": {"agent": "claude", "workspace": "/home/me/src/my-app", "mode": "clone"},
    }
)
while task.active:
    time.sleep(5)
    task = sp.get_task(task.id)
best = next((a for a in task.attempts if a.check and a.check.passed), None)
if best:
    print(sp.pick_task_attempt(task.id, best.number).branch)
```

`createBranch` and `create_branch` make a branch from the work of any
sandbox. No call pushes a branch to a remote repository.

## Text and files from a sandbox

Some data comes from the guest, for example the output of a command, the
events or the logs of a sandbox, a patch or a tar stream. Do not trust this data.

- Remove the control characters from guest text before you show it on a
  terminal. The Python SDK has `sandpit_sdk.clean_text` for this.
- Write a tar stream of `copyFrom` or `copy_from` to the host only after
  you check each entry. The Python SDK has `sandpit_sdk.extract_tar`, which
  refuses unsafe entries. The TypeScript SDK does not read tar entries:
  refuse entries with `..`, absolute paths and links that point out of
  the target folder.

The SDKs remove the control characters from the messages of their errors.

## Differences between the platforms

| Platform | Local daemon | Check of the daemon process |
| --- | --- | --- |
| Linux and macOS | A Unix socket in the runtime folder | The Python SDK checks the user ID of the process at the other end of the socket, as the CLI does. Node.js cannot read this process, so the TypeScript SDK checks only the runtime folder and the owner of the socket file. |
| Windows | A named pipe | The Python SDK checks the user of the process on the pipe. Node.js cannot check the owner of a named pipe. |

The CI jobs test the SDKs against a real daemon on Linux only. On macOS,
CI runs the unit tests of the SDKs. On Windows, CI runs the type checks
and the linters, and shows the result of the unit tests.

## Test the SDKs

The unit tests of the SDKs use a fake daemon (`test/sdkfake`). Run them
in the root folder of the repository:

```console
$ make sdk-test
```

`make sdk-check` also checks the generated code and the versions, and
runs the linters and the type checks:

```console
$ make sdk-check
```

You need Go, npm and Python 3. The Makefile installs the Python tools of
`sdk/python/requirements-dev.txt` in `.cache/sdk-venv`.

### End-to-end tests

The end-to-end tests of the SDKs run against a real daemon. Each test
makes one mountless sandbox, runs commands in it, copies a file to it and
back, and opens an SSH stream to it. Then the test removes the sandbox.

The Go end-to-end suite runs them (`test/e2e/sdk_test.go`):

| Test | Daemon |
| --- | --- |
| `TestSDKTypeScript` | The local socket of a gVisor test daemon. |
| `TestSDKPython` | The local socket of a gVisor test daemon. |
| `TestSDKTypeScriptSSH` | An `ssh://` host and a token with the scope `run`. |
| `TestSDKPythonSSH` | An `ssh://` host and a token with the scope `run`. |

To run them:

1. Run `make sdk-check` one time. It makes `sdk/typescript/node_modules`
   and `.cache/sdk-venv`, and the tests use them.
2. Run the tests:

   ```console
   $ SANDPIT_E2E_SSHD=/usr/sbin/sshd make e2e E2E_FLAGS='-v -count=1 -run "^TestSDK"'
   ```

The tests over SSH need the OpenSSH server and client. Without
`SANDPIT_E2E_SSHD`, they skip. See
[End-to-end tests](dev/testing.md#end-to-end-tests) for the other
variables of the suite.

The SDK tests read these variables:

| Variable | Use |
| --- | --- |
| `SANDPIT_E2E_NPM` | The `npm` program. The default is `npm` in `PATH`. |
| `SANDPIT_E2E_SDK_PYTHON` | A Python program with the packages of `sdk/python/requirements-dev.txt`. The default is the Python program of `.cache/sdk-venv`. |

The tests install the packages again in a temporary folder in these
cases:

- `sdk/typescript/node_modules` is older than `package-lock.json`.
- `.cache/sdk-venv` is older than `requirements-dev.txt` or
  `pyproject.toml` of `sdk/python`.

This needs the network. With no `npm` or no Python, the tests skip. With
`SANDPIT_E2E_REQUIRE=1`, they fail.

After `make sdk-check`, you can also run the end-to-end tests of one SDK
against a daemon of your choice. They use `SANDPIT_HOST` and
`SANDPIT_TOKEN`:

```console
$ cd sdk/typescript
$ SANDPIT_HOST=ssh://me@build.example.com npm run test:e2e
```

```console
$ cd sdk/python
$ SANDPIT_HOST=ssh://me@build.example.com ../../.cache/sdk-venv/bin/python -m pytest e2e
```

These tests make and remove a sandbox on that daemon. They skip when
`SANDPIT_HOST` is not set. `SANDPIT_E2E_TEMPLATE` selects the template of
the sandbox. The default is `alpine:3.22`.

### Tests in CI

The CI workflow (`.github/workflows/ci.yml`) has three SDK jobs:

| Job | What it does |
| --- | --- |
| `sdk` | Runs `make sdk-check` and the end-to-end tests of the SDKs on Linux, over the local socket and over SSH. |
| `sdk-macos` | Runs `make sdk-check` on macOS. |
| `sdk-windows` | Runs the type check and the linter of the TypeScript SDK, and ruff and mypy for the Python SDK. It shows the result of the unit tests, but they do not fail the job. |

These jobs run for each push to `main` and each pull request. The other
end-to-end jobs do not run the SDK tests.

## Publish the packages

The release workflow (`.github/workflows/release.yml`) has three SDK
jobs:

| Job | What it does |
| --- | --- |
| `sdk-build` | Runs `make sdk-check`. Then it writes the version of the tag into the SDK files with `scripts/sdk-version.sh`. Then it builds the npm package, the Python wheel and the Python source archive. |
| `sdk-npm` | Publishes the npm package with a provenance statement, after the GitHub release. |
| `sdk-pypi` | Publishes the Python packages, after the GitHub release. |

The jobs use trusted publishing. GitHub gives each publish job a
short-lived OIDC token, and npm and PyPI accept it in place of an API
token. The repository has no npm or PyPI token. A tag that is not a
valid SDK version, for example a tag with a `+` part, stops `sdk-build`.

The SDK jobs are off. To turn them on, a maintainer does these steps one
time:

1. On GitHub, make the environments `npm` and `pypi` in the settings of
   the repository. You can add protection rules to them, for example
   required reviewers.
2. On npmjs.com, add a trusted publisher to the package `sandpit-sdk`.
   Give the repository, the workflow `release.yml` and the environment
   `npm`.
3. On PyPI, add a trusted publisher for the project `sandpit-sdk`. Give
   the repository, the workflow `release.yml` and the environment `pypi`.
   Before the first upload, use a pending publisher.
4. Change the texts that say that the packages are not published. They
   are in this page, in the README of each SDK and in some other pages.
   npm and PyPI show the README of an SDK on the page of the package. This
   command lists the texts. `X.Y.Z` is the version of the next tag:

   ```console
   $ sh scripts/release-check.sh --sdk X.Y.Z
   ```

5. Merge this change into `main`.
6. Set the repository variable `SANDPIT_RELEASE_SDK` to `true`. The release
   workflow then stops when one of these texts is still there.

npmjs.com can add a trusted publisher only to a package that exists. If
the package does not exist, do step 4 first. Then publish the version of the
source by hand, and add the trusted publisher. npm 11 refuses a pre-release,
such as `0.1.0-dev`, with no `--tag`:

```console
$ cd sdk/typescript
$ npm ci --ignore-scripts
$ npm login
$ npm publish --access public --tag next
```

The next tag `vX.Y.Z` publishes the SDK packages with the version
`X.Y.Z`.
