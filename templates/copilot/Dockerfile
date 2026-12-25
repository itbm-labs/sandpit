# syntax=docker/dockerfile:1
#
# Sandpit template for GitHub Copilot CLI: the official template "copilot"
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
#
# The licence of Copilot CLI allows redistribution only with a copy of its
# LICENSE.md. The image keeps the LICENSE.md files of the npm packages, and
# the build stops if one is missing.

ARG BASE_IMAGE=ghcr.io/itbm-labs/sandpit/base:1-docker
FROM ${BASE_IMAGE}

# The npm version of Copilot CLI. Change it only when you upgrade Sandpit.
ARG COPILOT_VERSION=1.0.117
# The integrity values of the npm packages (the "dist.integrity" field of the
# registry). Sandpit makes this template from the packages with no Docker,
# and checks each download against these values (templates/layer.go). This
# Dockerfile does not read them: npm checks its downloads against the
# registry. After a change of the version, run "make agent-pins".
ARG COPILOT_INTEGRITY=sha512-MinXoLfGW1fmLNGNWo6AgVxqmMT/FTGYrKnNBlhjOwGLh8fjYfcIGMevr5tRR35C/LQwl3BXC5uz9ib3PidAog==
ARG COPILOT_INTEGRITY_AMD64=sha512-Q6BeoEK6HMqWjKgeA1npVrGT4CCZeECRR2e1ifbSXNu0lZK+V+vUeFYisx+hJjXzH2GtNr2dy9OsP8ktq9vBsA==
ARG COPILOT_INTEGRITY_ARM64=sha512-LvIfnFTJFVcwN6jwxwWh7Z5rxwYBwfjamKe+q6/Ho8xQubgWLDDSXyzLWnN1n8nssUs1xfOmaTSnVZvrytsOsg==
# The npm version of detect-libc, the one dependency of the package.
ARG COPILOT_DETECT_LIBC=2.1.2
ARG COPILOT_DETECT_LIBC_INTEGRITY=sha512-Btj2BOOO83o3WyH59e8MgXsxEQVcarkUOpEYrubB0urwnN10yQ364rsiByU11nZlqWYZm05i/of7io4mzihBtQ==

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
      io.sandpit.agent.version="${COPILOT_VERSION}" \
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
