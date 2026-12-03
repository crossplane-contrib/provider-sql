# ====================================================================================
# Setup Project
PROJECT_NAME := provider-sql
PROJECT_REPO := github.com/crossplane-contrib/$(PROJECT_NAME)

PLATFORMS ?= linux_amd64 linux_arm64
-include build/makelib/common.mk

# ====================================================================================
# Setup Output

-include build/makelib/output.mk

# ====================================================================================
# Setup Go

# Set a sane default so that the nprocs calculation below is less noisy on the initial
# loading of this file
NPROCS ?= 1

# each of our test suites starts a kube-apiserver and running many test suites in
# parallel can lead to high CPU utilization. by default we reduce the parallelism
# to half the number of CPU cores.
GO_TEST_PARALLEL := $(shell echo $$(( $(NPROCS) / 2 )))

GOLANGCILINT_VERSION ?= 2.10.1
GO_STATIC_PACKAGES = $(GO_PROJECT)/cmd/provider
GO_LDFLAGS += -X $(GO_PROJECT)/pkg/version.Version=$(VERSION)
GO_SUBDIRS += generate cmd pkg apis
GO111MODULE = on
-include build/makelib/golang.mk

# ====================================================================================
# Setup Kubernetes tools
KIND_NODE_IMAGE_TAG ?= v1.36.4
KIND_VERSION ?= v0.33.0
KUBECTL_VERSION ?= v1.36.4
CROSSPLANE_CLI_VERSION ?= v2.3.3
-include build/makelib/k8s_tools.mk

# ====================================================================================
# Setup Images

IMAGES = provider-sql
-include build/makelib/imagelight.mk

# ====================================================================================
# Setup XPKG

XPKG_REG_ORGS ?= xpkg.upbound.io/crossplane-contrib
# NOTE(hasheddan): skip promoting on xpkg.upbound.io as channel tags are
# inferred.
XPKG_REG_ORGS_NO_PROMOTE ?= xpkg.upbound.io/crossplane-contrib
XPKGS = provider-sql
-include build/makelib/xpkg.mk
-include build/makelib/local.xpkg.mk

# NOTE(hasheddan): we force image building to happen prior to xpkg build so that
# we ensure image is present in daemon.
xpkg.build.provider-sql: do.build.images

# ====================================================================================
# Targets

# run `make help` to see the targets and options

# We want submodules to be set up the first time `make` is run.
# We manage the build/ folder and its Makefiles as a submodule.
# The first time `make` is run, the includes of build/*.mk files will
# all fail, and this target will be run. The next time, the default as defined
# by the includes will be run instead.
fallthrough: submodules
	@echo Initial setup complete. Running make again . . .
	@make

crds.clean:
	@$(INFO) cleaning generated CRDs
	@find package/crds -name *.yaml -exec sed -i.sed -e '1,2d' {} \; || $(FAIL)
	@find package/crds -name *.yaml.sed -delete || $(FAIL)
	@$(OK) cleaned generated CRDs

generate: crds.clean

# integration tests
e2e.run: test-integration

CROSSPLANE_HELM_CHANNEL ?= stable
CROSSPLANE_HELM_CHART_VERSION ?=
POSTGRES_VERSION ?= 18
MARIADB_VERSION ?= 12
MSSQL_VERSION ?= 2022-CU24-ubuntu-22.04
# ENGINE selects the integration test suite: all, mysql, postgresql or mssql.
ENGINE ?= all
# skipcleanup=true keeps the kind cluster and provider after the run; the next run reuses them.
skipcleanup ?= false

# Run integration tests.
test-integration: $(KIND) $(KUBECTL) $(CROSSPLANE_CLI) $(HELM)
	@$(INFO) running integration tests using kind $(KIND_VERSION)
	@KIND_NODE_IMAGE_TAG=${KIND_NODE_IMAGE_TAG} \
	  KIND_VERSION=${KIND_VERSION} \
	  KIND_CLUSTER_NAME=${KIND_CLUSTER_NAME} \
	  CROSSPLANE_HELM_CHANNEL=${CROSSPLANE_HELM_CHANNEL} \
	  CROSSPLANE_HELM_CHART_VERSION=${CROSSPLANE_HELM_CHART_VERSION} \
	  POSTGRES_VERSION=${POSTGRES_VERSION} \
	  MARIADB_VERSION=${MARIADB_VERSION} \
	  MSSQL_VERSION=${MSSQL_VERSION} \
	  ENGINE=${ENGINE} \
	  skipcleanup=${skipcleanup} \
	  $(ROOT_DIR)/cluster/local/integration_tests.sh || $(FAIL)
	@$(OK) integration tests passed

# Update the submodules, such as the common build scripts.
submodules:
	@git submodule sync
	@git submodule update --init --recursive

# NOTE(hasheddan): the build submodule currently overrides XDG_CACHE_HOME in
# order to force the Helm 3 to use the .work/helm directory. This causes Go on
# Linux machines to use that directory as the build cache as well. We should
# adjust this behavior in the build submodule because it is also causing Linux
# users to duplicate their build cache, but for now we just make it easier to
# identify its location in CI so that we cache between builds.
go.cachedir:
	@go env GOCACHE

