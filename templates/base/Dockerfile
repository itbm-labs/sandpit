# syntax=docker/dockerfile:1
#
# Sandpit base templates: ghcr.io/itbm-labs/sandpit/base
#
# This file makes three images. Each one adds layers to the one before it,
# so the images share their lower layers, on the registry and on the disk of
# the user:
#
#   Target   Tag        Contents
#   slim     1-slim     Debian stable with the tools that each agent needs:
#                       Git, GitHub CLI, make, jq, ripgrep, curl, CA
#                       certificates, Python 3 with uv and Node.js LTS.
#   docker   1-docker   slim, and Docker Engine with the Buildx and Compose
#                       plugins. The agents and the builder sandbox use this
#                       image if the user does not select another one.
#   full     1          docker, and:
#     - Languages: Go, PHP with Composer, Ruby with Bundler, Java (OpenJDK)
#       with Maven, and Rust with rustup. The C compiler and linker
#       (build-essential) are also in the image.
#     - Databases: PostgreSQL, MariaDB, Valkey and SQLite, servers and
#       clients. The servers do not start with the sandbox. Start one with
#       "sudo service <name> start".
#     - Browser: Playwright with Chromium and its system libraries.
#     - Display: TigerVNC Xvnc (a virtual X server with a VNC server),
#       xauth, fonts, xdotool, xsetroot and xwd. The guest agent starts Xvnc
#       only in a sandbox that has a display ("sandpit run --display").
#
# "docker buildx build templates/base" builds the full image. Add
# "--target slim" or "--target docker" for the other ones. The targets
# base-slim, base-docker and base of templates/docker-bake.hcl build them
# all.
#
# The non-root user "agent" has password-less sudo. A custom template starts
# with FROM and one of the tags.
#
# At sandbox start, sandpit-init (PID 1 of the guest) gives the "agent" user
# the UID of the host user, so that file ownership stays correct on the host.
# That UID is not known at build time, so the shared tool folders of Rust
# (RUSTUP_HOME, CARGO_HOME) and Playwright (PLAYWRIGHT_BROWSERS_PATH) are
# writable for all users.
#
# CI builds the images again each week, so that they get the security fixes
# of Debian, Node.js, Go and Rust. The Debian image stays pinned by digest
# (and Dependabot updates the pin), so the first RUN upgrades the packages
# that the image already has to the versions of trixie-security and
# trixie-updates. NODE_MAJOR selects the Node.js LTS line. GO_VERSION empty
# means the latest stable Go release. RUST_TOOLCHAIN selects the Rust
# toolchain. Composer, rustup-init and Playwright are pinned by version, and
# the build checks the SHA-256 of each download.

FROM ghcr.io/astral-sh/uv:0.13.10@sha256:a3ea1357342c1a4bf9a0c53a3deb1b55379aefa037338d8113d5771efa01774f AS uv

# --- slim ------------------------------------------------------------------

FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0 AS slim

ARG TARGETARCH
ARG NODE_MAJOR=26
# The OpenPGP fingerprint of the apt repository key of GitHub CLI.
ARG GH_KEY_FPR=7F38BBB59D064DBCB3D84D725612B36462313325
ARG DEBIAN_FRONTEND=noninteractive

SHELL ["/bin/bash", "-o", "pipefail", "-c"]

# PostgreSQL in the full image makes its first cluster with the locale of
# the build, so the locale is set before all packages.
ENV LANG=C.UTF-8

