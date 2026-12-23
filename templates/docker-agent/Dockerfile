# syntax=docker/dockerfile:1
#
# Sandpit template for Docker Agent: the official template "docker-agent"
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
#
# Docker Agent has no npm package. The build downloads the release binary
# for Linux from GitHub and checks its SHA-256. GitHub sends the download
# to its asset host, release-assets.githubusercontent.com.

ARG BASE_IMAGE=ghcr.io/itbm-labs/sandpit/base:1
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
# Docker Agent with one more toolset: the MCP gateway of the sandbox (the
# entry "mcp-gateway"). The entry reads the variables MCP_GATEWAY_URL and
# MCP_SENTINEL_TOKEN_NAME when Docker Agent runs, so the file holds no
# token. When the gateway is off, the variables are not set. Then the entry
# cannot start, and Docker Agent continues with its other tools.
#
# Docker Agent does not connect to a remote MCP server that has a private
# address, such as an RFC 1918 address, unless the entry has
# "allow_private_ips: true". The gateway address of the sandbox is a private
# address, so the entry sets this field. The field applies only to this
# entry.
#
# The build applies the flavour "sandpit" to the default agent with
# "docker-agent debug config", with no network. Then it checks that Docker
# Agent reads the file, keeps the entry and loads the tools of the agent.
# The tool list needs a model, so the check sets OPENAI_API_KEY to "none".
# It sends no request. If a new version of Docker Agent changes the
# configuration format, the build stops.
RUN --network=none set -eux; \
    tmp="$(mktemp -d)"; \
    export HOME="${tmp}" TELEMETRY_ENABLED=false DOCKER_AGENT_HIDE_TELEMETRY_BANNER=1; \
    docker-agent debug config default > "${tmp}/default.yaml"; \
    grep -qx 'agents:' "${tmp}/default.yaml"; \
    if grep -qx 'flavors:' "${tmp}/default.yaml"; then echo "the default agent has flavours" >&2; exit 1; fi; \
    { cat "${tmp}/default.yaml"; printf '%s\n' \
      'flavors:' \
      '  sandpit:' \
      '    agents:' \
      '      root:' \
      '        toolsets+:' \
      '          - type: mcp' \
      '            name: mcp-gateway' \
      '            allow_private_ips: true' \
      '            remote:' \
      '              url: ${env.MCP_GATEWAY_URL}' \
      '              transport_type: streamable' \
      '              headers:' \
      '                Authorization: Bearer ${env.MCP_SENTINEL_TOKEN_NAME}'; \
    } > "${tmp}/in.yaml"; \
    docker-agent debug config "${tmp}/in.yaml" sandpit > "${tmp}/sandpit.yaml"; \
    docker-agent debug config "${tmp}/sandpit.yaml" > "${tmp}/check.yaml"; \
    cmp "${tmp}/sandpit.yaml" "${tmp}/check.yaml"; \
    test "$(grep -c 'type: mcp$' "${tmp}/sandpit.yaml")" -eq 1; \
    grep -qF 'name: mcp-gateway' "${tmp}/sandpit.yaml"; \
    grep -qx '      allow_private_ips: true' "${tmp}/sandpit.yaml"; \
    grep -qF 'url: ${env.MCP_GATEWAY_URL}' "${tmp}/sandpit.yaml"; \
    grep -qF 'Authorization: Bearer ${env.MCP_SENTINEL_TOKEN_NAME}' "${tmp}/sandpit.yaml"; \
    OPENAI_API_KEY=none timeout 60 docker-agent debug toolsets "${tmp}/sandpit.yaml" > "${tmp}/toolsets" 2>&1; \
    test "$(grep -c 'tool(s) for root:' "${tmp}/toolsets")" -eq 1; \
    install -d -m 0755 /etc/docker-agent; \
    install -m 0644 "${tmp}/sandpit.yaml" /etc/docker-agent/sandpit.yaml; \
    rm -rf "${tmp}"

# The sandbox is the isolation boundary, so Docker Agent runs with all tool
# calls allowed (--yolo). The rules are the API hosts of the model
# providers, and models.dev, where Docker Agent gets its model catalogue.
# The variables turn off the telemetry, its banner and the
# first-run tour.
LABEL io.sandpit.agent.name="docker-agent" \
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
