# Makefile for Sandpit.
#
# Common targets:
#   make build       build the binaries, the credential helpers and the git-remote-sandpit link into bin/
#   make test        run the unit tests with the race detector
#   make test-short  run the unit tests that need no network
#   make fuzz        run each fuzz target for FUZZTIME
#   make e2e         run the end-to-end tests (needs runsc)
#   make bench       run the end-to-end benchmarks into bench/
#   make check-glibc check the newest glibc version that sandpit-vmm needs
#   make generate    generate pkg/api from api/openapi.yaml
#   make generate-proto check the driver plug-in protocol and generate its Go code
#   make docs        write docs/cli.md and docs/api-scopes.md from the code
#   make agent-pins  update the checksums of the agents after a change of a version (AGENTS)
#   make base-digests print the digests of the published base templates, for BASE_DIGESTS
#   make demo        record the demo of README.md into docs/images/demo (needs runsc or a microVM)
#   make docs-site   build and check the documentation site in DOCS_SITE (needs Python 3.11)
#   make docs-serve  build the site, and show it on DOCS_ADDR
#   make lint        check gofmt, go vet and staticcheck
#   make staticcheck run staticcheck for Linux, macOS and Windows
#   make vulncheck   look for known vulnerabilities in the Go modules
#   make vet-windows run go vet for Windows on amd64 and arm64
#   make actionlint  check the GitHub workflows with actionlint
#   make nfpm        run nfpm (NFPM_ARGS), the tool of the desktop packages
#   make install     install the binaries and the credential helpers (PREFIX, DESTDIR, GUEST_DIR)
#   make clean       remove the build output
#
# Desktop app (the nested module in desktop/):
#   make desktop          build bin/sandpit-desktop (GTK=3 for GTK 3)
#   make desktop-frontend build the web front end (needs npm)
#   make desktop-bindings generate the TypeScript bindings of the services
#   make desktop-test     run go vet, the unit tests and the fuzz targets
#   make desktop-e2e      run the end-to-end tests under Xvfb
#   make desktop-check-release check that bin/sandpit-desktop is a release build
#   make desktop-deb      build the app and its .deb package into bin/desktop
#   make desktop-rpm      build the app and its .rpm package into bin/desktop
#   make desktop-tarball  build the app and its tarballs into bin/desktop
#
# SDKs for TypeScript and Python (sdk/typescript and sdk/python):
#   make sdk-fake      build bin/sandpit-sdk-fake, the fake daemon of the SDK tests
#   make sdk-generate  generate the SDK code from api/openapi.yaml (needs npm and Python 3)
#   make sdk-check     check the generated code and the versions, run the linters and sdk-test
#   make sdk-test      run the SDK tests against bin/sandpit-sdk-fake

SHELL := /bin/sh
.DEFAULT_GOAL := build

GO ?= go

# GOFMT is the gofmt of the Go toolchain that GO uses, and not the gofmt in
# PATH. The two can be different versions: with GOTOOLCHAIN=auto, the go
# command changes to the toolchain of go.mod, but gofmt does not.
GOFMT ?= $(shell $(GO) env GOROOT)/bin/gofmt

# GO_TOOL is the go command of the same toolchain. Use it for "go run
# TOOL@VERSION" when the tool reads the Go code of this repository. For that
# command, Go 1.24 and older ignore the toolchain of go.mod. They build the
# tool with an older Go, and the tool then cannot read the code.
GO_TOOL ?= $(shell $(GO) env GOROOT)/bin/go
MODULE := github.com/itbm-labs/sandpit

# The version comes from the latest Git tag (v1.2.3 gives 1.2.3). With no
# tag, the version is the default of internal/version.
VERSION ?= $(shell git describe --tags --match 'v[0-9]*' 2>/dev/null | sed 's/^v//')
ifeq ($(strip $(VERSION)),)
VERSION := 0.1.0-dev
endif
COMMIT ?= $(shell git rev-parse --short=12 HEAD 2>/dev/null)

# BASE_DIGESTS pins the base templates in the build (the output of make
# base-digests). Without it, a build uses the images that the tags name.
BASE_DIGESTS ?=

LDFLAGS := -s -w \
	-X $(MODULE)/internal/version.Version=$(VERSION) \
	-X $(MODULE)/internal/version.Commit=$(COMMIT) \
	-X $(MODULE)/templates.defaultBaseDigests=$(BASE_DIGESTS)
GOFLAGS_BUILD := -trimpath -ldflags '$(LDFLAGS)'

# sandpit, sandpitd, sandpit-init and the credential helpers are static:
# CGO_ENABLED=0.
# sandpit-init runs as PID 1 in the guest, so it must not need a dynamic
# loader. The guest is always Linux, so the build makes sandpit-init for
# Linux also on a macOS host. sandpit-vmm is the only cgo build (CGO_ENABLED=1), because it
# calls C libraries such as libpsx. It may need only the C library
# (VMM_LIBS) and the dynamic loader of the C library. To build it for
# another architecture, set CC to a C cross compiler for that
# architecture, for example:
#   make build GOARCH=arm64 CC=aarch64-linux-gnu-gcc
export CGO_ENABLED := 0

# The built-in credential helpers (cmd/sandpit-credential-*). The daemon
# finds them in its own folder, so they go next to sandpitd. Each helper
# runs the command-line tool of a password manager or secret manager.
HELPERS := 1password vault aws gcp azure
HELPER_BINS := $(addprefix sandpit-credential-,$(HELPERS))

STATIC_BINS := sandpit sandpitd sandpit-init $(HELPER_BINS)
VMM_BIN := sandpit-vmm
BINS := $(STATIC_BINS) $(VMM_BIN)
BIN_DIR := bin

# The shared libraries that sandpit-vmm may need. All of them are part of
# the C library: glibc (libc, libdl, libpthread and the dynamic loader), or
# musl on Alpine Linux.
VMM_LIBS := libc.so.6 libdl.so.2 libpthread.so.0 ld-linux-x86-64.so.2 ld-linux-aarch64.so.1 \
	libc.musl-x86_64.so.1 libc.musl-aarch64.so.1

# The CLI is also the Git remote helper of clone mode. Git runs
# git-remote-sandpit for a remote URL that starts with "sandpit::". The
# build and the install make this name as a symbolic link to sandpit.
GIT_REMOTE_LINK := git-remote-sandpit

# Install locations. The daemon finds sandpit-vmm and sandpit-init next to
# its own binary, then in PATH, then in /usr/lib/sandpit. For an install in
# your home folder, set LIBDIR to the same folder as BINDIR, for example:
#   make install PREFIX=$$HOME/.local LIBDIR=$$HOME/.local/bin
PREFIX ?= /usr/local
BINDIR ?= $(PREFIX)/bin
LIBDIR ?= /usr/lib/sandpit
SYSTEMD_USER_DIR ?= $(PREFIX)/lib/systemd/user
DESTDIR ?=

# The guest artefacts of the microVM backends: libkrun.so.1, libkrunfw.so.5
# (the guest kernel) and the static mke2fs of the guest tools.
# packaging/guest/README.md tells how to build them. GUEST_DIR is a folder
# with one subfolder for each architecture, for example out/amd64. When
# GUEST_DIR is set, make install also installs the files of GUEST_ARCH:
# the libraries in LIBDIR, and mke2fs in LIBDIR/guest/<arch>. The libkrun
# backend looks for these files in /usr/lib/sandpit, so keep the default
# LIBDIR. make guest-tree copies the files of each release architecture
# into bin/guest for the release (.goreleaser.yaml). GUEST_ARCH is
# GOARCH, else the GOARCH of go. When go is not in PATH, for example in
# "sudo make install", GUEST_ARCH is the architecture of the host.
GUEST_DIR ?=
GUEST_ARCH ?= $(or $(GOARCH),$(shell $(GO) env GOARCH 2>/dev/null || uname -m | sed -e 's/^x86_64$$/amd64/' -e 's/^aarch64$$/arm64/'))
GUEST_LIBS := libkrun.so.1 libkrunfw.so.5
GUEST_TOOLS := mke2fs
RELEASE_ARCHES := amd64 arm64

