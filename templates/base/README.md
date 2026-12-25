# Sandpit base template

`ghcr.io/itbm-labs/sandpit/base:1` is the base image of all official Sandpit
templates. Use it as the base image of your own templates.

## Contents

- Debian stable (Debian 13 "trixie", slim image).
- Docker Engine with the Buildx and Compose plugins. `sandpit-init` starts
  `dockerd` on the first use of the Docker socket.
- Git, GitHub CLI (`gh`), `make`, `jq`, `ripgrep`, `fdfind`, `curl`, CA certificates
  and the OpenSSH client.
- The C compiler and linker (`build-essential`) and `pkg-config`. Rust
  needs them to link programs. Native modules of Node.js, Ruby and Python
  need them to build.
- The languages, the database servers and the browser in the tables below.
- The non-root user `agent` with the home folder `/home/agent` and
  password-less `sudo`. The user is in the `docker` group.
- The working folder `/home/agent/workspace`. A mountless sandbox uses this
  folder.
- The label `io.sandpit.template.version="1"`.

At sandbox start, `sandpit-init` gives the `agent` user the UID of your host
user. File ownership in the workspace then stays correct on the host.

Languages:

| Language | Tools | Source |
| --- | --- | --- |
| Node.js | The LTS release of `NODE_MAJOR` (26), with `npm` | nodejs.org |
| Python 3 | Python 3.13 with `pip` and `venv`; `uv` and `uvx` | Debian; the uv image |
| Go | The latest stable release | go.dev |
| PHP | PHP 8.4 CLI with `bcmath`, `curl`, `gd`, `intl`, `mbstring`, `mysql` (`mysqli`, `pdo_mysql`), `pgsql` (`pgsql`, `pdo_pgsql`), `sqlite3` (`sqlite3`, `pdo_sqlite`), `xml` and `zip`; Composer 2.11.3 | Debian; getcomposer.org |
| Ruby | Ruby 3.3 with Bundler 2.6 | Debian |
| Java | OpenJDK 21 (the Debian default JDK, headless) with Maven 3.9 | Debian |
| Rust | The stable toolchain (minimal profile) with `cargo`, `clippy` and `rustfmt`; rustup 1.29.3 | static.rust-lang.org |

Databases:

| Database | Server | Start command | Client |
| --- | --- | --- | --- |
| PostgreSQL 17 | Yes | `sudo service postgresql start` | `psql` |
| MariaDB 11.8 | Yes | `sudo service mariadb start` | `mariadb` |
| Valkey 8.1 (a fork of Redis) | Yes | `sudo service valkey-server start` | `valkey-cli` or `redis-cli` |
| SQLite 3.46 | No, SQLite is a library | None | `sqlite3` |

Browser:

- Playwright 1.65.1 from npm, installed globally. The `playwright`
  command is in the `PATH`.
- Chromium for Playwright: Chrome for Testing 159 and Chrome Headless
  Shell 159, with FFmpeg. The browsers are in `/opt/ms-playwright`.
- The system libraries and fonts that Chromium needs, from Debian.

Display:

- TigerVNC `Xvnc`, a virtual X server with a VNC server. The guest agent
  starts it only in a sandbox that has a display. See
  [the display guide](../../docs/display.md).
- `xauth`, the DejaVu fonts, `xdotool`, `xsetroot` and `xwd`, from Debian.
- Openbox, a small window manager, from Debian. The guest agent starts it
  with the display.

## Size

For `linux/amd64`, the image is 1.47 GB compressed (the download) and
5.72 GB unpacked. The image with only the earlier tool set (Docker Engine,
Git, GitHub CLI, Node.js, Python and Go) was 0.39 GB compressed and 1.65 GB
unpacked. The biggest parts are the Playwright browsers (0.7 GB), Rust
(0.6 GB) and Java (0.3 GB).

## Use the databases

The database servers do not start with the sandbox. Start a server when you
need it:

```console
$ sudo service postgresql start
$ psql -c 'SELECT version()'
```

- PostgreSQL and MariaDB have the database user `agent` with all
  privileges. It logs in through the Unix socket with no password.
- PostgreSQL also has the database `agent`, so `psql` with no options
  connects.
- The servers listen only on the loopback interface (`localhost`). Valkey
  has no password.
- PostgreSQL has no TLS. The image does not have the "snakeoil" key pair of
  Debian, because each copy of a published image has the same private key.
- The data is on the sandbox disk. It stays until you remove the sandbox.
- To stop a server, use `sudo service <name> stop`.
- Valkey is the BSD-licensed fork of Redis. It uses the same commands and
  protocol, so Redis clients and libraries work with it. The image has the
  Redis names `redis-server`, `redis-cli`, `redis-benchmark` and the service
  name `redis-server` as links to Valkey. The image does not have Redis,
  because the Redis 8 package of Debian has the AGPL v3 licence.

## Use Playwright

A Node.js script can use the global Playwright package, because `NODE_PATH`
contains `/usr/local/lib/node_modules`:

```console
$ node -e "const { chromium } = require('playwright');
(async () => {
  const browser = await chromium.launch();
  const page = await browser.newPage();
  await page.goto('data:text/html,<title>Hello</title>');
  console.log(await page.title());
  await browser.close();
})();"
```

`PLAYWRIGHT_BROWSERS_PATH` is `/opt/ms-playwright`. All users can write to
this folder. A project that pins another Playwright version can add its
browser without root:

```console
$ npx playwright install chromium
```

This download needs the hosts `cdn.playwright.dev:443` and
`storage.googleapis.com:443` in the network policy of the sandbox.

