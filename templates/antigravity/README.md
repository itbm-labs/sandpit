# Sandpit template for the Antigravity CLI

The official template `antigravity` adds the Antigravity CLI to the
[base template](../base/README.md) `docker`. The `antigravity` agent of Sandpit uses
this template. Sandpit does not publish the image. The Sandpit binaries
contain this folder, and the first `sandpit run antigravity` makes the template on your
computer. See
[Agent templates on first use](../../docs/templates.md#agent-templates-on-first-use)
and [Antigravity CLI](../../docs/agents.md#antigravity).

```console
$ sandpit run antigravity
```

## Labels

| Label | Value |
| --- | --- |
| `io.sandpit.agent.name` | `antigravity` |
| `io.sandpit.agent.version` | The version of the agent |
| `io.sandpit.agent.command` | `["agy","--dangerously-skip-permissions"]` |
| `io.sandpit.agent.services` | `["google","github"]` |
| `io.sandpit.agent.rules` | `["generativelanguage.googleapis.com:443","oauth2.googleapis.com:443","cloudcode-pa.googleapis.com:443","daily-cloudcode-pa.googleapis.com:443"]` |
| `io.sandpit.agent.env` | `{"AGY_CLI_DISABLE_AUTO_UPDATE":"1"}` |

- The Antigravity CLI runs with no permission prompts
  (`--dangerously-skip-permissions`), because the sandbox is the isolation
  boundary.
- The command `agy` is a script ([`agy`](agy)). It trusts the workspace
  folder. When the sandbox has `GEMINI_API_KEY`, it selects the API key as
  the login.
- The sandbox gets placeholders for `GEMINI_API_KEY` and `GOOGLE_API_KEY`
  when you have set an API key as the `google` secret, and the placeholders
  for `GH_TOKEN` and `GITHUB_TOKEN` when you have set the `github` secret.
  The real values stay on the host.
- A login with a Google account stays in the sandbox. The CLI does not use
  an OAuth login of the `google` service on the host. See
  [Antigravity CLI](../../docs/agents.md#antigravity).
- The sandbox allows the API host of an API key, and the token host and the
  API hosts of a login with a Google account, on port 443 in all policy
  presets. The telemetry host is not in the rules.
- `AGY_CLI_DISABLE_AUTO_UPDATE=1` turns off the auto-updater. To get a new version,
  use `sandpit agent update antigravity`. See
  [Agent versions](../../docs/templates.md#agent-versions).

## Build

The first `sandpit run antigravity` makes the template. To make it before that,
or again after an update of the base template:

```console
$ sandpit template build --official antigravity
```

The Antigravity CLI is not open-source software, and the Sandpit project
does not redistribute it. The daemon downloads the release archive from
`storage.googleapis.com` and checks its SHA-512.

`ANTIGRAVITY_CLI_VERSION` is the version of the CLI, and
`ANTIGRAVITY_CLI_BUILD` is the number of its build.
`ANTIGRAVITY_CLI_SHA512_AMD64` and `ANTIGRAVITY_CLI_SHA512_ARM64` are the
SHA-512 values of the release archives. Each Sandpit release pins one
version. To find the values for a new version, read the release manifests:

```console
$ curl -fsSL https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/linux_amd64.json
$ curl -fsSL https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/linux_arm64.json
```

The field `url` has the version and the build number, `VERSION-BUILD`. To build another version from the Dockerfile, give the four build arguments and a name of your own:

```console
$ sandpit template build --official antigravity --build-arg ANTIGRAVITY_CLI_VERSION=X.Y.Z \
    --build-arg ANTIGRAVITY_CLI_BUILD=... --build-arg ANTIGRAVITY_CLI_SHA512_AMD64=... \
    --build-arg ANTIGRAVITY_CLI_SHA512_ARM64=... -t my-antigravity:1
$ sandpit run antigravity --template my-antigravity:1
```

`--base` changes the base image. This build runs in a builder sandbox, and
the network policy must allow its hosts. See
[Customise an agent template](../../docs/templates.md#customise-an-agent-template).