# The Windows architectures that make vet-windows checks.
WINDOWS_ARCHES := amd64 arm64

# make staticcheck runs staticcheck at STATICCHECK_VERSION with the checks of
# staticcheck.conf. STATICCHECK_BUILDS has one build for each system: a name,
# the environment and the build tags. One run merges the results of all
# builds. So it reports an unused name only when no build uses the name.
STATICCHECK_VERSION ?= v0.8.2
STATICCHECK ?= $(GO_TOOL) run honnef.co/go/tools/cmd/staticcheck@$(STATICCHECK_VERSION)
STATICCHECK_BUILDS := \
	'linux: GOOS=linux -tags=e2e,bench' \
	'darwin: GOOS=darwin GOARCH=arm64' \
	'windows: GOOS=windows'

# make vulncheck runs govulncheck at GOVULNCHECK_VERSION on the root module
# and on the desktop module. It downloads the Go vulnerability database.
GOVULNCHECK_VERSION ?= v1.11.0
GOVULNCHECK ?= $(GO_TOOL) run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)

# make actionlint checks the files in .github/workflows. ACTIONLINT runs
# actionlint at ACTIONLINT_VERSION. actionlint also runs shellcheck on the
# run scripts when shellcheck is in PATH. This version of actionlint does
# not know the ubuntu-26.04 runner labels, so ACTIONLINT_FLAGS ignores
# that one error. Remove the flag when a new version knows these labels.
# EXAMPLE_WORKFLOWS are workflows for other repositories.
EXAMPLE_WORKFLOWS := examples/ci-agent/agent.yml
ACTIONLINT_VERSION ?= v1.7.12
ACTIONLINT ?= $(GO) run github.com/rhysd/actionlint/cmd/actionlint@$(ACTIONLINT_VERSION)
ACTIONLINT_FLAGS ?= -ignore 'label "ubuntu-26\.04(-arm)?" is unknown'

# make kit-tck and make kit-tck-validate run the conformance suites of the
# Kit Specification (scripts/kit-tck.sh) in TestKitTCK of the end-to-end
# tests, with a daemon of the test harness. KIT_TCK_VERSION is the version
# of the suite. It is the version of github.com/docker/sandbox-kit-spec/v3
# in go.mod; another version builds kit-tck in a temporary module.
# KIT_TCK_FLAGS go to go test. The runtime suite takes hours.
KIT_TCK_VERSION ?= v3.0.0-m.14
KIT_TCK_FLAGS ?= -v -count=1 -timeout 10h

# make generate-proto runs buf at BUF_VERSION. buf checks the protocol of
# the driver plug-ins (PROTO_DIR) with its lint rules and its format, and
# generates the Go code into pkg/driverplugin/internal/driverpb. The
# versions of the protoc plug-ins are in $(PROTO_DIR)/buf.gen.yaml. They
# must match the protobuf and gRPC modules of go.mod.
BUF_VERSION ?= v1.74.0
BUF ?= $(GO) run github.com/bufbuild/buf/cmd/buf@$(BUF_VERSION)
PROTO_DIR := pkg/driverplugin/proto

# The newest glibc symbol version that the released sandpit-vmm and
# libkrun files may need (make check-glibc). glibc 2.34 is the C library of
# RHEL 9. Ubuntu 22.04 has 2.35 and Debian 12 has 2.36. The value "off"
# turns the check off, for example for a local snapshot release on a new
# distribution. GLIBC_CHECK_FILES are the files that the check reads.
GLIBC_MAX ?= 2.34
GLIBC_CHECK_FILES ?= $(BIN_DIR)/$(VMM_BIN)

# desktop_nfpm runs nfpm with packaging/desktop/nfpm.yaml for the packager
# $(1) (deb or rpm). It writes the package to DESKTOP_DIST with the usual
# file name of the packager, but with "-" for each "~" of a pre-release
# version: GitHub changes a "~" in the name of a release file. go run builds
# nfpm for this host.
desktop_nfpm = @[ "$(DESKTOP_GOOS)" = linux ] || { \
		echo "error: the desktop packages are for Linux; GOOS is $(DESKTOP_GOOS)" >&2; exit 1; }; \
	case '$(DESKTOP_ARCH)' in amd64|arm64) ;; *) \
		echo "error: the desktop packages are for amd64 and arm64; GOARCH is $(DESKTOP_ARCH)" >&2; exit 1;; esac; \
	mkdir -p '$(DESKTOP_DIST)' && \
	echo "nfpm package --packager $(1) --target $(DESKTOP_DIST)/" && \
	DESKTOP_PKG_ARCH='$(DESKTOP_ARCH)' DESKTOP_PKG_VERSION='$(VERSION)' \
	DESKTOP_PKG_BIN='$(BIN_DIR)/$(DESKTOP_BIN)' \
	SANDPIT_DEB_VERSION='$(SANDPIT_DEB_VERSION)' SANDPIT_RPM_VERSION='$(SANDPIT_RPM_VERSION)' \
	DESKTOP_PKG_GLIBC='$(DESKTOP_GLIBC)' \
	$(if $(SOURCE_DATE_EPOCH),SOURCE_DATE_EPOCH='$(SOURCE_DATE_EPOCH)') \
	GOOS= GOARCH= CGO_ENABLED=0 $(NFPM) package --config packaging/desktop/nfpm.yaml \
		--packager $(1) --target '$(DESKTOP_DIST)/' && \
	(cd '$(DESKTOP_DIST)' && for f in *~*.$(1); do \
		[ ! -f "$$f" ] || mv -f -- "$$f" "$$(printf '%s' "$$f" | tr '~' '-')" || exit 1; done)

# install_file installs the file $(2) as $(3) with the mode $(1). It writes
# a temporary file in the folder of $(3), then renames it to $(3). A
# running sandbox maps sandpit-init and the libkrun libraries into memory.
# A write into the old file would stop such a sandbox with SIGBUS. A
# rename keeps the old file for the running sandbox.
install_file = install -m $(1) $(2) $(dir $(3)).$(notdir $(3)).new && mv -f $(dir $(3)).$(notdir $(3)).new $(3)

FUZZTIME ?= 10s

# GO_TEST runs the tests of make test and make e2e. The CI gives it the
# runner of test/testrun, which lists the failed tests at the end of the log:
#   make e2e GO_TEST='go run ./test/testrun run --'
# TEST_FLAGS and E2E_FLAGS are flags of go test.
GO_TEST ?= $(GO) test
TEST_FLAGS ?=
E2E_FLAGS ?= -v -count=1 -timeout 30m

# The desktop app is the nested Go module in desktop/. It uses Wails v3 and
# needs cgo. On Linux, it needs GTK 4 and WebKitGTK 6.0. GTK=3 builds with
# GTK 3 and WebKit2GTK 4.1 instead. The production tag turns off the
# developer tools of the web view. DESKTOP_FUZZTIME is the time for each
# fuzz target of make desktop-test. WAILS3 runs the Wails command-line
# tool, which generates the bindings. NPM builds the front end.
#
# DESKTOP_UPDATE_KEY is the public release key of the updater of the app:
# the standard base64 form of the 32 bytes of the ed25519 key. The command
# "sandpit-update-manifest public-key" writes it. With no key, the app
# never looks for updates and never installs one.
DESKTOP_DIR := desktop
DESKTOP_BIN := sandpit-desktop
DESKTOP_MODULE := $(MODULE)/desktop
GTK ?= 4
DESKTOP_TAGS := production$(if $(filter 3,$(GTK)), gtk3)
DESKTOP_GOOS = $(shell $(GO) env GOOS 2>/dev/null)
DESKTOP_ARCH = $(shell $(GO) env GOARCH 2>/dev/null)
DESKTOP_EXE = $(shell $(GO) env GOEXE 2>/dev/null)
DESKTOP_UPDATE_KEY ?=
DESKTOP_LDFLAGS = $(LDFLAGS)$(if $(filter windows,$(DESKTOP_GOOS)), -H windowsgui)$(if $(DESKTOP_UPDATE_KEY), \
	-X $(DESKTOP_MODULE)/internal/update.publicKeyB64=$(DESKTOP_UPDATE_KEY))
