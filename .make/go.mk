# Copied from ghdrope/templates-ci@5ae9c78b59e91a754e1d4d5a0b4f2f436831602d by 'make update-go-mk'. Don't edit this copy.
# ==============================================================================
# go.mk: shared Makefile for the Go projects that use ghdrope/templates-ci
#
# Source: https://github.com/ghdrope/templates-ci/blob/main/make/go.mk
#
# DO NOT EDIT the copy of this file inside a project (.make/go.mk): it is
# replaced on every update. Change it in templates-ci, then run
# `make update-go-mk` in each project and commit the new copy. Anything
# specific to one project goes in that project's Makefile.
#
# `make update-go-mk` also updates the project's .golangci.yml from
# templates-ci make/golangci.yml.
#
# The project's Makefile sets its variables, then includes this file:
#
#   PROJECT_NAME  := my-project      # required: binary name, usually the repository name
#   MIN_COVERAGE  := 85.0            # minimum total unit test coverage (%)
#   COMPONENTS    := api worker      # multi-binary projects: builds cmd/<component>
#   BUILD_PATH    := ./cmd           # single-binary projects: package to build
#   HELM_CHART    := charts          # enables helm-lint and helm-template
#   include .make/go.mk
# ==============================================================================

# Use bash for all systems consistency.
# .SHELLFLAGS needs GNU Make 3.82+, and macOS ships 3.81, so recipes must not
# rely on it: every step that can fail checks its own exit code.
SHELL := /bin/bash
.SHELLFLAGS := -eu -o pipefail -c

.DEFAULT_GOAL := help

# Location of this file, used by update-go-mk
GO_MK_FILE := $(lastword $(MAKEFILE_LIST))

# ==== Project variables (set them in the project's Makefile) ====
ifndef PROJECT_NAME
$(error PROJECT_NAME is not set: define it in the Makefile before including go.mk)
endif

MIN_COVERAGE ?= 70.0
COMPONENTS ?=
BUILD_PATH ?= ./cmd
HELM_CHART ?=
# Space separated list of govulncheck IDs to ignore (e.g. GO-2026-0001)
GOVULN_ALLOWLIST ?=
# templates-ci branch, tag or commit that update-go-mk copies go.mk from
GO_MK_VERSION ?= main

# Build information injected into github.com/ghdrope/go-version.
# Set LDFLAGS empty in projects that don't use go-version.
VERSION ?= development
GIT_COMMIT ?= $(shell git rev-parse HEAD 2>/dev/null || echo unknown)
BUILD_DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS ?= \
	-X 'github.com/ghdrope/go-version.Version=$(VERSION)' \
	-X 'github.com/ghdrope/go-version.GitCommit=$(GIT_COMMIT)' \
	-X 'github.com/ghdrope/go-version.BuildDate=$(BUILD_DATE)'

# ==== Tools ====
# renovate: datasource=go depName=golang.org/x/vuln
GOVULNCHECK_VERSION ?= v1.10.0

# ==== Paths ====
ARTIFACTS_DIR := $(CURDIR)/.reports/pipelines
BIN_DIR := .bin
CACHE_DIR := $(CURDIR)/.cache
GOCACHE_DIR := go-build
GOVULNCHECK_ARTIFACT := govulncheck-report.json
SDLC_ARTIFACTS_DIR := SDLC
SECURITY_ARTIFACTS_DIR := security
UNIT_TEST_OUT_ARTIFACT := coverage.out
UNIT_TEST_XML_ARTIFACT := coverage.xml

COVERAGE_OUT := $(ARTIFACTS_DIR)/$(SDLC_ARTIFACTS_DIR)/$(PROJECT_NAME)-$(UNIT_TEST_OUT_ARTIFACT)
COVERAGE_XML := $(ARTIFACTS_DIR)/$(SDLC_ARTIFACTS_DIR)/$(PROJECT_NAME)-$(UNIT_TEST_XML_ARTIFACT)
GOVULNCHECK_REPORT := $(ARTIFACTS_DIR)/$(SECURITY_ARTIFACTS_DIR)/$(GOVULNCHECK_ARTIFACT)


# ==== Help ====
.PHONY: help
help: ## List available targets
	@echo "Available targets:"
	@awk -v helm="$(strip $(HELM_CHART))" 'BEGIN {FS = ":.*## "} /^[a-zA-Z0-9_-]+:.*## / { if (helm == "" && $$1 ~ /^helm-/) next; printf "  \033[36m%-22s\033[0m %s\n", $$1, $$2 }' $(MAKEFILE_LIST)


# ==== Clean ====
.PHONY: clean
clean: ## Complete clean (using all clean available targets)
	@echo "[TASK] Complete clean"
	$(MAKE) clean-build
	$(MAKE) clean-debug
	@echo "✅ Clean completed successfully"

