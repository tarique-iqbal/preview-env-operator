package controller

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
	"github.com/tarique-iqbal/preview-env-operator/internal/index"
)

var testGateway = &appsv1beta1.GatewayReference{Name: "preview", Namespace: "gateway-system"}

func parentStatus(ref gatewayv1.ParentReference, conds ...metav1.Condition) gatewayv1.RouteParentStatus {
	return gatewayv1.RouteParentStatus{ParentRef: ref, ControllerName: "example.com/gw", Conditions: conds}
}

func cond(t gatewayv1.RouteConditionType, s metav1.ConditionStatus, reason string, gen int64) metav1.Condition {
	return metav1.Condition{Type: string(t), Status: s, Reason: reason, ObservedGeneration: gen}
}

func TestRouteStateFrom(t *testing.T) {
	ours := gatewayv1.ParentReference{
		Group: new(gatewayv1.Group(gatewayv1.GroupName)), Kind: new(gatewayv1.Kind("Gateway")),
		Namespace: new(gatewayv1.Namespace("gateway-system")), Name: "preview",
	}
	// Group and kind default to Gateway API Gateway.
	oursDefaults := gatewayv1.ParentReference{Namespace: new(gatewayv1.Namespace("gateway-system")), Name: "preview"}
	other := gatewayv1.ParentReference{Namespace: new(gatewayv1.Namespace("gateway-system")), Name: "other"}

	cases := []struct {
		name    string
		parents []gatewayv1.RouteParentStatus
		status  metav1.ConditionStatus
		reason  string
		failed  bool
	}{
		{name: "no status yet", status: metav1.ConditionFalse, reason: ReasonRoutePending},
		{
			name: "accepted",
			parents: []gatewayv1.RouteParentStatus{parentStatus(ours,
				cond(gatewayv1.RouteConditionAccepted, metav1.ConditionTrue, "Accepted", 2),
				cond(gatewayv1.RouteConditionResolvedRefs, metav1.ConditionTrue, "ResolvedRefs", 2))},
			status: metav1.ConditionTrue, reason: ReasonRouteAccepted,
		},
		{
			name: "accepted, parentRef with defaults",
			parents: []gatewayv1.RouteParentStatus{parentStatus(oursDefaults,
				cond(gatewayv1.RouteConditionAccepted, metav1.ConditionTrue, "Accepted", 2))},
			status: metav1.ConditionTrue, reason: ReasonRouteAccepted,
		},
		{
			name: "accepted for an older generation",
			parents: []gatewayv1.RouteParentStatus{parentStatus(ours,
				cond(gatewayv1.RouteConditionAccepted, metav1.ConditionTrue, "Accepted", 1))},
			status: metav1.ConditionFalse, reason: ReasonRoutePending,
		},
		{
			name: "only another Gateway answered",
			parents: []gatewayv1.RouteParentStatus{parentStatus(other,
				cond(gatewayv1.RouteConditionAccepted, metav1.ConditionTrue, "Accepted", 2))},
			status: metav1.ConditionFalse, reason: ReasonRoutePending,
		},
		{
			name: "rejected",
			parents: []gatewayv1.RouteParentStatus{parentStatus(ours,
				cond(gatewayv1.RouteConditionAccepted, metav1.ConditionFalse, "NotAllowedByListeners", 2))},
			status: metav1.ConditionFalse, reason: "NotAllowedByListeners", failed: true,
		},
		{
			name: "backend not resolved",
			parents: []gatewayv1.RouteParentStatus{parentStatus(ours,
				cond(gatewayv1.RouteConditionAccepted, metav1.ConditionTrue, "Accepted", 2),
				cond(gatewayv1.RouteConditionResolvedRefs, metav1.ConditionFalse, "BackendNotFound", 2))},
			status: metav1.ConditionFalse, reason: "BackendNotFound",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			route := &gatewayv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Namespace: "preview-x", Generation: 2}}
			route.Status.Parents = tc.parents
			got := routeStateFrom(route, testGateway)
			if got.status != tc.status || got.reason != tc.reason || got.failed != tc.failed {
				t.Errorf("got %s/%s failed=%v, want %s/%s failed=%v",
					got.status, got.reason, got.failed, tc.status, tc.reason, tc.failed)
			}
		})
	}
}