DESKTOP_FUZZTIME ?= 5s
WAILS3 ?= $(GO_TOOL) run github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0
NPM ?= npm

# make desktop-check-release checks DESKTOP_CHECK_FILE: a production build
# of the app with the built front end, with no test tags (mcp, server,
# devtools, desktope2e) and no race detector. With
# DESKTOP_REQUIRE_UPDATE_KEY=1, DESKTOP_UPDATE_KEY must be set, and the app
# must have that key.
DESKTOP_CHECK_FILE ?= $(BIN_DIR)/$(DESKTOP_BIN)$(DESKTOP_EXE)
DESKTOP_REQUIRE_UPDATE_KEY ?=

# The Linux packages of the desktop app (make desktop-deb, desktop-rpm and
# desktop-tarball) go to DESKTOP_DIST. NFPM runs nfpm at NFPM_VERSION, and
# make nfpm runs it with NFPM_ARGS. packaging/desktop/nfpm.yaml has the
# contents of the .deb and .rpm packages. The packages need the sandpit
# package of the same version. nfpm and GoReleaser write a pre-release
# version such as 1.4.0-rc.1 as 1.4.0~rc.1. For rpm, each "-" of the
# pre-release part becomes "_". SANDPIT_DEB_VERSION and SANDPIT_RPM_VERSION
# follow these rules. The files get the time of the last commit
# (SOURCE_DATE_EPOCH), so that a build of the same commit gives the same
# packages. DESKTOP_GLIBC is the oldest glibc that the packages ask for:
# the targets check that the app needs no newer glibc (check-glibc).
NFPM_VERSION ?= v2.49.0
NFPM ?= $(GO) run github.com/goreleaser/nfpm/v2/cmd/nfpm@$(NFPM_VERSION)
NFPM_ARGS ?= --version
DESKTOP_DIST := $(BIN_DIR)/desktop
DESKTOP_APP_ID := io.github.itbm_labs.sandpit.desktop
DESKTOP_ICON_SIZES := 16 24 32 48 64 128 256 512
DESKTOP_GLIBC ?= 2.34
SOURCE_DATE_EPOCH ?= $(shell git log -1 --format=%ct 2>/dev/null)
DESKTOP_VCORE = $(firstword $(subst +, ,$(VERSION)))
DESKTOP_VMETA = $(patsubst $(DESKTOP_VCORE)%,%,$(VERSION))
DESKTOP_VNUM = $(firstword $(subst -, ,$(DESKTOP_VCORE)))
DESKTOP_VPRE = $(if $(findstring -,$(DESKTOP_VCORE)),$(patsubst $(DESKTOP_VNUM)-%,%,$(DESKTOP_VCORE)))
SANDPIT_DEB_VERSION = $(DESKTOP_VNUM)$(if $(DESKTOP_VPRE),~$(DESKTOP_VPRE))$(DESKTOP_VMETA)
SANDPIT_RPM_VERSION = $(DESKTOP_VNUM)$(if $(DESKTOP_VPRE),~$(subst -,_,$(DESKTOP_VPRE)))$(DESKTOP_VMETA)

# The benchmarks (make bench). BENCH_BACKEND sets SANDPIT_E2E_BACKEND.
# BENCH_COUNT is the number of runs of each benchmark. BENCH_PATTERN
# selects the benchmarks (a go test -bench pattern). BENCH_FLAGS adds
# other go test flags. The result goes to bench/<backend>-<host>.txt. Use
# benchstat to compare two results.
BENCH_BACKEND ?= gvisor
BENCH_COUNT ?= 10
BENCH_PATTERN ?= .
BENCH_FLAGS ?= -timeout 3h
BENCH_DIR := bench
BENCH_HOST ?= $(shell uname -n 2>/dev/null | cut -d. -f1)
BENCH_OUT = $(BENCH_DIR)/$(BENCH_BACKEND)-$(or $(BENCH_HOST),host).txt

# The SDKs for TypeScript and Python. make sdk-fake builds SDK_FAKE, the
# fake daemon of the SDK tests (test/sdkfake), for this computer. The SDK
# tests get its absolute path in the variable SANDPIT_SDK_FAKE. The other
# sdk-* targets skip an SDK when SDK_TS_DIR has no package.json or
# SDK_PY_DIR has no pyproject.toml.
#
# make sdk-generate runs "npm run generate" in SDK_TS_DIR. It also runs
# openapi-python-client with the configuration SDK_PY_CONFIG, which writes
# the package SDK_PY_GENERATED. make sdk-check compares SDK_TS_GENERATED
# and SDK_PY_GENERATED with Git, so commit the generated code. npm ci runs
# when SDK_TS_DIR/node_modules is older than package-lock.json, with no
# install scripts. The Python tools (openapi-python-client, pytest, ruff
# and mypy) go into the virtual environment SDK_VENV. PYTHON makes it, and
# pip installs SDK_PY_DIR/requirements-dev.txt and then the Python SDK
# with its test extras. pip installs them again when one of
# requirements-dev.txt and pyproject.toml changes.
SDK_FAKE_EXE = $(shell GOOS= GOARCH= $(GO) env GOEXE 2>/dev/null)
SDK_FAKE = $(BIN_DIR)/sandpit-sdk-fake$(SDK_FAKE_EXE)
SDK_TS_DIR := sdk/typescript
SDK_TS_GENERATED := $(SDK_TS_DIR)/src/generated
SDK_PY_DIR := sdk/python
SDK_PY_CONFIG := $(SDK_PY_DIR)/openapi-python-client.yaml
SDK_PY_GENERATED := $(SDK_PY_DIR)/src/sandpit_sdk/_generated
SDK_VENV ?= .cache/sdk-venv
SDK_VENV_BIN = $(abspath $(SDK_VENV))/bin
PYTHON ?= python3

# sdk_npm_ci runs npm ci in SDK_TS_DIR when node_modules is older than
# package-lock.json.
sdk_npm_ci = if [ ! '$(SDK_TS_DIR)/node_modules/.package-lock.json' -nt '$(SDK_TS_DIR)/package-lock.json' ]; then \
		echo "cd $(SDK_TS_DIR) && $(NPM) ci --ignore-scripts"; \
		(cd '$(SDK_TS_DIR)' && $(NPM) ci --ignore-scripts) || exit 1; \
	fi

# sdk_venv makes or updates SDK_VENV when it is older than
# requirements-dev.txt or pyproject.toml of SDK_PY_DIR.
sdk_venv = stamp='$(SDK_VENV)/.sandpit-installed'; \
	if [ ! -f "$$stamp" ] || [ '$(SDK_PY_DIR)/requirements-dev.txt' -nt "$$stamp" ] || \
		[ '$(SDK_PY_DIR)/pyproject.toml' -nt "$$stamp" ]; then \
		echo "$(PYTHON) -m venv $(SDK_VENV) && pip install -r $(SDK_PY_DIR)/requirements-dev.txt && pip install -e '$(SDK_PY_DIR)[test]'"; \
		$(PYTHON) -m venv '$(SDK_VENV)' && \
		'$(SDK_VENV_BIN)/python' -m pip install --quiet --disable-pip-version-check -r '$(SDK_PY_DIR)/requirements-dev.txt' && \
		'$(SDK_VENV_BIN)/python' -m pip install --quiet --disable-pip-version-check -e '$(SDK_PY_DIR)[test]' && \
		touch "$$stamp" || exit 1; \
	fi

