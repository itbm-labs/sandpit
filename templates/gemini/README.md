# Sandpit template for Gemini CLI

The official template `gemini` adds Gemini CLI to the
[base template](../base/README.md) `docker`. The `gemini` agent of Sandpit uses this
template. Sandpit does not publish the image. The Sandpit binaries contain
this folder, and the first `sandpit run gemini` makes the template on your
computer. See
[Agent templates on first use](../../docs/templates.md#agent-templates-on-first-use).

```console
$ sandpit secret set google
$ sandpit run gemini
```

To use your Google account in place of an API key, log in on the host
before the first run:

```console
$ sandpit secret login google
$ sandpit run gemini
```

See [OAuth logins](../../docs/credentials.md#oauth-logins).

## Labels

| Label | Value |
| --- | --- |
| `io.sandpit.agent.name` | `gemini` |
| `io.sandpit.agent.version` | The version of the agent |
| `io.sandpit.agent.command` | `["gemini","--yolo"]` |
| `io.sandpit.agent.services` | `["google","github"]` |
| `io.sandpit.agent.rules` | `["generativelanguage.googleapis.com:443","accounts.google.com:443","oauth2.googleapis.com:443","cloudcode-pa.googleapis.com:443"]` |

- Gemini CLI runs in YOLO mode (no approval prompts), because the sandbox is
  the isolation boundary.
- The sandbox gets placeholders for `GEMINI_API_KEY`, `GOOGLE_API_KEY`,
  `GH_TOKEN` and `GITHUB_TOKEN` when you have set these secrets. The real
  values stay on the host.
- With an OAuth login, the sandbox gets placeholder tokens in
  `~/.gemini/oauth_creds.json`, and `~/.gemini/settings.json` selects the
  Google login. The real tokens stay on the host.
- The sandbox allows `generativelanguage.googleapis.com:443`,
  `accounts.google.com:443`, `oauth2.googleapis.com:443` and
  `cloudcode-pa.googleapis.com:443` in all policy presets. Gemini CLI sends
  its requests to `cloudcode-pa.googleapis.com` with a Google login.
- The system settings file `/etc/gemini-cli/settings.json` turns off the
  auto-updater, the usage statistics and folder trust. Folder trust is off,
  so that Gemini CLI trusts the workspace and keeps YOLO mode.

## Build

The first `sandpit run gemini` makes the template. To make it before that,
or again after an update of the base template:

```console
$ sandpit template build --official gemini
```

The daemon downloads the packages from `registry.npmjs.org` and checks
their SHA-512.

`GEMINI_CLI_VERSION` is the npm version of `@google/gemini-cli`. Each
Sandpit release pins one version. To build another version from the
Dockerfile, give the template a name of your own:

```console
$ sandpit template build --official gemini --build-arg GEMINI_CLI_VERSION=0.71.1 -t my-gemini:1
$ sandpit run gemini --template my-gemini:1
```

`--base` changes the base image. This build runs in a builder sandbox, and
the network policy must allow its hosts. See
[Customise an agent template](../../docs/templates.md#customise-an-agent-template).
