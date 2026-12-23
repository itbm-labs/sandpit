# syntax=docker/dockerfile:1
#
# Sandpit template for OpenCode: the official template "opencode"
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

# The npm version of OpenCode (the package opencode-ai). Change it only
# when you upgrade Sandpit.
ARG OPENCODE_VERSION=1.19.6

USER root
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
# Install system-wide, in /usr/local, so that the install does not depend on
# the UID of the agent user. The install script of opencode-ai links the
# native binary of the build machine into bin/opencode.exe. The build then
# removes the native packages, which npm installs for each CPU variant, so
# that the image holds one copy of the binary.
RUN set -eux; \
    npm install --global --prefix /usr/local "opencode-ai@${OPENCODE_VERSION}"; \
    npm cache clean --force; \
    pkg=/usr/local/lib/node_modules/opencode-ai; \
    test -x "${pkg}/bin/opencode.exe"; \
    find "${pkg}/node_modules" -mindepth 1 -maxdepth 1 -name 'opencode-*' -exec rm -rf {} +; \
    tmp="$(mktemp -d)"; \
    HOME="${tmp}" OPENCODE_DISABLE_AUTOUPDATE=1 opencode --version | tee "${tmp}/version"; \
    grep -qxF "${OPENCODE_VERSION}" "${tmp}/version"; \
    rm -rf "${tmp}"

# The managed configuration. OpenCode reads /etc/opencode/opencode.json
# after the user and project files, so its values win. It turns off the
# auto-updater and session sharing, and allows all tools with no approval
# prompts, because the sandbox is the isolation boundary. The build checks
# the configuration that OpenCode resolves, with no network, so that a
# change of the configuration keys in a new version stops the build.
RUN install -d -m 0755 /etc/opencode \
 && printf '%s\n' \
      '{' \
      '  "autoupdate": false,' \
      '  "share": "disabled",' \
      '  "permission": "allow"' \
      '}' > /etc/opencode/opencode.json \
 && chmod 0644 /etc/opencode/opencode.json
RUN --network=none set -eux; \
    tmp="$(mktemp -d)"; \
    cd "${tmp}"; \
    HOME="${tmp}" OPENCODE_DISABLE_AUTOUPDATE=1 opencode debug config > "${tmp}/config.json"; \
    jq -e '.autoupdate == false and .share == "disabled" and ((.permission | if type == "object" then .["*"] else . end) == "allow")' \
      "${tmp}/config.json" >/dev/null; \
    cd /; \
    rm -rf "${tmp}"

LABEL io.sandpit.agent.name="opencode" \
      io.sandpit.agent.command='["opencode"]' \
      io.sandpit.agent.services='["anthropic","openai","google","aws","openrouter","groq","mistral","xai","github"]' \
      io.sandpit.agent.rules='["models.opencode.ai:443","opencode.ai:443","api.anthropic.com:443","api.openai.com:443","generativelanguage.googleapis.com:443","openrouter.ai:443","api.groq.com:443","api.mistral.ai:443","api.x.ai:443"]' \
      io.sandpit.agent.env='{"OPENCODE_DISABLE_AUTOUPDATE":"1"}' \
      org.opencontainers.image.title="Sandpit template for OpenCode" \
      org.opencontainers.image.description="OpenCode on the Sandpit base template" \
      org.opencontainers.image.source="https://github.com/itbm-labs/sandpit" \
      org.opencontainers.image.vendor="The Sandpit Authors"

USER agent
WORKDIR /home/agent/workspace
