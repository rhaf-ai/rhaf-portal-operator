# Run operator end-to-end tests

Run from the repository root with Make and the Go version in `go.mod`.
The [Go E2E suite](../../tests/e2e) uses Kubernetes SIGs e2e-framework.
Tests run serially because there is an order of installation and startup, being: rhaf-operator, RHAFPortalCore CR (launch rhaf-portal-core), RHAFMCPServer CR (register the mcp server as a forward in rhaf-portal-core).

## Check changes without a cluster

```sh
make test
make helm-lint test-e2e-offline
```

The second command requires Helm. It renders the chart, checks the CRD
scopes and a logging override, and tests the MCP response parser. Leave
`RHAF_CORE_INTEGRATION_URL` and `RHAF_MCP_INTEGRATION_ADDRESS` unset to
keep the optional external integration test off.

## Required tools

To run the full test suite it requires Helm, kubectl, kind, oc and openssl
One of kubernetes clusters: kind, minkube, OpenShift, OpenShift Local (CRC).
There are makefile targets for each cluster.

## Run a test profile

Fresh installation requires permission to install cluster RBAC, admission policies and CRDs. See the
[installation requirements](install-rhaf-portal-core.md).

| Profile | Coverage and prerequisites |
| --- | --- |
| `smoke` | Helm installs the operator, checks CRDs, verify running operator and Helm values, Lease renewal and invalid CR parameters. |
| `core` | On top of smoke, add RHAFPortalCore CR, wanaku and rhaf configmaps, PVC, Services, endpoints, Ingresses, mounted settings and a configuration rollout. |
| `full` | On top of core, Adds three MCP servers, cross-namespace registration, HTTPS tool calls, the progressive search limit and finalizer cleanup.  |

## Run the full suite on kind

```sh
make test-e2e-kind
```
This target creates a disposable kind cluster, builds and loads the operator
image, installs Traefik ingress controller, runs the full suite and deletes the cluster
after the run. It uses a separate kubeconfig under `bin/` and leaves your current context unchanged.

To run the full profile with a published Quay operator image, use:

```sh
make test-e2e-kind E2E_PROFILE=full E2E_BUILD_OPERATOR_IMAGE=false \
  E2E_OPERATOR_IMAGE=quay.io/rhaf-ai/rhaf-portal-operator:latest
```

To reuse the cluster across edits, run the steps separately.

```sh
make test-e2e-kind-setup
make test-e2e-kind-run
make test-e2e-kind-run E2E_PROFILE=smoke
make test-e2e-kind-cleanup
```

By default, each run rebuilds and loads the operator image. Only the full profile
installs Traefik. Use the same cluster name and container tool for all
steps.

| Variable | Default | Purpose |
| --- | --- | --- |
| `CONTAINER_TOOL` | `podman` | Selects the image builder and kind provider. Use `make test-e2e-kind CONTAINER_TOOL=docker` for Docker. |
| `E2E_KIND_NAME` | `operator-e2e` | Sets the cluster name and derives the context `kind-operator-e2e`. |
| `E2E_PROFILE` | `full` | Selects `full`, `core` or `smoke`. |
| `E2E_OPERATOR_IMAGE` | `localhost/rhaf-portal-operator:<short Git SHA>` | Tags the locally built operator. |
| `E2E_BUILD_OPERATOR_IMAGE` | `true` | Builds the operator for kind and Minikube. Set to `false` to pull the supplied operator image. |
| `E2E_INGRESS_SERVICE` | `traefik/traefik` | Selects the ingress controller Service for loopback port forwarding. |

## Use Minikube or OpenShift

The Minikube and OpenShift makefile targets default to `E2E_PROFILE=full` and `E2E_MODE=fresh`.
Use `E2E_PROFILE=smoke` or `E2E_PROFILE=core` with those targets for a smaller run.

### Minikube

```sh
make test-e2e-minikube
make test-e2e-minikube E2E_PROFILE=core E2E_CLEANUP=false
```

By default, fresh mode builds the operator inside the selected Minikube profile.
The default profile and context are `minikube`. Set `E2E_MINIKUBE_PROFILE`
for a named profile and `E2E_CONTEXT` if its context differs. The target
reuses the installed Traefik controller and forwards HTTPS through
`kube-system/traefik`. For another installed controller, set
`E2E_INGRESS_CLASS` and `E2E_INGRESS_SERVICE` together. The full profile
uses the Service's cluster IP to build the default ingress DNS suffix.

To run the full profile with a published Quay operator image, use:

