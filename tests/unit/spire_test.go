package unit_test

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	helmchart "helm.sh/helm/v3/pkg/chart"
	helmloader "helm.sh/helm/v3/pkg/chart/loader"
	helmutil "helm.sh/helm/v3/pkg/chartutil"
	helmengine "helm.sh/helm/v3/pkg/engine"
	corev1 "k8s.io/api/core/v1"
	yamlutil "k8s.io/apimachinery/pkg/util/yaml"
)

type renderedWebhook struct {
	Name          string `json:"name"`
	FailurePolicy string `json:"failurePolicy"`
}

type renderedDocument struct {
	Kind     string `json:"kind"`
	Metadata struct {
		Annotations map[string]string `json:"annotations"`
	} `json:"metadata"`
	Spec struct {
		Template struct {
			Spec struct {
				Containers []struct {
					Args []string `json:"args"`
				} `json:"containers"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
	Webhooks []renderedWebhook `json:"webhooks"`
}

func decodeRenderedDocuments(rendered string) ([]renderedDocument, error) {
	decoder := yamlutil.NewYAMLOrJSONDecoder(strings.NewReader(rendered), 4096)
	var documents []renderedDocument
	for {
		var document renderedDocument
		err := decoder.Decode(&document)
		if err == io.EOF {
			return documents, nil
		}
		if err != nil {
			return nil, err
		}
		if document.Kind != "" {
			documents = append(documents, document)
		}
	}
}

func patchWebhookNames(job renderedDocument) ([]string, error) {
	for _, container := range job.Spec.Template.Spec.Containers {
		for index, arg := range container.Args {
			if arg != "-p" || index+1 >= len(container.Args) {
				continue
			}
			var patch struct {
				Webhooks []renderedWebhook `json:"webhooks"`
			}
			if err := json.Unmarshal([]byte(container.Args[index+1]), &patch); err != nil {
				return nil, err
			}
			names := make([]string, 0, len(patch.Webhooks))
			for _, webhook := range patch.Webhooks {
				names = append(names, webhook.Name)
			}
			return names, nil
		}
	}
	return nil, nil
}

func ValueStringRender(chart *helmchart.Chart, values string) (map[string]string, error) {
	v, err := helmutil.ReadValues([]byte(values))
	if err != nil {
		return nil, err
	}
	merged, err := helmutil.CoalesceValues(chart, v)
	if err != nil {
		return nil, err
	}
	testChart := *chart
	testChart.Values = merged

	var activeDeps []*helmchart.Chart
        for _, dep := range testChart.Dependencies() {
                if dep.Name() != "spire-identity-exchange" {
                        activeDeps = append(activeDeps, dep)
                }
        }
        testChart.SetDependencies(activeDeps...)

	ro := helmutil.ReleaseOptions{Name: "spire", Namespace: "spire-server", Revision: 1, IsUpgrade: false, IsInstall: true}
	v, err = helmutil.ToRenderValues(&testChart, merged, ro, helmutil.DefaultCapabilities)
	if err != nil {
		return nil, err
	}
	objs, err := helmengine.Render(&testChart, v)
	return objs, err
}

// podContainers lists the init containers, then the containers, of every workload in rendered.
func podContainers(rendered string) []corev1.Container {
	var containers []corev1.Container
	_, workloads := decodeAll(map[string]string{"workloads.yaml": rendered}, nil)
	for _, w := range workloads {
		containers = append(containers, w.Spec.Template.Spec.InitContainers...)
		containers = append(containers, w.Spec.Template.Spec.Containers...)
	}
	return containers
}

// addedCapabilities lists the capabilities container adds in any workload in rendered.
func addedCapabilities(rendered, container string) []string {
	var adds []string
	for _, c := range podContainers(rendered) {
		if c.Name == container && c.SecurityContext != nil && c.SecurityContext.Capabilities != nil {
			for _, add := range c.SecurityContext.Capabilities.Add {
				adds = append(adds, string(add))
			}
		}
	}
	return adds
}

func renderedServerPlugin(objs map[string]string, kind, name string) map[string]any {
	var configMap struct {
		Data map[string]string `json:"data"`
	}
	rendered := objs["spire/charts/spire-server/templates/configmap.yaml"]
	Expect(yamlutil.NewYAMLOrJSONDecoder(strings.NewReader(rendered), 4096).Decode(&configMap)).Should(Succeed())
	var config map[string]any
	Expect(json.Unmarshal([]byte(configMap.Data["server.conf"]), &config)).Should(Succeed())
	for _, p := range config["plugins"].(map[string]any)[kind].([]any) {
		if data, ok := p.(map[string]any)[name]; ok {
			return data.(map[string]any)["plugin_data"].(map[string]any)
		}
	}
	Fail(fmt.Sprintf("plugin %s %s not found", kind, name))
	return nil
}

// renderedConf returns a subchart's JSON config file, such as agent.conf, from its configmap.
func renderedConf(objs map[string]string, subchart, file string) map[string]any {
	var configMap struct {
		Data map[string]string `json:"data"`
	}
	decoder := yamlutil.NewYAMLOrJSONDecoder(strings.NewReader(objs["spire/charts/"+subchart+"/templates/configmap.yaml"]), 4096)
	for configMap.Data[file] == "" {
		Expect(decoder.Decode(&configMap)).Should(Succeed())
	}
	var config map[string]any
	Expect(json.Unmarshal([]byte(configMap.Data[file]), &config)).Should(Succeed())
	return config
}

var _ = Describe("Spire", func() {
	chart, err := helmloader.Load("../../charts/spire")
	Expect(err).Should(Succeed())
	Describe("spire-server.jwtKeyType", func() {
		DescribeTable("renders the JWT key override without changing the CA key type", func(values, caKeyType, jwtKeyType string) {
			objs, err := ValueStringRender(chart, values)
			Expect(err).Should(Succeed())
			var configMap struct {
				Data map[string]string `json:"data"`
			}
			rendered := objs["spire/charts/spire-server/templates/configmap.yaml"]
			Expect(yamlutil.NewYAMLOrJSONDecoder(strings.NewReader(rendered), 4096).Decode(&configMap)).Should(Succeed())
			var config struct {
				Server map[string]any `json:"server"`
			}
			Expect(json.Unmarshal([]byte(configMap.Data["server.conf"]), &config)).Should(Succeed())
			if caKeyType == "" {
				Expect(config.Server).ShouldNot(HaveKey("ca_key_type"))
			} else {
				Expect(config.Server).Should(HaveKeyWithValue("ca_key_type", caKeyType))
			}
			if jwtKeyType == "" {
				Expect(config.Server).ShouldNot(HaveKey("jwt_key_type"))
			} else {
				Expect(config.Server).Should(HaveKeyWithValue("jwt_key_type", jwtKeyType))
			}
		},
			Entry("SPIRE defaults", "", "", ""),
			Entry("custom CA inheritance with an empty override", "spire-server:\n  caKeyType: ec-p384\n  jwtKeyType: \"\"", "ec-p384", ""),
			Entry("independent JWT key type", "spire-server:\n  caKeyType: rsa-4096\n  jwtKeyType: ec-p256", "rsa-4096", "ec-p256"),
		)
	})
	Describe("tlsConfig", func() {
		tlsConfig := func(values, subchart, file, section string) (map[string]any, bool) {
			objs, err := ValueStringRender(chart, values)
			Expect(err).Should(Succeed())
			var configMap struct {
				Data map[string]string `json:"data"`
			}
			rendered := objs["spire/charts/"+subchart+"/templates/configmap.yaml"]
			decoder := yamlutil.NewYAMLOrJSONDecoder(strings.NewReader(rendered), 4096)
			for configMap.Data[file] == "" {
				Expect(decoder.Decode(&configMap)).Should(Succeed())
			}
			var config map[string]map[string]any
			Expect(json.Unmarshal([]byte(configMap.Data[file]), &config)).Should(Succeed())
			tls, ok := config[section]["tls_config"].(map[string]any)
			return tls, ok
		}
		DescribeTable("is left out by default", func(subchart, file, section string) {
			_, ok := tlsConfig("", subchart, file, section)
			Expect(ok).Should(BeFalse())
		},
			Entry("server", "spire-server", "server.conf", "server"),
			Entry("agent", "spire-agent", "agent.conf", "agent"),
		)
		DescribeTable("renders every setting given", func(subchart, file, section string) {
			tls, ok := tlsConfig(subchart+`:
  tlsConfig:
    minTLSVersion: VersionTLS12
    cipherSuites:
      - TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256
    curvePreferences:
      - X25519MLKEM768
      - X25519
`, subchart, file, section)
			Expect(ok).Should(BeTrue())
			Expect(tls).Should(Equal(map[string]any{
				"min_tls_version":   "VersionTLS12",
				"cipher_suites":     []any{"TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256"},
				"curve_preferences": []any{"X25519MLKEM768", "X25519"},
			}))
		},
			Entry("server", "spire-server", "server.conf", "server"),
			Entry("agent", "spire-agent", "agent.conf", "agent"),
		)
		DescribeTable("renders only the settings given", func(subchart, file, section string) {
			tls, ok := tlsConfig(subchart+`:
  tlsConfig:
    minTLSVersion: VersionTLS13
`, subchart, file, section)
			Expect(ok).Should(BeTrue())
			Expect(tls).Should(Equal(map[string]any{"min_tls_version": "VersionTLS13"}))
		},
			Entry("server", "spire-server", "server.conf", "server"),
			Entry("agent", "spire-agent", "agent.conf", "agent"),
		)
	})
	Describe("telemetry.prometheus.tls", func() {
		DescribeTable("renders the Prometheus TLS block", func(component, confKey, tlsValues string, expected any) {
			values := fmt.Sprintf("%s:\n  telemetry:\n    prometheus:\n      enabled: true\n%s", component, tlsValues)
			objs, err := ValueStringRender(chart, values)
			Expect(err).Should(Succeed())
			var configMap struct {
				Data map[string]string `json:"data"`
			}
			decoder := yamlutil.NewYAMLOrJSONDecoder(strings.NewReader(objs["spire/charts/"+component+"/templates/configmap.yaml"]), 4096)
			for configMap.Data[confKey] == "" {
				Expect(decoder.Decode(&configMap)).Should(Succeed())
			}
			var config struct {
				Telemetry []struct {
					Prometheus []map[string]any `json:"Prometheus"`
				} `json:"telemetry"`
			}
			Expect(json.Unmarshal([]byte(configMap.Data[confKey]), &config)).Should(Succeed())
			Expect(config.Telemetry).Should(HaveLen(1))
			Expect(config.Telemetry[0].Prometheus).Should(HaveLen(1))
			prom := config.Telemetry[0].Prometheus[0]
			if expected == nil {
				Expect(prom).ShouldNot(HaveKey("tls"))
			} else {
				Expect(prom).Should(HaveKeyWithValue("tls", expected))
			}
		},
			Entry("server default", "spire-server", "server.conf", "", nil),
			Entry("agent default", "spire-agent", "agent.conf", "", nil),
			Entry("server SVID with allowlist", "spire-server", "server.conf",
				"      tls:\n        mode: spireSVID\n        authorizedSPIFFEIDs: [spiffe://example.org/ns/otel/sa/otel]",
				[]any{map[string]any{"use_spire_svid": true, "authorized_spiffe_ids": []any{"spiffe://example.org/ns/otel/sa/otel"}}}),
			Entry("agent SVID without allowlist", "spire-agent", "agent.conf",
				"      tls:\n        mode: spireSVID",
				[]any{map[string]any{"use_spire_svid": true}}),
		)
	})
	Describe("spire-server.upstream.cert-manager", func() {
		It("issuerName when set is passed through", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  upstreamAuthority:
    certManager:
      enabled: true
      issuerName: abc123
`)
			Expect(err).Should(Succeed())
			notes := objs["spire/charts/spire-server/templates/configmap.yaml"]
			Expect(notes).Should(ContainSubstring("abc123"))
		})
	})
	Describe("spire-server.customPlugin.tpm", func() {
		It("plugin set ok", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  customPlugins:
    nodeAttestor:
      tpm:
        plugin_cmd: /bin/tpm_attestor_server
        plugin_checksum: 97442358ae946e3fb8f2464432b8c23efdc0b5d44ec1eea27babe59ef646cc2f
        plugin_data: {}
`)
			Expect(err).Should(Succeed())
			notes := objs["spire/charts/spire-server/templates/configmap.yaml"]
			Expect(notes).Should(ContainSubstring("tpm"))
		})
	})
	Describe("spire-server.unsupportedBuiltInPlugins", func() {
		It("plugin set ok", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  unsupportedBuiltInPlugins:
    nodeAttestor:
      join_token:
        plugin_data: {}
`)
			Expect(err).Should(Succeed())
			notes := objs["spire/charts/spire-server/templates/configmap.yaml"]
			Expect(notes).Should(ContainSubstring("join_token"))
		})
	})
	Describe("spire-server.keyManager.aws_kms", func() {
		It("plugin set ok", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  keyManager:
    awsKMS:
      enabled: true
      region: us-west-2
      plugin_data: {}
      keyIdentifierValue:
        enabled: true
        identifier: server-a
    disk:
      enabled: false
`)
			Expect(err).Should(Succeed())
			notes := objs["spire/charts/spire-server/templates/configmap.yaml"]
			Expect(notes).Should(ContainSubstring("\"aws_kms\": {"))
			Expect(notes).ShouldNot(ContainSubstring("enable_tag_based_key_discovery"))
		})
		It("tag-based key discovery set ok", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  keyManager:
    awsKMS:
      enabled: true
      region: us-west-2
      enableTagBasedKeyDiscovery: true
      keyIdentifierValue:
        enabled: true
        identifier: server-a
    disk:
      enabled: false
`)
			Expect(err).Should(Succeed())
			notes := objs["spire/charts/spire-server/templates/configmap.yaml"]
			Expect(notes).Should(ContainSubstring("\"aws_kms\": {"))
			Expect(notes).Should(ContainSubstring("\"enable_tag_based_key_discovery\": true"))
		})
	})
	Describe("spire-server.keyManager.awsKMS.replicaRegions", func() {
		base := `
spire-server:
  keyManager:
    disk:
      enabled: false
    awsKMS:
      enabled: true
      region: us-east-1
      keyIdentifierValue:
        enabled: true
        identifier: server-a
`
		It("leaves replica_regions out by default", func() {
			objs, err := ValueStringRender(chart, base)
			Expect(err).Should(Succeed())
			Expect(renderedServerPlugin(objs, "KeyManager", "aws_kms")).ShouldNot(HaveKey("replica_regions"))
		})
		It("renders replica_regions", func() {
			objs, err := ValueStringRender(chart, base+"      replicaRegions: [us-west-2, eu-west-1]\n")
			Expect(err).Should(Succeed())
			Expect(renderedServerPlugin(objs, "KeyManager", "aws_kms")).Should(HaveKeyWithValue("replica_regions", []any{"us-west-2", "eu-west-1"}))
		})
		It("rejects the primary region as a replica", func() {
			_, err := ValueStringRender(chart, base+"      replicaRegions: [us-east-1]\n")
			Expect(err).Should(MatchError(ContainSubstring("must not include the primary region us-east-1")))
		})
	})
	Describe("spiffe-oidc-discovery-provider.config.spiffeBundleEndpoint.enabled", func() {
		conf := func(values string) map[string]any {
			objs, err := ValueStringRender(chart, values)
			Expect(err).Should(Succeed())
			return renderedConf(objs, "spiffe-oidc-discovery-provider", "oidc-discovery-provider.conf")
		}
		It("is off by default", func() {
			Expect(conf("")).ShouldNot(HaveKey("enable_spiffe_bundle_endpoint"))
		})
		It("turns on the /spiffe/bundle endpoint", func() {
			Expect(conf("spiffe-oidc-discovery-provider:\n  config:\n    spiffeBundleEndpoint:\n      enabled: true\n")).Should(HaveKeyWithValue("enable_spiffe_bundle_endpoint", true))
		})
	})
	Describe("spire-agent.allowPIDFDUIDGIDMismatch", func() {
		It("is off by default", func() {
			objs, err := ValueStringRender(chart, "")
			Expect(err).Should(Succeed())
			Expect(renderedConf(objs, "spire-agent", "agent.conf")["agent"]).ShouldNot(HaveKey("allow_pidfd_uid_gid_mismatch"))
		})
		It("renders allow_pidfd_uid_gid_mismatch", func() {
			objs, err := ValueStringRender(chart, "spire-agent:\n  allowPIDFDUIDGIDMismatch: true\n")
			Expect(err).Should(Succeed())
			Expect(renderedConf(objs, "spire-agent", "agent.conf")["agent"]).Should(HaveKeyWithValue("allow_pidfd_uid_gid_mismatch", true))
		})
		It("rejects it with the unix workload attestor", func() {
			_, err := ValueStringRender(chart, "spire-agent:\n  allowPIDFDUIDGIDMismatch: true\n  workloadAttestors:\n    unix:\n      enabled: true\n")
			Expect(err).Should(MatchError(ContainSubstring("unsafe with workloadAttestors.unix")))
		})
	})
	Describe("spire-server.telemetry.prometheus.host", func() {
		host := func(values string) any {
			objs, err := ValueStringRender(chart, "spire-server:\n  telemetry:\n    prometheus:\n      enabled: true\n"+values)
			Expect(err).Should(Succeed())
			telemetry := renderedConf(objs, "spire-server", "server.conf")["telemetry"].([]any)
			prom := telemetry[0].(map[string]any)["Prometheus"].([]any)
			return prom[0].(map[string]any)["host"]
		}
		It("listens on all IPv4 addresses by default", func() {
			Expect(host("")).Should(Equal("0.0.0.0"))
		})
		It("accepts an IPv6 host", func() {
			Expect(host("      host: \"::\"\n")).Should(Equal("::"))
		})
	})
	Describe("spire-server.keyManager.awsKMS checks", func() {
		base := "spire-server:\n  keyManager:\n    disk:\n      enabled: false\n    awsKMS:\n      enabled: true\n      region: us-west-2\n"
		It("requires a key identifier option", func() {
			_, err := ValueStringRender(chart, base)
			Expect(err).Should(MatchError(ContainSubstring("Enable one of keyManager.awsKMS keyIdentifierFile or keyIdentifierValue")))
		})
		It("warns when keyIdentifierFile has no persistence", func() {
			file := base + "      keyIdentifierFile:\n        enabled: true\n"
			objs, err := ValueStringRender(chart, file)
			Expect(err).Should(Succeed())
			Expect(objs["spire/templates/NOTES.txt"]).ShouldNot(ContainSubstring("keyManager.awsKMS.keyIdentifierFile is set"))
			objs, err = ValueStringRender(chart, file+"  persistence:\n    type: emptyDir\n")
			Expect(err).Should(Succeed())
			Expect(objs["spire/templates/NOTES.txt"]).Should(ContainSubstring("keyManager.awsKMS.keyIdentifierFile is set with persistence.type emptyDir"))
		})
		It("accepts the key policy as YAML", func() {
			objs, err := ValueStringRender(chart, base+"      keyIdentifierFile:\n        enabled: true\n      keyPolicy:\n        policy:\n          Version: \"2012-10-17\"\n")
			Expect(err).Should(Succeed())
			Expect(objs["spire/charts/spire-server/templates/aws-kms-configmap.yaml"]).Should(ContainSubstring(`"Version": "2012-10-17"`))
			Expect(objs["spire/charts/spire-server/templates/server-resource.yaml"]).Should(ContainSubstring("name: aws-kms-key-policy"))
		})
		It("accepts the key policy as a JSON string", func() {
			objs, err := ValueStringRender(chart, base+"      keyIdentifierFile:\n        enabled: true\n      keyPolicy:\n        policy: '{\"Version\": \"2012-10-17\"}'\n")
			Expect(err).Should(Succeed())
			Expect(objs["spire/charts/spire-server/templates/aws-kms-configmap.yaml"]).Should(ContainSubstring(`{"Version": "2012-10-17"}`))
		})
	})
	Describe("spire-server.UpstreamAuthority.aws_pca", func() {
		It("plugin set ok", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  upstreamAuthority:
    awsPCA:
      enabled: true
      region: us-west-2
      plugin_data: {}
`)
			Expect(err).Should(Succeed())
			notes := objs["spire/charts/spire-server/templates/configmap.yaml"]
			Expect(notes).Should(ContainSubstring("\"aws_pca\": {"))
		})
	})
	Describe("spire-server.UpstreamAuthority.ejbca", func() {
		It("plugin set ok", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  upstreamAuthority:
    ejbca:
      enabled: true
      hostname: ejbca.example.org:8443
      caName: SpireIntermediateCA
      endEntityProfileName: SpireEEP
      certificateProfileName: SpireIntermediateCACP
      secret:
        data:
          caCert: dummy-ca
`)
			Expect(err).Should(Succeed())
			notes := objs["spire/charts/spire-server/templates/configmap.yaml"]
			Expect(notes).Should(ContainSubstring("\"ejbca\": {"))
			Expect(notes).Should(ContainSubstring("SpireIntermediateCA"))
			Expect(notes).Should(ContainSubstring("ca_cert_path"))
		})
	})
	Describe("grafanaDashboards", func() {
		It("renders the bundled dashboard when enabled", func() {
			objs, err := ValueStringRender(chart, `
grafanaDashboards:
  spireServer:
    enabled: true
`)
			Expect(err).Should(Succeed())
			Expect(objs["spire/templates/grafana-dashboard.yaml"]).Should(ContainSubstring(`"uid": "uid_spire_dashboard"`))
			Expect(objs["spire/templates/grafana-dashboard.yaml"]).Should(ContainSubstring(`"legendFormat": "{{version}}"`))
			Expect(objs["spire/templates/grafana-dashboard.yaml"]).Should(ContainSubstring(`"name": "server"`))
			Expect(objs["spire/templates/grafana-dashboard.yaml"]).Should(ContainSubstring(`spire_server_started{spire_server=~\"$server\"}`))
		})
		It("renders from spire-nested in haAgentCommon mode", func() {
			nested, err := helmloader.Load("../../charts/spire-nested")
			Expect(err).Should(Succeed())
			objs, err := ValueStringRender(nested, `
tags:
  haAgentCommon: true
grafanaDashboards:
  spireServer:
    enabled: true
`)
			Expect(err).Should(Succeed())
			Expect(objs["spire-nested/templates/grafana-dashboard.yaml"]).Should(ContainSubstring(`"uid": "uid_spire_dashboard"`))
		})
	})
	Describe("spire-agent.workloadAttestors.k8s.sigstore", func() {
		It("omits sigstore by default", func() {
			objs, err := ValueStringRender(chart, ``)
			Expect(err).Should(Succeed())
			Expect(objs["spire/charts/spire-agent/templates/configmap.yaml"]).ShouldNot(ContainSubstring("sigstore"))
			Expect(objs["spire/charts/spire-agent/templates/daemonset.yaml"]).ShouldNot(ContainSubstring("DOCKER_CONFIG"))
		})
		It("mounts the pod pull secret for registry auth", func() {
			objs, err := ValueStringRender(chart, `
spire-agent:
  imagePullSecrets:
    - name: regcred
  workloadAttestors:
    k8s:
      sigstore:
        enabled: true
        registryAuth:
          mode: podPullSecret
`)
			Expect(err).Should(Succeed())
			ds := objs["spire/charts/spire-agent/templates/daemonset.yaml"]
			Expect(ds).Should(ContainSubstring("DOCKER_CONFIG"))
			Expect(ds).Should(ContainSubstring(`secretName: "regcred"`))
		})
		It("mounts the named pull secret", func() {
			objs, err := ValueStringRender(chart, `
spire-agent:
  imagePullSecrets:
    - name: regcred
  workloadAttestors:
    k8s:
      sigstore:
        enabled: true
        registryAuth:
          mode: pullSecret
          pullSecret: sigstore-cred
`)
			Expect(err).Should(Succeed())
			Expect(objs["spire/charts/spire-agent/templates/daemonset.yaml"]).Should(ContainSubstring(`secretName: "sigstore-cred"`))
		})
		It("rejects an unknown registry auth mode", func() {
			_, err := ValueStringRender(chart, `
spire-agent:
  workloadAttestors:
    k8s:
      sigstore:
        enabled: true
        registryAuth:
          mode: bogus
`)
			Expect(err).Should(MatchError(ContainSubstring("registryAuth.mode")))
		})
	})
	Describe("spire-server.nodeAttestor.x509POP.hashAlgorithm", func() {
		It("sets the x509pop hash algorithm", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  nodeAttestor:
    x509POP:
      enabled: true
      hashAlgorithm: sha384
`)
			Expect(err).Should(Succeed())
			Expect(renderedServerPlugin(objs, "NodeAttestor", "x509pop")).Should(HaveKeyWithValue("hash_algorithm", "sha384"))
		})
		It("rejects an unknown x509pop hash algorithm", func() {
			_, err := ValueStringRender(chart, `
spire-server:
  nodeAttestor:
    x509POP:
      enabled: true
      hashAlgorithm: SHA384
`)
			Expect(err).Should(MatchError(ContainSubstring("hashAlgorithm must be sha256 or sha384")))
		})
	})
	Describe("spire-server.bundlePublisher.k8sClusterTrustBundle", func() {
		roles := func(objs map[string]string) string {
			return objs["spire/charts/spire-server/templates/roles.yaml"]
		}
		bundleName := func(objs map[string]string) any {
			data := renderedServerPlugin(objs, "BundlePublisher", "k8s_clustertrustbundle")
			clusters := data["clusters"].([]any)
			Expect(clusters).Should(HaveLen(1))
			return clusters[0].(map[string]any)["chart-internal"].(map[string]any)["cluster_trust_bundle_name"]
		}
		It("names the ClusterTrustBundle after the controller manager className", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  bundlePublisher:
    k8sClusterTrustBundle:
      enabled: true
`)
			Expect(err).Should(Succeed())
			data := renderedServerPlugin(objs, "BundlePublisher", "k8s_clustertrustbundle")
			Expect(data["clusters"]).Should(Equal([]any{map[string]any{
				"chart-internal": map[string]any{"cluster_trust_bundle_name": "spire-server-spire"},
			}}))
			Expect(roles(objs)).Should(ContainSubstring(`name: "spire-clustertrustbundle:spire-server-spire"`))
			Expect(roles(objs)).Should(ContainSubstring(`resourceNames: ["spire-server-spire"]`))
			Expect(roles(objs)).ShouldNot(ContainSubstring("signers"))
		})
		It("follows controllerManager.className", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  controllerManager:
    className: blue
  bundlePublisher:
    k8sClusterTrustBundle:
      enabled: true
`)
			Expect(err).Should(Succeed())
			Expect(bundleName(objs)).Should(Equal("blue"))
		})
		It("prefixes the name with the signer and grants attest on it", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  bundlePublisher:
    k8sClusterTrustBundle:
      enabled: true
      signerName: example.org/spire
`)
			Expect(err).Should(Succeed())
			data := renderedServerPlugin(objs, "BundlePublisher", "k8s_clustertrustbundle")
			Expect(data["clusters"]).Should(Equal([]any{map[string]any{
				"chart-internal": map[string]any{
					"cluster_trust_bundle_name": "example.org:spire:spire-server-spire",
					"signer_name":               "example.org/spire",
				},
			}}))
			Expect(roles(objs)).Should(ContainSubstring(`name: "spire-clustertrustbundle:example.org:spire:spire-server-spire"`))
			Expect(roles(objs)).Should(ContainSubstring(`resourceNames: ["example.org:spire:spire-server-spire"]`))
			Expect(roles(objs)).Should(ContainSubstring(`resourceNames: ["example.org/spire"]`))
			Expect(roles(objs)).Should(ContainSubstring("attest"))
		})
		It("uses the name override after the signer prefix", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  bundlePublisher:
    k8sClusterTrustBundle:
      enabled: true
      name: shared
      signerName: example.org/spire
`)
			Expect(err).Should(Succeed())
			Expect(bundleName(objs)).Should(Equal("example.org:spire:shared"))
			Expect(roles(objs)).Should(ContainSubstring(`name: "spire-clustertrustbundle:example.org:spire:shared"`))
		})
		It("rejects a name that is not a valid ClusterTrustBundle name", func() {
			_, err := ValueStringRender(chart, `
spire-server:
  bundlePublisher:
    k8sClusterTrustBundle:
      enabled: true
      name: example.org:spire:bundle
`)
			Expect(err).Should(MatchError(ContainSubstring("signer prefix is added for you")))
		})
		It("accepts a signer with a dotted path", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  bundlePublisher:
    k8sClusterTrustBundle:
      enabled: true
      signerName: spire.example.org/spire-server.main
`)
			Expect(err).Should(Succeed())
			Expect(bundleName(objs)).Should(Equal("spire.example.org:spire-server.main:spire-server-spire"))
		})
		It("rejects signer names Kubernetes does not accept", func() {
			for _, signer := range []string{
				"spire",                                // no '/'
				"example.org/a/b",                      // more than one '/'
				"example/spire",                        // single label domain
				"Example.org/spire",                    // uppercase
				"example.org/",                         // empty path
				"example.org/Spire",                    // uppercase path
				"prod_eu.example.org/ca",               // underscore
				strings.Repeat("a", 64) + ".org/spire", // label over 63
			} {
				_, err := ValueStringRender(chart, `
spire-server:
  bundlePublisher:
    k8sClusterTrustBundle:
      enabled: true
      signerName: "`+signer+`"
`)
				Expect(err).Should(MatchError(ContainSubstring("signerName must be")), signer)
			}
		})
		Context("in spire-nested", func() {
			nestedValues := `
tags:
  nestedRoot: true
root-spire-server:
  bundlePublisher:
    k8sClusterTrustBundle:
      enabled: true
internal-spire-server:
  bundlePublisher:
    k8sClusterTrustBundle:
      enabled: true
external-spire-server:
  enabled: true
  bundlePublisher:
    k8sClusterTrustBundle:
      enabled: true
`
			// Aliases and tags only apply once dependencies are processed, as helm does.
			nestedRender := func(values string) (map[string]string, error) {
				nested, err := helmloader.Load("../../charts/spire-nested")
				Expect(err).Should(Succeed())
				v, err := helmutil.ReadValues([]byte(values))
				Expect(err).Should(Succeed())
				Expect(helmutil.ProcessDependenciesWithMerge(nested, v)).Should(Succeed())
				return ValueStringRender(nested, values)
			}
			bundleNames := func(objs map[string]string) []string {
				var names []string
				for _, alias := range []string{"root-spire-server", "internal-spire-server", "external-spire-server"} {
					roles := objs["spire-nested/charts/"+alias+"/templates/roles.yaml"]
					for _, line := range strings.Split(roles, "\n") {
						if strings.Contains(line, `name: "spire-clustertrustbundle:`) {
							names = append(names, strings.TrimSpace(line))
							break
						}
					}
				}
				return names
			}
			It("gives each server its own ClusterTrustBundle by default", func() {
				objs, err := nestedRender(nestedValues)
				Expect(err).Should(Succeed())
				Expect(bundleNames(objs)).Should(Equal([]string{
					`name: "spire-clustertrustbundle:spire-mgmt-root-server"`,
					`name: "spire-clustertrustbundle:spire-server-spire"`,
					`name: "spire-clustertrustbundle:spire-mgmt-external-server"`,
				}))
			})
			It("rejects two servers publishing the same ClusterTrustBundle", func() {
				_, err := nestedRender(nestedValues + `
  controllerManager:
    className: spire-mgmt-root-server
`)
				Expect(err).Should(MatchError(ContainSubstring("would both publish the ClusterTrustBundle spire-mgmt-root-server")))
			})
		})
	})
	Describe("spire-server.bundlePublisher.externalK8sConfigMap.format", func() {
		It("names an oidc_jwks external bundle key bundle.jwks", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  kubeConfigs:
    other:
      kubeConfigBase64: e30=
  bundlePublisher:
    externalK8sConfigMap:
      defaults:
        format: oidc_jwks
`)
			Expect(err).Should(Succeed())
			Expect(objs["spire/charts/spire-server/templates/configmap.yaml"]).Should(ContainSubstring(`bundle.jwks`))
		})
	})
	Describe("spire-agent.workloadAttestors.k8s.kubeletFineGrainedAuthz", func() {
		It("grants nodes/proxy by default", func() {
			objs, err := ValueStringRender(chart, ``)
			Expect(err).Should(Succeed())
			roles := objs["spire/charts/spire-agent/templates/roles.yaml"]
			Expect(roles).Should(ContainSubstring("- nodes/proxy"))
			Expect(roles).ShouldNot(ContainSubstring("- nodes/pods"))
		})
		It("grants nodes/pods instead of nodes/proxy when enabled", func() {
			objs, err := ValueStringRender(chart, `
spire-agent:
  workloadAttestors:
    k8s:
      kubeletFineGrainedAuthz: true
`)
			Expect(err).Should(Succeed())
			roles := objs["spire/charts/spire-agent/templates/roles.yaml"]
			Expect(roles).Should(ContainSubstring("- nodes/pods"))
			Expect(roles).ShouldNot(ContainSubstring("nodes/proxy"))
		})
	})
	Describe("spire-agent.nodeAttestor.k8sPSAT.audience", func() {
		spireTokenSource := func(values string) map[string]any {
			objs, err := ValueStringRender(chart, values)
			Expect(err).Should(Succeed())
			var ds struct {
				Kind string `json:"kind"`
				Spec struct {
					Template struct {
						Spec struct {
							Volumes []struct {
								Name      string `json:"name"`
								Projected struct {
									Sources []struct {
										ServiceAccountToken map[string]any `json:"serviceAccountToken"`
									} `json:"sources"`
								} `json:"projected"`
							} `json:"volumes"`
						} `json:"spec"`
					} `json:"template"`
				} `json:"spec"`
			}
			decoder := yamlutil.NewYAMLOrJSONDecoder(strings.NewReader(objs["spire/charts/spire-agent/templates/daemonset.yaml"]), 4096)
			for ds.Kind == "" {
				Expect(decoder.Decode(&ds)).Should(Succeed())
			}
			for _, volume := range ds.Spec.Template.Spec.Volumes {
				if volume.Name == "spire-token" {
					Expect(volume.Projected.Sources).Should(HaveLen(1))
					return volume.Projected.Sources[0].ServiceAccountToken
				}
			}
			Fail("spire-token volume not rendered")
			return nil
		}
		It("defaults to spire-server", func() {
			Expect(spireTokenSource(``)).Should(HaveKeyWithValue("audience", "spire-server"))
		})
		It("uses the configured audience", func() {
			Expect(spireTokenSource(`
spire-agent:
  nodeAttestor:
    k8sPSAT:
      audience: spire-server-other
`)).Should(HaveKeyWithValue("audience", "spire-server-other"))
		})
		It("omits the audience when empty", func() {
			Expect(spireTokenSource(`
spire-agent:
  nodeAttestor:
    k8sPSAT:
      audience: ""
`)).ShouldNot(HaveKey("audience"))
		})
	})
	Describe("spire-agent.customPlugin.tpm", func() {
		It("plugin set ok", func() {
			objs, err := ValueStringRender(chart, `
spire-agent:
  nodeAttestor:
    k8sPSAT:
      enabled: false
  customPlugins:
    nodeAttestor:
      tpm:
        plugin_cmd: /bin/tpm_attestor_agent
        plugin_checksum: bb7be714c27452231a6c7764b65912ce0cdeb66ff2a2c688d3e88bd0bd17d138
        plugin_data: {}
`)
			Expect(err).Should(Succeed())
			notes := objs["spire/charts/spire-agent/templates/configmap.yaml"]
			Expect(notes).Should(ContainSubstring("tpm"))
		})
	})
	Describe("spire-server.unsupportedBuiltInPlugins", func() {
		It("plugin set ok", func() {
			objs, err := ValueStringRender(chart, `
spire-agent:
  nodeAttestor:
    k8sPSAT:
      enabled: false
  unsupportedBuiltInPlugins:
    nodeAttestor:
      join_token:
        plugin_data: {}
`)
			Expect(err).Should(Succeed())
			notes := objs["spire/charts/spire-agent/templates/configmap.yaml"]
			Expect(notes).Should(ContainSubstring("join_token"))
		})
	})
	Describe("spire-agent.agentSVIDKeyType", func() {
		It("omits agent_svid_key_type when unset", func() {
			objs, err := ValueStringRender(chart, "")
			Expect(err).Should(Succeed())
			cm := objs["spire/charts/spire-agent/templates/configmap.yaml"]
			Expect(cm).ShouldNot(ContainSubstring("agent_svid_key_type"))
		})
		It("sets agent_svid_key_type when configured", func() {
			objs, err := ValueStringRender(chart, `
spire-agent:
  agentSVIDKeyType: ec-p384
`)
			Expect(err).Should(Succeed())
			cm := objs["spire/charts/spire-agent/templates/configmap.yaml"]
			Expect(cm).Should(ContainSubstring(`"agent_svid_key_type": "ec-p384"`))
		})
		It("rejects invalid agentSVIDKeyType", func() {
			_, err := ValueStringRender(chart, `
spire-agent:
  agentSVIDKeyType: invalid-key
`)
			Expect(err).Should(HaveOccurred())
			Expect(err.Error()).Should(ContainSubstring("agentSVIDKeyType must be one of [rsa-2048, rsa-4096, ec-p256, ec-p384, ml-dsa-44, ml-dsa-65, ml-dsa-87], got: invalid-key"))
		})
	})
	Describe("spire-agent.workloadX509SVIDKeyType", func() {
		It("omits workload_x509_svid_key_type when unset", func() {
			objs, err := ValueStringRender(chart, "")
			Expect(err).Should(Succeed())
			cm := objs["spire/charts/spire-agent/templates/configmap.yaml"]
			Expect(cm).ShouldNot(ContainSubstring("workload_x509_svid_key_type"))
		})
		It("sets workload_x509_svid_key_type when configured", func() {
			objs, err := ValueStringRender(chart, `
spire-agent:
  workloadX509SVIDKeyType: ec-p384
`)
			Expect(err).Should(Succeed())
			cm := objs["spire/charts/spire-agent/templates/configmap.yaml"]
			Expect(cm).Should(ContainSubstring(`"workload_x509_svid_key_type": "ec-p384"`))
		})
		It("rejects invalid workloadX509SVIDKeyType", func() {
			_, err := ValueStringRender(chart, `
spire-agent:
  workloadX509SVIDKeyType: invalid-key
`)
			Expect(err).Should(HaveOccurred())
			Expect(err.Error()).Should(ContainSubstring("workloadX509SVIDKeyType must be one of [rsa-2048, rsa-4096, ec-p256, ec-p384, ml-dsa-44, ml-dsa-65, ml-dsa-87], got: invalid-key"))
		})
	})
	Describe("tornjak-frontend.resources", func() {
		frontendResources := func(values string) map[string]any {
			objs, err := ValueStringRender(chart, `
spire-server:
  tornjak:
    enabled: true
tornjak-frontend:
  enabled: true
`+values)
			Expect(err).Should(Succeed())
			var deployment struct {
				Kind string `json:"kind"`
				Spec struct {
					Template struct {
						Spec struct {
							Containers []struct {
								Resources map[string]any `json:"resources"`
							} `json:"containers"`
						} `json:"spec"`
					} `json:"template"`
				} `json:"spec"`
			}
			decoder := yamlutil.NewYAMLOrJSONDecoder(strings.NewReader(objs["spire/charts/tornjak-frontend/templates/deployment.yaml"]), 4096)
			for deployment.Kind == "" {
				Expect(decoder.Decode(&deployment)).Should(Succeed())
			}
			Expect(deployment.Spec.Template.Spec.Containers).Should(HaveLen(1))
			return deployment.Spec.Template.Spec.Containers[0].Resources
		}
		It("renders no requests or limits by default", func() {
			Expect(frontendResources(``)).Should(BeEmpty())
		})
		It("renders the configured requests and limits", func() {
			Expect(frontendResources(`  resources:
    requests:
      cpu: 50m
      memory: 128Mi
    limits:
      memory: 512Mi
`)).Should(Equal(map[string]any{
				"requests": map[string]any{"cpu": "50m", "memory": "128Mi"},
				"limits":   map[string]any{"memory": "512Mi"},
			}))
		})
	})
	Describe("spire-server.disabled", func() {
		It("spire server off", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  enabled: false
`)
			Expect(err).Should(Succeed())
			notes := objs["spire/templates/NOTES.txt"]
			Expect(notes).Should(ContainSubstring("Installed"))
		})
	})
	Describe("spire-server.nodeAttestor.x509POP", func() {
		It("renders externalPKI mode with chart-managed ca bundle", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  nodeAttestor:
    k8sPSAT:
      enabled: false
    x509POP:
      enabled: true
      mode: externalPKI
      caBundle:
        bundle: |
          -----BEGIN CERTIFICATE-----
          MIIB...
          -----END CERTIFICATE-----
`)
			Expect(err).Should(Succeed())
			serverCM := objs["spire/charts/spire-server/templates/configmap.yaml"]
			Expect(serverCM).Should(ContainSubstring(`"mode": "external_pki"`))
			Expect(serverCM).Should(ContainSubstring(`"ca_bundle_path": "/run/spire/x509pop/ca-bundle.pem"`))
			Expect(objs).Should(HaveKey("spire/charts/spire-server/templates/x509pop-configmap.yaml"))
			serverResource := objs["spire/charts/spire-server/templates/server-resource.yaml"]
			Expect(serverResource).Should(ContainSubstring("x509pop-ca-bundle"))
			Expect(serverResource).Should(ContainSubstring("mountPath: /run/spire/x509pop"))
			Expect(serverResource).ShouldNot(ContainSubstring("subPath: ca-bundle.pem"))
		})
		It("renders externalPKI mode with existing ConfigMap reference", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  nodeAttestor:
    k8sPSAT:
      enabled: false
    x509POP:
      enabled: true
      mode: externalPKI
      caBundle:
        existingConfigMap: my-enrollment-ca
`)
			Expect(err).Should(Succeed())
			serverCM := objs["spire/charts/spire-server/templates/configmap.yaml"]
			Expect(serverCM).Should(ContainSubstring(`"mode": "external_pki"`))
			Expect(serverCM).Should(ContainSubstring(`"ca_bundle_path": "/run/spire/x509pop/ca-bundle.pem"`))
			Expect(objs["spire/charts/spire-server/templates/x509pop-configmap.yaml"]).ShouldNot(ContainSubstring("kind: ConfigMap"))
			serverResource := objs["spire/charts/spire-server/templates/server-resource.yaml"]
			Expect(serverResource).Should(ContainSubstring("name: my-enrollment-ca"))
			Expect(serverResource).Should(ContainSubstring("mountPath: /run/spire/x509pop"))
			Expect(serverResource).ShouldNot(ContainSubstring("subPath: ca-bundle.pem"))
		})
		It("does not render groups by default", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  nodeAttestor:
    x509POP:
      enabled: true
`)
			Expect(err).Should(Succeed())
			serverCM := objs["spire/charts/spire-server/templates/configmap.yaml"]
			Expect(serverCM).Should(ContainSubstring(`"x509pop"`))
			Expect(serverCM).ShouldNot(ContainSubstring("group_template"))
			Expect(serverCM).ShouldNot(ContainSubstring("allowed_groups"))
		})
		It("renders user supplied groups", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  nodeAttestor:
    x509POP:
      enabled: true
      groupTemplate: "{{ .Subject.CommonName }}"
      allowedGroups:
        - foo
        - bar
`)
			Expect(err).Should(Succeed())
			serverCM := objs["spire/charts/spire-server/templates/configmap.yaml"]
			Expect(serverCM).Should(ContainSubstring(`"group_template": "{{ .Subject.CommonName }}"`))
			Expect(serverCM).Should(MatchRegexp(`"allowed_groups": \[\s*"foo",\s*"bar"\s*\]`))
		})
		It("fails when only one of groupTemplate and allowedGroups is set", func() {
			_, err := ValueStringRender(chart, `
spire-server:
  nodeAttestor:
    x509POP:
      enabled: true
      groupTemplate: "{{ .Subject.CommonName }}"
`)
			Expect(err).Should(MatchError(ContainSubstring("allowedGroups must be set")))
			_, err = ValueStringRender(chart, `
spire-server:
  nodeAttestor:
    x509POP:
      enabled: true
      allowedGroups:
        - foo
`)
			Expect(err).Should(MatchError(ContainSubstring("groupTemplate must be set")))
		})
		It("uses a group for spire-identity-exchange instead of a credential composer", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  spireIdentityExchange:
    enabled: true
  nodeAttestor:
    x509POP:
      allowedGroups:
        - foo
`)
			Expect(err).Should(Succeed())
			serverCM := objs["spire/charts/spire-server/templates/configmap.yaml"]
			Expect(serverCM).Should(ContainSubstring(`"group_template": "spire-exchange/k8s/example-cluster/{{ dir .SVIDPathTrimmed }}"`))
			Expect(serverCM).Should(MatchRegexp(`"allowed_groups": \[\s*"foo",\s*"spire-exchange/k8s/example-cluster/spire-identity-exchange"\s*\]`))
			Expect(serverCM).ShouldNot(ContainSubstring("CredentialComposer"))
			serverResource := objs["spire/charts/spire-server/templates/server-resource.yaml"]
			Expect(serverResource).ShouldNot(ContainSubstring("init-six"))
			Expect(serverResource).ShouldNot(ContainSubstring("credentialcomposer-identity-exchange"))
			entries := objs["spire/charts/spire-server/templates/controller-manager-static-entries.yaml"]
			Expect(entries).Should(ContainSubstring("x509pop:group:spire-exchange/k8s/example-cluster/spire-identity-exchange"))
			Expect(entries).ShouldNot(ContainSubstring("x509pop:subject:cn"))
		})
		It("scopes the spire-identity-exchange group by the spiffe prefix", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  spireIdentityExchange:
    enabled: true
  nodeAttestor:
    x509POP:
      spiffePrefix: /custom/prefix/
      addClusterName:
        spiffePrefix: false
`)
			Expect(err).Should(Succeed())
			serverCM := objs["spire/charts/spire-server/templates/configmap.yaml"]
			Expect(serverCM).Should(ContainSubstring(`"group_template": "custom/prefix/{{ dir .SVIDPathTrimmed }}"`))
			Expect(serverCM).Should(MatchRegexp(`"allowed_groups": \[\s*"custom/prefix/spire-identity-exchange"\s*\]`))
			entries := objs["spire/charts/spire-server/templates/controller-manager-static-entries.yaml"]
			Expect(entries).Should(ContainSubstring("x509pop:group:custom/prefix/spire-identity-exchange"))
		})
		It("renders agentPathTemplate in externalPKI mode", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  nodeAttestor:
    k8sPSAT:
      enabled: false
    x509POP:
      enabled: true
      mode: externalPKI
      caBundle:
        existingConfigMap: my-enrollment-ca
      agentPathTemplate: "/x509pop/cn/{{ .Subject.CommonName }}"
`)
			Expect(err).Should(Succeed())
			serverCM := objs["spire/charts/spire-server/templates/configmap.yaml"]
			Expect(serverCM).Should(ContainSubstring(`"agent_path_template": "/x509pop/cn/{{ .Subject.CommonName }}"`))
		})
		It("omits agent_path_template in externalPKI mode by default", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  nodeAttestor:
    k8sPSAT:
      enabled: false
    x509POP:
      enabled: true
      mode: externalPKI
      caBundle:
        existingConfigMap: my-enrollment-ca
`)
			Expect(err).Should(Succeed())
			serverCM := objs["spire/charts/spire-server/templates/configmap.yaml"]
			Expect(serverCM).ShouldNot(ContainSubstring(`agent_path_template`))
		})
	})
	Describe("spire-server.nodeAttestor.awsIID.verifyOrganization", func() {
		It("emits verify_organization in server config JSON", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  nodeAttestor:
    k8sPSAT:
      enabled: false
    awsIID:
      enabled: true
      verifyOrganization:
        enabled: true
        managementAccountId: "111122223333"
        assumeOrgRole: "spire-server-org-validator"
        managementAccountRegion: "us-east-1"
        orgAccountMapTTL: "5m"
`)
			Expect(err).Should(Succeed())
			notes := objs["spire/charts/spire-server/templates/configmap.yaml"]
			Expect(notes).Should(ContainSubstring(`verify_organization`))
			Expect(notes).Should(ContainSubstring(`management_account_id`))
			Expect(notes).Should(ContainSubstring(`111122223333`))
			Expect(notes).Should(ContainSubstring(`spire-server-org-validator`))
			Expect(notes).Should(ContainSubstring(`us-east-1`))
			Expect(notes).Should(ContainSubstring(`5m`))
		})
	})
	Describe("spire-server.credentialComposer.uniqueID", func() {
		It("spire server uniqueid credential composer", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  credentialComposer:
    uniqueID:
      enabled: true
`)
			Expect(err).Should(Succeed())
			notes := objs["spire/templates/NOTES.txt"]
			Expect(notes).Should(ContainSubstring("Installed"))
		})
	})
	Describe("spiffe-oidc-discovery-provider.jwtIssuer", func() {
		It("auto-derives jwt_issuer from global.spire.jwtIssuer and matches spire-server", func() {
			objs, err := ValueStringRender(chart, `
global:
  spire:
    jwtIssuer: https://canonical.example.com
`)
			Expect(err).Should(Succeed())
			oidcCM := objs["spire/charts/spiffe-oidc-discovery-provider/templates/configmap.yaml"]
			Expect(oidcCM).Should(ContainSubstring(`"jwt_issuer": "https://canonical.example.com"`))
			serverCM := objs["spire/charts/spire-server/templates/configmap.yaml"]
			Expect(serverCM).Should(ContainSubstring(`"jwt_issuer": "https://canonical.example.com"`))
		})
		It("propagates the subchart-local jwtIssuer to jwt_issuer", func() {
			objs, err := ValueStringRender(chart, `
spiffe-oidc-discovery-provider:
  jwtIssuer: https://legacy.example.com
`)
			Expect(err).Should(Succeed())
			oidcCM := objs["spire/charts/spiffe-oidc-discovery-provider/templates/configmap.yaml"]
			Expect(oidcCM).Should(ContainSubstring(`"jwt_issuer": "https://legacy.example.com"`))
		})
		It("defaults to oidc-discovery.<trustDomain> when nothing is set and strict mode is disabled", func() {
			objs, err := ValueStringRender(chart, ``)
			Expect(err).Should(Succeed())
			oidcCM := objs["spire/charts/spiffe-oidc-discovery-provider/templates/configmap.yaml"]
			Expect(oidcCM).Should(ContainSubstring(`"jwt_issuer": "https://oidc-discovery.example.org"`))
			serverCM := objs["spire/charts/spire-server/templates/configmap.yaml"]
			Expect(serverCM).Should(ContainSubstring(`"jwt_issuer": "https://oidc-discovery.example.org"`))
		})
	})
	Describe("spire-server.kubeConfigs", func() {
		secretTmpl := "spire/charts/spire-server/templates/kubeconfig-secret.yaml"
		serverTmpl := "spire/charts/spire-server/templates/server-resource.yaml"
		It("inline entry generates a Secret and a projected volume source referencing it", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  kubeConfigs:
    clustera:
      kubeConfig: |
        apiVersion: v1
        kind: Config
`)
			Expect(err).Should(Succeed())
			Expect(objs[secretTmpl]).Should(ContainSubstring("kind: Secret"))
			Expect(objs[serverTmpl]).Should(ContainSubstring("projected:"))
			Expect(objs[serverTmpl]).Should(ContainSubstring("path: clustera"))
		})
		It("externalSecret entry wires a projected source and skips the generated Secret", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  kubeConfigs:
    clusterb:
      externalSecret:
        name: my-ext-secret
`)
			Expect(err).Should(Succeed())
			Expect(objs[secretTmpl]).ShouldNot(ContainSubstring("kind: Secret"))
			Expect(objs[serverTmpl]).Should(ContainSubstring("name: my-ext-secret"))
			Expect(objs[serverTmpl]).Should(ContainSubstring("path: clusterb"))
		})
		It("jwtSVIDExec entry generates the Secret and stages the exec plugin", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  jwtSVIDExecConfig:
    spiffeID: spiffe://example.org/external-spire-server
  kubeConfigs:
    clusterd:
      jwtSVIDExec:
        server: https://clusterd-api.example.com:6443
        certificateAuthorityData: TESTCADATAB64==
`)
			Expect(err).Should(Succeed())
			Expect(objs[secretTmpl]).Should(ContainSubstring("kind: Secret"))
			Expect(objs[serverTmpl]).Should(ContainSubstring("init-jwt-svid-exec"))
		})
	})
	Describe("spiffe-csi-driver.serviceAccount.automountServiceAccountToken", func() {
		saTmpl := "spire/charts/spiffe-csi-driver/templates/serviceaccount.yaml"
		It("declines an API token, which the driver never uses", func() {
			objs, err := ValueStringRender(chart, ``)
			Expect(err).Should(Succeed())
			Expect(objs[saTmpl]).Should(ContainSubstring("automountServiceAccountToken: false"))
		})
	})
	Describe("spiffe-csi-driver.validatingAdmissionPolicy.allowedNamespaces", func() {
		policyTmpl := "spire/charts/spiffe-csi-driver/templates/policy.yaml"
		It("exempts both namespaces the chart itself installs into", func() {
			objs, err := ValueStringRender(chart, `
spiffe-csi-driver:
  serverNamespaceOverride: spire-srv
  validatingAdmissionPolicy:
    enabled: true
`)
			Expect(err).Should(Succeed())
			Expect(objs[policyTmpl]).Should(ContainSubstring("kind: ValidatingAdmissionPolicyBinding"))
			Expect(objs[policyTmpl]).Should(ContainSubstring(`- "spire-srv"`))
			Expect(objs[policyTmpl]).Should(ContainSubstring(`- "spire-server"`))
		})
		It("names the configured driver in the denial message", func() {
			objs, err := ValueStringRender(chart, `
spiffe-csi-driver:
  pluginName: example.csi.spiffe.io
  validatingAdmissionPolicy:
    enabled: true
`)
			Expect(err).Should(Succeed())
			Expect(objs[policyTmpl]).Should(ContainSubstring("you may not use the example.csi.spiffe.io csi driver"))
		})
		It("exempts the workload namespaces that mount the driver", func() {
			objs, err := ValueStringRender(chart, `
spiffe-csi-driver:
  validatingAdmissionPolicy:
    enabled: true
    allowedNamespaces:
      - workloads
      - apps
`)
			Expect(err).Should(Succeed())
			Expect(objs[policyTmpl]).Should(ContainSubstring(`- "workloads"`))
			Expect(objs[policyTmpl]).Should(ContainSubstring(`- "apps"`))
		})
	})
	Describe("spiffe-csi-driver.nodeDriverRegistrar.securityContext", func() {
		dsTmpl := "spire/charts/spiffe-csi-driver/templates/daemonset.yaml"
		It("hardens the registrar without demanding a non-root image", func() {
			objs, err := ValueStringRender(chart, `
global:
  spire:
    recommendations:
      enabled: true
      strictMode: false
`)
			Expect(err).Should(Succeed())
			registrar := objs[dsTmpl][strings.Index(objs[dsTmpl], "name: node-driver-registrar"):]
			Expect(registrar).Should(ContainSubstring("allowPrivilegeEscalation: false"))
			Expect(registrar).Should(ContainSubstring("runAsNonRoot: false"))
			Expect(registrar).Should(ContainSubstring("readOnlyRootFilesystem: true"))
			Expect(registrar).Should(ContainSubstring("type: RuntimeDefault"))
			Expect(registrar).ShouldNot(ContainSubstring("privileged: true"))
		})
		It("takes other settings from values but forces the registrar to run as root", func() {
			objs, err := ValueStringRender(chart, `
spiffe-csi-driver:
  nodeDriverRegistrar:
    securityContext:
      runAsUser: 1234
      runAsNonRoot: true
      readOnlyRootFilesystem: false
`)
			Expect(err).Should(Succeed())
			registrar := objs[dsTmpl][strings.Index(objs[dsTmpl], "name: node-driver-registrar"):]
			Expect(registrar).Should(ContainSubstring("readOnlyRootFilesystem: false"))
			Expect(registrar).Should(ContainSubstring("runAsUser: 0"))
			Expect(registrar).ShouldNot(ContainSubstring("runAsUser: 1234"))
			Expect(registrar).Should(ContainSubstring("runAsNonRoot: false"))
		})
	})
	Describe("spire-agent.scc", func() {
		sccTmpl := "spire/charts/spire-agent/templates/scc-spire-agent.yaml"
		It("grants only the host access the agent daemonset uses", func() {
			objs, err := ValueStringRender(chart, `
global:
  openshift: true
`)
			Expect(err).Should(Succeed())
			Expect(objs[sccTmpl]).Should(ContainSubstring("allowHostPID: true"))
			Expect(objs[sccTmpl]).Should(ContainSubstring("allowHostNetwork: false"))
			Expect(objs[sccTmpl]).Should(ContainSubstring("allowHostDirVolumePlugin: true"))
			Expect(objs[sccTmpl]).Should(ContainSubstring("allowHostIPC: false"))
			Expect(objs[sccTmpl]).Should(ContainSubstring("allowHostPorts: false"))
			Expect(objs[sccTmpl]).Should(ContainSubstring("allowPrivilegedContainer: false"))
			Expect(objs[sccTmpl]).Should(ContainSubstring("allowPrivilegeEscalation: false"))
		})
		It("allows host ports only when an injected container declares one", func() {
			objs, err := ValueStringRender(chart, `
global:
  openshift: true
`)
			Expect(err).Should(Succeed())
			Expect(objs[sccTmpl]).Should(ContainSubstring("allowHostPorts: false"))

			objs, err = ValueStringRender(chart, `
global:
  openshift: true
spire-agent:
  extraContainers:
  - name: sidecar
    image: busybox
    ports:
    - containerPort: 9999
      hostPort: 9999
`)
			Expect(err).Should(Succeed())
			Expect(objs[sccTmpl]).Should(ContainSubstring("allowHostPorts: true"))
		})
		DescribeTable("allows the host network only when an agent daemonset uses it", func(values string, want bool) {
			objs, err := ValueStringRender(chart, values)
			Expect(err).Should(Succeed())
			Expect(objs[sccTmpl]).Should(ContainSubstring(fmt.Sprintf("allowHostNetwork: %t", want)))
			if want {
				Expect(objs["spire/charts/spire-agent/templates/daemonset.yaml"]).Should(ContainSubstring("hostNetwork: true"))
			} else {
				Expect(objs["spire/charts/spire-agent/templates/daemonset.yaml"]).ShouldNot(ContainSubstring("hostNetwork: true"))
			}
		},
			Entry("not by default, as the agent reaches the kubelet by node hostname", `
global:
  openshift: true
`, false),
			Entry("when hostNetwork is true", `
global:
  openshift: true
spire-agent:
  hostNetwork: true
`, true),
			Entry("when the agent reaches the kubelet on localhost", `
global:
  openshift: true
spire-agent:
  kubeletAddress:
    mode: localhost
`, true),
			Entry("not when hostNetwork is false, even on localhost", `
global:
  openshift: true
spire-agent:
  hostNetwork: false
  kubeletAddress:
    mode: localhost
`, false),
			Entry("when only one agent profile uses it", `
global:
  openshift: true
spire-agent:
  agents:
    hostnet:
      hostNetwork: true
`, true),
		)
		It("keeps host IPC off, which no value can ask for", func() {
			objs, err := ValueStringRender(chart, `
global:
  openshift: true
`)
			Expect(err).Should(Succeed())
			Expect(objs[sccTmpl]).Should(ContainSubstring("allowHostIPC: false"))
		})
		It("allows a privileged container when values ask for one", func() {
			objs, err := ValueStringRender(chart, `
global:
  openshift: true
spire-agent:
  securityContext:
    privileged: true
`)
			Expect(err).Should(Succeed())
			Expect(objs[sccTmpl]).Should(ContainSubstring("allowPrivilegedContainer: true"))
			Expect(objs[sccTmpl]).Should(ContainSubstring("allowPrivilegeEscalation: true"))
		})
		It("allows a privileged container when one agent profile asks for one", func() {
			objs, err := ValueStringRender(chart, `
global:
  openshift: true
spire-agent:
  agents:
    gpu:
      securityContext:
        privileged: true
`)
			Expect(err).Should(Succeed())
			Expect(objs[sccTmpl]).Should(ContainSubstring("allowPrivilegedContainer: true"))
		})
		It("allows escalation alone without allowing privileged containers", func() {
			objs, err := ValueStringRender(chart, `
global:
  openshift: true
spire-agent:
  securityContext:
    allowPrivilegeEscalation: true
`)
			Expect(err).Should(Succeed())
			Expect(objs[sccTmpl]).Should(ContainSubstring("allowPrivilegeEscalation: true"))
			Expect(objs[sccTmpl]).Should(ContainSubstring("allowPrivilegedContainer: false"))
		})
		It("allows a privileged container only for the tpmDirect attestor", func() {
			objs, err := ValueStringRender(chart, `
global:
  openshift: true
spire-agent:
  nodeAttestor:
    k8sPSAT:
      enabled: false
    tpmDirect:
      enabled: true
`)
			Expect(err).Should(Succeed())
			Expect(objs[sccTmpl]).Should(ContainSubstring("allowPrivilegedContainer: true"))
			Expect(objs[sccTmpl]).Should(ContainSubstring("allowPrivilegeEscalation: true"))
		})
		It("allows the runtime/default seccomp profile", func() {
			objs, err := ValueStringRender(chart, `
global:
  openshift: true
spire-agent:
  securityContext:
    seccompProfile:
      type: RuntimeDefault
`)
			Expect(err).Should(Succeed())
			Expect(objs[sccTmpl]).Should(ContainSubstring("seccompProfiles:\n  - runtime/default\n"))
		})
		It("allows a localhost or unconfined seccomp profile when values ask for one", func() {
			objs, err := ValueStringRender(chart, `
global:
  openshift: true
spire-agent:
  podSecurityContext:
    seccompProfile:
      type: Unconfined
  agents:
    gpu:
      securityContext:
        seccompProfile:
          type: Localhost
          localhostProfile: profiles/agent.json
`)
			Expect(err).Should(Succeed())
			Expect(objs[sccTmpl]).Should(ContainSubstring("  - runtime/default\n"))
			Expect(objs[sccTmpl]).Should(ContainSubstring("  - unconfined\n"))
			Expect(objs[sccTmpl]).Should(ContainSubstring("  - localhost/profiles/agent.json\n"))
		})
		DescribeTable("requires dropping all capabilities unless a container in the agent pod needs one", func(values string, dropAll bool) {
			objs, err := ValueStringRender(chart, values)
			Expect(err).Should(Succeed())
			if dropAll {
				Expect(objs[sccTmpl]).Should(ContainSubstring("requiredDropCapabilities:\n  - ALL\n"))
			} else {
				Expect(objs[sccTmpl]).Should(ContainSubstring("requiredDropCapabilities: null\n"))
			}
		},
			Entry("by default", `
global:
  openshift: true
`, true),
			Entry("with the recommended security contexts", `
global:
  openshift: true
  spire:
    recommendations:
      enabled: true
      strictMode: false
`, true),
			Entry("not for the tpmDirect attestor, which runs privileged", `
global:
  openshift: true
spire-agent:
  nodeAttestor:
    k8sPSAT:
      enabled: false
    tpmDirect:
      enabled: true
`, false),
			Entry("not for a privileged agent", `
global:
  openshift: true
spire-agent:
  securityContext:
    privileged: true
`, false),
			Entry("with an fsGroup, as fsgroupfix only adds back CHOWN", `
global:
  openshift: true
spire-agent:
  podSecurityContext:
    runAsUser: 1000
    fsGroup: 1000
`, true),
			Entry("when one agent profile sets an fsGroup", `
global:
  openshift: true
spire-agent:
  agents:
    other:
      podSecurityContext:
        runAsUser: 1000
        fsGroup: 1000
`, true),
			Entry("not for an injected container that keeps the default capabilities", `
global:
  openshift: true
spire-agent:
  extraContainers:
    - name: sidecar
      image: busybox
`, false),
			Entry("not for an init container that keeps the default capabilities", `
global:
  openshift: true
spire-agent:
  initContainers:
    - name: setup
      image: busybox
`, false),
			Entry("with injected containers that drop all capabilities themselves", `
global:
  openshift: true
spire-agent:
  initContainers:
    - name: setup
      image: busybox
      securityContext:
        capabilities:
          drop: [ALL]
  extraContainers:
    - name: sidecar
      image: busybox
      securityContext:
        capabilities:
          drop: [ALL]
`, true),
			Entry("not with a custom plugin, which runs with the agent's capabilities", `
global:
  openshift: true
spire-agent:
  customPlugins:
    workloadAttestor:
      example:
        plugin_cmd: /app/example-attestor
        plugin_checksum: abc
`, false),
			Entry("for httpChallenge on a port below 1024, which only adds back NET_BIND_SERVICE", `
global:
  openshift: true
spire-agent:
  nodeAttestor:
    k8sPSAT:
      enabled: false
    httpChallenge:
      enabled: true
      port: 80
`, true),
			Entry("with the unsupported built-in unix attestor, which only adds back SYS_PTRACE", `
global:
  openshift: true
spire-agent:
  unsupportedBuiltInPlugins:
    workloadAttestor:
      unix:
        plugin_data:
          discover_workload_path: true
`, true),
			Entry("not with another unsupported built-in plugin, which runs with the agent's capabilities", `
global:
  openshift: true
spire-agent:
  unsupportedBuiltInPlugins:
    workloadAttestor:
      docker:
        plugin_data: {}
`, false),
			Entry("not with an extra hostPath volume, whose files may need DAC_OVERRIDE", `
global:
  openshift: true
spire-agent:
  extraVolumes:
    - name: host-data
      hostPath:
        path: /var/lib/example
`, false),
			Entry("not when scc.dropAllCapabilities is false", `
global:
  openshift: true
spire-agent:
  scc:
    dropAllCapabilities: false
`, false),
			Entry("when scc.dropAllCapabilities is true, even with a custom plugin", `
global:
  openshift: true
spire-agent:
  scc:
    dropAllCapabilities: true
  customPlugins:
    workloadAttestor:
      example:
        plugin_cmd: /app/example-attestor
        plugin_checksum: abc
`, true),
			Entry("when scc.dropAllCapabilities is true, even with another unsupported built-in plugin", `
global:
  openshift: true
spire-agent:
  scc:
    dropAllCapabilities: true
  unsupportedBuiltInPlugins:
    workloadAttestor:
      docker:
        plugin_data: {}
`, true),
			Entry("when scc.dropAllCapabilities is true, even with an extra hostPath volume", `
global:
  openshift: true
spire-agent:
  scc:
    dropAllCapabilities: true
  extraVolumes:
    - name: host-data
      hostPath:
        path: /var/lib/example
`, true),
			Entry("when scc.dropAllCapabilities is true, even with injected containers that keep the default capabilities", `
global:
  openshift: true
spire-agent:
  scc:
    dropAllCapabilities: true
  initContainers:
    - name: setup
      image: busybox
  extraContainers:
    - name: sidecar
      image: busybox
`, true),
			Entry("not when scc.dropAllCapabilities is true for the tpmDirect attestor, which runs privileged", `
global:
  openshift: true
spire-agent:
  scc:
    dropAllCapabilities: true
  nodeAttestor:
    k8sPSAT:
      enabled: false
    tpmDirect:
      enabled: true
`, false),
			Entry("not when scc.dropAllCapabilities is true for a privileged agent, even one that adds ALL", `
global:
  openshift: true
spire-agent:
  scc:
    dropAllCapabilities: true
  securityContext:
    privileged: true
    capabilities:
      add: [ALL]
`, false),
			Entry("with an extra volume that isn't a hostPath", `
global:
  openshift: true
spire-agent:
  extraVolumes:
    - name: extra-config
      configMap:
        name: example
`, true),
		)
		It("fails when scc.dropAllCapabilities isn't auto, true or false", func() {
			_, err := ValueStringRender(chart, `
global:
  openshift: true
spire-agent:
  scc:
    dropAllCapabilities: yes-please
`)
			Expect(err).Should(MatchError(ContainSubstring("spire-agent.scc.dropAllCapabilities must be auto, true or false")))
		})
		DescribeTable("fails when scc.dropAllCapabilities is true and a container adds ALL, which it can't drop", func(values string) {
			_, err := ValueStringRender(chart, "global:\n  openshift: true\nspire-agent:\n  scc:\n    dropAllCapabilities: true\n"+values)
			Expect(err).Should(MatchError(ContainSubstring("spire-agent.scc.dropAllCapabilities true can't drop ALL while a container adds ALL")))
		},
			Entry("the agent", `
  securityContext:
    capabilities:
      add: [ALL]
`),
			Entry("an injected container, in lower case", `
  extraContainers:
    - name: sidecar
      image: busybox
      securityContext:
        capabilities:
          add: [all]
`),
		)
		Describe("allowed capabilities", func() {
			dsTmpl := "spire/charts/spire-agent/templates/daemonset.yaml"
			lowPort := `
spire-agent:
  nodeAttestor:
    k8sPSAT:
      enabled: false
    httpChallenge:
      enabled: true
      port: 80
`
			DescribeTable("lists every capability a container in the agent pod adds", func(values string, allowed string) {
				objs, err := ValueStringRender(chart, "global:\n  openshift: true\n"+values)
				Expect(err).Should(Succeed())
				Expect(objs[sccTmpl]).Should(ContainSubstring(allowed))
			},
				Entry("none by default", "", "allowedCapabilities: null\n"),
				Entry("the agent's", `
spire-agent:
  securityContext:
    capabilities:
      add: [DAC_OVERRIDE]
`, "allowedCapabilities:\n  - DAC_OVERRIDE\n"),
				Entry("an agent profile's", `
spire-agent:
  agents:
    other:
      securityContext:
        capabilities:
          add: [DAC_OVERRIDE]
`, "allowedCapabilities:\n  - DAC_OVERRIDE\n"),
				Entry("dynamic registration's", `
spire-agent:
  dynamicRegistration:
    enabled: true
    securityContext:
      capabilities:
        add: [CHOWN]
`, "allowedCapabilities:\n  - CHOWN\n"),
				Entry("injected containers', sorted and once each", `
spire-agent:
  securityContext:
    capabilities:
      add: [SYS_PTRACE]
  initContainers:
    - name: setup
      image: busybox
      securityContext:
        capabilities:
          add: [SYS_PTRACE, CHOWN]
  extraContainers:
    - name: sidecar
      image: busybox
      securityContext:
        capabilities:
          add: [CHOWN]
`, "allowedCapabilities:\n  - CHOWN\n  - SYS_PTRACE\n"),
				Entry("NET_BIND_SERVICE next to the agent's own for a port below 1024", lowPort+`
  securityContext:
    capabilities:
      add: [DAC_OVERRIDE]
`, "allowedCapabilities:\n  - DAC_OVERRIDE\n  - NET_BIND_SERVICE\n"),
				Entry("the agent's next to a custom plugin, which drops nothing", `
spire-agent:
  customPlugins:
    workloadAttestor:
      example:
        plugin_cmd: /app/example-attestor
        plugin_checksum: abc
  securityContext:
    capabilities:
      add: [DAC_OVERRIDE]
`, "allowedCapabilities:\n  - DAC_OVERRIDE\n"),
				Entry("an init container's next to a custom plugin when scc.dropAllCapabilities is true", `
spire-agent:
  scc:
    dropAllCapabilities: true
  customPlugins:
    workloadAttestor:
      example:
        plugin_cmd: /app/example-attestor
        plugin_checksum: abc
  initContainers:
    - name: fetch-plugin
      image: busybox
      securityContext:
        capabilities:
          drop: [ALL]
          add: [CHOWN]
`, "allowedCapabilities:\n  - CHOWN\n"),
			)
			DescribeTable("drops nothing when a container adds ALL, as OpenShift rejects an SCC that both allows and drops it", func(all string) {
				objs, err := ValueStringRender(chart, "global:\n  openshift: true\nspire-agent:\n  extraContainers:\n    - name: sidecar\n      image: busybox\n      securityContext:\n        capabilities:\n          drop: [ALL]\n          add: ["+all+"]\n")
				Expect(err).Should(Succeed())
				Expect(objs[sccTmpl]).Should(ContainSubstring("allowedCapabilities:\n  - " + all + "\n"))
				Expect(objs[sccTmpl]).Should(ContainSubstring("requiredDropCapabilities: null\n"))
			},
				Entry("in upper case", "ALL"),
				Entry("in lower case, which the runtime also reads as ALL", "all"),
			)
			openshift := "global:\n  openshift: true\n"
			fsGroup := `
spire-agent:
  podSecurityContext:
    runAsUser: 1000
    runAsGroup: 1000
    fsGroup: 1000
`
			unixPath := `
spire-agent:
  unsupportedBuiltInPlugins:
    workloadAttestor:
      unix:
        plugin_data:
          discover_workload_path: true
`
			sccTrue := "  scc:\n    dropAllCapabilities: true\n"
			sccFalse := "  scc:\n    dropAllCapabilities: false\n"
			DescribeTable("adds back only the capability a container is known to need on OpenShift", func(values, capability, container string) {
				objs, err := ValueStringRender(chart, openshift+values)
				Expect(err).Should(Succeed())
				Expect(objs[sccTmpl]).Should(ContainSubstring("allowedCapabilities:\n  - " + capability + "\n"))
				Expect(objs[sccTmpl]).Should(ContainSubstring("requiredDropCapabilities:\n  - ALL\n"))
				Expect(addedCapabilities(objs[dsTmpl], container)).Should(ContainElement(capability))
			},
				Entry("NET_BIND_SERVICE for httpChallenge on a port below 1024", lowPort, "NET_BIND_SERVICE", "spire-agent"),
				Entry("NET_BIND_SERVICE for prometheus turned on globally", `
  telemetry:
    prometheus:
      enabled: true
spire-agent:
  telemetry:
    prometheus:
      port: 443
`, "NET_BIND_SERVICE", "spire-agent"),
				Entry("NET_BIND_SERVICE for an agent profile that only sets the port", `
spire-agent:
  nodeAttestor:
    k8sPSAT:
      enabled: false
    httpChallenge:
      enabled: true
  agents:
    other:
      nodeAttestor:
        httpChallenge:
          port: 80
`, "NET_BIND_SERVICE", "spire-agent"),
				Entry("CHOWN for fsgroupfix", fsGroup, "CHOWN", "fsgroupfix"),
				Entry("SYS_PTRACE for unix attestor path discovery", unixPath, "SYS_PTRACE", "spire-agent"),
				Entry("NET_BIND_SERVICE for a port below 1024 when scc.dropAllCapabilities is true", lowPort+sccTrue, "NET_BIND_SERVICE", "spire-agent"),
				Entry("CHOWN for fsgroupfix when scc.dropAllCapabilities is true", fsGroup+sccTrue, "CHOWN", "fsgroupfix"),
				Entry("SYS_PTRACE for unix attestor path discovery when scc.dropAllCapabilities is true", unixPath+sccTrue, "SYS_PTRACE", "spire-agent"),
			)
			DescribeTable("runs ensure-alternate-names", func(values string, order []string, runAsUser int64) {
				objs, err := ValueStringRender(chart, values)
				Expect(err).Should(Succeed())
				var names []string
				for _, c := range podContainers(objs[dsTmpl]) {
					if c.Name == "fsgroupfix" || c.Name == "ensure-alternate-names" {
						names = append(names, c.Name)
					}
					if c.Name == "ensure-alternate-names" {
						Expect(c.SecurityContext.RunAsUser).Should(HaveValue(Equal(runAsUser)))
					}
				}
				Expect(names).Should(Equal(order))
			},
				Entry("after fsgroupfix as the agent's user on OpenShift, where fsgroupfix only has CHOWN", openshift+fsGroup, []string{"fsgroupfix", "ensure-alternate-names"}, int64(1000)),
				Entry("after fsgroupfix as the agent's user when scc.dropAllCapabilities is true", openshift+fsGroup+sccTrue, []string{"fsgroupfix", "ensure-alternate-names"}, int64(1000)),
				Entry("after fsgroupfix as the agent's user when scc.dropAllCapabilities is false", openshift+fsGroup+sccFalse, []string{"fsgroupfix", "ensure-alternate-names"}, int64(1000)),
				Entry("after fsgroupfix as the agent's user outside OpenShift", fsGroup, []string{"fsgroupfix", "ensure-alternate-names"}, int64(1000)),
				Entry("as root without an fsGroup", openshift, []string{"ensure-alternate-names"}, int64(0)),
			)
			DescribeTable("doesn't add back a capability", func(values, capability string) {
				objs, err := ValueStringRender(chart, values)
				Expect(err).Should(Succeed())
				Expect(objs[sccTmpl]).ShouldNot(ContainSubstring(capability))
				Expect(objs[dsTmpl]).ShouldNot(ContainSubstring(capability))
			},
				Entry("NET_BIND_SERVICE by default", openshift, "NET_BIND_SERVICE"),
				Entry("NET_BIND_SERVICE for a disabled listener's port below 1024", openshift+`
spire-agent:
  telemetry:
    prometheus:
      enabled: false
      port: 443
`, "NET_BIND_SERVICE"),
				Entry("NET_BIND_SERVICE when scc.dropAllCapabilities is false, which keeps the default capabilities", openshift+lowPort+sccFalse, "NET_BIND_SERVICE"),
				Entry("NET_BIND_SERVICE outside OpenShift", lowPort, "NET_BIND_SERVICE"),
				Entry("CHOWN for fsgroupfix when scc.dropAllCapabilities is false", openshift+fsGroup+sccFalse, "CHOWN"),
				Entry("CHOWN for fsgroupfix outside OpenShift", fsGroup, "CHOWN"),
				Entry("SYS_PTRACE for the unix attestor without path discovery", openshift+`
spire-agent:
  unsupportedBuiltInPlugins:
    workloadAttestor:
      unix:
        plugin_data: {}
`, "SYS_PTRACE"),
				Entry("SYS_PTRACE for unix attestor path discovery outside OpenShift", unixPath, "SYS_PTRACE"),
			)
		})
	})
	Describe("spiffe-csi-driver.scc", func() {
		It("allows the runtime/default seccomp profile the registrar uses", func() {
			objs, err := ValueStringRender(chart, `
global:
  openshift: true
  spire:
    recommendations:
      enabled: true
      strictMode: false
`)
			Expect(err).Should(Succeed())
			Expect(objs["spire/charts/spiffe-csi-driver/templates/scc-spiffe-csi-driver.yaml"]).Should(ContainSubstring("seccompProfiles:\n  - runtime/default\n"))
		})
	})
	Describe("spire-server.nodeAttestor podAgents", func() {
		serverCM := "spire/charts/spire-server/templates/configmap.yaml"
		It("renders no pod UID cluster by default", func() {
			objs, err := ValueStringRender(chart, ``)
			Expect(err).Should(Succeed())
			Expect(objs[serverCM]).ShouldNot(ContainSubstring("use_pod_uid_for_agent_id"))
		})

		It("adds <cluster>/<key> clusters with pod UID forced on and parent settings inherited", func() {
			objs, err := ValueStringRender(chart, `
global:
  spire:
    clusterName: home
spire-server:
  kubeConfigs:
    sandbox:
      kubeConfig: |
        apiVersion: v1
        kind: Config
  nodeAttestor:
    k8sPSAT:
      podAgents:
        flux:
          serviceAccountAllowList: ["flux-system:broker"]
          audience: ["broker"]
    externalK8sPSAT:
      clusters:
        sandbox:
          serviceAccountAllowList: ["spire-system:spire-agent"]
          allowedPodLabelKeys: ["app"]
          podAgents:
            ci:
              serviceAccountAllowList: ["ci:runner", "builder"]
`)
			Expect(err).Should(Succeed())
			cm := objs[serverCM]
			Expect(cm).Should(MatchRegexp(`"home/flux": \{[^}]*"audience": \[\s*"broker"\s*\][^}]*"use_pod_uid_for_agent_id": true`))
			Expect(cm).Should(MatchRegexp(`"sandbox/ci": \{[^}]*"allowed_pod_label_keys": \[\s*"app"\s*\][^}]*"kube_config_file": "/kubeconfigs/sandbox"[^}]*"use_pod_uid_for_agent_id": true`))
			Expect(cm).Should(MatchRegexp(`"sandbox/ci": \{[^}]*"service_account_allow_list": \[\s*"ci:runner",\s*"spire-server:builder"\s*\]`))
			// the parent clusters keep node UID agent IDs
			Expect(cm).ShouldNot(MatchRegexp(`"(home|sandbox)": \{[^}]*use_pod_uid_for_agent_id`))
		})

		It("requires serviceAccountAllowList", func() {
			_, err := ValueStringRender(chart, `