# Debian packages. apt-get install does not upgrade the packages of the
# pinned image, so full-upgrade comes first and gets their security fixes.
# The Node.js binaries from nodejs.org need libatomic1. Pi (the template
# "pi") uses fdfind, and downloads the program when the image has none.
RUN apt-get update \
 && apt-get full-upgrade -y --no-install-recommends \
 && apt-get install -y --no-install-recommends \
      ca-certificates curl gnupg git make jq ripgrep fd-find sudo less procps \
      openssh-client unzip xz-utils iproute2 libatomic1 \
      python3 python3-venv python3-pip python-is-python3 \
 && rm -rf /var/lib/apt/lists/*

# GitHub CLI from its apt repository. The build stops if the repository key
# has another fingerprint.
RUN install -d -m 0755 /etc/apt/keyrings \
 && curl -fsSL --proto '=https' https://cli.github.com/packages/githubcli-archive-keyring.gpg -o /etc/apt/keyrings/githubcli.gpg \
 && gpg --show-keys --with-colons /etc/apt/keyrings/githubcli.gpg | grep -q "^fpr:::::::::${GH_KEY_FPR}:" \
 && chmod 0644 /etc/apt/keyrings/githubcli.gpg \
 && echo "deb [arch=${TARGETARCH} signed-by=/etc/apt/keyrings/githubcli.gpg] https://cli.github.com/packages stable main" \
      > /etc/apt/sources.list.d/github-cli.list \
 && apt-get update \
 && apt-get install -y --no-install-recommends gh \
 && rm -rf /var/lib/apt/lists/* \
 && gh --version

# Node.js LTS from nodejs.org. The build checks the SHA-256 of the archive.
RUN set -eux; \
    case "${TARGETARCH}" in \
      amd64) arch=x64 ;; \
      arm64) arch=arm64 ;; \
      *) echo "unsupported architecture ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    base="https://nodejs.org/dist/latest-v${NODE_MAJOR}.x"; \
    tmp="$(mktemp -d)"; cd "$tmp"; \
    curl -fsSLO --proto '=https' "${base}/SHASUMS256.txt"; \
    file="$(grep -oE "node-v[0-9]+\.[0-9]+\.[0-9]+-linux-${arch}\.tar\.xz" SHASUMS256.txt | head -n1)"; \
    test -n "${file}"; \
    curl -fsSLO --proto '=https' "${base}/${file}"; \
    grep "  ${file}\$" SHASUMS256.txt | sha256sum -c -; \
    tar -xJf "${file}" -C /usr/local --strip-components=1 --no-same-owner \
      --exclude='node-v*/CHANGELOG.md' --exclude='node-v*/README.md'; \
    install -d /usr/local/share/doc/node; \
    mv /usr/local/LICENSE /usr/local/share/doc/node/LICENSE; \
    cd /; rm -rf "$tmp"; \
    node --version; npm --version; \
    rm -rf /root/.npm /tmp/node-compile-cache

# uv and uvx, the Python package and project manager.
COPY --from=uv /uv /uvx /usr/local/bin/

# The agent user: UID 1000, home /home/agent, password-less sudo, and the
# docker group. npm installs global packages of the agent in its home. The
# docker group is in this image, so that the agent can use the Docker socket
# after sandpit-add-docker with no new login.
RUN set -eux; \
    groupadd --gid 1000 agent; \
    useradd --uid 1000 --gid agent --create-home --home-dir /home/agent --shell /bin/bash agent; \
    groupadd --system docker; \
    usermod -aG docker agent; \
    echo 'agent ALL=(ALL:ALL) NOPASSWD: ALL' > /etc/sudoers.d/agent; \
    chmod 0440 /etc/sudoers.d/agent; \
    visudo -cf /etc/sudoers.d/agent; \
    install -d -o agent -g agent -m 0755 \
      /home/agent/workspace /home/agent/.local /home/agent/.local/bin /home/agent/.npm-global; \
    echo 'prefix=/home/agent/.npm-global' > /home/agent/.npmrc; \
    chown agent:agent /home/agent/.npmrc; \
    git config --system init.defaultBranch main

# This image has no Docker Engine. sandpit-add-docker installs it, in the
# docker target below or in a sandbox. Until then, the docker command tells
# the user how to get Docker. The Docker CLI package replaces that file.
COPY --chmod=0755 sandpit-add-docker /usr/local/sbin/sandpit-add-docker
COPY --chmod=0755 docker-missing /usr/bin/docker

ENV PATH=/home/agent/.local/bin:/home/agent/.npm-global/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

# io.sandpit.template.base tells the daemon which base template an image
# starts from. The images that start from this one inherit it.
LABEL io.sandpit.template.version="1" \
      io.sandpit.template.base="slim" \
      org.opencontainers.image.title="Sandpit base template (slim)" \
      org.opencontainers.image.description="Debian with Git, GitHub CLI, Python and Node.js for Sandpit sandboxes" \
      org.opencontainers.image.source="https://github.com/itbm-labs/sandpit" \
      org.opencontainers.image.vendor="The Sandpit Authors"

USER agent
WORKDIR /home/agent/workspace
CMD ["/bin/bash"]

# --- docker ----------------------------------------------------------------

FROM slim AS docker

USER root

# Docker Engine, Buildx and Compose from the apt repository of Docker, with
# the script that also adds them to a sandbox of the slim image.
# sandpit-init starts dockerd on the first use of the Docker socket.
RUN sandpit-add-docker \
 && docker --version && docker buildx version && docker compose version