go.mod.cachedir:
	@go env GOMODCACHE

# NOTE(hasheddan): we must ensure up is installed in tool cache prior to build
# as including the k8s_tools machinery prior to the xpkg machinery sets CROSSPLANE_CLI to
# point to tool cache.
build.init: $(CROSSPLANE_CLI)

# This is for running out-of-cluster locally, and is for convenience. Running
# this make target will print out the command which was used. For more control,
# try running the binary directly with different arguments.
run: go.build
	@$(INFO) Running Crossplane locally out-of-cluster . . .
	@# To see other arguments that can be provided, run the command with --help instead
	$(GO_OUT_DIR)/provider --debug

dev: $(KIND) $(KUBECTL)
	@$(INFO) Creating kind cluster
	@$(KIND) create cluster --name=$(PROJECT_NAME)-dev
	@$(KUBECTL) cluster-info --context kind-$(PROJECT_NAME)-dev
	@$(INFO) Installing Crossplane CRDs
	@$(KUBECTL) apply --server-side -k https://github.com/crossplane/crossplane//cluster?ref=master
	@$(INFO) Installing Provider SQL CRDs
	@$(KUBECTL) apply -R -f package/crds
	@$(INFO) Starting Provider SQL controllers
	@$(GO) run cmd/provider/main.go --debug

dev-clean: $(KIND) $(KUBECTL)
	@$(INFO) Deleting kind cluster
	@$(KIND) delete cluster --name=$(PROJECT_NAME)-dev

.PHONY: submodules fallthrough test-integration run crds.clean dev dev-clean go.mod.cachedir go.cachedir

# ====================================================================================
# Special Targets

define CROSSPLANE_MAKE_HELP
Crossplane Targets:
    submodules            Update the submodules, such as the common build scripts.
    run                   Run crossplane locally, out-of-cluster. Useful for development.

endef
# The reason CROSSPLANE_MAKE_HELP is used instead of CROSSPLANE_HELP is because the crossplane
# binary will try to use CROSSPLANE_HELP if it is set, and this is for something different.
export CROSSPLANE_MAKE_HELP

crossplane.help:
	@echo "$$CROSSPLANE_MAKE_HELP"

help-special: crossplane.help

.PHONY: crossplane.help help-special

# ====================================================================================
# Package Extensions (README, SBOM)

EXTENSIONS_DIR := $(ROOT_DIR)/extensions
SYFT_VERSION ?= 1.48.0
SYFT := $(TOOLS_HOST_DIR)/syft-$(SYFT_VERSION)
UP_VERSION ?= v0.49.1
UP_CHANNEL ?= stable
UP := $(TOOLS_HOST_DIR)/up-$(UP_VERSION)

$(SYFT):
	@$(INFO) installing syft $(SYFT_VERSION)
	@mkdir -p $(TOOLS_HOST_DIR)
	@curl -sSfL https://raw.githubusercontent.com/anchore/syft/main/install.sh | sh -s -- -b $(TOOLS_HOST_DIR) v$(SYFT_VERSION) || $(FAIL)
	@mv $(TOOLS_HOST_DIR)/syft $(SYFT)
	@$(OK) installing syft $(SYFT_VERSION)

$(UP):
	@$(INFO) installing up $(UP_VERSION)
	@mkdir -p $(TOOLS_HOST_DIR)
	@curl -fsSLo $(UP) https://cli.upbound.io/$(UP_CHANNEL)/$(UP_VERSION)/bin/$(SAFEHOST_PLATFORM)/up || $(FAIL)
	@chmod +x $(UP)
	@$(OK) installing up $(UP_VERSION)

sbom: $(SYFT)
	@$(INFO) Generating SPDX SBOM
	@mkdir -p $(EXTENSIONS_DIR)/sbom
	@$(SYFT) scan dir:. --source-name $(PROJECT_NAME) --source-version $(VERSION) -o spdx-json=$(EXTENSIONS_DIR)/sbom/sbom.spdx.json
	@$(OK) SBOM generated at $(EXTENSIONS_DIR)/sbom/sbom.spdx.json

xpkg.extensions: sbom
	@$(INFO) Preparing package extensions
	@mkdir -p $(EXTENSIONS_DIR)/icons
	@mkdir -p $(EXTENSIONS_DIR)/readme
	@cp $(ROOT_DIR)/icon.svg $(EXTENSIONS_DIR)/icons/icon.svg
	@cp $(ROOT_DIR)/README.md $(EXTENSIONS_DIR)/readme/readme.md
	@$(OK) Package extensions prepared at $(EXTENSIONS_DIR)

xpkg.append: xpkg.extensions $(UP)
	@$(INFO) Appending extensions to $(XPKG_REG_ORGS)/$(PROJECT_NAME):$(VERSION)
	@$(UP) alpha xpkg append --extensions-root=$(EXTENSIONS_DIR) $(XPKG_REG_ORGS)/$(PROJECT_NAME):$(VERSION) || $(FAIL)
	@$(OK) Appended extensions to $(XPKG_REG_ORGS)/$(PROJECT_NAME):$(VERSION)

.PHONY: sbom xpkg.extensions xpkg.append