spire-server:
  nodeAttestor:
    k8sPSAT:
      podAgents:
        flux: {}
`)
			Expect(err).Should(MatchError(ContainSubstring("podAgents.flux")))
		})
	})
	Describe("spiffe-csi-driver.selinux", func() {
		ds := "spire/charts/spiffe-csi-driver/templates/daemonset.yaml"
		It("leaves the default socket label to the driver", func() {
			objs, err := ValueStringRender(chart, "spiffe-csi-driver:\n  selinux:\n    enabled: true\n")
			Expect(err).Should(Succeed())
			Expect(objs[ds]).ShouldNot(ContainSubstring("set-context"))
			Expect(objs[ds]).ShouldNot(ContainSubstring("initContainers"))
			Expect(objs[ds]).Should(ContainSubstring("name: spire-agent-socket-dir\n              readOnly: false"))
		})
		It("mounts the socket dir read-only without SELinux", func() {
			objs, err := ValueStringRender(chart, "")
			Expect(err).Should(Succeed())
			Expect(objs[ds]).Should(ContainSubstring("name: spire-agent-socket-dir\n              readOnly: true"))
		})
		It("leaves the relabel to the driver on OpenShift", func() {
			objs, err := ValueStringRender(chart, "global:\n  openshift: true\n")
			Expect(err).Should(Succeed())
			Expect(objs[ds]).ShouldNot(ContainSubstring("set-context"))
			Expect(objs[ds]).Should(ContainSubstring("name: spire-agent-socket-dir\n              readOnly: false"))
		})
		It("renders only the user init containers when the driver relabels", func() {
			objs, err := ValueStringRender(chart, "spiffe-csi-driver:\n  selinux:\n    enabled: true\n  initContainers:\n    - name: user-init\n      image: busybox\n")
			Expect(err).Should(Succeed())
			Expect(objs[ds]).Should(ContainSubstring("name: user-init"))
			Expect(objs[ds]).ShouldNot(ContainSubstring("set-context"))
		})
		It("runs chcon for another context", func() {
			objs, err := ValueStringRender(chart, "spiffe-csi-driver:\n  selinux:\n    enabled: true\n    context: svirt_sandbox_file_t\n")
			Expect(err).Should(Succeed())
			Expect(objs[ds]).Should(ContainSubstring("set-context"))
			Expect(objs[ds]).Should(ContainSubstring("svirt_sandbox_file_t"))
			Expect(objs[ds]).Should(ContainSubstring("name: spire-agent-socket-dir\n              readOnly: true"))
		})
	})
	Describe("spiffe-csi-driver.syncWave", func() {
		csiTmpl := "spire/charts/spiffe-csi-driver/templates/spiffe-csi-driver.yaml"
		It("renders the default sync-wave annotation on OpenShift", func() {
			objs, err := ValueStringRender(chart, `
