# Getting Started with RHAF Portal Operator

This guide helps you install the RHAF Portal Operator, deploy RHAF Portal Core,
and register an MCP server endpoint.

## Prerequisites

- Kubernetes 1.30+ or OpenShift 4.22+ cluster.
- `kubectl` or `oc` configured with cluster administrator access.
- Helm 3 installed.
- Access to pull the operator and Core container images.

## Step 1: Install the operator

Install the operator into the `rhaf-system` namespace using the Helm chart:

```bash
helm install rhaf-portal-operator charts/rhaf-portal-operator \
  --namespace rhaf-system --create-namespace \
  --set-string image=quay.io/rhaf-ai/rhaf-portal-operator:dev
```

Verify that the operator Deployment is ready:

```bash
kubectl -n rhaf-system rollout status deployment/rhaf-portal-operator
```

## Step 2: Deploy RHAF Portal Core

Create a cluster-scoped `RHAFPortalCore` custom resource to deploy Core:

```yaml
apiVersion: rhaf.ai.redhat.com/v1alpha1
kind: RHAFPortalCore
metadata:
  name: core
spec:
  image: quay.io/rhaf-ai/rhaf-portal-core:latest
  storage:
    size: 100Mi
  management:
    port: 8080
    ingress:
      enabled: false
  mcp:
    port: 8081
    ingress:
      enabled: false
```

Apply the resource:

```bash
kubectl apply -f core.yaml
```

Wait for the `CoreAvailable` condition to report `True`:

```bash
kubectl wait --for=condition=CoreAvailable rhafportalcore/core --timeout=120s
```

## Step 3: Register an MCP endpoint

Declare an MCP server by creating a namespaced `RHAFMCPServer` resource:

```yaml
apiVersion: rhaf.ai.redhat.com/v1alpha1
kind: RHAFMCPServer
metadata:
  name: example-tools
  namespace: default
spec:
  address: http://example-tools.default.svc:8080/mcp
  namespaceBase: example-tools
```

Apply the resource:

```bash
kubectl apply -f mcp-server.yaml
```

Check that the endpoint is registered in Core:

```bash
kubectl -n default get rhafmcpserver example-tools -o wide
```

## Next steps

- [Install and configure RHAF Portal Core](guides/install-rhaf-portal-core.md)
- [Register and configure MCP endpoints](guides/register-an-mcp-endpoint.md)
- [Verify the lifecycle API with the CLI](guides/verify-the-lifecycle-api-with-the-cli.md)
- [Develop on local clusters](guides/develop-on-local-clusters.md)