```sh
make test-e2e-minikube E2E_PROFILE=full E2E_BUILD_OPERATOR_IMAGE=false \
  E2E_OPERATOR_IMAGE=quay.io/rhaf-ai/rhaf-portal-operator:latest
```

### OpenShift Local

Start OpenShift Local and run the full profile from the repository root.

```sh
make test-e2e-openshift-local E2E_OPERATOR_IMAGE=quay.io/rhaf-ai/rhaf-portal-operator:latest
```

It uses the router CA for registry access and publishes the Core image
with the public test CA to CRC's registry. With `E2E_OPERATOR_IMAGE` unset,
`make test-e2e-openshift-local` also builds and stages a local operator image. The Core
base image and fixtures use pinned Quay digests by default.

Run the smoke profile on OpenShift Local using the existing
`rhaf-system/rhaf-portal-operator:dev` image stream tag. Leave
`E2E_OPERATOR_IMAGE` unset to use this default.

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

### Remote OpenShift

Log in to the registry that will receive the test Core image. Set
`E2E_CONTEXT` and `E2E_PORTAL_CORE_IMAGE` for the target cluster, then run
the full profile with the published Quay operator image.

```sh
make test-e2e-openshift E2E_PROFILE=full \
  E2E_CONTEXT="${E2E_CONTEXT:?Set the test context}" \
  E2E_OPERATOR_IMAGE=quay.io/rhaf-ai/rhaf-portal-operator:latest \
  E2E_PORTAL_CORE_IMAGE="${E2E_PORTAL_CORE_IMAGE:?Set a writable Core image reference}"
```

The OpenShift target uses `openshift-ingress/router-default` and the
cluster's apps domain. For a full run with a generated certificate or a
private CA, log in to the registry and set `E2E_PORTAL_CORE_IMAGE` to a
writable image reference with a test tag. The suite publishes a Core image
with the public CA at that reference.
If the registry uses separate push and pull addresses, set
`E2E_PORTAL_CORE_PULL_IMAGE` to the reference that Core can pull. On OpenShift Local,
use `E2E_INGRESS_SERVICE=openshift-ingress/router-internal-default` if that
is the router Service in the `openshift-ingress` namespace.

### Ingress certificates

A full run that creates Core generates a short-lived CA and a server
certificate for the test hostnames. The suite sets the certificate on its
Core and fixture ingresses and uses the CA for HTTPS verification.

To supply a certificate, set `E2E_TLS_CERT_FILE` to an absolute PEM file path.
Set `E2E_TLS_KEY_FILE` to the matching private key path, or include the key in
the same PEM file. Use a certificate that covers the per-run hostnames under
`E2E_INGRESS_DOMAIN`. The suite can use a self-signed certificate or a root
included in the PEM as trust material. You can also specify a private CA
with `E2E_CA_FILE` or `E2E_INGRESS_TRUST_SOURCE`. When the suite uses
an existing Core, it uses that Core's configured ingress certificate.

### Cluster overrides

- Set `E2E_INGRESS_SERVICE` to another `namespace/service` or set
  `E2E_INGRESS_IP` to use a reachable controller address.
- Set `E2E_INGRESS_DOMAIN` to the DNS suffix for the test hostnames. The
  suffix must resolve to the ingress from Core and match any supplied
  certificate. Minikube uses `<ingress-service-cluster-IP>.nip.io` by default,
  or `<node-IP>.nip.io` when you supply an ingress IP in place of a Service.
- For a private ingress certificate, set `E2E_INGRESS_TRUST_SOURCE` to an
  existing `namespace/configmap/name` or `namespace/secret/name`. The full
  suite reads the public `ca.crt` from the Kubernetes API. For a Secret,
  it uses `tls.crt` if `ca.crt` is absent. The suite stores the certificates
  in a temporary trust file. Set `E2E_CA_FILE` to an absolute CA bundle path
  to override the source. The ingress certificate must chain to the
  imported trust material and cover the ingress hostnames.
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
references. Set `RHAF_PORTAL_TESTS_DIR` to the root of a local
`rhaf-portal-tests` checkout. You can set it in the environment or pass it to
Make. If the variable is empty, the suite downloads the GitHub `main` branch.
It runs the fixtures' `deploy-minikube` or `deploy-openshift` targets for
`qmcp`, `qmcp-secured` and `camel`.

Make generates a disposable token unless `INTERNAL_TEST_Q_MCP` is set.
Use only synthetic data. The suite supplies the token through Kubernetes
Secrets. For a new Core with a private ingress CA, the suite adds the public
CA to a derivative of the pinned Core image. Cleanup removes the TLS Secrets.
The test removes its temporary files on exit.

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