global:
  openshift: true
`)
			Expect(err).Should(Succeed())
			Expect(objs[csiTmpl]).Should(ContainSubstring(`argocd.argoproj.io/sync-wave: "-1"`))
		})
		It("allows overriding the sync-wave number", func() {
			objs, err := ValueStringRender(chart, `
global:
  openshift: true
spiffe-csi-driver:
  syncWave: -2
`)
			Expect(err).Should(Succeed())
			Expect(objs[csiTmpl]).Should(ContainSubstring(`argocd.argoproj.io/sync-wave: "-2"`))
		})
		It("allows overriding the annotation via csiDriverAnnotations", func() {
			objs, err := ValueStringRender(chart, `
global:
  openshift: true
spiffe-csi-driver:
  csiDriverAnnotations:
    argocd.argoproj.io/sync-wave: "-5"
`)
			Expect(err).Should(Succeed())
			Expect(objs[csiTmpl]).Should(ContainSubstring(`argocd.argoproj.io/sync-wave: "-5"`))
		})
		It("does not render the sync-wave annotation when not on OpenShift", func() {
			objs, err := ValueStringRender(chart, ``)
			Expect(err).Should(Succeed())
			Expect(objs[csiTmpl]).ShouldNot(ContainSubstring("argocd.argoproj.io/sync-wave"))
		})
	})
	Describe("spire-server namespace PSA on OpenShift", func() {
		nsTmpl := "spire/templates/namespaces.yaml"
		It("enforces restricted PSA on vanilla Kubernetes", func() {
			objs, err := ValueStringRender(chart, `
