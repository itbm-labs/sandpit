# Sandpit template for GitHub Copilot CLI

The official template `copilot` adds GitHub Copilot CLI to the
[base template](../base/README.md) `docker`. The `copilot` agent of Sandpit uses this
template. Sandpit does not publish the image. The Sandpit binaries contain
this folder, and the first `sandpit run copilot` makes the template on your
computer. See
[Agent templates on first use](../../docs/templates.md#agent-templates-on-first-use).

```console
$ sandpit secret set copilot
$ sandpit run copilot
```

## Labels

| Label | Value |
| --- | --- |
| `io.sandpit.agent.name` | `copilot` |
| `io.sandpit.agent.version` | The version of the agent |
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
  of Copilot CLI, use `sandpit agent update copilot`. See
  [Agent versions](../../docs/templates.md#agent-versions).
- The image keeps the `LICENSE.md` files of the Copilot CLI npm packages, in
  `/usr/local/lib/node_modules/@github/copilot`. The licence allows
  redistribution only with a copy of this file.
- GitHub sign-in (OAuth) in the sandbox is not supported. Use a token.

## Build

The first `sandpit run copilot` makes the template. To make it before
that, or again after an update of the base template:

```console
$ sandpit template build --official copilot
```

The daemon downloads the packages from `registry.npmjs.org` and checks
their SHA-512.

`COPILOT_VERSION` is the npm version of `@github/copilot`. Each Sandpit
release pins one version. To build another version from the Dockerfile, give
the template a name of your own:

```console
$ sandpit template build --official copilot --build-arg COPILOT_VERSION=1.0.117 -t my-copilot:1
$ sandpit run copilot --template my-copilot:1
```

`--base` changes the base image. This build runs in a builder sandbox, and
the network policy must allow its hosts. See
[Customise an agent template](../../docs/templates.md#customise-an-agent-template).
