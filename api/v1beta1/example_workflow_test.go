package v1beta1_test

import (
	"os"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
)

// The PR workflow example builds a PreviewEnv in a shell heredoc. This spec takes that
// manifest out of the workflow, fills in sample values and creates it against the real
// CRD, so an API change breaks CI instead of leaving the example silently stale.
var _ = Describe("The PR workflow example", func() {
	It("applies a PreviewEnv that the CRD accepts", func() {
		raw, err := os.ReadFile(filepath.Join("..", "..", "examples", "github-actions", "preview.yml"))
		Expect(err).NotTo(HaveOccurred())

		var workflow struct {
			Jobs map[string]struct {
				Steps []struct {
					Name string `json:"name"`
					Run  string `json:"run"`
				} `json:"steps"`
			} `json:"jobs"`
		}
		Expect(yaml.Unmarshal(raw, &workflow)).To(Succeed())
		var script string
		for _, step := range workflow.Jobs["deploy"].Steps {
			if step.Name == "Apply the PreviewEnv" {
				script = step.Run
			}
		}
		Expect(script).NotTo(BeEmpty(), `no step "Apply the PreviewEnv" in the deploy job`)

		_, heredoc, found := strings.Cut(script, "<<EOF\n")
		Expect(found).To(BeTrue(), "no <<EOF heredoc in the apply step")
		heredoc, _, found = strings.Cut(heredoc, "\nEOF")
		Expect(found).To(BeTrue(), "the heredoc is not closed")

		sample := map[string]string{
			"PREVIEW_NAME":      "pr-42",
			"PREVIEW_NAMESPACE": "default",
			"REPO_NAME":         "app",
			"PR_NUMBER":         "42",
			"SAFE_BRANCH":       "feature/login",
			"IMAGE":             "ghcr.io/example/app:sha-0123456789abcdef0123456789abcdef01234567",
			"HOST":              "pr-42.preview.example.com",
		}
		manifest := os.Expand(heredoc, func(name string) string {
			v, ok := sample[name]
			Expect(ok).To(BeTrue(), "the example uses $%s, which this test doesn't fill in", name)
			return v
		})

		pe := &appsv1beta1.PreviewEnv{}
		Expect(yaml.UnmarshalStrict([]byte(manifest), pe)).To(Succeed(), "unknown or misspelled field in:\n%s", manifest)
		Expect(pe.APIVersion).To(Equal(appsv1beta1.GroupVersion.String()))
		Expect(pe.Kind).To(Equal("PreviewEnv"))

		Expect(k8sClient.Create(ctx, pe)).To(Succeed())
		DeferCleanup(func() {
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, pe))).To(Succeed())
		})
		Expect(pe.Spec.Source.Branch).To(Equal("feature/login"))
		Expect(pe.Spec.Routing.Host).To(Equal("pr-42.preview.example.com"))
	})
})
