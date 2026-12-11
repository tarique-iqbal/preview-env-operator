package controller

import (
	"fmt"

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

	if obs.namespaceConflict != "" {
		status.Phase = appsv1beta1.PhaseFailed
		status.Namespace = ""
		set(appsv1beta1.ConditionReady, metav1.ConditionFalse, ReasonNamespaceConflict, obs.namespaceConflict)
		set(appsv1beta1.ConditionQuotaApplied, metav1.ConditionFalse, ReasonNamespaceConflict, obs.namespaceConflict)
		return status
	}

	status.Namespace = NamespaceName(pe)
	set(appsv1beta1.ConditionQuotaApplied, metav1.ConditionTrue, ReasonApplied, "ResourceQuota "+quotaName+" is applied")

	replicas := fmt.Sprintf("%d of %d replicas available", obs.availableReplicas, obs.desiredReplicas)
	switch {
	case obs.expired:
		status.Phase = appsv1beta1.PhaseExpired
		set(appsv1beta1.ConditionReady, metav1.ConditionFalse, ReasonExpired, "TTL ran out; the preview was scaled to zero")
	case obs.desiredReplicas == 0:
		status.Phase = appsv1beta1.PhasePending
		set(appsv1beta1.ConditionReady, metav1.ConditionFalse, ReasonScaledToZero, "spec.replicas is 0")
	case obs.deploymentCurrent && obs.availableReplicas >= 1:
		status.Phase = appsv1beta1.PhaseReady
		set(appsv1beta1.ConditionReady, metav1.ConditionTrue, ReasonAvailable, replicas)
	default:
		status.Phase = appsv1beta1.PhaseProvisioning
		set(appsv1beta1.ConditionReady, metav1.ConditionFalse, ReasonProgressing, replicas)
	}
	return status
}
