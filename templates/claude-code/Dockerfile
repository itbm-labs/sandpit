# syntax=docker/dockerfile:1
#
# Sandpit template for Claude Code: the official template "claude-code"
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

# The npm version of Claude Code (the package @anthropic-ai/claude-code).
# Change it only when you upgrade Sandpit.
ARG CLAUDE_CODE_VERSION=2.1.332

USER root
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
# Install system-wide, in /usr/local, so that the install does not depend on
# the UID of the agent user. Sandpit turns off the auto-updater.
# The version check runs with a temporary home folder, so that it leaves
# no files in the image, and the build stops if npm installed another
# version.
RUN set -eux; \
    npm install --global --prefix /usr/local "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}"; \
    npm cache clean --force; \
    tmp="$(mktemp -d)"; \
    HOME="${tmp}" claude --version | tee "${tmp}/version"; \
    grep -qF "${CLAUDE_CODE_VERSION}" "${tmp}/version"; \
    rm -rf "${tmp}"

# The rules allow the API host, and the hosts of the subscription login
# (OAuth): the authorize host claude.com and the token hosts
# platform.claude.com and console.anthropic.com. The daemon keeps the real
# tokens of a login on the host.
LABEL io.sandpit.agent.name="claude" \
      io.sandpit.agent.command='["claude","--dangerously-skip-permissions"]' \
      io.sandpit.agent.services='["anthropic","aws","github"]' \
      io.sandpit.agent.rules='["api.anthropic.com:443","claude.com:443","platform.claude.com:443","console.anthropic.com:443"]' \
      io.sandpit.agent.env='{"DISABLE_AUTOUPDATER":"1","CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC":"1"}' \
      org.opencontainers.image.title="Sandpit template for Claude Code" \
      org.opencontainers.image.description="Claude Code on the Sandpit base template" \
      org.opencontainers.image.source="https://github.com/itbm-labs/sandpit" \
      org.opencontainers.image.vendor="The Sandpit Authors"

USER agent
WORKDIR /home/agent/workspace
