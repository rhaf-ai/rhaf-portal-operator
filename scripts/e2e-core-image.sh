#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Add just the public test CA to a pinned runtime. stdout is the resulting image.
set -euo pipefail
base=$1
run=$2
dir=$3
tool=${CONTAINER_TOOL:-podman}
image="${E2E_IMAGE_REPOSITORY:-localhost/rhaf-core}:${run}"
[[ "$base" =~ @sha256:[0-9a-f]{64}$ ]] || { echo "Require RHAF_CORE_IMAGE pinned by digest" >&2; exit 1; }
cat > "$dir/Containerfile" <<'EOF'
ARG BASE
FROM ${BASE}
USER 0
COPY ca.crt /etc/pki/ca-trust/source/anchors/rhaf-e2e.crt
RUN update-ca-trust
USER 1001:0
EOF
"$tool" build --build-arg "BASE=$base" -t "$image" -f "$dir/Containerfile" "$dir" >&2
if [[ -n ${E2E_IMAGE_REPOSITORY:-} ]]; then
    "$tool" push "$image" >&2
elif [[ "$E2E_CONTEXT" == kind-* ]]; then
    "$tool" save -o "$dir/core.tar" "$image" >&2
    kind load image-archive --name "${E2E_CONTEXT#kind-}" "$dir/core.tar" >&2
else
    profile=${E2E_MINIKUBE_PROFILE:-$E2E_CONTEXT}
    minikube -p "$profile" status >&2
    "$tool" save -o "$dir/core.tar" "$image" >&2
    minikube -p "$profile" image load "$dir/core.tar" >&2
fi
printf '%s\n' "$image"
