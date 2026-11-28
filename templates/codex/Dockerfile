# syntax=docker/dockerfile:1
#
# Sandpit template for the OpenAI Codex CLI: ghcr.io/sandpit/codex:1
#
# The OCI labels tell Sandpit how to start the agent, which credential
# services give placeholders to the agent, and which hosts the sandbox
# allows by default. See docs/templates.md.
#
# BASE_IMAGE lets CI build this image on the exact base image digest that
# it built before. The default is the published base template.

ARG BASE_IMAGE=ghcr.io/sandpit/base:1
FROM ${BASE_IMAGE}

# The npm version or dist-tag of the Codex CLI.
ARG CODEX_VERSION=latest

USER root
# Install system-wide, in /usr/local, so that the install does not depend on
# the UID of the agent user.
RUN npm install --global --prefix /usr/local "@openai/codex@${CODEX_VERSION}" \
 && npm cache clean --force \
 && codex --version

# The sandbox is the isolation boundary, so Codex runs with no approval
# prompts and with its own sandbox off.
LABEL io.sandpit.agent.name="codex" \
      io.sandpit.agent.command='["codex","--dangerously-bypass-approvals-and-sandbox"]' \
      io.sandpit.agent.services='["openai","github"]' \
      io.sandpit.agent.rules='["api.openai.com:443"]' \
      org.opencontainers.image.title="Sandpit template for Codex CLI" \
      org.opencontainers.image.description="OpenAI Codex CLI on the Sandpit base template" \
      org.opencontainers.image.source="https://github.com/itbm/sandpit" \
      org.opencontainers.image.vendor="The Sandpit Authors"

USER agent
WORKDIR /home/agent/workspace
