package controller

import (
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	clocktesting "k8s.io/utils/clock/testing"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
)

// envtest runs only the API server: no kubelet, no Deployment controller and no
// namespace controller. The tests call Reconcile directly and play those parts
// themselves, by patching Deployment status and finalizing namespaces.

const testTTL = 3600 // the minimum the schema allows

var peCounter atomic.Int32

type harness struct {
	r        *PreviewEnvReconciler
	clock    *clocktesting.FakeClock
	recorder *events.FakeRecorder
	key      types.NamespacedName
}

func newHarness() *harness {
	clk := clocktesting.NewFakeClock(time.Now())
	rec := events.NewFakeRecorder(100)
	return &harness{
		r: &PreviewEnvReconciler{
			Client:         k8sClient,
			Scheme:         k8sClient.Scheme(),
			Recorder:       rec,
			Clock:          clk,
			CleanupTimeout: DefaultCleanupTimeout,
		},
		clock:    clk,
		recorder: rec,
	}
}

// create stores a valid PreviewEnv with a unique name. mutate may change it first.
func (h *harness) create(mutate func(*appsv1beta1.PreviewEnv)) {
	name := fmt.Sprintf("pr-%d", peCounter.Add(1))
	pe := &appsv1beta1.PreviewEnv{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec: appsv1beta1.PreviewEnvSpec{
			Source:     appsv1beta1.Source{PRNumber: 1},
			Image:      "ghcr.io/example/app:sha-1",
			Expiration: appsv1beta1.Expiration{TTLSeconds: testTTL},
			Routing: appsv1beta1.Routing{
				Host:       name + ".preview.example.com",
				GatewayRef: &appsv1beta1.GatewayReference{Name: "preview", Namespace: "gateway-system"},
			},
		},
	}
	if mutate != nil {
		mutate(pe)
	}
	Expect(k8sClient.Create(ctx, pe)).To(Succeed())
	h.key = client.ObjectKeyFromObject(pe)
}

func (h *harness) reconcile() ctrl.Result {
	res, err := h.r.Reconcile(ctx, reconcile.Request{NamespacedName: h.key})
	Expect(err).NotTo(HaveOccurred())
	return res
}

func (h *harness) get() *appsv1beta1.PreviewEnv {
	pe := &appsv1beta1.PreviewEnv{}
	Expect(k8sClient.Get(ctx, h.key, pe)).To(Succeed())
	return pe
}

func (h *harness) namespace() string {
	return NamespaceName(&appsv1beta1.PreviewEnv{ObjectMeta: metav1.ObjectMeta{
		Namespace: h.key.Namespace, Name: h.key.Name,
	}})
}

func (h *harness) deployment() *appsv1.Deployment {
	dep := &appsv1.Deployment{}
	Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: h.namespace(), Name: appName}, dep)).To(Succeed())
	return dep
}

// markAvailable plays the Deployment controller: all replicas are up.
func (h *harness) markAvailable() {
	dep := h.deployment()
	dep.Status.ObservedGeneration = dep.Generation
	dep.Status.Replicas = *dep.Spec.Replicas
	dep.Status.ReadyReplicas = *dep.Spec.Replicas
	dep.Status.AvailableReplicas = *dep.Spec.Replicas
	Expect(k8sClient.Status().Update(ctx, dep)).To(Succeed())
}

// expectEvent drains the recorder until it finds an event containing want.
func (h *harness) expectEvent(want string) {
	for {
		select {
		case e := <-h.recorder.Events:
			if strings.Contains(e, want) {
				return
			}
		default:
			Fail("no event containing " + want)
		}
	}
}

// finalizeNamespace plays the namespace controller: once the namespace is empty,
// it clears spec.finalizers and the API server removes the namespace.
func finalizeNamespace(name string) {
	ns := &corev1.Namespace{}
	Expect(k8sClient.Get(ctx, types.NamespacedName{Name: name}, ns)).To(Succeed())
	ns.Spec.Finalizers = nil
	Expect(k8sClient.SubResource("finalize").Update(ctx, ns)).To(Succeed())
}

func condition(pe *appsv1beta1.PreviewEnv, t string) *metav1.Condition {
	return meta.FindStatusCondition(pe.Status.Conditions, t)
}

