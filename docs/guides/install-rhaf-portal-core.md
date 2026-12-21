# Install and Configure RHAF Portal Core

This guide explains how to install RHAF Portal Operator and configure RHAF Portal
Core deployments.

## Installation requirements

- Kubernetes 1.30 or later, or OpenShift 4.22 or later.
- Helm 3.
- Cluster administrator permissions (to install CRDs, ClusterRoles, and admission policies).

Install only one operator per cluster. The operator and the Core workload run in
a dedicated release namespace (default `rhaf-system`). The Helm chart grants the
operator cluster-wide access to RHAF custom resources and limits workload
permissions to the release namespace.

## Install the operator with Helm

Install the operator from the Helm chart in `charts/rhaf-portal-operator`:

```bash
helm install rhaf-portal-operator charts/rhaf-portal-operator \
  --namespace rhaf-system --create-namespace \
  --set-string image=REGISTRY/REPOSITORY:TAG
```

> **Note**: This release supports fresh installations only. Before reinstalling,
> remove the previous operator release (including any custom-named Deployment)
> and prune its resources and RHAF CRDs.

## Supply configuration inputs

Configuration inputs are optional. Create the ConfigMaps and credential Secrets
in the operator's release namespace. This example uses `rhaf-system`. Each
reference selects a key. The keys can be in one ConfigMap or in separate ConfigMaps.

```yaml
apiVersion: v1
kind: ConfigMap
metadata:
  name: portal-inputs
  namespace: rhaf-system
data:
  rhaf.yaml: |
    search:
      max_results: 25
  wanaku.yaml: |
    bindings:
      - id: inventory-token
        forwardId: inventory
        origin: https://inventory.example.org:443
        mechanism:
          type: bearer
        secretRefs: ['env:INVENTORY_MCP_TOKEN']
        allowedPurposes: [discovery, invocation]
  catalog.json: |
    {"products":[{"id":"inventory","displayName":"Inventory"}]}
```

Replace the example upstream with your HTTPS MCP endpoint. Provision the
`inventory-credentials` Secret with a `token` key in the release namespace.
Use your normal Secret provisioning workflow. The binding's `env:` reference
must map to a required `secretKeyRef` in `spec.env`.

The operator renders separate `wanaku.yaml` and `rhaf.yaml` files in a
versioned, operator-owned ConfigMap. It mounts the files read-only and passes
them to Core at startup. When you select a catalog with `spec.productCatalog`,
the operator mounts it alongside `rhaf.yaml` as `catalog.json` and sets
`catalog.path` to that relative filename. Omit the `catalog` section from
your RHAF settings input.
When you omit `search.max_results`, Core uses `50`.

The operator fills in omitted Wanaku settings with the baseline. The baseline
uses `audit` mode, `allow` on no match or failure, and `basic` audit level.
Payload capture is off and built-in redaction is on.

## Create the RHAFPortalCore resource

Create a cluster-scoped `RHAFPortalCore` resource. Omit `metadata.namespace`.
The operator uses its pod namespace for the Core workload.

```yaml
apiVersion: rhaf.ai.redhat.com/v1alpha1
kind: RHAFPortalCore
metadata:
  name: core
spec:
  image: quay.io/rhaf-ai/rhaf-portal-core:latest
  storage:
    size: 100Mi          # default
  management:
    port: 8080           # default
    ingress:
      enabled: true      # access from outside cluster
      hosts:
        - rhaf-mgmt.192.168.39.162.nip.io
  mcp:
    port: 8081           # default
    ingress:
      hosts:
        - rhaf-mcp.192.168.39.162.nip.io
  rhafConfig:            # optional
    configMapRef:
      name: portal-inputs
      key: rhaf.yaml
  wanakuConfig:          # optional
    configMapRef:
      name: portal-inputs
      key: wanaku.yaml
  productCatalog:        # optional
    configMapRef:
      name: portal-inputs
      key: catalog.json
  env:
    - name: INVENTORY_MCP_TOKEN
      valueFrom:
        secretKeyRef:
          name: inventory-credentials
          key: token
```

Apply the manifest:

```bash
kubectl apply -f core.yaml
```

### Managed workload resources

The operator creates and manages these resources in its namespace:

| Resource | Name | Purpose |
|----------|------|---------|
| Deployment | `rhaf-core` | One Core replica with the `Recreate` strategy. |
| ConfigMap | Revision-specific | Read-only Core configuration and optional product catalog. |
| PersistentVolumeClaim | `rhaf-core-data` | Core data at `/var/lib/rhaf-portal`. |
| Service | `rhaf-core-management` | Service for management port (probes and lifecycle API). |
| Service | `rhaf-core-mcp` | Service for MCP protocol port. |

