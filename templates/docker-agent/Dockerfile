# syntax=docker/dockerfile:1
#
# Sandpit template for Docker Agent: the official template "docker-agent"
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
# Docker Agent has no npm package. The build downloads the release binary
# for Linux from GitHub and checks its SHA-256. GitHub sends the download
# to its asset host, release-assets.githubusercontent.com.

ARG BASE_IMAGE=ghcr.io/itbm-labs/sandpit/base:1-docker
FROM ${BASE_IMAGE}

ARG TARGETARCH
# The Docker Agent version (the release tag) and the SHA-256 of its release
# binary for each architecture. The release has no checksum file. The values
# are the SHA-256 of the release assets docker-agent-linux-amd64 and
# docker-agent-linux-arm64. Change them only when you upgrade Sandpit.
ARG DOCKER_AGENT_VERSION=v1.170.1
ARG DOCKER_AGENT_SHA256_AMD64=eea2766756011374e953a418315bff000eefa1ed2c22763d5ea70839c4802fbd
ARG DOCKER_AGENT_SHA256_ARM64=7fbb69cd9824942710a06f44dc3f13c1874d889d90262c6bcdd3706bfce909d9

USER root
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
# The build stops if GitHub sends the download to another host, or if the
# binary has another SHA-256 or another version. The download URL of the
# asset host has a short-lived token, so the build does not print it.
RUN set -eux; \
    case "${TARGETARCH}" in \
      amd64) sha="${DOCKER_AGENT_SHA256_AMD64}" ;; \
      arm64) sha="${DOCKER_AGENT_SHA256_ARM64}" ;; \
      *) echo "unsupported architecture ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    file="docker-agent-linux-${TARGETARCH}"; \
    tmp="$(mktemp -d)"; \
    cd "${tmp}"; \
    curl -fsSL --proto '=https' --proto-redir '=https' -w '%{url_effective}\n' -o "${file}" \
      "https://github.com/docker/docker-agent/releases/download/${DOCKER_AGENT_VERSION}/${file}" > url; \
    case "$(cat url)" in \
      https://release-assets.githubusercontent.com/*) ;; \
      *) echo "GitHub sent the download to an unexpected host" >&2; exit 1 ;; \
    esac; \
    echo "${sha}  ${file}" | sha256sum -c -; \
    install -m 0755 "${file}" /usr/local/bin/docker-agent; \
    cd /; \
    rm -rf "${tmp}"; \
    tmp="$(mktemp -d)"; \
    HOME="${tmp}" TELEMETRY_ENABLED=false DOCKER_AGENT_HIDE_TELEMETRY_BANNER=1 docker-agent version | tee "${tmp}/version"; \
    grep -qx "docker-agent version ${DOCKER_AGENT_VERSION}" "${tmp}/version"; \
    rm -rf "${tmp}"

# The agent file /etc/docker-agent/sandpit.yaml. It is the default agent of
# Docker Agent with one more toolset: the MCP gateway of the sandbox. The
# comments of sandpit.yaml explain each difference.
#
# The build checks, with no network, that Docker Agent reads the file, keeps
# the gateway toolset and loads the tools of the agent. The tool list needs
# a model, so the check sets OPENAI_API_KEY to "none". It sends no request.
# The build also stops if the default agent of the pinned version has
# another configuration version, instruction or setting than sandpit.yaml.
#
# COPY also gives its mode to a folder that it makes. The agent user cannot
# open a folder with the mode 0644, so the folder comes first.
RUN install -d -m 0755 /etc/docker-agent
COPY --chmod=0644 sandpit.yaml /etc/docker-agent/sandpit.yaml
RUN --network=none set -eux; \
    file=/etc/docker-agent/sandpit.yaml; \
    tmp="$(mktemp -d)"; \
    export HOME="${tmp}" TELEMETRY_ENABLED=false DOCKER_AGENT_HIDE_TELEMETRY_BANNER=1; \
    docker-agent debug config default > "${tmp}/default.yaml"; \
    docker-agent debug config "${file}" > "${tmp}/sandpit.yaml"; \
    same='^version:|^    (description|instruction|add_environment_info|add_prompt_files|skills):|^    - [A-Z]'; \
    grep -E "${same}" "${tmp}/default.yaml" > "${tmp}/default.fields"; \
    grep -E "${same}" "${tmp}/sandpit.yaml" > "${tmp}/sandpit.fields"; \
    test "$(wc -l < "${tmp}/sandpit.fields")" -eq 7; \
    diff "${tmp}/default.fields" "${tmp}/sandpit.fields"; \
    test "$(grep -c 'type: mcp$' "${tmp}/sandpit.yaml")" -eq 1; \
    grep -qF 'name: mcp-gateway' "${tmp}/sandpit.yaml"; \
    grep -qx '      allow_private_ips: true' "${tmp}/sandpit.yaml"; \
    grep -qF 'url: ${env.MCP_GATEWAY_URL}' "${tmp}/sandpit.yaml"; \
    grep -qF 'Authorization: Bearer ${env.MCP_SENTINEL_TOKEN_NAME}' "${tmp}/sandpit.yaml"; \
    OPENAI_API_KEY=none timeout 60 docker-agent debug toolsets "${file}" > "${tmp}/toolsets" 2>&1; \
    test "$(grep -c 'tool(s) for root:' "${tmp}/toolsets")" -eq 1; \
    rm -rf "${tmp}"

# The sandbox is the isolation boundary, so Docker Agent runs with all tool
# calls allowed (--yolo). The rules are the API hosts of the model
# providers, and models.dev, where Docker Agent gets its model catalogue.
# The variables turn off the telemetry, its banner and the
# first-run tour.
LABEL io.sandpit.agent.name="docker-agent" \
      io.sandpit.agent.version="${DOCKER_AGENT_VERSION}" \
      io.sandpit.agent.command='["docker-agent","run","--yolo","/etc/docker-agent/sandpit.yaml"]' \
      io.sandpit.agent.services='["anthropic","openai","google","aws","openrouter","groq","mistral","xai","github"]' \
      io.sandpit.agent.rules='["api.anthropic.com:443","api.openai.com:443","generativelanguage.googleapis.com:443","openrouter.ai:443","api.groq.com:443","api.mistral.ai:443","api.x.ai:443","models.dev:443"]' \
      io.sandpit.agent.env='{"TELEMETRY_ENABLED":"false","DOCKER_AGENT_HIDE_TELEMETRY_BANNER":"1","DOCKER_AGENT_NO_TOUR":"1"}' \
      org.opencontainers.image.title="Sandpit template for Docker Agent" \
      org.opencontainers.image.description="Docker Agent on the Sandpit base template" \
      org.opencontainers.image.source="https://github.com/itbm-labs/sandpit" \
      org.opencontainers.image.vendor="The Sandpit Authors"

USER agent
WORKDIR /home/agent/workspace
