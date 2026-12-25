# syntax=docker/dockerfile:1
#
# Sandpit template for the OpenAI Codex CLI: the official template "codex"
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

ARG BASE_IMAGE=ghcr.io/itbm-labs/sandpit/base:1-docker
FROM ${BASE_IMAGE}

# The npm version of the Codex CLI (the package @openai/codex). Change it
# only when you upgrade Sandpit.
ARG CODEX_VERSION=0.172.0
# The integrity values of the npm packages (the "dist.integrity" field of the
# registry). Sandpit makes this template from the packages with no Docker,
# and checks each download against these values (templates/layer.go). This
# Dockerfile does not read them: npm checks its downloads against the
# registry. After a change of the version, run "make agent-pins".
ARG CODEX_INTEGRITY=sha512-yHf/6wbw4Zvha2M2ylDhDrU9FgfKLYgV6xSzSjlz3gxQNsiVLkXo+fPGwBqvP0A5geLtZs9wAbq+1v7+ZVWJ0g==
ARG CODEX_INTEGRITY_AMD64=sha512-YJq6Wz3PFXV5LZ0OQc3/o+gpM3pLmQ/8n8uM2zF/m0O/8zED+uSPT8Ln1KGRrqR8Q6eon9YdWlhueAunVTZ+eg==
ARG CODEX_INTEGRITY_ARM64=sha512-qLH5VdeTkPlknWgKkU11IlGMyyxKXp9vcj65libT3Zp4P3Kt7gEbK4YDXlDBqWtA09+fGnIUpWERs6BaNo86DA==

USER root
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
# Install system-wide, in /usr/local, so that the install does not depend on
# the UID of the agent user.
# The version check runs with a temporary home folder, so that it leaves
# no files in the image, and the build stops if npm installed another
# version.
RUN set -eux; \
    npm install --global --prefix /usr/local "@openai/codex@${CODEX_VERSION}"; \
    npm cache clean --force; \
    tmp="$(mktemp -d)"; \
    HOME="${tmp}" codex --version | tee "${tmp}/version"; \
    grep -qF "${CODEX_VERSION}" "${tmp}/version"; \
    rm -rf "${tmp}"

# The system configuration of Codex: no refresh of the model list with an API
# key (see config.toml). COPY also gives its mode to a folder that it makes.
# The agent user cannot open a folder with the mode 0644, so the folder comes
# first.
RUN install -d -m 0755 /etc/codex
COPY --chmod=0644 config.toml /etc/codex/config.toml

# The sandbox is the isolation boundary, so Codex runs with no approval
# prompts and with its own sandbox off. The rules allow the API host of an
# API key, and the hosts of a ChatGPT login (OAuth): the authorize and
# token host auth.openai.com and the API host chatgpt.com. The daemon keeps
# the real tokens of a login on the host.
LABEL io.sandpit.agent.name="codex" \
      io.sandpit.agent.version="${CODEX_VERSION}" \
      io.sandpit.agent.command='["codex","--dangerously-bypass-approvals-and-sandbox"]' \
      io.sandpit.agent.services='["openai","github"]' \
      io.sandpit.agent.rules='["api.openai.com:443","auth.openai.com:443","chatgpt.com:443"]' \
      org.opencontainers.image.title="Sandpit template for Codex CLI" \
      org.opencontainers.image.description="OpenAI Codex CLI on the Sandpit base template" \
      org.opencontainers.image.source="https://github.com/itbm-labs/sandpit" \
      org.opencontainers.image.vendor="The Sandpit Authors"

USER agent
WORKDIR /home/agent/workspace
