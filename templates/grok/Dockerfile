# syntax=docker/dockerfile:1
#
# Sandpit template for Grok Build: the official template "grok"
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
# Grok Build has no npm package. The build downloads the program for Linux
# from the download host of xAI and checks its SHA-256. Grok Build is not
# open-source software, so never publish this image.

ARG BASE_IMAGE=ghcr.io/itbm-labs/sandpit/base:1-docker
FROM ${BASE_IMAGE}

ARG TARGETARCH
# The version of Grok Build, and the SHA-256 of its program for each
# architecture (agent-host-<version>-linux-x86_64 and
# agent-host-<version>-linux-aarch64). xAI publishes no checksum file, so the
# values are the SHA-256 of the files. Change them only when you upgrade
# Sandpit.
ARG GROK_VERSION=2.0.25
ARG GROK_SHA256_AMD64=beab55874d800d0c12946f349f2508e83c64cf4773c03f377611dafcf30e6f6f
ARG GROK_SHA256_ARM64=c44083e5302bb9eae96ab6d2a8b6509d26e871dec356832dd3e60c4cbf7f4f0e

USER root
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
# The build stops if the program has another SHA-256 or another version.
RUN set -eux; \
    case "${TARGETARCH}" in \
      amd64) arch=x86_64; sha="${GROK_SHA256_AMD64}" ;; \
      arm64) arch=aarch64; sha="${GROK_SHA256_ARM64}" ;; \
      *) echo "unsupported architecture ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    tmp="$(mktemp -d)"; \
    curl -fsSL --proto '=https' -o "${tmp}/grok" "https://x.ai/cli/unified/agent-host-${GROK_VERSION}-linux-${arch}"; \
    echo "${sha}  ${tmp}/grok" | sha256sum -c -; \
    install -m 0755 "${tmp}/grok" /usr/local/bin/grok; \
    HOME="${tmp}" GROK_DISABLE_AUTOUPDATER=1 grok --version | tee "${tmp}/version"; \
    grep -qF "grok ${GROK_VERSION} " "${tmp}/version"; \
    rm -rf "${tmp}"

# The sandbox is the isolation boundary, so Grok Build runs all tools with no
# approval prompts. The rule is the API host of xAI. The hosts of a login with
# a Grok account and the telemetry hosts are not in the rules.
LABEL io.sandpit.agent.name="grok" \
      io.sandpit.agent.version="${GROK_VERSION}" \
      io.sandpit.agent.command='["grok","--always-approve"]' \
      io.sandpit.agent.services='["xai","github"]' \
      io.sandpit.agent.rules='["api.x.ai:443"]' \
      io.sandpit.agent.env='{"GROK_DISABLE_AUTOUPDATER":"1","GROK_TELEMETRY_ENABLED":"0","DISABLE_TELEMETRY":"1"}' \
      org.opencontainers.image.title="Sandpit template for Grok Build" \
      org.opencontainers.image.description="Grok Build on the Sandpit base template" \
      org.opencontainers.image.source="https://github.com/itbm-labs/sandpit" \
      org.opencontainers.image.vendor="The Sandpit Authors"

USER agent
WORKDIR /home/agent/workspace
