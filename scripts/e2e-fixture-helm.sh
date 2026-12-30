#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Supply the suite's release, context and image to the fixture Make targets.
set -euo pipefail

# The Camel Minikube script passes --kube-context before the upgrade command.
if [[ ${1:-} == --kube-context ]]; then
    shift 2
fi
if [[ ${1:-} != upgrade || ${2:-} != --install || ${4:-} != chart ]]; then
    printf 'Unexpected Helm invocation from fixture Make target\n' >&2
    exit 2
fi
shift 4

exec "$E2E_FIXTURE_HELM" upgrade --install "$E2E_FIXTURE_RELEASE" "$E2E_FIXTURE_CHART" "$@" \
    --kube-context "$E2E_FIXTURE_CONTEXT" --namespace "$E2E_FIXTURE_NAMESPACE" \
    --timeout "$E2E_FIXTURE_TIMEOUT" --set-string "image=$E2E_FIXTURE_IMAGE" \
    --set imagePullPolicy=IfNotPresent --set-string "ingress.className=$E2E_FIXTURE_CLASS" \
    --set-string ingress.tlsSecretName= --set-literal "fixtureAuthToken=$E2E_FIXTURE_AUTH"
