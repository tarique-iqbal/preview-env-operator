package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/clock"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	gatewayv1 "sigs.k8s.io/gateway-api/apis/v1"

	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
	"github.com/tarique-iqbal/preview-env-operator/internal/metrics"
)

const (
	// DefaultCleanupTimeout is how long cleanup waits for the preview namespace to
	// disappear before it removes the finalizer anyway.
	DefaultCleanupTimeout = 10 * time.Minute

	cleanupPollInterval = 5 * time.Second
	// DefaultExpiredRetention is how long an Expired (ScaleToZero) preview is kept before
	// it is deleted, unless --expired-retention says otherwise.
	DefaultExpiredRetention = 7 * 24 * time.Hour

	// conflictRetryInterval is how often a PreviewEnv with a namespace conflict looks
	// again. A foreign namespace is not in the cache, so its removal triggers no event.
	conflictRetryInterval = time.Minute
)

// PreviewEnvReconciler reconciles a PreviewEnv object
type PreviewEnvReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder events.EventRecorder
	// Clock is the source of the current time. Nil means the real clock; tests pass a fake one.
	Clock clock.PassiveClock
	// CleanupTimeout bounds how long deletion waits for the preview namespace.
	CleanupTimeout time.Duration
	// CacheReader lists PreviewEnvs by host and for the preview caps. It must be backed by
	// a cache that has the internal/index field index, such as the manager's cache.
	CacheReader client.Reader
	// MaxPreviews caps active previews in the cluster; 0 means no limit.
	MaxPreviews int
	// MaxPreviewsPerNamespace caps active previews per PreviewEnv namespace; 0 means no limit.
	MaxPreviewsPerNamespace int
	// ExpiredRetention is how long an Expired (ScaleToZero) preview is kept before it is
	// deleted; 0 keeps it forever.
	ExpiredRetention time.Duration
	// AllowedIngressNamespaces may reach previews in addition to the Gateway's namespace.
	AllowedIngressNamespaces []string
}

// +kubebuilder:rbac:groups=apps.portfolio.dev,resources=previewenvs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=apps.portfolio.dev,resources=previewenvs/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=apps.portfolio.dev,resources=previewenvs/finalizers,verbs=update
// +kubebuilder:rbac:groups=core,resources=namespaces;services;resourcequotas,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=gateway.networking.k8s.io,resources=httproutes,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=networking.k8s.io,resources=networkpolicies,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=events.k8s.io,resources=events,verbs=create;patch

