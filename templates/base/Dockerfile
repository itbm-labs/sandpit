# syntax=docker/dockerfile:1
#
# Sandpit base template: ghcr.io/sandpit/base:1
#
# Debian stable with the tools that coding agents use: Docker Engine with the
# Buildx and Compose plugins, Git, GitHub CLI, Node.js LTS, Python 3 with uv,
# Go, make, jq, ripgrep, curl and CA certificates. The non-root user "agent"
# has password-less sudo. The agent templates and custom templates start
# with "FROM ghcr.io/sandpit/base:1".
#
# At sandbox start, sandpit-init (PID 1 of the guest) gives the "agent" user
# the UID of the host user, so that file ownership stays correct on the host.
#
# CI builds this image again each week, so that it gets the security fixes
# of Debian, Node.js and Go. The Debian image stays pinned by digest (and
# Dependabot updates the pin), so the first RUN upgrades the packages that
# the image already has to the versions of trixie-security and
# trixie-updates. NODE_MAJOR selects the Node.js LTS line. GO_VERSION empty
# means the latest stable Go release.

FROM ghcr.io/astral-sh/uv:0.13.10@sha256:a3ea1357342c1a4bf9a0c53a3deb1b55379aefa037338d8113d5771efa01774f AS uv

FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0

ARG TARGETARCH
ARG NODE_MAJOR=26
ARG GO_VERSION=
# OpenPGP fingerprints of the apt repository keys.
ARG DOCKER_KEY_FPR=9DC858229FC7DD38854AE2D88D81803C0EBFCD88
ARG GH_KEY_FPR=7F38BBB59D064DBCB3D84D725612B36462313325
ARG DEBIAN_FRONTEND=noninteractive

SHELL ["/bin/bash", "-o", "pipefail", "-c"]

# Debian packages. apt-get install does not upgrade the packages of the
# pinned image, so full-upgrade comes first and gets their security fixes.
# The Node.js binaries from nodejs.org need libatomic1.
RUN apt-get update \
 && apt-get full-upgrade -y --no-install-recommends \
 && apt-get install -y --no-install-recommends \
      ca-certificates curl gnupg git make jq ripgrep sudo less procps \
      openssh-client unzip xz-utils iproute2 libatomic1 \
      python3 python3-venv python3-pip python-is-python3 \
 && rm -rf /var/lib/apt/lists/*

# Docker Engine, Buildx, Compose and GitHub CLI from their apt repositories.
# The build stops if a repository key has another fingerprint. policy-rc.d
# stops the package scripts from starting dockerd during the build;
# sandpit-init starts dockerd on the first use of the Docker socket.
RUN install -d -m 0755 /etc/apt/keyrings \
 && curl -fsSL --proto '=https' https://download.docker.com/linux/debian/gpg -o /etc/apt/keyrings/docker.asc \
 && gpg --show-keys --with-colons /etc/apt/keyrings/docker.asc | grep -q "^fpr:::::::::${DOCKER_KEY_FPR}:" \
 && curl -fsSL --proto '=https' https://cli.github.com/packages/githubcli-archive-keyring.gpg -o /etc/apt/keyrings/githubcli.gpg \
 && gpg --show-keys --with-colons /etc/apt/keyrings/githubcli.gpg | grep -q "^fpr:::::::::${GH_KEY_FPR}:" \
 && chmod 0644 /etc/apt/keyrings/docker.asc /etc/apt/keyrings/githubcli.gpg \
 && . /etc/os-release \
 && echo "deb [arch=${TARGETARCH} signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/debian ${VERSION_CODENAME} stable" \
      > /etc/apt/sources.list.d/docker.list \
 && echo "deb [arch=${TARGETARCH} signed-by=/etc/apt/keyrings/githubcli.gpg] https://cli.github.com/packages stable main" \
      > /etc/apt/sources.list.d/github-cli.list \
 && printf '#!/bin/sh\nexit 101\n' > /usr/sbin/policy-rc.d && chmod 0755 /usr/sbin/policy-rc.d \
 && apt-get update \
 && apt-get install -y --no-install-recommends \
      docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin gh \
 && rm -f /usr/sbin/policy-rc.d \
 && rm -rf /var/lib/apt/lists/* \
 && docker --version && docker buildx version && docker compose version && gh --version

# Node.js LTS from nodejs.org. The build checks the SHA-256 of the archive.
RUN set -eux; \
    case "${TARGETARCH}" in \
      amd64) arch=x64 ;; \
      arm64) arch=arm64 ;; \
      *) echo "unsupported architecture ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    base="https://nodejs.org/dist/latest-v${NODE_MAJOR}.x"; \
    tmp="$(mktemp -d)"; cd "$tmp"; \
    curl -fsSLO --proto '=https' "${base}/SHASUMS256.txt"; \
    file="$(grep -oE "node-v[0-9]+\.[0-9]+\.[0-9]+-linux-${arch}\.tar\.xz" SHASUMS256.txt | head -n1)"; \
    test -n "${file}"; \
    curl -fsSLO --proto '=https' "${base}/${file}"; \
    grep "  ${file}\$" SHASUMS256.txt | sha256sum -c -; \
    tar -xJf "${file}" -C /usr/local --strip-components=1 --no-same-owner \
      --exclude='node-v*/CHANGELOG.md' --exclude='node-v*/README.md'; \
    install -d /usr/local/share/doc/node; \
    mv /usr/local/LICENSE /usr/local/share/doc/node/LICENSE; \
    cd /; rm -rf "$tmp"; \
    node --version; npm --version