global:
  spire:
    recommendations:
      enabled: true
      strictMode: false
    namespaces:
      server:
        create: true
`)
			Expect(err).Should(Succeed())
			Expect(objs[nsTmpl]).Should(ContainSubstring("pod-security.kubernetes.io/enforce: restricted"))
			Expect(objs[nsTmpl]).ShouldNot(ContainSubstring("security.openshift.io/scc.podSecurityLabelSync"))
		})
		It("defaults to privileged PSA on OpenShift when OIDC is enabled", func() {
			objs, err := ValueStringRender(chart, `
global:
  openshift: true
  spire:
    recommendations:
      enabled: true
      strictMode: false
    namespaces:
      server:
        create: true
`)
			Expect(err).Should(Succeed())
			Expect(objs[nsTmpl]).Should(ContainSubstring("pod-security.kubernetes.io/enforce: privileged"))
			Expect(objs[nsTmpl]).Should(ContainSubstring(`security.openshift.io/scc.podSecurityLabelSync: "false"`))
		})
		It("keeps restricted PSA on OpenShift when no CSI-mounting server workloads are enabled", func() {
			objs, err := ValueStringRender(chart, `
global:
  openshift: true
  spire:
    recommendations:
      enabled: true
      strictMode: false
    namespaces:
      server:
        create: true
