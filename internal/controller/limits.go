package controller

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
)

// ReasonLimitReached is the Ready reason of a preview waiting for a free slot under
// --max-previews or --max-previews-per-namespace.
const ReasonLimitReached = "LimitReached"

// limitRetryInterval is how often a waiting preview looks again, in case the event that
// should have woken it was missed or the cap was raised by restarting the operator.
const limitRetryInterval = 5 * time.Minute

// isActive reports whether a preview uses a slot: it was provisioned (it has a
// namespace) and is not being deleted. Failed and Expired previews count too, because
// they still hold a namespace and its quota.
func isActive(pe *appsv1beta1.PreviewEnv) bool {
	return pe.Status.Namespace != "" && pe.DeletionTimestamp.IsZero()
}

// admitted applies the cap to pe. Active previews are always admitted, so lowering the
// cap never tears down a running preview. Waiting previews are admitted oldest first,
// with ties broken by namespace/name, into the slots that are free. It returns whether
// pe is admitted and how many previews are active.
func admitted(pe *appsv1beta1.PreviewEnv, candidates []appsv1beta1.PreviewEnv, limit int) (bool, int) {
	active := 0
	waiting := make([]*appsv1beta1.PreviewEnv, 0, len(candidates)+1)
	seen := false
	for i := range candidates {
		c := &candidates[i]
		if c.UID == pe.UID {
			seen = true
			c = pe // the freshest copy
		}
		switch {
		case isActive(c):
			active++
		case c.DeletionTimestamp.IsZero():
			waiting = append(waiting, c)
		}
	}
	if limit <= 0 || isActive(pe) {
		return true, active
	}
	if !seen {
		// The cache hasn't seen pe yet.
		waiting = append(waiting, pe)
	}

	slices.SortFunc(waiting, func(a, b *appsv1beta1.PreviewEnv) int {
		return cmp.Or(
			a.CreationTimestamp.Compare(b.CreationTimestamp.Time),
			cmp.Compare(a.Namespace+"/"+a.Name, b.Namespace+"/"+b.Name),
		)
	})
	free := limit - active
	for i, w := range waiting {
		if w.UID == pe.UID {
			return i < free, active
		}
	}
	return false, active
}

// checkLimits returns a message when pe has to wait for a free slot.
func (r *PreviewEnvReconciler) checkLimits(ctx context.Context, pe *appsv1beta1.PreviewEnv) (string, error) {
	if r.MaxPreviewsPerNamespace > 0 {
		var list appsv1beta1.PreviewEnvList
		if err := r.cacheReader().List(ctx, &list, client.InNamespace(pe.Namespace)); err != nil {
			return "", fmt.Errorf("listing PreviewEnvs in %s: %w", pe.Namespace, err)
		}
		if ok, active := admitted(pe, list.Items, r.MaxPreviewsPerNamespace); !ok {
			return fmt.Sprintf("%d of %d previews active in namespace %s; waiting for one to be deleted",
				active, r.MaxPreviewsPerNamespace, pe.Namespace), nil
		}
	}
	if r.MaxPreviews > 0 {
		var list appsv1beta1.PreviewEnvList
		if err := r.cacheReader().List(ctx, &list); err != nil {
			return "", fmt.Errorf("listing PreviewEnvs: %w", err)
		}
		if ok, active := admitted(pe, list.Items, r.MaxPreviews); !ok {
			return fmt.Sprintf("%d of %d previews active in the cluster; waiting for one to be deleted",
				active, r.MaxPreviews), nil
		}
	}
	return "", nil
}

// limitWaiters enqueues the previews waiting for a slot when a preview frees one: when
// it is deleted or its deletion starts.
func limitWaiters(reader client.Reader) handler.TypedEventHandler[client.Object, reconcile.Request] {
	enqueue := func(ctx context.Context, q workqueue.TypedRateLimitingInterface[reconcile.Request], self client.Object) {
		var list appsv1beta1.PreviewEnvList
		if err := reader.List(ctx, &list); err != nil {
			logf.FromContext(ctx).Error(err, "Failed to list PreviewEnvs waiting for a slot")
			return
		}
		for i := range list.Items {
			pe := &list.Items[i]
			ready := meta.FindStatusCondition(pe.Status.Conditions, appsv1beta1.ConditionReady)
			if pe.UID != self.GetUID() && ready != nil && ready.Reason == ReasonLimitReached {
				q.Add(reconcile.Request{NamespacedName: client.ObjectKeyFromObject(pe)})
			}
		}
	}
	return handler.TypedFuncs[client.Object, reconcile.Request]{
		UpdateFunc: func(ctx context.Context, e event.TypedUpdateEvent[client.Object],
			q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			if e.ObjectOld.GetDeletionTimestamp().IsZero() && !e.ObjectNew.GetDeletionTimestamp().IsZero() {
				enqueue(ctx, q, e.ObjectNew)
			}
		},
		DeleteFunc: func(ctx context.Context, e event.TypedDeleteEvent[client.Object],
			q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			enqueue(ctx, q, e.Object)
		},
	}
}