# sdk_clean_env removes the variables that select a daemon, so that an
# SDK test never reaches a real daemon by mistake.
sdk_clean_env = unset SANDPIT_HOST SANDPIT_TOKEN SANDPIT_TLS_BUNDLE SANDPIT_SSH_COMMAND

# The documentation site (website/README.md). The generator goes into the
# virtual environment DOCS_VENV, with the versions and the hashes of
# website/requirements.txt. pip takes only wheels, so it runs no code of a
# package.
DOCS_SITE ?= .cache/docs-site
DOCS_VENV ?= .cache/docs-venv
DOCS_ADDR ?= 127.0.0.1:8000

.PHONY: all build check-static check-glibc guest-tree test test-short fuzz e2e kit-tck kit-tck-validate bench bench-check \
	generate generate-proto docs demo docs-site docs-serve agent-pins base-digests lint fmt vet vet-windows staticcheck vulncheck actionlint nfpm install uninstall completions clean help \
	desktop desktop-frontend desktop-bindings desktop-test desktop-e2e desktop-check-release \
	desktop-deb desktop-rpm desktop-tarball \
	sdk-fake sdk-generate sdk-check sdk-test

all: lint build test

help:
	@sed -n 's/^## //p' $(firstword $(MAKEFILE_LIST))

## build: build all binaries, the credential helpers and the git-remote-sandpit link into bin/.
build:
	@mkdir -p $(BIN_DIR)
	$(GO) build $(GOFLAGS_BUILD) -o $(BIN_DIR)/ ./cmd/sandpit ./cmd/sandpitd $(addprefix ./cmd/,$(HELPER_BINS))
	GOOS=linux $(GO) build $(GOFLAGS_BUILD) -o $(BIN_DIR)/ ./cmd/sandpit-init
	CGO_ENABLED=1 $(GO) build $(GOFLAGS_BUILD) -o $(BIN_DIR)/ ./cmd/$(VMM_BIN)
	ln -sf sandpit $(BIN_DIR)/$(GIT_REMOTE_LINK)
	@$(MAKE) --no-print-directory check-static

## check-static: make sure that sandpit, sandpitd, sandpit-init and the credential helpers are static, and that sandpit-vmm needs only the C library.
# The ELF checks need readelf (GNU binutils). Without readelf, only the
# CGO_ENABLED checks run.
check-static:
	@for b in $(STATIC_BINS); do \
		$(GO) version -m $(BIN_DIR)/$$b | grep -q 'CGO_ENABLED=0' || \
			{ echo "error: $(BIN_DIR)/$$b is not a static (CGO_ENABLED=0) build" >&2; exit 1; }; \
	done
	@$(GO) version -m $(BIN_DIR)/$(VMM_BIN) | grep -q 'CGO_ENABLED=1' || \
		{ echo "error: $(BIN_DIR)/$(VMM_BIN) is not a cgo (CGO_ENABLED=1) build" >&2; exit 1; }
	@if ! command -v readelf >/dev/null 2>&1; then \
		echo "warning: readelf is not installed, so check-static did not check the ELF headers" >&2; exit 0; fi; \
	for b in $(STATIC_BINS); do \
		if readelf -lW $(BIN_DIR)/$$b | grep -q INTERP; then \
			echo "error: $(BIN_DIR)/$$b asks for a dynamic loader" >&2; exit 1; fi; \
		if readelf -dW $(BIN_DIR)/$$b | grep -q '(NEEDED)'; then \
			echo "error: $(BIN_DIR)/$$b needs shared libraries" >&2; exit 1; fi; \
	done; \
	libs="$$(readelf -dW $(BIN_DIR)/$(VMM_BIN) | sed -n 's/.*(NEEDED).*\[\(.*\)\].*/\1/p')"; \
	for lib in $$libs; do \
		case " $(VMM_LIBS) " in \
		*" $$lib "*) ;; \
		*) echo "error: $(BIN_DIR)/$(VMM_BIN) needs $$lib; it may need only the C library ($(VMM_LIBS))" >&2; exit 1;; \
		esac; \
	done; \
	interp="$$(readelf -lW $(BIN_DIR)/$(VMM_BIN) | sed -n 's/.*program interpreter: \(.*\)\]/\1/p')"; \
	case "$$interp" in \
	/*/ld-linux-*.so.* | /*/ld-musl-*.so.1) ;; \
	*) echo "error: $(BIN_DIR)/$(VMM_BIN) asks for the dynamic loader '$$interp'; it may use only the loader of the C library" >&2; exit 1;; \
	esac

## check-glibc: make sure that GLIBC_CHECK_FILES need no glibc version newer than GLIBC_MAX.
# readelf lists the symbol versions that a file needs. GLIBC_ABI_DT_RELR
# (packed relocations) needs glibc 2.36. The release runs this check on
# each sandpit-vmm build and on the libkrun files (.goreleaser.yaml).
check-glibc:
	@if [ "$(GLIBC_MAX)" = off ]; then \
		echo "warning: GLIBC_MAX=off, so check-glibc did not check $(GLIBC_CHECK_FILES)" >&2; exit 0; fi; \
	command -v readelf >/dev/null 2>&1 || { echo "error: check-glibc needs readelf (GNU binutils)" >&2; exit 1; }; \
	for f in $(GLIBC_CHECK_FILES); do \
		vers="$$(readelf -VW "$$f")" || { echo "error: readelf cannot read $$f" >&2; exit 1; }; \
		need="$$(printf '%s\n' "$$vers" | sed -n -e 's/.*Name: GLIBC_\([0-9][0-9.]*\).*/\1/p' \
			-e 's/.*Name: GLIBC_ABI_DT_RELR.*/2.36/p' | sort -V | tail -n 1)"; \
		if [ -z "$$need" ]; then echo "$$f: needs no versioned glibc symbol"; continue; fi; \
		newest="$$(printf '%s\n%s\n' "$$need" "$(GLIBC_MAX)" | sort -V | tail -n 1)"; \
		if [ "$$newest" != "$(GLIBC_MAX)" ]; then \
			echo "error: $$f needs glibc $$need; the limit is $(GLIBC_MAX) (GLIBC_MAX)" >&2; exit 1; fi; \
		echo "$$f: needs glibc $$need or later; the limit is $(GLIBC_MAX)"; \
	done

## guest-tree: copy the guest artefacts of GUEST_DIR into bin/guest/<arch>/lib/sandpit for the release.
# GUEST_DIR must have the files of each architecture in RELEASE_ARCHES. A
# SHA256SUMS file in an architecture folder must agree with the files. The
# target first removes the old files of bin/guest/<arch>. It also runs
# check-glibc on the libraries.
guest-tree:
	@[ -n "$(GUEST_DIR)" ] || { echo "error: set GUEST_DIR to the folder of the guest artefacts" >&2; exit 1; }
	@for a in $(RELEASE_ARCHES); do \
		src="$(GUEST_DIR)/$$a"; \
		for f in $(GUEST_LIBS) $(GUEST_TOOLS); do \
			[ -s "$$src/$$f" ] || { echo "error: $$src/$$f does not exist or is empty; see packaging/guest/README.md" >&2; exit 1; }; \
		done; \
		if [ -f "$$src/SHA256SUMS" ]; then \
			(cd "$$src" && sha256sum --quiet -c SHA256SUMS) || \
				{ echo "error: the files in $$src do not agree with $$src/SHA256SUMS" >&2; exit 1; }; \
		fi; \
		dst="$(BIN_DIR)/guest/$$a/lib/sandpit"; \
		rm -rf "$(BIN_DIR)/guest/$$a" && install -d "$$dst/guest/$$a" || exit 1; \
		for f in $(GUEST_LIBS); do install -m 0644 "$$src/$$f" "$$dst/$$f" || exit 1; done; \
		for f in $(GUEST_TOOLS); do install -m 0755 "$$src/$$f" "$$dst/guest/$$a/$$f" || exit 1; done; \
	done
	@$(MAKE) --no-print-directory check-glibc \
		GLIBC_CHECK_FILES="$(foreach a,$(RELEASE_ARCHES),$(addprefix $(BIN_DIR)/guest/$(a)/lib/sandpit/,$(GUEST_LIBS)))"

