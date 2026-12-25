# syntax=docker/dockerfile:1
#
# Sandpit template for Factory Droid: the official template "droid"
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
# The build gets Droid from the npm packages of Factory. Each one holds the
# program for one architecture. Droid is not open-source software, so never
# publish this image.

ARG BASE_IMAGE=ghcr.io/itbm-labs/sandpit/base:1-docker
FROM ${BASE_IMAGE}

ARG TARGETARCH
# The version of Droid, and the integrity values of the npm packages with its
# program for each architecture, @factory/cli-linux-x64 and
# @factory/cli-linux-arm64 (the "dist.integrity" field of the registry).
# Change them only when you upgrade Sandpit.
ARG DROID_VERSION=1.41.0
ARG DROID_INTEGRITY_AMD64=sha512-7eCiKLiA2Rj2rJ3bIyNIJCKWhcMQsYYkd/+WtRNJq5xU2xaxliYggQPDKenwTMatJ3acxx1AuyH7x7PTbi/t+Q==
ARG DROID_INTEGRITY_ARM64=sha512-Y12T2PgAq6aXW3qPMaPXoOVHFl2WQJAHSWHshL1+xkXQWTm9odEKjACdGnI5zNRWEXgMAWZjh3vX5jSAk+fgvg==

USER root
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
# The command "droid". On the first start, it makes the settings file with all
# folders trusted. The comments of the script explain the details.
RUN install -d -m 0755 /usr/local/bin
COPY --chmod=0755 droid /usr/local/bin/droid

# The program goes to /usr/local/lib, because the command "droid" is the
# script. The build stops if the package has another checksum, or if the
# script starts a program with another version.
RUN set -eux; \
    case "${TARGETARCH}" in \
      amd64) arch=x64; sum="${DROID_INTEGRITY_AMD64}" ;; \
      arm64) arch=arm64; sum="${DROID_INTEGRITY_ARM64}" ;; \
      *) echo "unsupported architecture ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    pkg="cli-linux-${arch}"; \
    tmp="$(mktemp -d)"; \
    file="${tmp}/droid.tgz"; \
    curl -fsSL --proto '=https' -o "${file}" "https://registry.npmjs.org/@factory/${pkg}/-/${pkg}-${DROID_VERSION}.tgz"; \
    test "sha512-$(openssl dgst -sha512 -binary "${file}" | base64 -w 0)" = "${sum}" \
      || { echo "the Droid package has another checksum than the build argument" >&2; exit 1; }; \
    tar -xzf "${file}" -C "${tmp}" --no-same-owner package/bin/droid; \
    install -D -m 0755 "${tmp}/package/bin/droid" /usr/local/lib/droid/droid; \
    HOME="${tmp}" FACTORY_DROID_AUTO_UPDATE_ENABLED=false /usr/local/bin/droid --version | tee "${tmp}/version"; \
    grep -qxF "${DROID_VERSION}" "${tmp}/version"; \
    rm -rf "${tmp}"

# The sandbox is the isolation boundary, so Droid runs with the highest
# autonomy level of its terminal mode. The rule is the API host of Factory.
# The telemetry host is not in the rules.
LABEL io.sandpit.agent.name="droid" \
      io.sandpit.agent.version="${DROID_VERSION}" \
      io.sandpit.agent.command='["droid","--auto","high"]' \
      io.sandpit.agent.services='["factory","github"]' \
      io.sandpit.agent.rules='["api.factory.ai:443"]' \
      io.sandpit.agent.env='{"FACTORY_DROID_AUTO_UPDATE_ENABLED":"false"}' \
      org.opencontainers.image.title="Sandpit template for Factory Droid" \
      org.opencontainers.image.description="Factory Droid on the Sandpit base template" \
      org.opencontainers.image.source="https://github.com/itbm-labs/sandpit" \
      org.opencontainers.image.vendor="The Sandpit Authors"

USER agent
WORKDIR /home/agent/workspace
