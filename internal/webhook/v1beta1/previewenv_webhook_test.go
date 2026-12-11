package v1beta1

import (
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
	"github.com/tarique-iqbal/preview-env-operator/internal/index"
)

// Unit tests: the webhook logic is called directly, without an API server.
var _ = Describe("PreviewEnv webhook logic", func() {
	newPE := func(namespace, name string) *appsv1beta1.PreviewEnv {
		return &appsv1beta1.PreviewEnv{
			ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
			Spec: appsv1beta1.PreviewEnvSpec{
				Source:  appsv1beta1.Source{PRNumber: 1234, Branch: "feature/login"},
				Image:   "ghcr.io/example/app:sha-abc123",
				Routing: appsv1beta1.Routing{Host: "pr-1234.preview.example.com"},
			},
		}
	}

	Describe("Config", func() {
		DescribeTable("ParseGatewayRef",
			func(in string, want *appsv1beta1.GatewayReference, wantErr bool) {
				got, err := ParseGatewayRef(in)
				if wantErr {
					Expect(err).To(HaveOccurred())
					return
				}
				Expect(err).NotTo(HaveOccurred())
				Expect(got).To(Equal(want))
			},
			Entry("empty means no default", "", nil, false),
			Entry("namespace/name", "gateway-system/preview",
				&appsv1beta1.GatewayReference{Namespace: "gateway-system", Name: "preview"}, false),
			Entry("missing namespace", "/preview", nil, true),
			Entry("missing name", "gateway-system/", nil, true),
			Entry("no slash", "preview", nil, true),
			Entry("too many parts", "a/b/c", nil, true),
			Entry("invalid namespace", "Gateway_System/preview", nil, true),
		)

		It("splits comma-separated lists and drops empty entries", func() {
			Expect(SplitList(" ghcr.io/a/ , ,registry.internal/ ")).To(Equal([]string{"ghcr.io/a/", "registry.internal/"}))
			Expect(SplitList("")).To(BeNil())
		})

		It("rejects a registry prefix without a trailing slash", func() {
			Expect(Config{AllowedImageRegistries: []string{"ghcr.io/example"}}.Validate()).To(
				MatchError(ContainSubstring(`must end with "/"`)))
		})

		It("rejects an invalid host suffix", func() {
			Expect(Config{AllowedHostSuffixes: []string{"*.example.com"}}.Validate()).To(HaveOccurred())
		})

		It("accepts a valid config", func() {
			Expect(testConfig.Validate()).To(Succeed())
		})
	})

	Describe("Defaulter", func() {
		gateway := &appsv1beta1.GatewayReference{Namespace: "gateway-system", Name: "preview"}

		It("sets gatewayRef from the config when it's unset", func() {
			pe := newPE("default", "a")
			Expect((&PreviewEnvDefaulter{Config: Config{DefaultGateway: gateway}}).Default(ctx, pe)).To(Succeed())
			Expect(pe.Spec.Routing.GatewayRef).To(Equal(gateway))
		})

		It("fills only the namespace when just the name is given", func() {
			pe := newPE("default", "a")
			pe.Spec.Routing.GatewayRef = &appsv1beta1.GatewayReference{Name: "other"}
			Expect((&PreviewEnvDefaulter{Config: Config{DefaultGateway: gateway}}).Default(ctx, pe)).To(Succeed())
			Expect(pe.Spec.Routing.GatewayRef).To(Equal(&appsv1beta1.GatewayReference{Namespace: "gateway-system", Name: "other"}))
		})

		It("keeps an explicit gatewayRef", func() {
			pe := newPE("default", "a")
			explicit := &appsv1beta1.GatewayReference{Namespace: "team", Name: "own"}
			pe.Spec.Routing.GatewayRef = explicit.DeepCopy()
			Expect((&PreviewEnvDefaulter{Config: Config{DefaultGateway: gateway}}).Default(ctx, pe)).To(Succeed())
			Expect(pe.Spec.Routing.GatewayRef).To(Equal(explicit))
		})

		It("doesn't set gatewayRef without a configured default", func() {
			pe := newPE("default", "a")
			Expect((&PreviewEnvDefaulter{}).Default(ctx, pe)).To(Succeed())
			Expect(pe.Spec.Routing.GatewayRef).To(BeNil())
		})

		DescribeTable("managed labels",
			func(source appsv1beta1.Source, want map[string]string) {
				pe := newPE("default", "a")
				pe.Spec.Source = source
				Expect((&PreviewEnvDefaulter{}).Default(ctx, pe)).To(Succeed())
				for _, key := range []string{LabelPRNumber, LabelBranch} {
					if v, ok := want[key]; ok {
						Expect(pe.Labels).To(HaveKeyWithValue(key, v))
					} else {
						Expect(pe.Labels).NotTo(HaveKey(key))
					}
				}
			},
			Entry("prNumber only", appsv1beta1.Source{PRNumber: 7},
				map[string]string{LabelPRNumber: "7"}),
			Entry("branch only, slash replaced", appsv1beta1.Source{Branch: "feature/login"},
				map[string]string{LabelBranch: "feature-login"}),
			Entry("both", appsv1beta1.Source{PRNumber: 7, Branch: "main"},
				map[string]string{LabelPRNumber: "7", LabelBranch: "main"}),
			Entry("branch with only invalid ends is trimmed", appsv1beta1.Source{Branch: "/-x-/"},
				map[string]string{LabelBranch: "x"}),
			Entry("long branch is cut to 63 characters", appsv1beta1.Source{Branch: strings.Repeat("a", 70)},
				map[string]string{LabelBranch: strings.Repeat("a", 63)}),
		)

		It("removes a stale managed label", func() {
			pe := newPE("default", "a")
			pe.Spec.Source = appsv1beta1.Source{Branch: "main"}
			pe.Labels = map[string]string{LabelPRNumber: "999", "team": "web"}
			Expect((&PreviewEnvDefaulter{}).Default(ctx, pe)).To(Succeed())
			Expect(pe.Labels).To(Equal(map[string]string{LabelBranch: "main", "team": "web"}))
		})

		It("is idempotent", func() {
			d := &PreviewEnvDefaulter{Config: Config{DefaultGateway: gateway}}
			pe := newPE("default", "a")
			Expect(d.Default(ctx, pe)).To(Succeed())
			once := pe.DeepCopy()
			Expect(d.Default(ctx, pe)).To(Succeed())
			Expect(pe).To(Equal(once))
		})
	})

	Describe("Validator", func() {
		newValidator := func(cfg Config, existing ...*appsv1beta1.PreviewEnv) *PreviewEnvValidator {
			scheme := runtime.NewScheme()
			Expect(appsv1beta1.AddToScheme(scheme)).To(Succeed())
			builder := fake.NewClientBuilder().WithScheme(scheme).
				WithIndex(&appsv1beta1.PreviewEnv{}, index.PreviewEnvHost, index.PreviewEnvHostValue)
			for _, pe := range existing {
				builder = builder.WithObjects(pe)
			}
			return &PreviewEnvValidator{Config: cfg, Reader: builder.Build()}
		}

		expectInvalid := func(err error, message string) {
			GinkgoHelper()
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
			Expect(err.Error()).To(ContainSubstring(message))
		}

		It("allows everything with an empty config", func() {
			pe := newPE("default", "a")
			pe.Spec.Image = "docker.io/anything/app:v1"
			pe.Spec.Routing.Host = "www.example.com"
			_, err := newValidator(Config{}).ValidateCreate(ctx, pe)
			Expect(err).NotTo(HaveOccurred())
		})

		DescribeTable("image registry allowlist",
			func(image string, allowed bool) {
				pe := newPE("default", "a")
				pe.Spec.Image = image
				_, err := newValidator(Config{AllowedImageRegistries: []string{"ghcr.io/example/", "registry.internal/"}}).
					ValidateCreate(ctx, pe)
				if allowed {
					Expect(err).NotTo(HaveOccurred())
				} else {
					expectInvalid(err, "is not from an allowed registry")
				}
			},
			Entry("first prefix", "ghcr.io/example/app:v1", true),
			Entry("second prefix", "registry.internal/team/app:v1", true),
			Entry("look-alike org", "ghcr.io/example-evil/app:v1", false),
			Entry("other registry", "docker.io/library/nginx:1.27", false),
			Entry("short Docker Hub name", "nginx:1.27", false),
		)

		DescribeTable("host domain allowlist",
			func(host string, allowed bool) {
				pe := newPE("default", "a")
				pe.Spec.Routing.Host = host
				_, err := newValidator(Config{AllowedHostSuffixes: []string{"preview.example.com"}}).
					ValidateCreate(ctx, pe)
				if allowed {
					Expect(err).NotTo(HaveOccurred())
				} else {
					expectInvalid(err, "is not a subdomain of an allowed domain")
				}
			},
			Entry("subdomain", "pr-1.preview.example.com", true),
			Entry("deeper subdomain", "a.pr-1.preview.example.com", true),
			Entry("the bare suffix", "preview.example.com", false),
			Entry("look-alike domain", "evilpreview.example.com", false),
			Entry("production host", "www.example.com", false),
		)

		It("rejects a host already used by a PreviewEnv in another namespace", func() {
			existing := newPE("team-a", "first")
			pe := newPE("team-b", "second")
			_, err := newValidator(Config{}, existing).ValidateCreate(ctx, pe)
			expectInvalid(err, "is already used by PreviewEnv team-a/first")
		})

		It("doesn't treat the object itself as a collision on update", func() {
			existing := newPE("default", "a")
			updated := existing.DeepCopy()
			updated.Spec.Routing.Host = "other.preview.example.com"
			_, err := newValidator(Config{}, existing).ValidateUpdate(ctx, existing, updated)
			Expect(err).NotTo(HaveOccurred())
		})

		Context("on update (ratcheting)", func() {
			strict := Config{
				AllowedImageRegistries: []string{"ghcr.io/example/"},
				AllowedHostSuffixes:    []string{"preview.example.com"},
			}

			It("allows editing other fields when an unchanged value no longer passes", func() {
				oldPE := newPE("default", "a")
				oldPE.Spec.Image = "docker.io/acme/app:v1"
				oldPE.Spec.Routing.Host = "www.example.com"
				updated := oldPE.DeepCopy()
				updated.Spec.Replicas = new(int32)
				_, err := newValidator(strict, oldPE).ValidateUpdate(ctx, oldPE, updated)
				Expect(err).NotTo(HaveOccurred())
			})

			It("checks an image that changed", func() {
				oldPE := newPE("default", "a")
				updated := oldPE.DeepCopy()
				updated.Spec.Image = "docker.io/acme/app:v2"
				_, err := newValidator(strict, oldPE).ValidateUpdate(ctx, oldPE, updated)
				expectInvalid(err, "is not from an allowed registry")
			})

			It("checks a host that changed", func() {
				oldPE := newPE("default", "a")
				updated := oldPE.DeepCopy()
				updated.Spec.Routing.Host = "www.example.com"
				_, err := newValidator(strict, oldPE).ValidateUpdate(ctx, oldPE, updated)
				expectInvalid(err, "is not a subdomain of an allowed domain")
			})
		})

		DescribeTable("mutable tag warnings",
			func(image string, warns bool) {
				pe := newPE("default", "a")
				pe.Spec.Image = image
				warnings, err := newValidator(Config{}).ValidateCreate(ctx, pe)
				Expect(err).NotTo(HaveOccurred())
				if warns {
					Expect(warnings).To(HaveLen(1))
				} else {
					Expect(warnings).To(BeEmpty())
				}
			},
			Entry("pinned tag", "ghcr.io/example/app:sha-abc123", false),
			Entry("digest", "ghcr.io/example/app@sha256:0123456789abcdef", false),
			Entry("latest", "ghcr.io/example/app:latest", true),
			Entry("no tag", "ghcr.io/example/app", true),
			Entry("registry port, no tag", "localhost:5000/app", true),
			Entry("registry port, pinned tag", "localhost:5000/app:v1", false),
		)
	})
})
