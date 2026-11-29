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

A pull prepares the image for the default backend. A sandbox of the other
backend prepares it at its first start. The start then shows "building the
base disk" or "unpacking N layers".

The daemon pulls a template the first time that a sandbox needs it. A
sandbox keeps the template digest that it started with. To get a new
version for an existing sandbox, remove the sandbox and make a new one.

## Official templates

The base template `ghcr.io/sandpit/base:1` is on `ghcr.io/sandpit`. The
agent templates are not published. Each agent template is a Dockerfile in
the `templates/` folder of the repository, and it starts from the base
template. The Sandpit binaries contain these files, and Sandpit builds an
agent template on your computer the first time that you use the agent.
See [Agent templates on first use](#agent-templates-on-first-use).

| Template | Contents | Agent | Published |
| --- | --- | --- | --- |
| `ghcr.io/sandpit/base:1` | Debian stable, Docker Engine with Buildx and Compose, Git, GitHub CLI, make, jq, ripgrep, curl, the C compiler. Node.js LTS, Python 3 with uv, Go, PHP with Composer, Ruby with Bundler, Java with Maven, Rust. PostgreSQL, MariaDB, Valkey (a fork of Redis), SQLite. Playwright with Chromium. The non-root user `agent` with `sudo`. See [Contents of the base template](#contents-of-the-base-template). | `shell` | Yes |
| `claude-code` | The base template and Claude Code. | `claude` | No |
| `codex` | The base template and the OpenAI Codex CLI. | `codex` | No |
| `gemini` | The base template and Gemini CLI. | `gemini` | No |
| `copilot` | The base template and GitHub Copilot CLI. | `copilot` | No |
| `opencode` | The base template and OpenCode. | `opencode` | No |
| `kiro` | The base template and Kiro CLI. | `kiro` | No |

The base template:

- The tag `1` is the template version. It moves to each new build.
- Each build also has a tag with its date, for example `1-20261130`.
- CI builds the base template again each week, so that it gets security
  fixes.
- The image is for `linux/amd64` and `linux/arm64`.
- The image has a keyless cosign (Sigstore) signature.
- For `linux/amd64`, the image is 1.47 GB compressed (the download) and
  5.72 GB unpacked.

The agent templates:

- CI builds each agent template for `linux/amd64` and `linux/arm64` to
  check its Dockerfile. CI does not push or sign the agent templates.
- Each Dockerfile pins the version of the agent. A new version of the
  agent comes with a new version of Sandpit. The README of each template
  gives its build arguments.
- The `kiro` template downloads the Kiro CLI release archive from
  `prod.download.cli.kiro.dev` and checks its SHA-256. The Sandpit project
  does not redistribute Kiro CLI.

### Contents of the base template

The base template has these tools. `templates/base/README.md` gives the
versions, the build arguments and the environment variables.

| Group | Tools |
| --- | --- |
| System | Debian 13 "trixie" (slim), Docker Engine with Buildx and Compose, Git, GitHub CLI, `make`, `jq`, `ripgrep`, `curl`, the OpenSSH client, `build-essential`, `pkg-config` |
| Languages | Node.js LTS with npm, Python 3 with pip, venv and uv, Go, PHP 8.4 with Composer, Ruby 3.3 with Bundler, OpenJDK 21 with Maven, Rust (stable) with rustup, Cargo, Clippy and rustfmt |
| Databases | PostgreSQL 17, MariaDB 11.8, Valkey 8.1 (the BSD-licensed fork of Redis) and SQLite 3, with their clients |
| Browser | Playwright 1.65 with Chromium (Chrome for Testing), and the system libraries and fonts of Chromium |

The database servers do not start with the sandbox. To use a server, start
it in the sandbox:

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

Playwright keeps its browsers in `/opt/ms-playwright`
(`PLAYWRIGHT_BROWSERS_PATH`). All users can write to this folder. A project
that pins another Playwright version can add its own browser with
`npx playwright install chromium`, with no root. This download needs the
hosts `cdn.playwright.dev:443` and `storage.googleapis.com:443` in the
network policy of the sandbox.

### Build the base template

CI builds and publishes the base template. To build it yourself, use
`docker buildx build` on `templates/base`. The build needs these hosts on
port 443:

| Use | Hosts |
| --- | --- |
| Base images | Docker Hub (`debian:trixie-slim`, `docker/dockerfile:1`), `ghcr.io` and `pkg-containers.githubusercontent.com` (the uv image) |
| Debian packages | `deb.debian.org`, `download.docker.com`, `cli.github.com` |
| Languages | `nodejs.org`, `go.dev`, `dl.google.com`, `getcomposer.org`, `static.rust-lang.org` |
| Playwright | `registry.npmjs.org`, `cdn.playwright.dev`, `storage.googleapis.com` |

The build checks the SHA-256 of each download. Playwright does not check
its browser downloads, so `templates/base/playwright-browsers.sha256` pins
the SHA-256 of each browser archive.

### Verify the base template

Sandpit does not check the signature when it pulls a template. To check it
yourself, use [cosign](https://docs.sigstore.dev/cosign/system_config/installation/):

```console
$ cosign verify ghcr.io/sandpit/base:1 \
    --certificate-identity-regexp '^https://github.com/itbm/sandpit/\.github/workflows/templates\.yml@' \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## Agent templates on first use

The first `sandpit run AGENT` or `sandpit create AGENT` builds the official
template of the agent, when the host does not have it. This happens once
for each Sandpit version. The command shows one line, then the build
output, and then makes the sandbox:

```console
$ sandpit run claude
Building the claude-code template. This happens once for each Sandpit version and can take some minutes.
Making the builder sandbox sandpit-build-85520e from ghcr.io/sandpit/base:1...
...
Built sandpit.invalid/claude-code:3f9a1c2b7d4e (template dac15bdb4c4e, 1.8 GiB).
Creating sandbox claude-my-app for the agent claude...
```

`sandpit template build --official NAME` does the same build at any time,
for example before you go offline:

```console
$ sandpit template build --official claude-code
```

The build:

1. The CLI checks that the network policy allows the hosts of the build
   (see the table below). It does not change the policy.
2. The CLI makes a builder sandbox from the base template, as
   `sandpit template build` does.
3. The CLI copies the build files of the template from the Sandpit binary
   into the builder sandbox. It also copies the base template from the
   template store, so that the build does not download it again.
4. Docker in the builder sandbox runs the target of the template in
   `templates/docker-bake.hcl`, as CI does. Only the agent layers are new.
5. The CLI imports the image and removes the builder sandbox. Then it makes
   your sandbox.

A build takes some minutes. Docker in the builder sandbox first loads and
unpacks the base template, and then downloads the agent. The build needs
free disk until it ends. The builder sandbox holds the base template, its
unpacked files and the image archive: about 9 GB for
`ghcr.io/sandpit/base:1`. The host holds a copy of the archive during the
import.

When two commands need the same template at the same time, the second
command waits until the first one ends, and then uses its template. A file
in the runtime folder of the CLI is the lock.

### Names of the official templates

Each official agent template has a name such as
`sandpit.invalid/claude-code:3f9a1c2b7d4e`. `sandpit template ls` shows
the official templates that you built.

- The tag is a hash of the build inputs: the files of the template folder
  (not the README), `templates/docker-bake.hcl`, and the reference of the
  base template.
- A Sandpit version that changes an input gives a new name. The next use of
  the agent then builds the new template. An existing sandbox keeps its
  template.
- The registry host `sandpit.invalid` never resolves, so no registry can
  give an image with an official name. Only a build on your computer makes
  it. The daemon never pulls an official name.
- The daemon does not build templates. When a sandbox needs an official
  template that the host does not have, `POST /v1/sandboxes` fails at once
  with `not_found` and the hint
  `Build it once with the CLI: sandpit run AGENT, or sandpit template build --official NAME`.
- Remove an old official template with `sandpit template rm` when no
  sandbox uses it.

### Network hosts of the build

The builder sandbox uses your network policy. The CLI checks these hosts
on port 443 before the build, and names the hosts that the policy does not
allow:

| Template | Hosts |
| --- | --- |
| All | Docker Hub, for the Dockerfile frontend `docker/dockerfile:1`: `registry-1.docker.io`, `auth.docker.io`, `production.cloudflare.docker.com` |
| `claude-code`, `codex`, `gemini`, `copilot`, `opencode` | `registry.npmjs.org` |
| `kiro` | `prod.download.cli.kiro.dev` |

The `balanced` preset allows all these hosts except
`prod.download.cli.kiro.dev`. For the `kiro` template, add a rule:

```console
$ sandpit policy allow network prod.download.cli.kiro.dev:443
```

The CLI reads the base template from the template store of the daemon.
When it cannot, for example when the daemon runs as another user, the
build downloads the base template again from its registry. The CLI then
also checks the hosts of that registry: for `ghcr.io/sandpit/base:1`,
`ghcr.io` and `pkg-containers.githubusercontent.com`.

### Security updates of the base template

CI builds the base template again each week. The name of an official agent
template does not change when the base template changes. To get the new
base template in your agent templates:

```console
$ sandpit template pull ghcr.io/sandpit/base:1
$ sandpit template build --official claude-code
```

The new image gets the name of the official template, and the old image
loses it. New sandboxes use the new image. Remove and make a sandbox again
to give it the new image.

### Use another base template

The setting `templates.base_image` in `~/.config/sandpit/settings.yaml`
changes the base template of the official agent templates, of the builder
sandbox of `sandpit template build`, and of the `shell` agent:

```yaml
templates:
  base_image: registry.example.com/mirror/sandpit-base:1
```

- The image must be a registry reference. It must have Docker Engine with
  Buildx, because the builder sandbox runs from it.
- Another base template gives other names to the official agent templates,
  so the next use of each agent builds its template again.
- Packagers can change the default at build time. See
  [Install](install.md#change-the-default-base-template).

### Customise an agent template

To change a build argument of an official template, for example the
version of the agent, build a custom template from the official files and
give it a name:

```console
$ sandpit template build --official codex --build-arg CODEX_VERSION=0.172.0 -t my-codex:1
$ sandpit run codex --template my-codex:1
```

The README of each template folder gives its build arguments. To use the
template each time, set it as the default of the agent. See
[Use a custom template as the default of an agent](#use-a-custom-template-as-the-default-of-an-agent).

For larger changes, copy the Dockerfile from `templates/NAME/` and change
it. Start it from the base template, `FROM ghcr.io/sandpit/base:1`, not
from an official agent template name: the name changes with each Sandpit
version, and the builder sandbox does not have the image.

## Manage templates

| Task | Command |
| --- | --- |
| List the templates on the host | `sandpit template ls` |
| Pull a template | `sandpit template pull ghcr.io/sandpit/base:1` |
| Build an official agent template | `sandpit template build --official claude-code` |
| Remove a template that no sandbox uses | `sandpit template rm copilot:1` |
| Show the disk use | `sandpit df` |

`sandpit df` counts the base disks in the disk use of the templates.

When you pull a tag again and it points to a new image, the old template
loses the tag. The daemon removes it at once if no sandbox uses it. Else it
stays, with its digest as its reference, and the daemon removes it when the
last sandbox that uses it is removed, or at the next daemon start. A
template that has a tag stays until you remove it with `sandpit template rm`.

`sandpit template pull` also accepts a local image:

| Reference | Source |
| --- | --- |
| `registry.example.com/team/tools:2` | A registry. The default registry is `docker.io`, and the default tag is `latest`. |
| `oci-layout:/path/to/layout[:tag]` | An OCI image layout folder. |
| `docker-archive:/path/to/image.tar` | A tar file from `docker save`. |

### Base disks

The microVM backends keep one base disk for each template image, in
`<data>/templates/disks/` (see
[Configuration](configuration.md#files)).

- A builder VM makes the base disk. It has 1 CPU, 512 MiB of memory and no
  network card. The daemon sends the layers of the image into the builder
  VM, and the guest unpacks them there. The host does not unpack them.
- The base disk is an ext4 disk file of 2 GiB plus 4 times the compressed
  size of the layers. It is a sparse file, so it uses host disk space only
  for its data.
- The file has mode 0444. Each microVM of the template opens it read-only.
- `sandpit template ls --format json` shows the disk space of the base
  disk as `base_disk_bytes`. The `SIZE` column does not include it.
- `sandpit template rm` removes the base disk with the template. A template
  that a sandbox uses stays.

## Make a custom template

1. Write a Dockerfile that starts from the base template:

   ```dockerfile
   FROM ghcr.io/sandpit/base:1

   USER root
   RUN apt-get update \
    && apt-get install -y --no-install-recommends libpq-dev \
    && rm -rf /var/lib/apt/lists/*
   USER agent
   ```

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

- The builder sandbox starts from the base template and uses your network
  policy. The policy must allow the registries of the `FROM` images.
- The command removes the builder sandbox at the end. Use `--keep` to keep
  it and look for errors.
- The command imports the image only when the archive from the builder
  sandbox has one image with the tag of `-t` and no other tag. The import
  records each tag of the archive as a template name, so a build cannot
  replace another template.
- Docker in a gVisor sandbox is limited, so some builds can fail with this
  command. On the microVM backends, the builder sandbox runs the full
  Docker Engine.

`sandpit template save`, which makes a template from the changes on a
sandbox disk, comes in phase 3.

### Rules for a custom template

- Start from `ghcr.io/sandpit/base:1`, or make sure that the image has a
  non-root user `agent` and `sudo`. `sandpit-init` makes the `agent` user if
  the image has none.
- Install tools system-wide, for example in `/usr/local`. At start,
  `sandpit-init` gives the `agent` user the UID of your host user.
- Do not start services in the image. `sandpit-init` is PID 1. It starts
  `dockerd` itself when a program uses the Docker socket. The agent starts
  other services, for example a database server, with
  `sudo service <name> start`.
- Do not put secrets in the image. Use the [secret store](credentials.md).
- Set `WORKDIR`. A mountless sandbox starts there.

### Use a custom template as the default of an agent

Set the template of an agent in `~/.config/sandpit/settings.yaml`:

```yaml
agents:
  claude: registry.example.com/team/claude-pg:1
```

Then tell the daemon to read the settings again:

```console
$ systemctl --user reload sandpitd
```

## Labels

OCI labels of a template tell Sandpit how to start the agent. The labels
of an image apply when you use it with `--template` or as the default
template of an agent. A label with a value that is not valid has no effect.

| Label | Value | Effect |
| --- | --- | --- |
| `io.sandpit.agent.name` | A string, for example `claude` | The agent of the template. `sandpit template ls` shows it. |
| `io.sandpit.agent.command` | A JSON array of strings | The start command of the agent. It replaces the command of the adapter. |
| `io.sandpit.agent.services` | A JSON array of service names | The [credential services](credentials.md#built-in-services) whose placeholders the agent gets. It replaces the services of the adapter. |
| `io.sandpit.agent.rules` | A JSON array of [host patterns](network-policy.md#host-patterns) | Hosts that the sandbox allows by default. It replaces the rules of the adapter. |
| `io.sandpit.agent.env` | A JSON object of strings | Environment variables of the agent. They are added to the variables of the adapter. |
| `io.sandpit.template.version` | A string, for example `"1"` | The version of the template format. |

The labels of the official Claude Code template:

```dockerfile
LABEL io.sandpit.agent.name="claude" \
      io.sandpit.agent.command='["claude","--dangerously-skip-permissions"]' \
      io.sandpit.agent.services='["anthropic","aws","github"]' \
      io.sandpit.agent.rules='["api.anthropic.com:443"]' \
      io.sandpit.agent.env='{"DISABLE_AUTOUPDATER":"1","CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC":"1"}' \
      io.sandpit.template.version="1"
```

The labels of the official templates:

| Template | Command | Services | Rules |
| --- | --- | --- | --- |
| `claude-code` | `claude --dangerously-skip-permissions` | `anthropic`, `aws`, `github` | `api.anthropic.com:443` |
| `codex` | `codex --dangerously-bypass-approvals-and-sandbox` | `openai`, `github` | `api.openai.com:443` |
| `gemini` | `gemini --yolo` | `google`, `github` | `generativelanguage.googleapis.com:443` |
| `copilot` | `copilot --yolo --no-auto-update --disable-client-telemetry` | `github`, `copilot` | `api.github.com:443`, `**.githubcopilot.com:443`, `copilot-proxy.githubusercontent.com:443` |
| `opencode` | `opencode` | `anthropic`, `openai`, `google`, `aws`, `openrouter`, `groq`, `mistral`, `xai`, `github` | `models.opencode.ai:443`, `opencode.ai:443`, and the API hosts of the model providers on port 443 |
| `kiro` | `kiro-cli chat --trust-all-tools` | `kiro`, `github` | The six hosts of the `kiro` service on port 443 |

The `env` labels of the agent templates:

| Template | Variables |
| --- | --- |
| `claude-code` | `DISABLE_AUTOUPDATER=1`, `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1` |
| `copilot` | `COPILOT_ALLOW_ALL=true`, `COPILOT_AUTO_UPDATE=false`, `COPILOT_TELEMETRY_DISABLED=true` |
| `opencode` | `OPENCODE_DISABLE_AUTOUPDATE=1` |
| `kiro` | `KIRO_DEFAULT_SETTINGS=/etc/kiro-cli/defaults.json` |

`COPILOT_ALLOW_ALL=true` trusts the working folder, so Copilot CLI does not
show its folder-trust prompt. It then loads the skills, plugins, MCP servers
and hooks of the workspace.

### Other agents

To run an agent that has no adapter, make a template with the agent and a
command label, and use it with the `shell` agent:

```dockerfile
FROM ghcr.io/sandpit/base:1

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

## Kits

A runtime for the Docker Sandbox Kit Specification v3 comes in phase 4. The
daemon then reads the kit descriptor annotation
`vnd.docker.sandbox.kit.descriptor` and applies the kit.
