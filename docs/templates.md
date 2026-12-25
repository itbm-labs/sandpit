# Templates

This page explains the official Sandpit templates, custom templates, and
the OCI labels that tell Sandpit how to start an agent.

## What a template is

A template is a normal OCI image. It has the agent and the tools that the
agent uses. You can build it with any OCI tool, for example Docker Buildx,
Podman or Buildah, and keep it in any OCI registry.

1. The daemon pulls the template on the host for Linux and the host
   architecture. It uses the Docker credential helpers of the host for
   private registries.
2. The daemon prepares the image one time for the backend:
   - For the gVisor backend, the daemon unpacks the image. All gVisor
     sandboxes of the template share the unpacked files, read-only.
   - For the microVM backends (`libkrun` and `vz`), a builder VM writes
     the image to a base disk. All microVM sandboxes of the template share
     the base disk, read-only. See [Base disks](#base-disks).
3. Each sandbox writes its changes to its own disk.

Templates with the same base image share it. The daemon downloads and
prepares the base image one time, and then only the layers that each
template adds. See [Shared layers](#shared-layers).

A pull prepares the image for the default backend. A sandbox of the other
backend prepares it at its first start. The start then shows "building the
base disk" or "unpacking N layers".

The daemon pulls a template the first time that a sandbox needs it. A
sandbox keeps the template digest that it started with. To get a new
version for an existing sandbox, remove the sandbox and make a new one. See
[Existing sandboxes](#existing-sandboxes).

To use exactly one version of an image, add its digest to the reference, for
example `debian:13-slim@sha256:...`. The digest can be the one of an image
for one platform, or the one of an index with an image for each platform.

## Official templates

The project publishes three base templates on `ghcr.io/itbm-labs/sandpit`. The
agent templates are not published. Each agent template is a Dockerfile in
the `templates/` folder of the repository, and it starts from a base
template. The Sandpit binaries contain these files, and the daemon makes an
agent template on your computer the first time that you use the agent.
See [Agent templates on first use](#agent-templates-on-first-use).

| Template | Contents | Agent | Published |
| --- | --- | --- | --- |
| `ghcr.io/itbm-labs/sandpit/base:1-slim` | The tools that each agent needs. See [Base templates](#base-templates). | - | Yes |
| `ghcr.io/itbm-labs/sandpit/base:1-docker` | `base:1-slim` and Docker Engine. | `shell` | Yes |
| `ghcr.io/itbm-labs/sandpit/base:1` | `base:1-docker`, more languages, databases, a browser and a display. | - | Yes |
| `claude-code` | A base template and Claude Code. | `claude` | No |
| `codex` | A base template and the OpenAI Codex CLI. | `codex` | No |
| `gemini` | A base template and Gemini CLI. | `gemini` | No |
| `copilot` | A base template and GitHub Copilot CLI. | `copilot` | No |
| `opencode` | A base template and OpenCode. | `opencode` | No |
| `kiro` | A base template and Kiro CLI. | `kiro` | No |
| `docker-agent` | A base template and Docker Agent. | `docker-agent` | No |
| `antigravity` | A base template and the Antigravity CLI. | `antigravity` | No |
| `cursor` | A base template and Cursor CLI. | `cursor` | No |
| `droid` | A base template and Factory Droid. | `droid` | No |
| `goose` | A base template and Goose. | `goose` | No |
| `grok` | A base template and Grok Build. | `grok` | No |
| `pi` | A base template and Pi. | `pi` | No |

The agent templates:

- CI builds each agent template for `linux/amd64` and `linux/arm64` to
  check its Dockerfile. CI does not push or sign the agent templates.
- Each Dockerfile pins the version of the agent. This is the version that
  the Sandpit project tested. You can select another version: see
  [Agent versions](#agent-versions).
- The README of each template gives its build arguments.
- The `kiro` template downloads the Kiro CLI release archive from
  `prod.download.cli.kiro.dev` and checks its SHA-256. The Sandpit project
  does not redistribute Kiro CLI.
- The templates `antigravity`, `cursor`, `droid`, `goose`, `grok` and `pi`
  download the program from its vendor, or from the npm package of its
  vendor. Each Dockerfile pins the checksum of the download. The Sandpit
  project does not redistribute these programs.
- The `docker-agent` template downloads the Docker Agent release binary
  from GitHub and checks its SHA-256. GitHub sends the download to
  `release-assets.githubusercontent.com`. The Sandpit project does not
  redistribute Docker Agent.

### Base templates

Each base template has all that the ones before it have:

| Name | Image | Use it for | Download | On the disk |
| --- | --- | --- | --- | --- |
| `slim` | `base:1-slim` | Work with no containers. The smallest download. | 152 MB | 0.8 GB |
| `docker` | `base:1-docker` | Most work. Each sandbox can run its own Docker Engine. This is the default. | 256 MB | 1.3 GB |
| `full` | `base:1` | Work that needs Go, PHP, Ruby, Java, Rust, a database server, a browser or a [display](display.md). | Less than 1.5 GB | Less than 6 GB |

The sizes are for `linux/amd64`. The size on the disk is the sum of the
download, which the daemon keeps, and the unpacked files. The agent is not
in these numbers. For example, Claude Code adds a download of 186 MB, and
0.6 GB on the disk.

With a slow connection or a small disk, use `slim`. It has no Docker Engine,
but you can [add it later](#docker-in-a-sandbox-of-the-slim-template).

To select a base template for a new sandbox, use its name with `--template`:

```console
$ sandpit run claude --template slim
```

- The name works for each official agent and for the `shell` agent. The
  sandbox gets the agent on that base template.
- To change the default for all agents, set `templates.base_image`. See
  [Use another base template](#use-another-base-template).
- To change the default for one agent, set the template of the agent in
  `~/.config/sandpit/settings.yaml`:

  ```yaml
  agents:
    claude: slim
  ```

- A sandbox keeps its template. To add Docker to a sandbox of the `slim`
  template, see
  [Docker in a sandbox of the slim template](#docker-in-a-sandbox-of-the-slim-template).
- `sandpit run --display` uses `full` when you do not select a base
  template, because only `full` has the programs of a display.
- The names `slim`, `docker` and `full` always mean the base templates. For
  an image on Docker Hub with such a name, give its tag, for example
  `docker:latest`.

About the images:

- The tags `1-slim`, `1-docker` and `1` contain the template version. They
  move to each new build.
- Each build also has tags with its date, for example `1-20261224-slim`.
- CI builds the base templates again each week, so that they get security
  fixes.
- The images are for `linux/amd64` and `linux/arm64`.
- The images have a keyless cosign (Sigstore) signature. Sandpit does not
  check it, because it pins the digests of the images.
- The images share their lower layers. A registry mirror stores these
  layers one time.
- The layers have zstd compression. To use the images outside Sandpit, you
  need Docker Engine 23 or later, Podman, or containerd 1.5 or later.

A release of Sandpit pins the digests of the base templates that the project
tested with it. The daemon downloads exactly these images, also when the tag
moved. See
[Security updates of the base template](#security-updates-of-the-base-template).

A build of Sandpit with no pins uses the tags. When the registry has only
`base:1`, for example an older mirror, such a build uses `base:1` in the
place of `1-slim` and `1-docker`. When the daemon must download or make a
template for that, the new sandbox has a warning. The daemon also writes it
to its log.

### Docker in a sandbox of the slim template

The default base template `docker` has Docker Engine. The `slim` template
does not have it. The `docker` command in a `slim` sandbox tells you, and the
agent, how to get it. You have two ways:

- Make a new sandbox with the `docker` template:

  ```console
  $ sandpit run claude --template docker
  ```

- Add Docker Engine to the sandbox that you have. Run this command in the
  sandbox. It downloads about 100 MB from `download.docker.com` and
  `deb.debian.org`:

  ```console
  $ sudo sandpit-add-docker
  ```

  From the host, the command is
  `sandpit exec -u root my-sandbox -- sandpit-add-docker`. When the command
  asks for a restart, run `sandpit stop my-sandbox` and
  `sandpit start my-sandbox` on the host. Docker Engine stays on the disk of
  the sandbox until you remove the sandbox.

See also [Docker in the sandbox](concepts.md#docker-in-the-sandbox).

### Contents of the base template

The base templates have these tools. `templates/base/README.md` gives the
versions, the build arguments and the environment variables.

| Template | Group | Tools |
| --- | --- | --- |
| `slim` | System | Debian 13 "trixie" (slim), Git, GitHub CLI, `make`, `jq`, `ripgrep`, `fdfind`, `curl`, the OpenSSH client. The non-root user `agent` with `sudo` |
| `slim` | Languages | Node.js LTS with npm, Python 3 with pip, venv and uv |
| `docker` | Containers | Docker Engine with Buildx and Compose |
| `full` | Languages | Go, PHP 8.4 with Composer, Ruby 3.3 with Bundler, OpenJDK 21 with Maven, Rust (stable) with rustup, Cargo, Clippy and rustfmt. `build-essential` and `pkg-config` |
| `full` | Databases | PostgreSQL 17, MariaDB 11.8, Valkey 8.1 (the BSD-licensed fork of Redis) and SQLite 3, with their clients |
| `full` | Browser | Playwright 1.65 with Chromium (Chrome for Testing), and the system libraries and fonts of Chromium |
| `full` | Display | TigerVNC `Xvnc`, Openbox, `xauth`, `xdotool` and fonts |

You can install other tools in a sandbox, for example with
`sudo apt-get install`. To have the tools in each new sandbox, make a
[custom template](#make-a-custom-template) or
[save a sandbox as a template](#save-a-sandbox-as-a-template).

In the `full` template, the database servers do not start with the sandbox.
To use a server, start it in the sandbox:

```console
$ sudo service postgresql start
$ psql -c 'SELECT version()'
```

- The service names are `postgresql`, `mariadb` and `valkey-server`. The
  names `redis-server` (service and command) and `redis-cli` also start
  Valkey.
- PostgreSQL and MariaDB have the database user `agent` with all
  privileges. It logs in through the Unix socket with no password.
- The data stays on the sandbox disk until you remove the sandbox.

In the `full` template, Playwright keeps its browsers in `/opt/ms-playwright`
(`PLAYWRIGHT_BROWSERS_PATH`). All users can write to this folder. A project
that pins another Playwright version can add its own browser with
`npx playwright install chromium`, with no root. This download needs the
hosts `cdn.playwright.dev:443` and `storage.googleapis.com:443` in the
network policy of the sandbox.

### Build the base template

CI builds and publishes the base templates. One Dockerfile makes them all.
To build one yourself, use `docker buildx build` on `templates/base` with
the target `slim`, `docker` or `full`:

```console
$ docker buildx build --target docker -t registry.example.com/team/base:1-docker templates/base
```

The build needs these hosts on port 443:

| Use | Hosts |
| --- | --- |
| Base images | Docker Hub (`debian:trixie-slim`, `docker/dockerfile:1`), `ghcr.io` and `pkg-containers.githubusercontent.com` (the uv image) |
| Debian packages | `deb.debian.org` (also on port 80), `cli.github.com`; for `docker` and `full`, `download.docker.com` |
| Languages | `nodejs.org`; for `full`, `go.dev`, `dl.google.com`, `getcomposer.org`, `static.rust-lang.org` |
| Playwright | For `full`: `registry.npmjs.org`, `cdn.playwright.dev`, `storage.googleapis.com` |

The build checks the SHA-256 of each download. Playwright does not check
its browser downloads, so `templates/base/playwright-browsers.sha256` pins
the SHA-256 of each browser archive.

### Verify the base template

The release workflow of Sandpit checks the signatures of the base templates
before it pins their digests. When Sandpit pulls a base template, it does not
check the signature. A release accepts only the pinned digest. A build of
Sandpit with no pins, and a pull of a newer build, accept the image that the
tag names. To check the signature yourself, use
[cosign](https://docs.sigstore.dev/cosign/system_config/installation/):

```console
$ cosign verify ghcr.io/itbm-labs/sandpit/base:1-docker \
    --certificate-identity-regexp '^https://github.com/itbm-labs/sandpit/\.github/workflows/templates\.yml@' \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## Agent templates on first use

The first `sandpit run AGENT` or `sandpit create AGENT` makes the official
template of the agent, when the host does not have it. This happens once
for each Sandpit version, and once for each
[version of the agent](#agent-versions) that you select. The command shows
the progress, and then makes the sandbox:

```console
$ sandpit create claude
Creating sandbox claude-my-app for the agent claude...
create: looking for the base image ghcr.io/itbm-labs/sandpit/base:1-docker
create: downloading the base image: 100.0 MiB of 243.7 MiB (41%); downloading @anthropic-ai/claude-code-linux-x64 2.1.332: 88.8 MiB of 177.5 MiB (50%)
...
create: starting the sandbox
Sandbox claude-my-app is ready (running).
```

The desktop app, the API and the SDKs do the same: the daemon makes the
template, and the create operation shows the progress. A second command for
the same sandbox waits, and shows the same progress.

To stop the download, press Ctrl-C. The command cancels the create, and the
daemon removes the new sandbox.

`sandpit template build --official NAME` makes the template at any time,
for example before you go offline:

```console
$ sandpit template build --official claude-code
```

NAME is the name of an official template, for example `claude-code`, or the
name of its agent, for example `claude`.

The daemon makes the template on the host. It uses no Docker, no builder
sandbox and no program from the packages:

1. The daemon downloads the base template from its registry. A second
   agent uses the files of the base template that the host has, and
   downloads only its own files.
2. At the same time, the daemon downloads the packages of the agent from
   the vendor. The version and the checksum of each package are in the
   Dockerfile of the template, and the Sandpit binaries contain them. For
   [another version](#agent-versions), the checksums come from the vendor.
   The daemon refuses a package with another checksum.
3. The daemon writes the files of the packages, the links and the
   configuration of the agent as one image layer, and adds the layer to
   the base template. The same input always gives the same layer.

The template has the same files and the same configuration as an image that
Docker builds from the Dockerfile. CI compares them.

The template needs disk for its own files and for the base template. All the
agent templates on one base template share it: the daemon downloads,
prepares and keeps the base template only one time. See
[Shared layers](#shared-layers).

To make the template on another [base template](#base-templates), add
`--base`:

```console
$ sandpit template build --official claude-code --base slim
```

A sandbox with `--template slim` then uses this template. The daemon does
not download the agent again. The template has the version of the agent that
[the settings](#agent-versions) select.

When two sandboxes need the same template at the same time, the daemon
makes it one time.

### Hosts of the agent packages

The daemon connects to these hosts on port 443. The connections come from
the host and not from a sandbox, so the network policy does not apply to
them:

| Template | Hosts |
| --- | --- |
| All | The registry of the base template. For `ghcr.io/itbm-labs/sandpit/base`: `ghcr.io`, `pkg-containers.githubusercontent.com` |
| `claude-code`, `codex`, `gemini`, `copilot`, `droid`, `goose`, `opencode`, `pi` | `registry.npmjs.org` |
| `antigravity` | `storage.googleapis.com`. For a version that is not the pinned version, also `antigravity-cli-auto-updater-974169037036.us-central1.run.app`. |
| `cursor` | `downloads.cursor.com` |
| `grok` | `x.ai` |
| `kiro` | `prod.download.cli.kiro.dev` |
| `docker-agent` | `github.com`, `release-assets.githubusercontent.com`. For a version that is not the pinned version, also `api.github.com`. |

Behind an HTTP proxy, the daemon needs the variables `HTTPS_PROXY` and
`NO_PROXY`. See
[Troubleshooting](troubleshooting.md#the-daemon-cannot-make-an-agent-template).

### Names of the official templates

Each official agent template has a name such as
`sandpit.invalid/claude-code:3f9a1c2b7d4e`. `sandpit template ls` shows
the official templates that your daemon made.

- The tag is a hash of the inputs: the files of the template folder (not
  the README), `templates/docker-bake.hcl`, the contents of the agent
  layer, and the reference and the pinned digests of the base template.
  So each base template gives the agent template another name.
- A Sandpit version that changes an input gives a new name, and so does
  another version of the agent. The next use of the agent then makes the
  new template. An existing sandbox keeps its template.
- The registry host `sandpit.invalid` never resolves, so no registry can
  give an image with an official name. Only your computer makes it. The
  daemon never pulls an official name.
- The daemon can make only the templates of its own version, with the pinned
  version of the agent or a version that it recorded. The base template is
  `slim`, `docker`, `full` or the one in its settings. For another official
  name that the host does not have, `POST /v1/sandboxes` fails at once with
  `not_found`, and the hint names the command that gets the template.
- Remove an old official template with `sandpit template rm` when no
  sandbox uses it.

### Security updates of the base template

CI builds the base templates again each week. A release of Sandpit pins the
builds that the project tested, so an upgrade of Sandpit also gives you
newer base templates. The next use of each agent then makes its template
again.

To get the newest weekly build before the next release, make the template
again:

```console
$ sandpit template build --official claude-code
```

The daemon looks for the newest build of the base template, not for the
pinned one, and downloads only the layers that changed. When there is no new
build, the command tells you that the template is up to date. The daemon does
not download the agent again. It does not look for a new version of the agent,
except with the setting `latest` (see [Agent versions](#agent-versions)).

The new image gets the name of the official template, and the old image loses
it. New sandboxes use the new image. To give the new image to an existing
sandbox, remove the sandbox and make it again.

The `shell` agent uses the base template itself, and keeps the one that the
host has. To get the newest build, run `sandpit template pull docker`.

### Use another base template

The setting `templates.base_image` in `~/.config/sandpit/settings.yaml`
changes the base template of the official agent templates, of the builder
sandbox of `sandpit template build`, and of the `shell` agent:

```yaml
templates:
  base_image: slim
```

- The value is the name of a [base template](#base-templates) (`slim`,
  `docker` or `full`), or a registry reference of an image of your own, for
  example `registry.example.com/mirror/sandpit-base:1-docker`. The default is
  `docker`.
- The image must have the user `agent`, `/bin/bash` and the GNU C library
  (glibc). Codex, Gemini CLI and GitHub Copilot CLI also need Node.js.
- The image can also be a template that only your computer has, for example
  one that you made with `sandpit template build -t my-base:1 .`. When you
  make this image again, also make each agent template again:
  `sandpit template build --official NAME`.
- For `sandpit template build`, an image of your own must have Docker Engine
  with Buildx, because the builder sandbox runs from it. With `slim`, the
  builder sandbox uses `docker`.
- With `--template slim`, `--template docker` or `--template full`, one
  sandbox uses that base template and not the one of the settings.
- Another base template gives other names to the official agent templates,
  so the next use of each agent makes its template again.
- Packagers can change the default at build time. See
  [Install](install.md#change-the-default-base-template).

### Customise an agent template

To use another version of an agent, you do not need a custom template: see
[Agent versions](#agent-versions).

To change a build argument of an official template, build a custom template
from the official files and give it a name:

```console
$ sandpit template build --official codex --build-arg CODEX_VERSION=0.172.0 -t my-codex:1
$ sandpit run codex --template my-codex:1
```

This build runs the Dockerfile of the template in a builder sandbox, as
[`sandpit template build`](#make-a-custom-template) does. The network
policy must allow the hosts of the build. They are the hosts of the agent
packages in the table above, and Docker Hub for the Dockerfile frontend
`docker/dockerfile:1`:

- `registry-1.docker.io`
- `auth.docker.io`
- `production.cloudflare.docker.com`
- `production.cloudfront.docker.com`

The CLI checks these hosts on port 443 before the build, and names the
hosts that the policy does not allow. The `balanced` preset does not allow
the download hosts of four templates. Add the rule of the template before
the build:

| Template | Command |
| --- | --- |
| `antigravity` | `sandpit policy allow network storage.googleapis.com:443` |
| `cursor` | `sandpit policy allow network downloads.cursor.com:443` |
| `grok` | `sandpit policy allow network x.ai:443` |
| `kiro` | `sandpit policy allow network prod.download.cli.kiro.dev:443` |

Anyone can store files on `storage.googleapis.com`, so a sandbox can send
data out through this host. Remove this rule after the build. To see the ID
of the rule, use `sandpit policy ls`:

```console
$ sandpit policy rm ID
```

On an AWS computer, Docker Hub can also send downloads to
`docker-images-prod.s3.dualstack.us-east-1.amazonaws.com`. The CLI does not
check this host.

The CLI copies the base template from the template store of the daemon
into the builder sandbox. When it cannot, for example on a remote host
(`--host`), the build downloads the base template again from its registry.
The CLI then also checks the hosts of that registry.

The README of each template folder gives its build arguments. To use the
template each time, set it as the default of the agent. See
[Use a custom template as the default of an agent](#use-a-custom-template-as-the-default-of-an-agent).

For larger changes, copy the Dockerfile from `templates/NAME/` and change
it. Start it from a base template, for example
`FROM ghcr.io/itbm-labs/sandpit/base:1-docker`, not from an official agent
template name: the name changes with each Sandpit version, and the builder
sandbox does not have the image.

## Agent versions

An agent does not update itself in a sandbox. The version of the agent is
in its template. Sandpit has three ways to select the version for new
sandboxes:

| Setting | Version of the agent |
| --- | --- |
| `pinned` | The version in the Dockerfile of the official template. The Sandpit project tested this version. This is the default. A new version of Sandpit can have a new pinned version. |
| `latest` | The newest version that the vendor offers. |
| A number, for example `2.1.340` | This version, until you change it. |

The Sandpit project tests only the pinned versions. With another version, a
login, a policy preset or an MCP server can stop to work. When a version has
a problem, go back to the pinned version.

### Look for new versions

`sandpit agent ls` shows the agents and their versions. It makes no request
to the network. `sandpit agent update --check` first asks the vendors for
the newest versions. It changes nothing:

```console
$ sandpit agent update --check
Looking for the newest versions of the agents...
AGENT          SOURCE     VERSION    SETTING   NEWEST    CHECKED    TEMPLATE
claude         built-in   2.1.332    pinned    2.1.340   just now   ready
gemini         built-in   0.71.1     pinned    0.74.1    just now   build at first use
...
Newer versions: claude 2.1.340, gemini 0.74.1. To use the newest version in new sandboxes, run: sandpit agent update claude
```

The column `TEMPLATE` tells if the host has the template of a new sandbox,
or if the first sandbox builds or pulls it.
`ready on full` tells that the host has it only on the base template `full`,
for example because you used `--template full`.

### Update an agent

```console
$ sandpit agent update claude
...
New sandboxes get claude 2.1.340 (before: 2.1.332).
```

1. The daemon asks the vendor for the newest version and its checksums.
2. The daemon downloads the packages of the agent, and checks them. For
   Claude Code, this is a download of about 186 MB. It makes the template on
   the base template that the host has, so it does not download the base
   template again.
3. The daemon writes the version to the setting `agents.claude.version`.
   When the update fails, the setting does not change.

| Task | Command |
| --- | --- |
| Update each agent that has a template on the host | `sandpit agent update` |
| Use one version | `sandpit agent update claude --version 2.1.340` |
| Follow the newest version | `sandpit agent update claude --version latest` |
| Use the version that the Sandpit project tested | `sandpit agent update claude --version pinned` |

You can also write the setting in `~/.config/sandpit/settings.yaml`:

```yaml
agents:
  claude:
    version: latest
  codex:
    version: 0.173.0
```

Then tell the daemon to read the settings again:

```console
$ systemctl --user reload sandpitd
```

The next new sandbox of the agent makes the template, when the host does
not have it.

- With `latest`, the daemon looks for a new version when you make a
  sandbox, but at most one time each day. When the vendor does not answer
  in 20 seconds, the sandbox gets an older version that the daemon knows,
  and a warning.
- With a number, the create fails when the daemon cannot get the version.
- After an upgrade of Sandpit, a version number in the settings can be
  older than the new pinned version. `sandpit agent ls` shows the version
  of new sandboxes.
- An agent with a template of its own in the settings has the version of
  that template, so Sandpit cannot update it. See
  [Use a custom template as the default of an agent](#use-a-custom-template-as-the-default-of-an-agent).
- For `cursor`, `grok` and `pi`, the only setting is `pinned`: their vendors
  give no checksums, or the program needs a list of pinned packages. A new
  version of Sandpit has a new version of these agents.
- For `antigravity`, the vendor offers only its newest version. A version
  number works when it is the pinned version, the newest version or a version
  that the daemon used before.
- An agent of your own that extends a built-in agent has the version of the
  built-in agent. See [Your own agents](agents.md#your-own-agents).
- The desktop app, the API and the SDKs use the same setting. The API has
  the operation `POST /v1/agents/{name}/update`.

### Existing sandboxes

A sandbox keeps its template, so it also keeps the version of its agent.
`sandpit agent update` names the sandboxes with another version. To use the
new version, make the sandbox again:

1. Save your work. In direct mode, your files are on the host, and they
   stay. In clone mode, fetch your commits. In review mode, apply your
   changes.
2. Remove the sandbox. This deletes its disk, with the tools that you
   installed and the history of the agent:

   ```console
   $ sandpit rm claude-my-app
   ```

3. Make the sandbox again in the same folder:

   ```console
   $ sandpit run claude
   ```

`sandpit recreate` makes only the sandboxes of [kits](kits.md) again.

The templates of old versions stay on the host. `sandpit agent update`
names the ones that no sandbox uses. Remove them with `sandpit template rm`.

### Checksums of other versions

The checksums of a pinned version are in the Sandpit binaries. For each
other version, the daemon gets the version and the checksums from the vendor
through HTTPS:

| Agents | Source |
| --- | --- |
| `claude`, `codex`, `gemini`, `copilot`, `droid`, `goose`, `opencode` | The metadata of the npm registry (`registry.npmjs.org`): the field `dist.integrity`, a SHA-512 checksum |
| `kiro` | The version list and the checksum files of `prod.download.cli.kiro.dev` |
| `antigravity` | The data of the update service of the vendor, with a SHA-512 checksum |
| `docker-agent` | The release data of GitHub (`api.github.com`) |

The daemon records the version and its checksums in
`~/.local/share/sandpit/agent-versions.json`. A later build of the same
version uses the recorded checksums. When the vendor then sends another
file for the same version, the daemon refuses it. The record is only as
good as the first answer: a vendor that offers a bad version also offers its
checksum. The pinned versions do not have this risk, because the Sandpit
project reviewed their checksums.

A new version of an agent can have packages that your Sandpit version does
not know. The update then stops and changes nothing. Upgrade Sandpit, or use
the pinned version.

## Manage templates

| Task | Command |
| --- | --- |
| List the templates on the host | `sandpit template ls` |
| Pull a template | `sandpit template pull registry.example.com/team/tools:2` |
| Pull the newest build of a base template | `sandpit template pull docker` |
| Make an official agent template | `sandpit template build --official claude-code` |
| Select another version of an agent | `sandpit agent update claude` (see [Agent versions](#agent-versions)) |
| Save a sandbox as a template | `sandpit template save my-sandbox my-template:1` |
| Write a template to a file | `sandpit template export my-template:1 -o my-template.tar` |
| Load a template from a file | `sandpit template load my-template.tar` |
| Push a template to a registry | `sandpit template push my-template:1 ghcr.io/acme/my-template:1` |
| Remove a template that no sandbox uses | `sandpit template rm copilot:1` |
| Remove all templates that no sandbox uses | `sandpit template prune --all` |
| Show the disk use | `sandpit df` |
| Show the disk use of each template | `sandpit df --verbose` |
| Show the builder sandboxes with the build cache | `sandpit template cache ls` |
| Remove the build cache | `sandpit template cache prune` |

### Shared layers

An image is a list of layers. Templates with the same lower layers share
them on the disk, for example two agent templates on one base template, or a
saved template and the template of its sandbox. A second agent on the same
base template then needs only the time and the disk space of its own layer.

`sandpit template ls` shows the shared part of each template:

```console
$ sandpit template ls
ID             REFERENCE                                  AGENT    VERSION   SIZE      SHARED    PULLED        IN USE
3f9a1c2b7d4e   sandpit.invalid/codex:3f9a1c2b7d4e         codex    0.172.0   1.8 GiB   1.2 GiB   1 hour ago    no
a81c55e0f2d9   sandpit.invalid/claude-code:a81c55e0f2d9   claude   2.1.332   1.7 GiB   1.2 GiB   2 hours ago   yes
total          -                                          -        -         2.3 GiB   1.2 GiB   -             -
```

- `SIZE` is all the disk space of the template: the downloaded layers, the
  unpacked files and the base disks.
- `SHARED` is the part of `SIZE` that other templates or kits also use.
- `sandpit template rm` frees `SIZE` minus `SHARED`. The shared layers stay
  until you remove the last template that uses them.
- The `total` line counts the shared layers one time.
- `sandpit df` shows the disk space of all templates and kits in one line.

The daemon makes no change to the files of a template that an earlier
version of Sandpit prepared. They continue to work, and a new template can
share the prepared base image with them.

An earlier version of Sandpit cannot use the shared files. If you install an
earlier version again, pull the templates again.

`sandpit df` counts the base disks in the disk use of the templates. The
row `build cache` is the disk use of [the build cache](#the-build-cache).

A template can have more than one name, for example when two tags point to
the same image. `sandpit template ls` then shows one row for each name, with
the same ID. `sandpit template rm NAME` removes only that name when the
template has another one.

A pull that stops, for example because you press Ctrl+C, keeps the layers that
it has. A new pull of the same template goes on from there. The daemon removes
these files after one hour. `sandpit template prune` removes them at once.
With a daemon that cannot cancel a pull, the download goes on, and the CLI
tells you.

`sandpit template prune --all` keeps the templates of the build cache, because
the builder sandboxes use them. To remove these templates too, run
`sandpit template cache prune` first.

When you pull a tag again and it points to a new image, the old template
loses the tag. The daemon removes it at once if no sandbox uses it. Else it
stays, with its digest as its reference, and the daemon removes it when the
last sandbox that uses it is removed, or at the next daemon start. A
template that has a tag stays until you remove it with `sandpit template rm`.

### When a new sandbox pulls its template

`sandpit run` and `sandpit create` pull the template of a new sandbox when
the host does not have it. To change this, use `--pull`:

| Value | What the daemon does |
| --- | --- |
| `missing` | It pulls the template when the host does not have it. This is the default. |
| `always` | It pulls the template each time. So you get the new image of a tag that moved. When the pull fails, the command fails. |
| `never` | It does not pull the template. When the host does not have it, the command fails. |

```console
$ sandpit run claude --template registry.example.com/team/claude-pg:1 --pull always
```

- The daemon never pulls an official agent template, because it makes the
  template on your computer. With `always`, the sandbox uses the template that
  the host has. With `never`, the daemon does not make a missing template.
- A sandbox that exists keeps its template.
- `--pull` does not work with `--kit`.

### Local images

`sandpit template pull` also accepts a local image:

| Reference | Source |
| --- | --- |
| `slim`, `docker` or `full` | The [base template](#base-templates) with this name. |
| `registry.example.com/team/tools:2` | A registry. The default registry is `docker.io`, and the default tag is `latest`. |
| `oci-layout:/path/to/layout[:tag]` | An OCI image layout folder. |
| `docker-archive:/path/to/image.tar` | A tar file from `docker save`. |

A relative path starts at the current folder, for example
`docker-archive:./image.tar`. `--template` of `sandpit run` and
`sandpit create` also accepts these references.

The local daemon reads `oci-layout:` and `docker-archive:` files itself.
On a remote host (`--host`), these files are on this computer: the CLI
reads the layout or the archive and sends it to the daemon with a template
import. The daemon does not read a file of this computer. `--tag NAME`
gives the new template the name NAME. With `--tag`, the CLI also sends the
file to a local daemon.

Without `--tag`, the image must have a name: a tag in the archive, or the
annotation `io.containerd.image.name` or `org.opencontainers.image.ref.name`
of the image in the OCI layout. A layout with more than one image needs a
tag after the path, for example `oci-layout:./out:1`. The CLI then sends
only that image.

```console
$ sandpit --host build template pull --tag claude-pg:1 docker-archive:/tmp/claude-pg.tar
$ sandpit --host build template pull oci-layout:./out:1
```

### Give a template to another computer

With a file:

```console
$ sandpit template export my-template:1 -o my-template.tar
$ scp my-template.tar other:
$ ssh other sandpit template load my-template.tar
```

The file is an OCI image layout and also a Docker archive, so
`docker load -i my-template.tar` works too. `sandpit template load` also
reads a file of `docker save`. `--tag NAME` gives the template another name.

With a registry:

```console
$ sandpit template push my-template:1 ghcr.io/acme/my-template:1
$ ssh other sandpit template pull ghcr.io/acme/my-template:1
```

The daemon pushes on its host. It uses the registry logins of the host user:
`~/.docker/config.json` and the Docker credential helpers. Log in first, for
example with `docker login ghcr.io`.

Before the export and the push, the daemon looks in all the layers and in the
configuration of the image for these values:

- each secret in the [secret store](credentials.md), in all scopes, with 8
  bytes or more
- the placeholders of your sandboxes

When it finds one, the command stops and names the files. Nothing leaves the
host. The command also stops when the daemon cannot read the value of a stored
secret, for example because the keychain or the password manager is locked. It
names these secrets. The daemon cannot find a secret that it does not store. Examine a
template with private data yourself before you give it to another person.

### Base disks

The microVM backends start a sandbox from the base disk of its template. The
base disks are in `<data>/templates/disks/` (see
[Configuration](configuration.md#files)).

A template has one base disk with all its layers, or two disks: a base disk
with the layers of its base image, which other templates share, and a small
layers disk with the changes of its own layers. The daemon selects two disks
in these cases:

- The template is an agent template that the daemon made from a base
  template.
- Another template has the same lower layers, and their download is 64 MiB or
  more.

- A builder VM makes the base disk. It has up to 4 CPUs, 1 GiB of memory and
  no network card. The daemon sends the layers of the image into the builder
  VM, and the guest unpacks them there. The host does not unpack them.
- The base disk is an ext4 disk file of 2 GiB plus 4 times the compressed
  size of the layers. It is a sparse file, so it uses host disk space only
  for its data.
- The file has mode 0444. Each microVM of the template opens it read-only.
- `sandpit template ls --format json` shows the disk space of the base disk
  and the layers disk as `base_disk_bytes`.
- `sandpit template rm` removes the disks that no other template uses. A
  template that a sandbox uses stays.

The layers disk is one more device of the virtual machine. The `libkrun`
backend on an x86-64 host has devices for a layers disk and up to 2 mounts.
The workspace is one of the mounts. For a sandbox with more mounts, the
daemon also makes a base disk with all the layers at the first start.

## Make a custom template

1. Write a Dockerfile that starts from a [base template](#base-templates):

   ```dockerfile
   FROM ghcr.io/itbm-labs/sandpit/base:1-docker

   USER root
   RUN apt-get update \
    && apt-get install -y --no-install-recommends libpq-dev \
    && rm -rf /var/lib/apt/lists/*
   RUN npm install --global --prefix /usr/local @anthropic-ai/claude-code@2.1.332 \
    && npm cache clean --force
   USER agent
   ```

   A base template has no agent, so this Dockerfile installs Claude Code.
   For another agent, copy the install commands from its Dockerfile in
   `templates/NAME/`. For a template with no agent, remove the `npm`
   commands and use the template with `sandpit run shell`.

   For a smaller template with no Docker Engine, start from `base:1-slim`.
   When the registry does not have the tag that you use, the build stops, and
   the hint tells you to use `base:1`. It has all that the other two have.

2. Build and push the image with your OCI tool:

   ```console
   $ docker buildx build --platform linux/amd64,linux/arm64 \
       -t registry.example.com/team/claude-pg:1 --push .
   ```

3. Use the template for a new sandbox:

   ```console
   $ sandpit run claude --template registry.example.com/team/claude-pg:1
   ```

To use a local build with no registry, save the image to a tar file and
pull it from there:

```console
$ docker buildx build -t claude-pg:1 --load .
$ docker save claude-pg:1 -o /tmp/claude-pg.tar
$ sandpit template pull docker-archive:/tmp/claude-pg.tar
```

`sandpit template build` builds a Dockerfile in a builder sandbox, so the
host needs no Docker:

```console
$ sandpit template build -t claude-pg:1 .
```

- The builder sandbox starts from the base template `docker`, or from your
  setting `templates.base_image`. It uses your network policy. The policy must
  allow the registries of the `FROM` images that are not on the host.
- The builder sandbox gets none of your credentials. A `RUN` step cannot
  use your GitHub token, for example to clone a private repository. Copy
  such files into the build context.
- The daemon keeps the builder sandbox with the build cache for the next
  build. See [The build cache](#the-build-cache). Use `--keep` to get the
  builder sandbox as an ordinary sandbox, and look for errors. The output
  shows its name: open a shell in it with `sandpit exec -it NAME -- bash`,
  and remove it with `sandpit rm -f NAME`.
- When a build fails, the command names the hosts that the network policy
  blocked during the build, and the command that allows them. For example:
  `The policy blocked dhi.io. Allow it with: sandpit policy allow network dhi.io`.
- The command copies the image archive out of the builder sandbox to the
  folder `builds` in the data folder of this computer. Then it sends the
  archive to the daemon with a template import, and removes the archive.
  The command stops when the disk does not have enough free space for the
  archive.
- The command imports the image only when the archive from the builder
  sandbox has one image with the tag of `-t` and no other tag. The import
  gives the template only the tag of `-t`, so a build cannot replace
  another template.
- CONTEXT and the Dockerfile are on this computer, also on a remote host
  (`--host`). The image then goes from the server to this computer and
  back.
- Docker in a gVisor sandbox is limited, so some builds can fail with this
  command. On the microVM backends, the builder sandbox runs the full
  Docker Engine.

These flags do the same as in `docker build`:

| Flag | What it does |
| --- | --- |
| `--build-arg K=V` | It sets a build argument. Do not give a secret in this way: the image keeps the value. |
| `--target STAGE` | It builds only the stage STAGE of the Dockerfile. |
| `--no-cache` | It runs each step again. |
| `--pull` | It looks for new `FROM` images in the registries, also when the host has the images. |
| `--secret id=ID,src=FILE` | It gives a secret to a `RUN` step. See [Give a secret to a build](#give-a-secret-to-a-build). |

To make a template with no Dockerfile, install your tools in a sandbox of
the agent and use `sandpit template save`. The new template keeps the agent.
See [Save a sandbox as a template](#save-a-sandbox-as-a-template). To change
the Dockerfile of an official agent template, see
[Customise an agent template](#customise-an-agent-template).

### The build cache

`sandpit template build` and `sandpit kit build` run each build in a builder
sandbox. At the end of a build, the daemon stops the builder sandbox and
keeps its disk, which has the build cache of Docker. The next build of the
same project starts the same builder sandbox, so a step that did not change
does not run again.

- Each project has its own builder sandbox and its own build cache. The
  project is the CONTEXT folder of `template build` or the folder of the kit.
  A Dockerfile outside CONTEXT is also part of the project. So the
  Dockerfile of one project cannot change the layers or the `RUN` cache
  mounts that a build of another project uses.
- Each base template (`--base`) of a project also has its own builder
  sandbox.
- A build with [`--secret`](#give-a-secret-to-a-build) does not use the build
  cache.
- Two builds at the same time do not share a builder sandbox. The second
  build gets a temporary one, which starts with no cache and goes at the end.
- A `FROM` image that is a template on the host needs no download. The
  registry mirror gives it to the builder sandbox from the template store.
  Use `--pull` to get a new image from the registry. A Dockerfile with
  `FROM --platform=...` always uses the registries.
- [`templates.build_cache_size`](configuration.md#keys) limits the size. The
  default is `20GiB`. When the cache is too large, the daemon removes the
  builder sandbox with the oldest use first. It keeps at most 16 builder
  sandboxes. `0` turns the build cache off.
- When you pull a new image for the base template, the next build starts with
  a new builder sandbox.

The builder sandboxes are not in `sandpit ls`. To see them, use
`sandpit template cache ls` or `sandpit ls -a`. `sandpit template cache prune`
removes them, and `sandpit reset` also does.

The builds of one project share its build cache. When a Dockerfile of the
project had a change that you do not trust, run
`sandpit template cache prune` before the next build.

The CLI tells the daemon each 15 seconds that its build still runs. When the
CLI stops with no clean end, for example after `kill -9` or a lost
connection, the daemon ends the build after 60 seconds. A build that you
stop with Ctrl-Z also ends after this time.

### Give a secret to a build

A build can need a secret, for example the token of a private package
registry. Do not use `--build-arg` or `COPY` for it: the image then has the
secret. Use `--secret`, and read the secret in a `RUN` step:

```dockerfile
FROM ghcr.io/itbm-labs/sandpit/base:1
COPY package.json package-lock.json ./
RUN --mount=type=secret,id=npm,target=/root/.npmrc npm ci
```

```console
$ sandpit template build -t my-tools:1 --secret id=npm,src=$HOME/.npmrc .
```

- `--secret id=ID,src=FILE` reads the value from a file on this computer.
  `--secret id=ID,env=NAME` reads it from an environment variable. The limit
  is 500 KiB for each secret.
- The value goes to the memory of the builder sandbox, not to its disk. The
  command line and the logs do not have it.
- A build with `--secret` does not use [the build cache](#the-build-cache),
  because a step can write the value to a layer, and the cache would keep
  that layer for the next build. The build gets a temporary builder sandbox,
  and each step runs. The daemon removes the builder sandbox at the end, also
  when the build fails. With `--keep`, the builder sandbox stays and can have
  the value on its disk.
- The build output shows `[secret]` in place of the value.
- Before the import, the command looks for the complete value in each file and
  in the configuration of the image. When it finds the value, it does not
  import the image. It does not look for a value with fewer than 8 bytes, and
  it does not find a value that a step changed, for example with Base64.
- `--secret` is not for `--official` and `sandpit kit build`.

For a complete example, see
[examples/custom-template](../examples/custom-template/README.md).

### Rules for a custom template

- Start from a [base template](#base-templates), or make sure that the image
  has a non-root user `agent` and `sudo`. `sandpit-init` makes the `agent`
  user if the image has none.
- Install the agent in the image. The base templates have no agent. When the
  image does not have the agent, `sandpit run claude` stops with the error
  `exec "claude": executable file not found in $PATH`. Then install the
  agent in the image, build it again and make a new sandbox.
- Install tools system-wide, for example in `/usr/local`. At start,
  `sandpit-init` gives the `agent` user the UID of your host user.
- Do not start services in the image. `sandpit-init` is PID 1. It starts
  `dockerd` itself when a program uses the Docker socket. The agent starts
  other services, for example a database server, with
  `sudo service <name> start`.
- Do not put secrets in the image. Use the [secret store](credentials.md).
- Set `WORKDIR`. A mountless sandbox starts there.

### Use a custom template as the default of an agent

Set the template of an agent in the settings. The template must have the
agent:

```console
$ sandpit settings set agents.claude registry.example.com/team/claude-pg:1
```

The new sandboxes of the agent then use this template. To use the template
of Sandpit again, run `sandpit settings unset agents.claude`.

In `settings.yaml`, the short form `claude: <template>` is the same as this
long form:

```yaml
agents:
  claude:
    template: registry.example.com/team/claude-pg:1
```

An agent has a template of its own or a [version](#agent-versions) in the
settings, not both. The name of a [base template](#base-templates) is not a
template of its own, so it can stand next to a version:

```yaml
agents:
  claude:
    template: docker
    version: latest
```

## Save a sandbox as a template

`sandpit template save` makes a new template from the changes on the disk
of a sandbox. Use it to keep the tools that you installed in a sandbox, for
example system packages or the configuration of a tool, for new sandboxes.

```console
$ sandpit template save --stop claude-my-app my-claude:1
Saving sandbox claude-my-app as my-claude:1...
save: stopping the sandbox
save: exporting the changes of the sandbox
save: starting the sandbox
Saved my-claude:1 (template 4b1d9e0c7a2f, sha256:4b1d9e0c7a2f…, 1.8 GiB, of which other templates share 1.7 GiB).
$ sandpit run claude --template my-claude:1
```

The new template has the layers of the template of the sandbox and one new
layer. The new layer has the files that the sandbox added, changed or
removed on its root file system. The command waits until the template is
ready. It shows the progress on stderr.

- The sandbox must be stopped. With `--stop`, the command stops a running
  sandbox first, and starts it again after the save. The sandbox starts
  again also when the save fails, when you cancel it, or when the daemon
  stops during the save. When the start fails, the command shows a
  warning, and the new template stays.
- Without `--stop`, a running sandbox gives the error
  `sandbox NAME is running` and the hint `Stop it first, or use --stop.`
- `TEMPLATE` is a registry reference with a tag, for example
  `my-claude:1`, or with no tag. It cannot have a digest, and it cannot
  be the name of an official template or of a base template. When
  another template has the name, the name moves to the new template, as for
  a pull.
- The new template keeps the labels of the template of the sandbox, so it
  has the same agent, command and rules. It also gets the labels
  `org.opencontainers.image.base.name` and
  `org.opencontainers.image.base.digest`, which name the template of the
  sandbox.
- `--format json` shows the new template. `-q` shows only the name.
- Press Ctrl-C to cancel the save. The daemon stops the export and removes
  the part of the layer that it wrote. When the save stopped the sandbox,
  the daemon starts it again. Press Ctrl-C again to stop the wait for that
  start. The API cancels a save with `DELETE /v1/operations/{id}`.

The save works on all backends. The gVisor backend reads the changes of
the sandbox on the host. A microVM backend (`libkrun`, `vz` and `openvmm`)
starts an export VM with the disk of the sandbox: 1 CPU, 512 MiB of memory,
no network card and no shared folders. The guest in the export VM writes the
changes, and the daemon reads them as untrusted data.

### What a saved template does not have

The new layer never has these paths:

| Paths | Why |
| --- | --- |
| `/proc`, `/sys`, `/dev`, `/run`, `/var/run`, `/tmp`, `/var/tmp` | Mount points and temporary files. |
| `/.sandpit`, `/etc/hosts`, `/etc/resolv.conf`, `/etc/hostname`, `/var/lib/sandpit`, the Sandpit CA files and the other files that `sandpit-init` writes | `sandpit-init` writes them again at each start. |
| `/var/lib/docker` | The Docker images, containers and volumes of the sandbox. |
| Shell and tool history files, for example `.bash_history`, `.zsh_history`, `.ash_history`, `.python_history`, `.psql_history` and `.viminfo`, in the home folders | They can hold commands with secret values. |
| The state of the agent | The sessions, the logs and the login files of the agent (see the next table). |
| The mounts | They are host folders, not the disk of the sandbox. |
| The [shadow folders](workspaces.md#shadow-folders) | They belong to the workspace. |
| The workspace in mountless and clone mode | Use `--include-workspace` to save it. |
| The paths of the label `io.sandpit.save.exclude` of the template | The template can name more paths. |
| Each path of `--exclude` | At most 64 paths. |

The state paths of the agents:

| Agent | Paths |
| --- | --- |
| `claude` | `~/.claude/projects`, `~/.claude/todos`, `~/.claude/shell-snapshots`, `~/.claude/statsig`, `~/.claude/.credentials.json` |
| `codex` | `~/.codex/sessions`, `~/.codex/log`, `~/.codex/history.jsonl`, `~/.codex/auth.json` |
| `gemini` | `~/.gemini/tmp`, `~/.gemini/oauth_creds.json`, `~/.gemini/google_accounts.json` |

- An `--exclude` path is an absolute guest path, for example
  `/var/cache/apt`, or a path that starts with `~/`. A `~/` path applies to
  the home folder of the agent user, to the home folder of the user that
  runs the agent and to `/root`. Put quotes around a `~/` path, so that
  your shell does not change it:

  ```console
  $ sandpit template save my-sandbox my-template:1 --exclude '~/.cache' --exclude /var/cache/apt
  ```

- In review mode, the changes that you did not apply never go into the
  template. They are on the upper layer of the review overlay, not on the
  root file system, and the workspace path is excluded. The changes stay in
  the review of the sandbox. See [Review mode](workspaces.md#review-mode).
- `--include-workspace` works only for a sandbox in mountless or clone mode.
  In the other modes, the workspace is a host folder.
- A template cannot hold sockets and devices. The command shows a warning
  with the number of these entries and some of their paths.
- The daemon removes the Sandpit CA from the CA bundles, the host Git
  identity from the `.gitconfig` files, and the registry mirror file
  `/etc/docker/certs.d/_default/hosts.toml` that `sandpit-init` wrote.
- The template can keep the key `oauthAccount` of `~/.claude.json`, because
  the file also holds other settings of Claude Code. When Sandpit wrote the
  account, a sandbox made from the template gets the account of its own
  login. The guest agent replaces the account at each start.

### Secret material

Before the template is ready, the daemon reads each file, link target,
name and extended attribute of the new layer, and looks for secret
material:

1. The placeholders of the sandbox.
2. The secret values that the sandbox uses, of the sandbox scope and of the
   global scope, when they have 8 bytes or more. For an OAuth login, the
   tokens. For an AWS key, each part of the key.
3. The placeholders of all sandboxes.
4. The OAuth placeholders of the daemon.

When the daemon finds secret material, the save stops, and the daemon
records no template. The error names at most 20 files and the kind of
material in each file. It never shows a value:

```console
$ sandpit template save my-sandbox my-template:1
Error: the disk of sandbox my-sandbox has secret material in 1 file: /home/agent/.config/tool/token (placeholder of the github service)
Hint: Remove these files in the sandbox, or exclude them with --exclude PATH.
```

Remove the files in the sandbox, or exclude them with `--exclude`. Then save
again.

### Limits of a save

- A save has a time limit of 3 hours, with the stop and the start of the
  sandbox. On a microVM backend, the export VM has a limit of 2 hours.
- The new layer can have at most 2,000,000 entries. Its size can be at most
  the disk limit of the sandbox, or 64 GiB when that is smaller. On the
  gVisor backend, you can also save a sandbox above its disk limit.
- The templates folder must have free disk space for the disk use of the
  sandbox, plus 1 GiB.
- The save stops when the upper layer has an overlay redirect or metacopy
  entry, for example a folder of the template that the kernel renamed. The
  error names the path. Sandpit turns off these overlay features, so this
  happens only with a kernel that does not obey the setting.
- On a microVM backend, the export accepts at most 1024 exclusions. Each
  `~/` path counts once for each home folder.

## Registry mirror

Docker Engine in a sandbox pulls container images through the registry
mirror of the daemon. The mirror keeps the image layers in a cache on the
host. The next pull of the same image is then fast, also in another
sandbox. The mirror can also use your registry credentials on the host.
Then a sandbox can pull your private images with no registry secret in the
sandbox.

### How the mirror works

- The mirror is at `http://registry.sandpit.internal:5000` in the guest.
  The gateway serves it on the private link of the sandbox. The gateway
  uses TLS to the registries.
- At the start of a sandbox with Docker, `sandpit-init` writes
  `/etc/docker/certs.d/_default/hosts.toml`. The first line of the file is
  `# written by sandpit-init`. With the containerd image store, Docker
  Engine sends the pulls of all registries to the mirror first.
- `sandpit-init` also starts dockerd with `--registry-mirror` and
  `--insecure-registry` for the mirror. With the classic image store, only
  the pulls of Docker Hub go to the mirror.
- When the registry does not give an image to the mirror (HTTP 401, 403
  or 404), the mirror answers 404. Docker Engine then pulls the image from
  the registry itself, through the policy of the sandbox. It uses the
  registry login of the guest, if the guest has one.
- The mirror does not keep tags. It asks the registry for the digest of
  each tag, and keeps the answer for 30 seconds. It keeps manifests and
  blobs by their digests, and checks each digest.
- A sandbox gets data from the cache only after a recent request to the
  registry. The policy of the sandbox must let the mirror reach the same
  repository in the last 30 seconds. Thus the policy applies also to the
  cache, and a sandbox with the `deny-all` preset cannot read the cache.
- The mirror does not use a registry on `localhost`, a loopback or private
  address, or a name of the sandbox network (`*.sandpit.internal`). It
  answers 404, and Docker Engine pulls from the registry itself.

### Settings of the mirror

Set these keys in `settings.yaml` (see
[Configuration](configuration.md#keys)):

| Key | Default | When a change applies |
| --- | --- | --- |
| `mirror.enabled` | `true` | At the next start of a sandbox. A running sandbox keeps the value of its start. |
| `mirror.max_size` | `20GiB` | At once for new downloads. `0` turns the cache off. The mirror then gets each pull from the registry, and removes the cache at its next hourly check. |
| `mirror.host_credentials` | `true` | At once. |
| `mirror.upstreams` | empty | At once. |

When the cache is full, the mirror removes the blobs that it used least
recently, until the cache is at 90% of `mirror.max_size`. It does this
check also once each hour, so a smaller `mirror.max_size` applies within
an hour. The mirror also keeps 2 GiB of free disk space. When a write to
the cache would leave less, the mirror sends the data to the guest and
does not keep it.

### The mirror and the network policy

The mirror asks the policy of the sandbox for each request to a registry.
The policy log shows these requests with the path type `mirror`. See
[Network policy](network-policy.md#registry-mirror).

- A registry can send the layers from another host, for example a CDN, and
  it can send the mirror to a token server. Each of these hosts needs its
  own allow rule. The `balanced` preset allows the hosts of Docker Hub,
  GitHub Container Registry, Quay and other public registries.
- When the policy refuses a host, the mirror answers 403 `DENIED`, and the
  pull fails. The deny record in the policy log names the refused host.
  Add a rule for that host, then pull again.

### Pull through the registry of your company

Some companies have their own registry that keeps copies of public images,
and block the public registries. With `mirror.upstreams`, the daemon pulls
from this registry in place of the public one:

```console
$ sandpit settings set mirror.upstreams.docker.io https://mirror.example.com/hub
$ sandpit settings set mirror.upstreams.ghcr.io https://mirror.example.com/ghcr
$ sandpit policy allow network mirror.example.com
```

- The setting applies to the templates, to the kits, and to the pulls of
  Docker Engine through the mirror.
- The path of the URL comes before the name of the repository. With the
  first command, `docker.io/library/alpine` comes from
  `mirror.example.com/hub/library/alpine`.
- The name of the image does not change. `sandpit template ls` and Docker
  Engine show the public name.
- A pull with a digest checks the digest, also when the image comes from your
  registry.
- For a tag, your registry decides which image the tag means.
- The daemon uses only your registry login for `mirror.example.com`. It does
  not send your login for the public registry to `mirror.example.com`. To log
  in, run `docker login mirror.example.com` on the host.
- For the pulls in a sandbox, the policy of the sandbox must allow your
  registry. The third command adds the rule for all sandboxes, also for the
  builder sandbox. A rule for the public registry is then not necessary.
- When your registry does not have an image, the error names your registry,
  and the hint names the entry of the setting that selects it.
  Docker Engine then tries the public registry itself, when the policy of the
  sandbox allows it.
- A sandbox with the mirror off does not use the setting for Docker Engine.

### Manage the cache

| Task | Command |
| --- | --- |
| Show the size of the cache | `sandpit df` (the `mirror` row) |
| Show the settings and the size of the cache | `sandpit system info` (the `Registry mirror` line) |
| Check the mirror | `sandpit doctor` (the `mirror` line) |
| Empty the cache, and remove all sandboxes | `sandpit reset` |

To empty only the cache, send a request to the API. Set `SOCK` to the
socket of the daemon, as in [Use the API with curl](api.md#use-the-api-with-curl):

```console
$ curl --unix-socket "$SOCK" -X DELETE http://sandpitd/v1/system/mirror
{"freed_bytes":1073741824}
```

The cache is in `<data>/mirror/` (see
[Configuration](configuration.md#files)). When the cache does not open
at the start of the daemon, the mirror is off, and the daemon log tells
why. Sandboxes then pull from the registries themselves.

### Your own Docker configuration

- A template can set `registry-mirrors` or `insecure-registries` in
  `/etc/docker/daemon.json`. Then `sandpit-init` does not give dockerd the
  flag for that key. dockerd does not start when a flag and the file set
  the same key. To use the mirror, add
  `http://registry.sandpit.internal:5000` to `registry-mirrors` and
  `registry.sandpit.internal:5000` to `insecure-registries`.
- A template can have its own `/etc/docker/certs.d/_default/hosts.toml`.
  When the first line of the file is not `# written by sandpit-init`,
  `sandpit-init` keeps the file and does not change it.
- When the mirror is off, `sandpit-init` removes the file that it wrote at
  an earlier start. `sandpit template save` also removes it from the new
  template.

### Private images and host credentials

With `mirror.host_credentials: true`, the mirror uses your registry
credentials on the host. It reads the Docker `config.json` file of the user
of the daemon, and uses its credential helpers. The file is in
`~/.docker/`, or in the folder of `DOCKER_CONFIG`. The credentials and the
registry tokens never go into a sandbox.

Each sandbox can then pull each private image that you can pull, when the
policy of the sandbox allows the registry. The agent in the sandbox can
read the files of these images. To stop this, set
`mirror.host_credentials: false`. The mirror then sends no credentials, and
a pull of a private image needs a registry login in the guest.

## Labels

OCI labels of a template tell Sandpit how to start the agent. The labels
of an image apply when you use it with `--template` or as the default
template of an agent. A label with a value that is not valid has no effect.
The labels do not change an agent whose
[agent file](agents.md#install-the-agent) gives the image.

| Label | Value | Effect |
| --- | --- | --- |
| `io.sandpit.agent.name` | A string, for example `claude` | The agent of the template. `sandpit template ls` shows it. |
| `io.sandpit.agent.version` | A string, for example `2.1.332` | The version of the agent. `sandpit template ls` and `sandpit agent ls` show it. The official templates have it. |
| `io.sandpit.agent.command` | A JSON array of strings | The start command of the agent. It replaces the command of the adapter. |
| `io.sandpit.agent.services` | A JSON array of service names | The [credential services](credentials.md#built-in-services) whose placeholders the agent gets. It replaces the services of the adapter. |
| `io.sandpit.agent.rules` | A JSON array of [host patterns](network-policy.md#host-patterns) | Hosts that the sandbox allows by default. It replaces the rules of the adapter. |
| `io.sandpit.agent.env` | A JSON object of strings | Environment variables of the agent. They are added to the variables of the adapter. |
| `io.sandpit.template.version` | A string, for example `"1"` | The version of the template format. |
| `io.sandpit.template.base` | `slim`, `docker` or `full` | The [base template](#base-templates) that the image starts from. The base templates set it, and the images that start from them inherit it. `sandpit run` uses it to warn you when a sandbox does not have what `--template` selects. |
| `io.sandpit.save.exclude` | A JSON array of guest paths, absolute or `~/...` | More paths that `sandpit template save` leaves out of a template of this image. A saved template keeps the label of its base. See [Save a sandbox as a template](#save-a-sandbox-as-a-template). |

The labels of the official Claude Code template:

```dockerfile
LABEL io.sandpit.agent.name="claude" \
      io.sandpit.agent.command='["claude","--dangerously-skip-permissions"]' \
      io.sandpit.agent.services='["anthropic","aws","github"]' \
      io.sandpit.agent.rules='["api.anthropic.com:443","claude.com:443","platform.claude.com:443","console.anthropic.com:443"]' \
      io.sandpit.agent.env='{"DISABLE_AUTOUPDATER":"1","CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC":"1"}' \
      io.sandpit.template.version="1"
```

The labels of the official templates:

| Template | Command | Services | Rules |
| --- | --- | --- | --- |
| `claude-code` | `claude --dangerously-skip-permissions` | `anthropic`, `aws`, `github` | `api.anthropic.com:443`, `claude.com:443`, `platform.claude.com:443`, `console.anthropic.com:443` |
| `codex` | `codex --dangerously-bypass-approvals-and-sandbox` | `openai`, `github` | `api.openai.com:443`, `auth.openai.com:443`, `chatgpt.com:443` |
| `gemini` | `gemini --yolo` | `google`, `github` | `generativelanguage.googleapis.com:443`, `accounts.google.com:443`, `oauth2.googleapis.com:443`, `cloudcode-pa.googleapis.com:443` |
| `copilot` | `copilot --yolo --no-auto-update --disable-client-telemetry` | `github`, `copilot` | `api.github.com:443`, `**.githubcopilot.com:443`, `copilot-proxy.githubusercontent.com:443` |
| `opencode` | `opencode` | `anthropic`, `openai`, `google`, `aws`, `openrouter`, `groq`, `mistral`, `xai`, `github` | `models.opencode.ai:443`, `opencode.ai:443`, and the API hosts of the model providers on port 443 |
| `kiro` | `kiro-cli chat --trust-all-tools` | `kiro`, `github` | The six hosts of the `kiro` service on port 443 |
| `docker-agent` | `docker-agent run --yolo /etc/docker-agent/sandpit.yaml` | `anthropic`, `openai`, `google`, `aws`, `openrouter`, `groq`, `mistral`, `xai`, `github` | The API hosts of the model providers and `models.dev`, on port 443 |
| `antigravity` | `agy --dangerously-skip-permissions` | `google`, `github` | `generativelanguage.googleapis.com:443`, `oauth2.googleapis.com:443`, `cloudcode-pa.googleapis.com:443`, `daily-cloudcode-pa.googleapis.com:443` |
| `cursor` | `cursor-agent --force --trust --approve-mcps` | `cursor`, `github` | `api2.cursor.sh:443` |
| `droid` | `droid --auto high` | `factory`, `github` | `api.factory.ai:443` |
| `goose` | `goose session` | `anthropic`, `openai`, `google`, `aws`, `openrouter`, `groq`, `mistral`, `xai`, `github` | The API hosts of the model providers on port 443 |
| `grok` | `grok --always-approve` | `xai`, `github` | `api.x.ai:443` |
| `pi` | `pi --approve` | `anthropic`, `openai`, `google`, `aws`, `openrouter`, `groq`, `mistral`, `xai`, `github` | `pi.dev:443`, and the API hosts of the model providers on port 443 |

The `env` labels of the agent templates:

| Template | Variables |
| --- | --- |
| `claude-code` | `DISABLE_AUTOUPDATER=1`, `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1`. The adapter adds more variables, also for a template that you made before. See [Claude Code with a Claude account](credentials.md#claude-code-with-a-claude-account). |
| `copilot` | `COPILOT_ALLOW_ALL=true`, `COPILOT_AUTO_UPDATE=false`, `COPILOT_TELEMETRY_DISABLED=true` |
| `opencode` | `OPENCODE_DISABLE_AUTOUPDATE=1` |
| `kiro` | `KIRO_DEFAULT_SETTINGS=/etc/kiro-cli/defaults.json` |
| `docker-agent` | `TELEMETRY_ENABLED=false`, `DOCKER_AGENT_HIDE_TELEMETRY_BANNER=1`, `DOCKER_AGENT_NO_TOUR=1` |
| `antigravity` | `AGY_CLI_DISABLE_AUTO_UPDATE=1` |
| `droid` | `FACTORY_DROID_AUTO_UPDATE_ENABLED=false` |
| `goose` | `GOOSE_MODE=auto`, `GOOSE_DISABLE_KEYRING=1`, `GOOSE_TELEMETRY_OFF=1` |
| `grok` | `GROK_DISABLE_AUTOUPDATER=1`, `GROK_TELEMETRY_ENABLED=0`, `DISABLE_TELEMETRY=1` |
| `pi` | `PI_SKIP_VERSION_CHECK=1` |

`COPILOT_ALLOW_ALL=true` trusts the working folder, so Copilot CLI does not
show its folder-trust prompt. It then loads the skills, plugins, MCP servers
and hooks of the workspace.

The `docker-agent` template has the agent file
`/etc/docker-agent/sandpit.yaml`. The build makes it from the default agent
of Docker Agent, and adds the MCP gateway of the sandbox as the toolset
`mcp-gateway`. The toolset reads the variables `MCP_GATEWAY_URL` and
`MCP_SENTINEL_TOKEN_NAME` when Docker Agent starts, so the file holds no
token. The toolset has `allow_private_ips: true`, because the gateway has a
private address. Without this field, Docker Agent does not connect to the
gateway. See [Agents in the sandbox](mcp.md#agents-in-the-sandbox).
Docker Agent gets its model catalogue from `models.dev`.

The commands `agy`, `cursor-agent`, `droid` and `goose` of their templates
are short scripts that start the program of the vendor. [Agents](agents.md)
tells what they set.

### Other agents

To run an agent that has no adapter, write an agent file: one YAML file with
the install lines and the commands of the agent. You then make no image. See
[Your own agents](agents.md#your-own-agents).

You can also make a template with the agent and a command label, and use it
with the `shell` agent. This example starts from `base:1-slim`, because the
agent needs no Docker Engine. If the agent must run containers, start from
`base:1-docker`:

```dockerfile
FROM ghcr.io/itbm-labs/sandpit/base:1-slim

USER root
RUN npm install --global --prefix /usr/local my-agent@1.2.3
LABEL io.sandpit.agent.command='["my-agent","--no-prompts"]' \
      io.sandpit.agent.services='["anthropic","github"]' \
      io.sandpit.agent.rules='["api.anthropic.com:443"]'
USER agent
```

```console
$ sandpit template build -t my-agent:1 .
$ sandpit run shell --template my-agent:1
```

The rules of a template apply only to the sandboxes of that template. Only
you can add lifecycle hooks; a template cannot add them.

## Kit images

A kit is an OCI image with the kit descriptor annotation
`vnd.docker.sandbox.kit.descriptor`. The daemon applies the kit as the
Docker Sandbox Kit Specification v3 tells. See [Kits](kits.md).

The template store also keeps the kits:

- `sandpit kit pull REF` and `sandpit kit build DIR` put a kit in the
  store. `sandpit kit ls` lists the kits, and `sandpit kit rm` removes
  them.
- `sandpit template ls` does not show a kit, and `sandpit template rm`
  does not remove it.
- An OCI layout that `sandpit template pull --tag` imports becomes a kit,
  not a template, when its image has the kit descriptor annotation.
- A sandbox from kits gets an image that the daemon composes from its
  kits. This image is the template of the sandbox. `sandpit template ls`
  does not show it, and it stays while the sandbox uses it.
- A sandbox from kits cannot also have a template: `--template` does not
  work with `--kit`.
- The `io.sandpit.agent.*` labels of a kit image do not apply. The
  permissions of a kit sandbox come only from the kit descriptors.

When `sandpit template save` saves a kit sandbox, it removes the values
and the placeholders of kit credentials.
