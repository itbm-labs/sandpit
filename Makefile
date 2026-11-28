# Makefile for Sandpit.
#
# Common targets:
#   make build       build the four binaries and the git-remote-sandpit link into bin/
#   make test        run the unit tests with the race detector
#   make test-short  run the unit tests that need no network
#   make fuzz        run each fuzz target for FUZZTIME
#   make e2e         run the end-to-end tests (needs runsc)
#   make bench       run the end-to-end benchmarks into bench/
#   make generate    generate pkg/api from api/openapi.yaml
#   make docs        write docs/cli.md from the CLI code
#   make lint        check gofmt and go vet
#   make install     install the binaries (PREFIX, DESTDIR)
#   make clean       remove the build output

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
# loader. sandpit-vmm is the only cgo build (CGO_ENABLED=1), because it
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

FUZZTIME ?= 10s
E2E_FLAGS ?= -v -count=1 -timeout 30m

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

.PHONY: all build check-static test test-short fuzz e2e bench generate docs lint \
	fmt vet install uninstall completions clean help

all: lint build test

help:
	@sed -n 's/^## //p' $(firstword $(MAKEFILE_LIST))

## build: build all binaries and the git-remote-sandpit link into bin/.
build:
	@mkdir -p $(BIN_DIR)
	$(GO) build $(GOFLAGS_BUILD) -o $(BIN_DIR)/ $(addprefix ./cmd/,$(STATIC_BINS))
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

fmt:
	@out="$$(gofmt -l .)"; \
	if [ -n "$$out" ]; then \
		echo "These files need gofmt:"; echo "$$out"; exit 1; \
	fi

vet:
	$(GO) vet ./...

## completions: write the shell completion files to bin/completions.
completions:
	sh scripts/completions.sh $(BIN_DIR)/completions

## install: install the binaries, the git-remote-sandpit link and the systemd user unit.
install:
	@for b in $(BINS); do \
		[ -x $(BIN_DIR)/$$b ] || { echo "error: $(BIN_DIR)/$$b is missing; run 'make build' first" >&2; exit 1; }; \
	done
	install -d $(DESTDIR)$(BINDIR) $(DESTDIR)$(LIBDIR) $(DESTDIR)$(SYSTEMD_USER_DIR)
	install -m 0755 $(BIN_DIR)/sandpit $(BIN_DIR)/sandpitd $(DESTDIR)$(BINDIR)/
	ln -sf sandpit $(DESTDIR)$(BINDIR)/$(GIT_REMOTE_LINK)
	install -m 0755 $(BIN_DIR)/sandpit-vmm $(BIN_DIR)/sandpit-init $(DESTDIR)$(LIBDIR)/
	sed 's|/usr/bin/sandpitd|$(BINDIR)/sandpitd|' packaging/systemd/sandpitd.service \
		> $(DESTDIR)$(SYSTEMD_USER_DIR)/sandpitd.service
	chmod 0644 $(DESTDIR)$(SYSTEMD_USER_DIR)/sandpitd.service
	@echo "Installed. Start the daemon with: systemctl --user daemon-reload && systemctl --user enable --now sandpitd"

## uninstall: remove the installed files.
uninstall:
	rm -f $(DESTDIR)$(BINDIR)/sandpit $(DESTDIR)$(BINDIR)/sandpitd $(DESTDIR)$(BINDIR)/$(GIT_REMOTE_LINK)
	rm -f $(DESTDIR)$(LIBDIR)/sandpit-vmm $(DESTDIR)$(LIBDIR)/sandpit-init
	rm -f $(DESTDIR)$(SYSTEMD_USER_DIR)/sandpitd.service
	-rmdir $(DESTDIR)$(LIBDIR) 2>/dev/null

## clean: remove the build output.
clean:
	rm -rf $(BIN_DIR) dist
