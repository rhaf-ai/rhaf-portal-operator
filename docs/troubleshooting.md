# Troubleshooting Guide

This guide helps diagnose and resolve common issues with RHAF Portal Operator
and Core deployments.

## Common status conditions and resolutions

### 1. `DuplicateInstallation` is `True` on `RHAFPortalCore`

- **Cause**: Another `RHAFPortalCore` resource already owns the cluster Core workload.
- **Resolution**: Check existing `RHAFPortalCore` resources (`kubectl get rhafportalcore`).
  Delete duplicate custom resources. Only the designated active resource should exist.

### 2. `ConfigValid` is `False` on `RHAFPortalCore`

- **Cause**: A configuration input is invalid, or a required ConfigMap, Secret,
  or key is missing from the operator's release namespace.
- **Resolution**: Read the condition's `reason` and `message`. Check the referenced
  object and key in the release namespace. The operator keeps the existing Core
  workload while it waits for valid inputs.

  ```bash
  kubectl get rhafportalcore core -o yaml
  kubectl -n rhaf-system describe configmap portal-inputs
  kubectl -n rhaf-system describe secret inventory-credentials
  ```

### 3. `CoreAvailable` is `False` with `CrashLoopBackOff`

- **Cause**: The Core pod failed to start or crashed on initialization.
- **Resolution**: Inspect Core container logs:

  ```bash
  kubectl -n rhaf-system logs deployment/rhaf-core
  ```

  Check for invalid Wanaku configurations, volume permission issues, or missing environment variables.

### 4. `ImmutableNamespaceBase` on `RHAFMCPServer`

- **Cause**: A forward with the same name already exists in Core with a different `namespaceBase`.
- **Resolution**: Use a distinct name for the `RHAFMCPServer` resource, or delete the old forward
  before creating one with a different namespace base.

### 5. `Registered` is `False` with `ConnectionRefused`

- **Cause**: The operator cannot reach the Core management API.
- **Resolution**: Check whether the `rhaf-core` pod is running and healthy:

  ```bash
  kubectl -n rhaf-system get pods -l app.kubernetes.io/name=rhaf-core
  ```

### 6. `DeletionPending` is `True` on `RHAFMCPServer`

- **Cause**: The resource is being deleted, but Core has not finished asynchronous forward cleanup
  or is temporarily unreachable.
- **Resolution**: Check Core pod status and logs. The operator will retry until Core confirms cleanup.

## Configuring operator logging

The operator configures logging using environment variables (or Helm chart values `logLevel` and `logFormat`):

| Variable | Helm value | Allowed values | Default |
|---|---|---|---|
| `LOG_LEVEL` | `logLevel` | `info`, `debug`, `trace` | `info` |
| `LOG_FORMAT` | `logFormat` | `console`, `json` | `console` |

To enable debug logging on a running operator deployment:

```bash
kubectl set env deployment/rhaf-portal-operator --namespace rhaf-system LOG_LEVEL=debug
```

### Log levels explained

- **`info`**: Forward creation, replacement, deletion, and failed lifecycle calls with HTTP status codes and Core error messages.
- **`debug`**: Forward reads, collection reads, absence checks, and reconciliation durations.
- **`trace`**: Full HTTP request and response details, including equivalent `curl` commands for reproducing requests.

> **Warning**: `trace` level logs full request/response bodies across all namespaces. Return to `info` or `debug` after troubleshooting.

## Inspecting operator logs

To stream operator reconciliation logs:

```bash
kubectl -n rhaf-system logs -f deployment/rhaf-portal-operator
```