spiffe-oidc-discovery-provider:
  enabled: false
`)
			Expect(err).Should(Succeed())
			Expect(objs[nsTmpl]).Should(ContainSubstring("pod-security.kubernetes.io/enforce: restricted"))
			Expect(objs[nsTmpl]).Should(ContainSubstring(`security.openshift.io/scc.podSecurityLabelSync: "false"`))
		})
		It("defaults to privileged PSA on OpenShift when upstream is enabled with OIDC disabled", func() {
			objs, err := ValueStringRender(chart, `
global:
  openshift: true
  spire:
    recommendations:
      enabled: true
      strictMode: false
    namespaces:
      server:
        create: true
spiffe-oidc-discovery-provider:
  enabled: false
upstream:
  enabled: true
`)
			Expect(err).Should(Succeed())
			Expect(objs[nsTmpl]).Should(ContainSubstring("pod-security.kubernetes.io/enforce: privileged"))
		})
		It("defaults to privileged PSA on OpenShift when spire-identity-exchange is enabled with OIDC disabled", func() {
			objs, err := ValueStringRender(chart, `
global:
  openshift: true
  spire:
    recommendations:
      enabled: true
      strictMode: false
    namespaces:
      server:
        create: true
spiffe-oidc-discovery-provider:
  enabled: false
