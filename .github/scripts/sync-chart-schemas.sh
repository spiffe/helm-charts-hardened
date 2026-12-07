#!/usr/bin/env bash

set -euo pipefail

SCRIPT="$(readlink -f "$0")"
SCRIPTPATH="$(dirname "${SCRIPT}")"
REPO_ROOT="$(dirname "${SCRIPTPATH}")/.."

sync_subchart_def() {
  local target_schema="$1"
  local subchart_schema="$2"
  local def_name="$3"
  local tmp_file="${target_schema}.tmp"

  jq --slurpfile sub "${subchart_schema}" --arg def "${def_name}" '
    .definitions = (($sub[0].definitions // {}) + .definitions) |
    .definitions[$def] = {
      "type": "object",
      "additionalProperties": false,
      "properties": $sub[0].properties
    }
  ' "${target_schema}" > "${tmp_file}"
  mv "${tmp_file}" "${target_schema}"
}

sync_subchart_def "${REPO_ROOT}/charts/spire/charts/spire-agent/values.schema.json" "${REPO_ROOT}/charts/spire/charts/spire-agent/values.schema.json" "spireAgentValues"

spire_subcharts=(
  "charts/spire-lib:spireLibValues"
  "charts/spire/charts/spire-server:spireServerValues"
  "charts/spire/charts/spire-agent:spireAgentValues"
  "charts/spire/charts/spiffe-csi-driver:spiffeCSIDriverValues"
  "charts/spire/charts/spiffe-oidc-discovery-provider:spiffeOIDCDiscoveryProviderValues"
  "charts/spire/charts/tornjak-frontend:tornjakFrontendValues"
  "charts/spire/charts/spike-keeper:spikeKeeperValues"
  "charts/spire/charts/spike-nexus:spikeNexusValues"
  "charts/spire/charts/spike-pilot:spikePilotValues"
  "charts/spire-identity-exchange:spireIdentityExchangeValues"
)

for entry in "${spire_subcharts[@]}"; do
  chart_dir="${entry%%:*}"
  def_name="${entry##*:}"
  sync_subchart_def "${REPO_ROOT}/charts/spire/values.schema.json" "${REPO_ROOT}/${chart_dir}/values.schema.json" "${def_name}"
done

nested_subcharts=(
  "charts/spire-lib:spireLibValues"
  "charts/spire/charts/spire-server:spireServerValues"
  "charts/spire/charts/spire-agent:spireAgentValues"
  "charts/spire/charts/spiffe-csi-driver:spiffeCSIDriverValues"
  "charts/spire/charts/spiffe-oidc-discovery-provider:spiffeOIDCDiscoveryProviderValues"
  "charts/spire/charts/tornjak-frontend:tornjakFrontendValues"
  "charts/spire-identity-exchange:spireIdentityExchangeValues"
  "charts/spire-ha-agent:spireHAAgentValues"
)

for entry in "${nested_subcharts[@]}"; do
  chart_dir="${entry%%:*}"
  def_name="${entry##*:}"
  sync_subchart_def "${REPO_ROOT}/charts/spire-nested/values.schema.json" "${REPO_ROOT}/${chart_dir}/values.schema.json" "${def_name}"
done

for standalone in "charts/spire-ha-agent" "charts/spire-identity-exchange" "charts/spiffe-step-ssh"; do
  sync_subchart_def "${REPO_ROOT}/${standalone}/values.schema.json" "${REPO_ROOT}/charts/spire-lib/values.schema.json" "spireLibValues"
done
