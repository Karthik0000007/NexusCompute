package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TenantQueueSpec is one tenant's quota. The tenant ID is the TenantQueue's
// name; its jobs live in the Namespace tenant-<name> (ADR-0007).
type TenantQueueSpec struct {
	// Quota caps the sum of requests of the tenant's admitted jobs. Keys are
	// cpu, memory and accelerator resource names. A missing key means no
	// limit on that resource.
	// +optional
	Quota corev1.ResourceList `json:"quota,omitempty"`
	// Weight is the tenant's relative share under DRF.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=100
	// +kubebuilder:default=1
	Weight int32 `json:"weight,omitempty"`
}

// TenantQueueStatus is reserved for usage reporting (M5). The core does not
// write it yet; the admission loop computes usage from AIJob status.
type TenantQueueStatus struct {
	// +optional
	Used corev1.ResourceList `json:"used,omitempty"`
	// +optional
	Pending int32 `json:"pending,omitempty"`
	// +optional
	Running int32 `json:"running,omitempty"`
}

// TenantQueue holds a tenant's quota and weight. It is cluster-scoped so a
// tenant cannot raise its own quota by editing objects in its Namespace.
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=tq
// +kubebuilder:printcolumn:name="Weight",type=integer,JSONPath=`.spec.weight`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
type TenantQueue struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec TenantQueueSpec `json:"spec"`
	// +optional
	Status TenantQueueStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// TenantQueueList is a list of TenantQueues.
type TenantQueueList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []TenantQueue `json:"items"`
}

func init() {
	SchemeBuilder.Register(&TenantQueue{}, &TenantQueueList{})
}
