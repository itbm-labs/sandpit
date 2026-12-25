# Sandpit template for Grok Build

The official template `grok` adds Grok Build to the
[base template](../base/README.md) `docker`. The `grok` agent of Sandpit uses this
template. Sandpit does not publish the image. The Sandpit binaries contain
this folder, and the first `sandpit run grok` makes the template on your
computer. See
[Agent templates on first use](../../docs/templates.md#agent-templates-on-first-use)
and [Grok Build](../../docs/agents.md#grok).

```console
$ sandpit secret set xai
$ sandpit run grok
```

## Labels

| Label | Value |
| --- | --- |
| `io.sandpit.agent.name` | `grok` |
| `io.sandpit.agent.version` | The version of the agent |
| `io.sandpit.agent.command` | `["grok","--always-approve"]` |
| `io.sandpit.agent.services` | `["xai","github"]` |
| `io.sandpit.agent.rules` | `["api.x.ai:443"]` |
| `io.sandpit.agent.env` | `{"GROK_DISABLE_AUTOUPDATER":"1","GROK_TELEMETRY_ENABLED":"0","DISABLE_TELEMETRY":"1"}` |

- Grok Build runs with no approval prompts (`--always-approve`), because the
  sandbox is the isolation boundary.
- The sandbox gets a placeholder for `XAI_API_KEY` when you have set the
  `xai` secret, and the placeholders for `GH_TOKEN` and `GITHUB_TOKEN` when
  you have set the `github` secret. The real values stay on the host.
- The sandbox allows the host of the `xai` service (`api.x.ai`) on port 443
  in all policy presets. The hosts of a login with a Grok account and the
  telemetry hosts are not in the rules.
- `GROK_DISABLE_AUTOUPDATER=1` turns off the auto-updater.
  `GROK_TELEMETRY_ENABLED=0` and `DISABLE_TELEMETRY=1` turn off the
  telemetry.
- To get a new version,
  upgrade Sandpit: `sandpit agent update` cannot change this agent.

## Build

The first `sandpit run grok` makes the template. To make it before that,
or again after an update of the base template:

```console
$ sandpit template build --official grok
```

Grok Build is not open-source software, and the Sandpit project does not
redistribute it. The daemon downloads the program from `x.ai` and checks its
SHA-256.

`GROK_VERSION` is the version of Grok Build. `GROK_SHA256_AMD64` and
`GROK_SHA256_ARM64` are the SHA-256 values of the programs
`agent-host-X.Y.Z-linux-x86_64` and `agent-host-X.Y.Z-linux-aarch64`. Each
Sandpit release pins one version. xAI publishes no checksums. To find the
values for a new version, download the programs:

```console
$ curl -fsSL https://x.ai/cli/unified/agent-host-X.Y.Z-linux-x86_64 | sha256sum
$ curl -fsSL https://x.ai/cli/unified/agent-host-X.Y.Z-linux-aarch64 | sha256sum
```

To build another version from the Dockerfile, give the three build arguments and a name of your
own:

```console
$ sandpit template build --official grok --build-arg GROK_VERSION=X.Y.Z \
    --build-arg GROK_SHA256_AMD64=... --build-arg GROK_SHA256_ARM64=... -t my-grok:1
$ sandpit run grok --template my-grok:1
```

`--base` changes the base image. This build runs in a builder sandbox, and
the network policy must allow its hosts. See
[Customise an agent template](../../docs/templates.md#customise-an-agent-template).
