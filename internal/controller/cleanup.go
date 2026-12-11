package controller

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
)

// cleanup runs when pe is being deleted. It deletes the preview namespace, which takes
// every child with it, and removes the finalizer once the namespace is gone. If the
// namespace is still terminating after CleanupTimeout, the finalizer is removed anyway,
// so a stuck namespace cannot block the PreviewEnv forever.
func (r *PreviewEnvReconciler) cleanup(ctx context.Context, pe *appsv1beta1.PreviewEnv) (ctrl.Result, error) {
	log := logf.FromContext(ctx)
	if !controllerutil.ContainsFinalizer(pe, appsv1beta1.FinalizerName) {
		return ctrl.Result{}, nil
	}

	ns := &corev1.Namespace{}
	err := r.Get(ctx, types.NamespacedName{Name: NamespaceName(pe)}, ns)
	switch {
	case apierrors.IsNotFound(err):
		return ctrl.Result{}, r.removeFinalizer(ctx, pe)
	case err != nil:
		return ctrl.Result{}, err
	case !isOwnedBy(ns, pe):
		// Not ours: never delete it.
		return ctrl.Result{}, r.removeFinalizer(ctx, pe)
	}

	if ns.DeletionTimestamp.IsZero() {
		if err := r.Delete(ctx, ns, client.PropagationPolicy("Background")); client.IgnoreNotFound(err) != nil {
			return ctrl.Result{}, err
		}
		log.Info("Deleted Namespace", "namespace", ns.Name)
		r.Recorder.Eventf(pe, nil, corev1.EventTypeNormal, "Deleted", "Cleanup",
			"Deleting namespace %s", ns.Name)
		return ctrl.Result{RequeueAfter: cleanupPollInterval}, nil
	}

	waited := r.clock().Since(pe.DeletionTimestamp.Time)
	if waited >= r.CleanupTimeout {
		log.Info("Namespace is still terminating; removing the finalizer anyway",
			"namespace", ns.Name, "waited", waited.String())
		r.Recorder.Eventf(pe, nil, corev1.EventTypeWarning, "CleanupTimeout", "Cleanup",
			"Namespace %s still terminating after %s; it is left to Kubernetes", ns.Name, r.CleanupTimeout)
		return ctrl.Result{}, r.removeFinalizer(ctx, pe)
	}
	return ctrl.Result{RequeueAfter: cleanupPollInterval}, nil
}

func (r *PreviewEnvReconciler) removeFinalizer(ctx context.Context, pe *appsv1beta1.PreviewEnv) error {
	controllerutil.RemoveFinalizer(pe, appsv1beta1.FinalizerName)
	if err := client.IgnoreNotFound(r.Update(ctx, pe)); err != nil {
		return fmt.Errorf("removing finalizer: %w", err)
	}
	return nil
}
