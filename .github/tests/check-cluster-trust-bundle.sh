#!/usr/bin/env bash

# Run after ct install of the spire chart. The cluster-trust-bundle-values.yaml
# install has spire-server publish its bundle to a ClusterTrustBundle. That object
# is cluster scoped and created by spire-server, not Helm, so it is still there
# after ct uninstalls the release. On a Kubernetes version that serves the API,
# check that it was published. Its name comes from the release, which ct picks at
# random, so find it by its signer.

set -euo pipefail

SIGNER="${1:-example.org/spire}"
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

list="$(kubectl get clustertrustbundles --field-selector "spec.signerName=${SIGNER}" -o json)"
count="$(jq '.items | length' <<<"${list}")"
if (( count == 0 )); then
  kubectl get clustertrustbundles || true
  fail "No ClusterTrustBundle with signer ${SIGNER} was published."
fi

while read -r name; do
  if ! jq -r --arg n "${name}" '.items[] | select(.metadata.name == $n) | .spec.trustBundle // ""' <<<"${list}" | grep -q -- '-----BEGIN CERTIFICATE-----'; then
    fail "ClusterTrustBundle ${name} has no certificates in its trustBundle."
  fi
  echo "ClusterTrustBundle ${name} was published with signer ${SIGNER}"
done < <(jq -r '.items[].metadata.name' <<<"${list}")