## test: run all unit tests with the race detector.
# The race detector needs cgo. The tests of the sandbox manager take 7
# minutes, and more than the default limit of 10 minutes on a slow computer.
test: export CGO_ENABLED := 1
test:
	$(GO_TEST) -race -timeout 30m $(TEST_FLAGS) ./...

## test-short: run the unit tests in short mode (no network).
test-short:
	$(GO) test -short ./...

## fuzz: run each FuzzXxx target for FUZZTIME.
fuzz:
	FUZZTIME=$(FUZZTIME) GO=$(GO) sh scripts/fuzz.sh

## e2e: run the end-to-end tests. They need runsc (SANDPIT_E2E_RUNSC or PATH); see docs/dev/testing.md.
e2e: build
	$(GO_TEST) -tags e2e $(E2E_FLAGS) ./test/e2e/...

## kit-tck: run the runtime suite of the Kit Specification (KIT_TCK_VERSION) against Sandpit. It needs runsc and the network.
kit-tck: build
	SANDPIT_E2E_KIT_TCK=1 KIT_TCK_VERSION='$(KIT_TCK_VERSION)' GO='$(GO)' \
		$(GO) test -tags e2e -run '^TestKitTCK$$/^runtime$$' $(KIT_TCK_FLAGS) ./test/e2e

## kit-tck-validate: build test kits and example kits with sandpit kit build, and run the validator suite on them.
kit-tck-validate: build
	SANDPIT_E2E_KIT_TCK=1 KIT_TCK_VERSION='$(KIT_TCK_VERSION)' GO='$(GO)' \
		$(GO) test -tags e2e -run '^TestKitTCK$$/^validate$$' $(KIT_TCK_FLAGS) ./test/e2e

## bench: run the end-to-end benchmarks and write bench/<backend>-<host>.txt (BENCH_BACKEND, BENCH_COUNT).
# The benchmarks read the same SANDPIT_E2E_* variables as make e2e. The
# output goes to <result>.part first. Only a run that passes and has at
# least one benchmark result replaces the result, so a failed run keeps the
# last good result. A run in which all benchmarks skip (for example with no
# runsc) counts as failed. The shell has no pipefail, so a marker file keeps
# the result of go test through tee.
bench: build
	@mkdir -p $(BENCH_DIR)
	@rm -f '$(BENCH_OUT).part' '$(BENCH_OUT).failed'
	@echo "Writing $(BENCH_OUT)"
	@{ SANDPIT_E2E_BACKEND='$(BENCH_BACKEND)' $(GO) test -tags 'e2e bench' -run '^$$' \
		-bench '$(BENCH_PATTERN)' -count '$(BENCH_COUNT)' $(BENCH_FLAGS) ./test/e2e || \
		: > '$(BENCH_OUT).failed'; } | tee '$(BENCH_OUT).part'
	@if [ -e '$(BENCH_OUT).failed' ]; then rm -f '$(BENCH_OUT).failed'; \
		echo "error: the benchmarks failed; the output is in $(BENCH_OUT).part" >&2; exit 1; fi
	@grep -Eq '^Benchmark[^[:space:]]*[[:space:]]+[0-9]+[[:space:]]' '$(BENCH_OUT).part' || { \
		echo "error: no benchmark gave a result; the output is in $(BENCH_OUT).part" >&2; exit 1; }
	@mv -f '$(BENCH_OUT).part' '$(BENCH_OUT)'

## bench-check: check the result file of make bench against the hard limits (test/benchlimits).
bench-check:
	$(GO) run ./test/benchlimits '$(BENCH_OUT)'

## generate: generate the Go server stubs and client from api/openapi.yaml.
generate:
	$(GO) generate ./api/...

## generate-proto: check the driver plug-in protocol with buf (BUF_VERSION) and generate its Go code.
generate-proto:
	cd $(PROTO_DIR) && $(BUF) lint && $(BUF) format --diff --exit-code && $(BUF) generate

## docs: write the CLI reference (docs/cli.md) and the API token scopes (docs/api-scopes.md).
docs:
	SANDPIT_UPDATE_DOCS=1 $(GO) test ./internal/cli -run '^TestReference$$' -count=1
	SANDPIT_UPDATE_DOCS=1 $(GO) test ./api -run '^TestScopeDoc$$' -count=1

## agent-pins: update the pinned checksums in templates/*/Dockerfile from the npm registry and the files of the vendors.
# AGENTS selects the templates, for example AGENTS="codex kiro". With
# AGENT_PINS_FLAGS=-check, no file changes, and a value that is not current
# is an error.
agent-pins:
	$(GO) run ./internal/templates/agentpins $(AGENT_PINS_FLAGS) $(AGENTS)

## base-digests: print the digests of the published base templates, for BASE_DIGESTS of a build.
# The release workflow runs it. Use make -s, so that the output has only the
# digests. With BASE_DIGESTS_FLAGS=-allow-missing, the output is empty when
# the registry does not have the images.
base-digests:
	@$(GO) run ./internal/templates/basedigests $(BASE_DIGESTS_FLAGS)

## demo: record the terminal session of README.md again, from test/demo/scenario.yaml.
# The demo starts its own daemon with its own folders. It needs Linux, a
# backend that works, and a connection to the internet.
demo: build
	$(GO) run ./test/demo -bin $(BIN_DIR)

## docs-site: build the documentation site in DOCS_SITE, and check its links and anchors (needs Python 3.11).
docs-site:
	@stamp='$(DOCS_VENV)/.sandpit-installed'; \
	if [ ! -f "$$stamp" ] || [ website/requirements.txt -nt "$$stamp" ]; then \
		echo "$(PYTHON) -m venv $(DOCS_VENV) && pip install --require-hashes -r website/requirements.txt"; \
		$(PYTHON) -m venv '$(DOCS_VENV)' && \
		'$(DOCS_VENV)/bin/python' -m pip install --quiet --disable-pip-version-check \
			--require-hashes --only-binary :all: -r website/requirements.txt && \
		touch "$$stamp" || exit 1; \
	fi
	$(PYTHON) website/build.py '$(DOCS_SITE)'
	'$(DOCS_VENV)/bin/zensical' build --clean --strict --config-file '$(DOCS_SITE)/mkdocs.yml'
	$(PYTHON) website/check.py '$(DOCS_SITE)'

## docs-serve: build the documentation site, and show it on DOCS_ADDR. After a change, run it again.
docs-serve: docs-site
	'$(DOCS_VENV)/bin/zensical' serve --dev-addr '$(DOCS_ADDR)' --config-file '$(DOCS_SITE)/mkdocs.yml'

## lint: check the format, run go vet and staticcheck.
lint: fmt vet staticcheck

# fmt checks the Go files that Git knows: the tracked files and the new
# files that .gitignore does not ignore. So it skips the Go files in
# desktop/frontend/node_modules. Outside a Git work tree, it checks all Go
# files except node_modules.
fmt:
	@files="$$(git ls-files -co --exclude-standard -- '*.go' 2>/dev/null)" || files=""; \
	if [ -z "$$files" ]; then \
		files="$$(find . -name '*.go' -not -path '*/node_modules/*' -not -path './.git/*')"; \
	fi; \
	out="$$(printf '%s\n' "$$files" | while read -r f; do [ -f "$$f" ] && printf '%s\n' "$$f"; done | \
		xargs $(GOFMT) -l)" || { echo "error: $(GOFMT) failed" >&2; exit 1; }; \
	if [ -n "$$out" ]; then \
		echo "These files need gofmt:"; echo "$$out"; exit 1; \
	fi

