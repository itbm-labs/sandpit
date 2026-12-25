# Sandpit template for Cursor CLI

The official template `cursor` adds Cursor CLI to the
[base template](../base/README.md) `docker`. The `cursor` agent of Sandpit uses this
template. Sandpit does not publish the image. The Sandpit binaries contain
this folder, and the first `sandpit run cursor` makes the template on your
computer. See
[Agent templates on first use](../../docs/templates.md#agent-templates-on-first-use)
and [Cursor CLI](../../docs/agents.md#cursor).

```console
$ sandpit secret set cursor
$ sandpit run cursor
```

## Labels

| Label | Value |
| --- | --- |
| `io.sandpit.agent.name` | `cursor` |
| `io.sandpit.agent.version` | The version of the agent |
| `io.sandpit.agent.command` | `["cursor-agent","--force","--trust","--approve-mcps"]` |
| `io.sandpit.agent.services` | `["cursor","github"]` |
| `io.sandpit.agent.rules` | `["api2.cursor.sh:443"]` |

- Cursor CLI runs with no approval prompts (`--force`), trusts the workspace
  folder (`--trust`) and approves the MCP servers (`--approve-mcps`),
  because the sandbox is the isolation boundary.
- The sandbox gets a placeholder for `CURSOR_API_KEY` when you have set the
  `cursor` secret, and the placeholders for `GH_TOKEN` and `GITHUB_TOKEN`
  when you have set the `github` secret. The real values stay on the host.
  Cursor CLI exchanges the API key for session tokens. The sandbox gets only
  sealed copies of them. See
  [Cursor CLI](../../docs/credentials.md#cursor-cli).
- The command `cursor-agent` is a script ([`cursor-agent`](cursor-agent)).
  On the first start, it makes `~/.cursor/cli-config.json` with
  `network.useHttp1ForAgent`, so that all requests go to `api2.cursor.sh`.
  It does not change a file that exists.
- The sandbox allows the host of the `cursor` service (`api2.cursor.sh`) on
  port 443 in all policy presets. The metrics host of Cursor is not in the
  rules.
- To get a new version,
  upgrade Sandpit: `sandpit agent update` cannot change this agent.

## Build

The first `sandpit run cursor` makes the template. To make it before that,
or again after an update of the base template:

```console
$ sandpit template build --official cursor
```

Cursor CLI is not open-source software, and the Sandpit project does not
redistribute it. The daemon downloads the release archive from
`downloads.cursor.com` and checks its SHA-256.

`CURSOR_CLI_VERSION` is the version of Cursor CLI. `CURSOR_CLI_SHA256_AMD64`
and `CURSOR_CLI_SHA256_ARM64` are the SHA-256 values of the release
archives. Each Sandpit release pins one version. The install script
`https://cursor.com/install` names the newest version. Cursor publishes no
checksums. To find the values for a new version, download the archives:

```console
$ curl -fsSL https://downloads.cursor.com/lab/VERSION/linux/x64/agent-cli-package.tar.gz | sha256sum
$ curl -fsSL https://downloads.cursor.com/lab/VERSION/linux/arm64/agent-cli-package.tar.gz | sha256sum
```

To build another version from the Dockerfile, give the three build arguments and a name of your
own:

```console
$ sandpit template build --official cursor --build-arg CURSOR_CLI_VERSION=VERSION \
    --build-arg CURSOR_CLI_SHA256_AMD64=... --build-arg CURSOR_CLI_SHA256_ARM64=... -t my-cursor:1
$ sandpit run cursor --template my-cursor:1
```

`--base` changes the base image. This build runs in a builder sandbox, and
the network policy must allow its hosts. See
[Customise an agent template](../../docs/templates.md#customise-an-agent-template).
