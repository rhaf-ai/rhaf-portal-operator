# Register an MCP Endpoint

This guide describes how to register Model Context Protocol (MCP) endpoints with
RHAF Portal Core using the `RHAFMCPServer` custom resource.

## Overview

The operator watches `RHAFMCPServer` declarations across all namespaces and
reconciles them with the running Core instance using Core's lifecycle forward API.

## Declare an unauthenticated MCP endpoint

Create a namespaced `RHAFMCPServer` resource. Set `spec.address` to a URL reachable
from the Core pod. For a Service outside the Core namespace, qualify the Service
name with its namespace (e.g. `http://service-name.namespace.svc:8080/mcp`).

```yaml
apiVersion: rhaf.ai.redhat.com/v1alpha1
kind: RHAFMCPServer
metadata:
  name: example-tools
  namespace: tooling
spec:
  address: http://tools.tooling.svc:8080/mcp
  namespaceBase: example-tools
  labels:
    rhaf.portal/product-id: example
```

Apply the resource:

```bash
kubectl apply -f mcp-server.yaml
```

## Declare an authenticated MCP endpoint

For endpoints that require authentication, [supply the Wanaku binding definition
and Secret reference](install-rhaf-portal-core.md#supply-configuration-inputs).
The binding's `forwardId` must match the endpoint's `metadata.name`. Its HTTPS
origin must match the endpoint's scheme, host, and effective port. Add the
binding ID to each purpose the endpoint uses.

```yaml
apiVersion: rhaf.ai.redhat.com/v1alpha1
kind: RHAFMCPServer
metadata:
  name: inventory
  namespace: rhaf-system
spec:
  address: https://inventory.example.org/mcp
  namespaceBase: inventory
  credentialBindings:
    discovery: inventory-token
    invocation: inventory-token
```

The operator waits for the Ready Core to report the expected bindings before
submitting a new or changed authenticated registration.

## Forward naming and label rules

- The operator uses `metadata.name` as the forward name in Core.
- Forward names must be unique across the Core installation, including declarations
  in different Kubernetes namespaces.
- The operator reserves labels with the prefixes `rhaf.operator/` and `rhaf.internal/`.
- If an existing forward has the same name and namespace base, the operator
  reconciles the declared configuration and source labels.
- If an existing forward has the same name but a different namespace base, Core
  rejects the update, and the operator sets the condition reason
  `ImmutableNamespaceBase`.

## Check registration status

Check the status conditions on the custom resource:

```bash
kubectl -n tooling get rhafmcpserver example-tools -o yaml
```

Inspect the `Registered` condition:

- When `status: "True"`, Core has accepted the endpoint declaration.
- If registration fails, check the condition `reason` and `message` fields and
  review operator logs.

## Endpoint deletion and cleanup

When you delete an `RHAFMCPServer` resource, the operator asks Core to clean up the
registered forward. The custom resource remains in terminating state until Core confirms
cleanup completion or forward absence.

- The `DeletionPending` condition is set if Core is unavailable, reports an error,
  or has pending asynchronous cleanup work.
- Endpoint deletion cleans up Core forward registrations while preserving upstream
  product workloads, Secrets, and PVCs.
