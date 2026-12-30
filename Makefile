.DEFAULT_GOAL := build

GO ?= go
LOCALBIN ?= $(CURDIR)/bin
LINTER_VERSION ?= v2.14.0
GOVULNCHECK_VERSION ?= v1.8.0
GOIMPORTS_VERSION ?= v0.50.0
CONTROLLER_TOOLS_VERSION ?= v0.19.0
LINTER := $(LOCALBIN)/golangci-lint-$(LINTER_VERSION)
GOVULNCHECK := $(LOCALBIN)/govulncheck-$(GOVULNCHECK_VERSION)
GOIMPORT := $(LOCALBIN)/goimports-$(GOIMPORTS_VERSION)
CONTROLLER_GEN := $(LOCALBIN)/controller-gen-$(CONTROLLER_TOOLS_VERSION)
HELM ?= helm
HELM_CHART ?= charts/rhaf-portal-operator
HELM_RELEASE ?= rhaf-portal-operator
HELM_NAMESPACE ?= rhaf-system
HELM_IMAGE ?= quay.io/rhaf-ai/rhaf-portal-operator:dev
HELM_IMAGE_PULL_POLICY ?= IfNotPresent
LINT_GOGC ?= 20
LINT_DEADLINE ?= 10m

VERSION ?= 0.1.0-dev
PLATFORM ?= $(shell $(GO) env GOOS)-$(shell $(GO) env GOARCH)
CONTAINER_TOOL ?= podman
CONTAINER_REGISTRY ?= quay.io
CONTAINER_GROUP ?= rhaf-ai
IMAGE_TAG ?= $(CONTAINER_REGISTRY)/$(CONTAINER_GROUP)/rhaf-portal-operator:$(VERSION)
PUSH ?= false
OPENSHIFT_REGISTRY ?=
OPENSHIFT_INTERNAL_REGISTRY ?= image-registry.openshift-image-registry.svc:5000
OPENSHIFT_IMAGE_TAG ?= dev
OPENSHIFT_TLS_VERIFY ?= auto
OPENSHIFT_PLATFORM ?=
# Earlier versions deployed HELM_IMAGE on OpenShift. deploy-openshift-local keeps a command-line HELM_IMAGE working.
ifeq ($(origin HELM_IMAGE),command line)
OPENSHIFT_HELM_IMAGE ?= $(HELM_IMAGE)
endif
OPENSHIFT_HELM_IMAGE ?= $(OPENSHIFT_BUILT_IMAGE)
CORE_DIR ?= ../rhaf-portal-core
KUBECTL ?= kubectl
OC ?= oc
# dev-openshift-local always deploys the image that image-openshift pushes.
OPENSHIFT_BUILT_IMAGE = $(OPENSHIFT_INTERNAL_REGISTRY)/$(HELM_NAMESPACE)/rhaf-portal-operator:$(OPENSHIFT_IMAGE_TAG)

# The development targets deploy the operator with debug logs. Set HELM_LOG_LEVEL=info to turn them off.
HELM_LOG_LEVEL ?= debug

# helm_deploy installs or upgrades the chart. Arguments: image, pull policy.
helm_deploy = $(HELM) upgrade --install $(HELM_RELEASE) $(HELM_CHART) --namespace $(HELM_NAMESPACE) --create-namespace \
	--set image='$(1)' --set imagePullPolicy=$(2) --set logLevel=$(HELM_LOG_LEVEL)
# A rebuilt image with the same tag does not change the Deployment. Restart it so the pod uses the new image.
# Argument: kubectl or oc.
restart_operator = $(1) rollout restart deployment --namespace $(HELM_NAMESPACE) \
	-l app.kubernetes.io/name=rhaf-portal-operator,app.kubernetes.io/instance=$(HELM_RELEASE)
openshift_push = CONTAINER_TOOL='$(CONTAINER_TOOL)' OPENSHIFT_NAMESPACE='$(HELM_NAMESPACE)' OPENSHIFT_REGISTRY='$(OPENSHIFT_REGISTRY)' \
	OPENSHIFT_IMAGE_TAG='$(OPENSHIFT_IMAGE_TAG)' OPENSHIFT_TLS_VERIFY='$(OPENSHIFT_TLS_VERIFY)' OPENSHIFT_PLATFORM='$(OPENSHIFT_PLATFORM)' \
	IMAGE_NAME='$(1)' BUILD_CONTEXT='$(2)' CONTAINERFILE='$(2)/Containerfile' ./scripts/push-image-openshift.sh

.PHONY: build run test fmt goimport fmt-check lint lint-fix vuln check generate manifests helm-lint image-local image-minikube image-openshift image-openshift-core dev-minikube dev-openshift-local deploy-openshift-local check-openshift-image clean build-image build-image-manifest test-image-manifest release-archive

