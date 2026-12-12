package controller

import (
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
)

var (
	accepted = routeState{status: metav1.ConditionTrue, reason: ReasonRouteAccepted, message: "accepted"}
	pending  = routeState{status: metav1.ConditionFalse, reason: ReasonRoutePending, message: "pending"}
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
		url        bool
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
			name:  "available and routed",
			obs:   observation{desiredReplicas: 2, availableReplicas: 1, deploymentCurrent: true, route: accepted},
			phase: appsv1beta1.PhaseReady, ready: metav1.ConditionTrue, reason: ReasonAvailable,
			quota: metav1.ConditionTrue, hasNsField: true, url: true,
		},
		{
			name:  "available, route pending",
			obs:   observation{desiredReplicas: 1, availableReplicas: 1, deploymentCurrent: true, route: pending},
			phase: appsv1beta1.PhaseProvisioning, ready: metav1.ConditionFalse, reason: ReasonProgressing,
			quota: metav1.ConditionTrue, hasNsField: true,
		},
		{
			name: "route rejected",
			obs: observation{desiredReplicas: 1, availableReplicas: 1, deploymentCurrent: true,
				route: routeState{status: metav1.ConditionFalse, reason: "NotAllowedByListeners", failed: true}},
			phase: appsv1beta1.PhaseFailed, ready: metav1.ConditionFalse, reason: ReasonRouteRejected,
			quota: metav1.ConditionTrue, hasNsField: true,
		},
		{
			name: "host conflict",
			obs: observation{desiredReplicas: 1, deploymentCurrent: true,
				route: routeState{status: metav1.ConditionFalse, reason: ReasonHostConflict, failed: true}},
			phase: appsv1beta1.PhaseFailed, ready: metav1.ConditionFalse, reason: ReasonHostConflict,
			quota: metav1.ConditionTrue, hasNsField: true,
		},
		{
			name: "no gateway",
			obs: observation{desiredReplicas: 1, deploymentCurrent: true,
				route: routeState{status: metav1.ConditionFalse, reason: ReasonNoGateway, failed: true}},
			phase: appsv1beta1.PhaseFailed, ready: metav1.ConditionFalse, reason: ReasonNoGateway,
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
		{
			name:  "waiting for a slot",
			obs:   observation{limitReached: "2 of 2 previews active in the cluster"},
			phase: appsv1beta1.PhasePending, ready: metav1.ConditionFalse, reason: ReasonLimitReached,
			quota: metav1.ConditionFalse,
		},
	}

	expiresAt := metav1.NewTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	for _, tc := range cases {
		if tc.obs.route.status == "" && tc.obs.namespaceConflict == "" {
			tc.obs.route = pending
		}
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
			if (got.URL == "https://pr-1.preview.example.com") != tc.url {
				t.Errorf("url = %q, want set: %v", got.URL, tc.url)
			}
			if rc := meta.FindStatusCondition(got.Conditions, appsv1beta1.ConditionRouteConfigured); rc == nil {
				t.Error("RouteConfigured is missing")
			}
			if got.ObservedGeneration != 3 || !got.ExpiresAt.Equal(&expiresAt) {
				t.Errorf("observedGeneration = %d, expiresAt = %v", got.ObservedGeneration, got.ExpiresAt)
			}
		})
	}
}

func TestComputeStatusDeleteAt(t *testing.T) {
	expiresAt := metav1.NewTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	deleteAt := expiresAt.Add(7 * 24 * time.Hour)
	obs := observation{expired: true, deploymentCurrent: true, route: pending, deleteAt: &deleteAt}
	ready := meta.FindStatusCondition(computeStatus(testPreviewEnv(), obs, expiresAt).Conditions,
		appsv1beta1.ConditionReady)
	if !strings.Contains(ready.Message, "will be deleted at 2026-01-08T00:00:00Z") {
		t.Errorf("Ready message = %q, want the deletion time", ready.Message)
	}
}

func TestComputeStatusKeepsTransitionTime(t *testing.T) {
	pe := testPreviewEnv()
	expiresAt := metav1.Now()
	obs := observation{desiredReplicas: 1, availableReplicas: 1, deploymentCurrent: true, route: accepted}

	pe.Status = computeStatus(pe, obs, expiresAt)
	first := meta.FindStatusCondition(pe.Status.Conditions, appsv1beta1.ConditionReady).LastTransitionTime
	first.Time = first.Add(-time.Hour)
	meta.FindStatusCondition(pe.Status.Conditions, appsv1beta1.ConditionReady).LastTransitionTime = first

	again := computeStatus(pe, obs, expiresAt)
	if got := meta.FindStatusCondition(again.Conditions, appsv1beta1.ConditionReady).LastTransitionTime; !got.Equal(&first) {
		t.Errorf("lastTransitionTime changed from %v to %v without a status change", first, got)
	}
}
