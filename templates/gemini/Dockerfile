# syntax=docker/dockerfile:1
#
# Sandpit template for Gemini CLI: the official template "gemini"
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

# The npm version of Gemini CLI (the package @google/gemini-cli). Change it
# only when you upgrade Sandpit.
ARG GEMINI_CLI_VERSION=0.71.1
# The integrity values of the npm packages (the "dist.integrity" field of the
# registry). Sandpit makes this template from the packages with no Docker,
# and checks each download against these values (templates/layer.go). This
# Dockerfile does not read them: npm checks its downloads against the
# registry. After a change of the version, run "make agent-pins".
ARG GEMINI_CLI_INTEGRITY=sha512-FYDTjU+9BFPYKBcFS3vCjJol8pFyV0iHVigUNr2wZqk4vYNFgacGB5ubyrySFGM5jWxCK+1EFdcDJiEQjNomaw==
# The npm versions of the native modules that Gemini CLI loads: the keyring
# (@github/keytar) and the terminal (@lydell/node-pty).
ARG GEMINI_KEYTAR=7.10.6
ARG GEMINI_KEYTAR_INTEGRITY=sha512-mRW6cUsSG+nj4jp5gp8e91zPySaT73r+2JM6VyMZfrEgksjPmjSMr+tPGNOK3HUHV+GUU9B1LAiiYy/wmAnIxA==
ARG GEMINI_NODE_PTY=1.1.0
ARG GEMINI_NODE_PTY_INTEGRITY=sha512-VDD8LtlMTOrPKWMXUAcB9+LTktzuunqrMwkYR1DMRBkS6LQrCt+0/Ws1o2rMml/n3guePpS7cxhHF7Nm5K4iMw==
ARG GEMINI_NODE_PTY_INTEGRITY_AMD64=sha512-NcNqRTD14QT+vXcEuqSSvmWY+0+WUBn2uRE8EN0zKtDpIEr9d+YiFj16Uqds6QfcLCHfZmC+Ls7YzwTaqDnanA==
ARG GEMINI_NODE_PTY_INTEGRITY_ARM64=sha512-yyDBmalCfHpLiQMT2zyLcqL2Fay4Xy7rIs8GH4dqKLnEviMvPGOK7LADVkKAsbsyXBSISL3Lt1m1MtxhPH6ckg==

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
#
# COPY also gives its mode to a folder that it makes. The agent user cannot
# open a folder with the mode 0644, so the folder comes first.
RUN install -d -m 0755 /etc/gemini-cli
COPY --chmod=0644 settings.json /etc/gemini-cli/settings.json

# The sandbox is the isolation boundary, so Gemini CLI runs in YOLO mode
# (no approval prompts).
LABEL io.sandpit.agent.name="gemini" \
      io.sandpit.agent.version="${GEMINI_CLI_VERSION}" \
      io.sandpit.agent.command='["gemini","--yolo"]' \
      io.sandpit.agent.services='["google","github"]' \
      io.sandpit.agent.rules='["generativelanguage.googleapis.com:443","accounts.google.com:443","oauth2.googleapis.com:443","cloudcode-pa.googleapis.com:443"]' \
      org.opencontainers.image.title="Sandpit template for Gemini CLI" \
      org.opencontainers.image.description="Gemini CLI on the Sandpit base template" \
      org.opencontainers.image.source="https://github.com/itbm-labs/sandpit" \
      org.opencontainers.image.vendor="The Sandpit Authors"

USER agent
WORKDIR /home/agent/workspace
