# syntax=docker/dockerfile:1
#
# Sandpit template for Pi: the official template "pi"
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

# The npm version of Pi (the package @earendil-works/pi-coding-agent) and the
# integrity value of the package (the "dist.integrity" field of the
# registry). package.json and package-lock.json have the same version, and
# the lock file has the version and the integrity value of each package that
# Pi needs. Change them only when you upgrade Sandpit. See the README.md of
# this folder.
ARG PI_VERSION=1.11.0
ARG PI_INTEGRITY=sha512-fbrXgetaUwe5gn6rU4KUe5kzqZOzuupjmerbTNCa+0KPtkdJpVUkQEMC1WF93T1zT6qC+oOk961uUFKv24WbPA==

USER root
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
RUN install -d -m 0755 /usr/local/lib/pi
COPY --chmod=0644 package.json /usr/local/lib/pi/package.json
COPY --chmod=0644 package-lock.json /usr/local/lib/pi/package-lock.json
# Install system-wide, in /usr/local/lib/pi, so that the install does not
# depend on the UID of the agent user. npm installs the packages of the lock
# file and checks their integrity values. Another PI_VERSION makes a new lock
# file first. Pi needs no install scripts (its documentation tells to use
# --ignore-scripts), so npm runs none. The daemon makes no files of npm
# itself, so the build removes them.
# The version check runs with a temporary home folder, so that it leaves
# no files in the image, and the build stops if npm installed another
# version.
RUN set -eux; \
    pkg=@earendil-works/pi-coding-agent; \
    cd /usr/local/lib/pi; \
    if [ "$(jq -r --arg p "${pkg}" '.dependencies[$p]' package.json)" != "${PI_VERSION}" ]; then \
      npm install --package-lock-only --ignore-scripts --save-exact "${pkg}@${PI_VERSION}"; \
    fi; \
    test "$(jq -r --arg p "node_modules/${pkg}" '.packages[$p].integrity' package-lock.json)" = "${PI_INTEGRITY}" \
      || { echo "the Pi package has another checksum than PI_INTEGRITY" >&2; exit 1; }; \
    npm ci --ignore-scripts; \
    npm cache clean --force; \
    find node_modules -name .bin -prune -exec rm -rf {} +; \
    rm -f node_modules/.package-lock.json; \
    ln -s "../lib/pi/node_modules/${pkg}/dist/bundle/cli.js" /usr/local/bin/pi; \
    tmp="$(mktemp -d)"; \
    HOME="${tmp}" PI_OFFLINE=1 pi --version | tee "${tmp}/version"; \
    grep -qxF "${PI_VERSION}" "${tmp}/version"; \
    rm -rf "${tmp}"

# The sandbox is the isolation boundary. Pi has no permission prompts.
# --approve trusts the files of the workspace, so that Pi does not ask about
# a project with a .pi folder. The rules are the model catalogue of Pi
# (pi.dev) and the API hosts of the model providers.
LABEL io.sandpit.agent.name="pi" \
      io.sandpit.agent.version="${PI_VERSION}" \
      io.sandpit.agent.command='["pi","--approve"]' \
      io.sandpit.agent.services='["anthropic","openai","google","aws","openrouter","groq","mistral","xai","github"]' \
      io.sandpit.agent.rules='["pi.dev:443","api.anthropic.com:443","api.openai.com:443","generativelanguage.googleapis.com:443","openrouter.ai:443","api.groq.com:443","api.mistral.ai:443","api.x.ai:443"]' \
      io.sandpit.agent.env='{"PI_SKIP_VERSION_CHECK":"1"}' \
      org.opencontainers.image.title="Sandpit template for Pi" \
      org.opencontainers.image.description="Pi on the Sandpit base template" \
      org.opencontainers.image.source="https://github.com/itbm-labs/sandpit" \
      org.opencontainers.image.vendor="The Sandpit Authors"

USER agent
WORKDIR /home/agent/workspace
