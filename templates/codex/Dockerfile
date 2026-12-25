# syntax=docker/dockerfile:1
#
# Sandpit template for the OpenAI Codex CLI: the official template "codex"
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

# The npm version of the Codex CLI (the package @openai/codex). Change it
# only when you upgrade Sandpit.
ARG CODEX_VERSION=0.172.0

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

# System configuration of Codex: no refresh of the model list with an API
# key. With an API key, Codex asks chatgpt.com for its models several times
# in each session. Sandpit sends the API key only to api.openai.com, so the
# gateway blocks these requests and Codex prints an error for each of them.
# With this setting, Codex uses the model list of its version. The setting
# has no effect on a ChatGPT login. The user can change the value in
# ~/.codex/config.toml.
RUN install -d -m 0755 /etc/codex \
 && printf '%s\n' \
      '[features]' \
      'api_key_model_discovery = false' > /etc/codex/config.toml

# The sandbox is the isolation boundary, so Codex runs with no approval
# prompts and with its own sandbox off. The rules allow the API host of an
# API key, and the hosts of a ChatGPT login (OAuth): the authorize and
# token host auth.openai.com and the API host chatgpt.com. The daemon keeps
# the real tokens of a login on the host.
LABEL io.sandpit.agent.name="codex" \
      io.sandpit.agent.command='["codex","--dangerously-bypass-approvals-and-sandbox"]' \
      io.sandpit.agent.services='["openai","github"]' \
      io.sandpit.agent.rules='["api.openai.com:443","auth.openai.com:443","chatgpt.com:443"]' \
      org.opencontainers.image.title="Sandpit template for Codex CLI" \
      org.opencontainers.image.description="OpenAI Codex CLI on the Sandpit base template" \
      org.opencontainers.image.source="https://github.com/itbm-labs/sandpit" \
      org.opencontainers.image.vendor="The Sandpit Authors"

USER agent
WORKDIR /home/agent/workspace
