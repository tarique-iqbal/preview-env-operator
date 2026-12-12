package controller

import (
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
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
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
	"github.com/tarique-iqbal/preview-env-operator/internal/metrics"
)

// envtest runs only the API server: no kubelet, no Deployment controller, no namespace
// controller and no Gateway controller. The tests call Reconcile directly and play those
// parts themselves, by patching Deployment and HTTPRoute status and finalizing namespaces.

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
			CacheReader:    hostCache,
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

func (h *harness) route() *gatewayv1.HTTPRoute {
	route := &gatewayv1.HTTPRoute{}
	Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: h.namespace(), Name: appName}, route)).To(Succeed())
	return route
}

func (h *harness) hasRoute() bool {
	err := k8sClient.Get(ctx, types.NamespacedName{Namespace: h.namespace(), Name: appName}, &gatewayv1.HTTPRoute{})
	if apierrors.IsNotFound(err) {
		return false
	}
	Expect(err).NotTo(HaveOccurred())
	return true
}

// setRouteStatus plays the Gateway controller: it answers for gateway-system/preview.
func (h *harness) setRouteStatus(accepted metav1.ConditionStatus, reason string) {
	route := h.route()
	now := metav1.Now()
	route.Status.Parents = []gatewayv1.RouteParentStatus{{
		ParentRef: gatewayv1.ParentReference{
			Group:     new(gatewayv1.Group(gatewayv1.GroupName)),
			Kind:      new(gatewayv1.Kind("Gateway")),
			Namespace: new(gatewayv1.Namespace("gateway-system")),
			Name:      "preview",
		},
		ControllerName: "example.com/gateway-controller",
		Conditions: []metav1.Condition{
			{Type: string(gatewayv1.RouteConditionAccepted), Status: accepted, Reason: reason,
				Message: "set by the test", ObservedGeneration: route.Generation, LastTransitionTime: now},
			{Type: string(gatewayv1.RouteConditionResolvedRefs), Status: metav1.ConditionTrue, Reason: "ResolvedRefs",
				Message: "set by the test", ObservedGeneration: route.Generation, LastTransitionTime: now},
		},
	}}
	Expect(k8sClient.Status().Update(ctx, route)).To(Succeed())
}

