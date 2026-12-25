# Sandpit template for Factory Droid

The official template `droid` adds Factory Droid to the
[base template](../base/README.md) `docker`. The `droid` agent of Sandpit uses this
template. Sandpit does not publish the image. The Sandpit binaries contain
this folder, and the first `sandpit run droid` makes the template on your
computer. See
[Agent templates on first use](../../docs/templates.md#agent-templates-on-first-use)
and [Factory Droid](../../docs/agents.md#droid).

```console
$ sandpit secret set factory
$ sandpit run droid
```

The command `droid` is a short script of this folder. On the first start,
it makes `~/.factory/settings.json` with all folders trusted. Droid then does
not ask if it can trust the workspace. The script never changes a settings
file that exists.

## Labels

| Label | Value |
| --- | --- |
| `io.sandpit.agent.name` | `droid` |
| `io.sandpit.agent.version` | The version of the agent |
| `io.sandpit.agent.command` | `["droid","--auto","high"]` |
| `io.sandpit.agent.services` | `["factory","github"]` |
| `io.sandpit.agent.rules` | `["api.factory.ai:443"]` |
| `io.sandpit.agent.env` | `{"FACTORY_DROID_AUTO_UPDATE_ENABLED":"false"}` |

- `--auto high` is the highest autonomy level of the terminal mode of Droid.
  The sandbox is the isolation boundary.
- The sandbox gets a placeholder for `FACTORY_API_KEY` when you have set the
  `factory` secret, and the placeholders for `GH_TOKEN` and `GITHUB_TOKEN`
  when you have set the `github` secret. The real values stay on the host.
- The sandbox allows the host of the `factory` service (`api.factory.ai`) on
  port 443 in all policy presets. The telemetry host of Factory is not in
  the rules.
- `FACTORY_DROID_AUTO_UPDATE_ENABLED=false` turns off the auto-updater. To get a new version,
  use `sandpit agent update droid`. See
  [Agent versions](../../docs/templates.md#agent-versions).

## Build

The first `sandpit run droid` makes the template. To make it before that,
or again after an update of the base template:

```console
$ sandpit template build --official droid
```

Droid is not open-source software, and the Sandpit project does not
redistribute it. The daemon downloads the npm package of Factory for the
architecture, `@factory/cli-linux-x64` or `@factory/cli-linux-arm64`, and
checks its SHA-512.

`DROID_VERSION` is the version of Droid. `DROID_INTEGRITY_AMD64` and
`DROID_INTEGRITY_ARM64` are the integrity values of the two packages. Each
Sandpit release pins one version. To find the values for a new version, ask
the npm registry:

```console
$ npm view @factory/cli-linux-x64@X.Y.Z dist.integrity
$ npm view @factory/cli-linux-arm64@X.Y.Z dist.integrity
```

To build another version from the Dockerfile, give the three build arguments and a name of your
own:

```console
$ sandpit template build --official droid --build-arg DROID_VERSION=X.Y.Z \
    --build-arg DROID_INTEGRITY_AMD64=sha512-... --build-arg DROID_INTEGRITY_ARM64=sha512-... \
    -t my-droid:1
$ sandpit run droid --template my-droid:1
```

`--base` changes the base image. This build runs in a builder sandbox, and
the network policy must allow its hosts. See
[Customise an agent template](../../docs/templates.md#customise-an-agent-template).
