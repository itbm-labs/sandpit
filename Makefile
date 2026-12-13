# Makefile for Sandpit.
#
# Common targets:
#   make build       build the four binaries and the git-remote-sandpit link into bin/
#   make test        run the unit tests with the race detector
#   make test-short  run the unit tests that need no network
#   make fuzz        run each fuzz target for FUZZTIME
#   make e2e         run the end-to-end tests (needs runsc)
#   make bench       run the end-to-end benchmarks into bench/
#   make check-glibc check the newest glibc version that sandpit-vmm needs
#   make generate    generate pkg/api from api/openapi.yaml
#   make docs        write docs/cli.md from the CLI code
#   make lint        check gofmt and go vet
#   make vet-windows run go vet for Windows on amd64 and arm64
#   make actionlint  check the GitHub workflows with actionlint
#   make install     install the binaries (PREFIX, DESTDIR, GUEST_DIR)
#   make clean       remove the build output
#
# Desktop app (the nested module in desktop/):
#   make desktop          build bin/sandpit-desktop (GTK=3 for GTK 3)
#   make desktop-frontend build the web front end (needs npm)
#   make desktop-bindings generate the TypeScript bindings of the services
#   make desktop-test     run go vet, the unit tests and the fuzz targets
#   make desktop-e2e      run the end-to-end tests under Xvfb

SHELL := /bin/sh
.DEFAULT_GOAL := build

GO ?= go
MODULE := github.com/itbm/sandpit

# The version comes from the latest Git tag (v1.2.3 gives 1.2.3). With no
# tag, the version is the default of internal/version.
VERSION ?= $(shell git describe --tags --match 'v[0-9]*' 2>/dev/null | sed 's/^v//')
ifeq ($(strip $(VERSION)),)
VERSION := 0.1.0-dev
endif
COMMIT ?= $(shell git rev-parse --short=12 HEAD 2>/dev/null)

LDFLAGS := -s -w \
	-X $(MODULE)/internal/version.Version=$(VERSION) \
	-X $(MODULE)/internal/version.Commit=$(COMMIT)
GOFLAGS_BUILD := -trimpath -ldflags '$(LDFLAGS)'

# sandpit, sandpitd and sandpit-init are static: CGO_ENABLED=0.
# sandpit-init runs as PID 1 in the guest, so it must not need a dynamic
# loader. The guest is always Linux, so the build makes sandpit-init for
# Linux also on a macOS host. sandpit-vmm is the only cgo build (CGO_ENABLED=1), because it
# calls C libraries such as libpsx. It may need only the C library
# (VMM_LIBS) and the dynamic loader of the C library. To build it for
# another architecture, set CC to a C cross compiler for that
# architecture, for example:
#   make build GOARCH=arm64 CC=aarch64-linux-gnu-gcc
export CGO_ENABLED := 0

STATIC_BINS := sandpit sandpitd sandpit-init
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

# make actionlint checks the files in .github/workflows. ACTIONLINT runs
# actionlint at ACTIONLINT_VERSION. actionlint also runs shellcheck on the
# run scripts when shellcheck is in PATH. This version of actionlint does
# not know the ubuntu-26.04 runner labels, so ACTIONLINT_FLAGS ignores
# that one error. Remove the flag when a new version knows these labels.
ACTIONLINT_VERSION ?= v1.7.12
ACTIONLINT ?= $(GO) run github.com/rhysd/actionlint/cmd/actionlint@$(ACTIONLINT_VERSION)
ACTIONLINT_FLAGS ?= -ignore 'label "ubuntu-26\.04(-arm)?" is unknown'

# The newest glibc symbol version that the released sandpit-vmm and
# libkrun files may need (make check-glibc). glibc 2.34 is the C library of
# RHEL 9. Ubuntu 22.04 has 2.35 and Debian 12 has 2.36. The value "off"
# turns the check off, for example for a local snapshot release on a new
# distribution. GLIBC_CHECK_FILES are the files that the check reads.
GLIBC_MAX ?= 2.34
GLIBC_CHECK_FILES ?= $(BIN_DIR)/$(VMM_BIN)

# install_file installs the file $(2) as $(3) with the mode $(1). It writes
# a temporary file in the folder of $(3), then renames it to $(3). A
# running sandbox maps sandpit-init and the libkrun libraries into memory.
# A write into the old file would stop such a sandbox with SIGBUS. A
# rename keeps the old file for the running sandbox.
install_file = install -m $(1) $(2) $(dir $(3)).$(notdir $(3)).new && mv -f $(dir $(3)).$(notdir $(3)).new $(3)

FUZZTIME ?= 10s
E2E_FLAGS ?= -v -count=1 -timeout 30m

# The desktop app is the nested Go module in desktop/. It uses Wails v3 and
# needs cgo. On Linux, it needs GTK 4 and WebKitGTK 6.0. GTK=3 builds with
# GTK 3 and WebKit2GTK 4.1 instead. The production tag turns off the
# developer tools of the web view. DESKTOP_FUZZTIME is the time for each
# fuzz target of make desktop-test. WAILS3 runs the Wails command-line
# tool, which generates the bindings. NPM builds the front end.
DESKTOP_DIR := desktop
DESKTOP_BIN := sandpit-desktop
GTK ?= 4
DESKTOP_TAGS := production$(if $(filter 3,$(GTK)), gtk3)
DESKTOP_GOOS = $(shell $(GO) env GOOS 2>/dev/null)
DESKTOP_EXE = $(shell $(GO) env GOEXE 2>/dev/null)
DESKTOP_LDFLAGS = $(LDFLAGS)$(if $(filter windows,$(DESKTOP_GOOS)), -H windowsgui)
DESKTOP_FUZZTIME ?= 5s
WAILS3 ?= $(GO) run github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0
NPM ?= npm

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

