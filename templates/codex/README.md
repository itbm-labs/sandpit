# Sandpit template for Codex CLI

`ghcr.io/sandpit/codex:1` adds the OpenAI Codex CLI to the
[base template](../base/README.md). The `codex` agent of Sandpit uses this
template.

```console
$ sandpit secret set openai
$ sandpit run codex
```

## Labels

| Label | Value |
| --- | --- |
| `io.sandpit.agent.name` | `codex` |
| `io.sandpit.agent.command` | `["codex","--dangerously-bypass-approvals-and-sandbox"]` |
| `io.sandpit.agent.services` | `["openai","github"]` |
| `io.sandpit.agent.rules` | `["api.openai.com:443"]` |

- Codex runs with no approval prompts and with its own sandbox off, because
  the Sandpit sandbox is the isolation boundary.
- The sandbox gets placeholders for `OPENAI_API_KEY`, `GH_TOKEN` and
  `GITHUB_TOKEN` when you have set these secrets. The real values stay on
  the host.
- The sandbox allows `api.openai.com:443` in all policy presets.
- ChatGPT sign-in (OAuth) comes in phase 3. Phase 1 uses an API key.

## Build

```console
$ docker buildx build --build-arg CODEX_VERSION=latest -t my-registry/codex:1 templates/codex
```

`CODEX_VERSION` is an npm version or dist-tag of `@openai/codex`.
`BASE_IMAGE` changes the base image.
