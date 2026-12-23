# Run operator end-to-end tests

Run from the repository root with Make and the Go version in `go.mod`.
The [Go E2E suite](../../tests/e2e) uses Kubernetes SIGs e2e-framework.
Tests run serially because the operator and active Core are cluster singletons.

## Check changes without a cluster

```sh
make test
make helm-lint test-e2e-offline
```

The second command requires Helm. It renders the chart, checks the CRD
scopes and a logging override, and tests the MCP response parser. Leave
`RHAF_CORE_INTEGRATION_URL` and `RHAF_MCP_INTEGRATION_ADDRESS` unset to
keep the optional external integration test off.

## Select a live profile

Use a dedicated **test** cluster. Supply an explicit kubeconfig context.
Install Helm, kubectl and OpenSSL. Fresh installation requires permission
to install cluster RBAC, admission policies and CRDs. See the
[installation requirements](install-rhaf-portal-core.md).

| Profile | Coverage and prerequisites |
| --- | --- |
| `smoke` | Installs the candidate, checks both CRDs, the running manager, Helm values, Lease renewal and invalid CR rejection. |
| `core` | Adds missing configuration and Secret recovery, PVC, Services, endpoints, Ingresses, mounted settings and a configuration rollout. Requires dynamic storage and Pod exec and port-forward permissions. |
| `full` | Adds two Quarkus servers, Camel Jolokia, cross-namespace registration, HTTPS tool calls, the progressive search limit and finalizer cleanup. Requires tar, Bash, Docker or Podman, and an ingress controller. |

The [workflow](../../.github/workflows/e2e.yml) runs only cluster-free checks on
pull requests and manual dispatch. Run live profiles locally. The default
wait per condition is five minutes. Set `E2E_TIMEOUT` to change it.
The test process has a 30-minute limit.

## Run the full suite on kind

Install kind on your PATH or in the repository's `bin/` directory.
Start Podman and run this command from the repository root.

```sh
make test-e2e-kind
```

This target creates a disposable cluster, builds and loads the operator
image, installs private Traefik, runs the full suite and deletes the cluster
after the run, including on test failure. It uses a separate kubeconfig
under `bin/` and leaves your current context unchanged.

To reuse the cluster across edits, run the steps separately.

```sh
make test-e2e-kind-setup
make test-e2e-kind-run
make test-e2e-kind-run E2E_PROFILE=smoke
make test-e2e-kind-cleanup
```

Each run rebuilds and loads the operator image. Only the full profile
installs Traefik. Use the same cluster name and container tool for all
steps. Setup requires an unused cluster name.

| Variable | Default | Purpose |
| --- | --- | --- |
| `CONTAINER_TOOL` | `podman` | Selects the image builder and kind provider. Use `make test-e2e-kind CONTAINER_TOOL=docker` for Docker. |
| `E2E_KIND_NAME` | `operator-e2e` | Sets the cluster name and derives the context `kind-operator-e2e`. |
| `E2E_PROFILE` | `full` | Selects `full`, `core` or `smoke`. |
| `RHAF_OPERATOR_IMAGE` | `localhost/rhaf-portal-operator:<short Git SHA>` | Tags the locally built operator. |
| `E2E_INGRESS_SERVICE` | `traefik/traefik` | Selects the ingress controller Service for loopback port forwarding. |

The full suite reads the first rule host from `rhaf-core-mcp` and, when
enabled, `rhaf-core-management` in the operator namespace. Each first rule
needs a concrete DNS name. The Go HTTP client verifies TLS for both endpoints. New Cores
use per-run names under `.example.test` for the CR and certificate. The
suite enables unauthenticated management ingress for new Cores only on
the private kind setup.

## Use Minikube, CRC or remote OpenShift

Both targets use a running cluster and default to `E2E_PROFILE=full` and
`E2E_MODE=fresh`. Use `E2E_PROFILE=smoke` or `E2E_PROFILE=core` for a smaller run.

### Minikube

```sh
make test-e2e-minikube
make test-e2e-minikube E2E_PROFILE=core E2E_CLEANUP=false
```

Fresh mode builds the operator inside the selected Minikube profile.
The default profile and context are `minikube`. Set `E2E_MINIKUBE_PROFILE`
for a named profile and `E2E_CONTEXT` if its context differs. The target
uses the installed nginx class and forwards HTTPS through
`ingress-nginx/ingress-nginx-controller`.

### CRC and remote OpenShift

Run the smoke profile on CRC using the existing
`rhaf-system/rhaf-portal-operator:dev` image stream tag. Leave
`RHAF_OPERATOR_IMAGE` unset to use this default.

```sh
make test-e2e-openshift E2E_CONTEXT=crc-admin E2E_PROFILE=smoke
```

This tests the published image. To test local changes, first verify that
`oc whoami --show-context` selects the intended cluster and run
`make image-openshift` to build and publish the candidate. Use the same
`HELM_NAMESPACE` and `OPENSHIFT_IMAGE_TAG` for both Make targets.

For a fresh install with an integrated registry tag, the suite uses
`oc tag` to copy the tag into the temporary project. The operator service
account can then pull the image without a role change in the source
project. Cleanup removes the temporary project and its tag.

For a remote cluster, supply the context, an operator image the test
project can pull, and a writable Core repository. Set these shell
variables to your own values before running the full profile.

```sh
make test-e2e-openshift E2E_CONTEXT="${E2E_CONTEXT:?Set the test context}" \
  RHAF_OPERATOR_IMAGE="${RHAF_OPERATOR_IMAGE:?Set a pullable operator image}" \
  E2E_IMAGE_REPOSITORY="${E2E_IMAGE_REPOSITORY:?Set a writable Core repository}"
```

