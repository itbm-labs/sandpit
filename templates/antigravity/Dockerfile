# syntax=docker/dockerfile:1
#
# Sandpit template for the Antigravity CLI: the official template "antigravity"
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
# The Antigravity CLI has no npm package. The build downloads the release
# archive from the download host of Google and checks its SHA-512. The
# Antigravity CLI is not open-source software, so never publish this image.

ARG BASE_IMAGE=ghcr.io/itbm-labs/sandpit/base:1-docker
FROM ${BASE_IMAGE}

ARG TARGETARCH
# The version of the Antigravity CLI, the number of its build, and the SHA-512
# of its release archive for each architecture. The values come from the
# release manifests (the fields "version", "url" and "sha512"). See the
# README.md of this folder. Change them only when you upgrade Sandpit.
ARG ANTIGRAVITY_CLI_VERSION=1.6.4
ARG ANTIGRAVITY_CLI_BUILD=4620199824064512
ARG ANTIGRAVITY_CLI_SHA512_AMD64=ec5844c3130cd78b9ccdb10ec9bf6f6ec960933b4cc3efe7c23c6a80b4635591d2a4b3cc9d8e25c5afe0b60adddca3452cbea67112bade42f09240ad5e1d3272
ARG ANTIGRAVITY_CLI_SHA512_ARM64=4ccca64dd7eb8aafcc0513350f4d7f3b46c71c2a71751eca329a0c492b4c59fe627d9e741786dcba0fb02c70143747392eb1380573ce0629690868afee409265

USER root
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
# The command "agy". It trusts the workspace folder and selects the API key as
# the login when the sandbox has one. The comments of the script explain the
# details.
RUN install -d -m 0755 /usr/local/bin
COPY --chmod=0755 agy /usr/local/bin/agy

# The program goes to /usr/local/lib, because the command "agy" is the
# script. The build stops if the archive has another SHA-512, or if the script
# starts a program with another version.
RUN set -eux; \
    case "${TARGETARCH}" in \
      amd64) path=linux-x64/cli_linux_x64; sha="${ANTIGRAVITY_CLI_SHA512_AMD64}" ;; \
      arm64) path=linux-arm/cli_linux_arm64; sha="${ANTIGRAVITY_CLI_SHA512_ARM64}" ;; \
      *) echo "unsupported architecture ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    tmp="$(mktemp -d)"; \
    file="${tmp}/antigravity.tar.gz"; \
    curl -fsSL --proto '=https' -o "${file}" \
      "https://storage.googleapis.com/antigravity-public/antigravity-cli/${ANTIGRAVITY_CLI_VERSION}-${ANTIGRAVITY_CLI_BUILD}/${path}.tar.gz"; \
    echo "${sha}  ${file}" | sha512sum -c -; \
    tar -xzf "${file}" -C "${tmp}" --no-same-owner antigravity; \
    install -D -m 0755 "${tmp}/antigravity" /usr/local/lib/antigravity/antigravity; \
    HOME="${tmp}" AGY_CLI_DISABLE_AUTO_UPDATE=1 /usr/local/bin/agy --version | tee "${tmp}/version"; \
    grep -qxF "${ANTIGRAVITY_CLI_VERSION}" "${tmp}/version"; \
    rm -rf "${tmp}"

# The sandbox is the isolation boundary, so the CLI runs all tools with no
# permission prompts. The rules are the API host of an API key, and the token
# host and the API hosts of a login with a Google account. The browser of the
# user opens the login page, so its host is not in the rules. The telemetry
# host is not in the rules.
LABEL io.sandpit.agent.name="antigravity" \
      io.sandpit.agent.version="${ANTIGRAVITY_CLI_VERSION}" \
      io.sandpit.agent.command='["agy","--dangerously-skip-permissions"]' \
      io.sandpit.agent.services='["google","github"]' \
      io.sandpit.agent.rules='["generativelanguage.googleapis.com:443","oauth2.googleapis.com:443","cloudcode-pa.googleapis.com:443","daily-cloudcode-pa.googleapis.com:443"]' \
      io.sandpit.agent.env='{"AGY_CLI_DISABLE_AUTO_UPDATE":"1"}' \
      org.opencontainers.image.title="Sandpit template for the Antigravity CLI" \
      org.opencontainers.image.description="Google Antigravity CLI on the Sandpit base template" \
      org.opencontainers.image.source="https://github.com/itbm-labs/sandpit" \
      org.opencontainers.image.vendor="The Sandpit Authors"

USER agent
WORKDIR /home/agent/workspace
