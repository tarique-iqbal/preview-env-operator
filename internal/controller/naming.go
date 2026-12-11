package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
)

const (
	// FieldOwner is the server-side apply field manager of everything the controller writes.
	FieldOwner = "preview-env-operator"

	// LabelManagedBy marks every object the operator creates. The manager's cache only
	// holds child objects that carry it.
	LabelManagedBy = "app.kubernetes.io/managed-by"
	// ManagedByValue is the value of LabelManagedBy.
	ManagedByValue = "preview-env-operator"
	// LabelOwnerUID holds the metadata.uid of the owning PreviewEnv. A namespace whose
	// value does not match is never adopted, changed or deleted.
	LabelOwnerUID = "previewenv.portfolio.dev/owner-uid"
	// AnnotationOwner holds "<namespace>/<name>" of the owning PreviewEnv. It is an
	// annotation because a PreviewEnv name can be longer than a label value allows.
	AnnotationOwner = "previewenv.portfolio.dev/owner"
	// LabelPreview marks preview namespaces, so a Gateway listener can select them.
	LabelPreview = "previewenv.portfolio.dev/preview"

	// Names of the children inside the preview namespace.
	appName           = "app"
	quotaName         = "preview-quota"
	networkPolicyName = "preview-isolation"
	containerName     = "app"
	portName          = "http"

	namespacePrefix = "preview-"
	maxNameLength   = 63
	hashLength      = 8
)

// selectorLabels select the preview's pods. The namespace holds a single app, so they are fixed.
var selectorLabels = map[string]string{"app.kubernetes.io/name": "preview-app"}

// NamespaceName returns the deterministic name of a PreviewEnv's namespace:
// "preview-<namespace>-<name>". Dots are replaced, because a namespace name is a DNS
// label. When anything was replaced or the result is too long, it is shortened and
// gets a hash suffix of "<namespace>/<name>", so different PreviewEnvs never share a name.
func NamespaceName(pe *appsv1beta1.PreviewEnv) string {
	raw := namespacePrefix + pe.Namespace + "-" + pe.Name
	name := strings.ReplaceAll(raw, ".", "-")
	if name == raw && len(name) <= maxNameLength {
		return name
	}
	sum := sha256.Sum256([]byte(pe.Namespace + "/" + pe.Name))
	suffix := hex.EncodeToString(sum[:])[:hashLength]
	limit := maxNameLength - hashLength - 1
	if len(name) > limit {
		name = name[:limit]
	}
	return strings.TrimRight(name, "-") + "-" + suffix
}

// ownerLabels are set on the namespace and on every child.
func ownerLabels(pe *appsv1beta1.PreviewEnv) map[string]string {
	return map[string]string{
		LabelManagedBy: ManagedByValue,
		LabelOwnerUID:  string(pe.UID),
	}
}

// ownerAnnotations are set on the namespace and on every child.
func ownerAnnotations(pe *appsv1beta1.PreviewEnv) map[string]string {
	return map[string]string{AnnotationOwner: pe.Namespace + "/" + pe.Name}
}

// isOwnedBy reports whether obj was created for pe.
func isOwnedBy(obj client.Object, pe *appsv1beta1.PreviewEnv) bool {
	return obj.GetLabels()[LabelManagedBy] == ManagedByValue &&
		obj.GetLabels()[LabelOwnerUID] == string(pe.UID)
}

// ownerRequest maps a child object back to its PreviewEnv. It replaces owner
// references, which cannot point across namespaces.
func ownerRequest(_ context.Context, obj client.Object) []ctrl.Request {
	if obj.GetLabels()[LabelManagedBy] != ManagedByValue {
		return nil
	}
	ns, name, ok := strings.Cut(obj.GetAnnotations()[AnnotationOwner], "/")
	if !ok || ns == "" || name == "" {
		return nil
	}
	return []ctrl.Request{{NamespacedName: types.NamespacedName{Namespace: ns, Name: name}}}
}
