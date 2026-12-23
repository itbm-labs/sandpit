# syntax=docker/dockerfile:1
#
# Sandpit template for GitHub Copilot CLI: the official template "copilot"
#
# The OCI labels tell Sandpit how to start the agent, which credential
# services give placeholders to the agent, and which hosts the sandbox
# allows by default. See docs/templates.md.
#
# Sandpit does not publish this image. The Sandpit binaries embed this
# folder, and the first use of the agent builds the template on the computer
# of the user (see docs/templates.md).
#
# BASE_IMAGE selects the base image. The default is the published base
# template. CI builds this image on the base target of
# templates/docker-bake.hcl.
#
# The licence of Copilot CLI allows redistribution only with a copy of its
# LICENSE.md. The image keeps the LICENSE.md files of the npm packages, and
# the build stops if one is missing.

ARG BASE_IMAGE=ghcr.io/itbm-labs/sandpit/base:1
FROM ${BASE_IMAGE}

# The npm version of Copilot CLI. Change it only when you upgrade Sandpit.
ARG COPILOT_VERSION=1.0.117

USER root
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
# Install system-wide, in /usr/local, so that the install does not depend on
# the UID of the agent user. npm installs only the native package of the
# target platform. The version check runs with a temporary home folder and
# with the auto-updater off, so that it leaves no files in the image.
RUN set -eux; \
    npm install --global --prefix /usr/local "@github/copilot@${COPILOT_VERSION}"; \
    npm cache clean --force; \
    pkg=/usr/local/lib/node_modules/@github/copilot; \
    for f in "${pkg}/LICENSE.md" "${pkg}"/node_modules/@github/copilot-linux-*/LICENSE.md; do \
      test -s "${f}"; \
    done; \
    tmp="$(mktemp -d)"; \
    HOME="${tmp}" COPILOT_AUTO_UPDATE=false copilot --version | tee "${tmp}/version"; \
    grep -qF "${COPILOT_VERSION}" "${tmp}/version"; \
    rm -rf "${tmp}"

# The sandbox is the isolation boundary, so Copilot CLI runs with all
# tools, paths and URLs allowed (--yolo). COPILOT_ALLOW_ALL=true also
# trusts the working folder, so that the folder-trust prompt does not
# appear. The auto-updater and the client telemetry are off.
LABEL io.sandpit.agent.name="copilot" \
      io.sandpit.agent.command='["copilot","--yolo","--no-auto-update","--disable-client-telemetry"]' \
      io.sandpit.agent.services='["github","copilot"]' \
      io.sandpit.agent.rules='["api.github.com:443","**.githubcopilot.com:443","copilot-proxy.githubusercontent.com:443"]' \
      io.sandpit.agent.env='{"COPILOT_ALLOW_ALL":"true","COPILOT_AUTO_UPDATE":"false","COPILOT_TELEMETRY_DISABLED":"true"}' \
      org.opencontainers.image.title="Sandpit template for GitHub Copilot CLI" \
      org.opencontainers.image.description="GitHub Copilot CLI on the Sandpit base template" \
      org.opencontainers.image.source="https://github.com/itbm-labs/sandpit" \
      org.opencontainers.image.vendor="The Sandpit Authors"

USER agent
WORKDIR /home/agent/workspace