// Reconcile moves the cluster towards the state a PreviewEnv asks for: a preview
// namespace holding a quota, a network policy, the app's Deployment, its Service and an
// HTTPRoute on the shared Gateway.
// It also expires the preview when its TTL runs out and cleans up on deletion.
func (r *PreviewEnvReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)

	pe := &appsv1beta1.PreviewEnv{}
	if err := r.Get(ctx, req.NamespacedName, pe); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if !pe.DeletionTimestamp.IsZero() {
		return r.cleanup(ctx, pe)
	}

	// The finalizer goes on before anything is created, so nothing can be left behind.
	if controllerutil.AddFinalizer(pe, appsv1beta1.FinalizerName) {
		if err := r.Update(ctx, pe); err != nil {
			return ctrl.Result{}, err
		}
	}

	ttl := time.Duration(pe.Spec.Expiration.TTLSeconds) * time.Second
	expiresAt := metav1.NewTime(pe.CreationTimestamp.Add(ttl))
	remaining := expiresAt.Sub(r.clock().Now())
	expired := remaining <= 0
	if expired && pe.Spec.Expiration.Action != appsv1beta1.ExpiryActionScaleToZero {
		log.Info("Deleting expired PreviewEnv", "expiresAt", expiresAt.Time)
		r.Recorder.Eventf(pe, nil, corev1.EventTypeNormal, "Expired", "Delete",
			"TTL ran out at %s; deleting the preview", expiresAt.UTC().Format(time.RFC3339))
		if err := r.Delete(ctx, pe); err != nil {
			return ctrl.Result{}, client.IgnoreNotFound(err)
		}
		metrics.Expirations.WithLabelValues(string(appsv1beta1.ExpiryActionDelete)).Inc()
		return ctrl.Result{}, nil
	}

	obs := observation{expired: expired}
	var deleteAt time.Time
	if expired && r.ExpiredRetention > 0 {
		deleteAt = expiresAt.Add(r.ExpiredRetention)
		if !r.clock().Now().Before(deleteAt) {
			log.Info("Deleting PreviewEnv after its retention period", "deleteAt", deleteAt)
			r.Recorder.Eventf(pe, nil, corev1.EventTypeNormal, "RetentionEnded", "Delete",
				"Expired preview kept for %s; deleting it", r.ExpiredRetention)
			if err := r.Delete(ctx, pe); err != nil {
				return ctrl.Result{}, client.IgnoreNotFound(err)
			}
			metrics.Expirations.WithLabelValues("RetentionEnded").Inc()
			return ctrl.Result{}, nil
		}
		obs.deleteAt = &deleteAt
	}

	// A preview over the cap creates nothing until a slot frees up.
	limit, err := r.checkLimits(ctx, pe)
	if err != nil {
		return ctrl.Result{}, err
	}
	if limit != "" {
		obs.limitReached = limit
		if err := r.updateStatus(ctx, pe, obs, expiresAt); err != nil {
			return ctrl.Result{}, err
		}
		if expired {
			return ctrl.Result{RequeueAfter: limitRetryInterval}, nil
		}
		return ctrl.Result{RequeueAfter: min(limitRetryInterval, remaining)}, nil
	}

	conflict, terminating, err := r.ensureNamespace(ctx, pe)
	switch {
	case err != nil:
		return ctrl.Result{}, err
	case terminating:
		// The namespace was deleted from outside. Recreate it once it is gone.
		return ctrl.Result{RequeueAfter: cleanupPollInterval}, nil
	case conflict != "":
		obs.namespaceConflict = conflict
		if err := r.updateStatus(ctx, pe, obs, expiresAt); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{RequeueAfter: min(conflictRetryInterval, remaining)}, nil
	}

	if err := r.applyChildren(ctx, pe, &obs); err != nil {
		return ctrl.Result{}, err
	}
	if obs.route, err = r.reconcileRoute(ctx, pe); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.updateStatus(ctx, pe, obs, expiresAt); err != nil {
		return ctrl.Result{}, err
	}

	if expired {
		// Expired with ScaleToZero: wake up when the retention period ends, or never.
		if deleteAt.IsZero() {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{RequeueAfter: deleteAt.Sub(r.clock().Now())}, nil
	}
	return ctrl.Result{RequeueAfter: remaining}, nil
}

// ensureNamespace creates the preview namespace, or re-applies it when it is ours.
// It returns a conflict message when the namespace exists but belongs to someone else.
func (r *PreviewEnvReconciler) ensureNamespace(ctx context.Context, pe *appsv1beta1.PreviewEnv) (
	conflict string, terminating bool, err error) {
	name := NamespaceName(pe)
	conflictMsg := fmt.Sprintf("namespace %s already exists and is not managed by this PreviewEnv", name)

	ns := &corev1.Namespace{}
	err = r.Get(ctx, types.NamespacedName{Name: name}, ns)
	switch {
	case apierrors.IsNotFound(err):
		// The cache only holds managed namespaces, so "not found" may still be a foreign
		// one. Create, unlike apply, fails instead of adopting it.
		ns = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Labels:      desiredNamespace(pe).Labels,
			Annotations: ownerAnnotations(pe),
		}}
		if err := r.Create(ctx, ns, client.FieldOwner(FieldOwner)); err != nil {
			if apierrors.IsAlreadyExists(err) {
				return conflictMsg, false, nil
			}
			return "", false, err
		}
		logf.FromContext(ctx).Info("Created Namespace", "namespace", name)
		r.Recorder.Eventf(pe, nil, corev1.EventTypeNormal, "Provisioned", "Create",
			"Created namespace %s", name)
		return "", false, nil
	case err != nil:
		return "", false, err
	case !isOwnedBy(ns, pe):
		return conflictMsg, false, nil
	case !ns.DeletionTimestamp.IsZero():
		return "", true, nil
	}
	return "", false, r.apply(ctx, desiredNamespace(pe))
}

