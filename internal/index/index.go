// Package index defines the cache field indexes shared by the webhooks and the controller.
package index

import (
	"context"

	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
)

// PreviewEnvHost indexes PreviewEnvs by spec.routing.host, so previews that use a
// given host can be listed with client.MatchingFields{PreviewEnvHost: host}.
const PreviewEnvHost = "spec.routing.host"

// PreviewEnvHostValue extracts the indexed value. It is exported so tests can
// register the same index on a fake client.
func PreviewEnvHostValue(obj client.Object) []string {
	pe, ok := obj.(*appsv1beta1.PreviewEnv)
	if !ok || pe.Spec.Routing.Host == "" {
		return nil
	}
	return []string{pe.Spec.Routing.Host}
}

// Setup registers all indexes with the manager's cache. Call it once, before the
// manager starts.
func Setup(ctx context.Context, mgr ctrl.Manager) error {
	return mgr.GetFieldIndexer().IndexField(ctx, &appsv1beta1.PreviewEnv{}, PreviewEnvHost, PreviewEnvHostValue)
}
