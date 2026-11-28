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
2. The daemon unpacks the image one time. All sandboxes of the template
   share the unpacked files, read-only.
3. Each sandbox writes its changes to its own disk.

The daemon pulls a template the first time that a sandbox needs it. A
sandbox keeps the template digest that it started with. To get a new
version for an existing sandbox, remove the sandbox and make a new one.

## Official templates

The base template `ghcr.io/sandpit/base:1` is on `ghcr.io/sandpit`. The
agent templates are not published. Each agent template is a Dockerfile in
the `templates/` folder of the repository, and it starts from the base
template. The folder of an agent template has the name of the template,
for example `templates/copilot`. You build an agent template on your
computer. See [Build an agent template](#build-an-agent-template).

| Template | Contents | Agent | Published |
| --- | --- | --- | --- |
| `ghcr.io/sandpit/base:1` | Debian stable, Docker Engine with Buildx and Compose, Git, GitHub CLI, make, jq, ripgrep, curl, the C compiler. Node.js LTS, Python 3 with uv, Go, PHP with Composer, Ruby with Bundler, Java with Maven, Rust. PostgreSQL, MariaDB, Redis, SQLite. Playwright with Chromium. The non-root user `agent` with `sudo`. See [Contents of the base template](#contents-of-the-base-template). | `shell` | Yes |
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
- The Dockerfiles of `copilot`, `opencode` and `kiro` pin the version of
  the agent. A new version of the agent comes with a new version of
  Sandpit. The README of each template gives its build arguments.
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
| Databases | PostgreSQL 17, MariaDB 11.8, Redis 8.0 and SQLite 3, with their clients |
| Browser | Playwright 1.65 with Chromium (Chrome for Testing), and the system libraries and fonts of Chromium |

The database servers do not start with the sandbox. To use a server, start
it in the sandbox:

```console
$ sudo service postgresql start
$ psql -c 'SELECT version()'
```

- The service names are `postgresql`, `mariadb` and `redis-server`.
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

### Build an agent template

1. Get the `templates/` folder of the Sandpit version that you use, for
   example from a clone of the repository.

2. Build the template in a builder sandbox:

   ```console
   $ sandpit template build -t copilot:1 templates/copilot
   ```

3. Start the agent with the template:

   ```console
   $ sandpit run copilot --template copilot:1
   ```

To use the template each time, set it as the default of the agent. See
[Use a custom template as the default of an agent](#use-a-custom-template-as-the-default-of-an-agent).

The builder sandbox uses your network policy. The policy must allow these
hosts:

| Template | Hosts |
| --- | --- |
| All | The registry of the base template (`ghcr.io`, `pkg-containers.githubusercontent.com`) and Docker Hub (for `docker/dockerfile:1`) |
| `claude-code`, `codex`, `gemini`, `copilot`, `opencode` | `registry.npmjs.org` |
| `kiro` | `prod.download.cli.kiro.dev` |

The `balanced` preset allows all these hosts except
`prod.download.cli.kiro.dev`. For the `kiro` template, add a rule:

```console
$ sandpit policy allow network prod.download.cli.kiro.dev:443
```

## Manage templates

| Task | Command |
| --- | --- |
| List the templates on the host | `sandpit template ls` |
| Pull a template | `sandpit template pull ghcr.io/sandpit/base:1` |
| Remove a template that no sandbox uses | `sandpit template rm copilot:1` |
| Show the disk use | `sandpit df` |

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
  command.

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