.PHONY: clean-build
clean-build: ## Clean build artifacts, caches, and reports
	@echo "[TASK] Clean build artifacts and caches"
	@rm -rf .bin .cache .reports
	@go clean -testcache
	@echo "✅ Build clean completed successfully"

.PHONY: clean-debug
clean-debug: ## Clean debug/runtime artifacts
	@echo "[TASK] Clean debug artifacts"
	@rm -rf tmp/
	@find . -name '__debug_bin*' -exec rm -f {} + 2>/dev/null || true
	@echo "✅ Debug clean completed successfully"


# ==== Security ====
.PHONY: check-vulnerability
check-vulnerability: ## Run vulnerability check on project
	@echo "[TASK] Running vulnerability check"
	@mkdir -p "$(ARTIFACTS_DIR)/$(SECURITY_ARTIFACTS_DIR)"
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) -json ./... > "$(GOVULNCHECK_REPORT)"
	@# One line per vulnerability: ID, vulnerable module@version (first frame of the trace) and fixed version
	@command -v jq >/dev/null 2>&1 || { echo "❌ jq is not installed"; exit 1; }
	@FINDINGS=$$(jq -r 'select(.finding != null) | .finding | "\(.osv)|\(.trace[0].module)@\(.trace[0].version // "unknown")|\(if .fixed_version then "fixed in \(.fixed_version)" else "no fix available yet" end)"' \
		"$(GOVULNCHECK_REPORT)" | sort -u); \
	UNRESOLVED=""; \
	while IFS='|' read -r id module fixed; do \
		[ -n "$$id" ] || continue; \
		if echo " $(GOVULN_ALLOWLIST) " | grep -q " $$id "; then \
			echo "⚠️ Ignored allowlisted vulnerability: $$id in $$module"; \
		else \
			UNRESOLVED="$$UNRESOLVED  $$id  $$module  ->  $$fixed"$$'\n'; \
		fi; \
	done <<< "$$FINDINGS"; \
	if [ -n "$$UNRESOLVED" ]; then \
		echo "❌ Vulnerabilities found (details at https://pkg.go.dev/vuln/<ID>):"; \
		printf '%s' "$$UNRESOLVED"; \
		exit 1; \
	fi; \
	echo "✅ No known vulnerabilities found"


# ==== Quality ====
.PHONY: format-check
format-check: ## Check code formatting
	@echo "[TASK] Checking code formatting"
	@UNFORMATTED=$$(gofmt -l .); \
	if [ -n "$$UNFORMATTED" ]; then \
		echo "❌ Formatting issues found:"; \
		echo "$$UNFORMATTED"; \
		exit 1; \
	fi; \
	echo "✅ Code formatting is correct"

.PHONY: lint
lint: ## Run golangci-lint
	@command -v golangci-lint >/dev/null 2>&1 || { echo "❌ golangci-lint is not installed"; exit 1; }
	@echo "[TASK] Running golangci-lint"
	@if golangci-lint run ./...; then \
		echo "✅ Lint passed successfully"; \
	else \
		echo "❌ Lint failed"; \
		exit 1; \
	fi


# ==== Helm (only when HELM_CHART is set) ====
ifneq ($(strip $(HELM_CHART)),)
.PHONY: helm-lint
helm-lint: ## Run helm lint for charts
	@echo "[TASK] Running helm lint"
	@command -v helm >/dev/null 2>&1 || { echo "❌ Helm is not installed"; exit 1; }
	@helm lint "$(HELM_CHART)"
	@echo "✅ Helm lint completed successfully"

.PHONY: helm-template
helm-template: ## Render helm templates to validate YAML
	@echo "[TASK] Rendering helm templates"
	@command -v helm >/dev/null 2>&1 || { echo "❌ Helm is not installed"; exit 1; }
	@helm template $(PROJECT_NAME) "$(HELM_CHART)" > /dev/null
	@echo "✅ Helm templates render successfully"
endif


# ==== Build ====
# go_build builds package $(1) into $(BIN_DIR)/$(2)
define go_build
	@mkdir -p "$(CACHE_DIR)/$(GOCACHE_DIR)" "$(BIN_DIR)"
	@export GOCACHE="$(CACHE_DIR)/$(GOCACHE_DIR)" && \
	go mod download && \
	echo "🔨 Building $(2)" && \
	go build -ldflags "$(strip $(LDFLAGS))" -o "$(BIN_DIR)/$(2)" "$(1)"
	@echo "✅ Build completed successfully"
endef

.PHONY: build build-all
build: ## Build the binary (with COMPONENTS: make build COMPONENT=<name>)
build-all: ## Build every binary of the project

ifeq ($(strip $(COMPONENTS)),)

build:
	@echo "[TASK] Building"
	$(call go_build,$(BUILD_PATH),$(PROJECT_NAME))