vet:
	$(GO) vet ./...

## vet-windows: run go vet for Windows (amd64 and arm64) on all packages and their tests.
# This host cannot run the Windows code, but go vet type-checks it. The
# checks run with CGO_ENABLED=0, as the Windows builds do.
vet-windows:
	@for a in $(WINDOWS_ARCHES); do \
		echo "GOOS=windows GOARCH=$$a $(GO) vet ./..."; \
		GOOS=windows GOARCH=$$a $(GO) vet ./... || exit 1; \
	done

## staticcheck: run staticcheck (STATICCHECK_VERSION) on the packages and their tests for Linux, macOS and Windows.
staticcheck:
	printf '%s\n' $(STATICCHECK_BUILDS) | GOOS= GOARCH= $(STATICCHECK) -matrix ./...

## vulncheck: look for known vulnerabilities in the root module and the desktop module (GOVULNCHECK_VERSION).
# govulncheck reports a vulnerability only when the code can call it. The
# check of the desktop module needs cgo and the GTK 4 development files.
vulncheck:
	$(GOVULNCHECK) ./...
	cd $(DESKTOP_DIR) && CGO_ENABLED=1 $(GOVULNCHECK) ./...

## actionlint: check the GitHub workflows, also the one in examples, with actionlint (ACTIONLINT_VERSION).
actionlint:
	$(ACTIONLINT) $(ACTIONLINT_FLAGS)
	$(ACTIONLINT) $(ACTIONLINT_FLAGS) $(EXAMPLE_WORKFLOWS)

## nfpm: run nfpm (NFPM_VERSION) with NFPM_ARGS (default: --version).
# go run builds nfpm for this host, also when GOOS or GOARCH is set for
# the other targets.
nfpm:
	GOOS= GOARCH= CGO_ENABLED=0 $(NFPM) $(NFPM_ARGS)

## desktop: build the desktop app into bin/sandpit-desktop (GTK=3 builds with GTK 3).
# Without make desktop-frontend first, the app shows a page that tells you
# to build the front end.
desktop: export CGO_ENABLED := 1
desktop:
	@key='$(DESKTOP_UPDATE_KEY)'; \
	if [ -n "$$key" ] && ! printf '%s\n' "$$key" | grep -Eqx '[A-Za-z0-9+/]{43}='; then \
		echo "error: DESKTOP_UPDATE_KEY must be the base64 form of a 32-byte ed25519 public key" >&2; exit 1; fi
	@mkdir -p $(BIN_DIR)
	cd $(DESKTOP_DIR) && $(GO) build -trimpath -tags '$(DESKTOP_TAGS)' -ldflags '$(DESKTOP_LDFLAGS)' \
		-o ../$(BIN_DIR)/$(DESKTOP_BIN)$(DESKTOP_EXE) .

## desktop-frontend: build the web front end of the desktop app into desktop/frontend/dist (needs Node.js and npm).
# npm runs no install scripts of the packages. No package of
# package-lock.json needs one on Linux or Windows. On macOS, only the
# optional package fsevents has one, and the build does not use it.
desktop-frontend:
	@[ -f $(DESKTOP_DIR)/frontend/package.json ] || { \
		echo "error: $(DESKTOP_DIR)/frontend/package.json does not exist, so there is no front end to build" >&2; exit 1; }
	cd $(DESKTOP_DIR)/frontend && $(NPM) ci --ignore-scripts && $(NPM) run build

## desktop-bindings: generate the TypeScript bindings of the bound services into desktop/frontend/src/bindings.
# The generator reads the services that package app binds, and the events
# that it registers. Commit the result.
desktop-bindings: export CGO_ENABLED := 1
desktop-bindings:
	cd $(DESKTOP_DIR) && $(WAILS3) generate bindings -ts -i -d frontend/src/bindings .

## desktop-test: run go vet, the unit tests with the race detector and the fuzz targets (DESKTOP_FUZZTIME) of the desktop module.
desktop-test: export CGO_ENABLED := 1
desktop-test:
	cd $(DESKTOP_DIR) && $(GO) vet ./...
	cd $(DESKTOP_DIR) && $(GO) test -race ./...
	FUZZTIME=$(DESKTOP_FUZZTIME) GO=$(GO) sh scripts/fuzz.sh $$(grep -rlE --include='*_test.go' \
		--exclude-dir=node_modules '^func Fuzz[A-Za-z0-9_]*\(' $(DESKTOP_DIR) | grep -v '^$(DESKTOP_DIR)/test/e2e/' | \
		xargs -n1 dirname | sort -u)

## desktop-e2e: run the end-to-end tests of the desktop app under Xvfb (build tag desktope2e).
desktop-e2e: export CGO_ENABLED := 1
desktop-e2e: desktop
	@[ -d $(DESKTOP_DIR)/test/e2e ] || { \
		echo "error: $(DESKTOP_DIR)/test/e2e does not exist, so there are no desktop end-to-end tests" >&2; exit 1; }
	cd $(DESKTOP_DIR) && $(GO) test -tags desktope2e $(E2E_FLAGS) ./test/e2e/...

## desktop-check-release: check that the desktop app (DESKTOP_CHECK_FILE) is a release build.
# A release build has the production tag, the built front end, -trimpath
# and cgo on Linux and macOS. It has no tag of the test builds: mcp and
# server open a network port, devtools turns on the developer tools of the
# web view, and desktope2e adds the test hooks. It also has no race
# detector. The check reads the build information of the program with go
# version -m, so it also checks a program for another OS. The front end is
# in the program when the embedded file dist/index.html is in it. With
# DESKTOP_UPDATE_KEY, the program must have that key. A program for this
# host must give VERSION with --version.
desktop-check-release:
	@f='$(DESKTOP_CHECK_FILE)'; \
	[ -f "$$f" ] || { echo "error: $$f does not exist; run 'make desktop' first" >&2; exit 1; }; \
	info="$$($(GO) version -m "$$f")" || { echo "error: $$f is not a Go program" >&2; exit 1; }; \
	field() { printf '%s\n' "$$info" | sed -n "s/^[[:space:]]*build[[:space:]]*$$1=//p"; }; \
	printf '%s\n' "$$info" | grep -Eq '^[[:space:]]*path[[:space:]]+$(DESKTOP_MODULE)$$' || \
		{ echo "error: $$f is not the desktop app ($(DESKTOP_MODULE))" >&2; exit 1; }; \
	tags=",$$(field -tags),"; \
	case "$$tags" in *,production,*) ;; *) \
		echo "error: $$f has no production tag (tags: $$(field -tags))" >&2; exit 1;; esac; \
	for t in mcp server devtools desktope2e; do \
		case "$$tags" in *",$$t,"*) \
			echo "error: $$f has the tag $$t, which is only for tests" >&2; exit 1;; esac; \
	done; \
	[ "$$(field -race)" != true ] || { echo "error: $$f has the race detector" >&2; exit 1; }; \
	[ "$$(field -trimpath)" = true ] || { echo "error: $$f is not a -trimpath build" >&2; exit 1; }; \
	goos="$$(field GOOS)"; goarch="$$(field GOARCH)"; \
	case "$$goos" in linux|darwin) \
		[ "$$(field CGO_ENABLED)" = 1 ] || { echo "error: $$f is not a cgo build; the app needs cgo on $$goos" >&2; exit 1; };; esac; \
	LC_ALL=C grep -aqF 'dist/index.html' "$$f" || \
		{ echo "error: $$f has no front end; run 'make desktop-frontend', then 'make desktop'" >&2; exit 1; }; \
	key='$(DESKTOP_UPDATE_KEY)'; \
	if [ -n "$$key" ]; then \
		LC_ALL=C grep -aqF "$$key" "$$f" || \
			{ echo "error: $$f does not have the update key DESKTOP_UPDATE_KEY" >&2; exit 1; }; \
		key=yes; \
	elif [ "$(DESKTOP_REQUIRE_UPDATE_KEY)" = 1 ]; then \
		echo "error: DESKTOP_REQUIRE_UPDATE_KEY=1 needs DESKTOP_UPDATE_KEY" >&2; exit 1; \
	else key="not checked"; fi; \
	if [ "$$goos/$$goarch" = "$$($(GO) env GOHOSTOS)/$$($(GO) env GOHOSTARCH)" ]; then \
		v="$$("$$f" --version)" || { echo "error: $$f --version failed" >&2; exit 1; }; \
		[ "$$v" = '$(DESKTOP_BIN) $(VERSION)' ] || \
			{ echo "error: $$f gives the version '$$v', not '$(DESKTOP_BIN) $(VERSION)'" >&2; exit 1; }; \
	else v="not checked (the program is for $$goos/$$goarch)"; fi; \
	echo "$$f: release build for $$goos/$$goarch; version: $$v; update key: $$key"

