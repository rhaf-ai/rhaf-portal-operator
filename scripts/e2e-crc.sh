#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Run the full suite against CRC with its local registry and router.
set -euo pipefail
umask 077

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
context=${E2E_CONTEXT:-crc-admin}
oc_cmd=(oc --context "$context")
scratch=$(mktemp -d)
image_project=
test_namespace=rhaf-e2e-$(openssl rand -hex 3)

cleanup() {
    local status=$?
    local delete_status=0
    trap - EXIT
    if [[ -n $image_project ]]; then
        "${oc_cmd[@]}" delete namespace "$image_project" --ignore-not-found --timeout=90s || delete_status=$?
    fi
    rm -rf -- "$scratch"
    if (( status == 0 )); then
        status=$delete_status
    fi
    exit "$status"
}
trap cleanup EXIT

registry=$("${oc_cmd[@]}" -n openshift-image-registry get route default-route -o 'jsonpath={.spec.host}')
internal=${OPENSHIFT_INTERNAL_REGISTRY:-image-registry.openshift-image-registry.svc:5000}
"${oc_cmd[@]}" -n openshift-ingress-operator get secret router-ca -o 'jsonpath={.data.tls\.crt}' |
    base64 -d > "$scratch/registry-ca.crt"
cat "${SSL_CERT_FILE:-/etc/ssl/certs/ca-certificates.crt}" "$scratch/registry-ca.crt" > "$scratch/roots.crt"
export SSL_CERT_FILE="$scratch/roots.crt"
export REGISTRY_AUTH_FILE="$scratch/auth.json"
"${oc_cmd[@]}" whoami -t |
    podman login --username openshift --password-stdin "$registry"

tag=$(git rev-parse --short HEAD)
operator_image=${E2E_OPERATOR_IMAGE:-}
if [[ -z $operator_image ]]; then
    project=rhaf-e2e-images-$(openssl rand -hex 3)
    "${oc_cmd[@]}" create namespace "$project"
    image_project=$project
    make image-local CONTAINER_TOOL=podman HELM_IMAGE="localhost/rhaf-portal-operator:$tag"
    podman push "localhost/rhaf-portal-operator:$tag" "docker://$registry/$image_project/rhaf-portal-operator:$tag"
    operator_image="$internal/$image_project/rhaf-portal-operator:$tag"
fi

make test-e2e-openshift CONTAINER_TOOL=podman \
    E2E_CONTEXT="$context" E2E_PROFILE=full E2E_MODE=fresh E2E_NAMESPACE="$test_namespace" \
    E2E_INGRESS_SERVICE="${E2E_INGRESS_SERVICE:-openshift-ingress/router-internal-default}" \
    E2E_OPERATOR_IMAGE="$operator_image" \
    E2E_PORTAL_CORE_IMAGE="$registry/$test_namespace/rhaf-portal-core:$tag" \
    E2E_PORTAL_CORE_PULL_IMAGE="$internal/$test_namespace/rhaf-portal-core:$tag"
