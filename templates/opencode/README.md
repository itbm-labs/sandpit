# Sandpit template for OpenCode

The official template `opencode` adds OpenCode to the
[base template](../base/README.md) `docker`. The `opencode` agent of Sandpit uses
this template. Sandpit does not publish the image. The Sandpit binaries
contain this folder, and the first `sandpit run opencode` makes the
template on your computer. See
[Agent templates on first use](../../docs/templates.md#agent-templates-on-first-use).

```console
$ sandpit secret set anthropic
$ sandpit run opencode
```

## Labels

| Label | Value |
| --- | --- |
| `io.sandpit.agent.name` | `opencode` |
| `io.sandpit.agent.version` | The version of the agent |
| `io.sandpit.agent.command` | `["opencode"]` |
| `io.sandpit.agent.services` | `["anthropic","openai","google","aws","openrouter","groq","mistral","xai","github"]` |
| `io.sandpit.agent.rules` | `["models.opencode.ai:443","opencode.ai:443","api.anthropic.com:443","api.openai.com:443","generativelanguage.googleapis.com:443","openrouter.ai:443","api.groq.com:443","api.mistral.ai:443","api.x.ai:443"]` |
| `io.sandpit.agent.env` | `{"OPENCODE_DISABLE_AUTOUPDATE":"1"}` |

- The managed configuration `/etc/opencode/opencode.json` allows all tools
  with no approval prompts (`"permission": "allow"`), because the sandbox
  is the isolation boundary. It also turns off the auto-updater and session
  sharing (`"share": "disabled"`). OpenCode reads this file after your own
  configuration files, so its values win.
- The sandbox gets the placeholders of the model providers that you have
  set a secret for, for example `ANTHROPIC_API_KEY` or `OPENAI_API_KEY`, and
  of `github`. For Amazon Bedrock, it gets `AWS_ACCESS_KEY_ID` and
  `AWS_SECRET_ACCESS_KEY`. See
  [Amazon Bedrock](../../docs/credentials.md#amazon-bedrock). The real
  values stay on the host.
- The sandbox allows the model catalogue of OpenCode (`models.opencode.ai`),
  `opencode.ai` and the API hosts of the model providers on port 443 in all
  policy presets.
- OpenCode Zen (`OPENCODE_API_KEY`) has no built-in service. To use it, make
  a [custom secret](../../docs/credentials.md#custom-secrets) for
  `opencode.ai`.
- To get a new version of OpenCode, use `sandpit agent update opencode`. See
  [Agent versions](../../docs/templates.md#agent-versions).

## Build

The first `sandpit run opencode` makes the template. To make it before
that, or again after an update of the base template:

```console
$ sandpit template build --official opencode
```

The daemon downloads the packages from `registry.npmjs.org` and checks
their SHA-512.

`OPENCODE_VERSION` is the npm version of `opencode-ai`. Each Sandpit release
pins one version. To build another version from the Dockerfile, give the
template a name of your own:

```console
$ sandpit template build --official opencode --build-arg OPENCODE_VERSION=1.19.6 -t my-opencode:1
$ sandpit run opencode --template my-opencode:1
```

`--base` changes the base image. This build runs in a builder sandbox, and
the network policy must allow its hosts. See
[Customise an agent template](../../docs/templates.md#customise-an-agent-template).

The build with the Dockerfile checks the configuration that OpenCode resolves
(`opencode debug config`) with no network. If a new version of OpenCode
changes the names of the configuration keys, the build stops.