// waitForHostCache waits until the host cache has seen pe at its current version, so
// host lookups in Reconcile see it.
func waitForHostCache(key types.NamespacedName) {
	want := &appsv1beta1.PreviewEnv{}
	Expect(k8sClient.Get(ctx, key, want)).To(Succeed())
	Eventually(func() string {
		got := &appsv1beta1.PreviewEnv{}
		if err := hostCache.Get(ctx, key, got); err != nil {
			return ""
		}
		return got.ResourceVersion
	}).Should(Equal(want.ResourceVersion))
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

// counter reads one series of a counter vector. Tests compare before and after, because
// the metrics are process-wide and other specs move them too.
func counter(vec interface {
	WithLabelValues(...string) prometheus.Counter
}, label string) float64 {
	return testutil.ToFloat64(vec.WithLabelValues(label))
}

// histogramCount is how many times previewenv_time_to_ready_seconds was observed.
func histogramCount() uint64 {
	m := &dto.Metric{}
	Expect(metrics.TimeToReady.Write(m)).To(Succeed())
	return m.GetHistogram().GetSampleCount()
}

// newTeamNamespace creates an empty namespace for PreviewEnvs, for specs that count
// previews per namespace.
func newTeamNamespace() string {
	team := fmt.Sprintf("team-%d", peCounter.Add(1))
	Expect(k8sClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: team}})).To(Succeed())
	return team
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

	It("becomes Ready when the pods are available and the Gateway accepts the route", func() {
		h.create(nil)
		h.reconcile()
		h.markAvailable()
		h.reconcile()

		By("staying Provisioning while the route is pending")
		pe := h.get()
		Expect(pe.Status.Phase).To(Equal(appsv1beta1.PhaseProvisioning))
		Expect(condition(pe, appsv1beta1.ConditionRouteConfigured).Reason).To(Equal(ReasonRoutePending))
		Expect(pe.Status.URL).To(BeEmpty())

		before := histogramCount()
		h.setRouteStatus(metav1.ConditionTrue, "Accepted")
		h.reconcile()
		pe = h.get()
		Expect(pe.Status.Phase).To(Equal(appsv1beta1.PhaseReady))
		Expect(histogramCount()).To(Equal(before + 1))
		Expect(condition(pe, appsv1beta1.ConditionReady).Status).To(Equal(metav1.ConditionTrue))
		Expect(condition(pe, appsv1beta1.ConditionRouteConfigured).Status).To(Equal(metav1.ConditionTrue))
		Expect(pe.Status.URL).To(Equal("https://" + pe.Spec.Routing.Host))
		h.expectEvent("Ready")
	})

	It("changes nothing when reconciling the same state again", func() {
		h.create(nil)
		h.reconcile()
		h.markAvailable()
		h.setRouteStatus(metav1.ConditionTrue, "Accepted")
		h.reconcile()
		Expect(h.get().Status.Phase).To(Equal(appsv1beta1.PhaseReady))

		ns := h.namespace()
		objects := []client.Object{
			&appsv1beta1.PreviewEnv{ObjectMeta: metav1.ObjectMeta{Namespace: h.key.Namespace, Name: h.key.Name}},
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}},
			&corev1.ResourceQuota{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: quotaName}},
			&networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: networkPolicyName}},
			&appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: appName}},
			&corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: appName}},
			&gatewayv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: appName}},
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

		conflicts := counter(metrics.Conflicts, ReasonNamespaceConflict)
		res := h.reconcile()
		pe := h.get()
		Expect(pe.Status.Phase).To(Equal(appsv1beta1.PhaseFailed))
		Expect(condition(pe, appsv1beta1.ConditionReady).Reason).To(Equal(ReasonNamespaceConflict))
		Expect(counter(metrics.Conflicts, ReasonNamespaceConflict)).To(Equal(conflicts + 1))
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

		expirations := counter(metrics.Expirations, "Delete")
		h.clock.Step(testTTL*time.Second + time.Minute)
		h.reconcile()
		Expect(h.get().DeletionTimestamp).NotTo(BeNil())
		h.expectEvent("Expired")
		Expect(counter(metrics.Expirations, "Delete")).To(Equal(expirations + 1))
	})

	It("scales to zero when the TTL runs out with action ScaleToZero, and back up when the TTL grows", func() {
		h.create(func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Expiration.Action = appsv1beta1.ExpiryActionScaleToZero
		})
		h.reconcile()

		expirations := counter(metrics.Expirations, "ScaleToZero")
		h.clock.Step(testTTL*time.Second + time.Minute)
		res := h.reconcile()
		Expect(counter(metrics.Expirations, "ScaleToZero")).To(Equal(expirations + 1))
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
		completed := counter(metrics.Cleanups, metrics.CleanupCompleted)
		h.reconcile()
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, h.key, &appsv1beta1.PreviewEnv{}))).To(BeTrue())
		Expect(counter(metrics.Cleanups, metrics.CleanupCompleted)).To(Equal(completed + 1))
	})

	It("removes the finalizer after the cleanup timeout when the namespace is stuck", func() {
		h.create(nil)
		h.reconcile()
		Expect(k8sClient.Delete(ctx, h.get())).To(Succeed())
		h.reconcile()

		timedOut := counter(metrics.Cleanups, metrics.CleanupTimedOut)
		h.clock.Step(DefaultCleanupTimeout + time.Minute)
		h.reconcile()
		Expect(counter(metrics.Cleanups, metrics.CleanupTimedOut)).To(Equal(timedOut + 1))
		Expect(apierrors.IsNotFound(k8sClient.Get(ctx, h.key, &appsv1beta1.PreviewEnv{}))).To(BeTrue())
		h.expectEvent("CleanupTimeout")
	})

	It("creates an HTTPRoute that attaches the host to the Gateway", func() {
		h.create(nil)
		h.reconcile()

		route := h.route()
		pe := h.get()
		Expect(route.Labels).To(HaveKeyWithValue(LabelOwnerUID, string(pe.UID)))
		Expect(route.Spec.Hostnames).To(ConsistOf(gatewayv1.Hostname(pe.Spec.Routing.Host)))
		Expect(route.Spec.ParentRefs).To(HaveLen(1))
		Expect(string(route.Spec.ParentRefs[0].Name)).To(Equal("preview"))
		Expect(string(*route.Spec.ParentRefs[0].Namespace)).To(Equal("gateway-system"))
		backend := route.Spec.Rules[0].BackendRefs[0]
		Expect(string(backend.Name)).To(Equal(appName))
		Expect(*backend.Port).To(Equal(pe.Spec.Port))
	})

	It("fails when the Gateway rejects the route", func() {
		h.create(nil)
		h.reconcile()
		h.markAvailable()
		h.setRouteStatus(metav1.ConditionFalse, "NotAllowedByListeners")
		h.reconcile()

		pe := h.get()
		Expect(pe.Status.Phase).To(Equal(appsv1beta1.PhaseFailed))
		Expect(condition(pe, appsv1beta1.ConditionRouteConfigured).Reason).To(Equal("NotAllowedByListeners"))
		Expect(condition(pe, appsv1beta1.ConditionReady).Reason).To(Equal(ReasonRouteRejected))
		Expect(pe.Status.URL).To(BeEmpty())
		h.expectEvent(ReasonRouteRejected)
	})

	It("fails without a Gateway and creates no route", func() {
		h.create(func(pe *appsv1beta1.PreviewEnv) { pe.Spec.Routing.GatewayRef = nil })
		h.reconcile()

		pe := h.get()
		Expect(pe.Status.Phase).To(Equal(appsv1beta1.PhaseFailed))
		Expect(condition(pe, appsv1beta1.ConditionRouteConfigured).Reason).To(Equal(ReasonNoGateway))
		Expect(h.hasRoute()).To(BeFalse())
		By("still running the workload")
		h.deployment()
	})

	It("gives a contested host to the oldest PreviewEnv, and hands it over when that one goes", func() {
		team := newTeamNamespace()
		host := fmt.Sprintf("shared-%d.preview.example.com", peCounter.Add(1))

		older := h
		older.create(func(pe *appsv1beta1.PreviewEnv) { pe.Spec.Routing.Host = host })
		// creationTimestamp has one-second precision: make the order unambiguous.
		time.Sleep(1100 * time.Millisecond)
		newer := newHarness()
		newer.create(func(pe *appsv1beta1.PreviewEnv) {
			pe.Namespace = team
			pe.Spec.Routing.Host = host
		})
		waitForHostCache(older.key)
		waitForHostCache(newer.key)

		hostConflicts := counter(metrics.Conflicts, ReasonHostConflict)
		older.reconcile()
		newer.reconcile()
		Expect(counter(metrics.Conflicts, ReasonHostConflict)).To(Equal(hostConflicts + 1))
		Expect(older.hasRoute()).To(BeTrue())
		Expect(newer.hasRoute()).To(BeFalse())
		pe := newer.get()
		Expect(pe.Status.Phase).To(Equal(appsv1beta1.PhaseFailed))
		hc := condition(pe, appsv1beta1.ConditionRouteConfigured)
		Expect(hc.Reason).To(Equal(ReasonHostConflict))
		Expect(hc.Message).To(ContainSubstring(older.key.String()))
		newer.expectEvent(ReasonHostConflict)
		By("keeping the loser's pods running")
		Expect(*newer.deployment().Spec.Replicas).To(Equal(int32(1)))

		By("handing the host over once the older one is being deleted")
		Expect(k8sClient.Delete(ctx, older.get())).To(Succeed())
		waitForHostCache(older.key)
		newer.reconcile()
		Expect(newer.hasRoute()).To(BeTrue())
		Expect(condition(newer.get(), appsv1beta1.ConditionRouteConfigured).Reason).To(Equal(ReasonRoutePending))
	})

	It("frees a contested host when the loser moves to another host", func() {
		host := fmt.Sprintf("shared-%d.preview.example.com", peCounter.Add(1))
		older := h
		older.create(func(pe *appsv1beta1.PreviewEnv) { pe.Spec.Routing.Host = host })
		time.Sleep(1100 * time.Millisecond)
		newer := newHarness()
		newer.create(func(pe *appsv1beta1.PreviewEnv) { pe.Spec.Routing.Host = host })
		waitForHostCache(older.key)
		waitForHostCache(newer.key)
		newer.reconcile()
		Expect(newer.hasRoute()).To(BeFalse())

		pe := newer.get()
		pe.Spec.Routing.Host = "moved-" + host
		Expect(k8sClient.Update(ctx, pe)).To(Succeed())
		waitForHostCache(newer.key)
		newer.reconcile()
		Expect(newer.hasRoute()).To(BeTrue())
		Expect(newer.route().Spec.Hostnames).To(ConsistOf(gatewayv1.Hostname("moved-" + host)))

		older.reconcile()
		Expect(older.route().Spec.Hostnames).To(ConsistOf(gatewayv1.Hostname(host)))
	})

	It("holds previews above the per-namespace cap in Pending, oldest first", func() {
		team := newTeamNamespace()
		inTeam := func(pe *appsv1beta1.PreviewEnv) { pe.Namespace = team }
		first, second, third := h, newHarness(), newHarness()
		for _, p := range []*harness{first, second, third} {
			p.r.MaxPreviewsPerNamespace = 2
			p.create(inTeam)
			// creationTimestamp has one-second precision: make the order unambiguous.
			time.Sleep(1100 * time.Millisecond)
		}
		for _, p := range []*harness{first, second} {
			waitForHostCache(p.key)
			p.reconcile()
			waitForHostCache(p.key)
		}
		waitForHostCache(third.key)

		res := third.reconcile()
		pe := third.get()
		Expect(pe.Status.Phase).To(Equal(appsv1beta1.PhasePending))
		Expect(pe.Status.Namespace).To(BeEmpty())
		ready := condition(pe, appsv1beta1.ConditionReady)
		Expect(ready.Reason).To(Equal(ReasonLimitReached))
		Expect(ready.Message).To(ContainSubstring("2 of 2 previews active in namespace " + team))
		Expect(res.RequeueAfter).To(Equal(limitRetryInterval))
		third.expectEvent(ReasonLimitReached)
		Expect(apierrors.IsNotFound(
			k8sClient.Get(ctx, types.NamespacedName{Name: third.namespace()}, &corev1.Namespace{}))).To(BeTrue())

		By("leaving running previews alone when the cap is lowered")
		first.r.MaxPreviewsPerNamespace = 1
		first.reconcile()
		Expect(first.get().Status.Namespace).NotTo(BeEmpty())
		Expect(condition(first.get(), appsv1beta1.ConditionReady).Reason).NotTo(Equal(ReasonLimitReached))

		By("admitting the waiting preview once a running one is being deleted")
		Expect(k8sClient.Delete(ctx, first.get())).To(Succeed())
		waitForHostCache(first.key)
		waitForHostCache(third.key)
		third.reconcile()
		pe = third.get()
		Expect(pe.Status.Namespace).To(Equal(third.namespace()))
		Expect(condition(pe, appsv1beta1.ConditionReady).Reason).To(Equal(ReasonProgressing))
		third.deployment()
	})

	It("holds previews above the cluster-wide cap in Pending", func() {
		team := newTeamNamespace()
		running := h
		running.create(func(pe *appsv1beta1.PreviewEnv) { pe.Namespace = team })
		running.reconcile()
		waitForHostCache(running.key)

		// Other specs leave previews behind: cap at what is active now.
		var all appsv1beta1.PreviewEnvList
		Expect(hostCache.List(ctx, &all)).To(Succeed())
		active := 0
		for i := range all.Items {
			if isActive(&all.Items[i]) {
				active++
			}
		}
		waiting := newHarness()
		waiting.r.MaxPreviews = active
		waiting.create(func(pe *appsv1beta1.PreviewEnv) { pe.Namespace = team })
		waitForHostCache(waiting.key)
		waiting.reconcile()
		Expect(condition(waiting.get(), appsv1beta1.ConditionReady).Message).
			To(ContainSubstring(fmt.Sprintf("%d of %d previews active in the cluster", active, active)))

		Expect(k8sClient.Delete(ctx, running.get())).To(Succeed())
		waitForHostCache(running.key)
		waiting.reconcile()
		Expect(waiting.get().Status.Namespace).To(Equal(waiting.namespace()))
	})

	It("deletes an expired ScaleToZero preview when its retention period ends", func() {
		h.r.ExpiredRetention = time.Hour
		h.create(func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Expiration.Action = appsv1beta1.ExpiryActionScaleToZero
		})
		h.reconcile()

		h.clock.Step(testTTL*time.Second + time.Minute)
		res := h.reconcile()
		pe := h.get()
		Expect(pe.Status.Phase).To(Equal(appsv1beta1.PhaseExpired))
		Expect(condition(pe, appsv1beta1.ConditionReady).Message).To(ContainSubstring("will be deleted at"))
		Expect(res.RequeueAfter).To(BeNumerically("~", time.Hour-time.Minute, 5*time.Second))

		retentionEnded := counter(metrics.Expirations, "RetentionEnded")
		h.clock.Step(time.Hour)
		h.reconcile()
		Expect(h.get().DeletionTimestamp).NotTo(BeNil())
		h.expectEvent("RetentionEnded")
		Expect(counter(metrics.Expirations, "RetentionEnded")).To(Equal(retentionEnded + 1))
	})

	It("moves the deletion time when the TTL of an expired preview grows", func() {
		h.r.ExpiredRetention = time.Hour
		h.create(func(pe *appsv1beta1.PreviewEnv) {
			pe.Spec.Expiration.Action = appsv1beta1.ExpiryActionScaleToZero
		})
		h.reconcile()
		h.clock.Step(testTTL*time.Second + time.Minute)
		h.reconcile()

		pe := h.get()
		pe.Spec.Expiration.TTLSeconds = 3 * testTTL
		Expect(k8sClient.Update(ctx, pe)).To(Succeed())
		h.clock.Step(time.Hour) // past the old deletion time
		h.reconcile()
		pe = h.get()
		Expect(pe.DeletionTimestamp).To(BeNil())
		Expect(pe.Status.Phase).NotTo(Equal(appsv1beta1.PhaseExpired))
	})

	It("lets extra namespaces through the NetworkPolicy", func() {
		h.r.AllowedIngressNamespaces = []string{"envoy-gateway-system"}
		h.create(nil)
		h.reconcile()

		np := &networkingv1.NetworkPolicy{}
		Expect(k8sClient.Get(ctx, types.NamespacedName{Namespace: h.namespace(), Name: networkPolicyName}, np)).To(Succeed())
		var allowed []string
		for _, rule := range np.Spec.Ingress {
			if sel := rule.From[0].NamespaceSelector; sel != nil {
				allowed = append(allowed, sel.MatchLabels[corev1.LabelMetadataName])
			}
		}
		Expect(allowed).To(Equal([]string{"gateway-system", "envoy-gateway-system"}))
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
