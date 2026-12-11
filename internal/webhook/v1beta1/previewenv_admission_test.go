package v1beta1

import (
	"fmt"
	"sync"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1alpha1 "github.com/tarique-iqbal/preview-env-operator/api/v1alpha1"
	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
)

// These specs send real requests through the kube-apiserver, which calls this
// suite's mutating and validating webhooks, configured with testConfig.
var _ = Describe("PreviewEnv admission webhooks", func() {
	var counter int

	nextKey := func(namespace string) client.ObjectKey {
		counter++
		return client.ObjectKey{Namespace: namespace, Name: fmt.Sprintf("admission-%d", counter)}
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
				Source:  appsv1beta1.Source{PRNumber: 1234, Branch: "feature/login"},
				Image:   "ghcr.io/example/app:sha-abc123",
				Routing: appsv1beta1.Routing{Host: key.Name + ".preview.example.com"},
			},
		}
	}

	expectInvalid := func(err error, message string) {
		GinkgoHelper()
		Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
		Expect(err.Error()).To(ContainSubstring(message))
	}

	It("applies the default gatewayRef and the managed labels", func() {
		key := nextKey("default")
		Expect(k8sClient.Create(ctx, newHub(key))).To(Succeed())
		got := &appsv1beta1.PreviewEnv{}
		Expect(k8sClient.Get(ctx, key, got)).To(Succeed())
		cleanup(got)

		Expect(got.Spec.Routing.GatewayRef).To(Equal(testConfig.DefaultGateway))
		Expect(got.Labels).To(HaveKeyWithValue(LabelPRNumber, "1234"))
		Expect(got.Labels).To(HaveKeyWithValue(LabelBranch, "feature-login"))
	})

	It("rejects an image from a registry that isn't allowed", func() {
		pe := newHub(nextKey("default"))
		pe.Spec.Image = "docker.io/acme/app:v1"
		err := k8sClient.Create(ctx, pe)
		if err == nil {
			cleanup(pe)
		}
		expectInvalid(err, `image "docker.io/acme/app:v1" is not from an allowed registry`)
	})

	It("rejects a host outside the allowed domains", func() {
		pe := newHub(nextKey("default"))
		pe.Spec.Routing.Host = "www.example.com"
		err := k8sClient.Create(ctx, pe)
		if err == nil {
			cleanup(pe)
		}
		expectInvalid(err, "is not a subdomain of an allowed domain")
	})

	It("rejects a host already used by a PreviewEnv in another namespace", func() {
		other := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-b"}}
		Expect(client.IgnoreAlreadyExists(k8sClient.Create(ctx, other))).To(Succeed())

		first := newHub(nextKey("default"))
		Expect(k8sClient.Create(ctx, first)).To(Succeed())
		cleanup(first)

		second := newHub(nextKey("team-b"))
		second.Spec.Routing.Host = first.Spec.Routing.Host
		// The webhook reads from the manager's cache, which may need a moment to see the first object.
		Eventually(func(g Gomega) {
			err := k8sClient.Create(ctx, second)
			if err == nil {
				cleanup(second)
			}
			g.Expect(apierrors.IsInvalid(err)).To(BeTrue(), "expected an Invalid error, got: %v", err)
			g.Expect(err.Error()).To(ContainSubstring("is already used by PreviewEnv default/" + first.Name))
		}).Should(Succeed())
	})

	It("returns a warning for a mutable image tag", func() {
		pe := newHub(nextKey("default"))
		pe.Spec.Image = "ghcr.io/example/app:latest"
		obj, err := runtime.DefaultUnstructuredConverter.ToUnstructured(pe)
		Expect(err).NotTo(HaveOccurred())
		u := &unstructured.Unstructured{Object: obj}
		u.SetGroupVersionKind(appsv1beta1.GroupVersion.WithKind("PreviewEnv"))

		// A dynamic client built from a config with our own handler sees the raw warning headers.
		recorder := &warningRecorder{}
		warnCfg := rest.CopyConfig(cfg)
		warnCfg.WarningHandler = recorder
		dyn, err := dynamic.NewForConfig(warnCfg)
		Expect(err).NotTo(HaveOccurred())

		gvr := appsv1beta1.GroupVersion.WithResource("previewenvs")
		_, err = dyn.Resource(gvr).Namespace(pe.Namespace).Create(ctx, u, metav1.CreateOptions{})
		Expect(err).NotTo(HaveOccurred())
		cleanup(pe)

		Expect(recorder.messages()).To(ContainElement(ContainSubstring(`uses the mutable tag "latest"`)))
	})

	It("validates requests sent as v1alpha1 too", func() {
		key := nextKey("default")
		spoke := &appsv1alpha1.PreviewEnv{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace},
			Spec: appsv1alpha1.PreviewEnvSpec{
				PRNumber:    42,
				Image:       "docker.io/acme/app:v1",
				IngressHost: key.Name + ".preview.example.com",
			},
		}
		err := k8sClient.Create(ctx, spoke)
		if err == nil {
			cleanup(spoke)
		}
		expectInvalid(err, "is not from an allowed registry")
	})

	It("checks the image on update only when it changes", func() {
		// The ratcheting case itself (an existing image that is no longer allowed) can't be
		// created through the API with a fixed config, so it's covered by the unit tests.
		key := nextKey("default")
		pe := newHub(key)
		Expect(k8sClient.Create(ctx, pe)).To(Succeed())
		cleanup(pe)

		Expect(k8sClient.Get(ctx, key, pe)).To(Succeed())
		pe.Spec.Replicas = new(int32)
		Expect(k8sClient.Update(ctx, pe)).To(Succeed())

		Expect(k8sClient.Get(ctx, key, pe)).To(Succeed())
		pe.Spec.Image = "docker.io/acme/app:v2"
		expectInvalid(k8sClient.Update(ctx, pe), "is not from an allowed registry")
	})
})

// warningRecorder collects the warning headers the API server returns.
type warningRecorder struct {
	mu   sync.Mutex
	msgs []string
}

func (r *warningRecorder) HandleWarningHeader(_ int, _ string, message string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, message)
}

func (r *warningRecorder) messages() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.msgs...)
}