build-all: build

else

COMPONENT ?=

.PHONY: $(addprefix build-,$(COMPONENTS))
build:
	@if [ -z "$(COMPONENT)" ]; then \
		echo "❌ COMPONENT is not set. Usage: make build COMPONENT=<name>, one of: $(COMPONENTS)"; \
		exit 1; \
	fi
	@if ! echo " $(COMPONENTS) " | grep -q " $(COMPONENT) "; then \
		echo "❌ Unknown COMPONENT '$(COMPONENT)', expected one of: $(COMPONENTS)"; \
		exit 1; \
	fi
	@echo "[TASK] Building $(COMPONENT)"
	$(call go_build,./cmd/$(COMPONENT),$(PROJECT_NAME)-$(COMPONENT))

build-all: $(addprefix build-,$(COMPONENTS))

$(addprefix build-,$(COMPONENTS)): build-%:
	$(MAKE) build COMPONENT=$*

endif


# ==== Tests ====
# cmd/, hack/ and test helpers have no tests and would only lower the total coverage
.PHONY: test-unit
test-unit: ## Run unit tests with coverage enforcement
	@echo "[TASK] Running unit tests"
	@mkdir -p "$(ARTIFACTS_DIR)/$(SDLC_ARTIFACTS_DIR)"
	@PACKAGES=$$(go list ./... | grep -vE '/(cmd|hack|tests|testhelper)(/|$$)') || { echo "❌ No packages to test"; exit 1; }; \
	echo "$$PACKAGES"; \
	go test -v -coverprofile="$(COVERAGE_OUT)" $$PACKAGES || { echo "❌ Unit tests failed"; exit 1; }; \
	COVERAGE_ACTUAL=$$(go tool cover -func="$(COVERAGE_OUT)" | awk '/^total:/ {print substr($$3, 1, length($$3)-1)}'); \
	if awk "BEGIN {exit !($$COVERAGE_ACTUAL >= $(MIN_COVERAGE))}"; then \
		echo "📊 Total Coverage $$COVERAGE_ACTUAL% >= Minimum Coverage $(MIN_COVERAGE)%"; \
	else \
		echo "❌ Total Coverage $$COVERAGE_ACTUAL% < Minimum Coverage $(MIN_COVERAGE)%"; \
		exit 1; \
	fi; \
	if command -v gocover-cobertura >/dev/null 2>&1; then \
		gocover-cobertura < "$(COVERAGE_OUT)" > "$(COVERAGE_XML)" || { echo "❌ Cobertura report failed"; exit 1; }; \
		echo "📝 Cobertura report generated: '$(COVERAGE_XML)'"; \
	else \
		echo "⚠️ gocover-cobertura not found, skipping Cobertura report"; \
	fi
	@echo "✅ Unit tests completed successfully"


# ==== go.mk ====
# update-go-mk copies go.mk and golangci.yml from templates-ci at
# GO_MK_VERSION, resolved to a commit that is written on the first line of
# each copy, so the project records which version it uses.
GO_MK_REPO := ghdrope/templates-ci
GOLANGCI_FILE := .golangci.yml

.PHONY: update-go-mk
update-go-mk: ## Update .make/go.mk and .golangci.yml from templates-ci main (or GO_MK_VERSION=<ref>)
	@echo "[TASK] Updating $(GO_MK_FILE) and $(GOLANGCI_FILE) from $(GO_MK_REPO)@$(GO_MK_VERSION)"
	@SHA=$$(curl -fsSL -H "Accept: application/vnd.github.sha" "https://api.github.com/repos/$(GO_MK_REPO)/commits/$(GO_MK_VERSION)") \
		|| { echo "❌ Could not resolve $(GO_MK_REPO)@$(GO_MK_VERSION)"; exit 1; }; \
	BASE="https://raw.githubusercontent.com/$(GO_MK_REPO)/$$SHA/make"; \
	STAMP="# Copied from $(GO_MK_REPO)@$$SHA by 'make update-go-mk'. Don't edit this copy."; \
	{ echo "$$STAMP"; curl -fsSL "$$BASE/go.mk"; } > "$(GO_MK_FILE).tmp" \
		&& { echo "$$STAMP"; curl -fsSL "$$BASE/golangci.yml"; } > "$(GOLANGCI_FILE).tmp" \
		|| { rm -f "$(GO_MK_FILE).tmp" "$(GOLANGCI_FILE).tmp"; echo "❌ Could not download the files at $$SHA"; exit 1; }; \
	mv "$(GO_MK_FILE).tmp" "$(GO_MK_FILE)"; \
	mv "$(GOLANGCI_FILE).tmp" "$(GOLANGCI_FILE)"; \
	echo "✅ Updated to $(GO_MK_REPO)@$$SHA. Review the diff and commit both files"