LABEL io.sandpit.template.base="docker" \
      org.opencontainers.image.title="Sandpit base template (docker)" \
      org.opencontainers.image.description="Debian with Docker Engine, Git, GitHub CLI, Python and Node.js for Sandpit sandboxes"

USER agent

# --- full ------------------------------------------------------------------

FROM docker AS full

ARG TARGETARCH
ARG GO_VERSION=
ARG RUST_TOOLCHAIN=stable
# Pinned downloads and their SHA-256 sums. Change each version together with
# its sums. The SHA-256 sums of the Playwright browser archives are in
# playwright-browsers.sha256.
ARG COMPOSER_VERSION=2.11.3
ARG COMPOSER_SHA256=04f8b003da4e3a2459056591fbfebd02b4dc3e5adeb158616b90cf55a65113ec
ARG RUSTUP_VERSION=1.29.3
ARG RUSTUP_SHA256_AMD64=b1c8cb14e30889e7e2999e6b69e62d9e9b9ffc0f4df8180564d306d9680e6c55
ARG RUSTUP_SHA256_ARM64=9f608c142e0e38a78957d0661ba1dfaf0b6fb37184cfaa4b9a0aa57af6184282
ARG PLAYWRIGHT_VERSION=1.65.1
ARG DEBIAN_FRONTEND=noninteractive

SHELL ["/bin/bash", "-o", "pipefail", "-c"]
USER root