// applyChildren server-side applies every child and records what the Deployment reports.
func (r *PreviewEnvReconciler) applyChildren(ctx context.Context, pe *appsv1beta1.PreviewEnv, obs *observation) error {
	replicas := ptr.Deref(pe.Spec.Replicas, 1)
	if obs.expired {
		replicas = 0
	}
	dep := desiredDeployment(pe, replicas)
	for _, obj := range []runtime.ApplyConfiguration{
		desiredResourceQuota(pe),
		desiredNetworkPolicy(pe, r.AllowedIngressNamespaces),
		dep,
		desiredService(pe),
	} {
		if err := r.apply(ctx, obj); err != nil {
			return err
		}
	}

	// Apply writes the server's answer back into dep, so its status is fresh.
	obs.desiredReplicas = replicas
	obs.availableReplicas = ptr.Deref(dep.Status.AvailableReplicas, 0)
	obs.deploymentCurrent = dep.Status.ObservedGeneration != nil &&
		*dep.Status.ObservedGeneration >= ptr.Deref(dep.Generation, 0)
	return nil
}

func (r *PreviewEnvReconciler) apply(ctx context.Context, obj runtime.ApplyConfiguration) error {
	return r.Apply(ctx, obj, client.FieldOwner(FieldOwner), client.ForceOwnership)
}

// updateStatus writes the status only when it changed, and emits an Event when the phase changes.
func (r *PreviewEnvReconciler) updateStatus(ctx context.Context, pe *appsv1beta1.PreviewEnv, obs observation,
	expiresAt metav1.Time) error {
	status := computeStatus(pe, obs, expiresAt)
	if equality.Semantic.DeepEqual(pe.Status, status) {
		return nil
	}
	oldPhase := pe.Status.Phase
	pe.Status = status
	if err := r.Status().Update(ctx, pe); err != nil {
		return err
	}
	if status.Phase == oldPhase {
		return nil
	}

	logf.FromContext(ctx).Info("Changed PreviewEnv phase", "from", oldPhase, "to", status.Phase)
	switch status.Phase {
	case appsv1beta1.PhaseReady:
		r.Recorder.Eventf(pe, nil, corev1.EventTypeNormal, "Ready", "Reconcile", "Preview is ready")
		metrics.ObserveFirstReady(pe.UID, pe.CreationTimestamp.Time, r.clock().Now())
	case appsv1beta1.PhaseExpired:
		r.Recorder.Eventf(pe, nil, corev1.EventTypeNormal, "ScaledToZero", "Expire",
			"TTL ran out; scaled the preview to zero")
		metrics.Expirations.WithLabelValues(string(appsv1beta1.ExpiryActionScaleToZero)).Inc()
	case appsv1beta1.PhasePending:
		ready := meta.FindStatusCondition(status.Conditions, appsv1beta1.ConditionReady)
		if ready.Reason == ReasonLimitReached {
			r.Recorder.Eventf(pe, nil, corev1.EventTypeNormal, ReasonLimitReached, "Reconcile", "%s", ready.Message)
		}
	case appsv1beta1.PhaseFailed:
		ready := meta.FindStatusCondition(status.Conditions, appsv1beta1.ConditionReady)
		r.Recorder.Eventf(pe, nil, corev1.EventTypeWarning, ready.Reason, "Reconcile", "%s", ready.Message)
		if ready.Reason == ReasonNamespaceConflict || ready.Reason == ReasonHostConflict {
			metrics.Conflicts.WithLabelValues(ready.Reason).Inc()
		}
	}
	return nil
}