## Change configuration or rotate credentials

Edit the input ConfigMap or rotate the referenced Secret key through your Secret
provisioning workflow. The operator watches these inputs and replaces the Core
pod when effective configuration or a Secret key referenced by `spec.env`
changes. Metadata edits and changes to unused keys keep the current pod. Core uses a single
replica, so a rollout briefly interrupts service and retains Core data.

The operator gives managed binding references a versioned environment variable
name so Core can detect a credential change after restart. Secret values enter
Core through Kubernetes environment references. The binding and forward IDs
stay the same. The rendered YAML reapplies managed binding definitions at
startup, including after a direct binding API edit.

If a required input is missing, the operator reports `ConfigValid=False`
and keeps the current workload. `CoreAvailable` reports whether that workload
is Ready. New or changed authenticated registrations wait for Core to load the
expected configuration.

Use an HTTPS test endpoint to verify rotation:

1. Register the [authenticated endpoint](register-an-mcp-endpoint.md#declare-an-authenticated-mcp-endpoint).
2. Record the Core pod UID and the forward identity.
3. Edit an unused Secret key. Confirm the pod UID stays the same.
4. Rotate the referenced token. Confirm the pod is replaced and the forward
   identity and binding IDs stay the same.
5. To verify recovery from a discovery denial, make the fixture return a
   `401` or `403` for the old credential. Rotate the referenced token and
   confirm discovery recovers.

## Configure ingress and TLS

Configure ingress independently under `spec.mcp.ingress` and
`spec.management.ingress`.

- Ingress routes MCP traffic to `rhaf-core-mcp`.
- Management routes API traffic to `rhaf-core-management`.

The management API has no caller authentication. Set
`spec.management.ingress.enabled: false` to keep it internal to the cluster.

Each enabled Ingress requires at least one DNS name in `hosts`. Use distinct hosts
for the two Services when using the same ingress class.

To provide a custom TLS certificate, create a `kubernetes.io/tls` Secret in the
Core workload namespace and reference it in the spec:

```yaml
spec:
  mcp:
    ingress:
      hosts:
        - mcp.example.com
      tls:
        secretName: rhaf-mcp-tls
  management:
    ingress:
      enabled: false
```

Set either Ingress's `enabled` field to `false` to remove that Ingress.

## Configure pod security context

Core runs as a non-root user. The pod uses a `RuntimeDefault` seccomp profile,
a read-only root filesystem, no Linux capabilities, no privilege escalation, and
no service account token.

- On OpenShift, leave `spec.podSecurityContext` empty: the restricted SCC assigns
  the UID and `fsGroup`.
- On other Kubernetes clusters, set `fsGroup` so Core can write to its data volume:

```yaml
spec:
  podSecurityContext:
    fsGroup: 1001
```

## Configure environment variables, labels, and annotations

Set `spec.env`, `spec.podLabels`, and `spec.podAnnotations` to customize the Core pod:

```yaml
spec:
  image: quay.io/rhaf-ai/rhaf-portal-core:latest
  env:
    - name: RUST_LOG
      value: info
    - name: KAFKA_TOKEN
      valueFrom:
        secretKeyRef:
          name: kafka-mcp
          key: token
  podLabels:
    team.example.com/owner: platform
  podAnnotations:
    team.example.com/runbook: https://example.com/runbooks/rhaf
```

List environment variables in the order that Kubernetes should expand them.
Use `valueFrom` to reference Secrets or ConfigMaps in the Core workload namespace.

## Singleton installation rules

Only one Core installation can run in the cluster. If multiple `RHAFPortalCore`
resources are created:

1. The current workload owner remains active.
2. If no resource owns the workload, the oldest Core resource takes precedence
   (resource name breaks ties).
3. Other Core resources report condition `DuplicateInstallation` with status `True`
   and do not start a workload.

## Move Core to another namespace

To move Core to another namespace:

1. Back up the data from the `rhaf-core-data` PVC.
2. Export the `RHAFPortalCore` manifest.
3. Delete the `RHAFPortalCore` resource while the original operator runs.
4. Wait for the old Core Deployment, Pod, and Services to stop.
5. Uninstall the operator from the old namespace.
6. Install the operator in the new namespace.
7. Restore data into the `rhaf-core-data` PVC in the new namespace.
8. Recreate the `RHAFPortalCore` custom resource and copy referenced ConfigMaps/Secrets.