## desktop-deb: build the desktop app and its .deb package into bin/desktop (Linux).
# When dpkg-deb is installed, the target checks the version of the
# package: it must be SANDPIT_DEB_VERSION, the version that the package
# needs of the sandpit package.
desktop-deb: desktop
	@$(MAKE) --no-print-directory desktop-check-release DESKTOP_CHECK_FILE=$(BIN_DIR)/$(DESKTOP_BIN)
	@$(MAKE) --no-print-directory check-glibc GLIBC_CHECK_FILES=$(BIN_DIR)/$(DESKTOP_BIN) GLIBC_MAX=$(DESKTOP_GLIBC)
	$(call desktop_nfpm,deb)
	@if command -v dpkg-deb >/dev/null 2>&1; then \
		deb='$(DESKTOP_DIST)/$(DESKTOP_BIN)_$(subst ~,-,$(SANDPIT_DEB_VERSION))_$(DESKTOP_ARCH).deb'; \
		[ -f "$$deb" ] || { echo "error: nfpm did not write $$deb" >&2; exit 1; }; \
		v="$$(dpkg-deb -f "$$deb" Version)"; \
		[ "$$v" = '$(SANDPIT_DEB_VERSION)' ] || { \
			echo "error: the version of $$deb is $$v, not $(SANDPIT_DEB_VERSION)" >&2; exit 1; }; \
		dpkg-deb -f "$$deb" Package Version Architecture Depends; \
	fi

## desktop-rpm: build the desktop app and its .rpm package into bin/desktop (Linux).
desktop-rpm: desktop
	@$(MAKE) --no-print-directory desktop-check-release DESKTOP_CHECK_FILE=$(BIN_DIR)/$(DESKTOP_BIN)
	@$(MAKE) --no-print-directory check-glibc GLIBC_CHECK_FILES=$(BIN_DIR)/$(DESKTOP_BIN) GLIBC_MAX=$(DESKTOP_GLIBC)
	$(call desktop_nfpm,rpm)

## desktop-tarball: build the desktop app and its tarballs into bin/desktop (Linux, needs GNU tar).
# sandpit-desktop_<version>_linux_<arch>.tar.gz has a folder with the app,
# the licence and, in share/, the desktop entry, the AppStream metadata and
# the icons. sandpit-desktop_<version>_linux_<arch>_update.tar.gz has only
# the app: it is the artefact of the updater, which puts the one file of
# the archive in the place of the program file of the app. The target
# makes the files in DESKTOP_STAGE, then removes that folder.
DESKTOP_STAGE := $(DESKTOP_DIST)/stage
desktop-tarball: desktop
	@$(MAKE) --no-print-directory desktop-check-release DESKTOP_CHECK_FILE=$(BIN_DIR)/$(DESKTOP_BIN)
	@$(MAKE) --no-print-directory check-glibc GLIBC_CHECK_FILES=$(BIN_DIR)/$(DESKTOP_BIN) GLIBC_MAX=$(DESKTOP_GLIBC)
	@[ "$(DESKTOP_GOOS)" = linux ] || { echo "error: the desktop tarball is for Linux; GOOS is $(DESKTOP_GOOS)" >&2; exit 1; }
	@tar --version 2>/dev/null | grep -q 'GNU tar' || { echo "error: desktop-tarball needs GNU tar" >&2; exit 1; }
	@set -e; \
	name='$(DESKTOP_BIN)_$(VERSION)_linux_$(DESKTOP_ARCH)'; \
	stage='$(DESKTOP_STAGE)'/"$$name"; share="$$stage/share"; \
	epoch='$(SOURCE_DATE_EPOCH)'; [ -n "$$epoch" ] || epoch="$$(date +%s)"; \
	rm -rf '$(DESKTOP_STAGE)'; \
	install -d "$$share/applications" "$$share/metainfo" "$$share/icons/hicolor/scalable/apps"; \
	install -m 0755 '$(BIN_DIR)/$(DESKTOP_BIN)' "$$stage/$(DESKTOP_BIN)"; \
	install -m 0644 LICENSE NOTICE "$$stage/"; \
	install -m 0644 packaging/desktop/$(DESKTOP_APP_ID).desktop "$$share/applications/"; \
	install -m 0644 packaging/desktop/$(DESKTOP_APP_ID).metainfo.xml "$$share/metainfo/"; \
	install -m 0644 packaging/desktop/icons/sandpit.svg "$$share/icons/hicolor/scalable/apps/$(DESKTOP_APP_ID).svg"; \
	for s in $(DESKTOP_ICON_SIZES); do \
		install -d "$$share/icons/hicolor/$${s}x$${s}/apps"; \
		install -m 0644 "packaging/desktop/icons/sandpit-$$s.png" "$$share/icons/hicolor/$${s}x$${s}/apps/$(DESKTOP_APP_ID).png"; \
	done; \
	out='$(DESKTOP_DIST)'; \
	tarflags="--sort=name --owner=0 --group=0 --numeric-owner --mtime=@$$epoch --format=gnu"; \
	rm -f "$$out/$$name.tar" "$$out/$$name.tar.gz" "$$out/$${name}_update.tar" "$$out/$${name}_update.tar.gz"; \
	tar $$tarflags -C '$(DESKTOP_STAGE)' -cf "$$out/$$name.tar" "$$name"; \
	tar $$tarflags -C "$$stage" -cf "$$out/$${name}_update.tar" '$(DESKTOP_BIN)'; \
	gzip -9n "$$out/$$name.tar" "$$out/$${name}_update.tar"; \
	rm -rf '$(DESKTOP_STAGE)'; \
	ls -l "$$out/$$name.tar.gz" "$$out/$${name}_update.tar.gz"

## sdk-fake: build bin/sandpit-sdk-fake, the fake daemon of the SDK tests, for this computer.
sdk-fake:
	@mkdir -p $(BIN_DIR)
	GOOS= GOARCH= $(GO) build $(GOFLAGS_BUILD) -o $(SDK_FAKE) ./test/sdkfake

## sdk-generate: generate the code of the TypeScript and Python SDKs from api/openapi.yaml (needs npm and Python 3).
sdk-generate:
	@if [ -f '$(SDK_TS_DIR)/package.json' ]; then \
		$(sdk_npm_ci); \
		echo "cd $(SDK_TS_DIR) && $(NPM) run generate"; \
		(cd '$(SDK_TS_DIR)' && $(NPM) run generate) || exit 1; \
	else \
		echo "$(SDK_TS_DIR)/package.json does not exist, so there is no TypeScript SDK to generate"; \
	fi
	@if [ -f '$(SDK_PY_DIR)/pyproject.toml' ]; then \
		$(sdk_venv); \
		echo "openapi-python-client generate --path api/openapi.yaml --config $(SDK_PY_CONFIG) --meta none --output-path $(SDK_PY_GENERATED) --overwrite"; \
		PATH='$(SDK_VENV_BIN)':"$$PATH" openapi-python-client generate --path api/openapi.yaml \
			--config '$(SDK_PY_CONFIG)' --meta none --output-path '$(SDK_PY_GENERATED)' --overwrite || exit 1; \
	else \
		echo "$(SDK_PY_DIR)/pyproject.toml does not exist, so there is no Python SDK to generate"; \
	fi