# Go from go.dev. The build checks the SHA-256 of the archive.
RUN set -eux; \
    version="${GO_VERSION}"; \
    if [ -z "${version}" ]; then \
      version="$(curl -fsSL --proto '=https' 'https://go.dev/dl/?mode=json' | jq -r '[.[] | select(.stable)][0].version')"; \
    fi; \
    case "${version}" in go*) ;; *) version="go${version}" ;; esac; \
    file="${version}.linux-${TARGETARCH}.tar.gz"; \
    sha="$(curl -fsSL --proto '=https' 'https://go.dev/dl/?mode=json&include=all' \
      | jq -r --arg f "${file}" '[.[].files[] | select(.filename == $f) | .sha256][0] // empty')"; \
    test -n "${sha}"; \
    curl -fsSL --proto '=https' -o /tmp/go.tar.gz "https://dl.google.com/go/${file}"; \
    echo "${sha}  /tmp/go.tar.gz" | sha256sum -c -; \
    tar -xzf /tmp/go.tar.gz -C /usr/local --no-same-owner; \
    rm -f /tmp/go.tar.gz; \
    /usr/local/go/bin/go version

# uv and uvx, the Python package and project manager.
COPY --from=uv /uv /uvx /usr/local/bin/

# The agent user: UID 1000, home /home/agent, password-less sudo, and the
# docker group. npm installs global packages of the agent in its home.
RUN set -eux; \
    groupadd --gid 1000 agent; \
    useradd --uid 1000 --gid agent --create-home --home-dir /home/agent --shell /bin/bash agent; \
    usermod -aG docker agent; \
    echo 'agent ALL=(ALL:ALL) NOPASSWD: ALL' > /etc/sudoers.d/agent; \
    chmod 0440 /etc/sudoers.d/agent; \
    visudo -cf /etc/sudoers.d/agent; \
    install -d -o agent -g agent -m 0755 \
      /home/agent/workspace /home/agent/.local /home/agent/.local/bin /home/agent/.npm-global; \
    echo 'prefix=/home/agent/.npm-global' > /home/agent/.npmrc; \
    chown agent:agent /home/agent/.npmrc; \
    git config --system init.defaultBranch main

ENV LANG=C.UTF-8 \
    PATH=/home/agent/.local/bin:/home/agent/.npm-global/bin:/home/agent/go/bin:/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

LABEL io.sandpit.template.version="1" \
      org.opencontainers.image.title="Sandpit base template" \
      org.opencontainers.image.description="Debian with Docker Engine, Git, GitHub CLI, Node.js, Python with uv and Go for Sandpit sandboxes" \
      org.opencontainers.image.source="https://github.com/itbm/sandpit" \
      org.opencontainers.image.vendor="The Sandpit Authors"

USER agent
WORKDIR /home/agent/workspace
CMD ["/bin/bash"]
