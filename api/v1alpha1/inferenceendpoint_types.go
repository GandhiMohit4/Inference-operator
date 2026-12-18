package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// InferenceEndpointSpec defines the desired state of an inference endpoint.
type InferenceEndpointSpec struct {
	// Model is the Hugging Face model ID.
	// Example: facebook/opt-125m
	// +kubebuilder:validation:MinLength=1
	Model string `json:"model"`

	// Replicas is the number of inference server replicas.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:default=1
	Replicas int32 `json:"replicas,omitempty"`

	// Storage defines persistent storage for model files.
	Storage StorageSpec `json:"storage"`

	// GPU defines optional GPU requirements.
	GPU GPUSpec `json:"gpu,omitempty"`
}

type StorageSpec struct {
	// Size is a Kubernetes storage quantity, e.g. 10Gi.
	// +kubebuilder:validation:Pattern=`^[1-9][0-9]*(Mi|Gi|Ti)$`
	Size string `json:"size"`

	// StorageClassName is optional. If omitted, the cluster default is used.
	StorageClassName string `json:"storageClassName,omitempty"`
}

type GPUSpec struct {
	// Enabled indicates whether the inference server requires a GPU.
	Enabled bool `json:"enabled,omitempty"`

	// Count is the number of GPUs requested per inference pod.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=8
	Count int32 `json:"count,omitempty"`

	// MemoryUtilization is the fraction of GPU memory vLLM may use.
	// +kubebuilder:default="0.8"
	MemoryUtilization string `json:"memoryUtilization,omitempty"`
}

// InferenceEndpointStatus defines the observed state.
type InferenceEndpointStatus struct {
	// Phase is the high-level lifecycle phase.
	Phase string `json:"phase,omitempty"`

	// URL is the in-cluster address of the inference service.
	URL string `json:"url,omitempty"`

	// ObservedGeneration is the generation last processed by the controller.
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions provide detailed status information.
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=iep
type InferenceEndpoint struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   InferenceEndpointSpec   `json:"spec,omitempty"`
	Status InferenceEndpointStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
type InferenceEndpointList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []InferenceEndpoint `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(scheme *runtime.Scheme) error {
		scheme.AddKnownTypes(SchemeGroupVersion,
			&InferenceEndpoint{},
			&InferenceEndpointList{},
		)
		return nil
	})
}