The other browsers of Playwright need more system libraries. To install
them, use `sudo`, for example `sudo npx playwright install-deps firefox`.

## Environment variables

| Variable | Value | Use |
| --- | --- | --- |
| `LANG` | `C.UTF-8` | The locale. |
| `JAVA_HOME` | `/usr/lib/jvm/default-java` | The JDK. |
| `RUSTUP_HOME` | `/usr/local/rustup` | The Rust toolchains. All users can write to it. |
| `CARGO_HOME` | `/usr/local/cargo` | The Cargo programs and cache. All users can write to it. |
| `GEM_HOME` | `/home/agent/.local/share/gem` | The gems of `gem install` and `bundle install`, so they need no root. |
| `COMPOSER_HOME` | `/home/agent/.config/composer` | The packages of `composer global require`, so they need no root. |
| `NODE_PATH` | `/usr/local/lib/node_modules` | Lets `require("playwright")` find the global package. |
| `PLAYWRIGHT_BROWSERS_PATH` | `/opt/ms-playwright` | The Playwright browsers. All users can write to it. |

The `PATH` also contains the program folders of npm, Go, Ruby gems,
Composer and Cargo.

## Build

The image needs BuildKit, because it uses `TARGETARCH` and a bind mount in
a `RUN` step.

```console
$ docker buildx build --platform linux/amd64,linux/arm64 -t my-registry/base:1 templates/base
```

The build needs these hosts on port 443:

- Docker Hub, for `debian:trixie-slim` and `docker/dockerfile:1`.
- `ghcr.io` and `pkg-containers.githubusercontent.com`, for the uv image.
- `deb.debian.org`, `download.docker.com` and `cli.github.com`, for the
  Debian packages.
- `nodejs.org`, `go.dev`, `dl.google.com`, `getcomposer.org` and
  `static.rust-lang.org`.
- `registry.npmjs.org`, `cdn.playwright.dev` and `storage.googleapis.com`,
  for Playwright and its browsers.

On a `linux/amd64` computer with four processors and a fast network, the
build of one platform takes about 5 minutes.

Build arguments:

| Argument | Default | Use |
| --- | --- | --- |
| `NODE_MAJOR` | `26` | The Node.js LTS line. |
| `GO_VERSION` | empty | The Go release, for example `go1.27.4`. Empty means the latest stable release. |
| `RUST_TOOLCHAIN` | `stable` | The Rust toolchain, for example `1.100.1`. |
| `COMPOSER_VERSION`, `COMPOSER_SHA256` | `2.11.3` and its SHA-256 | The Composer release. |
| `RUSTUP_VERSION`, `RUSTUP_SHA256_AMD64`, `RUSTUP_SHA256_ARM64` | `1.29.3` and its SHA-256 sums | The rustup release. |
| `PLAYWRIGHT_VERSION` | `1.65.1` | The Playwright release. Change `playwright-browsers.sha256` with it. |

The build checks each download:

- Debian packages: apt checks the signature of each repository. The build
  checks the key fingerprints of the Docker and GitHub CLI repositories.
- Node.js and Go: the SHA-256 sums that nodejs.org and go.dev publish.
- Composer and rustup-init: the SHA-256 sums in the build arguments.
- The Rust toolchain: rustup checks the SHA-256 of each component.
- The Playwright package: npm checks the integrity hash from the npm
  registry.
- The Playwright browsers: Playwright does not check its downloads. The
  build downloads each archive and checks it with the SHA-256 sums in
  `playwright-browsers.sha256`. Then it gives the archives to
  `playwright install` from a local web server on `127.0.0.1`.

CI builds the image again each week, so that it gets the security fixes of
Debian, Node.js, Go and Rust. See `.github/workflows/templates.yml`.

To build all the official templates, each agent template on this base
image, run this command from the root of the repository:

```console
$ docker buildx bake --file templates/docker-bake.hcl
```

### Update a pin

1. Get the new version and its SHA-256 sums from the publisher:
   - Composer: `https://getcomposer.org/download/<version>/composer.phar.sha256sum`
   - rustup-init: `https://static.rust-lang.org/rustup/archive/<version>/<target>/rustup-init.sha256`,
     for the targets `x86_64-unknown-linux-gnu` and
     `aarch64-unknown-linux-gnu`.
2. For Playwright, list the browser downloads of the new version:

   ```console
   $ npx playwright@<version> install --dry-run chromium
   ```

3. Find the path that starts with `builds/` in each `Download url` line.
   For `arm64`, change `linux64` to `linux-arm64` and `ffmpeg-linux.zip` to
   `ffmpeg-linux-arm64.zip`, or run the command on an `arm64` computer.
4. Download each archive from `https://cdn.playwright.dev/<path>` and
   calculate its SHA-256 sum with `sha256sum`.
5. Write the architecture, the sum and the path of each archive in
   `playwright-browsers.sha256`.
6. Change the default values of the build arguments in the `Dockerfile`.

## Custom templates

Start your Dockerfile with this line:

```dockerfile
FROM ghcr.io/itbm-labs/sandpit/base:1
```

Change to `root` to install packages, and change back to `agent` at the end:

```dockerfile
FROM ghcr.io/itbm-labs/sandpit/base:1
USER root
RUN apt-get update && apt-get install -y --no-install-recommends libpq-dev \
 && rm -rf /var/lib/apt/lists/*
USER agent
```

See [docs/templates.md](../../docs/templates.md) for the labels and for the
use of a custom template.
