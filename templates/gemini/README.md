# Sandpit template for Gemini CLI

The official template `gemini` adds Gemini CLI to the
[base template](../base/README.md). The `gemini` agent of Sandpit uses this
template. Sandpit does not publish the image. The Sandpit binaries contain
this folder, and the first `sandpit run gemini` builds the template on your
computer. See
[Agent templates on first use](../../docs/templates.md#agent-templates-on-first-use).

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
  auto-updater, the usage statistics and folder trust. Folder trust is off,
  so that Gemini CLI trusts the workspace and keeps YOLO mode.
- Google sign-in (OAuth) comes in phase 3. Until then, the template uses
  an API key.

## Build

The first `sandpit run gemini` builds the template. To build it before that,
or again after an update of the base template:

```console
$ sandpit template build --official gemini
```

The network policy must allow `registry.npmjs.org:443` and Docker Hub. See
[Network hosts of the build](../../docs/templates.md#network-hosts-of-the-build).

`GEMINI_CLI_VERSION` is the npm version of `@google/gemini-cli`. Each
Sandpit release pins one version. To build another version, give the
template a name of your own:

```console
$ sandpit template build --official gemini --build-arg GEMINI_CLI_VERSION=0.71.1 -t my-gemini:1
$ sandpit run gemini --template my-gemini:1
```

`--base` changes the base image.
