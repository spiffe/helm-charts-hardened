#!/usr/bin/env bash

# Run after ct install of the spire chart. The cluster-trust-bundle-values.yaml
# install has spire-server publish its bundle to a ClusterTrustBundle. That object
# is cluster scoped and created by spire-server, not Helm, so it is still there
# after ct uninstalls the release. On a Kubernetes version that serves the API,
# check that it was published.

set -euo pipefail

NAME="${1:-example.org:spire:bundle}"
SIGNER="${2:-example.org/spire}"
# The first version that serves ClusterTrustBundle in a version SPIRE supports
# (certificates.k8s.io/v1beta1), with the kind config turning it on.
MIN_MINOR=33

GITHUB_STEP_SUMMARY="${GITHUB_STEP_SUMMARY:-/tmp/summary}"

fail () {
  echo "::error::$1"
  printf '## ClusterTrustBundle\n\n:x: %s\n' "$1" >>"${GITHUB_STEP_SUMMARY}"
  exit 1
}

minor="$(kubectl version -o json | jq -r '.serverVersion.minor' | tr -dc '0-9')"
if (( minor < MIN_MINOR )); then
  echo "Kubernetes 1.${minor} does not serve ClusterTrustBundle; skipping"
  exit 0
fi

if ! kubectl api-resources --api-group=certificates.k8s.io -o name | grep -qx 'clustertrustbundles.certificates.k8s.io'; then
  fail "Kubernetes 1.${minor} should serve ClusterTrustBundle, but the API server does not. Check the kind config."
fi

if ! ctb="$(kubectl get clustertrustbundle "${NAME}" -o json)"; then
  kubectl get clustertrustbundles || true
  fail "ClusterTrustBundle ${NAME} was not published."
fi

signer="$(jq -r '.spec.signerName // ""' <<<"${ctb}")"
if [[ "${signer}" != "${SIGNER}" ]]; then
  fail "ClusterTrustBundle ${NAME} has signerName '${signer}', expected '${SIGNER}'."
fi

if ! jq -r '.spec.trustBundle // ""' <<<"${ctb}" | grep -q -- '-----BEGIN CERTIFICATE-----'; then
  fail "ClusterTrustBundle ${NAME} has no certificates in its trustBundle."
fi

echo "ClusterTrustBundle ${NAME} was published with signer ${SIGNER} ($(jq -r '.apiVersion' <<<"${ctb}"))"
