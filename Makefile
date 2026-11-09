PREFIX ?= $(shell pwd)

NAME := crusoe-cloud-controller-manager
PKG := github.com/crusoecloud/crusoe-cloud-controller-manager/cmd/$(NAME)
BUILDDIR := ${PREFIX}/dist
GOARCH = amd64
OS := linux

# Retain the existing linker-flag interface for callers of make cross.
GO_LDFLAGS = -ldflags "-X 'github.com/crusoecloud/crusoe-cloud-controller-manager/internal/ccm.version=$$CRUSOE_CLOUD_CONTROLLER_MANAGER_VERSION' -X 'github.com/crusoecloud/crusoe-cloud-controller-manager/internal/ccm.name=$$CRUSOE_CLOUD_CONTROLLER_MANAGER_NAME'"

.PHONY: run dev ci build-deps precommit test test-ci lint lint-ci build cross build-linux install help

run:
	mise run run

dev: ## Runs a build-deps, test, lint
	mise run dev

ci: ## Runs test, build-deps, lint
	mise run check

build-deps: ## Install build dependencies
	mise install

precommit: ## Runs formatters checked by the linter
	mise run go:mod-tidy
	mise run go:lint

test: ## Runs the go tests
	mise run go:test:race

test-ci: ## Runs the go tests with CI reports
	mise run go:mod-tidy:check
	mise run go:test:cover
	mise run go:test:race

lint: ## Verifies golangci-lint passes
	mise run go:lint:check

lint-ci: ## Verifies golangci-lint passes and outputs in CI-friendly format
	mise run go:lint:check

build: ## Builds the executable and places it in the build dir
	mise exec -- go build -o "$(or $(BUILDDIR),dist)/$(or $(NAME),crusoe-cloud-controller-manager)" "$(or $(PKG),./cmd/crusoe-cloud-controller-manager)"

# Clear shared linker defaults before applying each target's existing flags.
cross: ## Builds the Linux amd64 executable with the existing linker flags
	mise exec -- env CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GO_BUILD_DIR="$(or $(BUILDDIR),dist)" \
		mise run --skip-tools go:build -- -ldflags= $(GO_LDFLAGS) \
		-o "$(or $(BUILDDIR),dist)/$(or $(NAME),crusoe-cloud-controller-manager)" "$(or $(PKG),./cmd/crusoe-cloud-controller-manager)"

build-linux: ## Builds the Linux executable in bin
	mise exec -- env CGO_ENABLED=0 GOOS=linux GOARCH="$(or $(GOARCH),amd64)" GO_BUILD_DIR=bin \
		mise run --skip-tools go:build -- -ldflags= $(LDFLAGS_LINUX) \
		-o "./bin/$(or $(NAME),crusoe-cloud-controller-manager)" ./cmd/crusoe-cloud-controller-manager/

install: ## Builds and installs the executable on PATH
	mise exec -- go install "$(or $(PKG),./cmd/crusoe-cloud-controller-manager)"

help:
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | sort | awk 'BEGIN {FS = ":.*?## "}; {printf "\033[36m%-30s\033[0m %s\n", $$1, $$2}'
