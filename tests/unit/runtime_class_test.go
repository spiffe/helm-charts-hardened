package unit_test

import (
	"fmt"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	helmloader "helm.sh/helm/v3/pkg/chart/loader"
	yamlutil "k8s.io/apimachinery/pkg/util/yaml"
)

var _ = Describe("runtimeClassName", func() {
	for _, workload := range []struct {
		name   string
		chart  string
		values string
	}{
		{"server StatefulSet", "spire-server", ""},
		{"server Deployment", "spire-server", `  kind: deployment
  persistence:
    type: emptyDir
  dataStore:
    sql:
      inMemory: true
  updateStrategy:
    type: Recreate
  keyManager:
    disk:
      enabled: false
    memory:
      enabled: true
`},
		{"OIDC provider", "spiffe-oidc-discovery-provider", ""},
	} {
		Describe(workload.name, func() {
			DescribeTable("selects only the requested Pod runtime", func(setting, expected string) {
				chart, err := helmloader.Load("../../charts/spire")
				Expect(err).Should(Succeed())
				values := workload.chart + ":\n" + workload.values + setting
				if workload.values == "" && setting == "" {
					values = ""
				}
				objects, err := ValueStringRender(chart, values)
				Expect(err).Should(Succeed())
				for _, target := range []struct{ chart, template string }{
					{"spire-server", "server-resource.yaml"},
					{"spiffe-oidc-discovery-provider", "deployment.yaml"},
				} {
					var document struct {
						Spec struct {
							Template struct {
								Spec map[string]any `json:"spec"`
							} `json:"template"`
						} `json:"spec"`
					}
					path := fmt.Sprintf("spire/charts/%s/templates/%s", target.chart, target.template)
					Expect(objects).Should(HaveKey(path))
					Expect(yamlutil.NewYAMLOrJSONDecoder(strings.NewReader(objects[path]), 4096).Decode(&document)).Should(Succeed())
					if target.chart == workload.chart && expected != "" {
						Expect(document.Spec.Template.Spec).Should(HaveKeyWithValue("runtimeClassName", expected))
					} else {
						Expect(document.Spec.Template.Spec).ShouldNot(HaveKey("runtimeClassName"))
					}
				}
			},
				Entry("unset", "", ""),
				Entry("empty", "  runtimeClassName: \"\"\n", ""),
				Entry("configured", "  runtimeClassName: kata-qemu-runtime-rs\n", "kata-qemu-runtime-rs"),
			)
		})
	}
})
