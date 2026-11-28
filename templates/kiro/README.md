# Sandpit template for Kiro CLI

`ghcr.io/sandpit/kiro:1` adds Kiro CLI to the
[base template](../base/README.md). The `kiro` agent of Sandpit uses this
template.

```console
$ sandpit secret set kiro
$ sandpit run kiro
```

## Labels

| Label | Value |
| --- | --- |
| `io.sandpit.agent.name` | `kiro` |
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
- To get a new version of Kiro CLI, upgrade Sandpit.

## Build

Sandpit does not publish this image, and the Sandpit project does not
redistribute Kiro CLI. The build downloads the release archive from
`prod.download.cli.kiro.dev` and checks its SHA-256. Build it from this
folder:

```console
$ sandpit template build -t kiro:1 templates/kiro
```

Then start the agent with the template that you built:

```console
$ sandpit run kiro --template kiro:1
```

The network policy of the builder sandbox must allow
`prod.download.cli.kiro.dev:443`.

`KIRO_CLI_VERSION` is the version of Kiro CLI. `KIRO_CLI_SHA256_AMD64` and
`KIRO_CLI_SHA256_ARM64` are the SHA-256 values of the release archives
(`kirocli-x86_64-linux.tar.gz` and `kirocli-aarch64-linux.tar.gz`). Each
Sandpit release pins one version. To find the values for a new version,
read the release manifest:

```console
$ curl -fsSL https://prod.download.cli.kiro.dev/stable/latest/manifest.json \
    | jq -r '.version, (.packages[] | select(.os == "linux" and .fileType == "tarGz" and .variant == "headless" and (.targetTriple | endswith("-linux-gnu"))) | "\(.download) \(.sha256)")'
```

`BASE_IMAGE` changes the base image.
