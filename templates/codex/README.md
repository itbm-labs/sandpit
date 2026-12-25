# Sandpit template for Codex CLI

The official template `codex` adds the OpenAI Codex CLI to the
[base template](../base/README.md) `docker`. The `codex` agent of Sandpit uses this
template. Sandpit does not publish the image. The Sandpit binaries contain
this folder, and the first `sandpit run codex` makes the template on your
computer. See
[Agent templates on first use](../../docs/templates.md#agent-templates-on-first-use).

```console
$ sandpit secret set openai
$ sandpit run codex
```

To use your ChatGPT account in place of an API key, log in on the host
before the first run:

```console
$ sandpit secret login openai
$ sandpit run codex
```

See [OAuth logins](../../docs/credentials.md#oauth-logins).

## Labels

| Label | Value |
| --- | --- |
| `io.sandpit.agent.name` | `codex` |
| `io.sandpit.agent.version` | The version of the agent |
| `io.sandpit.agent.command` | `["codex","--dangerously-bypass-approvals-and-sandbox"]` |
| `io.sandpit.agent.services` | `["openai","github"]` |
| `io.sandpit.agent.rules` | `["api.openai.com:443","auth.openai.com:443","chatgpt.com:443"]` |

- Codex runs with no approval prompts and with its own sandbox off, because
  the Sandpit sandbox is the isolation boundary.
- The sandbox gets placeholders for `OPENAI_API_KEY`, `GH_TOKEN` and
  `GITHUB_TOKEN` when you have set these secrets. The real values stay on
  the host.
- With an OAuth login, the sandbox gets placeholder tokens in
  `~/.codex/auth.json`. The real tokens stay on the host.
- The sandbox allows `api.openai.com:443`, `auth.openai.com:443` and
  `chatgpt.com:443` in all policy presets. Codex sends its requests to
  `chatgpt.com` with a ChatGPT login.
- The system configuration file `/etc/codex/config.toml` turns off the
  refresh of the model list with an API key. Codex asks `chatgpt.com` for
  this list, and Sandpit sends the API key only to `api.openai.com`. Codex
  uses the model list of its version. To use a newer model, give its name:
  `sandpit run codex -- --model NAME`. The setting has no effect on a
  ChatGPT login. A value in `~/.codex/config.toml` replaces it.
- The same file turns off the usage data of Codex (`[analytics]`, `enabled =
  false`).

## Build

The first `sandpit run codex` makes the template. To make it before that,
or again after an update of the base template:

```console
$ sandpit template build --official codex
```

The daemon downloads the packages from `registry.npmjs.org` and checks
their SHA-512.

`CODEX_VERSION` is the npm version of `@openai/codex`. Each Sandpit release
pins one version. To build another version from the Dockerfile, give the
template a name of your own:

```console
$ sandpit template build --official codex --build-arg CODEX_VERSION=0.172.0 -t my-codex:1
$ sandpit run codex --template my-codex:1
```

`--base` changes the base image. This build runs in a builder sandbox, and
the network policy must allow its hosts. See
[Customise an agent template](../../docs/templates.md#customise-an-agent-template).
