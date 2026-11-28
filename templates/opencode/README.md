# Sandpit template for OpenCode

`ghcr.io/sandpit/opencode:1` adds OpenCode to the
[base template](../base/README.md). The `opencode` agent of Sandpit uses
this template.

```console
$ sandpit secret set anthropic
$ sandpit run opencode
```

## Labels

| Label | Value |
| --- | --- |
| `io.sandpit.agent.name` | `opencode` |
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
- To get a new version of OpenCode, upgrade Sandpit.

## Build

Sandpit does not publish this image. Build it from this folder:

```console
$ sandpit template build -t opencode:1 templates/opencode
```

Then start the agent with the template that you built:

```console
$ sandpit run opencode --template opencode:1
```

`OPENCODE_VERSION` is the npm version of `opencode-ai`. Each Sandpit release
pins one version. `BASE_IMAGE` changes the base image.

The build checks the configuration that OpenCode resolves
(`opencode debug config`) with no network. If a new version of OpenCode
changes the names of the configuration keys, the build stops.
