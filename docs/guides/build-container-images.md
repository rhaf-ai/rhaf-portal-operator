# Build Container Images

This guide describes how to build container images for RHAF Portal Operator and
RHAF Portal Core across different target environments.

## Image targets overview

Each cluster environment reads images from a specific container registry or local store:

| Target | Command | Where the image goes |
|---|---|---|
| Local container store | `make image-local` | Podman or Docker on your workstation |
| Minikube | `make image-minikube` | The Minikube container runtime |
| OpenShift | `make image-openshift` | The OpenShift integrated registry |
| Release registry | `make build-image`, `make build-image-manifest` | A remote registry, such as Quay.io |

## Build a local image

Build a single-architecture image in your local container engine. Podman is the
default tool.

```bash
make image-local
```

To use Docker or customize the image name:

```bash
make image-local CONTAINER_TOOL=docker
make image-local HELM_IMAGE=localhost/rhaf-portal-operator:dev
```

## Build an image for Minikube

Minikube runs its own internal container runtime. Build the operator image directly
in Minikube:

```bash
minikube start
make image-minikube
```

## Build and push an image to OpenShift

The OpenShift integrated registry provides two addresses:

- **External route**: Used to push images from your workstation.
- **Internal service** (`image-registry.openshift-image-registry.svc:5000`): Used in
  pod specifications and image streams.

### Prerequisites

Ensure the default registry route is enabled on OpenShift:

```bash
oc patch configs.imageregistry.operator.openshift.io/cluster \
  --type merge -p '{"spec":{"defaultRoute":true}}'
```

### Build and push the operator image

Log in to the OpenShift cluster, then execute `make image-openshift`:

```bash
oc login -u kubeadmin -p '<password>' https://api.crc.testing:6443
make image-openshift
```

`make image-openshift` performs the following steps:

1. Retrieves your user token with `oc whoami -t`.
2. Locates the external registry route.
3. Creates the target namespace project (`rhaf-system` by default).
4. Authenticates to the registry and pushes the built image.

### Build and push the Core image

To build and push the Core image from a local `rhaf-portal-core` checkout:

```bash
make image-openshift-core CORE_DIR=../rhaf-portal-core
```

Reference the internal image URL in your `RHAFPortalCore` resource:

```yaml
spec:
  image: image-registry.openshift-image-registry.svc:5000/rhaf-system/rhaf-portal-core:dev
```

### OpenShift TLS considerations

OpenShift Local uses a self-signed certificate. The default `OPENSHIFT_TLS_VERIFY=auto`
disables TLS verification only for `*.apps-crc.testing`. For Docker on OpenShift Local,
add the route host to `insecure-registries` in `/etc/docker/daemon.json` or Docker
Desktop settings:

```json
{
  "insecure-registries": ["default-route-openshift-image-registry.apps-crc.testing"]
}
```

## Publish multi-architecture release images

Release publication builds separate single-architecture images (amd64 and arm64),
then combines them into a multi-architecture manifest list.

1. Build and push per-architecture images on each target architecture:

   ```bash
   make build-image PUSH=true IMAGE_TAG=quay.io/rhaf-ai/rhaf-portal-operator:v0.1.0
   ```

2. Assemble and publish the multi-architecture manifest with Podman:

   ```bash
   podman login quay.io
   make build-image-manifest IMAGE_TAG=quay.io/rhaf-ai/rhaf-portal-operator:v0.1.0
   ```
