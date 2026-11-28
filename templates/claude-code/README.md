# Sandpit template for Claude Code

`ghcr.io/sandpit/claude-code:1` adds Claude Code to the
[base template](../base/README.md). The `claude` agent of Sandpit uses this
template.

```console
$ sandpit secret set anthropic
$ sandpit run claude
```

## Labels

| Label | Value |
| --- | --- |
| `io.sandpit.agent.name` | `claude` |
| `io.sandpit.agent.command` | `["claude","--dangerously-skip-permissions"]` |
| `io.sandpit.agent.services` | `["anthropic","aws","github"]` |
| `io.sandpit.agent.rules` | `["api.anthropic.com:443"]` |
| `io.sandpit.agent.env` | `{"DISABLE_AUTOUPDATER":"1","CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC":"1"}` |

- Claude Code runs with no permission prompts, because the sandbox is the
  isolation boundary.
- The sandbox gets placeholders for `ANTHROPIC_API_KEY`, `AWS_ACCESS_KEY_ID`,
  `AWS_SECRET_ACCESS_KEY`, `GH_TOKEN` and `GITHUB_TOKEN` when you have set
  these secrets. The real values stay on the host. For Amazon Bedrock, see
  [Amazon Bedrock](../../docs/credentials.md#amazon-bedrock).
- The sandbox allows `api.anthropic.com:443` in all policy presets.
- The auto-updater and non-essential network traffic are off. To get a new
  version of Claude Code, pull the template again.

## Build

```console
$ docker buildx build --build-arg CLAUDE_CODE_VERSION=latest -t my-registry/claude-code:1 templates/claude-code
```

`CLAUDE_CODE_VERSION` is an npm version or dist-tag of
`@anthropic-ai/claude-code`. `BASE_IMAGE` changes the base image.
