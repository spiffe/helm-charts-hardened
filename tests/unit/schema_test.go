package unit_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	helmchart "helm.sh/helm/v3/pkg/chart"
	helmloader "helm.sh/helm/v3/pkg/chart/loader"
	helmutil "helm.sh/helm/v3/pkg/chartutil"
)

var allChartDirs = []string{
	"../../charts/spire-crds",
	"../../charts/spire-lib",
	"../../charts/spire",
	"../../charts/spire-nested",
	"../../charts/spire-ha-agent",
	"../../charts/spire-identity-exchange",
	"../../charts/spiffe-step-ssh",
	"../../charts/spire/charts/spiffe-csi-driver",
	"../../charts/spire/charts/spire-agent",
	"../../charts/spire/charts/spiffe-oidc-discovery-provider",
	"../../charts/spire/charts/tornjak-frontend",
	"../../charts/spire/charts/spike-keeper",
	"../../charts/spire/charts/spike-nexus",
	"../../charts/spire/charts/spike-pilot",
	"../../charts/spire/charts/spire-server",
}

func validateValuesAgainstChart(chart *helmchart.Chart, valuesYAML string) error {
	v, err := helmutil.ReadValues([]byte(valuesYAML))
	if err != nil {
		return err
	}
	merged, err := helmutil.CoalesceValues(chart, v)
	if err != nil {
		return err
	}
	return helmutil.ValidateAgainstSchema(chart, merged)
}

func validateValuesFileAgainstChart(chart *helmchart.Chart, filePath string) error {
	raw, err := os.ReadFile(filePath)
	if err != nil {
		return err
	}
	return validateValuesAgainstChart(chart, string(raw))
}

func resolveSchemaNode(node map[string]any, defs map[string]any) map[string]any {
	if node == nil {
		return nil
	}
	if refStr, ok := node["$ref"].(string); ok {
		const prefix = "#/definitions/"
		if len(refStr) > len(prefix) {
			defName := refStr[len(prefix):]
			if target, ok := defs[defName].(map[string]any); ok {
				return resolveSchemaNode(target, defs)
			}
		}
	}
	return node
}

func assertValuesCoveredBySchema(valMap map[string]any, schemaNode map[string]any, defs map[string]any, path string) {
	resolved := resolveSchemaNode(schemaNode, defs)
	Expect(resolved).NotTo(BeNil(), "nil schema node at %s", path)

	props, hasProps := resolved["properties"].(map[string]any)
	addProps := resolved["additionalProperties"]

	for k, v := range valMap {
		childPath := k
		if path != "" {
			childPath = path + "." + k
		}
		var childSchema map[string]any
		if hasProps {
			if propSchema, ok := props[k].(map[string]any); ok {
				childSchema = propSchema
			}
		}
		if childSchema == nil {
			if addSchema, ok := addProps.(map[string]any); ok {
				childSchema = addSchema
			} else if len(props) == 0 && addProps == nil {
				// Intentionally open object (e.g. inject, step, K8s volume sources)
				continue
			}
		}
		Expect(childSchema).NotTo(BeNil(), "key %q in values.yaml is not defined in values.schema.json", childPath)

		if childMap, ok := v.(map[string]any); ok && len(childMap) > 0 {
			assertValuesCoveredBySchema(childMap, childSchema, defs, childPath)
		}
	}
}

