# Sandpit template for Goose

The official template `goose` adds Goose to the
[base template](../base/README.md) `docker`. The `goose` agent of Sandpit uses this
template. Sandpit does not publish the image. The Sandpit binaries contain
this folder, and the first `sandpit run goose` makes the template on your
computer. See
[Agent templates on first use](../../docs/templates.md#agent-templates-on-first-use)
and [Goose](../../docs/agents.md#goose).

```console
$ sandpit secret set openai
$ sandpit run goose
```

## Labels

| Label | Value |
| --- | --- |
| `io.sandpit.agent.name` | `goose` |
| `io.sandpit.agent.version` | The version of the agent |
| `io.sandpit.agent.command` | `["goose","session"]` |
| `io.sandpit.agent.services` | `["anthropic","openai","google","aws","openrouter","groq","mistral","xai","github"]` |
| `io.sandpit.agent.rules` | `["api.anthropic.com:443","api.openai.com:443","generativelanguage.googleapis.com:443","openrouter.ai:443","api.groq.com:443","api.mistral.ai:443","api.x.ai:443"]` |
| `io.sandpit.agent.env` | `{"GOOSE_MODE":"auto","GOOSE_DISABLE_KEYRING":"1","GOOSE_TELEMETRY_OFF":"1"}` |

- `GOOSE_MODE=auto` lets Goose run all tools with no approval prompts,
  because the sandbox is the isolation boundary.
- The sandbox gets the placeholders of the model providers that you have set
  a secret for, for example `ANTHROPIC_API_KEY` or `OPENAI_API_KEY`, and of
  `github`. The real values stay on the host.
- The command `goose` is a script ([`goose`](goose)). It selects the first
  model provider that has an API key, unless you select one. When Goose has
  no model, `goose session` starts the setup of Goose.
- The script also gives Goose the file `~/.config/goose/sandpit.json`, in
  which Sandpit writes the MCP gateway entry. Your own
  `~/.config/goose/config.yaml` does not change.
- The sandbox allows the API hosts of the model providers on port 443 in all
  policy presets.
- `GOOSE_TELEMETRY_OFF=1` turns off the telemetry. `GOOSE_DISABLE_KEYRING=1`
  tells Goose to keep its secrets in a file, because the sandbox has no
  keyring.
- To get a new version,
  use `sandpit agent update goose`. See
  [Agent versions](../../docs/templates.md#agent-versions).

## Build

The first `sandpit run goose` makes the template. To make it before that,
or again after an update of the base template:

```console
$ sandpit template build --official goose
```

The Sandpit project does not redistribute Goose. The daemon downloads the npm
package of the Goose project for the architecture,
`@aaif/goose-binary-linux-x64` or `@aaif/goose-binary-linux-arm64`, and
checks its SHA-512.

`GOOSE_VERSION` is the version of Goose. `GOOSE_INTEGRITY_AMD64` and
`GOOSE_INTEGRITY_ARM64` are the integrity values of the two packages. Each
Sandpit release pins one version. To find the values for a new version, ask
the npm registry:

```console
$ npm view @aaif/goose-binary-linux-x64@X.Y.Z dist.integrity
$ npm view @aaif/goose-binary-linux-arm64@X.Y.Z dist.integrity
```

To build another version from the Dockerfile, give the three build arguments and a name of your
own:

```console
$ sandpit template build --official goose --build-arg GOOSE_VERSION=X.Y.Z \
    --build-arg GOOSE_INTEGRITY_AMD64=sha512-... --build-arg GOOSE_INTEGRITY_ARM64=sha512-... \
    -t my-goose:1
$ sandpit run goose --template my-goose:1
```

`--base` changes the base image. This build runs in a builder sandbox, and
the network policy must allow its hosts. See
[Customise an agent template](../../docs/templates.md#customise-an-agent-template).
