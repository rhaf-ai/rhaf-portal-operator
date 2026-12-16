# Glossary

This document defines key terms used across RHAF Portal Operator and Core.

### RHAF Portal Core (Core)

The Rust-based runtime that aggregates, proxies, and manages Model Context
Protocol (MCP) tool endpoints.

### RHAF Portal Operator

The Go-based Kubernetes operator that deploys RHAF Portal Core and reconciles MCP
server registrations.

### RHAFPortalCore

A cluster-scoped Kubernetes Custom Resource that defines the desired configuration,
image, storage, and networking for a Core deployment.

### RHAFMCPServer

A namespaced Kubernetes Custom Resource that declares an MCP server endpoint for
automatic registration in Core.

### Forward

A registered MCP tool endpoint in Core. Forwards map incoming MCP tool discovery
and invocation calls to an upstream MCP server address.

### Namespace Base

A prefix assigned to tool names from an MCP server forward to prevent name
collisions when multiple servers export tools with the same name.

### Discovery Credential Binding

A credential binding configuration loaded in Core that provides authentication
headers or tokens when Core discovers tools from an upstream MCP server.

### Invocation Credential Binding

A credential binding configuration loaded in Core that provides authentication
headers or tokens when Core forwards tool invocation requests to an upstream MCP
server.

### Singleton Installation

An architectural constraint where exactly one active Core runtime workload runs
per Kubernetes cluster.