var _ = Describe("Helm Values Schema Validation", func() {
	var (
		spireChart       *helmchart.Chart
		spireNestedChart *helmchart.Chart
		stepSSHChart     *helmchart.Chart
	)

	BeforeEach(func() {
		var err error
		spireChart, err = helmloader.Load("../../charts/spire")
		Expect(err).Should(Succeed())
		spireNestedChart, err = helmloader.Load("../../charts/spire-nested")
		Expect(err).Should(Succeed())
		stepSSHChart, err = helmloader.Load("../../charts/spiffe-step-ssh")
		Expect(err).Should(Succeed())
	})

	Describe("Chart default values and schema completeness", func() {
		for _, chartDir := range allChartDirs {
			chartDir := chartDir
			It(fmt.Sprintf("validates default values and covers all keys for %s", filepath.Base(chartDir)), func() {
				schemaPath := filepath.Join(chartDir, "values.schema.json")
				schemaBytes, err := os.ReadFile(schemaPath)
				Expect(err).Should(Succeed(), "missing %s", schemaPath)
				Expect(schemaBytes).NotTo(BeEmpty())

				var rawSchema map[string]any
				Expect(json.Unmarshal(schemaBytes, &rawSchema)).Should(Succeed())
				defs, _ := rawSchema["definitions"].(map[string]any)

				valuesBytes, err := os.ReadFile(filepath.Join(chartDir, "values.yaml"))
				Expect(err).Should(Succeed())
				vals, err := helmutil.ReadValues(valuesBytes)
				Expect(err).Should(Succeed())

				// Ensure every key in values.yaml is covered by values.schema.json
				assertValuesCoveredBySchema(vals.AsMap(), rawSchema, defs, "")

				// Validate single schema against raw values.yaml
				Expect(helmutil.ValidateAgainstSingleSchema(vals, schemaBytes)).Should(Succeed())

				// Load chart via Helm loader and validate coalesced values
				chrt, err := helmloader.Load(chartDir)
				Expect(err).Should(Succeed())
				Expect(chrt.Schema).NotTo(BeEmpty())
				Expect(validateValuesAgainstChart(chrt, "")).Should(Succeed())
			})
		}
	})

	Describe("Umbrella chart subchart schema synchronization", func() {
		subchartMappings := []struct {
			subchartPath string
			defName      string
		}{
			{"../../charts/spire-lib", "spireLibValues"},
			{"../../charts/spire/charts/spire-server", "spireServerValues"},
			{"../../charts/spire/charts/spire-agent", "spireAgentValues"},
			{"../../charts/spire/charts/spiffe-csi-driver", "spiffeCSIDriverValues"},
			{"../../charts/spire/charts/spiffe-oidc-discovery-provider", "spiffeOIDCDiscoveryProviderValues"},
			{"../../charts/spire/charts/tornjak-frontend", "tornjakFrontendValues"},
			{"../../charts/spire/charts/spike-keeper", "spikeKeeperValues"},
			{"../../charts/spire/charts/spike-nexus", "spikeNexusValues"},
			{"../../charts/spire/charts/spike-pilot", "spikePilotValues"},
			{"../../charts/spire-identity-exchange", "spireIdentityExchangeValues"},
		}

		It("keeps charts/spire subchart definitions in sync with subchart schemas", func() {
			umbrellaBytes, err := os.ReadFile("../../charts/spire/values.schema.json")
			Expect(err).Should(Succeed())
			var umbrellaSchema map[string]any
			Expect(json.Unmarshal(umbrellaBytes, &umbrellaSchema)).Should(Succeed())
			defs := umbrellaSchema["definitions"].(map[string]any)

			for _, m := range subchartMappings {
				subBytes, err := os.ReadFile(filepath.Join(m.subchartPath, "values.schema.json"))
				Expect(err).Should(Succeed())
				var subSchema map[string]any
				Expect(json.Unmarshal(subBytes, &subSchema)).Should(Succeed())

				defNode, ok := defs[m.defName].(map[string]any)
				Expect(ok).To(BeTrue(), "missing definition %s", m.defName)
				Expect(defNode["properties"]).To(Equal(subSchema["properties"]), "properties mismatch for %s", m.defName)
			}
		})

		It("keeps charts/spire-nested subchart definitions in sync with subchart schemas", func() {
			nestedBytes, err := os.ReadFile("../../charts/spire-nested/values.schema.json")
			Expect(err).Should(Succeed())
			var nestedSchema map[string]any
			Expect(json.Unmarshal(nestedBytes, &nestedSchema)).Should(Succeed())
			defs := nestedSchema["definitions"].(map[string]any)

			nestedMappings := []struct {
				subchartPath string
				defName      string
			}{
				{"../../charts/spire-lib", "spireLibValues"},
				{"../../charts/spire/charts/spire-server", "spireServerValues"},
				{"../../charts/spire/charts/spire-agent", "spireAgentValues"},
				{"../../charts/spire/charts/spiffe-csi-driver", "spiffeCSIDriverValues"},
				{"../../charts/spire/charts/spiffe-oidc-discovery-provider", "spiffeOIDCDiscoveryProviderValues"},
				{"../../charts/spire/charts/tornjak-frontend", "tornjakFrontendValues"},
				{"../../charts/spire-identity-exchange", "spireIdentityExchangeValues"},
				{"../../charts/spire-ha-agent", "spireHAAgentValues"},
			}

			for _, m := range nestedMappings {
				subBytes, err := os.ReadFile(filepath.Join(m.subchartPath, "values.schema.json"))
				Expect(err).Should(Succeed())
				var subSchema map[string]any
				Expect(json.Unmarshal(subBytes, &subSchema)).Should(Succeed())

				defNode, ok := defs[m.defName].(map[string]any)
				Expect(ok).To(BeTrue(), "missing definition %s", m.defName)
				Expect(defNode["properties"]).To(Equal(subSchema["properties"]), "properties mismatch for %s", m.defName)
			}
		})
	})

	Describe("CI, Example, and Integration values files", func() {
		spireValuesFiles := []string{
			"../../charts/spire/ci/external-mysql-values.yaml",
			"../../charts/spire/ci/external-postgres-values.yaml",
			"../../charts/spire/ci/extras-values.yaml",
			"../../charts/spire/ci/federation-bundle-endpoint-values.yaml",
			"../../charts/spire/ci/namespace-override-values-skip.yaml",
			"../../charts/spire/ci/no-spire-controller-manager-values.yaml",
			"../../charts/spire/ci/oidc-values.yaml",
			"../../charts/spire/ci/prometheus-values.yaml",
			"../../charts/spire/ci/tornjak-values.yaml",
			"../../charts/spire/ci/upstream-authority-cert-manager-values.yaml",
			"../../charts/spire/ci/upstream-authority-disk-values.yaml",
			"../../examples/aws-kms-tags/values.yaml",
			"../../examples/cloud-sql-proxy-gcp/values.yaml",
			"../../examples/credentialcomposer-cel/values.yaml",
			"../../examples/external-mysql/values.yaml",
			"../../examples/external-postgresql/values.yaml",
			"../../examples/federation/a-values.yaml",
			"../../examples/federation/b-values.yaml",
			"../../examples/keycloak-config-cli-using-spire/spire-values.yaml",
			"../../examples/misc/values-node-pod-antiaffinity.yaml",
			"../../examples/mysql-using-spire/spire-values.yaml",
			"../../examples/openshift/values-ibm-cloud.yaml",
			"../../examples/spike/values.yaml",
			"../../examples/spire-plugins/node-agent-tpm/values.yaml",
			"../../examples/stateless-server/values.yaml",
			"../../examples/static-manifest-server/values.yaml",
			"../../examples/tornjak/values.yaml",
			"../../examples/tornjak/values-auth.yaml",
			"../../examples/tornjak/values-ingress.yaml",
			"../../examples/tpm-direct/values.yaml",
			"../../examples/tpm-direct/different-nodes.yaml",
			"../../examples/tpm-direct/same-nodes.yaml",
			"../../tests/integration/gatewayapi/values-expose-federation-https-spiffe-gateway-api.yaml",
			"../../tests/integration/gatewayapi/values-expose-federation-https-web-gateway-api.yaml",
			"../../tests/integration/gatewayapi/values-expose-spiffe-oidc-discovery-provider-gateway-api.yaml",
			"../../tests/integration/gatewayapi/values-expose-spire-server-gateway-api.yaml",
			"../../tests/integration/production/values-expose-federation-https-spiffe-ingress-nginx.yaml",
			"../../tests/integration/production/values-expose-federation-https-web-ingress-nginx.yaml",
			"../../tests/integration/production/values-expose-spiffe-oidc-discovery-provider-ingress-nginx.yaml",
			"../../tests/integration/production/values-expose-spire-server-ingress-nginx.yaml",
		}

		for _, file := range spireValuesFiles {
			file := file
			It(fmt.Sprintf("validates %s against charts/spire schema", file), func() {
				Expect(validateValuesFileAgainstChart(spireChart, file)).Should(Succeed())
			})
		}

		spireNestedValuesFiles := []string{
			"../../examples/nested-full/root-values.yaml",
			"../../examples/nested-full/child-values.yaml",
			"../../examples/nested-security/root-values.yaml",
			"../../examples/nested-security/child-values.yaml",
			"../../examples/bottom-turtle-ha/spire-values.yaml",
			"../../examples/bottom-turtle-ha/spire-identity-exchange-values.yaml",
			"../../tests/integration/spiffe-step-ssh/root-values.yaml",
		}

		for _, file := range spireNestedValuesFiles {
			file := file
			It(fmt.Sprintf("validates %s against charts/spire-nested schema", file), func() {
				Expect(validateValuesFileAgainstChart(spireNestedChart, file)).Should(Succeed())
			})
		}

		stepSSHValuesFiles := []string{
			"../../charts/spiffe-step-ssh/ci/default-values.yaml",
			"../../tests/integration/spiffe-step-ssh/ingress-values.yaml",
		}

		for _, file := range stepSSHValuesFiles {
			file := file
			It(fmt.Sprintf("validates %s against charts/spiffe-step-ssh schema", file), func() {
				Expect(validateValuesFileAgainstChart(stepSSHChart, file)).Should(Succeed())
			})
		}
	})

	Describe("Negative schema validation (rejecting invalid values)", func() {
		DescribeTable("rejects invalid values in charts/spire",
			func(valuesYAML string) {
				err := validateValuesAgainstChart(spireChart, valuesYAML)
				Expect(err).Should(HaveOccurred())
			},
			Entry("unknown top-level key", `
unknownTopLevelKey: true
`),
			Entry("unknown global.spire key", `
global:
  spire:
    unknownField: "foo"
`),
			Entry("invalid global.spire.ingressControllerType enum", `
global:
  spire:
    ingressControllerType: traefik
`),
			Entry("unknown key in spire-server", `
spire-server:
  deploymentType: deployment
`),
			Entry("unknown key in spire-agent", `
spire-agent:
  nonExistentOption: true
`),
			Entry("unknown key in aliased subchart upstream-spire-agent", `
upstream-spire-agent:
  nonExistentOption: true
`),
			Entry("unknown key in disabled subchart tornjak-frontend", `
tornjak-frontend:
  nonExistentOption: true
`),
			Entry("invalid spire-server.kind enum", `
spire-server:
  kind: daemonset
`),
			Entry("invalid spire-server.logLevel enum", `
spire-server:
  logLevel: trace
`),
			Entry("invalid spire-server.logFormat enum", `
spire-server:
  logFormat: xml
`),
			Entry("invalid spire-server.caKeyType enum", `
spire-server:
  caKeyType: ed25519
`),
			Entry("invalid spire-server.dataStore.sql.databaseType enum", `
spire-server:
  dataStore:
    sql:
      databaseType: oracle
`),
			Entry("invalid spire-server.persistence.type enum", `
spire-server:
  persistence:
    type: nfs
`),
			Entry("invalid spire-agent.rebootstrapMode enum", `
spire-agent:
  rebootstrapMode: sometimes
`),
			Entry("invalid spire-agent.kubeletAddress.mode enum", `
spire-agent:
  kubeletAddress:
    mode: invalid
`),
			Entry("invalid spiffe-oidc-discovery-provider.bundleSource enum", `
spiffe-oidc-discovery-provider:
  bundleSource: Secret
`),
			Entry("invalid image.pullPolicy enum", `
spire-server:
  image:
    pullPolicy: Sometimes
`),
			Entry("out-of-range port (0) on spire-agent.server.port", `
spire-agent:
  server:
    port: 0
`),
			Entry("out-of-range port (70000) on spire-server.service.port", `
spire-server:
  service:
    port: 70000
`),
			Entry("negative livenessProbe.initialDelaySeconds", `
spire-agent:
  livenessProbe:
    initialDelaySeconds: -1
`),
			Entry("zero livenessProbe.periodSeconds", `
spire-agent:
  livenessProbe:
    periodSeconds: 0
`),
			Entry("invalid securityContext property", `
spire-server:
  securityContext:
    runAsRoot: true
`),
			Entry("invalid podSecurityContext property", `
spire-server:
  podSecurityContext:
    privileged: true
`),
			Entry("invalid resources property", `
spire-server:
  resources:
    cpu: 100m
`),
			Entry("invalid affinity property", `
spire-server:
  affinity:
    invalidAffinity: {}
`),
			Entry("invalid daemonset updateStrategy type (Recreate)", `
spire-agent:
  updateStrategy:
    type: Recreate
`),
			Entry("invalid tolerations operator", `
spire-agent:
  tolerations:
    - key: foo
      operator: InvalidOp
`),
			Entry("invalid imagePullSecrets item (string instead of object)", `
spire-server:
  imagePullSecrets:
    - my-secret
`),
			Entry("invalid imagePullSecrets item (missing name)", `
spire-server:
  imagePullSecrets:
    - {}
`),
			Entry("invalid extraEnv item (missing name)", `
spire-server:
  extraEnv:
    - value: bar
`),
			Entry("invalid extraVolumeMounts item (missing mountPath)", `
spire-server:
  extraVolumeMounts:
    - name: foo
`),
			Entry("invalid extraVolumes item (unknown volume source)", `
spire-server:
  extraVolumes:
    - name: foo
      unknownVolumeType: {}
`),
			Entry("invalid topologySpreadConstraints item (missing required fields)", `
spire-server:
  topologySpreadConstraints:
    - maxSkew: 1
`),
			Entry("invalid hostAliases item (missing hostnames)", `
spire-agent:
  hostAliases:
    - ip: 127.0.0.1
`),
			Entry("invalid initContainers item (missing name)", `
spire-server:
  initContainers:
    - image: busybox
`),
			Entry("invalid customPlugins entry (missing plugin_cmd and plugin_checksum)", `
spire-server:
  customPlugins:
    nodeAttestor:
      tpm:
        plugin_data: {}
`),
			Entry("invalid controllerManager.identities.clusterSPIFFEIDs entry property", `
spire-server:
  controllerManager:
    identities:
      clusterSPIFFEIDs:
        my-id:
          unknownProperty: true
`),
			Entry("invalid controllerManager.identities.clusterSPIFFEIDs entry type", `
spire-server:
  controllerManager:
    identities:
      clusterSPIFFEIDs:
        my-id:
          type: unknown-type
`),
			Entry("invalid kubeConfigs entry property", `
spire-server:
  kubeConfigs:
    clustera:
      invalidKey: foo
`),
			Entry("invalid spire-agent.agents override property", `
spire-agent:
  agents:
    tpm:
      unknownAgentProperty: true
`),
		)

		DescribeTable("rejects invalid values in charts/spire-nested",
			func(valuesYAML string) {
				err := validateValuesAgainstChart(spireNestedChart, valuesYAML)
				Expect(err).Should(HaveOccurred())
			},
			Entry("unknown tag in tags", `
tags:
  unknownTag: true
`),
			Entry("unknown property in root-spire-server", `
root-spire-server:
  controllerManager:
    externalControllerManagers:
      enabled: true
`),
			Entry("invalid mode in spire-ha-agent", `
spire-ha-agent:
  mode: invalid
`),
			Entry("invalid plugin in spire-identity-exchange-bottom-turtle-ha-a", `
spire-identity-exchange-bottom-turtle-ha-a:
  auth:
    plugins:
      custom:
        plugin: invalid_plugin
`),
		)
	})
})
