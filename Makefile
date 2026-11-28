# Makefile for Sandpit.
#
# Common targets:
#   make build       build the four binaries into bin/
#   make test        run the unit tests with the race detector
#   make test-short  run the unit tests that need no network
#   make fuzz        run each fuzz target for FUZZTIME
#   make e2e         run the end-to-end tests (needs runsc)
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

# All binaries are static: CGO_ENABLED=0. sandpit-init runs as PID 1 in the
# guest, so it must not need a dynamic loader.
export CGO_ENABLED := 0

BINS := sandpit sandpitd sandpit-vmm sandpit-init
BIN_DIR := bin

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

.PHONY: all build check-static test test-short fuzz e2e generate docs lint fmt \
	vet install uninstall completions clean help

all: lint build test

help:
	@sed -n 's/^## //p' $(firstword $(MAKEFILE_LIST))

## build: build all binaries into bin/.
build:
	@mkdir -p $(BIN_DIR)
	$(GO) build $(GOFLAGS_BUILD) -o $(BIN_DIR)/ $(addprefix ./cmd/,$(BINS))
	@$(MAKE) --no-print-directory check-static

## check-static: make sure that sandpit-init has no cgo and no dynamic loader.
check-static:
	@$(GO) version -m $(BIN_DIR)/sandpit-init | grep -q 'CGO_ENABLED=0' || \
		{ echo "error: $(BIN_DIR)/sandpit-init is not a static (CGO_ENABLED=0) build" >&2; exit 1; }
	@if command -v readelf >/dev/null 2>&1 && readelf -l $(BIN_DIR)/sandpit-init | grep -q INTERP; then \
		echo "error: $(BIN_DIR)/sandpit-init asks for a dynamic loader" >&2; exit 1; fi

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

## install: install the binaries and the systemd user unit.
install:
	@for b in $(BINS); do \
		[ -x $(BIN_DIR)/$$b ] || { echo "error: $(BIN_DIR)/$$b is missing; run 'make build' first" >&2; exit 1; }; \
	done
	install -d $(DESTDIR)$(BINDIR) $(DESTDIR)$(LIBDIR) $(DESTDIR)$(SYSTEMD_USER_DIR)
	install -m 0755 $(BIN_DIR)/sandpit $(BIN_DIR)/sandpitd $(DESTDIR)$(BINDIR)/
	install -m 0755 $(BIN_DIR)/sandpit-vmm $(BIN_DIR)/sandpit-init $(DESTDIR)$(LIBDIR)/
	sed 's|/usr/bin/sandpitd|$(BINDIR)/sandpitd|' packaging/systemd/sandpitd.service \
		> $(DESTDIR)$(SYSTEMD_USER_DIR)/sandpitd.service
	chmod 0644 $(DESTDIR)$(SYSTEMD_USER_DIR)/sandpitd.service
	@echo "Installed. Start the daemon with: systemctl --user daemon-reload && systemctl --user enable --now sandpitd"

## uninstall: remove the installed files.
uninstall:
	rm -f $(DESTDIR)$(BINDIR)/sandpit $(DESTDIR)$(BINDIR)/sandpitd
	rm -f $(DESTDIR)$(LIBDIR)/sandpit-vmm $(DESTDIR)$(LIBDIR)/sandpit-init
	rm -f $(DESTDIR)$(SYSTEMD_USER_DIR)/sandpitd.service
	-rmdir $(DESTDIR)$(LIBDIR) 2>/dev/null

## clean: remove the build output.
clean:
	rm -rf $(BIN_DIR) dist
