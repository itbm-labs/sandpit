# Sandpit template for Kiro CLI

The official template `kiro` adds Kiro CLI to the
[base template](../base/README.md) `docker`. The `kiro` agent of Sandpit uses this
template. Sandpit does not publish the image. The Sandpit binaries contain
this folder, and the first `sandpit run kiro` makes the template on your
computer. See
[Agent templates on first use](../../docs/templates.md#agent-templates-on-first-use).

```console
$ sandpit secret set kiro
$ sandpit run kiro
```

## Labels

| Label | Value |
| --- | --- |
| `io.sandpit.agent.name` | `kiro` |
| `io.sandpit.agent.version` | The version of the agent |
| `io.sandpit.agent.command` | `["kiro-cli","chat","--trust-all-tools"]` |
| `io.sandpit.agent.services` | `["kiro","github"]` |
| `io.sandpit.agent.rules` | `["q.us-east-1.amazonaws.com:443","q.eu-central-1.amazonaws.com:443","runtime.us-east-1.kiro.dev:443","runtime.eu-central-1.kiro.dev:443","management.us-east-1.kiro.dev:443","management.eu-central-1.kiro.dev:443"]` |
| `io.sandpit.agent.env` | `{"KIRO_DEFAULT_SETTINGS":"/etc/kiro-cli/defaults.json"}` |

- Kiro CLI runs with all tools allowed (`--trust-all-tools`), because the
  sandbox is the isolation boundary.
- The sandbox gets a placeholder for `KIRO_API_KEY` when you have set the
  `kiro` secret, and placeholders for `GH_TOKEN` and `GITHUB_TOKEN` when you
  have set the `github` secret. The real values stay on the host. A Kiro API
  key needs a Kiro Pro, Pro+, Pro Max or Power plan. See
  [Kiro CLI](../../docs/credentials.md#kiro-cli).
- The sandbox allows the hosts of the `kiro` service on port 443 in all
  policy presets. The sign-in and telemetry hosts of Kiro are not in the
  rules.
- The default settings file `/etc/kiro-cli/defaults.json` turns off the
  auto-updater and the telemetry. Your own settings in
  `~/.kiro/settings/cli.json` can override it.
- Kiro sign-in in the browser does not work in the sandbox. Use an API key.
- To get a new version of Kiro CLI, use `sandpit agent update kiro`. See
  [Agent versions](../../docs/templates.md#agent-versions).

## Build

The first `sandpit run kiro` makes the template. To make it before that,
or again after an update of the base template:

```console
$ sandpit template build --official kiro
```

The Sandpit project does not redistribute Kiro CLI. The daemon downloads
the release archive from `prod.download.cli.kiro.dev` and checks its
SHA-256.

`KIRO_CLI_VERSION` is the version of Kiro CLI. `KIRO_CLI_SHA256_AMD64` and
`KIRO_CLI_SHA256_ARM64` are the SHA-256 values of the release archives
(`kirocli-x86_64-linux.tar.gz` and `kirocli-aarch64-linux.tar.gz`). Each
Sandpit release pins one version. To find the values for a new version,
read the release manifest:

```console
$ curl -fsSL https://prod.download.cli.kiro.dev/stable/latest/manifest.json \
    | jq -r '.version, (.packages[] | select(.os == "linux" and .fileType == "tarGz" and .variant == "headless" and (.targetTriple | endswith("-linux-gnu"))) | "\(.download) \(.sha256)")'
```

To build another version from the Dockerfile, give the three build arguments
and a name of your own:

```console
$ sandpit template build --official kiro --build-arg KIRO_CLI_VERSION=X.Y.Z \
    --build-arg KIRO_CLI_SHA256_AMD64=... --build-arg KIRO_CLI_SHA256_ARM64=... -t my-kiro:1
$ sandpit run kiro --template my-kiro:1
```

`--base` changes the base image. This build runs in a builder sandbox, and
the network policy must allow its hosts. See
[Customise an agent template](../../docs/templates.md#customise-an-agent-template).