spire-identity-exchange:
  enabled: true
`)
			Expect(err).Should(Succeed())
			Expect(objs[nsTmpl]).Should(ContainSubstring("pod-security.kubernetes.io/enforce: privileged"))
		})
		It("allows explicit server namespace label overrides to take precedence", func() {
			objs, err := ValueStringRender(chart, `
global:
  openshift: true
  spire:
    recommendations:
      enabled: true
      strictMode: false
    namespaces:
      server:
        create: true
        labels:
          pod-security.kubernetes.io/enforce: restricted
`)
			Expect(err).Should(Succeed())
			Expect(objs[nsTmpl]).Should(ContainSubstring("pod-security.kubernetes.io/enforce: restricted"))
		})
	})
	Describe("spire-server.externalServerSubject", func() {
		It("binds the external server's downstream RBAC to a ServiceAccount subject", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  externalServer: true
  externalServerSubject:
    kind: ServiceAccount
    name: spire-external
    namespace: spire-ext
`)
			Expect(err).Should(Succeed())
			roles := objs["spire/charts/spire-server/templates/roles.yaml"]
			Expect(roles).Should(ContainSubstring("kind: ServiceAccount"))
			Expect(roles).Should(ContainSubstring(`name: "spire-external"`))
			Expect(roles).Should(ContainSubstring(`namespace: "spire-ext"`))
		})
		It("binds the external server's downstream RBAC to a Group subject", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  externalServer: true
  externalServerSubject:
    kind: Group
    name: spire-admins
`)
			Expect(err).Should(Succeed())
			roles := objs["spire/charts/spire-server/templates/roles.yaml"]
			Expect(roles).Should(ContainSubstring("apiGroup: rbac.authorization.k8s.io"))
			Expect(roles).Should(ContainSubstring("kind: Group"))
			Expect(roles).Should(ContainSubstring(`name: "spire-admins"`))
		})
	})
	Describe("spire-server.updateStrategy", func() {
		It("maps to spec.strategy when kind is deployment", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  kind: deployment
  persistence:
    type: emptyDir
  keyManager:
    disk:
      enabled: false
    memory:
      enabled: true
  dataStore:
    sql:
      databaseType: postgres
      host: db.example.org
  updateStrategy:
    type: Recreate
`)
			Expect(err).Should(Succeed())
			serverResource := objs["spire/charts/spire-server/templates/server-resource.yaml"]
			Expect(serverResource).Should(ContainSubstring("kind: Deployment"))
			Expect(serverResource).Should(ContainSubstring("\n  strategy:\n    type: Recreate\n"))
		})

		It("maps to spec.updateStrategy when kind is statefulset", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  updateStrategy:
    type: OnDelete
`)
			Expect(err).Should(Succeed())
			serverResource := objs["spire/charts/spire-server/templates/server-resource.yaml"]
			Expect(serverResource).Should(ContainSubstring("kind: StatefulSet"))
			Expect(serverResource).Should(ContainSubstring("\n  updateStrategy:\n    type: OnDelete\n"))
		})

		It("renders neither field when left unset", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  replicaCount: 1
`)
			Expect(err).Should(Succeed())
			serverResource := objs["spire/charts/spire-server/templates/server-resource.yaml"]
			Expect(serverResource).ShouldNot(ContainSubstring("\n  strategy:"))
			Expect(serverResource).ShouldNot(ContainSubstring("\n  updateStrategy:"))
		})
	})
	Describe("spire-server.kind.deployment.sqlite3", func() {
		deployment := func(sql string) string {
			return `
spire-server:
  kind: deployment
  persistence:
    type: emptyDir
  keyManager:
    disk:
      enabled: false
    memory:
      enabled: true
  updateStrategy:
    type: Recreate
  dataStore:
    sql:
` + sql
		}

		It("renders a Deployment when the sqlite3 datastore is in memory", func() {
			objs, err := ValueStringRender(chart, deployment(`      inMemory: true
`))
			Expect(err).Should(Succeed())
			serverResource := objs["spire/charts/spire-server/templates/server-resource.yaml"]
			Expect(serverResource).Should(ContainSubstring("kind: Deployment"))
			Expect(serverResource).ShouldNot(ContainSubstring("kind: StatefulSet"))
		})

		It("rejects a file backed sqlite3 datastore", func() {
			_, err := ValueStringRender(chart, deployment(`      inMemory: false
`))
			Expect(err).Should(MatchError(ContainSubstring("sqlite3 can only be used in memory")))
		})
	})
	Describe("spire-server.dataStore.sql.inMemory", func() {
		It("builds a shared cache connection string and ignores file", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  dataStore:
    sql:
      inMemory: true
      file: /run/spire/data/datastore.sqlite3
`)
			Expect(err).Should(Succeed())
			Expect(objs["spire/charts/spire-server/templates/configmap.yaml"]).
				Should(ContainSubstring(`"connection_string": "memdb?mode=memory\u0026cache=shared"`))
		})

		It("keeps the file connection string when left off", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  dataStore:
    sql:
      file: /run/spire/data/datastore.sqlite3
`)
			Expect(err).Should(Succeed())
			Expect(objs["spire/charts/spire-server/templates/configmap.yaml"]).
				Should(ContainSubstring(`"connection_string": "/run/spire/data/datastore.sqlite3"`))
		})
	})
	Describe("spire-server.dataStore.sql.inMemory warnings", func() {
		notes := func(values string) string {
			objs, err := ValueStringRender(chart, values)
			ExpectWithOffset(1, err).Should(Succeed())
			return objs["spire/templates/NOTES.txt"]
		}
		safe := `
spire-server:
  dataStore:
    sql:
      inMemory: true
  controllerManager:
    enabled: true
    reconcile:
      clusterStaticEntries: true
  upstreamAuthority:
    vault:
      enabled: true
`

		It("stays quiet on the default values", func() {
			Expect(notes(`spire-server: {}`)).ShouldNot(ContainSubstring("Warning: dataStore.sql.inMemory"))
		})

		It("stays quiet when entries are reconciled and a CA is upstream", func() {
			Expect(notes(safe)).ShouldNot(ContainSubstring("Warning: dataStore.sql.inMemory"))
		})

		It("warns when nothing recreates the registration entries", func() {
			Expect(notes(`
spire-server:
  dataStore:
    sql:
      inMemory: true
  controllerManager:
    enabled: false
`)).Should(ContainSubstring("nothing recreates them"))
		})

		It("warns when the CA is also in memory with no upstream authority", func() {
			Expect(notes(`
spire-server:
  dataStore:
    sql:
      inMemory: true
  controllerManager:
    enabled: true
    reconcile:
      clusterStaticEntries: true
  keyManager:
    disk:
      enabled: false
    memory:
      enabled: true
`)).Should(ContainSubstring("mints a new CA on every restart"))
		})

		It("stays quiet on a deployment that cannot surge", func() {
			Expect(notes(safe + `
  kind: deployment
  persistence:
    type: emptyDir
  keyManager:
    disk:
      enabled: false
    memory:
      enabled: true
  updateStrategy:
    type: Recreate
`)).ShouldNot(ContainSubstring("Warning: dataStore.sql.inMemory"))
		})
	})
	Describe("spire-server.updateStrategy surge guard", func() {
		deployment := func(strategy string) string {
			return `
spire-server:
  kind: deployment
  persistence:
    type: emptyDir
  keyManager:
    disk:
      enabled: false
    memory:
      enabled: true
  dataStore:
    sql:
      inMemory: true
` + strategy
		}

		It("rejects an in-memory deployment that can surge", func() {
			_, err := ValueStringRender(chart, deployment(``))
			Expect(err).Should(MatchError(ContainSubstring("must not surge")))
		})

		It("rejects an explicit rolling update that can surge", func() {
			_, err := ValueStringRender(chart, deployment(`  updateStrategy:
    type: RollingUpdate
    rollingUpdate:
      maxSurge: 1
`))
			Expect(err).Should(MatchError(ContainSubstring("must not surge")))
		})

		It("accepts Recreate", func() {
			_, err := ValueStringRender(chart, deployment(`  updateStrategy:
    type: Recreate
`))
			Expect(err).Should(Succeed())
		})

		It("accepts a rolling update pinned to maxSurge 0", func() {
			_, err := ValueStringRender(chart, deployment(`  updateStrategy:
    type: RollingUpdate
    rollingUpdate:
      maxSurge: 0
      maxUnavailable: 1
`))
			Expect(err).Should(Succeed())
		})

		It("accepts maxSurge expressed as a percentage", func() {
			_, err := ValueStringRender(chart, deployment(`  updateStrategy:
    rollingUpdate:
      maxSurge: 0%
`))
			Expect(err).Should(Succeed())
		})

		It("leaves a file backed statefulset alone", func() {
			_, err := ValueStringRender(chart, `
spire-server:
  updateStrategy:
    type: RollingUpdate
`)
			Expect(err).Should(Succeed())
		})
	})
	Describe("spire-server webhook patch order", func() {
		It("preserves the rendered webhook order in every strategic-merge hook", func() {
			objs, err := ValueStringRender(chart, `
global:
  installAndUpgradeHooks:
    enabled: true
spire-server:
  enabled: true
  controllerManager:
    enabled: true
`)
			Expect(err).Should(Succeed())

			canonicalDocuments, err := decodeRenderedDocuments(objs["spire/charts/spire-server/templates/controller-manager-webhook.yaml"])
			Expect(err).Should(Succeed())
			Expect(canonicalDocuments).Should(HaveLen(1))
			Expect(canonicalDocuments[0].Kind).Should(Equal("ValidatingWebhookConfiguration"))
			canonicalNames := make([]string, 0, len(canonicalDocuments[0].Webhooks))
			for _, webhook := range canonicalDocuments[0].Webhooks {
				canonicalNames = append(canonicalNames, webhook.Name)
			}

			for _, hook := range []struct {
				name     string
				template string
			}{
				{name: "post-install", template: "spire/charts/spire-server/templates/post-install-hook.yaml"},
				{name: "pre-upgrade", template: "spire/charts/spire-server/templates/pre-upgrade-hook.yaml"},
				{name: "post-upgrade", template: "spire/charts/spire-server/templates/post-upgrade-hook.yaml"},
			} {
				documents, err := decodeRenderedDocuments(objs[hook.template])
				Expect(err).Should(Succeed())
				var jobs []renderedDocument
				for _, document := range documents {
					if document.Kind == "Job" && document.Metadata.Annotations["helm.sh/hook"] == hook.name {
						jobs = append(jobs, document)
					}
				}
				Expect(jobs).Should(HaveLen(1), hook.name)
				actualNames, err := patchWebhookNames(jobs[0])
				Expect(err).Should(Succeed())
				Expect(actualNames).Should(Equal(canonicalNames), hook.name)
			}
		})
	})
	Describe("spire-server webhook hooks disabled", func() {
		It("uses the configured failure policy and omits lifecycle Jobs", func() {
			objs, err := ValueStringRender(chart, `
global:
  installAndUpgradeHooks:
    enabled: false
spire-server:
  controllerManager:
    enabled: true
    validatingWebhookConfiguration:
      failurePolicy: Fail
`)
			Expect(err).Should(Succeed())

			canonicalDocuments, err := decodeRenderedDocuments(objs["spire/charts/spire-server/templates/controller-manager-webhook.yaml"])
			Expect(err).Should(Succeed())
			Expect(canonicalDocuments).Should(HaveLen(1))
			Expect(canonicalDocuments[0].Webhooks).Should(HaveLen(2))
			for _, webhook := range canonicalDocuments[0].Webhooks {
				Expect(webhook.FailurePolicy).Should(Equal("Fail"))
			}

			for _, template := range []string{
				"spire/charts/spire-server/templates/post-install-hook.yaml",
				"spire/charts/spire-server/templates/pre-upgrade-hook.yaml",
				"spire/charts/spire-server/templates/post-upgrade-hook.yaml",
			} {
				documents, err := decodeRenderedDocuments(objs[template])
				Expect(err).Should(Succeed())
				for _, document := range documents {
					Expect(document.Kind).ShouldNot(Equal("Job"), template)
				}
			}
		})
	})
	Describe("spire-server.telemetry.podMonitor controller-manager ports", func() {
		podMonitorTmpl := "spire/charts/spire-server/templates/podmonitor.yaml"
		serverTmpl := "spire/charts/spire-server/templates/server-resource.yaml"

		It("labels every endpoint with the server instance", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  controllerManager:
    enabled: true
  telemetry:
    prometheus:
      enabled: true
      podMonitor:
        enabled: true
`)
			Expect(err).Should(Succeed())
			podMonitor := objs[podMonitorTmpl]
			Expect(strings.Count(podMonitor, "targetLabel: spire_server")).Should(Equal(strings.Count(podMonitor, "- port: ")))
			Expect(podMonitor).Should(ContainSubstring("replacement: spire-server"))
		})

		It("targets the real main controller-manager port name, not the legacy prom-cm", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  controllerManager:
    enabled: true
  telemetry:
    prometheus:
      enabled: true
      podMonitor:
        enabled: true
`)
			Expect(err).Should(Succeed())
			podMonitor := objs[podMonitorTmpl]
			Expect(podMonitor).Should(ContainSubstring("- port: prom"))
			Expect(podMonitor).Should(ContainSubstring("- port: pm-cm"))
			// Regression: the PodMonitor used to hardcode a port name the container never renders.
			Expect(podMonitor).ShouldNot(ContainSubstring("prom-cm"))
			// The endpoint must match the actual container port.
			Expect(objs[serverTmpl]).Should(ContainSubstring("name: pm-cm"))
		})

		It("enumerates external controller-managers, honouring auto-suffix and prometheusPortName override", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  controllerManager:
    enabled: true
  telemetry:
    prometheus:
      enabled: true
      podMonitor:
        enabled: true
  kubeConfigs:
    child01:
      kubeConfig: |
        apiVersion: v1
        kind: Config
    verylongclustername:
      kubeConfig: |
        apiVersion: v1
        kind: Config
  externalControllerManagers:
    enabled: true
    clusters:
      child01:
        kubeConfigName: child01
      verylongclustername:
        kubeConfigName: verylongclustername
        prometheusPortName: prom-ext2
`)
			Expect(err).Should(Succeed())
			podMonitor := objs[podMonitorTmpl]
			server := objs[serverTmpl]
			// Auto-suffixed external CM and the overridden one must both be scraped,
			// and each endpoint must match a real container port name.
			for _, port := range []string{"pm-cm", "pm-cm-child01", "prom-ext2"} {
				Expect(podMonitor).Should(ContainSubstring("- port: " + port))
				Expect(server).Should(ContainSubstring("name: " + port))
			}
		})

		It("derives external controller-managers from kubeConfigs when clusters is the default {}", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  controllerManager:
    enabled: true
  telemetry:
    prometheus:
      enabled: true
      podMonitor:
        enabled: true
  kubeConfigs:
    child01:
      kubeConfig: |
        apiVersion: v1
        kind: Config
    child02:
      kubeConfig: |
        apiVersion: v1
        kind: Config
  externalControllerManagers:
    enabled: true
    clusters: {}
`)
			Expect(err).Should(Succeed())
			podMonitor := objs[podMonitorTmpl]
			server := objs[serverTmpl]
			// clusters={} (the chart default) falls back to kubeConfigs, so each
			// kubeConfig-derived controller-manager must be scraped and match its port.
			for _, port := range []string{"pm-cm", "pm-cm-child01", "pm-cm-child02"} {
				Expect(podMonitor).Should(ContainSubstring("- port: " + port))
				Expect(server).Should(ContainSubstring("name: " + port))
			}
		})
	})
	Describe("spire-server.dataStore.sql.postgres passwordless", func() {
		It("omits password and the -dbpw Secret for cert auth with an empty password", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  dataStore:
    sql:
      databaseType: postgres
      host: db.example.org
      username: spire
      password: ""
      rootCAPath: /run/spire/db-ca/ca.crt
      clientCertPath: /run/spire/db-certs/tls.crt
      clientKeyPath: /run/spire/db-certs/tls.key
`)
			Expect(err).Should(Succeed())
			Expect(objs["spire/charts/spire-server/templates/configmap.yaml"]).
				ShouldNot(ContainSubstring("password=${DBPW}"))
			Expect(objs["spire/charts/spire-server/templates/configmap.yaml"]).
				Should(ContainSubstring("sslrootcert=/run/spire/db-ca/ca.crt"))
			Expect(objs["spire/charts/spire-server/templates/secret.yaml"]).
				ShouldNot(ContainSubstring("kind: Secret"))
			Expect(objs["spire/charts/spire-server/templates/server-resource.yaml"]).
				ShouldNot(ContainSubstring("name: DBPW"))
		})

		It("keeps the password token and DBPW env when an external secret provides the password", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  dataStore:
    sql:
      databaseType: postgres
      host: db.example.org
      username: spire
      password: ""
      externalSecret:
        enabled: true
        name: my-db-secret
        key: password
`)
			Expect(err).Should(Succeed())
			Expect(objs["spire/charts/spire-server/templates/configmap.yaml"]).
				Should(ContainSubstring("password=${DBPW}"))
			serverResource := objs["spire/charts/spire-server/templates/server-resource.yaml"]
			Expect(serverResource).Should(ContainSubstring("name: DBPW"))
			Expect(serverResource).Should(ContainSubstring("name: my-db-secret"))
		})

		It("keeps the RODBPW env when a read-only external secret provides the password", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  dataStore:
    sql:
      databaseType: postgres
      host: db.example.org
      username: spire
      password: ""
      rootCAPath: /run/spire/db-ca/ca.crt
      clientCertPath: /run/spire/db-certs/tls.crt
      clientKeyPath: /run/spire/db-certs/tls.key
      readOnly:
        enabled: true
        host: ro.example.org
        username: spire
        password: ""
        externalSecret:
          enabled: true
          name: my-ro-db-secret
          key: password
`)
			Expect(err).Should(Succeed())
			Expect(objs["spire/charts/spire-server/templates/configmap.yaml"]).
				Should(ContainSubstring("password=${RODBPW}"))
			serverResource := objs["spire/charts/spire-server/templates/server-resource.yaml"]
			Expect(serverResource).Should(ContainSubstring("name: RODBPW"))
			Expect(serverResource).Should(ContainSubstring("name: my-ro-db-secret"))
		})
	})
	Describe("spire-server.dataStore.sql.azure_postgres", func() {
		It("renders the Entra ID datastore type with workload identity and no password", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  dataStore:
    sql:
      databaseType: azure_postgres
      host: spire.postgres.database.azure.com
      username: spire-server
      options:
        - sslmode: verify-full
      rootCAPath: /run/spire/db-ca/ca.pem
`)
			Expect(err).Should(Succeed())
			configMap := objs["spire/charts/spire-server/templates/configmap.yaml"]
			Expect(configMap).Should(ContainSubstring(`"azure_postgres"`))
			Expect(configMap).Should(ContainSubstring(`"auth_type": "workload_identity"`))
			Expect(configMap).Should(ContainSubstring("host=spire.postgres.database.azure.com port=5432 sslmode=verify-full sslrootcert=/run/spire/db-ca/ca.pem"))
			Expect(configMap).ShouldNot(ContainSubstring("password="))
			Expect(objs["spire/charts/spire-server/templates/secret.yaml"]).
				ShouldNot(ContainSubstring("kind: Secret"))
			Expect(objs["spire/charts/spire-server/templates/server-resource.yaml"]).
				ShouldNot(ContainSubstring("name: DBPW"))
		})

		It("passes the client ID for a user-assigned managed identity", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  dataStore:
    sql:
      databaseType: azure_postgres
      host: spire.postgres.database.azure.com
      username: spire-server
      azure:
        authType: user_managed_identity
        clientID: 11111111-1111-1111-1111-111111111111
`)
			Expect(err).Should(Succeed())
			configMap := objs["spire/charts/spire-server/templates/configmap.yaml"]
			Expect(configMap).Should(ContainSubstring(`"auth_type": "user_managed_identity"`))
			Expect(configMap).Should(ContainSubstring(`"client_id": "11111111-1111-1111-1111-111111111111"`))
		})

		It("rejects a password", func() {
			_, err := ValueStringRender(chart, `
spire-server:
  dataStore:
    sql:
      databaseType: azure_postgres
      host: spire.postgres.database.azure.com
      username: spire-server
      password: hunter2
`)
			Expect(err).Should(HaveOccurred())
			Expect(err.Error()).Should(ContainSubstring("azure_postgres authenticates with a Microsoft Entra ID token"))
		})

		It("rejects a user-assigned identity without a client or resource ID", func() {
			_, err := ValueStringRender(chart, `
spire-server:
  dataStore:
    sql:
      databaseType: azure_postgres
      host: spire.postgres.database.azure.com
      username: spire-server
      azure:
        authType: user_managed_identity
`)
			Expect(err).Should(HaveOccurred())
			Expect(err.Error()).Should(ContainSubstring("needs clientID or managedIdentityResourceID"))
		})
	})
	Describe("spire-server.controllerManager metrics", func() {
		configMapTmpl := "spire/charts/spire-server/templates/controller-manager-configmap.yaml"
		It("disables metrics when prometheus is off", func() {
			objs, err := ValueStringRender(chart, ``)
			Expect(err).Should(Succeed())
			Expect(objs[configMapTmpl]).Should(ContainSubstring(`bindAddress: "0"`))
		})
		It("binds metrics when prometheus is on", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  telemetry:
    prometheus:
      enabled: true
`)
			Expect(err).Should(Succeed())
			Expect(objs[configMapTmpl]).Should(ContainSubstring("bindAddress: 0.0.0.0:8082"))
		})
	})
	Describe("spire-server.controllerManager.cacheNamespaces", func() {
		configMapTmpl := "spire/charts/spire-server/templates/controller-manager-configmap.yaml"
		It("renders for the primary controller manager", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  controllerManager:
    enabled: true
    cacheNamespaces:
      spire-server: {}
`)
			Expect(err).Should(Succeed())
			Expect(objs[configMapTmpl]).Should(ContainSubstring("cacheNamespaces"))
			Expect(objs[configMapTmpl]).Should(ContainSubstring("spire-server: {}"))
		})
		It("applies externalControllerManagers.defaults.cacheNamespaces to every generated cluster config", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  controllerManager:
    enabled: false
  externalControllerManagers:
    enabled: true
    defaults:
      className: test-class
      cacheNamespaces:
        spire-server: {}
    clusters:
      child1: {}
`)
			Expect(err).Should(Succeed())
			Expect(objs[configMapTmpl]).Should(ContainSubstring("cacheNamespaces"))
			Expect(objs[configMapTmpl]).Should(ContainSubstring("spire-server: {}"))
		})
		It("lets a per-cluster override take precedence over externalControllerManagers.defaults", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  controllerManager:
    enabled: false
  externalControllerManagers:
    enabled: true
    defaults:
      className: test-class
      cacheNamespaces:
        default-ns: {}
    clusters:
      child1:
        cacheNamespaces:
          override-ns: {}
`)
			Expect(err).Should(Succeed())
			Expect(objs[configMapTmpl]).Should(ContainSubstring("override-ns: {}"))
			Expect(objs[configMapTmpl]).ShouldNot(ContainSubstring("default-ns: {}"))
		})
	})
	Describe("spire-server.controllerManager.tlsConfig", func() {
		configMapTmpl := "spire/charts/spire-server/templates/controller-manager-configmap.yaml"
		It("is omitted by default", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  controllerManager:
    enabled: true
`)
			Expect(err).Should(Succeed())
			Expect(objs[configMapTmpl]).ShouldNot(ContainSubstring("tlsConfig"))
		})
		It("renders into the primary controller manager config", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  controllerManager:
    enabled: true
    tlsConfig:
      minTLSVersion: VersionTLS13
      curvePreferences:
        - X25519MLKEM768
        - X25519
`)
			Expect(err).Should(Succeed())
			var configMap struct {
				Data map[string]string `json:"data"`
			}
			Expect(yamlutil.NewYAMLOrJSONDecoder(strings.NewReader(objs[configMapTmpl]), 4096).Decode(&configMap)).Should(Succeed())
			var config struct {
				TLSConfig struct {
					MinTLSVersion    string   `json:"minTLSVersion"`
					CipherSuites     []string `json:"cipherSuites"`
					CurvePreferences []string `json:"curvePreferences"`
				} `json:"tlsConfig"`
			}
			Expect(yamlutil.NewYAMLOrJSONDecoder(strings.NewReader(configMap.Data["controller-manager-config.yaml"]), 4096).Decode(&config)).Should(Succeed())
			Expect(config.TLSConfig.MinTLSVersion).Should(Equal("VersionTLS13"))
			Expect(config.TLSConfig.CipherSuites).Should(BeEmpty())
			Expect(config.TLSConfig.CurvePreferences).Should(Equal([]string{"X25519MLKEM768", "X25519"}))
		})
		It("is omitted when the validating webhook is disabled", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  controllerManager:
    enabled: true
    validatingWebhookConfiguration:
      enabled: false
    tlsConfig:
      minTLSVersion: VersionTLS13
`)
			Expect(err).Should(Succeed())
			Expect(objs[configMapTmpl]).ShouldNot(ContainSubstring("tlsConfig"))
		})
	})
	Describe("spire-server.externalControllerManagers.resources", func() {
		serverTmpl := "spire/charts/spire-server/templates/server-resource.yaml"
		It("uses local, external default, and per-cluster resources independently", func() {
			objs, err := ValueStringRender(chart, `
spire-server:
  controllerManager:
    enabled: true
    resources:
      requests:
        cpu: 25m
        memory: 128Mi
      limits:
        cpu: 250m
        memory: 256Mi
  externalControllerManagers:
    enabled: true
    defaults:
      resources:
        requests:
          cpu: 50m
          memory: 256Mi
        limits:
          cpu: 500m
          memory: 512Mi
    clusters:
      child-default: {}
      child-override:
        resources:
          requests:
            cpu: 200m
          limits:
            memory: 1Gi
`)
			Expect(err).Should(Succeed())
			server := objs[serverTmpl]
			controllerBlock := func(name string) string {
				start := strings.Index(server, "- name: "+name+"\n")
				Expect(start).To(BeNumerically(">=", 0))
				end := strings.Index(server[start+1:], "\n        - name: spire-controller-manager")
				if end < 0 {
					return server[start:]
				}
				return server[start : start+end+1]
			}
			Expect(controllerBlock("spire-controller-manager")).Should(ContainSubstring(`resources:
            limits:
              cpu: 250m
              memory: 256Mi
            requests:
              cpu: 25m
              memory: 128Mi`))
			Expect(controllerBlock("spire-controller-manager-child-default")).Should(ContainSubstring(`resources:
            limits:
              cpu: 500m
              memory: 512Mi
            requests:
              cpu: 50m
              memory: 256Mi`))
			Expect(controllerBlock("spire-controller-manager-child-override")).Should(ContainSubstring(`resources:
            limits:
              cpu: 500m
              memory: 1Gi
            requests:
              cpu: 200m
              memory: 256Mi`))
		})
	})
	Describe("gatewayAPI.gateway.infrastructure", func() {
		It("passes infrastructure through to the shared Gateway spec when set", func() {
			objs, err := ValueStringRender(chart, `
gatewayAPI:
  gateway:
    enabled: true
    className: istio
    infrastructure:
      annotations:
        service.beta.kubernetes.io/aws-load-balancer-scheme: internal
`)
			Expect(err).Should(Succeed())
			gateway := objs["spire/templates/gateway.yaml"]
			Expect(gateway).Should(ContainSubstring("infrastructure:"))
			Expect(gateway).Should(ContainSubstring("service.beta.kubernetes.io/aws-load-balancer-scheme: internal"))
		})
	})
})

