# Sandpit template for Pi

The official template `pi` adds Pi to the
[base template](../base/README.md) `docker`. The `pi` agent of Sandpit uses this
template. Sandpit does not publish the image. The Sandpit binaries contain
this folder, and the first `sandpit run pi` makes the template on your
computer. See
[Agent templates on first use](../../docs/templates.md#agent-templates-on-first-use)
and [Pi](../../docs/agents.md#pi).

```console
$ sandpit secret set anthropic
$ sandpit run pi
```

## Labels

| Label | Value |
| --- | --- |
| `io.sandpit.agent.name` | `pi` |
| `io.sandpit.agent.version` | The version of the agent |
| `io.sandpit.agent.command` | `["pi","--approve"]` |
| `io.sandpit.agent.services` | `["anthropic","openai","google","aws","openrouter","groq","mistral","xai","github"]` |
| `io.sandpit.agent.rules` | `["pi.dev:443","api.anthropic.com:443","api.openai.com:443","generativelanguage.googleapis.com:443","openrouter.ai:443","api.groq.com:443","api.mistral.ai:443","api.x.ai:443"]` |
| `io.sandpit.agent.env` | `{"PI_SKIP_VERSION_CHECK":"1"}` |

- Pi has no permission prompts. The sandbox is the isolation boundary.
  `--approve` trusts the files of the workspace, so that Pi does not ask
  about a project with a `.pi` folder.
- The sandbox gets the placeholders of the model providers that you have set
  a secret for, for example `ANTHROPIC_API_KEY` or `OPENAI_API_KEY`, and of
  `github`. The real values stay on the host.
- The sandbox allows the model catalogue of Pi (`pi.dev`) and the API hosts
  of the model providers on port 443 in all policy presets.
- `PI_SKIP_VERSION_CHECK=1` turns off the check for a new version. To get a new version,
  upgrade Sandpit: `sandpit agent update` cannot change this agent.

## Build

The first `sandpit run pi` makes the template. To make it before that,
or again after an update of the base template:

```console
$ sandpit template build --official pi
```

The Sandpit project does not redistribute Pi. The daemon downloads the npm
package `@earendil-works/pi-coding-agent` and each package that it needs
from `registry.npmjs.org`, and checks their SHA-512. It runs no install
scripts.

`PI_VERSION` is the npm version, and `PI_INTEGRITY` is the integrity value
of the package. The file [`package-lock.json`](package-lock.json) has the
version and the integrity value of each package. Each Sandpit release pins
one version. To change the version of Sandpit, make the lock file again in
this folder, and write the new values into the `Dockerfile`:

```console
$ npm install --package-lock-only --ignore-scripts --save-exact @earendil-works/pi-coding-agent@X.Y.Z
$ npm view @earendil-works/pi-coding-agent@X.Y.Z dist.integrity
```

The key `overrides` in `package.json` selects a corrected version of `semver`,
because Pi 1.11.0 needs a version with the fault
[GHSA-rfgr-cjwv-66j6](https://github.com/advisories/GHSA-rfgr-cjwv-66j6).
Remove the key when Pi needs a corrected version itself.

To build another version from the Dockerfile, give the two build arguments and a name of your
own:

```console
$ sandpit template build --official pi --build-arg PI_VERSION=X.Y.Z \
    --build-arg PI_INTEGRITY=sha512-... -t my-pi:1
$ sandpit run pi --template my-pi:1
```

`--base` changes the base image. This build runs in a builder sandbox, and
the network policy must allow its hosts. See
[Customise an agent template](../../docs/templates.md#customise-an-agent-template).
