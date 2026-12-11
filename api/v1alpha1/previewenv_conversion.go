package v1alpha1

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"sigs.k8s.io/controller-runtime/pkg/conversion"

	appsv1beta1 "github.com/tarique-iqbal/preview-env-operator/api/v1beta1"
)

// conversionData is the v1beta1 data that v1alpha1 has no field for. It is stored
// as JSON in the ConversionDataAnnotation of a v1alpha1 object.
type conversionData struct {
	Port       int32                         `json:"port,omitempty"`
	Action     appsv1beta1.ExpiryAction      `json:"action,omitempty"`
	GatewayRef *appsv1beta1.GatewayReference `json:"gatewayRef,omitempty"`
	// Env is the v1beta1 env list, stored only when its order differs from the
	// name-sorted order that envVars (a map) converts to.
	Env []appsv1beta1.EnvVar `json:"env,omitempty"`
}

func (d conversionData) isEmpty() bool {
	return d.Port == 0 && d.Action == "" && d.GatewayRef == nil && len(d.Env) == 0
}

// ConvertTo converts this PreviewEnv (v1alpha1) to the Hub version (v1beta1).
// Fields v1alpha1 can express always come from v1alpha1, so edits made through
// v1alpha1 win. Fields only v1beta1 has are restored from the conversion annotation.
func (src *PreviewEnv) ConvertTo(dstRaw conversion.Hub) error {
	dst, ok := dstRaw.(*appsv1beta1.PreviewEnv)
	if !ok {
		return fmt.Errorf("unexpected hub type %T", dstRaw)
	}

	src.ObjectMeta.DeepCopyInto(&dst.ObjectMeta)
	data, err := popConversionData(dst.Annotations)
	if err != nil {
		return fmt.Errorf("PreviewEnv %s/%s: %w", src.Namespace, src.Name, err)
	}
	if len(dst.Annotations) == 0 {
		dst.Annotations = nil
	}

	dst.Spec = appsv1beta1.PreviewEnvSpec{
		Source: appsv1beta1.Source{
			Branch:   src.Spec.Branch,
			PRNumber: src.Spec.PRNumber,
		},
		Image:    src.Spec.Image,
		Replicas: copyInt32Ptr(src.Spec.Replicas),
		Port:     data.Port,
		Expiration: appsv1beta1.Expiration{
			TTLSeconds: src.Spec.TTLSeconds,
			Action:     data.Action,
		},
		Routing: appsv1beta1.Routing{
			Host:       src.Spec.IngressHost,
			GatewayRef: data.GatewayRef,
		},
		Env:           envMapToList(src.Spec.EnvVars, data.Env),
		ConfigMapRefs: configMapsToRefs(src.Spec.ConfigMaps),
	}

	dst.Status = appsv1beta1.PreviewEnvStatus{
		Phase:              appsv1beta1.Phase(src.Status.Phase),
		URL:                src.Status.URL,
		Namespace:          src.Status.Namespace,
		ExpiresAt:          src.Status.ExpiresAt.DeepCopy(),
		ObservedGeneration: src.Status.ObservedGeneration,
		Conditions:         slices.Clone(src.Status.Conditions),
	}
	return nil
}