// reconcileRoute applies the HTTPRoute, unless the preview has no Gateway or another
// PreviewEnv holds its host. In those cases an existing route is removed.
func (r *PreviewEnvReconciler) reconcileRoute(ctx context.Context, pe *appsv1beta1.PreviewEnv) (routeState, error) {
	gw := pe.Spec.Routing.GatewayRef
	if gw == nil {
		return routeState{status: metav1.ConditionFalse, reason: ReasonNoGateway, failed: true,
			message: "spec.routing.gatewayRef is not set and the operator has no default Gateway"}, r.deleteRoute(ctx, pe)
	}

	conflict, err := hostConflict(ctx, r.cacheReader(), pe)
	if err != nil {
		return routeState{}, err
	}
	if conflict != "" {
		return routeState{status: metav1.ConditionFalse, reason: ReasonHostConflict, message: conflict, failed: true},
			r.deleteRoute(ctx, pe)
	}

	desired := desiredHTTPRoute(pe)
	if err := r.apply(ctx, desired); err != nil {
		return routeState{}, err
	}
	// Apply wrote the server's answer into desired. Read its status as the typed object.
	raw, err := json.Marshal(desired)
	if err != nil {
		return routeState{}, err
	}
	route := &gatewayv1.HTTPRoute{}
	if err := json.Unmarshal(raw, route); err != nil {
		return routeState{}, err
	}
	return routeStateFrom(route, gw), nil
}

func (r *PreviewEnvReconciler) deleteRoute(ctx context.Context, pe *appsv1beta1.PreviewEnv) error {
	route := &gatewayv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Namespace: NamespaceName(pe), Name: appName}}
	if err := r.Delete(ctx, route); err != nil {
		return client.IgnoreNotFound(err)
	}
	logf.FromContext(ctx).Info("Deleted HTTPRoute", "namespace", route.Namespace)
	return nil
}

func (r *PreviewEnvReconciler) cacheReader() client.Reader {
	if r.CacheReader == nil {
		return r.Client
	}
	return r.CacheReader
}

func (r *PreviewEnvReconciler) clock() clock.PassiveClock {
	if r.Clock == nil {
		return clock.RealClock{}
	}
	return r.Clock
}

// SetupWithManager sets up the controller with the Manager. Children live in another
// namespace than their PreviewEnv, so owner references cannot link them. They are
// watched instead, and mapped back to the PreviewEnv through their owner annotation.
func (r *PreviewEnvReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.CleanupTimeout == 0 {
		r.CleanupTimeout = DefaultCleanupTimeout
	}
	toOwner := handler.EnqueueRequestsFromMapFunc(ownerRequest)
	return ctrl.NewControllerManagedBy(mgr).
		For(&appsv1beta1.PreviewEnv{}, builder.WithPredicates(previewEnvChanged)).
		Watches(&corev1.Namespace{}, toOwner, builder.WithPredicates(namespaceChanged)).
		Watches(&appsv1.Deployment{}, toOwner, builder.WithPredicates(deploymentChanged)).
		Watches(&corev1.Service{}, toOwner, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&corev1.ResourceQuota{}, toOwner, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&networkingv1.NetworkPolicy{}, toOwner, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&gatewayv1.HTTPRoute{}, toOwner, builder.WithPredicates(routeChanged)).
		Watches(&appsv1beta1.PreviewEnv{}, hostPeers(r.cacheReader())).
		Watches(&appsv1beta1.PreviewEnv{}, limitWaiters(r.cacheReader())).
		Named("previewenv").
		Complete(r)
}

// CacheByObject limits the manager's cache to objects the operator manages, so it does
// not hold every Namespace, Deployment and Service in the cluster.
func CacheByObject() map[client.Object]cache.ByObject {
	managed := cache.ByObject{Label: labels.SelectorFromSet(labels.Set{LabelManagedBy: ManagedByValue})}
	return map[client.Object]cache.ByObject{
		&corev1.Namespace{}:           managed,
		&appsv1.Deployment{}:          managed,
		&corev1.Service{}:             managed,
		&corev1.ResourceQuota{}:       managed,
		&networkingv1.NetworkPolicy{}: managed,
		&gatewayv1.HTTPRoute{}:        managed,
	}
}
