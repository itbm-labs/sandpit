# Sandpit template for Claude Code

The official template `claude-code` adds Claude Code to the
[base template](../base/README.md) `docker`. The `claude` agent of Sandpit uses this
template. Sandpit does not publish the image. The Sandpit binaries contain
this folder, and the first `sandpit run claude` makes the template on your
computer. See
[Agent templates on first use](../../docs/templates.md#agent-templates-on-first-use).

```console
$ sandpit secret set anthropic
$ sandpit run claude
```

To use your Claude account in place of an API key, log in on the host
before the first run:

```console
$ sandpit secret login anthropic
$ sandpit run claude
```

See [OAuth logins](../../docs/credentials.md#oauth-logins).

## Labels

| Label | Value |
| --- | --- |
| `io.sandpit.agent.name` | `claude` |
| `io.sandpit.agent.version` | The version of the agent |
| `io.sandpit.agent.command` | `["claude","--dangerously-skip-permissions"]` |
| `io.sandpit.agent.services` | `["anthropic","aws","github"]` |
| `io.sandpit.agent.rules` | `["api.anthropic.com:443","claude.com:443","platform.claude.com:443","console.anthropic.com:443"]` |
| `io.sandpit.agent.env` | `{"DISABLE_AUTOUPDATER":"1","CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC":"1"}` |

- Claude Code runs with no permission prompts, because the sandbox is the
  isolation boundary.
- The sandbox gets placeholders for `ANTHROPIC_API_KEY`, `AWS_ACCESS_KEY_ID`,
  `AWS_SECRET_ACCESS_KEY`, `GH_TOKEN` and `GITHUB_TOKEN` when you have set
  these secrets. The real values stay on the host. For Amazon Bedrock, see
  [Amazon Bedrock](../../docs/credentials.md#amazon-bedrock).
- With an OAuth login, the sandbox gets placeholder tokens in
  `~/.claude/.credentials.json`. The real tokens stay on the host.
- The sandbox allows `api.anthropic.com:443` in all policy presets. It also
  allows the login and token hosts `claude.com:443`,
  `platform.claude.com:443` and `console.anthropic.com:443`, so that a
  login in the sandbox works.
- The auto-updater and non-essential network traffic are off. To get a new
  version of Claude Code, use `sandpit agent update claude`. See
  [Agent versions](../../docs/templates.md#agent-versions).

## Build

The first `sandpit run claude` makes the template. To make it before that,
or again after an update of the base template:

```console
$ sandpit template build --official claude-code
```

The daemon downloads the packages from `registry.npmjs.org` and checks
their SHA-512.

`CLAUDE_CODE_VERSION` is the npm version of `@anthropic-ai/claude-code`.
Each Sandpit release pins one version. To build another version from the
Dockerfile, give the template a name of your own:

```console
$ sandpit template build --official claude-code --build-arg CLAUDE_CODE_VERSION=2.1.332 -t my-claude-code:1
$ sandpit run claude --template my-claude-code:1
```

`--base` changes the base image. This build runs in a builder sandbox, and
the network policy must allow its hosts. See
[Customise an agent template](../../docs/templates.md#customise-an-agent-template).
