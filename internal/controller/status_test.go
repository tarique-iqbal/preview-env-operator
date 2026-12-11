package controller

import (
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
)

func TestComputeStatus(t *testing.T) {
	cases := []struct {
		name       string
		obs        observation
		phase      appsv1beta1.Phase
		ready      metav1.ConditionStatus
		reason     string
		quota      metav1.ConditionStatus
		hasNsField bool
	}{
		{
			name:  "pods not available yet",
			obs:   observation{desiredReplicas: 1},
			phase: appsv1beta1.PhaseProvisioning, ready: metav1.ConditionFalse, reason: ReasonProgressing,
			quota: metav1.ConditionTrue, hasNsField: true,
		},
		{
			name:  "stale deployment status",
			obs:   observation{desiredReplicas: 1, availableReplicas: 1},
			phase: appsv1beta1.PhaseProvisioning, ready: metav1.ConditionFalse, reason: ReasonProgressing,
			quota: metav1.ConditionTrue, hasNsField: true,
		},
		{
			name:  "available",
			obs:   observation{desiredReplicas: 2, availableReplicas: 1, deploymentCurrent: true},
			phase: appsv1beta1.PhaseReady, ready: metav1.ConditionTrue, reason: ReasonAvailable,
			quota: metav1.ConditionTrue, hasNsField: true,
		},
		{
			name:  "user scaled to zero",
			obs:   observation{desiredReplicas: 0, deploymentCurrent: true},
			phase: appsv1beta1.PhasePending, ready: metav1.ConditionFalse, reason: ReasonScaledToZero,
			quota: metav1.ConditionTrue, hasNsField: true,
		},
		{
			name:  "expired with ScaleToZero",
			obs:   observation{expired: true, desiredReplicas: 0, deploymentCurrent: true},
			phase: appsv1beta1.PhaseExpired, ready: metav1.ConditionFalse, reason: ReasonExpired,
			quota: metav1.ConditionTrue, hasNsField: true,
		},
		{
			name:  "namespace conflict",
			obs:   observation{namespaceConflict: "taken"},
			phase: appsv1beta1.PhaseFailed, ready: metav1.ConditionFalse, reason: ReasonNamespaceConflict,
			quota: metav1.ConditionFalse,
		},
	}

	expiresAt := metav1.NewTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pe := testPreviewEnv()
			pe.Generation = 3
			got := computeStatus(pe, tc.obs, expiresAt)

			if got.Phase != tc.phase {
				t.Errorf("phase = %s, want %s", got.Phase, tc.phase)
			}
			ready := meta.FindStatusCondition(got.Conditions, appsv1beta1.ConditionReady)
			if ready == nil || ready.Status != tc.ready || ready.Reason != tc.reason || ready.ObservedGeneration != 3 {
				t.Errorf("Ready = %+v, want %s/%s at generation 3", ready, tc.ready, tc.reason)
			}
			quota := meta.FindStatusCondition(got.Conditions, appsv1beta1.ConditionQuotaApplied)
			if quota == nil || quota.Status != tc.quota {
				t.Errorf("QuotaApplied = %+v, want %s", quota, tc.quota)
			}
			if (got.Namespace != "") != tc.hasNsField {
				t.Errorf("namespace = %q", got.Namespace)
			}
			if got.ObservedGeneration != 3 || !got.ExpiresAt.Equal(&expiresAt) {
				t.Errorf("observedGeneration = %d, expiresAt = %v", got.ObservedGeneration, got.ExpiresAt)
			}
		})
	}
}

func TestComputeStatusKeepsTransitionTime(t *testing.T) {
	pe := testPreviewEnv()
	expiresAt := metav1.Now()
	obs := observation{desiredReplicas: 1, availableReplicas: 1, deploymentCurrent: true}

	pe.Status = computeStatus(pe, obs, expiresAt)
	first := meta.FindStatusCondition(pe.Status.Conditions, appsv1beta1.ConditionReady).LastTransitionTime
	first.Time = first.Add(-time.Hour)
	meta.FindStatusCondition(pe.Status.Conditions, appsv1beta1.ConditionReady).LastTransitionTime = first

	again := computeStatus(pe, obs, expiresAt)
	if got := meta.FindStatusCondition(again.Conditions, appsv1beta1.ConditionReady).LastTransitionTime; !got.Equal(&first) {
		t.Errorf("lastTransitionTime changed from %v to %v without a status change", first, got)
	}
}
