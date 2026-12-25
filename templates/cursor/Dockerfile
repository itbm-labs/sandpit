# syntax=docker/dockerfile:1
#
# Sandpit template for Cursor CLI: the official template "cursor"
#
# The OCI labels tell Sandpit how to start the agent, which credential
# services give placeholders to the agent, and which hosts the sandbox
# allows by default. See docs/templates.md.
#
# Sandpit does not publish this image. The Sandpit binaries embed this
# folder, and the daemon makes the template on the computer of the user at
# the first use of the agent, with no Docker (see docs/templates.md).
#
# BASE_IMAGE selects the base image. The default is the published base
# template docker. CI builds this image on the base-docker target of
# templates/docker-bake.hcl.
#
# Cursor CLI has no npm package. The build downloads the release archive
# from the download host of Cursor and checks its SHA-256. Cursor CLI is not
# open-source software, so never publish this image.

ARG BASE_IMAGE=ghcr.io/itbm-labs/sandpit/base:1-docker
FROM ${BASE_IMAGE}

ARG TARGETARCH
# The version of Cursor CLI (a date and a commit) and the SHA-256 of its
# release archive for each architecture. Cursor publishes no checksum file, so
# the values are the SHA-256 of the archives. Change them only when you
# upgrade Sandpit.
ARG CURSOR_CLI_VERSION=2026.12.23-045d656
ARG CURSOR_CLI_SHA256_AMD64=a3e30342107d18925ec8f0caaddfdaea187ea05b7d8498259c34e3bbb5635094
ARG CURSOR_CLI_SHA256_ARM64=9e4036633c7f34754a335156876a5bd257c97387e8f2de39277205ecbaaa004d

USER root
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
# The command "cursor-agent". It makes the first configuration file, and it
# selects the place of the session tokens. The comments of the script explain
# the details.
RUN install -d -m 0755 /usr/local/bin
COPY --chmod=0755 cursor-agent /usr/local/bin/cursor-agent

# The build stops if the archive has another SHA-256, or if the script starts
# a program with another version. The archive has its own Node.js, so its
# files stay together in one folder.
RUN set -eux; \
    case "${TARGETARCH}" in \
      amd64) arch=x64; sha="${CURSOR_CLI_SHA256_AMD64}" ;; \
      arm64) arch=arm64; sha="${CURSOR_CLI_SHA256_ARM64}" ;; \
      *) echo "unsupported architecture ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    tmp="$(mktemp -d)"; \
    file="${tmp}/agent-cli-package.tar.gz"; \
    curl -fsSL --proto '=https' -o "${file}" "https://downloads.cursor.com/lab/${CURSOR_CLI_VERSION}/linux/${arch}/agent-cli-package.tar.gz"; \
    echo "${sha}  ${file}" | sha256sum -c -; \
    install -d -m 0755 /usr/local/lib/cursor-agent; \
    tar -xzf "${file}" -C /usr/local/lib/cursor-agent --strip-components=1 --no-same-owner --no-same-permissions; \
    HOME="${tmp}" /usr/local/bin/cursor-agent --version | tee "${tmp}/version"; \
    grep -qxF "${CURSOR_CLI_VERSION}" "${tmp}/version"; \
    rm -rf "${tmp}"

# The sandbox is the isolation boundary, so Cursor CLI runs all tools with no
# approval prompts (--force), trusts the workspace folder and approves the MCP
# servers. The rule is the API host of Cursor. The metrics host is not in the
# rules.
LABEL io.sandpit.agent.name="cursor" \
      io.sandpit.agent.version="${CURSOR_CLI_VERSION}" \
      io.sandpit.agent.command='["cursor-agent","--force","--trust","--approve-mcps"]' \
      io.sandpit.agent.services='["cursor","github"]' \
      io.sandpit.agent.rules='["api2.cursor.sh:443"]' \
      org.opencontainers.image.title="Sandpit template for Cursor CLI" \
      org.opencontainers.image.description="Cursor CLI on the Sandpit base template" \
      org.opencontainers.image.source="https://github.com/itbm-labs/sandpit" \
      org.opencontainers.image.vendor="The Sandpit Authors"

USER agent
WORKDIR /home/agent/workspace
