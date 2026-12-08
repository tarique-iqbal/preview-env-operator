package v1alpha1

import (
	"log"

	"sigs.k8s.io/controller-runtime/pkg/conversion"

	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
)

// ConvertTo converts this PreviewEnv (v1alpha1) to the Hub version (v1beta1).
func (src *PreviewEnv) ConvertTo(dstRaw conversion.Hub) error {
	dst := dstRaw.(*appsv1beta1.PreviewEnv)
	log.Printf("ConvertTo: Converting PreviewEnv from Spoke version v1alpha1 to Hub version v1beta1;"+
		"source: %s/%s, target: %s/%s", src.Namespace, src.Name, dst.Namespace, dst.Name)

	// TODO(user): Implement conversion logic from v1alpha1 to v1beta1
	// Example: Copying Spec fields
	// dst.Spec.Size = src.Spec.Replicas

	// Copy ObjectMeta to preserve name, namespace, labels, etc.
	dst.ObjectMeta = src.ObjectMeta

	return nil
}

// ConvertFrom converts the Hub version (v1beta1) to this PreviewEnv (v1alpha1).
func (dst *PreviewEnv) ConvertFrom(srcRaw conversion.Hub) error {
	src := srcRaw.(*appsv1beta1.PreviewEnv)
	log.Printf("ConvertFrom: Converting PreviewEnv from Hub version v1beta1 to Spoke version v1alpha1;"+
		"source: %s/%s, target: %s/%s", src.Namespace, src.Name, dst.Namespace, dst.Name)

	// TODO(user): Implement conversion logic from v1beta1 to v1alpha1
	// Example: Copying Spec fields
	// dst.Spec.Replicas = src.Spec.Size

	// Copy ObjectMeta to preserve name, namespace, labels, etc.
	dst.ObjectMeta = src.ObjectMeta

	return nil
}
