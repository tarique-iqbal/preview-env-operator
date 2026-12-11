package controller

import (
	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// previewEnvChanged passes spec changes and the start of deletion. Status and
// metadata-only edits, including the controller's own writes, do not trigger a reconcile.
var previewEnvChanged = predicate.Or(
	predicate.GenerationChangedPredicate{},
	predicate.Funcs{
		CreateFunc:  func(event.CreateEvent) bool { return false },
		DeleteFunc:  func(event.DeleteEvent) bool { return false },
		GenericFunc: func(event.GenericEvent) bool { return false },
		UpdateFunc: func(e event.UpdateEvent) bool {
			return e.ObjectOld.GetDeletionTimestamp().IsZero() && !e.ObjectNew.GetDeletionTimestamp().IsZero()
		},
	},
)

// deploymentChanged passes spec changes and the status fields the PreviewEnv status is built from.
var deploymentChanged = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		oldDep, okOld := e.ObjectOld.(*appsv1.Deployment)
		newDep, okNew := e.ObjectNew.(*appsv1.Deployment)
		if !okOld || !okNew {
			return false
		}
		return oldDep.Generation != newDep.Generation ||
			oldDep.Status.ObservedGeneration != newDep.Status.ObservedGeneration ||
			oldDep.Status.AvailableReplicas != newDep.Status.AvailableReplicas
	},
}

// namespaceChanged passes deletion and label changes, so a deleted or tampered
// namespace is noticed.
var namespaceChanged = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		return !equality.Semantic.DeepEqual(e.ObjectOld.GetLabels(), e.ObjectNew.GetLabels()) ||
			e.ObjectOld.GetDeletionTimestamp().IsZero() != e.ObjectNew.GetDeletionTimestamp().IsZero()
	},
}

// routeChanged passes spec changes and changes to the Gateway's answer in status.parents.
var routeChanged = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		oldRoute, okOld := e.ObjectOld.(*gatewayv1.HTTPRoute)
		newRoute, okNew := e.ObjectNew.(*gatewayv1.HTTPRoute)
		if !okOld || !okNew {
			return false
		}
		return oldRoute.Generation != newRoute.Generation ||
			!equality.Semantic.DeepEqual(oldRoute.Status.Parents, newRoute.Status.Parents)
	},
}
