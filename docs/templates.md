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

The official templates are on `ghcr.io/sandpit`.

| Template | Contents | Agent |
| --- | --- | --- |
| `ghcr.io/sandpit/base:1` | Debian stable, Docker Engine with Buildx and Compose, Git, GitHub CLI, Node.js LTS, Python 3 with uv, Go, make, jq, ripgrep, curl. The non-root user `agent` with `sudo`. | `shell` |
| `ghcr.io/sandpit/claude-code:1` | The base template and Claude Code. | `claude` |
| `ghcr.io/sandpit/codex:1` | The base template and the OpenAI Codex CLI. | `codex` |
| `ghcr.io/sandpit/gemini:1` | The base template and Gemini CLI. | `gemini` |

- The tag `1` is the template version. It moves to each new build.
- Each build also has a tag with its date, for example `1-20261130`.
- CI builds all official templates again each week, so that they get
  security fixes.
- Each image is for `linux/amd64` and `linux/arm64`.
- Each image has a keyless cosign (Sigstore) signature.

The Dockerfiles are in the `templates/` folder of the repository.

### Verify an official template

Phase 1 does not check the signature when it pulls a template. To check it
yourself, use [cosign](https://docs.sigstore.dev/cosign/system_config/installation/):

```console
$ cosign verify ghcr.io/sandpit/claude-code:1 \
    --certificate-identity-regexp '^https://github.com/itbm/sandpit/\.github/workflows/templates\.yml@' \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

## Manage templates

| Task | Command |
| --- | --- |
| List the templates on the host | `sandpit template ls` |
| Pull a template | `sandpit template pull ghcr.io/sandpit/claude-code:1` |
| Remove a template that no sandbox uses | `sandpit template rm ghcr.io/sandpit/claude-code:1` |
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
    && apt-get install -y --no-install-recommends postgresql-client \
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
  `dockerd` itself when a program uses the Docker socket.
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

The rules of a template apply only to the sandboxes of that template. Only
you can add lifecycle hooks; a template cannot add them.

## Kits

A runtime for the Docker Sandbox Kit Specification v3 comes in phase 4. The
daemon then reads the kit descriptor annotation
`vnd.docker.sandbox.kit.descriptor` and applies the kit.
