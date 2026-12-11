package v1beta1_test

import (
	"fmt"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
)

// These specs exercise the CRD schema (OpenAPI + CEL) against a real kube-apiserver.
// They do not run the controller.
var _ = Describe("PreviewEnv v1beta1 schema validation", func() {
	var counter int

	// newPreviewEnv returns a minimal valid PreviewEnv with a unique name.
	newPreviewEnv := func() *appsv1beta1.PreviewEnv {
		counter++
		return &appsv1beta1.PreviewEnv{
			ObjectMeta: metav1.ObjectMeta{
				Name:      fmt.Sprintf("validation-%d", counter),
				Namespace: "default",
			},
			Spec: appsv1beta1.PreviewEnvSpec{
				Source:  appsv1beta1.Source{PRNumber: 1234},
				Image:   "ghcr.io/example/app:sha-abc123",
				Routing: appsv1beta1.Routing{Host: "pr-1234.preview.example.com"},
			},
		}
	}

	cleanup := func(pe *appsv1beta1.PreviewEnv) {
		DeferCleanup(func() {
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, pe))).To(Succeed())
		})
	}

	It("accepts a minimal object and applies the defaults", func() {
		pe := newPreviewEnv()
		Expect(k8sClient.Create(ctx, pe)).To(Succeed())
		cleanup(pe)

		got := &appsv1beta1.PreviewEnv{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(pe), got)).To(Succeed())
		Expect(got.Spec.Replicas).To(Equal(ptr.To[int32](1)))
		Expect(got.Spec.Port).To(Equal(int32(8080)))
		Expect(got.Spec.Expiration.TTLSeconds).To(Equal(int32(259200)))
		Expect(got.Spec.Expiration.Action).To(Equal(appsv1beta1.ExpiryActionDelete))
	})

	It("keeps replicas: 0 instead of defaulting it to 1", func() {
		pe := newPreviewEnv()
		pe.Spec.Replicas = ptr.To[int32](0)
		Expect(k8sClient.Create(ctx, pe)).To(Succeed())
		cleanup(pe)

		got := &appsv1beta1.PreviewEnv{}
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(pe), got)).To(Succeed())
		Expect(got.Spec.Replicas).To(Equal(ptr.To[int32](0)))
	})

	DescribeTable("accepts valid values",
		func(mutate func(*appsv1beta1.PreviewEnv)) {
			pe := newPreviewEnv()
			mutate(pe)
			Expect(k8sClient.Create(ctx, pe)).To(Succeed())
			cleanup(pe)
		},
		Entry("branch only", func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Source = appsv1beta1.Source{Branch: "feature/login_v2.1"}
		}),
		Entry("ttlSeconds at the minimum (1h)", func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Expiration.TTLSeconds = 3600
		}),
		Entry("ttlSeconds at the maximum (30d)", func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Expiration.TTLSeconds = 2592000
		}),
		Entry("ScaleToZero action", func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Expiration.Action = appsv1beta1.ExpiryActionScaleToZero
		}),
		Entry("host with a 63-character label", func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Routing.Host = strings.Repeat("a", 63) + ".example.com"
		}),
		Entry("env and configMapRefs", func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Env = []appsv1beta1.EnvVar{{Name: "FEATURE_X", Value: "on"}, {Name: "_DEBUG"}}
			pe.Spec.ConfigMapRefs = []appsv1beta1.ConfigMapReference{{Name: "app-config"}}
		}),
		Entry("gatewayRef", func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Routing.GatewayRef = &appsv1beta1.GatewayReference{Name: "preview", Namespace: "gateway-system"}
		}),
	)

	DescribeTable("rejects invalid values",
		func(mutate func(*appsv1beta1.PreviewEnv), message string) {
			pe := newPreviewEnv()
			mutate(pe)
			err := k8sClient.Create(ctx, pe)
			if err == nil {
				cleanup(pe)
			}
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
			Expect(err.Error()).To(ContainSubstring(message))
		},
		Entry("neither branch nor prNumber", func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Source = appsv1beta1.Source{}
		}, "at least one of branch or prNumber must be set"),
		Entry("branch with invalid characters", func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Source.Branch = "feature login"
		}, "spec.source.branch"),
		Entry("prNumber 0 is treated as unset, negative is rejected", func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Source.PRNumber = -1
		}, "spec.source.prNumber"),
		Entry("empty image", func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Image = ""
		}, "spec.image"),
		Entry("image with whitespace", func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Image = "ghcr.io/example/app :latest"
		}, "spec.image"),
		Entry("replicas above 10", func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Replicas = ptr.To[int32](11)
		}, "spec.replicas"),
		Entry("negative replicas", func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Replicas = ptr.To[int32](-1)
		}, "spec.replicas"),
		Entry("port above 65535", func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Port = 70000
		}, "spec.port"),
		Entry("ttlSeconds below 1h", func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Expiration.TTLSeconds = 3599
		}, "ttlSeconds must be between 3600 (1h) and 2592000 (30d)"),
		Entry("negative ttlSeconds", func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Expiration.TTLSeconds = -60
		}, "ttlSeconds must be between 3600 (1h) and 2592000 (30d)"),
		Entry("ttlSeconds above 30d", func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Expiration.TTLSeconds = 2592001
		}, "ttlSeconds must be between 3600 (1h) and 2592000 (30d)"),
		Entry("unknown expiration action", func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Expiration.Action = "Archive"
		}, "spec.expiration.action"),
		Entry("uppercase host", func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Routing.Host = "PR-1234.preview.example.com"
		}, "host must be a lowercase DNS name"),
		Entry("wildcard host", func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Routing.Host = "*.preview.example.com"
		}, "host must be a lowercase DNS name"),
		Entry("host with a trailing dot", func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Routing.Host = "pr-1234.preview.example.com."
		}, "host must be a lowercase DNS name"),
		Entry("host with a 64-character label", func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Routing.Host = strings.Repeat("a", 64) + ".example.com"
		}, "each host label must be at most 63 characters"),
		Entry("env name that is not a C identifier", func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Env = []appsv1beta1.EnvVar{{Name: "1-BAD"}}
		}, "spec.env[0].name"),
		Entry("duplicate env name", func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Env = []appsv1beta1.EnvVar{{Name: "A", Value: "1"}, {Name: "A", Value: "2"}}
		}, "Duplicate value"),
		Entry("duplicate configMapRef", func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.ConfigMapRefs = []appsv1beta1.ConfigMapReference{{Name: "cfg"}, {Name: "cfg"}}
		}, "Duplicate value"),
	)

	Context("on update", func() {
		var pe *appsv1beta1.PreviewEnv

		BeforeEach(func() {
			pe = newPreviewEnv()
			Expect(k8sClient.Create(ctx, pe)).To(Succeed())
			cleanup(pe)
		})

		It("rejects a change to source", func() {
			pe.Spec.Source.PRNumber = 999
			err := k8sClient.Update(ctx, pe)
			Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
			Expect(err.Error()).To(ContainSubstring("source is immutable"))
		})

		It("accepts a change to image", func() {
			pe.Spec.Image = "ghcr.io/example/app:sha-def456"
			Expect(k8sClient.Update(ctx, pe)).To(Succeed())
		})
	})
})