build:
	mkdir -p build
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags='-s -w' -o build/rhaf-portal-operator ./cmd/rhaf-portal-operator
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags='-s -w' -o build/rhaf-portal-cli ./cmd/rhaf-portal-cli

run:
	$(GO) run ./cmd/rhaf-portal-operator

test:
	$(GO) test ./...
	$(GO) vet ./...

E2E_CLEANUP ?= true
E2E_BUILD_OPERATOR_IMAGE ?= true
RHAF_PORTAL_TESTS_DIR ?=
E2E_LIVE_TARGETS := test-e2e test-e2e-minikube test-e2e-openshift-local test-e2e-openshift test-e2e-kind test-e2e-kind-setup test-e2e-kind-run
.PHONY: $(E2E_LIVE_TARGETS) test-e2e-offline
$(E2E_LIVE_TARGETS): export E2E_CLEANUP := $(E2E_CLEANUP)
$(E2E_LIVE_TARGETS): export E2E_BUILD_OPERATOR_IMAGE := $(E2E_BUILD_OPERATOR_IMAGE)
$(E2E_LIVE_TARGETS): export RHAF_PORTAL_TESTS_DIR := $(RHAF_PORTAL_TESTS_DIR)
$(E2E_LIVE_TARGETS): export CONTAINER_TOOL := $(CONTAINER_TOOL)
$(E2E_LIVE_TARGETS): validate-e2e-cleanup

.PHONY: validate-e2e-cleanup
validate-e2e-cleanup:
	@case "$$E2E_CLEANUP" in true|false) ;; *) echo "E2E_CLEANUP must be true or false" >&2; exit 1 ;; esac

test-e2e-offline:
	$(GO) test -tags=e2e -count=1 -run '^TestOffline' ./tests/e2e

