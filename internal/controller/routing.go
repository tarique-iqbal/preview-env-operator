package controller

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
	"github.com/tarique-iqbal/preview-env-operator/internal/index"
)

// RouteConfigured reasons set by the controller itself. When the Gateway rejects a
// route, its own reason is copied instead.
const (
	ReasonRouteAccepted = "Accepted"
	ReasonRoutePending  = "Pending"
	ReasonNoGateway     = "NoGateway"
	ReasonHostConflict  = "HostConflict"
	// ReasonRouteRejected is the Ready reason when the Gateway rejected the route.
	ReasonRouteRejected = "RouteRejected"
)

// routeState is what the routing step found out. failed means a human must act:
// no Gateway, a host conflict, or a route the Gateway rejected.
type routeState struct {
	status  metav1.ConditionStatus
	reason  string
	message string
	failed  bool
}

// readyReason is the Ready condition's reason for a failed route.
func (s routeState) readyReason() string {
	if s.reason == ReasonNoGateway || s.reason == ReasonHostConflict {
		return s.reason
	}
	return ReasonRouteRejected
}

// routeStateFrom reads the answer of the Gateway controller from the route's status.
func routeStateFrom(route *gatewayv1.HTTPRoute, gw *appsv1beta1.GatewayReference) routeState {
	pending := routeState{status: metav1.ConditionFalse, reason: ReasonRoutePending,
		message: "Waiting for the Gateway to accept the HTTPRoute"}

	for _, parent := range route.Status.Parents {
		if !parentMatches(parent.ParentRef, gw, route.Namespace) {
			continue
		}
		accepted := meta.FindStatusCondition(parent.Conditions, string(gatewayv1.RouteConditionAccepted))
		if accepted == nil || accepted.ObservedGeneration < route.Generation {
			return pending
		}
		if accepted.Status == metav1.ConditionFalse {
			return routeState{status: metav1.ConditionFalse, reason: accepted.Reason,
				message: "Gateway rejected the HTTPRoute: " + accepted.Message, failed: true}
		}
		resolved := meta.FindStatusCondition(parent.Conditions, string(gatewayv1.RouteConditionResolvedRefs))
		if resolved != nil && resolved.Status == metav1.ConditionFalse {
			return routeState{status: metav1.ConditionFalse, reason: resolved.Reason,
				message: "Gateway could not resolve the HTTPRoute's backend: " + resolved.Message}
		}
		if accepted.Status == metav1.ConditionTrue {
			return routeState{status: metav1.ConditionTrue, reason: ReasonRouteAccepted,
				message: "HTTPRoute is accepted by Gateway " + gatewayKey(gw, route.Namespace)}
		}
		return pending
	}
	return pending
}

// parentMatches reports whether a status entry is about our Gateway. A route can be
// reported on by several Gateways, and only ours counts.
func parentMatches(ref gatewayv1.ParentReference, gw *appsv1beta1.GatewayReference, routeNamespace string) bool {
	group, kind, namespace := gatewayv1.GroupName, "Gateway", routeNamespace
	if ref.Group != nil {
		group = string(*ref.Group)
	}
	if ref.Kind != nil {
		kind = string(*ref.Kind)
	}
	if ref.Namespace != nil {
		namespace = string(*ref.Namespace)
	}
	want := gw.Namespace
	if want == "" {
		want = routeNamespace
	}
	return group == gatewayv1.GroupName && kind == "Gateway" && string(ref.Name) == gw.Name && namespace == want
}

func gatewayKey(gw *appsv1beta1.GatewayReference, routeNamespace string) string {
	ns := gw.Namespace
	if ns == "" {
		ns = routeNamespace
	}
	return ns + "/" + gw.Name
}

// hostOwner picks the PreviewEnv that gets a host: the oldest one that is not being
// deleted, with ties broken by namespace/name. Every reconcile of every contender
// computes the same answer, so no coordination is needed.
func hostOwner(candidates []appsv1beta1.PreviewEnv) *appsv1beta1.PreviewEnv {
	live := make([]*appsv1beta1.PreviewEnv, 0, len(candidates))
	for i := range candidates {
		if candidates[i].DeletionTimestamp.IsZero() {
			live = append(live, &candidates[i])
		}
	}
	if len(live) == 0 {
		return nil
	}
	slices.SortFunc(live, func(a, b *appsv1beta1.PreviewEnv) int {
		return cmp.Or(
			a.CreationTimestamp.Compare(b.CreationTimestamp.Time),
			cmp.Compare(a.Namespace+"/"+a.Name, b.Namespace+"/"+b.Name),
		)
	})
	return live[0]
}

// hostConflict returns a message when another PreviewEnv holds pe's host.
func hostConflict(ctx context.Context, reader client.Reader, pe *appsv1beta1.PreviewEnv) (string, error) {
	var list appsv1beta1.PreviewEnvList
	if err := reader.List(ctx, &list, client.MatchingFields{index.PreviewEnvHost: pe.Spec.Routing.Host}); err != nil {
		return "", fmt.Errorf("listing PreviewEnvs by host: %w", err)
	}
	owner := hostOwner(list.Items)
	if owner == nil || owner.UID == pe.UID {
		return "", nil
	}
	return fmt.Sprintf("host %s is used by PreviewEnv %s/%s", pe.Spec.Routing.Host, owner.Namespace, owner.Name), nil
}

// hostPeers enqueues the other PreviewEnvs that use a host when one of them lets go of
// it: on deletion, when deletion starts, or when its host changes. On a host change it
// also enqueues the peers of the new host, which may now have lost it.
func hostPeers(reader client.Reader) handler.TypedEventHandler[client.Object, reconcile.Request] {
	enqueue := func(ctx context.Context, q workqueue.TypedRateLimitingInterface[reconcile.Request],
		self client.Object, host string) {
		if host == "" {
			return
		}
		var list appsv1beta1.PreviewEnvList
		if err := reader.List(ctx, &list, client.MatchingFields{index.PreviewEnvHost: host}); err != nil {
			logf.FromContext(ctx).Error(err, "Failed to list PreviewEnvs by host", "host", host)
			return
		}
		for i := range list.Items {
			peer := &list.Items[i]
			if peer.UID != self.GetUID() {
				q.Add(reconcile.Request{NamespacedName: client.ObjectKeyFromObject(peer)})
			}
		}
	}
	host := func(obj client.Object) string {
		if pe, ok := obj.(*appsv1beta1.PreviewEnv); ok {
			return pe.Spec.Routing.Host
		}
		return ""
	}

	return handler.TypedFuncs[client.Object, reconcile.Request]{
		UpdateFunc: func(ctx context.Context, e event.TypedUpdateEvent[client.Object],
			q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			oldHost, newHost := host(e.ObjectOld), host(e.ObjectNew)
			deleting := e.ObjectOld.GetDeletionTimestamp().IsZero() && !e.ObjectNew.GetDeletionTimestamp().IsZero()
			if oldHost != newHost {
				enqueue(ctx, q, e.ObjectNew, oldHost)
				enqueue(ctx, q, e.ObjectNew, newHost)
			} else if deleting {
				enqueue(ctx, q, e.ObjectNew, oldHost)
			}
		},
		DeleteFunc: func(ctx context.Context, e event.TypedDeleteEvent[client.Object],
			q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			enqueue(ctx, q, e.Object, host(e.Object))
		},
	}
}