For a new Core in full mode, log in to a writable test registry. The suite
pushes a uniquely tagged Core image to `E2E_IMAGE_REPOSITORY`. Supply the
repository without a tag and expire the test tags separately. The default
ingress Service is `openshift-ingress/router-default`.

### Cluster overrides

- Set `E2E_INGRESS_SERVICE` to another `namespace/service` or set
  `E2E_INGRESS_IP` to use a reachable controller address.
- Set `RHAF_STORAGE_CLASS` or `E2E_INGRESS_CLASS` to override the defaults.
  Set `E2E_HELM_VALUES` to an absolute, non-secret values file for custom
  resource requests and limits. The suite overrides the image, pull policy,
  log level, format and service account.

## Verify an existing release

```sh
E2E_CONTEXT=crc-admin E2E_MODE=existing E2E_NAMESPACE=rhaf-system \
  E2E_PROFILE=smoke make test-e2e
```

Set `E2E_RELEASE` if the Helm release name differs from `rhaf-portal-operator`.
Smoke verifies the installed release and uses a server-side dry run for
admission. Core and full create a temporary Core if none exists and the
namespace is clean. For an active Core they preserve its configuration,
compare mounted files with its rendered ConfigMap and omit the rollout.
Full creates temporary MCP declarations and a fixture namespace.

An active Core must already trust the authenticated fixture and have a
matching binding. Supply an unused forward name in `E2E_AUTH_FORWARD`, its
binding ID in `E2E_AUTH_BINDING` and its Quarkus HTTPS MCP URL in
`E2E_AUTH_URL`. Keep credentials out of URLs. Supply `E2E_CA_FILE` as an
absolute path if either Ingress uses a private CA. Missing
authenticated coverage fails full mode.

## Test data and cleanup

`E2E_CLEANUP=true` is the default for live runs, including failed runs.
To inspect resources after a run, pass `E2E_CLEANUP=false`. The suite
still collects failure diagnostics and closes local port forwards. It
skips MCP finalization and teardown, including the PVC retention check.
Test Secrets, workloads and any test installation remain in the cluster.
Use disposable credentials and remove retained resources manually in the
order below before another fresh run. The test log identifies the run
and namespaces.

For `make test-e2e-kind`, this also keeps the cluster and kubeconfig.
Run `make test-e2e-kind-cleanup` when you finish inspecting the cluster.
Minikube and OpenShift clusters are never deleted by these targets.

The suite pins the Core and fixture images by digest. Override them with
`RHAF_CORE_IMAGE`, `RHAF_FIXTURE_IMAGE` and `RHAF_CAMEL_IMAGE` using digest
references. It downloads a checksum-verified fixture chart archive and
renders the charts with Helm. The Go client creates the Services and
Deployments after adding the authenticated fixture's Secret references.

Make generates a disposable token unless `INTERNAL_TEST_Q_MCP` is set.
Use only synthetic data. The Go client creates temporary Kubernetes
Secrets. Token values and TLS private keys stay out of chart values,
manifests on disk and CI artifacts. For full mode with a new Core, the
suite builds a derivative of the pinned Core image with the public test
CA. The Go test process removes its temporary files on exit.

Fresh mode refuses an existing installation. It creates a new namespace
and removes its release and test CRDs after the tests. Existing mode
preserves the release and CRDs. Cleanup deletes MCP declarations before
Core, verifies PVC retention and removes the test PVC. If a finalizer
blocks cleanup, inspect the reported namespace and conditions. Restore
Core connectivity before retrying deletion. Do not remove finalizers
manually.

## How to add a new test

Each live test step is an e2e-framework assessment. The assessments share
one `suite` instance, so a step can use resources that earlier steps found.

### Write a method on the suite

For example, add this method to [core_test.go](../../tests/e2e/core_test.go)
to verify that the operator wired `E2E_MARKER` to the expected ConfigMap
key in the Pod specification. The existing `checkMounted` method separately
checks the value inside the running container.

```go
func (s *suite) verifyMarkerSource(t *testing.T) {
    t.Helper()
    if s.borrowed {
        t.Skip("an existing Core uses its own configuration")
    }
    for _, env := range s.pod.Spec.Containers[0].Env {
        if env.Name != "E2E_MARKER" {
            continue
        }
        if env.ValueFrom == nil || env.ValueFrom.ConfigMapKeyRef == nil {
            t.Fatal("E2E_MARKER must come from a ConfigMap")
        }
        ref := env.ValueFrom.ConfigMapKeyRef
        if ref.Name != s.id || ref.Key != "marker" {
            t.Fatalf("E2E_MARKER references %s/%s, want %s/marker", ref.Name, ref.Key, s.id)
        }
        return
    }
    t.Fatal("E2E_MARKER is missing from the Core Pod")
}
```

### Register the assessment in TestOperator

In [suite_test.go](../../tests/e2e/suite_test.go), insert the new `add`
call immediately after `s.workload`. That step finds the ready Pod and
stores it in `s.pod`. The surrounding condition includes the assessment
in the `core` and `full` profiles.

```go
if profile != "smoke" {
    add("Portal Core inputs and recovery", s.configure)
    add("Portal Core workload and networking", s.workload)
    add("Verify the marker ConfigMap reference", s.verifyMarkerSource)
    add("Mounted configuration and rollout", s.rollout)
}
```

### Run the new assessment

Run the smallest profile that includes the new step on a disposable cluster.

```sh
make test-e2e-kind E2E_PROFILE=core
```

Look for `Verify_the_marker_ConfigMap_reference` in the verbose Go test
output. If an earlier assessment fails, the suite stops before this step.
