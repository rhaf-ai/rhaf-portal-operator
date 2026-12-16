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

## Configure Wanaku bootstrap configuration (optional)

To supply a Wanaku bootstrap configuration to Core, create a ConfigMap in the
release namespace before creating the `RHAFPortalCore` resource:

```bash
kubectl create configmap wanaku --namespace rhaf-system \
  --from-file=wanaku.yaml=/path/to/wanaku.yaml
```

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
  wanakuConfig:          # optional
    configMapRef:
      name: wanaku
      key: wanaku.yaml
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
| PersistentVolumeClaim | `rhaf-core-data` | Core data at `/var/lib/rhaf-portal`. |
| Service | `rhaf-core-management` | Service for management port (probes and lifecycle API). |
| Service | `rhaf-core-mcp` | Service for MCP protocol port. |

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
