# syntax=docker/dockerfile:1
#
# Sandpit template for Gemini CLI: ghcr.io/sandpit/gemini:1
#
# The OCI labels tell Sandpit how to start the agent, which credential
# services give placeholders to the agent, and which hosts the sandbox
# allows by default. See docs/templates.md.
#
# BASE_IMAGE lets CI build this image on the exact base image digest that
# it built before. The default is the published base template.

ARG BASE_IMAGE=ghcr.io/sandpit/base:1
FROM ${BASE_IMAGE}

# The npm version or dist-tag of Gemini CLI.
ARG GEMINI_CLI_VERSION=latest

USER root
# Install system-wide, in /usr/local, so that the install does not depend on
# the UID of the agent user.
RUN npm install --global --prefix /usr/local "@google/gemini-cli@${GEMINI_CLI_VERSION}" \
 && npm cache clean --force \
 && gemini --version

# System settings of Gemini CLI: no auto-update and no usage statistics.
# The user settings in ~/.gemini/settings.json cannot change these values.
RUN install -d -m 0755 /etc/gemini-cli \
 && printf '%s\n' \
      '{' \
      '  "general": {"enableAutoUpdate": false, "enableAutoUpdateNotification": false},' \
      '  "privacy": {"usageStatisticsEnabled": false}' \
      '}' > /etc/gemini-cli/settings.json \
 && jq -e . /etc/gemini-cli/settings.json >/dev/null

# The sandbox is the isolation boundary, so Gemini CLI runs in YOLO mode
# (no approval prompts).
LABEL io.sandpit.agent.name="gemini" \
      io.sandpit.agent.command='["gemini","--yolo"]' \
      io.sandpit.agent.services='["google","github"]' \
      io.sandpit.agent.rules='["generativelanguage.googleapis.com:443"]' \
      org.opencontainers.image.title="Sandpit template for Gemini CLI" \
      org.opencontainers.image.description="Gemini CLI on the Sandpit base template" \
      org.opencontainers.image.source="https://github.com/itbm/sandpit" \
      org.opencontainers.image.vendor="The Sandpit Authors"

USER agent
WORKDIR /home/agent/workspace
