# go-speckit Makefile
# Build, cross-compile, test, lint, and byte-parity checks for the Go port of
# the spec-kit `specify` CLI.

# ------------------------------------------------------------------------------
# Configuration
# ------------------------------------------------------------------------------

BINARY_NAME   := specify
MAIN_PACKAGE  := ./cmd/specify
BUILD_DIR     := bin

# Go build flags for reproducible, stripped binaries
LDFLAGS       := -s -w
GOFLAGS       := -trimpath

# Reference Python tool (byte-parity oracle) — see `make parity-oracle`.
PYTHON_SRC    ?= $(HOME)/Dev/Python/spec-kit.git
UVENV         ?= /tmp/uvenv

# ------------------------------------------------------------------------------
# Derived values
# ------------------------------------------------------------------------------

NATIVE_OS   := $(shell uname -s | tr A-Z a-z)
NATIVE_ARCH := $(shell uname -m | sed -e 's/x86_64/amd64/' -e 's/aarch64/arm64/')
GIT_COMMIT  := $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
GIT_DIRTY   := $(shell git diff --quiet 2>/dev/null && echo clean || echo dirty)

# ------------------------------------------------------------------------------
# Helpers
# ------------------------------------------------------------------------------

# Print a message in bold
define echo
	@echo "\033[1m>> $(1)\033[0m"
endef

# ------------------------------------------------------------------------------
# Default target
# ------------------------------------------------------------------------------

.PHONY: help
help: ## Show this help message
	@grep -E '^[a-zA-Z0-9_-]+:.*?## .*$$' $(MAKEFILE_LIST) | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-22s\033[0m %s\n", $$1, $$2}'

# ------------------------------------------------------------------------------
# Build targets
# ------------------------------------------------------------------------------

.PHONY: all build-all
all: build-linux-amd64 build-linux-arm64 build-windows-amd64 build-darwin-amd64 build-darwin-arm64 ## Build all cross-compiled binaries
build-all: all ## Alias for 'all'

# NOTE: Windows builds and runs, but the interactive arrow-key selector falls
# back to a numbered line-input prompt (raw-mode console input is Unix-only).

.PHONY: build
build: ## Build native binary for current OS/arch (bin/specify)
	$(call echo,"Building native binary: $(NATIVE_OS)-$(NATIVE_ARCH)")
	@mkdir -p $(BUILD_DIR)
	go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BUILD_DIR)/$(BINARY_NAME) $(MAIN_PACKAGE)
	@echo "  -> $(BUILD_DIR)/$(BINARY_NAME)"

PREFIX ?= $(HOME)/.local
.PHONY: install
install: ## Install the specify binary into $(PREFIX)/bin (default ~/.local/bin)
	$(call echo,"Installing $(BINARY_NAME) to $(PREFIX)/bin")
	@mkdir -p $(PREFIX)/bin
	go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(PREFIX)/bin/$(BINARY_NAME) $(MAIN_PACKAGE)
	@echo "  -> $(PREFIX)/bin/$(BINARY_NAME)"

.PHONY: build-linux-amd64
build-linux-amd64: ## Build for linux/amd64
	$(call echo,"Building linux/amd64")
	@mkdir -p $(BUILD_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BUILD_DIR)/$(BINARY_NAME).linux-amd64.bin $(MAIN_PACKAGE)
	@echo "  -> $(BUILD_DIR)/$(BINARY_NAME).linux-amd64.bin"

.PHONY: build-linux-arm64
build-linux-arm64: ## Build for linux/arm64
	$(call echo,"Building linux/arm64")
	@mkdir -p $(BUILD_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BUILD_DIR)/$(BINARY_NAME).linux-arm64.bin $(MAIN_PACKAGE)
	@echo "  -> $(BUILD_DIR)/$(BINARY_NAME).linux-arm64.bin"

.PHONY: build-windows-amd64
build-windows-amd64: ## Build for windows/amd64
	$(call echo,"Building windows/amd64")
	@mkdir -p $(BUILD_DIR)
	CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BUILD_DIR)/$(BINARY_NAME).windows-amd64.exe $(MAIN_PACKAGE)
	@echo "  -> $(BUILD_DIR)/$(BINARY_NAME).windows-amd64.exe"

.PHONY: build-darwin-amd64
build-darwin-amd64: ## Build for darwin/amd64
	$(call echo,"Building darwin/amd64")
	@mkdir -p $(BUILD_DIR)
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BUILD_DIR)/$(BINARY_NAME).darwin-amd64.bin $(MAIN_PACKAGE)
	@echo "  -> $(BUILD_DIR)/$(BINARY_NAME).darwin-amd64.bin"

.PHONY: build-darwin-arm64
build-darwin-arm64: ## Build for darwin/arm64
	$(call echo,"Building darwin/arm64")
	@mkdir -p $(BUILD_DIR)
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build $(GOFLAGS) -ldflags "$(LDFLAGS)" -o $(BUILD_DIR)/$(BINARY_NAME).darwin-arm64.bin $(MAIN_PACKAGE)
	@echo "  -> $(BUILD_DIR)/$(BINARY_NAME).darwin-arm64.bin"

# ------------------------------------------------------------------------------
# Test targets
# ------------------------------------------------------------------------------

.PHONY: test
test: ## Run all unit tests
	$(call echo,"Running tests")
	go test -count=1 ./...

