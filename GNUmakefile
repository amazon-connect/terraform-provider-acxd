# Copyright Amazon.com, Inc. or its affiliates. All Rights Reserved.
# SPDX-License-Identifier: Apache-2.0

NAME    := terraform-provider-acxd
VERSION ?= 0.1.0-dev
# Where Terraform looks for locally-installed plugins (the filesystem mirror
# layout). `make install` puts the binary here so a plain `terraform init` finds
# it without a dev_overrides file.
HOSTNAME  := aws.dev
NAMESPACE := connect
TYPE      := acxd
OS_ARCH   := $(shell go env GOOS)_$(shell go env GOARCH)
PLUGIN_DIR := $(HOME)/.terraform.d/plugins/$(HOSTNAME)/$(NAMESPACE)/$(TYPE)/$(VERSION)/$(OS_ARCH)

default: build

.PHONY: build
build:
	go build -o $(NAME) .

.PHONY: install
install:
	mkdir -p $(PLUGIN_DIR)
	go build -o $(PLUGIN_DIR)/$(NAME)_v$(VERSION) .

# Unit tests only. Acceptance tests self-skip without TF_ACC, so this stays
# credential-free and safe to run anywhere.
.PHONY: test
test:
	go test ./... -timeout=300s

# Acceptance tests CREATE AND DELETE REAL RESOURCES in the workspace named by
# ACXD_WORKSPACE_ID. Never point this at a workspace serving traffic.
.PHONY: testacc
testacc:
	TF_ACC=1 go test ./... -v -timeout=120m

.PHONY: fmt
fmt:
	gofmt -s -w .

# Non-mutating counterpart of `fmt`, mirroring what CI enforces.
.PHONY: fmtcheck
fmtcheck:
	@unformatted="$$(find . -path './.*' -prune -o -name '*.go' -print | xargs gofmt -l -s)"; \
	if [ -n "$$unformatted" ]; then \
		echo "These files are not gofmt-clean; run 'make fmt':"; \
		echo "$$unformatted"; \
		exit 1; \
	fi

.PHONY: vet
vet:
	go vet ./...

# tfplugindocs is not vendored (it is not a build dependency), so fetch it on demand.
# docs/ IS generated — run this after any schema change and commit the result, or the
# Registry will render stale attribute lists. `templates/index.md.tmpl` holds the hand-written
# landing page and pulls the provider schema in via {{ .SchemaMarkdown }}, so regenerating
# never loses that prose (it did once, before the template existed).
#
# PINNED, not @latest: `make docscheck` fails CI on any diff against committed docs/, so an
# unrelated tfplugindocs release that changes one line of rendering would fail a PR that
# changed nothing. Bumping this is a deliberate commit that owns the re-render.
TFPLUGINDOCS_VERSION := v0.25.0

.PHONY: docs
docs:
	go run github.com/hashicorp/terraform-plugin-docs/cmd/tfplugindocs@$(TFPLUGINDOCS_VERSION) generate \
		--provider-name acxd

# Non-mutating counterpart of `docs`, mirroring what CI enforces. Catches the failure that
# `make docs` existing does not prevent: a schema or example change committed without the
# regenerated page, which shows up only as a wrong Registry page nobody on this side reads.
#
# Renders into a temp dir and diffs, rather than regenerating in place and asking git. Git
# would compare against the last COMMIT, so this target would fail on a legitimately
# regenerated-but-uncommitted docs/ — a false alarm locally, and one that trains you to
# ignore it. Comparing generator output to the tree answers the actual question.
# --rendered-website-dir is interpreted RELATIVE TO --provider-dir, so an absolute mktemp
# path renders nowhere useful; the scratch dir has to live inside the provider directory.
DOCSCHECK_DIR := .docscheck

.PHONY: docscheck
docscheck:
	@rm -rf $(DOCSCHECK_DIR)
	@go run github.com/hashicorp/terraform-plugin-docs/cmd/tfplugindocs@$(TFPLUGINDOCS_VERSION) generate \
		--provider-name acxd --rendered-website-dir $(DOCSCHECK_DIR) >/dev/null
	@if ! diff -ru docs $(DOCSCHECK_DIR); then \
		rm -rf $(DOCSCHECK_DIR); \
		echo "docs/ does not match the generator output — run 'make docs' and commit the result."; \
		exit 1; \
	fi
	@rm -rf $(DOCSCHECK_DIR)
	@echo "docs/ is up to date."

# Examples are rendered verbatim into docs/, so unformatted HCL ships to the Registry.
.PHONY: tffmt
tffmt:
	terraform fmt -recursive examples/

.PHONY: tffmtcheck
tffmtcheck:
	@if ! terraform fmt -check -recursive examples/; then \
		echo "The files above are not terraform-fmt-clean; run 'make tffmt'."; \
		exit 1; \
	fi

# REQUIRED: the `golangci-lint` job in .github/workflows/ci.yml fails the build on any
# finding, so this is the local mirror of a gate, not a suggestion. CI pins v2.12.2 —
# a much older v2 may not understand every key in .golangci.yml, and a much newer one
# may report findings CI does not yet enforce.
.PHONY: lint
lint:
	@command -v golangci-lint >/dev/null 2>&1 || { \
		echo "golangci-lint not installed; see https://golangci-lint.run/welcome/install/"; exit 1; }
	golangci-lint run ./...

.PHONY: clean
clean:
	rm -f $(NAME)
	rm -rf dist/ coverage.out coverage.html
