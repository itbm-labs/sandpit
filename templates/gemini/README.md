# Sandpit template for Gemini CLI

`ghcr.io/sandpit/gemini:1` adds Gemini CLI to the
[base template](../base/README.md). The `gemini` agent of Sandpit uses this
template.

```console
$ sandpit secret set google
$ sandpit run gemini
```

## Labels

| Label | Value |
| --- | --- |
| `io.sandpit.agent.name` | `gemini` |
| `io.sandpit.agent.command` | `["gemini","--yolo"]` |
| `io.sandpit.agent.services` | `["google","github"]` |
| `io.sandpit.agent.rules` | `["generativelanguage.googleapis.com:443"]` |

- Gemini CLI runs in YOLO mode (no approval prompts), because the sandbox is
  the isolation boundary.
- The sandbox gets placeholders for `GEMINI_API_KEY`, `GOOGLE_API_KEY`,
  `GH_TOKEN` and `GITHUB_TOKEN` when you have set these secrets. The real
  values stay on the host.
- The sandbox allows `generativelanguage.googleapis.com:443` in all policy
  presets.
- The system settings file `/etc/gemini-cli/settings.json` turns off the
  auto-updater and the usage statistics.
- Google sign-in (OAuth) comes in phase 3. Phase 1 uses an API key.

## Build

```console
$ docker buildx build --build-arg GEMINI_CLI_VERSION=latest -t my-registry/gemini:1 templates/gemini
```

`GEMINI_CLI_VERSION` is an npm version or dist-tag of `@google/gemini-cli`.
`BASE_IMAGE` changes the base image.
