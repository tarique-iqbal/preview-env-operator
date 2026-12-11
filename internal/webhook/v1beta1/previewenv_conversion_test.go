package v1beta1

import (
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/tarique-iqbal/preview-env-operator/api/v1alpha1"
	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
)

// These specs send real requests through the kube-apiserver, which calls this
// suite's conversion webhook whenever v1alpha1 is read or written.
var _ = Describe("PreviewEnv conversion webhook", func() {
	var counter int

	nextKey := func() client.ObjectKey {
		counter++
		return client.ObjectKey{Namespace: "default", Name: fmt.Sprintf("conversion-%d", counter)}
	}

	cleanup := func(obj client.Object) {
		DeferCleanup(func() {
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, obj))).To(Succeed())
		})
	}

	newHub := func(key client.ObjectKey) *appsv1beta1.PreviewEnv {
		return &appsv1beta1.PreviewEnv{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec: appsv1beta1.PreviewEnvSpec{
				Source:     appsv1beta1.Source{PRNumber: 1234, Branch: "feature/login"},
				Image:      "ghcr.io/example/app:sha-abc123",
				Port:       9090,
				Expiration: appsv1beta1.Expiration{TTLSeconds: 7200, Action: appsv1beta1.ExpiryActionScaleToZero},
				Routing: appsv1beta1.Routing{
					Host:       key.Name + ".preview.example.com",
					GatewayRef: &appsv1beta1.GatewayReference{Name: "preview", Namespace: "gateway-system"},
				},
				Env: []appsv1beta1.EnvVar{{Name: "B", Value: "2"}, {Name: "A", Value: "1"}},
			},
		}
	}

	newSpoke := func(key client.ObjectKey) *appsv1alpha1.PreviewEnv {
		return &appsv1alpha1.PreviewEnv{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec: appsv1alpha1.PreviewEnvSpec{
				PRNumber:    42,
				Image:       "ghcr.io/example/app:sha-abc123",
				IngressHost: key.Name + ".preview.example.com",
				EnvVars:     map[string]string{"FEATURE_X": "on"},
				ConfigMaps:  []string{"app-config"},
			},
		}
	}

	It("serves a v1beta1 object as v1alpha1 and stashes the v1beta1-only fields", func() {
		key := nextKey()
		hub := newHub(key)
		Expect(k8sClient.Create(ctx, hub)).To(Succeed())
		cleanup(hub)

		spoke := &appsv1alpha1.PreviewEnv{}
		Expect(k8sClient.Get(ctx, key, spoke)).To(Succeed())
		Expect(spoke.Spec.PRNumber).To(Equal(int32(1234)))
		Expect(spoke.Spec.Branch).To(Equal("feature/login"))
		Expect(spoke.Spec.IngressHost).To(Equal(key.Name + ".preview.example.com"))
		Expect(spoke.Spec.TTLSeconds).To(Equal(int32(7200)))
		Expect(spoke.Spec.EnvVars).To(Equal(map[string]string{"A": "1", "B": "2"}))
		Expect(spoke.Annotations).To(HaveKey(appsv1alpha1.ConversionDataAnnotation))
	})

	It("keeps v1beta1-only fields when the object is edited through v1alpha1", func() {
		key := nextKey()
		hub := newHub(key)
		Expect(k8sClient.Create(ctx, hub)).To(Succeed())
		cleanup(hub)

		spoke := &appsv1alpha1.PreviewEnv{}
		Expect(k8sClient.Get(ctx, key, spoke)).To(Succeed())
		spoke.Spec.Image = "ghcr.io/example/app:sha-def456"
		Expect(k8sClient.Update(ctx, spoke)).To(Succeed())

		got := &appsv1beta1.PreviewEnv{}
		Expect(k8sClient.Get(ctx, key, got)).To(Succeed())
		Expect(got.Spec.Image).To(Equal("ghcr.io/example/app:sha-def456"))
		Expect(got.Spec.Port).To(Equal(int32(9090)))
		Expect(got.Spec.Expiration.Action).To(Equal(appsv1beta1.ExpiryActionScaleToZero))
		Expect(got.Spec.Routing.GatewayRef).To(Equal(&appsv1beta1.GatewayReference{Name: "preview", Namespace: "gateway-system"}))
		Expect(got.Spec.Env).To(Equal([]appsv1beta1.EnvVar{{Name: "B", Value: "2"}, {Name: "A", Value: "1"}}))
		Expect(got.Annotations).NotTo(HaveKey(appsv1alpha1.ConversionDataAnnotation))
	})

	It("applies the v1beta1 defaults to an object created as v1alpha1", func() {
		key := nextKey()
		spoke := newSpoke(key)
		Expect(k8sClient.Create(ctx, spoke)).To(Succeed())
		cleanup(spoke)

		got := &appsv1beta1.PreviewEnv{}
		Expect(k8sClient.Get(ctx, key, got)).To(Succeed())
		Expect(got.Spec.Source.PRNumber).To(Equal(int32(42)))
		Expect(got.Spec.Routing.Host).To(Equal(key.Name + ".preview.example.com"))
		Expect(*got.Spec.Replicas).To(Equal(int32(1)))
		Expect(got.Spec.Port).To(Equal(int32(8080)))
		Expect(got.Spec.Expiration.TTLSeconds).To(Equal(int32(259200)))
		Expect(got.Spec.Expiration.Action).To(Equal(appsv1beta1.ExpiryActionDelete))
		Expect(got.Spec.Env).To(Equal([]appsv1beta1.EnvVar{{Name: "FEATURE_X", Value: "on"}}))
		Expect(got.Spec.ConfigMapRefs).To(Equal([]appsv1beta1.ConfigMapReference{{Name: "app-config"}}))
	})

	It("validates v1alpha1 requests against the v1alpha1 schema", func() {
		spoke := newSpoke(nextKey())
		spoke.Spec.TTLSeconds = 5
		err := k8sClient.Create(ctx, spoke)
		if err == nil {
			cleanup(spoke)
		}
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
		Expect(err.Error()).To(ContainSubstring("ttlSeconds must be between 3600 (1h) and 2592000 (30d)"))
	})

	It("rejects a change to prNumber through v1alpha1", func() {
		spoke := newSpoke(nextKey())
		Expect(k8sClient.Create(ctx, spoke)).To(Succeed())
		cleanup(spoke)

		spoke.Spec.PRNumber = 43
		err := k8sClient.Update(ctx, spoke)
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
		Expect(err.Error()).To(ContainSubstring("prNumber is immutable"))
	})
})