define run_e2e
	case "$$RHAF_PORTAL_TESTS_DIR" in ""|/*) ;; *) export RHAF_PORTAL_TESTS_DIR="$$PWD/$$RHAF_PORTAL_TESTS_DIR" ;; esac; \
	export INTERNAL_TEST_Q_MCP="$${INTERNAL_TEST_Q_MCP:-$$(openssl rand -hex 32)}"; \
	$(GO) test -tags=e2e -count=1 -timeout=30m -run '^TestOperator$$' -v ./tests/e2e
endef

test-e2e:
	@$(run_e2e)

test-e2e-minikube test-e2e-openshift: export E2E_PROFILE ?= full
test-e2e-minikube test-e2e-openshift: export E2E_MODE ?= fresh

test-e2e-minikube: export E2E_CONTEXT ?= $(or $(E2E_MINIKUBE_PROFILE),minikube)
test-e2e-minikube: export E2E_INGRESS_CLASS ?= traefik
test-e2e-minikube: export E2E_INGRESS_SERVICE ?= $(if $(E2E_INGRESS_IP),,kube-system/traefik)
test-e2e-minikube: export E2E_OPERATOR_IMAGE ?= localhost/rhaf-portal-operator:$(shell git rev-parse --short HEAD)
test-e2e-minikube:
	@if test "$$E2E_MODE" = fresh && test "$$E2E_BUILD_OPERATOR_IMAGE" = true; then \
		minikube -p "$${E2E_MINIKUBE_PROFILE:-$$E2E_CONTEXT}" image build -t "$$E2E_OPERATOR_IMAGE" -f Containerfile .; \
	fi
	@$(run_e2e)

test-e2e-openshift-local:
	@./scripts/e2e-crc.sh

# Reuse the image published by image-openshift unless a candidate is supplied.
test-e2e-openshift: export E2E_OPERATOR_IMAGE ?= $(OPENSHIFT_BUILT_IMAGE)
test-e2e-openshift: export OPENSHIFT_INTERNAL_REGISTRY := $(OPENSHIFT_INTERNAL_REGISTRY)
test-e2e-openshift: export E2E_INGRESS_SERVICE ?= $(if $(E2E_INGRESS_IP),,openshift-ingress/router-default)
test-e2e-openshift:
	@test -n "$$E2E_CONTEXT" || { echo "Set E2E_CONTEXT to the OpenShift test context" >&2; exit 1; }
	@if test "$$E2E_MODE" = fresh && test "$$E2E_PROFILE" = full && test -z "$$E2E_PORTAL_CORE_IMAGE" && \
		{ test -z "$$E2E_TLS_CERT_FILE" || test -n "$$E2E_CA_FILE$$E2E_INGRESS_TRUST_SOURCE$$E2E_INGRESS_TLS_SECRET"; }; then \
		echo "Set E2E_PORTAL_CORE_IMAGE for the test Core image" >&2; exit 1; \
	fi
	@$(run_e2e)

# Keep kind settings local to these targets. Separate invocations share only
# the dedicated kubeconfig, never the caller's current cluster context.
E2E_KIND_NAME ?= operator-e2e
E2E_KIND_NODE ?= kindest/node:v1.36.4@sha256:099e049362a1526b2db71494e1947aae99bd16290d7c895f2b7ea312e3cbfaed
E2E_KIND_TARGETS := test-e2e-kind test-e2e-kind-setup test-e2e-kind-run test-e2e-kind-cleanup
.PHONY: $(E2E_KIND_TARGETS)
$(E2E_KIND_TARGETS): export PATH := $(LOCALBIN):$(PATH)
$(E2E_KIND_TARGETS): export KIND_EXPERIMENTAL_PROVIDER := $(CONTAINER_TOOL)
$(E2E_KIND_TARGETS): override export KUBECONFIG := $(LOCALBIN)/kind-$(CONTAINER_TOOL)-$(E2E_KIND_NAME).kubeconfig
$(E2E_KIND_TARGETS): override export E2E_CONTEXT := kind-$(E2E_KIND_NAME)
$(E2E_KIND_TARGETS): override export E2E_MODE := fresh
$(E2E_KIND_TARGETS): export E2E_PROFILE ?= full
$(E2E_KIND_TARGETS): export E2E_INGRESS_CLASS ?= traefik
$(E2E_KIND_TARGETS): export E2E_INGRESS_SERVICE ?= traefik/traefik
$(E2E_KIND_TARGETS): export E2E_OPERATOR_IMAGE ?= localhost/rhaf-portal-operator:$(shell git rev-parse --short HEAD)
$(E2E_KIND_TARGETS): override export E2E_PORTAL_CORE_IMAGE :=

test-e2e-kind: test-e2e-kind-setup
	@if test "$$E2E_CLEANUP" = true; then \
		trap '$(MAKE) test-e2e-kind-cleanup || exit 1' EXIT; \
	fi; $(MAKE) test-e2e-kind-run

test-e2e-kind-setup:
	@mkdir -p "$(LOCALBIN)"
	@test ! -e "$$KUBECONFIG" || { echo "Use test-e2e-kind-run or test-e2e-kind-cleanup for $$E2E_CONTEXT." >&2; exit 1; }
	kind create cluster --name "$(E2E_KIND_NAME)" --kubeconfig "$$KUBECONFIG" --image "$(E2E_KIND_NODE)" --wait 120s

test-e2e-kind-run:
	@test -s "$$KUBECONFIG" || { echo "Run make test-e2e-kind-setup first." >&2; exit 1; }
	@set -e; if test "$$E2E_BUILD_OPERATOR_IMAGE" = true; then \
		$(MAKE) image-local HELM_IMAGE="$$E2E_OPERATOR_IMAGE"; \
		archive=$$(mktemp); trap 'rm -f "$$archive"' EXIT; \
		$(CONTAINER_TOOL) save -o "$$archive" "$$E2E_OPERATOR_IMAGE"; \
		kind load image-archive --name "$(E2E_KIND_NAME)" "$$archive"; \
	fi
	@if test "$$E2E_PROFILE" = full; then \
		$(HELM) upgrade --install traefik traefik --repo https://traefik.github.io/charts \
		--kube-context "$$E2E_CONTEXT" --version 43.3.1 --namespace traefik --create-namespace \
		--set service.spec.type=ClusterIP --set versionOverride=v3.8.3 \
		--set image.digest=sha256:1b619d8d1a5b81c0669c88bb131d09e8fbf578f5105e6d4bc516121ef7db0a09 \
		--wait --timeout 5m; \
	fi
	@$(run_e2e)

test-e2e-kind-cleanup:
	@if test -s "$$KUBECONFIG"; then \
		kind delete cluster --name "$(E2E_KIND_NAME)" --kubeconfig "$$KUBECONFIG" && rm -f "$$KUBECONFIG"; \
	fi

fmt goimport: $(GOIMPORT)
	$(GOIMPORT) -w .

fmt-check: $(GOIMPORT)
	@files=$$($(GOIMPORT) -l .) && test -z "$$files" || { echo 'Run make fmt to format Go files.' >&2; exit 1; }

lint: $(LINTER)
	GOGC=$(LINT_GOGC) $(LINTER) run --config .golangci.yml --timeout $(LINT_DEADLINE)

lint-fix: $(LINTER)
	GOGC=$(LINT_GOGC) $(LINTER) run --config .golangci.yml --timeout $(LINT_DEADLINE) --fix

vuln: $(GOVULNCHECK)
	$(GOVULNCHECK) ./...

check: lint vuln

# generate creates DeepCopy implementations for the API types.
generate: $(CONTROLLER_GEN) $(GOIMPORT)
	$(CONTROLLER_GEN) object:headerFile="" paths="./api/..."
	$(GOIMPORT) -w ./api

# manifests generates CRDs and RBAC manifests from Kubebuilder markers.
manifests: $(CONTROLLER_GEN)
	$(CONTROLLER_GEN) crd paths="./api/..." output:crd:artifacts:config=config/crd/bases
	$(CONTROLLER_GEN) rbac:roleName=manager-role paths="./controllers/..." output:rbac:artifacts:config=config/rbac
	# Helm installs files in crds/ verbatim. Add its label only to the chart copies.
	for crd in config/crd/bases/*.yaml; do \
		awk '{print} /^  labels:$$/ {print "    app.kubernetes.io/managed-by: Helm"}' "$$crd" > "$(HELM_CHART)/crds/$${crd##*/}" || exit 1; \
	done