var _ = Describe("spire-server.gcpWorkloadIdentity", func() {
	chart, err := helmloader.Load("../../charts/spire")
	Expect(err).Should(Succeed())
	provider := "projects/123/locations/global/workloadIdentityPools/pool/providers/prov"
	It("renders the credential config, token volume and env", func() {
		objs, err := ValueStringRender(chart, "spire-server:\n  gcpWorkloadIdentity:\n    enabled: true\n    providerResource: "+provider)
		Expect(err).Should(Succeed())
		var configMap struct {
			Data map[string]string `json:"data"`
		}
		rendered := objs["spire/charts/spire-server/templates/gcp-workload-identity-configmap.yaml"]
		Expect(yamlutil.NewYAMLOrJSONDecoder(strings.NewReader(rendered), 4096).Decode(&configMap)).Should(Succeed())
		var credConfig map[string]any
		Expect(json.Unmarshal([]byte(configMap.Data["credential-configuration.json"]), &credConfig)).Should(Succeed())
		Expect(credConfig).Should(HaveKeyWithValue("audience", "//iam.googleapis.com/"+provider))
		Expect(credConfig).Should(HaveKeyWithValue("credential_source", HaveKeyWithValue("file", "/var/run/secrets/gcp-wif/token")))
		server := objs["spire/charts/spire-server/templates/server-resource.yaml"]
		Expect(server).Should(ContainSubstring("audience: https://iam.googleapis.com/" + provider))
		Expect(server).Should(ContainSubstring("value: /etc/gcp-wif/credential-configuration.json"))
		Expect(server).Should(ContainSubstring("name: spire-server-gcp-wif"))
	})
	It("requires providerResource", func() {
		_, err := ValueStringRender(chart, "spire-server:\n  gcpWorkloadIdentity:\n    enabled: true")
		Expect(err).Should(MatchError(ContainSubstring("gcpWorkloadIdentity.providerResource is required")))
	})
	It("rejects secrets.gcp.applicationCredentials alongside it", func() {
		_, err := ValueStringRender(chart, "spire-server:\n  secrets:\n    gcp:\n      applicationCredentials: x\n  gcpWorkloadIdentity:\n    enabled: true\n    providerResource: "+provider)
		Expect(err).Should(MatchError(ContainSubstring("gcpWorkloadIdentity and secrets.gcp.applicationCredentials")))
	})
	It("renders nothing when disabled", func() {
		objs, err := ValueStringRender(chart, "")
		Expect(err).Should(Succeed())
		Expect(objs["spire/charts/spire-server/templates/server-resource.yaml"]).ShouldNot(ContainSubstring("gcp-wif"))
	})
})

