# Makefile Targets Reference

This document lists all Make targets provided by `Makefile`.

## Build and test targets

| Target | Description |
|---|---|
| `make build` | Compiles `build/rhaf-portal-operator` and `build/rhaf-portal-cli`. |
| `make run` | Runs the operator locally using current kubeconfig context. |
| `make test` | Executes unit and integration tests and runs `go vet`. |
| `make test-e2e-offline` | Tests Helm rendering and MCP response handling without a cluster. |
| `make test-e2e` | Runs the [selected E2E profile](../guides/operator-e2e.md) against an explicit cluster context. |
| `make test-e2e-minikube` | Runs the [Minikube suite](../guides/operator-e2e.md#minikube) with its installed Traefik controller. Set `E2E_CLEANUP=false` to retain resources. |
| `make test-e2e-openshift-local` | Prepares registry access and runs the [full OpenShift Local suite](../guides/operator-e2e.md#openshift-local). |
| `make test-e2e-openshift` | Runs against an explicit [OpenShift context](../guides/operator-e2e.md#remote-openshift). Cleanup defaults to `true`. |
| `make test-e2e-kind` | Creates a [disposable kind cluster](../guides/operator-e2e.md#run-the-full-suite-on-kind), runs the full suite and cleans up. Defaults to Podman. |
| `make test-e2e-kind-setup` | Creates an isolated kind cluster for repeated runs. |
| `make test-e2e-kind-run` | Runs the selected profile on that cluster. Builds and loads the operator by default. |
| `make test-e2e-kind-cleanup` | Deletes the test cluster and its dedicated kubeconfig. |
| `make fmt` / `make goimport` | Formats Go source files using `goimports`. |
| `make fmt-check` | Verifies that all Go source files are formatted. Fails if formatting is needed. |
| `make lint` | Runs `golangci-lint` with rules defined in `.golangci.yml`. |
| `make lint-fix` | Runs `golangci-lint` and applies automatic fixes where possible. |
| `make vuln` | Checks code and dependencies for known vulnerabilities using `govulncheck`. |
| `make check` | Runs both `lint` and `vuln`. |

## Code generation targets

| Target | Description |
|---|---|
| `make generate` | Generates DeepCopy implementations for API types using `controller-gen`. |
| `make manifests` | Generates CRDs and RBAC manifests from Kubebuilder markers and updates Helm chart CRDs. |

## Container and cluster development targets

| Target | Description |
|---|---|
| `make image-local` | Builds a single-architecture container image in the local Podman or Docker store. |
| `make image-minikube` | Builds the container image directly in Minikube's container runtime. |
| `make image-openshift` | Builds and pushes the operator image to the OpenShift integrated registry. |
| `make image-openshift-core` | Builds and pushes the Core image from `CORE_DIR` to the OpenShift registry. |
| `make dev-minikube` | Builds the image in Minikube, deploys the Helm chart, and restarts the Deployment. |
| `make dev-openshift-local` | Builds/pushes image to OpenShift Local, deploys the Helm chart, and restarts the Deployment. |
| `make deploy-openshift-local` | Deploys an existing image (`OPENSHIFT_HELM_IMAGE`) to OpenShift Local without rebuilding. |

## Release and packaging targets

| Target | Description |
|---|---|
| `make build-image` | Builds and optionally pushes a single-architecture release image with arch suffix. |
| `make build-image-manifest` | Combines single-arch images into a multi-arch manifest list on Quay.io. |
| `make release-archive` | Packages a release archive (.tar.gz) for a given `VERSION` and `PLATFORM`. |

## Key Makefile variables

| Variable | Default | Description |
|---|---|---|
| `CONTAINER_TOOL` | `podman` | Container engine command (`podman` or `docker`). |
| `HELM_NAMESPACE` | `rhaf-system` | Target namespace for operator deployment. |
| `HELM_IMAGE` | `quay.io/rhaf-ai/rhaf-portal-operator:dev` | Operator image reference used for Helm deployment. |
| `VERSION` | `0.1.0-dev` | Build version identifier. |
| `CORE_DIR` | `../rhaf-portal-core` | Path to local `rhaf-portal-core` repository checkout. |