.PHONY: all build check-static check-glibc guest-tree test test-short fuzz e2e bench \
	generate docs lint fmt vet vet-windows actionlint install uninstall completions clean help \
	desktop desktop-frontend desktop-bindings desktop-test desktop-e2e

all: lint build test

help:
	@sed -n 's/^## //p' $(firstword $(MAKEFILE_LIST))

## build: build all binaries and the git-remote-sandpit link into bin/.
build:
	@mkdir -p $(BIN_DIR)
	$(GO) build $(GOFLAGS_BUILD) -o $(BIN_DIR)/ ./cmd/sandpit ./cmd/sandpitd
	GOOS=linux $(GO) build $(GOFLAGS_BUILD) -o $(BIN_DIR)/ ./cmd/sandpit-init
	CGO_ENABLED=1 $(GO) build $(GOFLAGS_BUILD) -o $(BIN_DIR)/ ./cmd/$(VMM_BIN)
	ln -sf sandpit $(BIN_DIR)/$(GIT_REMOTE_LINK)
	@$(MAKE) --no-print-directory check-static

## check-static: make sure that sandpit, sandpitd and sandpit-init are static, and that sandpit-vmm needs only the C library.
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
# The race detector needs cgo.
test: export CGO_ENABLED := 1
test:
	$(GO) test -race ./...

## test-short: run the unit tests in short mode (no network).
test-short:
	$(GO) test -short ./...

## fuzz: run each FuzzXxx target for FUZZTIME.
fuzz:
	FUZZTIME=$(FUZZTIME) GO=$(GO) sh scripts/fuzz.sh

## e2e: run the end-to-end tests. They need runsc (SANDPIT_E2E_RUNSC or PATH); see CONTRIBUTING.md.
e2e: build
	$(GO) test -tags e2e $(E2E_FLAGS) ./test/e2e/...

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

## generate: generate the Go server stubs and client from api/openapi.yaml.
generate:
	$(GO) generate ./api/...

## docs: write the CLI reference (docs/cli.md) from the command tree.
docs:
	SANDPIT_UPDATE_DOCS=1 $(GO) test ./internal/cli -run '^TestReference$$' -count=1

## lint: check the format and run go vet.
lint: fmt vet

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
		xargs gofmt -l)"; \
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

## actionlint: check the GitHub workflows with actionlint (ACTIONLINT_VERSION).
actionlint:
	$(ACTIONLINT) $(ACTIONLINT_FLAGS)

## desktop: build the desktop app into bin/sandpit-desktop (GTK=3 builds with GTK 3).
# Without make desktop-frontend first, the app shows a page that tells you
# to build the front end.
desktop: export CGO_ENABLED := 1
desktop:
	@mkdir -p $(BIN_DIR)
	cd $(DESKTOP_DIR) && $(GO) build -trimpath -tags '$(DESKTOP_TAGS)' -ldflags '$(DESKTOP_LDFLAGS)' \
		-o ../$(BIN_DIR)/$(DESKTOP_BIN)$(DESKTOP_EXE) .

## desktop-frontend: build the web front end of the desktop app into desktop/frontend/dist (needs Node.js and npm).
desktop-frontend:
	@[ -f $(DESKTOP_DIR)/frontend/package.json ] || { \
		echo "error: $(DESKTOP_DIR)/frontend/package.json does not exist, so there is no front end to build" >&2; exit 1; }
	cd $(DESKTOP_DIR)/frontend && $(NPM) ci && $(NPM) run build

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

## completions: write the shell completion files to bin/completions.
completions:
	sh scripts/completions.sh $(BIN_DIR)/completions

## install: install the binaries, the git-remote-sandpit link, the systemd user unit and the guest artefacts of GUEST_DIR.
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
	install -m 0755 $(BIN_DIR)/sandpit $(BIN_DIR)/sandpitd $(DESTDIR)$(BINDIR)/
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
	@echo "Installed. Start the daemon with: systemctl --user daemon-reload && systemctl --user enable --now sandpitd"

## uninstall: remove the installed files.
uninstall:
	rm -f $(DESTDIR)$(BINDIR)/sandpit $(DESTDIR)$(BINDIR)/sandpitd $(DESTDIR)$(BINDIR)/$(GIT_REMOTE_LINK)
	rm -f $(DESTDIR)$(LIBDIR)/sandpit-vmm $(DESTDIR)$(LIBDIR)/sandpit-init
	rm -f $(addprefix $(DESTDIR)$(LIBDIR)/,$(GUEST_LIBS))
	rm -f $(foreach a,$(RELEASE_ARCHES),$(addprefix $(DESTDIR)$(LIBDIR)/guest/$(a)/,$(GUEST_TOOLS)))
	rm -f $(DESTDIR)$(SYSTEMD_USER_DIR)/sandpitd.service
	@for a in $(RELEASE_ARCHES); do rmdir "$(DESTDIR)$(LIBDIR)/guest/$$a" 2>/dev/null || :; done
	-rmdir $(DESTDIR)$(LIBDIR)/guest 2>/dev/null
	-rmdir $(DESTDIR)$(LIBDIR) 2>/dev/null

## clean: remove the build output.
clean:
	rm -rf $(BIN_DIR) dist