## sdk-check: run sdk-generate, check the generated code and the SDK versions, run the linters and type checks, then run sdk-test.
# The generated code must be the same as in Git. The versions of the SDK
# files must agree with internal/version (scripts/sdk-version.sh).
sdk-check: sdk-generate
	@if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then \
		paths=''; \
		for p in '$(SDK_TS_GENERATED)' '$(SDK_PY_GENERATED)'; do [ ! -e "$$p" ] || paths="$$paths $$p"; done; \
		if [ -n "$$paths" ]; then \
			changed="$$(git status --porcelain --untracked-files=all -- $$paths)" || exit 1; \
			if [ -n "$$changed" ]; then \
				echo "error: the generated SDK code is not the same as in Git; commit the output of make sdk-generate:" >&2; \
				printf '%s\n' "$$changed" >&2; exit 1; \
			fi; \
		fi; \
	else \
		echo "warning: this is not a Git work tree, so make sdk-check did not compare the generated SDK code" >&2; \
	fi
	sh scripts/sdk-version.sh --check
	@if [ -f '$(SDK_TS_DIR)/package.json' ]; then \
		echo "cd $(SDK_TS_DIR) && $(NPM) run typecheck && $(NPM) run lint"; \
		(cd '$(SDK_TS_DIR)' && $(NPM) run typecheck && $(NPM) run lint) || exit 1; \
	fi
	@if [ -f '$(SDK_PY_DIR)/pyproject.toml' ]; then \
		$(sdk_venv); \
		echo "cd $(SDK_PY_DIR) && ruff check . && ruff format --check . && mypy src"; \
		(cd '$(SDK_PY_DIR)' && '$(SDK_VENV_BIN)/python' -m ruff check . && \
			'$(SDK_VENV_BIN)/python' -m ruff format --check . && '$(SDK_VENV_BIN)/python' -m mypy src) || exit 1; \
	fi
	@$(MAKE) --no-print-directory sdk-test

## sdk-test: run the tests of the TypeScript and Python SDKs against bin/sandpit-sdk-fake.
sdk-test: sdk-fake
	@if [ -f '$(SDK_TS_DIR)/package.json' ]; then \
		$(sdk_npm_ci); \
		echo "cd $(SDK_TS_DIR) && $(NPM) test"; \
		(cd '$(SDK_TS_DIR)' && $(sdk_clean_env) && SANDPIT_SDK_FAKE='$(abspath $(SDK_FAKE))' $(NPM) test) || exit 1; \
	else \
		echo "$(SDK_TS_DIR)/package.json does not exist, so there is no TypeScript SDK to test"; \
	fi
	@if [ -f '$(SDK_PY_DIR)/pyproject.toml' ]; then \
		$(sdk_venv); \
		echo "cd $(SDK_PY_DIR) && python -m pytest"; \
		(cd '$(SDK_PY_DIR)' && $(sdk_clean_env) && SANDPIT_SDK_FAKE='$(abspath $(SDK_FAKE))' '$(SDK_VENV_BIN)/python' -m pytest) || exit 1; \
	else \
		echo "$(SDK_PY_DIR)/pyproject.toml does not exist, so there is no Python SDK to test"; \
	fi

## completions: write the shell completion files to bin/completions.
completions:
	sh scripts/completions.sh $(BIN_DIR)/completions

## install: install the binaries, the credential helpers, the git-remote-sandpit link, the systemd user unit and the guest artefacts of GUEST_DIR.
# Each file in LIBDIR replaces the old file by rename (see install_file).
install:
	@for b in $(BINS); do \
		[ -x $(BIN_DIR)/$$b ] || { echo "error: $(BIN_DIR)/$$b is missing; run 'make build' first" >&2; exit 1; }; \
	done
	@if [ -n "$(GUEST_DIR)" ]; then \
		for f in $(GUEST_LIBS) $(GUEST_TOOLS); do \
			[ -s "$(GUEST_DIR)/$(GUEST_ARCH)/$$f" ] || \
				{ echo "error: $(GUEST_DIR)/$(GUEST_ARCH)/$$f does not exist or is empty" >&2; exit 1; }; \
		done; \
	fi
	install -d $(DESTDIR)$(BINDIR) $(DESTDIR)$(LIBDIR) $(DESTDIR)$(SYSTEMD_USER_DIR)
	install -m 0755 $(BIN_DIR)/sandpit $(BIN_DIR)/sandpitd $(addprefix $(BIN_DIR)/,$(HELPER_BINS)) $(DESTDIR)$(BINDIR)/
	ln -sf sandpit $(DESTDIR)$(BINDIR)/$(GIT_REMOTE_LINK)
	$(call install_file,0755,$(BIN_DIR)/sandpit-vmm,$(DESTDIR)$(LIBDIR)/sandpit-vmm)
	$(call install_file,0755,$(BIN_DIR)/sandpit-init,$(DESTDIR)$(LIBDIR)/sandpit-init)
ifneq ($(strip $(GUEST_DIR)),)
	install -d $(DESTDIR)$(LIBDIR)/guest/$(GUEST_ARCH)
	$(foreach f,$(GUEST_LIBS),$(call install_file,0644,$(GUEST_DIR)/$(GUEST_ARCH)/$(f),$(DESTDIR)$(LIBDIR)/$(f)) && ) true
	$(foreach f,$(GUEST_TOOLS),$(call install_file,0755,$(GUEST_DIR)/$(GUEST_ARCH)/$(f),$(DESTDIR)$(LIBDIR)/guest/$(GUEST_ARCH)/$(f)) && ) true
endif
	sed 's|/usr/bin/sandpitd|$(BINDIR)/sandpitd|' packaging/systemd/sandpitd.service \
		> $(DESTDIR)$(SYSTEMD_USER_DIR)/sandpitd.service
	chmod 0644 $(DESTDIR)$(SYSTEMD_USER_DIR)/sandpitd.service
	@echo "Installed. Prepare this computer and start the daemon, as your own user, with: sandpit setup"

## uninstall: remove the installed files.
uninstall:
	rm -f $(DESTDIR)$(BINDIR)/sandpit $(DESTDIR)$(BINDIR)/sandpitd $(DESTDIR)$(BINDIR)/$(GIT_REMOTE_LINK)
	rm -f $(addprefix $(DESTDIR)$(BINDIR)/,$(HELPER_BINS))
	rm -f $(DESTDIR)$(LIBDIR)/sandpit-vmm $(DESTDIR)$(LIBDIR)/sandpit-init
	rm -f $(addprefix $(DESTDIR)$(LIBDIR)/,$(GUEST_LIBS))
	rm -f $(foreach a,$(RELEASE_ARCHES),$(addprefix $(DESTDIR)$(LIBDIR)/guest/$(a)/,$(GUEST_TOOLS)))
	rm -f $(DESTDIR)$(SYSTEMD_USER_DIR)/sandpitd.service
	@for a in $(RELEASE_ARCHES); do rmdir "$(DESTDIR)$(LIBDIR)/guest/$$a" 2>/dev/null || :; done
	@rmdir "$(DESTDIR)$(LIBDIR)/guest" 2>/dev/null || :
	@rmdir "$(DESTDIR)$(LIBDIR)" 2>/dev/null || :

## clean: remove the build output.
clean:
	rm -rf $(BIN_DIR) dist
