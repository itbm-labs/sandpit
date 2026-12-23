# syntax=docker/dockerfile:1
#
# Sandpit template for Gemini CLI: the official template "gemini"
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

ARG BASE_IMAGE=ghcr.io/itbm-labs/sandpit/base:1
FROM ${BASE_IMAGE}

# The npm version of Gemini CLI (the package @google/gemini-cli). Change it
# only when you upgrade Sandpit.
ARG GEMINI_CLI_VERSION=0.71.1

USER root
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
# Install system-wide, in /usr/local, so that the install does not depend on
# the UID of the agent user.
# The version check runs with a temporary home folder, so that it leaves
# no files in the image, and the build stops if npm installed another
# version.
RUN set -eux; \
    npm install --global --prefix /usr/local "@google/gemini-cli@${GEMINI_CLI_VERSION}"; \
    npm cache clean --force; \
    tmp="$(mktemp -d)"; \
    HOME="${tmp}" gemini --version | tee "${tmp}/version"; \
    grep -qF "${GEMINI_CLI_VERSION}" "${tmp}/version"; \
    rm -rf "${tmp}"

# System settings of Gemini CLI: no auto-update, no usage statistics and no
# folder trust. Folder trust is off, because the sandbox is the isolation
# boundary. When folder trust is on, Gemini CLI does not trust the
# workspace and changes YOLO mode back to the default approval mode.
# The user settings in ~/.gemini/settings.json cannot change these values.
RUN install -d -m 0755 /etc/gemini-cli \
 && printf '%s\n' \
      '{' \
      '  "general": {"enableAutoUpdate": false, "enableAutoUpdateNotification": false},' \
      '  "privacy": {"usageStatisticsEnabled": false},' \
      '  "security": {"folderTrust": {"enabled": false}}' \
      '}' > /etc/gemini-cli/settings.json \
 && jq -e . /etc/gemini-cli/settings.json >/dev/null

# The sandbox is the isolation boundary, so Gemini CLI runs in YOLO mode
# (no approval prompts).
LABEL io.sandpit.agent.name="gemini" \
      io.sandpit.agent.command='["gemini","--yolo"]' \
      io.sandpit.agent.services='["google","github"]' \
      io.sandpit.agent.rules='["generativelanguage.googleapis.com:443","accounts.google.com:443","oauth2.googleapis.com:443","cloudcode-pa.googleapis.com:443"]' \
      org.opencontainers.image.title="Sandpit template for Gemini CLI" \
      org.opencontainers.image.description="Gemini CLI on the Sandpit base template" \
      org.opencontainers.image.source="https://github.com/itbm-labs/sandpit" \
      org.opencontainers.image.vendor="The Sandpit Authors"

USER agent
WORKDIR /home/agent/workspace
