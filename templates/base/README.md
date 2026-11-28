# Sandpit base template

`ghcr.io/sandpit/base:1` is the base image of all official Sandpit
templates. Use it as the base image of your own templates.

## Contents

- Debian stable (Debian 13 "trixie", slim image).
- Docker Engine with the Buildx and Compose plugins. `sandpit-init` starts
  `dockerd` on the first use of the Docker socket.
- Git, GitHub CLI (`gh`), Node.js LTS with npm, Python 3 with `pip`, `venv`
  and `uv`, Go, `make`, `jq`, `ripgrep`, `curl`, CA certificates and the
  OpenSSH client.
- The non-root user `agent` with the home folder `/home/agent` and
  password-less `sudo`. The user is in the `docker` group.
- The working folder `/home/agent/workspace`. A mountless sandbox uses this
  folder.
- The label `io.sandpit.template.version="1"`.

At sandbox start, `sandpit-init` gives the `agent` user the UID of your host
user. File ownership in the workspace then stays correct on the host.

## Build

The image needs BuildKit, because it uses `TARGETARCH`.

```console
$ docker buildx build --platform linux/amd64,linux/arm64 -t my-registry/base:1 templates/base
```

Build arguments:

| Argument | Default | Use |
| --- | --- | --- |
| `NODE_MAJOR` | `26` | The Node.js LTS line. |
| `GO_VERSION` | empty | The Go release, for example `go1.27.4`. Empty means the latest stable release. |

CI builds the image again each week, so that it gets the security fixes of
Debian, Node.js and Go. See `.github/workflows/templates.yml`.

To build all the official templates, each agent template on this base
image, run this command from the root of the repository:

```console
$ docker buildx bake --file templates/docker-bake.hcl
```

## Custom templates

Start your Dockerfile with this line:

```dockerfile
FROM ghcr.io/sandpit/base:1
```

Change to `root` to install packages, and change back to `agent` at the end:

```dockerfile
FROM ghcr.io/sandpit/base:1
USER root
RUN apt-get update && apt-get install -y --no-install-recommends postgresql-client \
 && rm -rf /var/lib/apt/lists/*
USER agent
```

See [docs/templates.md](../../docs/templates.md) for the labels and for the
use of a custom template.
