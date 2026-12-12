package controller

import (
	"fmt"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
)

// Condition reasons.
const (
	ReasonAvailable         = "Available"
	ReasonProgressing       = "Progressing"
	ReasonScaledToZero      = "ScaledToZero"
	ReasonExpired           = "Expired"
	ReasonNamespaceConflict = "NamespaceConflict"
	ReasonApplied           = "Applied"
)

// observation is what one reconcile found out about the cluster.
type observation struct {
	// namespaceConflict is non-empty when the preview namespace exists but is not ours.
	namespaceConflict string
	// expired is true when the TTL ran out and the action is ScaleToZero.
	expired bool
	// desiredReplicas is what the Deployment was asked to run.
	desiredReplicas int32
	// availableReplicas is the Deployment's status.availableReplicas.
	availableReplicas int32
	// deploymentCurrent is true when the Deployment controller has seen the latest spec.
	deploymentCurrent bool
	// route is the outcome of the routing step.
	route routeState
	// limitReached is non-empty when the preview waits for a free slot under a cap.
	limitReached string
	// deleteAt is when an expired ScaleToZero preview will be deleted; nil keeps it.
	deleteAt *time.Time
}

// computeStatus returns pe's new status. It starts from a copy of the current status,
// so meta.SetStatusCondition keeps lastTransitionTime when a condition did not change.
func computeStatus(pe *appsv1beta1.PreviewEnv, obs observation, expiresAt metav1.Time) appsv1beta1.PreviewEnvStatus {
	status := *pe.Status.DeepCopy()
	status.ObservedGeneration = pe.Generation
	status.ExpiresAt = &expiresAt

	set := func(condType string, s metav1.ConditionStatus, reason, msg string) {
		meta.SetStatusCondition(&status.Conditions, metav1.Condition{
			Type:               condType,
			Status:             s,
			Reason:             reason,
			Message:            msg,
			ObservedGeneration: pe.Generation,
		})
	}

	if obs.limitReached != "" {
		status.Phase = appsv1beta1.PhasePending
		status.Namespace = ""
		status.URL = ""
		set(appsv1beta1.ConditionReady, metav1.ConditionFalse, ReasonLimitReached, obs.limitReached)
		set(appsv1beta1.ConditionQuotaApplied, metav1.ConditionFalse, ReasonLimitReached, obs.limitReached)
		set(appsv1beta1.ConditionRouteConfigured, metav1.ConditionFalse, ReasonLimitReached, obs.limitReached)
		return status
	}

	if obs.namespaceConflict != "" {
		status.Phase = appsv1beta1.PhaseFailed
		status.Namespace = ""
		status.URL = ""
		set(appsv1beta1.ConditionReady, metav1.ConditionFalse, ReasonNamespaceConflict, obs.namespaceConflict)
		set(appsv1beta1.ConditionQuotaApplied, metav1.ConditionFalse, ReasonNamespaceConflict, obs.namespaceConflict)
		set(appsv1beta1.ConditionRouteConfigured, metav1.ConditionFalse, ReasonNamespaceConflict, obs.namespaceConflict)
		return status
	}

	status.Namespace = NamespaceName(pe)
	set(appsv1beta1.ConditionQuotaApplied, metav1.ConditionTrue, ReasonApplied, "ResourceQuota "+quotaName+" is applied")

	route := obs.route
	if route.status == "" {
		route = routeState{status: metav1.ConditionUnknown, reason: ReasonRoutePending, message: "Routing not evaluated yet"}
	}
	set(appsv1beta1.ConditionRouteConfigured, route.status, route.reason, route.message)
	routed := route.status == metav1.ConditionTrue
	status.URL = ""
	if routed {
		// TLS ends at the shared Gateway, so previews are always served over https.
		status.URL = "https://" + pe.Spec.Routing.Host
	}

	replicas := fmt.Sprintf("%d of %d replicas available", obs.availableReplicas, obs.desiredReplicas)
	switch {
	case obs.expired:
		status.Phase = appsv1beta1.PhaseExpired
		msg := "TTL ran out; the preview was scaled to zero"
		if obs.deleteAt != nil {
			msg += " and will be deleted at " + obs.deleteAt.UTC().Format(time.RFC3339)
		}
		set(appsv1beta1.ConditionReady, metav1.ConditionFalse, ReasonExpired, msg)
	case route.failed:
		status.Phase = appsv1beta1.PhaseFailed
		set(appsv1beta1.ConditionReady, metav1.ConditionFalse, route.readyReason(), route.message)
	case obs.desiredReplicas == 0:
		status.Phase = appsv1beta1.PhasePending
		set(appsv1beta1.ConditionReady, metav1.ConditionFalse, ReasonScaledToZero, "spec.replicas is 0")
	case obs.deploymentCurrent && obs.availableReplicas >= 1 && routed:
		status.Phase = appsv1beta1.PhaseReady
		set(appsv1beta1.ConditionReady, metav1.ConditionTrue, ReasonAvailable, replicas+"; "+route.message)
	default:
		status.Phase = appsv1beta1.PhaseProvisioning
		msg := replicas
		if !routed {
			msg += "; " + route.message
		}
		set(appsv1beta1.ConditionReady, metav1.ConditionFalse, ReasonProgressing, msg)
	}
	return status
}
