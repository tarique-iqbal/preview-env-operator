package v1beta1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// FinalizerName is the finalizer the controller adds to a PreviewEnv before it
// creates any resource that is not garbage-collected through owner references.
const FinalizerName = "previewenv.portfolio.dev/cleanup"

// Phase is a coarse, human-readable summary of a PreviewEnv's lifecycle.
// +kubebuilder:validation:Enum=Pending;Provisioning;Ready;Expired;Failed
type Phase string

const (
	// PhasePending means the PreviewEnv was accepted but provisioning has not started.
	PhasePending Phase = "Pending"
	// PhaseProvisioning means child resources are being created or are not ready yet.
	PhaseProvisioning Phase = "Provisioning"
	// PhaseReady means the workload is available and the route is configured.
	PhaseReady Phase = "Ready"
	// PhaseExpired means the TTL ran out and the expiry action was applied.
	PhaseExpired Phase = "Expired"
	// PhaseFailed means provisioning failed and needs attention.
	PhaseFailed Phase = "Failed"
)

// ExpiryAction is what the controller does when a PreviewEnv's TTL runs out.
// +kubebuilder:validation:Enum=Delete;ScaleToZero
type ExpiryAction string

const (
	// ExpiryActionDelete deletes the PreviewEnv and, through cleanup, everything it created.
	ExpiryActionDelete ExpiryAction = "Delete"
	// ExpiryActionScaleToZero keeps all resources but scales the workload to zero replicas.
	ExpiryActionScaleToZero ExpiryAction = "ScaleToZero"
)

// Condition types reported in status.conditions.
const (
	// ConditionReady is True when the preview is fully usable.
	ConditionReady = "Ready"
	// ConditionRouteConfigured is True when the HTTPRoute is accepted for the host.
	ConditionRouteConfigured = "RouteConfigured"
	// ConditionQuotaApplied is True when the ResourceQuota for the preview namespace is in place.
	ConditionQuotaApplied = "QuotaApplied"
)

// PreviewEnvSpec defines the desired state of PreviewEnv.
type PreviewEnvSpec struct {
	// source identifies the pull request or branch this preview is built from.
	// It determines the preview's namespace name and cannot be changed after creation.
	// +required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="source is immutable"
	Source Source `json:"source"`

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

	// port is the container port the app listens on. The Service exposes the same port.
	// +optional
	// +kubebuilder:default=8080
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	Port int32 `json:"port,omitempty"`

	// expiration controls how long the preview lives and what happens when it expires.
	// +optional
	// +kubebuilder:default={}
	Expiration Expiration `json:"expiration,omitzero"`

	// routing configures how the preview is exposed through the Gateway API.
	// +required
	Routing Routing `json:"routing"`

	// env is a list of plain, non-secret environment variables for the container.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=64
	Env []EnvVar `json:"env,omitempty"`

	// configMapRefs names ConfigMaps in the preview namespace whose keys are
	// exposed to the container as environment variables.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=16
	ConfigMapRefs []ConfigMapReference `json:"configMapRefs,omitempty"`
}

// Source identifies the change a preview is built from. At least one field must be set.
// +kubebuilder:validation:XValidation:rule="has(self.branch) || has(self.prNumber)",message="at least one of branch or prNumber must be set"
type Source struct {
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
}

// Expiration controls the lifetime of a preview.
type Expiration struct {
	// ttlSeconds is the lifetime in seconds, counted from creation.
	// Allowed range: 3600 (1 hour) to 2592000 (30 days). Defaults to 259200 (3 days).
	// +optional
	// +kubebuilder:default=259200
	// +kubebuilder:validation:XValidation:rule="self >= 3600 && self <= 2592000",message="ttlSeconds must be between 3600 (1h) and 2592000 (30d)"
	TTLSeconds int32 `json:"ttlSeconds,omitempty"`

	// action is what happens when the TTL runs out: Delete removes the preview and
	// everything it created; ScaleToZero keeps the resources and stops the pods.
	// +optional
	// +kubebuilder:default=Delete
	Action ExpiryAction `json:"action,omitempty"`
}

// Routing configures public access to a preview.
type Routing struct {
	// host is the public hostname of the preview, for example pr-1234.preview.example.com.
	// Wildcards are not allowed.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:XValidation:rule="self.matches('^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\\\\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$')",message="host must be a lowercase DNS name without wildcards or a trailing dot"
	// +kubebuilder:validation:XValidation:rule="self.split('.').all(l, size(l) <= 63)",message="each host label must be at most 63 characters"
	Host string `json:"host"`

	// gatewayRef selects the Gateway the HTTPRoute attaches to. When omitted, the
	// operator's default Gateway is used.
	// +optional
	GatewayRef *GatewayReference `json:"gatewayRef,omitempty"`
}

// GatewayReference points to a Gateway API Gateway.
type GatewayReference struct {
	// name of the Gateway.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`

	// namespace of the Gateway. Defaults to the operator's configured Gateway namespace.
	// +optional
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Namespace string `json:"namespace,omitempty"`
}

// EnvVar is a plain environment variable. Values from Secrets are deliberately not supported.
type EnvVar struct {
	// name of the variable. Must be a C identifier.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=128
	// +kubebuilder:validation:Pattern=`^[A-Za-z_][A-Za-z0-9_]*$`
	Name string `json:"name"`

	// value of the variable.
	// +optional
	// +kubebuilder:validation:MaxLength=4096
	Value string `json:"value,omitempty"`
}

// ConfigMapReference names a ConfigMap.
type ConfigMapReference struct {
	// name of the ConfigMap.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	Name string `json:"name"`
}

// PreviewEnvStatus defines the observed state of PreviewEnv.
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

	// expiresAt is when the TTL runs out (creation time + spec.expiration.ttlSeconds).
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
// +kubebuilder:storageversion
// +kubebuilder:subresource:status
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