# Languages from Debian: PHP with the common extensions, Ruby with Bundler,
# and the default JDK (headless) with Maven. build-essential and pkg-config
# give the C compiler and linker. Rust needs them to link programs, and the
# native modules of Node.js, Ruby and Python need them to build.
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      build-essential pkg-config \
      php-cli php-mbstring php-xml php-curl php-zip php-intl php-sqlite3 \
      php-pgsql php-mysql php-gd php-bcmath \
      ruby ruby-dev ruby-bundler \
      default-jdk-headless maven \
 && rm -rf /var/lib/apt/lists/* \
 && php --version && ruby --version && bundle --version && java -version && mvn --version \
 && rm -rf /tmp/hsperfdata_root

# Database servers and clients from Debian: PostgreSQL, MariaDB, Valkey and
# SQLite. Valkey is the BSD-licensed fork of Redis, with the same commands
# and protocol. The image does not have Redis, because the Redis 8 package
# of Debian has the AGPL v3 licence. Debian does not add the Redis names,
# so the build adds redis-server, redis-cli, redis-benchmark and the
# service name redis-server as links to Valkey. policy-rc.d stops the
# package scripts from starting the servers during the build. The servers
# do not start with the sandbox; the agent starts one with
# "sudo service <name> start". The build adds the database user "agent"
# with all privileges to PostgreSQL and MariaDB. It logs in
# through the Unix socket with no password (peer and unix_socket
# authentication). The build changes the databases with the servers in
# single-user and bootstrap mode, so no server runs during the build. In
# bootstrap mode, FLUSH PRIVILEGES loads the grant tables for CREATE USER.
# The bootstrap does not use native AIO, because an emulated build (QEMU)
# can lack it. The ssl-cert package makes a "snakeoil" key pair at install
# time, and PostgreSQL uses it for TLS. Each copy of a published image has
# the same private key, so the build removes the key pair and turns off TLS
# in PostgreSQL.
RUN printf '#!/bin/sh\nexit 101\n' > /usr/sbin/policy-rc.d && chmod 0755 /usr/sbin/policy-rc.d \
 && apt-get update \
 && apt-get install -y --no-install-recommends \
      postgresql postgresql-client mariadb-server mariadb-client \
      valkey-server valkey-tools sqlite3 \
 && rm -f /usr/sbin/policy-rc.d \
 && rm -rf /var/lib/apt/lists/* \
 && read -r pg_version pg_cluster _ < <(pg_lsclusters --no-header) \
 && printf '%s\n' 'CREATE ROLE agent SUPERUSER LOGIN;' 'CREATE DATABASE agent OWNER agent;' \
    | runuser -u postgres -- "/usr/lib/postgresql/${pg_version}/bin/postgres" --single \
        -D "/var/lib/postgresql/${pg_version}/${pg_cluster}" \
        -c "config_file=/etc/postgresql/${pg_version}/${pg_cluster}/postgresql.conf" \
        -c exit_on_error=on postgres > /dev/null \
 && printf '%s\n' 'FLUSH PRIVILEGES;' "CREATE USER 'agent'@'localhost' IDENTIFIED VIA unix_socket;" \
      "GRANT ALL PRIVILEGES ON *.* TO 'agent'@'localhost' WITH GRANT OPTION;" \
    | mariadbd --user=mysql --bootstrap --innodb-use-native-aio=0 \
 && pg_conftool "${pg_version}" "${pg_cluster}" set ssl off \
 && pg_conftool "${pg_version}" "${pg_cluster}" remove ssl_cert_file \
 && pg_conftool "${pg_version}" "${pg_cluster}" remove ssl_key_file \
 && find /etc/ssl/certs -lname ssl-cert-snakeoil.pem -delete \
 && rm -f /etc/ssl/certs/ssl-cert-snakeoil.pem /etc/ssl/private/ssl-cert-snakeoil.key \
 && for n in server cli benchmark; do ln -s "/usr/bin/valkey-${n}" "/usr/local/bin/redis-${n}"; done \
 && ln -s valkey-server /etc/init.d/redis-server \
 && psql --version && mariadb --version && valkey-server --version && redis-cli --version && sqlite3 --version

# Go from go.dev. The build checks the SHA-256 of the archive.
RUN set -eux; \
    version="${GO_VERSION}"; \
    if [ -z "${version}" ]; then \
      version="$(curl -fsSL --proto '=https' 'https://go.dev/dl/?mode=json' | jq -r '[.[] | select(.stable)][0].version')"; \
    fi; \
    case "${version}" in go*) ;; *) version="go${version}" ;; esac; \
    file="${version}.linux-${TARGETARCH}.tar.gz"; \
    sha="$(curl -fsSL --proto '=https' 'https://go.dev/dl/?mode=json&include=all' \
      | jq -r --arg f "${file}" '[.[].files[] | select(.filename == $f) | .sha256][0] // empty')"; \
    test -n "${sha}"; \
    curl -fsSL --proto '=https' -o /tmp/go.tar.gz "https://dl.google.com/go/${file}"; \
    echo "${sha}  /tmp/go.tar.gz" | sha256sum -c -; \
    tar -xzf /tmp/go.tar.gz -C /usr/local --no-same-owner; \
    rm -f /tmp/go.tar.gz; \
    /usr/local/go/bin/go version

# Composer from getcomposer.org. The build checks the SHA-256 of the file.
RUN set -eux; \
    curl -fsSL --proto '=https' -o /tmp/composer.phar \
      "https://getcomposer.org/download/${COMPOSER_VERSION}/composer.phar"; \
    echo "${COMPOSER_SHA256}  /tmp/composer.phar" | sha256sum -c -; \
    install -m 0755 /tmp/composer.phar /usr/local/bin/composer; \
    rm -f /tmp/composer.phar; \
    COMPOSER_ALLOW_SUPERUSER=1 composer --version --no-interaction; \
    rm -rf /root/.config/composer /root/.cache/composer /root/.local/share/composer

# The shared tool folders of Rust and Playwright.
ENV RUSTUP_HOME=/usr/local/rustup \
    CARGO_HOME=/usr/local/cargo \
    PLAYWRIGHT_BROWSERS_PATH=/opt/ms-playwright

# Rust from rustup: the toolchain RUST_TOOLCHAIN with the minimal profile,
# clippy and rustfmt. The build checks the SHA-256 of rustup-init, and
# rustup checks the SHA-256 of each toolchain component. The agent user can
# add toolchains and install crates.
RUN set -eux; \
    case "${TARGETARCH}" in \
      amd64) triple=x86_64-unknown-linux-gnu; sha="${RUSTUP_SHA256_AMD64}" ;; \
      arm64) triple=aarch64-unknown-linux-gnu; sha="${RUSTUP_SHA256_ARM64}" ;; \
      *) echo "unsupported architecture ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    curl -fsSL --proto '=https' -o /tmp/rustup-init \
      "https://static.rust-lang.org/rustup/archive/${RUSTUP_VERSION}/${triple}/rustup-init"; \
    echo "${sha}  /tmp/rustup-init" | sha256sum -c -; \
    chmod 0755 /tmp/rustup-init; \
    /tmp/rustup-init -y --no-modify-path --profile minimal \
      --default-toolchain "${RUST_TOOLCHAIN}" --component clippy,rustfmt; \
    rm -f /tmp/rustup-init; \
    rm -rf "${CARGO_HOME}/registry" "${RUSTUP_HOME}/downloads" "${RUSTUP_HOME}/tmp"; \
    chmod -R a+w "${RUSTUP_HOME}" "${CARGO_HOME}"; \
    "${CARGO_HOME}/bin/rustc" --version; \
    "${CARGO_HOME}/bin/cargo" --version; \
    "${CARGO_HOME}/bin/cargo" clippy --version; \
    "${CARGO_HOME}/bin/rustfmt" --version

# Playwright from npm, with Chromium and its system libraries.
# "playwright install-deps" installs the Debian packages that Chromium
# needs. Playwright does not check its browser downloads, so the build
# downloads each archive itself, checks it with the SHA-256 sums in
# playwright-browsers.sha256, and gives it to "playwright install" from a
# local web server on 127.0.0.1. The server uses a free port, because the
# builds of two platforms can run at the same time on one network. A
# project that pins another Playwright version can add its own browser to
# PLAYWRIGHT_BROWSERS_PATH without root.
RUN --mount=type=bind,source=playwright-browsers.sha256,target=/tmp/playwright-browsers.sha256 \
    set -eux; \
    npm install --global --no-audit --no-fund "playwright@${PLAYWRIGHT_VERSION}"; \
    playwright install-deps chromium; \
    rm -rf /var/lib/apt/lists/*; \
    mirror="$(mktemp -d)"; \
    server=; \
    trap 'kill "${server}" 2> /dev/null || true; rm -rf "${mirror}" "${mirror}.port"' EXIT; \
    awk -v arch="${TARGETARCH}" '$1 == arch { print $2 "  " $3 }' \
      /tmp/playwright-browsers.sha256 > "${mirror}/SHA256SUMS"; \
    test -s "${mirror}/SHA256SUMS"; \
    while read -r _ path; do \
      mkdir -p "${mirror}/${path%/*}"; \
      curl -fsSL --proto '=https' -o "${mirror}/${path}" "https://cdn.playwright.dev/${path}"; \
    done < "${mirror}/SHA256SUMS"; \
    (cd "${mirror}" && sha256sum -c SHA256SUMS); \
    python3 -I -c 'import functools, http.server, sys; \
      h = functools.partial(http.server.SimpleHTTPRequestHandler, directory=sys.argv[1]); \
      s = http.server.ThreadingHTTPServer(("127.0.0.1", 0), h); \
      open(sys.argv[2], "w").write(str(s.server_address[1])); \
      s.serve_forever()' "${mirror}" "${mirror}.port" > /dev/null 2>&1 & server=$!; \
    for _ in $(seq 1 100); do if [ -s "${mirror}.port" ]; then break; fi; sleep 0.2; done; \
    port="$(cat "${mirror}.port")"; \
    PLAYWRIGHT_DOWNLOAD_HOST="http://127.0.0.1:${port}" NO_PROXY=127.0.0.1 no_proxy=127.0.0.1 \
      playwright install chromium; \
    chmod a+w "${PLAYWRIGHT_BROWSERS_PATH}" "${PLAYWRIGHT_BROWSERS_PATH}/.links"; \
    playwright --version; \
    rm -rf /root/.npm /root/.cache /tmp/node-compile-cache

# The display packages: TigerVNC Xvnc, xauth, a basic font, and xdotool,
# xsetroot and xwd for scripts and tests. Playwright already installed the
# X libraries, so this layer adds only a few megabytes. The guest agent
# starts the window manager Openbox with the display.
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      tigervnc-standalone-server openbox xauth x11-xserver-utils x11-apps xdotool \
      fonts-dejavu-core \
 && rm -rf /var/lib/apt/lists/* \
 && test -x /usr/bin/Xtigervnc

# GEM_HOME puts the gems of "gem install" and "bundle install" in the home
# of the agent, so they need no root. COMPOSER_HOME does the same for
# "composer global require", and its vendor/bin folder is in the PATH.
# NODE_PATH lets a Node.js script use the global Playwright package with
# require("playwright").
ENV GEM_HOME=/home/agent/.local/share/gem \
    COMPOSER_HOME=/home/agent/.config/composer \
    JAVA_HOME=/usr/lib/jvm/default-java \
    NODE_PATH=/usr/local/lib/node_modules \
    PATH=/home/agent/.local/bin:/home/agent/.npm-global/bin:/home/agent/go/bin:/home/agent/.local/share/gem/bin:/home/agent/.config/composer/vendor/bin:/usr/local/cargo/bin:/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin

LABEL io.sandpit.template.base="full" \
      org.opencontainers.image.title="Sandpit base template" \
      org.opencontainers.image.description="Debian with Docker Engine, Git, GitHub CLI, Node.js, Python, Go, PHP, Ruby, Java, Rust, PostgreSQL, MariaDB, Valkey, SQLite and Playwright with Chromium for Sandpit sandboxes"

USER agent
