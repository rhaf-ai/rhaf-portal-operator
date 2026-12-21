# Custom Resources and API Reference

RHAF Portal Operator defines two Custom Resource Definitions (CRDs) under API
group `rhaf.ai.redhat.com/v1alpha1`.

## RHAFPortalCore (Cluster-Scoped)

`RHAFPortalCore` represents a deployment of the RHAF Portal Core runtime.

### Spec fields

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.image` | string | (Required) | Container image for RHAF Portal Core. |
| `spec.storage.size` | string | `100Mi` | Persistent storage size for Core data. |
| `spec.storage.className` | string | null | StorageClass for the PVC. Omit for cluster default. |
| `spec.management.port` | int | `8080` | Port for health checks, metrics, and lifecycle API. |
| `spec.management.ingress.enabled` | bool | `true` | Expose management Service via Ingress. |
| `spec.management.ingress.hosts` | string[] | [] | Hostnames for the management Ingress. |
| `spec.management.ingress.className` | string | null | IngressClass name. |
| `spec.management.ingress.tls` | object | null | Ingress TLS configuration. |
| `spec.mcp.port` | int | `8081` | Port for the MCP protocol listener. |
| `spec.mcp.ingress.enabled` | bool | `true` | Expose MCP Service via Ingress. |
| `spec.mcp.ingress.hosts` | string[] | [] | Hostnames for the MCP Ingress. |
| `spec.mcp.ingress.className` | string | null | IngressClass name. |
| `spec.mcp.ingress.tls` | object | null | Ingress TLS configuration. |
| `spec.wanakuConfig.configMapRef` | object | null | Selects the Wanaku bootstrap configuration key. |
| `spec.rhafConfig.configMapRef` | object | null | Selects the RHAF settings key. Omit the `catalog` section from the input. |
| `spec.productCatalog.configMapRef` | object | null | Selects the product catalog key. The operator sets `catalog.path` in the rendered RHAF settings. |
| `spec.env` | EnvVar[] | [] | Core environment variables. A managed binding must reference a required `secretKeyRef` entry. |
| `spec.podLabels` | map[string]string | {} | Extra labels for the Core pod. |
| `spec.podAnnotations` | map[string]string | {} | Extra annotations for the Core pod. |
| `spec.podSecurityContext` | PodSecurityContext | null | Pod security settings (`fsGroup`, etc.). |

### Status conditions

`status.configRevision` identifies the desired validated configuration.
`status.appliedConfigRevision` identifies the configuration served by the Ready
Core workload.

| Condition | Description |
|---|---|
| `CoreAvailable` | Indicates whether the Core pod is running and ready. |
| `ConfigValid` | Indicates whether the operator can resolve and validate the desired configuration inputs. |
| `IngressConfigured` | Indicates whether the MCP Ingress is reconciled. |
| `ManagementIngressConfigured` | Indicates whether the Management Ingress is reconciled. |
| `DuplicateInstallation` | Set to `True` when another resource is already active as the cluster singleton. |

The `READY` and `REASON` columns of `kubectl get rhafportalcore` show the
status and reason of the `CoreAvailable` condition.

---

## RHAFMCPServer (Namespaced)

`RHAFMCPServer` declares an MCP server endpoint to be registered with Core.

### Spec fields

| Field | Type | Default | Description |
|---|---|---|---|
| `spec.address` | string | (Required) | Reachable URL of the MCP server endpoint. |
| `spec.namespaceBase` | string | (Required) | Namespace base prefix used for tool isolation in Core. |
| `spec.labels` | map[string]string | {} | Custom labels forwarded to Core. |
| `spec.credentialBindings.discovery` | string | "" | Credential binding ID for tool discovery. |
| `spec.credentialBindings.invocation` | string | "" | Credential binding ID for tool invocation. |

### Status conditions

| Condition | Description |
|---|---|
| `Registered` | Set to `True` when Core successfully creates or updates the forward. |
| `Available` | Reflects upstream MCP server health as reported by Core. |

---

## Standard Labels

All resources created by the operator carry these standard labels:

- `app.kubernetes.io/managed-by: rhaf-portal-operator`
- `app.kubernetes.io/part-of: rhaf-portal`