// ConvertFrom converts the Hub version (v1beta1) to this PreviewEnv (v1alpha1).
// Data v1alpha1 can't express is kept in the conversion annotation.
func (dst *PreviewEnv) ConvertFrom(srcRaw conversion.Hub) error {
	src, ok := srcRaw.(*appsv1beta1.PreviewEnv)
	if !ok {
		return fmt.Errorf("unexpected hub type %T", srcRaw)
	}

	src.ObjectMeta.DeepCopyInto(&dst.ObjectMeta)

	dst.Spec = PreviewEnvSpec{
		Branch:      src.Spec.Source.Branch,
		PRNumber:    src.Spec.Source.PRNumber,
		Image:       src.Spec.Image,
		Replicas:    copyInt32Ptr(src.Spec.Replicas),
		TTLSeconds:  src.Spec.Expiration.TTLSeconds,
		IngressHost: src.Spec.Routing.Host,
		EnvVars:     envListToMap(src.Spec.Env),
		ConfigMaps:  refsToConfigMaps(src.Spec.ConfigMapRefs),
	}

	dst.Status = PreviewEnvStatus{
		Phase:              Phase(src.Status.Phase),
		URL:                src.Status.URL,
		Namespace:          src.Status.Namespace,
		ExpiresAt:          src.Status.ExpiresAt.DeepCopy(),
		ObservedGeneration: src.Status.ObservedGeneration,
		Conditions:         slices.Clone(src.Status.Conditions),
	}

	data := conversionData{
		Port:       src.Spec.Port,
		Action:     src.Spec.Expiration.Action,
		GatewayRef: src.Spec.Routing.GatewayRef.DeepCopy(),
	}
	if !isSortedByName(src.Spec.Env) {
		data.Env = slices.Clone(src.Spec.Env)
	}
	return setConversionData(&dst.Annotations, data)
}

// popConversionData reads and removes the conversion annotation.
func popConversionData(annotations map[string]string) (conversionData, error) {
	var data conversionData
	raw, ok := annotations[ConversionDataAnnotation]
	if !ok {
		return data, nil
	}
	delete(annotations, ConversionDataAnnotation)
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		return data, fmt.Errorf("invalid %s annotation: %w", ConversionDataAnnotation, err)
	}
	return data, nil
}

// setConversionData writes data to the conversion annotation, or removes the
// annotation when there is nothing to keep.
func setConversionData(annotations *map[string]string, data conversionData) error {
	if data.isEmpty() {
		delete(*annotations, ConversionDataAnnotation)
		return nil
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("encoding %s annotation: %w", ConversionDataAnnotation, err)
	}
	if *annotations == nil {
		*annotations = map[string]string{}
	}
	(*annotations)[ConversionDataAnnotation] = string(raw)
	return nil
}

// envMapToList converts envVars to a list sorted by name. If stashed holds
// exactly the same name/value pairs, its original order is used instead, so an
// unchanged env list keeps its order. Any edit through v1alpha1 falls back to
// name order.
func envMapToList(env map[string]string, stashed []appsv1beta1.EnvVar) []appsv1beta1.EnvVar {
	if len(env) == 0 {
		return nil
	}
	if len(stashed) > 0 && maps.Equal(envListToMap(stashed), env) && len(stashed) == len(env) {
		return slices.Clone(stashed)
	}
	list := make([]appsv1beta1.EnvVar, 0, len(env))
	for _, name := range slices.Sorted(maps.Keys(env)) {
		list = append(list, appsv1beta1.EnvVar{Name: name, Value: env[name]})
	}
	return list
}

func envListToMap(env []appsv1beta1.EnvVar) map[string]string {
	if len(env) == 0 {
		return nil
	}
	m := make(map[string]string, len(env))
	for _, e := range env {
		m[e.Name] = e.Value
	}
	return m
}

func isSortedByName(env []appsv1beta1.EnvVar) bool {
	return slices.IsSortedFunc(env, func(a, b appsv1beta1.EnvVar) int {
		switch {
		case a.Name < b.Name:
			return -1
		case a.Name > b.Name:
			return 1
		}
		return 0
	})
}

func configMapsToRefs(names []string) []appsv1beta1.ConfigMapReference {
	if len(names) == 0 {
		return nil
	}
	refs := make([]appsv1beta1.ConfigMapReference, len(names))
	for i, name := range names {
		refs[i] = appsv1beta1.ConfigMapReference{Name: name}
	}
	return refs
}

func refsToConfigMaps(refs []appsv1beta1.ConfigMapReference) []string {
	if len(refs) == 0 {
		return nil
	}
	names := make([]string, len(refs))
	for i, ref := range refs {
		names[i] = ref.Name
	}
	return names
}

func copyInt32Ptr(p *int32) *int32 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}
