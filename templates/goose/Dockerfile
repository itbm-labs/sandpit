# syntax=docker/dockerfile:1
#
# Sandpit template for Goose: the official template "goose"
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
# The build gets Goose from the npm packages of the project. Each one holds
# the program for one architecture and has no install script.

ARG BASE_IMAGE=ghcr.io/itbm-labs/sandpit/base:1-docker
FROM ${BASE_IMAGE}

ARG TARGETARCH
# The version of Goose, and the integrity values of the npm packages with
# its program for each architecture, @aaif/goose-binary-linux-x64 and
# @aaif/goose-binary-linux-arm64 (the "dist.integrity" field of the
# registry). Change them only when you upgrade Sandpit.
ARG GOOSE_VERSION=1.64.0
ARG GOOSE_INTEGRITY_AMD64=sha512-9tLnuwZ/Md+SCLpaJ3ctU0UUC0PSquTdgopEw00qLLtJyQPTo9MAn6lr2OHMwGJ5SkFt9NpG7NGR/0RYm/MLKA==
ARG GOOSE_INTEGRITY_ARM64=sha512-thlhYJQAFHKe5isMH5cafJ78ylAtT4yUwBIPspaJz4R0pmbiFQhi8KBL5EYJwdT3N36+jOnT3l3Cf4vGcBYwbg==

USER root
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
# The command "goose". It selects the model provider of the credential, and
# it gives Goose the MCP gateway entry of Sandpit. The comments of the script
# explain the details.
RUN install -d -m 0755 /usr/local/bin
COPY --chmod=0755 goose /usr/local/bin/goose

# The program of Goose goes to /usr/local/lib, because the command "goose" is
# the script. The build stops if the package has another checksum, or if the
# script starts a program with another version.
RUN set -eux; \
    case "${TARGETARCH}" in \
      amd64) arch=x64; sum="${GOOSE_INTEGRITY_AMD64}" ;; \
      arm64) arch=arm64; sum="${GOOSE_INTEGRITY_ARM64}" ;; \
      *) echo "unsupported architecture ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    pkg="goose-binary-linux-${arch}"; \
    tmp="$(mktemp -d)"; \
    file="${tmp}/goose.tgz"; \
    curl -fsSL --proto '=https' -o "${file}" "https://registry.npmjs.org/@aaif/${pkg}/-/${pkg}-${GOOSE_VERSION}.tgz"; \
    test "sha512-$(openssl dgst -sha512 -binary "${file}" | base64 -w 0)" = "${sum}" \
      || { echo "the Goose package has another checksum than the build argument" >&2; exit 1; }; \
    tar -xzf "${file}" -C "${tmp}" --no-same-owner package/bin/goose; \
    install -D -m 0755 "${tmp}/package/bin/goose" /usr/local/lib/goose/goose; \
    HOME="${tmp}" /usr/local/bin/goose --version | tee "${tmp}/version"; \
    grep -qxE " *${GOOSE_VERSION//./[.]}" "${tmp}/version"; \
    rm -rf "${tmp}"

# The sandbox is the isolation boundary, so Goose runs all tools with no
# approval prompts (GOOSE_MODE=auto). The sandbox has no keyring, so Goose
# keeps its own secrets in a file. The rules are the API hosts of the model
# providers.
LABEL io.sandpit.agent.name="goose" \
      io.sandpit.agent.version="${GOOSE_VERSION}" \
      io.sandpit.agent.command='["goose","session"]' \
      io.sandpit.agent.services='["anthropic","openai","google","aws","openrouter","groq","mistral","xai","github"]' \
      io.sandpit.agent.rules='["api.anthropic.com:443","api.openai.com:443","generativelanguage.googleapis.com:443","openrouter.ai:443","api.groq.com:443","api.mistral.ai:443","api.x.ai:443"]' \
      io.sandpit.agent.env='{"GOOSE_MODE":"auto","GOOSE_DISABLE_KEYRING":"1","GOOSE_TELEMETRY_OFF":"1"}' \
      org.opencontainers.image.title="Sandpit template for Goose" \
      org.opencontainers.image.description="Goose on the Sandpit base template" \
      org.opencontainers.image.source="https://github.com/itbm-labs/sandpit" \
      org.opencontainers.image.vendor="The Sandpit Authors"

USER agent
WORKDIR /home/agent/workspace