var _ = Describe("extraManifests", func() {
	values := `
extraManifests:
  - apiVersion: v1
    kind: ConfigMap
    metadata:
      name: "{{ .Release.Name }}-extra"
      namespace: "{{ .Release.Namespace }}"
  - |
    apiVersion: v1
    kind: ConfigMap
    metadata:
      name: {{ .Release.Name }}-string
`
	DescribeTable("renders map and string entries through tpl", func(path string) {
		chart, err := helmloader.Load(path)
		Expect(err).Should(Succeed())
		objs, err := ValueStringRender(chart, values)
		Expect(err).Should(Succeed())
		var names []string
		for _, rendered := range objs {
			decoder := yamlutil.NewYAMLOrJSONDecoder(strings.NewReader(rendered), 4096)
			for {
				var doc struct {
					Kind     string `json:"kind"`
					Metadata struct {
						Name      string `json:"name"`
						Namespace string `json:"namespace"`
					} `json:"metadata"`
				}
				if decoder.Decode(&doc) != nil {
					break
				}
				names = append(names, doc.Metadata.Name+"/"+doc.Metadata.Namespace)
			}
		}
		Expect(names).Should(ContainElements("spire-extra/spire-server", "spire-string/"))
	},
		Entry("spire", "../../charts/spire"),
		Entry("spire-nested", "../../charts/spire-nested"),
	)
})

var _ = Describe("spire-server.keyManager.gcpKMS", func() {
	chart, err := helmloader.Load("../../charts/spire")
	Expect(err).Should(Succeed())
	base := "spire-server:\n  keyManager:\n    disk:\n      enabled: false\n    gcpKMS:\n      enabled: true\n"
	It("renders plugin data, the policy ConfigMap and the credentials mount", func() {
		objs, err := ValueStringRender(chart, base+`      keyRing: projects/p/locations/global/keyRings/r
      keyIdentifierValue:
        enabled: true
        identifier: server-a
      keyPolicy:
        policy:
          bindings:
            - role: roles/cloudkms.admin
              members: [serviceAccount:a@p.iam.gserviceaccount.com]
      serviceAccountKey:
        existingSecret: gcp-sa
`)
		Expect(err).Should(Succeed())
		var configMap struct {
			Data map[string]string `json:"data"`
		}
		rendered := objs["spire/charts/spire-server/templates/configmap.yaml"]
		Expect(yamlutil.NewYAMLOrJSONDecoder(strings.NewReader(rendered), 4096).Decode(&configMap)).Should(Succeed())
		var config struct {
			Plugins struct {
				KeyManager []map[string]struct {
					PluginData map[string]any `json:"plugin_data"`
				} `json:"KeyManager"`
			} `json:"plugins"`
		}
		Expect(json.Unmarshal([]byte(configMap.Data["server.conf"]), &config)).Should(Succeed())
		Expect(config.Plugins.KeyManager).Should(HaveLen(1))
		Expect(config.Plugins.KeyManager[0]["gcp_kms"].PluginData).Should(Equal(map[string]any{
			"key_ring":             "projects/p/locations/global/keyRings/r",
			"key_identifier_value": "server-a",
			"key_policy_file":      "/run/spire/gcp-kms/policy/policy.json",
			"service_account_file": "/run/spire/gcp-kms/credentials/service-account.json",
		}))
		Expect(objs["spire/charts/spire-server/templates/gcp-kms.yaml"]).Should(ContainSubstring(`"role": "roles/cloudkms.admin"`))
		Expect(objs["spire/charts/spire-server/templates/gcp-kms.yaml"]).ShouldNot(ContainSubstring("kind: Secret"))
		server := objs["spire/charts/spire-server/templates/server-resource.yaml"]
		Expect(server).Should(ContainSubstring("secretName: gcp-sa"))
		Expect(server).Should(ContainSubstring("name: spire-server-gcp-kms"))
	})
	It("stores an inline service account key in a Secret", func() {
		objs, err := ValueStringRender(chart, base+"      keyRing: r\n      keyIdentifierFile:\n        enabled: true\n      serviceAccountKey:\n        json:\n          type: service_account\n")
		Expect(err).Should(Succeed())
		Expect(objs["spire/charts/spire-server/templates/gcp-kms.yaml"]).Should(ContainSubstring("service-account.json: eyJ0eXBlIjoic2VydmljZV9hY2NvdW50In0="))
		Expect(objs["spire/charts/spire-server/templates/server-resource.yaml"]).Should(ContainSubstring("secretName: spire-server-gcp-kms"))
	})
	It("accepts the policy and key as JSON strings", func() {
		objs, err := ValueStringRender(chart, base+"      keyRing: r\n      keyIdentifierFile:\n        enabled: true\n      keyPolicy:\n        policy: '{\"bindings\": []}'\n      serviceAccountKey:\n        json: '{\"type\":\"service_account\"}'\n")
		Expect(err).Should(Succeed())
		Expect(objs["spire/charts/spire-server/templates/gcp-kms.yaml"]).Should(ContainSubstring(`{"bindings": []}`))
		Expect(objs["spire/charts/spire-server/templates/gcp-kms.yaml"]).Should(ContainSubstring("service-account.json: eyJ0eXBlIjoic2VydmljZV9hY2NvdW50In0="))
	})
	It("requires keyRing", func() {
		_, err := ValueStringRender(chart, base)
		Expect(err).Should(MatchError(ContainSubstring("keyManager.gcpKMS.keyRing is required")))
	})
	It("rejects both key identifier options", func() {
		_, err := ValueStringRender(chart, base+"      keyRing: r\n      keyIdentifierFile:\n        enabled: true\n      keyIdentifierValue:\n        enabled: true\n")
		Expect(err).Should(MatchError(ContainSubstring("only enable one of keyManager.gcpKMS")))
	})
	It("warns when keyIdentifierFile has no persistence", func() {
		file := base + "      keyRing: r\n      keyIdentifierFile:\n        enabled: true\n"
		objs, err := ValueStringRender(chart, file)
		Expect(err).Should(Succeed())
		Expect(objs["spire/templates/NOTES.txt"]).ShouldNot(ContainSubstring("keyManager.gcpKMS.keyIdentifierFile is set"))
		objs, err = ValueStringRender(chart, file+"  persistence:\n    type: emptyDir\n")
		Expect(err).Should(Succeed())
		Expect(objs["spire/templates/NOTES.txt"]).Should(ContainSubstring("keyManager.gcpKMS.keyIdentifierFile is set with persistence.type emptyDir"))
	})
	It("requires a key identifier option", func() {
		_, err := ValueStringRender(chart, base+"      keyRing: r\n")
		Expect(err).Should(MatchError(ContainSubstring("Enable one of keyManager.gcpKMS keyIdentifierFile or keyIdentifierValue")))
	})
})

var _ = Describe("spire-server.keyManager.azureKeyVault", func() {
	chart, err := helmloader.Load("../../charts/spire")
	Expect(err).Should(Succeed())
	base := "spire-server:\n  keyManager:\n    disk:\n      enabled: false\n    azureKeyVault:\n      enabled: true\n"
	It("renders plugin data and reads the app secret from an existing Secret", func() {
		objs, err := ValueStringRender(chart, base+`      keyVaultURI: https://vault.vault.azure.net/
      keyIdentifierValue:
        enabled: true
        identifier: server-a
      tenantID: tenant
      subscriptionID: sub
      appID: app
      existingSecret: azure-app
`)
		Expect(err).Should(Succeed())
		var configMap struct {
			Data map[string]string `json:"data"`
		}
		rendered := objs["spire/charts/spire-server/templates/configmap.yaml"]
		Expect(yamlutil.NewYAMLOrJSONDecoder(strings.NewReader(rendered), 4096).Decode(&configMap)).Should(Succeed())
		var config struct {
			Plugins struct {
				KeyManager []map[string]struct {
					PluginData map[string]any `json:"plugin_data"`
				} `json:"KeyManager"`
			} `json:"plugins"`
		}
		Expect(json.Unmarshal([]byte(configMap.Data["server.conf"]), &config)).Should(Succeed())
		Expect(config.Plugins.KeyManager).Should(HaveLen(1))
		Expect(config.Plugins.KeyManager[0]["azure_key_vault"].PluginData).Should(Equal(map[string]any{
			"key_vault_uri":        "https://vault.vault.azure.net/",
			"key_identifier_value": "server-a",
			"tenant_id":            "tenant",
			"subscription_id":      "sub",
			"app_id":               "app",
			"app_secret":           "${AZURE_KEY_VAULT_APP_SECRET}",
		}))
		Expect(objs["spire/charts/spire-server/templates/server-resource.yaml"]).Should(ContainSubstring("name: azure-app\n                key: AZURE_KEY_VAULT_APP_SECRET"))
		Expect(objs["spire/charts/spire-server/templates/cloud-secret.yaml"]).ShouldNot(ContainSubstring("kind: Secret"))
	})
	It("stores an inline app secret in the cloud Secret", func() {
		objs, err := ValueStringRender(chart, base+"      keyVaultURI: u\n      keyIdentifierFile:\n        enabled: true\n      tenantID: t\n      subscriptionID: s\n      appID: a\n      appSecret: s3cret\n")
		Expect(err).Should(Succeed())
		Expect(objs["spire/charts/spire-server/templates/cloud-secret.yaml"]).Should(ContainSubstring("AZURE_KEY_VAULT_APP_SECRET:"))
		Expect(objs["spire/charts/spire-server/templates/server-resource.yaml"]).Should(ContainSubstring("name: spire-server-cloud\n                key: AZURE_KEY_VAULT_APP_SECRET"))
	})
	It("requires the full set of app credentials", func() {
		_, err := ValueStringRender(chart, base+"      keyVaultURI: u\n      keyIdentifierFile:\n        enabled: true\n      appID: a\n")
		Expect(err).Should(MatchError(ContainSubstring("keyManager.azureKeyVault app credentials need tenantID, subscriptionID, appID and appSecret or existingSecret")))
	})
	It("rejects appSecret together with existingSecret", func() {
		_, err := ValueStringRender(chart, base+"      keyVaultURI: u\n      keyIdentifierFile:\n        enabled: true\n      tenantID: t\n      subscriptionID: s\n      appID: a\n      appSecret: s3cret\n      existingSecret: azure-app\n")
		Expect(err).Should(MatchError(ContainSubstring("Set only one of keyManager.azureKeyVault appSecret or existingSecret")))
	})
	It("rejects tenantID without the other app credentials", func() {
		_, err := ValueStringRender(chart, base+"      keyVaultURI: u\n      keyIdentifierFile:\n        enabled: true\n      tenantID: t\n")
		Expect(err).Should(MatchError(ContainSubstring("keyManager.azureKeyVault app credentials need tenantID, subscriptionID, appID and appSecret or existingSecret")))
	})
	It("requires keyVaultURI", func() {
		_, err := ValueStringRender(chart, base)
		Expect(err).Should(MatchError(ContainSubstring("keyManager.azureKeyVault.keyVaultURI is required")))
	})
	It("rejects both key identifier options", func() {
		_, err := ValueStringRender(chart, base+"      keyVaultURI: u\n      keyIdentifierFile:\n        enabled: true\n      keyIdentifierValue:\n        enabled: true\n")
		Expect(err).Should(MatchError(ContainSubstring("only enable one of keyManager.azureKeyVault")))
	})
	It("warns when keyIdentifierFile has no persistence", func() {
		file := base + "      keyVaultURI: https://v.vault.azure.net/\n      keyIdentifierFile:\n        enabled: true\n"
		objs, err := ValueStringRender(chart, file)
		Expect(err).Should(Succeed())
		Expect(objs["spire/templates/NOTES.txt"]).ShouldNot(ContainSubstring("keyManager.azureKeyVault.keyIdentifierFile is set"))
		objs, err = ValueStringRender(chart, file+"  persistence:\n    type: emptyDir\n")
		Expect(err).Should(Succeed())
		Expect(objs["spire/templates/NOTES.txt"]).Should(ContainSubstring("keyManager.azureKeyVault.keyIdentifierFile is set with persistence.type emptyDir"))
	})
	It("requires a key identifier option", func() {
		_, err := ValueStringRender(chart, base+"      keyVaultURI: https://v.vault.azure.net/\n")
		Expect(err).Should(MatchError(ContainSubstring("Enable one of keyManager.azureKeyVault keyIdentifierFile or keyIdentifierValue")))
	})
})

var _ = Describe("spire-server.controllerManager probes", func() {
	chart, err := helmloader.Load("../../charts/spire")
	if err != nil {
		panic(err)
	}
	serverTmpl := "spire/charts/spire-server/templates/server-resource.yaml"
	external := `
  kubeConfigs:
    child01:
      kubeConfig: |
        apiVersion: v1
        kind: Config
    child02:
      kubeConfig: |
        apiVersion: v1
        kind: Config
  externalControllerManagers:
    enabled: true
`
	// The controller manager containers are the only ones probing /healthz and /readyz.
	probes := func(values string) (int, int, string) {
		objs, err := ValueStringRender(chart, values)
		Expect(err).Should(Succeed())
		server := objs[serverTmpl]
		return strings.Count(server, "path: /healthz"), strings.Count(server, "path: /readyz"), server
	}

	It("enables both probes by default", func() {
		liveness, readiness, server := probes(`
spire-server:
  controllerManager:
    enabled: true
`)
		Expect(liveness).Should(Equal(1))
		Expect(readiness).Should(Equal(1))
		Expect(server).ShouldNot(ContainSubstring("enabled: true"))
	})

	It("disables the liveness probe on its own", func() {
		liveness, readiness, _ := probes(`
spire-server:
  controllerManager:
    enabled: true
    livenessProbe:
      enabled: false
`)
		Expect(liveness).Should(Equal(0))
		Expect(readiness).Should(Equal(1))
	})

	It("disables the readiness probe on its own", func() {
		liveness, readiness, _ := probes(`
spire-server:
  controllerManager:
    enabled: true
    readinessProbe:
      enabled: false
`)
		Expect(liveness).Should(Equal(1))
		Expect(readiness).Should(Equal(0))
	})

	It("enables both probes on external controller managers by default", func() {
		liveness, readiness, _ := probes(`
spire-server:
  controllerManager:
    enabled: true
` + external)
		Expect(liveness).Should(Equal(3))
		Expect(readiness).Should(Equal(3))
	})

	It("disables the probes for all external controller managers through the defaults", func() {
		liveness, readiness, server := probes(`
spire-server:
  controllerManager:
    enabled: true
` + external + `
    defaults:
      livenessProbe:
        enabled: false
      readinessProbe:
        enabled: false
`)
		Expect(liveness).Should(Equal(1))
		Expect(readiness).Should(Equal(1))
		Expect(server).Should(ContainSubstring("port: hp-cm\n"))
		Expect(server).ShouldNot(ContainSubstring("port: hp-cm-child01"))
		Expect(server).ShouldNot(ContainSubstring("port: hp-cm-child02"))
	})

	It("lets a cluster override the external defaults", func() {
		liveness, readiness, server := probes(`
spire-server:
  controllerManager:
    enabled: true
` + external + `
    defaults:
      livenessProbe:
        enabled: false
    clusters:
      child01:
        livenessProbe:
          enabled: true
      child02:
        readinessProbe:
          enabled: false
`)
		// liveness: internal + child01, readiness: internal + child01
		Expect(liveness).Should(Equal(2))
		Expect(readiness).Should(Equal(2))
		Expect(server).Should(ContainSubstring("port: hp-cm-child01"))
		Expect(server).ShouldNot(ContainSubstring("port: hp-cm-child02"))
	})
})