func previewWithHost(ns, name, uid, host string, created time.Time) *appsv1beta1.PreviewEnv {
	return &appsv1beta1.PreviewEnv{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: types.UID(uid),
			CreationTimestamp: metav1.NewTime(created)},
		Spec: appsv1beta1.PreviewEnvSpec{Routing: appsv1beta1.Routing{Host: host}},
	}
}

func TestHostOwner(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	older := *previewWithHost("b", "older", "1", "h", t0)
	newer := *previewWithHost("a", "newer", "2", "h", t0.Add(time.Minute))
	tieA := *previewWithHost("a", "tie", "3", "h", t0)
	deleting := *previewWithHost("a", "deleting", "4", "h", t0.Add(-time.Hour))
	deleting.DeletionTimestamp = new(metav1.NewTime(t0))

	if got := hostOwner([]appsv1beta1.PreviewEnv{newer, older}); got.Name != "older" {
		t.Errorf("owner = %s, want older", got.Name)
	}
	if got := hostOwner([]appsv1beta1.PreviewEnv{older, tieA}); got.Name != "tie" {
		t.Errorf("owner = %s/%s, want a/tie (name breaks ties)", got.Namespace, got.Name)
	}
	if got := hostOwner([]appsv1beta1.PreviewEnv{deleting, newer}); got.Name != "newer" {
		t.Errorf("owner = %s, want newer (deleting ones are skipped)", got.Name)
	}
	if got := hostOwner([]appsv1beta1.PreviewEnv{deleting}); got != nil {
		t.Errorf("owner = %s, want none", got.Name)
	}
}

func TestHostPeers(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := appsv1beta1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	self := previewWithHost("default", "self", "1", "old.example.com", t0)
	oldPeer := previewWithHost("default", "old-peer", "2", "old.example.com", t0)
	newPeer := previewWithHost("default", "new-peer", "3", "new.example.com", t0)
	reader := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(self, oldPeer, newPeer).
		WithIndex(&appsv1beta1.PreviewEnv{}, index.PreviewEnvHost, index.PreviewEnvHostValue).
		Build()
	h := hostPeers(reader)
	ctx := context.Background()

	drain := func(q workqueue.TypedRateLimitingInterface[reconcile.Request]) map[string]bool {
		got := map[string]bool{}
		for q.Len() > 0 {
			item, _ := q.Get()
			got[item.Name] = true
			q.Done(item)
		}
		return got
	}
	newQueue := func() workqueue.TypedRateLimitingInterface[reconcile.Request] {
		return workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[reconcile.Request]())
	}

	moved := self.DeepCopy()
	moved.Spec.Routing.Host = "new.example.com"
	q := newQueue()
	h.Update(ctx, event.UpdateEvent{ObjectOld: self, ObjectNew: moved}, q)
	if got := drain(q); len(got) != 2 || !got["old-peer"] || !got["new-peer"] {
		t.Errorf("host change enqueued %v, want old-peer and new-peer", got)
	}

	q = newQueue()
	h.Update(ctx, event.UpdateEvent{ObjectOld: self, ObjectNew: self.DeepCopy()}, q)
	if got := drain(q); len(got) != 0 {
		t.Errorf("no-op update enqueued %v", got)
	}

	deleting := self.DeepCopy()
	deleting.DeletionTimestamp = new(metav1.Now())
	q = newQueue()
	h.Update(ctx, event.UpdateEvent{ObjectOld: self, ObjectNew: deleting}, q)
	if got := drain(q); len(got) != 1 || !got["old-peer"] {
		t.Errorf("deletion start enqueued %v, want old-peer", got)
	}

	q = newQueue()
	h.Delete(ctx, event.DeleteEvent{Object: self}, q)
	if got := drain(q); len(got) != 1 || !got["old-peer"] {
		t.Errorf("delete enqueued %v, want old-peer", got)
	}
}
