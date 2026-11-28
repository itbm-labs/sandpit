# syntax=docker/dockerfile:1
#
# Sandpit template for Claude Code: ghcr.io/sandpit/claude-code:1
#
# The OCI labels tell Sandpit how to start the agent, which credential
# services give placeholders to the agent, and which hosts the sandbox
# allows by default. See docs/templates.md.
#
# BASE_IMAGE lets CI build this image on the exact base image digest that
# it built before. The default is the published base template.

ARG BASE_IMAGE=ghcr.io/sandpit/base:1
FROM ${BASE_IMAGE}

# The npm version or dist-tag of Claude Code.
ARG CLAUDE_CODE_VERSION=latest

USER root
# Install system-wide, in /usr/local, so that the install does not depend on
# the UID of the agent user. Sandpit turns off the auto-updater.
RUN npm install --global --prefix /usr/local "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" \
 && npm cache clean --force \
 && claude --version

LABEL io.sandpit.agent.name="claude" \
      io.sandpit.agent.command='["claude","--dangerously-skip-permissions"]' \
      io.sandpit.agent.services='["anthropic","aws","github"]' \
      io.sandpit.agent.rules='["api.anthropic.com:443"]' \
      io.sandpit.agent.env='{"DISABLE_AUTOUPDATER":"1","CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC":"1"}' \
      org.opencontainers.image.title="Sandpit template for Claude Code" \
      org.opencontainers.image.description="Claude Code on the Sandpit base template" \
      org.opencontainers.image.source="https://github.com/itbm/sandpit" \
      org.opencontainers.image.vendor="The Sandpit Authors"

USER agent
WORKDIR /home/agent/workspace