var _ = Describe("PreviewEnv Controller", func() {
	var h *harness

	BeforeEach(func() {
		h = newHarness()
	})

	It("provisions the namespace and children after adding the finalizer", func() {
		h.create(nil)
		res := h.reconcile()

		pe := h.get()
		Expect(pe.Finalizers).To(ContainElement(appsv1beta1.FinalizerName))

		By("creating the namespace with owner and Pod Security labels")
		ns := &corev1.Namespace{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: h.namespace()}, ns)).To(Succeed())
		Expect(ns.Labels).To(HaveKeyWithValue(LabelOwnerUID, string(pe.UID)))
		Expect(ns.Labels).To(HaveKeyWithValue(LabelManagedBy, ManagedByValue))
		Expect(ns.Labels).To(HaveKeyWithValue("pod-security.kubernetes.io/enforce", "restricted"))
		Expect(ns.Annotations).To(HaveKeyWithValue(AnnotationOwner, "default/"+pe.Name))
		h.expectEvent("Provisioned")

		By("creating every child in it")
		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: ns.Name, Name: quotaName},
			&corev1.ResourceQuota{})).To(Succeed())
		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: ns.Name, Name: networkPolicyName},
			&networkingv1.NetworkPolicy{})).To(Succeed())
		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: ns.Name, Name: appName},
			&corev1.Service{})).To(Succeed())
		dep := h.deployment()
		Expect(*dep.Spec.Replicas).To(Equal(int32(1)))
		Expect(dep.Spec.Template.Spec.Containers[0].Image).To(Equal(pe.Spec.Image))

		By("reporting Provisioning until pods are available")
		Expect(pe.Status.Phase).To(Equal(appsv1beta1.PhaseProvisioning))
		Expect(pe.Status.Namespace).To(Equal(ns.Name))
		Expect(pe.Status.ObservedGeneration).To(Equal(pe.Generation))
		Expect(pe.Status.ExpiresAt.Time).To(Equal(pe.CreationTimestamp.Add(testTTL * time.Second)))
		Expect(condition(pe, appsv1beta1.ConditionQuotaApplied).Status).To(Equal(metav1.ConditionTrue))
		Expect(condition(pe, appsv1beta1.ConditionReady).Reason).To(Equal(ReasonProgressing))

		By("requeueing for the remaining TTL")
		Expect(res.RequeueAfter).To(Equal(pe.Status.ExpiresAt.Sub(h.clock.Now())))
	})

	It("becomes Ready when the Deployment has available pods", func() {
		h.create(nil)
		h.reconcile()
		h.markAvailable()
		h.reconcile()

		pe := h.get()
		Expect(pe.Status.Phase).To(Equal(appsv1beta1.PhaseReady))
		Expect(condition(pe, appsv1beta1.ConditionReady).Status).To(Equal(metav1.ConditionTrue))
		h.expectEvent("Ready")
	})

	It("changes nothing when reconciling the same state again", func() {
		h.create(nil)
		h.reconcile()
		h.markAvailable()
		h.reconcile()

		ns := h.namespace()
		objects := []client.Object{
			&appsv1beta1.PreviewEnv{ObjectMeta: metav1.ObjectMeta{Namespace: h.key.Namespace, Name: h.key.Name}},
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}},
			&corev1.ResourceQuota{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: quotaName}},
			&networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: networkPolicyName}},
			&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: appName}},
			&corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: appName}},
		}
		versions := func() []string {
			out := make([]string, 0, len(objects))
			for _, obj := range objects {
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(obj), obj)).To(Succeed())
				out = append(out, obj.GetResourceVersion())
			}
			return out
		}
		before := versions()
		h.reconcile()
		Expect(versions()).To(Equal(before))
	})

	It("rolls out spec changes and records the observed generation", func() {
		h.create(nil)
		h.reconcile()

		pe := h.get()
		pe.Spec.Image = "ghcr.io/example/app:sha-2"
		Expect(k8sClient.Update(ctx, pe)).To(Succeed())
		h.reconcile()

		Expect(h.deployment().Spec.Template.Spec.Containers[0].Image).To(Equal("ghcr.io/example/app:sha-2"))
		pe = h.get()
		Expect(pe.Status.ObservedGeneration).To(Equal(pe.Generation))
	})

	It("recreates a deleted child", func() {
		h.create(nil)
		h.reconcile()
		Expect(k8sClient.Delete(ctx, h.deployment())).To(Succeed())

		h.reconcile()
		h.deployment()
	})

	It("reports Pending when the user scales to zero", func() {
		h.create(func(pe *appsv1beta1.PreviewEnv) { pe.Spec.Replicas = ptr.To[int32](0) })
		h.reconcile()

		pe := h.get()
		Expect(pe.Status.Phase).To(Equal(appsv1beta1.PhasePending))
		Expect(condition(pe, appsv1beta1.ConditionReady).Reason).To(Equal(ReasonScaledToZero))
		Expect(*h.deployment().Spec.Replicas).To(BeZero())
	})

	It("never touches a namespace it does not own", func() {
		h.create(nil)
		foreign := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: h.namespace()}}
		Expect(k8sClient.Create(ctx, foreign)).To(Succeed())

		res := h.reconcile()
		pe := h.get()
		Expect(pe.Status.Phase).To(Equal(appsv1beta1.PhaseFailed))
		Expect(condition(pe, appsv1beta1.ConditionReady).Reason).To(Equal(ReasonNamespaceConflict))
		Expect(res.RequeueAfter).To(Equal(conflictRetryInterval))
		h.expectEvent(ReasonNamespaceConflict)

		By("creating nothing inside it")
		err := k8sClient.Get(ctx, types.NamespacedName{Namespace: foreign.Name, Name: appName}, &appsv1.Deployment{})
		Expect(apierrors.IsNotFound(err)).To(BeTrue())

		By("leaving it alone on deletion")
		Expect(k8sClient.Delete(ctx, pe)).To(Succeed())
		h.reconcile()
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, h.key, pe))).To(BeTrue())
		Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(foreign), foreign)).To(Succeed())
		Expect(foreign.DeletionTimestamp).To(BeNil())
	})

	It("deletes the PreviewEnv when the TTL runs out with action Delete", func() {
		h.create(nil)
		h.reconcile()

		h.clock.Step(testTTL*time.Second + time.Minute)
		h.reconcile()
		Expect(h.get().DeletionTimestamp).NotTo(BeNil())
		h.expectEvent("Expired")
	})

	It("scales to zero when the TTL runs out with action ScaleToZero, and back up when the TTL grows", func() {
		h.create(func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Expiration.Action = appsv1beta1.ExpiryActionScaleToZero
		})
		h.reconcile()

		h.clock.Step(testTTL*time.Second + time.Minute)
		res := h.reconcile()
		pe := h.get()
		Expect(pe.DeletionTimestamp).To(BeNil())
		Expect(pe.Status.Phase).To(Equal(appsv1beta1.PhaseExpired))
		Expect(*h.deployment().Spec.Replicas).To(BeZero())
		Expect(res.RequeueAfter).To(BeZero())
		h.expectEvent("ScaledToZero")

		pe.Spec.Expiration.TTLSeconds = 2 * testTTL
		Expect(k8sClient.Update(ctx, pe)).To(Succeed())
		res = h.reconcile()
		Expect(*h.deployment().Spec.Replicas).To(Equal(int32(1)))
		Expect(h.get().Status.Phase).To(Equal(appsv1beta1.PhaseProvisioning))
		// The clock moved TTL+1m, and the TTL doubled: about TTL-1m is left.
		Expect(res.RequeueAfter).To(BeNumerically("~", testTTL*time.Second-time.Minute, 5*time.Second))
	})

	It("deletes the namespace and removes the finalizer once it is gone", func() {
		h.create(nil)
		h.reconcile()
		Expect(k8sClient.Delete(ctx, h.get())).To(Succeed())

		res := h.reconcile()
		Expect(res.RequeueAfter).To(Equal(cleanupPollInterval))
		ns := &corev1.Namespace{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Name: h.namespace()}, ns)).To(Succeed())
		Expect(ns.DeletionTimestamp).NotTo(BeNil())
		h.expectEvent("Deleted")

		By("waiting while the namespace terminates")
		Expect(h.reconcile().RequeueAfter).To(Equal(cleanupPollInterval))
		Expect(h.get().Finalizers).To(ContainElement(appsv1beta1.FinalizerName))

		finalizeNamespace(ns.Name)
		Eventually(func() bool {
			return apierrors.IsNotFound(k8sClient.Get(ctx, client.ObjectKeyFromObject(ns), ns))
		}).Should(BeTrue())
		h.reconcile()
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, h.key, &appsv1beta1.PreviewEnv{}))).To(BeTrue())
	})

	It("removes the finalizer after the cleanup timeout when the namespace is stuck", func() {
		h.create(nil)
		h.reconcile()
		Expect(k8sClient.Delete(ctx, h.get())).To(Succeed())
		h.reconcile()

		h.clock.Step(DefaultCleanupTimeout + time.Minute)
		h.reconcile()
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, h.key, &appsv1beta1.PreviewEnv{}))).To(BeTrue())
		h.expectEvent("CleanupTimeout")
	})

	It("registers its watches with a manager", func() {
		mgr, err := ctrl.NewManager(cfg, ctrl.Options{
			Scheme:     scheme,
			Metrics:    metricsserver.Options{BindAddress: "0"},
			Cache:      cache.Options{ByObject: CacheByObject()},
			Controller: config.Controller{SkipNameValidation: new(true)},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(newHarness().r.SetupWithManager(mgr)).To(Succeed())
	})
})
