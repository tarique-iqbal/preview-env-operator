package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// ConversionDataAnnotation holds v1beta1 data that has no v1alpha1 field, such as
// port, expiration action and gatewayRef. The conversion webhook writes it when an
// object is read as v1alpha1 and restores it when the object is written back, so
// editing through v1alpha1 does not reset those fields. If the annotation is
// removed, those fields fall back to their v1beta1 defaults.
const ConversionDataAnnotation = "previewenv.portfolio.dev/conversion-data"

// Phase is a coarse, human-readable summary of a PreviewEnv's lifecycle.
// +kubebuilder:validation:Enum=Pending;Provisioning;Ready;Expired;Failed
type Phase string

// PreviewEnvSpec defines the desired state of PreviewEnv.
// +kubebuilder:validation:XValidation:rule="has(self.branch) || has(self.prNumber)",message="at least one of branch or prNumber must be set"
// +kubebuilder:validation:XValidation:rule="has(self.branch) == has(oldSelf.branch) && (!has(self.branch) || self.branch == oldSelf.branch)",message="branch is immutable"
// +kubebuilder:validation:XValidation:rule="has(self.prNumber) == has(oldSelf.prNumber) && (!has(self.prNumber) || self.prNumber == oldSelf.prNumber)",message="prNumber is immutable"
type PreviewEnvSpec struct {
	// branch is the git branch name, for example feature/login.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=200
	// +kubebuilder:validation:Pattern=`^[A-Za-z0-9._/-]+$`
	Branch string `json:"branch,omitempty"`

	// prNumber is the pull request number.
	// +optional
	// +kubebuilder:validation:Minimum=1
	PRNumber int32 `json:"prNumber,omitempty"`

	// image is the container image to run, for example ghcr.io/org/app:sha-abc123.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=512
	// +kubebuilder:validation:Pattern=`^\S+$`
	Image string `json:"image"`

	// replicas is the number of pods to run. 0 pauses the preview.
	// +optional
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=10
	Replicas *int32 `json:"replicas,omitempty"`

	// ttlSeconds is the lifetime in seconds, counted from creation.
	// Allowed range: 3600 (1 hour) to 2592000 (30 days). Defaults to 259200 (3 days).
	// +optional
	// +kubebuilder:default=259200
	// +kubebuilder:validation:XValidation:rule="self >= 3600 && self <= 2592000",message="ttlSeconds must be between 3600 (1h) and 2592000 (30d)"
	TTLSeconds int32 `json:"ttlSeconds,omitempty"`

	// ingressHost is the public hostname of the preview, for example pr-1234.preview.example.com.
	// Wildcards are not allowed.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:XValidation:rule="self.matches('^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\\\\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$')",message="host must be a lowercase DNS name without wildcards or a trailing dot"
	// +kubebuilder:validation:XValidation:rule="self.split('.').all(l, size(l) <= 63)",message="each host label must be at most 63 characters"
	IngressHost string `json:"ingressHost"`

	// envVars are plain, non-secret environment variables for the container.
	// Keys must be C identifiers.
	// +optional
	// +kubebuilder:validation:MaxProperties=64
	// +kubebuilder:validation:XValidation:rule="self.all(k, size(k) <= 128 && k.matches('^[A-Za-z_][A-Za-z0-9_]*$'))",message="envVars keys must be C identifiers of at most 128 characters"
	// +kubebuilder:validation:XValidation:rule="self.all(k, size(self[k]) <= 4096)",message="envVars values must be at most 4096 characters"
	EnvVars map[string]string `json:"envVars,omitempty"`

	// configMaps names ConfigMaps in the preview namespace whose keys are exposed
	// to the container as environment variables.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:MinLength=1
	// +kubebuilder:validation:items:MaxLength=253
	ConfigMaps []string `json:"configMaps,omitempty"`
}

// PreviewEnvStatus defines the observed state of PreviewEnv.
// It has the same fields as the v1beta1 status.
type PreviewEnvStatus struct {
	// phase is a high-level summary of the preview's lifecycle.
	// +optional
	Phase Phase `json:"phase,omitempty"`

	// url is the preview's public URL once routing is configured.
	// +optional
	// +kubebuilder:validation:MaxLength=2048
	URL string `json:"url,omitempty"`

	// namespace is the name of the namespace created for this preview.
	// +optional
	// +kubebuilder:validation:MaxLength=63
	Namespace string `json:"namespace,omitempty"`

	// expiresAt is when the TTL runs out (creation time + spec.ttlSeconds).
	// +optional
	ExpiresAt *metav1.Time `json:"expiresAt,omitempty"`

	// observedGeneration is the metadata.generation the status was computed for.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// conditions represent the current state of the PreviewEnv resource.
	// Condition types are Ready, RouteConfigured and QuotaApplied.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:deprecatedversion:warning="apps.portfolio.dev/v1alpha1 PreviewEnv is deprecated; use apps.portfolio.dev/v1beta1"
// +kubebuilder:resource:shortName=pe;preview
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="URL",type=string,JSONPath=`.status.url`
// +kubebuilder:printcolumn:name="Expires",type=date,JSONPath=`.status.expiresAt`
// +kubebuilder:printcolumn:name="Image",type=string,JSONPath=`.spec.image`,priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// PreviewEnv is the Schema for the previewenvs API
type PreviewEnv struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of PreviewEnv
	// +required
	Spec PreviewEnvSpec `json:"spec"`

	// status defines the observed state of PreviewEnv
	// +optional
	Status PreviewEnvStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// PreviewEnvList contains a list of PreviewEnv
type PreviewEnvList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []PreviewEnv `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &PreviewEnv{}, &PreviewEnvList{})
		return nil
	})
}
