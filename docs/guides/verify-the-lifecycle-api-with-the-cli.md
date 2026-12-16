# Verify the Lifecycle API with the CLI

This guide explains how to use `rhaf-portal-cli` to interact with and test the
RHAF Portal Core forward lifecycle and catalog APIs.

## Build the CLI tool

Build the CLI binary using Make:

```bash
make build
```

This compiles the binary to `build/rhaf-portal-cli`.

## Connect to RHAF Portal Core

You need a disposable Core deployment with the lifecycle routes enabled and MCP
endpoints that Core can reach.

### Option A: Using management ingress

If the Core deployment has management ingress enabled, set `CORE_URL` to its
HTTPS address:

```bash
export CORE_URL="https://core-management.example.com"
./build/rhaf-portal-cli --core-url "$CORE_URL" list
```

If the ingress uses a self-signed or untrusted certificate, add `--insecure`:

```bash
./build/rhaf-portal-cli --core-url "$CORE_URL" --insecure list
```

### Option B: Using port-forwarding

If management ingress is disabled, forward the management port:

```bash
kubectl -n rhaf-system port-forward svc/rhaf-core-management 18080:management
```

In another terminal, point `CORE_URL` to the local port:

```bash
export CORE_URL="http://127.0.0.1:18080"
```

## CLI operations walkthrough

### 1. View the catalog

Check catalog status (`loaded`, `absent`, or `invalid`) and list loaded products:

```bash
./build/rhaf-portal-cli catalog --core-url "$CORE_URL"
```

### 2. Create a forward

Register a new forward with optional labels and credential bindings:

```bash
./build/rhaf-portal-cli create demo --core-url "$CORE_URL" \
  --address http://mcp-fixture:8080/mcp --namespace-base demo \
  --label team=portal --label stage=test \
  --discovery-binding demo-discovery --invocation-binding demo-invocation
```

### 3. List forwards

List existing forward names and lifecycle states. Add `--verbose` to view addresses,
namespace bases, availability, and registration IDs:

```bash
./build/rhaf-portal-cli --core-url "$CORE_URL" list --verbose
```

### 4. Inspect a forward

Retrieve all details of a forward:

```bash
./build/rhaf-portal-cli get demo --core-url "$CORE_URL" --verbose
```

### 5. Replace an existing forward

Update an existing forward while keeping the same namespace base:

```bash
./build/rhaf-portal-cli replace demo --core-url "$CORE_URL" \
  --address http://mcp-fixture-v2:8080/mcp --namespace-base demo \
  --label stage=updated
```

On replacement, supplied `--label` flags replace all user labels. Omit `--label` to keep
all current labels. Omitted binding flags retain current bindings.

### 6. Delete a forward

Delete a forward and initiate Core cleanup:

```bash
./build/rhaf-portal-cli delete demo --core-url "$CORE_URL"
```

If cleanup is pending (HTTP 202), run `get` again to check cleanup progress.

## Exit codes

The CLI returns the following exit codes:

| Code | Meaning |
|------|---------|
| `0`  | Success (including completed deletion and pending cleanup). |
| `1`  | Request or output failure. |
| `2`  | Invalid arguments or flags. |
| `3`  | Resource not found (confirmed absence for `get`, `replace`, and `delete`). |

Run `./build/rhaf-portal-cli --help` for full command and flag documentation.

## Run integration tests against Core

To run the automated Go lifecycle integration test against a running Core instance:

```bash
RHAF_CORE_INTEGRATION_URL=http://127.0.0.1:8080 \
RHAF_MCP_INTEGRATION_ADDRESS=http://mcp-fixture:8080/mcp \
  go test ./controllers -run '^TestCoreLifecycleIntegration$' -count=1 -v
```
