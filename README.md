# RHAF Portal Operator

RHAF Portal Operator manages [RHAF Portal Core](https://github.com/rhaf-ai/rhaf-portal-core)
in Kubernetes and OpenShift. The operator and Core are deployed to a single release namespace
(default `rhaf-system`), while `RHAFMCPServer` resources can be declared in any namespace.

This repository owns the Go operator, its Helm chart, and the `rhaf-portal-cli` tool.
RHAF Portal Core owns the Rust runtime.

## Quick Build

Install Make and the Go version specified in `go.mod`.

```bash
make build
make test
make check
```

- `make build` compiles `build/rhaf-portal-operator` and `build/rhaf-portal-cli`.
- `make test` runs unit and integration tests.
- `make check` runs linters and vulnerability checks.

## Documentation

This project uses goal-oriented documentation organized by user tasks and topics:

### Getting Started

- [Getting Started Guide](docs/getting-started.md) — Quick end-to-end walkthrough to install the operator, deploy Core, and register an MCP endpoint.

### Guides

- [Run operator end-to-end tests](docs/guides/operator-e2e.md) — Run cluster-free checks or test the Helm release, Core and MCP endpoints on a cluster.
- [Install and Configure RHAF Portal Core](docs/guides/install-rhaf-portal-core.md) — Helm installation, Wanaku bootstrap configuration, ingress, TLS, security settings, and namespace migration.
- [Register an MCP Endpoint](docs/guides/register-an-mcp-endpoint.md) — Declare and manage MCP server endpoints with `RHAFMCPServer`, configure credential bindings, and track registration status.
- [Verify the Lifecycle API with the CLI](docs/guides/verify-the-lifecycle-api-with-the-cli.md) — Use `rhaf-portal-cli` to test and inspect Core's forward lifecycle API.
- [Build Container Images](docs/guides/build-container-images.md) — Build container images for local engines (Podman/Docker), Minikube, OpenShift integrated registry, and multi-architecture releases.
- [Develop on Local Clusters](docs/guides/develop-on-local-clusters.md) — Inner-loop development workflow for Minikube and OpenShift Local (CRC).

### Reference

- [Custom Resources and API Reference](docs/reference/crds-and-api.md) — Complete specification of `RHAFPortalCore` and `RHAFMCPServer` CRDs, fields, status conditions, and labels.
- [Makefile Targets](docs/reference/make-targets.md) — Reference of all build, test, container, and release Make targets.
- [CI Workflows and Releases](docs/reference/ci-workflows-and-releases.md) — GitHub Actions pipelines, multi-architecture image publication, and release archive packaging.

### Explanation

- [Architecture Overview](docs/explanation/architecture.md) — Architecture, controllers, singleton enforcement, and security model.
- [Glossary](docs/explanation/glossary.md) — Definitions of key terms and concepts.

### Troubleshooting

- [Troubleshooting Guide](docs/troubleshooting.md) — Common error conditions, diagnosis steps, and log inspection.

## License

[Apache License 2.0](LICENSE).
