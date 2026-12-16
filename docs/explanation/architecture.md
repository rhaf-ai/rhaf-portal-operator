# Architecture Overview

RHAF Portal Operator manages the lifecycle of RHAF Portal Core and automates the
registration of Model Context Protocol (MCP) endpoints on Kubernetes and OpenShift.

## Key components

```mermaid
flowchart TD
    subgraph Cluster["Kubernetes / OpenShift Cluster"]
        RPC[RHAFPortalCore CRD\nCluster-scoped] -->|Reconciles| CC[Core Controller]
        RMS[RHAFMCPServer CRD\nNamespaced] -->|Reconciles| RC[Registration Controller]

        subgraph OperatorNS["Operator & Core Namespace (rhaf-system)"]
            CC -->|Manages| CD[Core Deployment]
            CC -->|Manages| CS1[Management Service]
            CC -->|Manages| CS2[MCP Service]
            CC -->|Manages| CPVC[Data PVC]
            CC -->|Manages| CI[Ingresses]
            RC -->|Forward Lifecycle API| CD
        end

        subgraph UserNS["User Namespaces"]
            MCPSvc[User MCP Servers]
        end

        CD -->|Proxy / Invoke| MCPSvc
    end
```

### 1. Workload controller (`RHAFPortalCore`)

The workload controller reconciles the cluster-scoped `RHAFPortalCore` resource.
It deploys and manages:

- **Deployment (`rhaf-core`)**: Runs the Core container with non-root security context and single replica (`Recreate` strategy).
- **PersistentVolumeClaim (`rhaf-core-data`)**: Persistent data storage at `/var/lib/rhaf-portal`. Retained on CR deletion.
- **Services (`rhaf-core-management`, `rhaf-core-mcp`)**: Exposes Core's management (probes, API) and MCP endpoints.
- **Ingresses**: Exposes management and MCP traffic outside the cluster when enabled.

### 2. Registration controller (`RHAFMCPServer`)

The registration controller watches `RHAFMCPServer` resources across all namespaces.
When a resource is created, updated, or deleted, the controller connects to Core's
lifecycle forward API (via HTTP on the management port) and registers or reconciles
the forward endpoint.

### 3. Cluster singleton enforcement

To ensure consistent routing and state:

- Only one active `RHAFPortalCore` workload is allowed per cluster.
- A validating admission policy and ClusterRoleBinding enforce a single operator deployment.
- If multiple `RHAFPortalCore` resources exist, the oldest resource owns the workload, and others report `DuplicateInstallation`.

### 4. Security model

- **Non-root execution**: Core runs with `runAsNonRoot: true`, read-only root filesystem, no capabilities, and no service account token.
- **Scoped RBAC**: The operator holds cluster-wide access to RHAF CRDs, but workload management permissions are restricted to the operator's namespace.
- **Management API protection**: The management API has no built-in caller authentication. Ingress is disabled by default or restricted to administrative access.
