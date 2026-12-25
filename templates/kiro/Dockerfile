# syntax=docker/dockerfile:1
#
# Sandpit template for Kiro CLI: the official template "kiro"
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
# Kiro CLI has no npm package. The build downloads the release archive for
# Linux with glibc ("headless" variant) from the Kiro download host and
# checks its SHA-256.

ARG BASE_IMAGE=ghcr.io/itbm-labs/sandpit/base:1-docker
FROM ${BASE_IMAGE}

ARG TARGETARCH
# The Kiro CLI version and the SHA-256 of its release archive for each
# architecture. The values come from the release manifest,
# https://prod.download.cli.kiro.dev/stable/latest/manifest.json (the
# entries with fileType "tarGz", variant "headless" and a
# "-unknown-linux-gnu" target). Change them only when you upgrade Sandpit.
ARG KIRO_CLI_VERSION=3.7.1
ARG KIRO_CLI_SHA256_AMD64=bc0de1f17cfca1c623cfa76967e6b13e4248dc204074bc6b04baba7d05032bd4
ARG KIRO_CLI_SHA256_ARM64=ac03b6419260aad544503e0b46c63e15ad6c6d9e5bcee816b9ac5f048f8d966c

USER root
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
# The download paths of the manifest are relative to /stable/. The build
# stops if the archive has another SHA-256 or another version.
RUN set -eux; \
    case "${TARGETARCH}" in \
      amd64) arch=x86_64; sha="${KIRO_CLI_SHA256_AMD64}" ;; \
      arm64) arch=aarch64; sha="${KIRO_CLI_SHA256_ARM64}" ;; \
      *) echo "unsupported architecture ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    file="kirocli-${arch}-linux.tar.gz"; \
    tmp="$(mktemp -d)"; \
    cd "${tmp}"; \
    curl -fsSL --proto '=https' -o "${file}" "https://prod.download.cli.kiro.dev/stable/${KIRO_CLI_VERSION}/${file}"; \
    echo "${sha}  ${file}" | sha256sum -c -; \
    tar -xzf "${file}" --no-same-owner; \
    grep -qx "BUILD_VERSION=${KIRO_CLI_VERSION}" kirocli/BUILD-INFO; \
    grep -qx "BUILD_TARGET_TRIPLE=${arch}-unknown-linux-gnu" kirocli/BUILD-INFO; \
    install -m 0755 kirocli/bin/kiro-cli /usr/local/bin/kiro-cli; \
    install -d -m 0755 /usr/local/share/doc/kiro-cli; \
    install -m 0644 kirocli/BUILD-INFO kirocli/README /usr/local/share/doc/kiro-cli/; \
    cd /; \
    rm -rf "${tmp}"; \
    tmp="$(mktemp -d)"; \
    HOME="${tmp}" kiro-cli --version | tee "${tmp}/version"; \
    grep -qx "kiro-cli ${KIRO_CLI_VERSION}" "${tmp}/version"; \
    rm -rf "${tmp}"

# The default settings. KIRO_DEFAULT_SETTINGS names this file. Kiro CLI
# reads it only when root owns it and group and others cannot write it.
# The settings of the user (~/.kiro/settings/cli.json) and of the
# workspace override it. It turns off the auto-updater and the telemetry.
# The build checks, with no network, that Kiro CLI reads the values from
# this file, so that a change of the format in a new version stops the
# build.
#
# COPY also gives its mode to a folder that it makes. The agent user cannot
# open a folder with the mode 0644, so the folder comes first.
RUN install -d -m 0755 /etc/kiro-cli
COPY --chmod=0644 defaults.json /etc/kiro-cli/defaults.json
RUN --network=none set -eux; \
    tmp="$(mktemp -d)"; \
    export HOME="${tmp}" KIRO_DEFAULT_SETTINGS=/etc/kiro-cli/defaults.json; \
    kiro-cli settings app.disableAutoupdates | grep -qx 'true (default: /etc/kiro-cli/defaults.json)'; \
    kiro-cli settings telemetry.enabled | grep -qx 'false (default: /etc/kiro-cli/defaults.json)'; \
    rm -rf "${tmp}"

# The sandbox is the isolation boundary, so Kiro CLI runs with all tools
# allowed (--trust-all-tools). The rules are the hosts of the kiro
# service. The sign-in and telemetry hosts are not in the rules.
LABEL io.sandpit.agent.name="kiro" \
      io.sandpit.agent.version="${KIRO_CLI_VERSION}" \
      io.sandpit.agent.command='["kiro-cli","chat","--trust-all-tools"]' \
      io.sandpit.agent.services='["kiro","github"]' \
      io.sandpit.agent.rules='["q.us-east-1.amazonaws.com:443","q.eu-central-1.amazonaws.com:443","runtime.us-east-1.kiro.dev:443","runtime.eu-central-1.kiro.dev:443","management.us-east-1.kiro.dev:443","management.eu-central-1.kiro.dev:443"]' \
      io.sandpit.agent.env='{"KIRO_DEFAULT_SETTINGS":"/etc/kiro-cli/defaults.json"}' \
      org.opencontainers.image.title="Sandpit template for Kiro CLI" \
      org.opencontainers.image.description="Kiro CLI on the Sandpit base template" \
      org.opencontainers.image.source="https://github.com/itbm-labs/sandpit" \
      org.opencontainers.image.vendor="The Sandpit Authors"

USER agent
WORKDIR /home/agent/workspace