.PHONY: test-v
test-v: ## Run all unit tests (verbose)
	$(call echo,"Running tests (verbose)")
	go test -v -count=1 ./...

.PHONY: test-race
test-race: ## Run tests with the race detector
	$(call echo,"Running tests with race detector")
	go test -race -count=1 ./...

.PHONY: parity
parity: ## Run the byte-parity tests (Go output vs captured Python golden)
	$(call echo,"Running parity tests")
	go test -count=1 -run 'Parity' ./internal/integrations/... ./internal/cli/... ./internal/extensions/...

# ------------------------------------------------------------------------------
# Coverage
# ------------------------------------------------------------------------------

.PHONY: coverage
coverage: ## Generate an HTML test coverage report
	$(call echo,"Generating coverage report")
	@mkdir -p $(BUILD_DIR)
	go test -count=1 -coverprofile=$(BUILD_DIR)/coverage.out ./...
	go tool cover -html=$(BUILD_DIR)/coverage.out -o $(BUILD_DIR)/coverage.html
	@echo "  -> $(BUILD_DIR)/coverage.html"

.PHONY: coverage-summary
coverage-summary: ## Print total coverage summary
	$(call echo,"Coverage summary")
	@mkdir -p $(BUILD_DIR)
	go test -count=1 -coverprofile=$(BUILD_DIR)/coverage.out ./...
	go tool cover -func=$(BUILD_DIR)/coverage.out | tail -1

# ------------------------------------------------------------------------------
# Linting & formatting
# ------------------------------------------------------------------------------

.PHONY: fmt
fmt: ## Format all Go source files
	$(call echo,"Formatting code")
	@find . -name '*.go' -print0 | xargs -0 gofmt -w -s

.PHONY: fmt-check
fmt-check: ## Check if code is formatted
	$(call echo,"Checking code formatting")
	@UNFMT=$$(find . -name '*.go' -print0 | xargs -0 gofmt -l); \
	if [ -n "$$UNFMT" ]; then \
		echo "The following files need formatting:"; \
		echo "$$UNFMT"; \
		exit 1; \
	fi
	@echo "  All files are formatted."

.PHONY: vet
vet: ## Run go vet
	$(call echo,"Running go vet")
	go vet ./...

.PHONY: lint
lint: fmt-check vet ## Run all available linters (fmt-check + vet + optional tools)
	$(call echo,"Running linters")
	@if command -v golangci-lint >/dev/null 2>&1; then \
		echo "  -> golangci-lint"; \
		golangci-lint run ./...; \
	else \
		echo "  -> golangci-lint not installed (skip: https://golangci-lint.run/usage/install/)"; \
	fi
	@if command -v staticcheck >/dev/null 2>&1; then \
		echo "  -> staticcheck"; \
		staticcheck ./...; \
	else \
		echo "  -> staticcheck not installed (skip: go install honnef.co/go/tools/cmd/staticcheck@latest)"; \
	fi

# ------------------------------------------------------------------------------
# Quality checks
# ------------------------------------------------------------------------------

.PHONY: check
check: fmt-check vet test test-race ## Run the full quality check suite
	$(call echo,"Full quality check complete")

.PHONY: check-ci
check-ci: fmt-check vet test ## Run CI-friendly quality checks (no race — faster)
	$(call echo,"CI checks complete")

.PHONY: mod-verify
mod-verify: ## Verify modules and ensure go.mod/go.sum are tidy
	$(call echo,"Verifying modules")
	go mod verify
	go mod tidy
	@if [ -n "$$(git diff --name-only go.mod go.sum)" ]; then \
		echo "go.mod or go.sum changed after tidy — please commit changes"; \
		exit 1; \
	fi

.PHONY: mod-tidy
mod-tidy: ## Tidy module dependencies
	$(call echo,"Tidying modules")
	go mod tidy

# ------------------------------------------------------------------------------
# Parity oracle (reference Python tool)
# ------------------------------------------------------------------------------

.PHONY: parity-oracle
parity-oracle: ## Install the reference Python spec-kit into $(UVENV) for manual diffing
	$(call echo,"Installing reference Python spec-kit into $(UVENV)")
	@command -v uv >/dev/null 2>&1 || { echo "need uv (https://docs.astral.sh/uv/)" >&2; exit 1; }
	@test -d "$(PYTHON_SRC)" || { echo "missing Python source $(PYTHON_SRC) (set PYTHON_SRC=...)" >&2; exit 1; }
	uv venv --python 3.13 $(UVENV)
	uv pip install --python $(UVENV)/bin/python $(PYTHON_SRC)
	@echo "  -> reference tool: $(UVENV)/bin/specify"

# ------------------------------------------------------------------------------
# Development helpers
# ------------------------------------------------------------------------------

.PHONY: run
run: build ## Build and run the native binary (pass args with ARGS="...")
	$(BUILD_DIR)/$(BINARY_NAME) $(ARGS)

.PHONY: install-tools
install-tools: ## Install optional development tools (linters)
	$(call echo,"Installing development tools")
	go install honnef.co/go/tools/cmd/staticcheck@latest
	@echo "Install golangci-lint manually: https://golangci-lint.run/usage/install/"

# ------------------------------------------------------------------------------
# Clean
# ------------------------------------------------------------------------------

.PHONY: clean
clean: ## Remove build artifacts
	$(call echo,"Cleaning build artifacts")
	rm -rf $(BUILD_DIR)
	go clean -cache