helm-lint:
	$(HELM) lint $(HELM_CHART)

# image-local builds a single-architecture image in the local Podman or Docker store.
image-local:
	$(CONTAINER_TOOL) build -f Containerfile -t $(HELM_IMAGE) .

# image-minikube builds the image inside the Minikube container runtime.
image-minikube:
	minikube image build -t $(HELM_IMAGE) -f Containerfile .

# image-openshift builds the image and pushes it to the OpenShift integrated registry.
image-openshift:
	$(call openshift_push,rhaf-portal-operator,.)

# image-openshift-core builds the Core image from CORE_DIR and pushes it to the OpenShift integrated registry.
image-openshift-core:
	$(call openshift_push,rhaf-portal-core,$(CORE_DIR))

dev-minikube: image-minikube
	$(call helm_deploy,$(HELM_IMAGE),$(HELM_IMAGE_PULL_POLICY))
	$(call restart_operator,$(KUBECTL))

# Fail before the build if the caller asks for an image that this target does not build.
dev-openshift-local: check-openshift-image image-openshift
	$(call helm_deploy,$(OPENSHIFT_BUILT_IMAGE),Always)
	$(call restart_operator,$(OC))

check-openshift-image:
	@if [ '$(origin HELM_IMAGE)' = 'command line' ] || [ '$(origin OPENSHIFT_HELM_IMAGE)' != 'file' ]; then \
		echo 'dev-openshift-local deploys the image that it builds: $(OPENSHIFT_BUILT_IMAGE).' >&2; \
		echo 'To deploy another image, use make deploy-openshift-local OPENSHIFT_HELM_IMAGE=<image>.' >&2; \
		exit 1; \
	fi

# deploy-openshift-local deploys the chart without a build. Use it for images that are already in a registry.
deploy-openshift-local:
	$(call helm_deploy,$(OPENSHIFT_HELM_IMAGE),Always)
	$(call restart_operator,$(OC))

$(LINTER):
	mkdir -p $(LOCALBIN)
	GOBIN=$(LOCALBIN) $(GO) install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(LINTER_VERSION)
	mv $(LOCALBIN)/golangci-lint $@

$(GOVULNCHECK):
	mkdir -p $(LOCALBIN)
	GOBIN=$(LOCALBIN) $(GO) install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)
	mv $(LOCALBIN)/govulncheck $@

$(GOIMPORT):
	mkdir -p $(LOCALBIN)
	GOBIN=$(LOCALBIN) $(GO) install golang.org/x/tools/cmd/goimports@$(GOIMPORTS_VERSION)
	mv $(LOCALBIN)/goimports $@

$(CONTROLLER_GEN):
	mkdir -p $(LOCALBIN)
	GOBIN=$(LOCALBIN) $(GO) install sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_TOOLS_VERSION)
	mv $(LOCALBIN)/controller-gen $@

# Native builds use the same architecture suffixes as the published manifest.
build-image:
	CONTAINER_TOOL='$(CONTAINER_TOOL)' IMAGE_TAG='$(IMAGE_TAG)' PUSH='$(PUSH)' ./scripts/build-image.sh

build-image-manifest:
	CONTAINER_TOOL='$(CONTAINER_TOOL)' IMAGE_TAG='$(IMAGE_TAG)' ./scripts/build-image-manifest.sh

test-image-manifest:
	./scripts/test-build-image-manifest.sh

release-archive:
	GO='$(GO)' VERSION='$(VERSION)' PLATFORM='$(PLATFORM)' ./scripts/release-archive.sh

clean:
	rm -rf build dist
