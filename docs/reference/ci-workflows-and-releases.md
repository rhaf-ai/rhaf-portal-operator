# CI Workflows and Releases

This document describes the continuous integration pipelines and release processes
for RHAF Portal Operator.

## GitHub Actions Workflows

| Workflow | Trigger | Description |
|---|---|---|
| `e2e` | Every pull request and manual dispatch | Runs Go tests, Helm lint and [offline E2E checks](../guides/operator-e2e.md#check-changes-without-a-cluster). |
| `pr-build` | Pull requests | Runs Go build, tests, formatting checks, linting, vulnerability scan, and container builds. |
| `main-build` | Pushes to `main` | Runs the same validation as `pr-build`, plus builds native Linux amd64 and arm64 images and pushes a multi-arch manifest. |
| `lychee-links` | Pushes / PRs touching markdown | Verifies markdown link integrity and markdown linting rules. |
| `early-access` | Manual workflow dispatch | Publishes four-platform binary archives and rolling prerelease images. |
| `release` | Tags / Manual dispatch | Builds and publishes versioned release archives and container images. |

## Release Artifacts and Architectures

Releases provide:

1. **Multi-architecture Container Images**: Built for `linux/amd64` and `linux/arm64` and published to Quay.io.
2. **Binary Release Archives**: Compiled for four platforms:
   - `linux-x86_64`
   - `linux-aarch64`
   - `macos-x86_64`
   - `macos-aarch64`

Each archive includes the compiled binary, `README.md`, `LICENSE`, and SHA-256 checksums.

### Local release archive creation

To create a release archive locally:

```bash
make release-archive VERSION=0.1.0 PLATFORM=linux-x86_64
```

Archives are output to the `dist/` directory.

## Automated Dependency Updates

Dependabot is configured to check Go modules, GitHub Actions, and container base
images weekly.
