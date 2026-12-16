# Develop on Local Clusters

This guide explains how to set up an inner-loop development workflow for RHAF
Portal Operator using Minikube or OpenShift Local.

## Development on Minikube

Start Minikube, build the operator image inside Minikube's runtime, and deploy the
Helm chart:

```bash
minikube start
make dev-minikube
```

`make dev-minikube` does the following:

1. Builds the container image directly in Minikube's runtime.
2. Installs or upgrades the Helm chart in `rhaf-system` with `imagePullPolicy: IfNotPresent`.
3. Restarts the operator Deployment so the pod immediately runs your updated image.

### View operator logs on Minikube

```bash
kubectl -n rhaf-system logs -f -l app.kubernetes.io/name=rhaf-portal-operator
```

## Development on OpenShift Local (CRC)

Start OpenShift Local, log in, and deploy:

```bash
crc start
eval "$(crc oc-env)"
oc login -u kubeadmin -p '<password>' https://api.crc.testing:6443
make dev-openshift-local
```

`make dev-openshift-local` does the following:

1. Obtains the external route to the OpenShift integrated registry.
2. Builds and pushes the image into the `rhaf-system` image stream.
3. Deploys or updates the Helm chart using the internal image stream address.
4. Triggers a rollout restart of the operator Deployment.

### Deploy an existing image on OpenShift Local

To deploy an already-built image without rebuilding:

```bash
make deploy-openshift-local OPENSHIFT_HELM_IMAGE=quay.io/rhaf-ai/rhaf-portal-operator:dev
```

## Rebuilding during development

When you modify operator code:

- On Minikube: Run `make dev-minikube` again.
- On OpenShift Local: Run `make dev-openshift-local` again.

The Makefile targets rebuild the image with the dev tag and trigger a rolling restart.
