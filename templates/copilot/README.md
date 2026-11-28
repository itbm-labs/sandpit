# Sandpit template for GitHub Copilot CLI

`ghcr.io/sandpit/copilot:1` adds GitHub Copilot CLI to the
[base template](../base/README.md). The `copilot` agent of Sandpit uses this
template.

```console
$ sandpit secret set copilot
$ sandpit run copilot
```

## Labels

| Label | Value |
| --- | --- |
| `io.sandpit.agent.name` | `copilot` |
| `io.sandpit.agent.command` | `["copilot","--yolo","--no-auto-update","--disable-client-telemetry"]` |
| `io.sandpit.agent.services` | `["github","copilot"]` |
| `io.sandpit.agent.rules` | `["api.github.com:443","**.githubcopilot.com:443","copilot-proxy.githubusercontent.com:443"]` |
| `io.sandpit.agent.env` | `{"COPILOT_ALLOW_ALL":"true","COPILOT_AUTO_UPDATE":"false","COPILOT_TELEMETRY_DISABLED":"true"}` |

- Copilot CLI runs with all tools, paths and URLs allowed (`--yolo`),
  because the sandbox is the isolation boundary. `COPILOT_ALLOW_ALL=true`
  also trusts the working folder, so the folder-trust prompt does not
  appear. Copilot CLI then loads the skills, plugins, MCP servers and hooks
  of the workspace.
- The sandbox gets a placeholder for `COPILOT_GITHUB_TOKEN` when you have set
  the `copilot` secret, and placeholders for `GH_TOKEN` and `GITHUB_TOKEN`
  when you have set the `github` secret. The real values stay on the host.
  Copilot CLI reads `COPILOT_GITHUB_TOKEN` first.
- The `copilot` secret must be a fine-grained personal access token with
  the "Copilot Requests" permission, or an OAuth token (`gho_`). Copilot
  CLI refuses a classic token (`ghp_`). The `copilot` service never uses
  the `github` secret. See
  [GitHub Copilot CLI](../../docs/credentials.md#github-copilot-cli).
- The sandbox allows the hosts of the `copilot` service on port 443 in all
  policy presets.
- The auto-updater and the client telemetry are off. To get a new version
  of Copilot CLI, upgrade Sandpit.
- The image keeps the `LICENSE.md` files of the Copilot CLI npm packages, in
  `/usr/local/lib/node_modules/@github/copilot`. The licence allows
  redistribution only with a copy of this file.
- GitHub sign-in (OAuth) in the sandbox is not supported. Use a token.

## Build

Sandpit does not publish this image. Build it from this folder:

```console
$ sandpit template build -t copilot:1 templates/copilot
```

Then start the agent with the template that you built:

```console
$ sandpit run copilot --template copilot:1
```

`COPILOT_VERSION` is the npm version of `@github/copilot`. Each Sandpit
release pins one version. `BASE_IMAGE` changes the base image.
