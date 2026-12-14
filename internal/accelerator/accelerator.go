// Package accelerator describes accelerators as Kubernetes extended
// resources. Kubernetes (a device plugin and the kubelet) does the real
// device allocation; this package only names the resource, reads per-node
// capacity and says what to add to a Pod. It does not allocate anything.
//
// Only the Simulated implementation exists: a counter that dev-up patches
// onto the kind workers, with no device behind it.
package accelerator

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

// SimulatedGPU is the extended resource that dev-up patches onto the kind
// workers (4 on nexus-worker, 2 on nexus-worker2). The domain is the
// project owner's, never a vendor's.
const SimulatedGPU = "sim.karthik0000007.github.io/gpu"

// Accelerator describes one kind of accelerator.
type Accelerator interface {
	// Kind is the value of spec.resources.accelerator.kind, e.g. "simulated".
	Kind() string
	// ResourceName is the extended resource that counts the devices.
	ResourceName() corev1.ResourceName
	// Capacity is how many devices the node offers to Pods.
	Capacity(n *corev1.Node) int64
	// PodPatch says what to add to a child Pod that needs count devices.
	PodPatch(count int32) PodPatch
}

// PodPatch is what an accelerator adds to a Pod spec.
type PodPatch struct {
	// Limits go on the workload container. For extended resources,
	// Kubernetes sets the request equal to the limit.
	Limits       corev1.ResourceList
	Tolerations  []corev1.Toleration
	NodeSelector map[string]string
	Env          []corev1.EnvVar
}

// Registry finds accelerators by kind or by resource name.
type Registry interface {
	ByKind(kind string) (Accelerator, bool)
	ByResource(r corev1.ResourceName) (Accelerator, bool)
}

// Simulated is the simulated GPU.
type Simulated struct{}

var _ Accelerator = Simulated{}

func (Simulated) Kind() string                      { return "simulated" }
func (Simulated) ResourceName() corev1.ResourceName { return SimulatedGPU }

func (Simulated) Capacity(n *corev1.Node) int64 {
	q, ok := n.Status.Allocatable[SimulatedGPU]
	if !ok {
		return 0
	}
	return q.Value()
}

func (Simulated) PodPatch(count int32) PodPatch {
	return PodPatch{
		Limits: corev1.ResourceList{SimulatedGPU: *resource.NewQuantity(int64(count), resource.DecimalSI)},
		// Tells the workload how many devices it was given. Real GPUs
		// would be visible through the device plugin instead.
		Env: []corev1.EnvVar{{Name: "NEXUS_SIMULATED_GPUS", Value: itoa(count)}},
	}
}

func itoa(n int32) string { return resource.NewQuantity(int64(n), resource.DecimalSI).String() }

// StaticRegistry is a Registry over a fixed list.
type StaticRegistry []Accelerator

// Default is the registry the manager and nexusctl use.
func Default() StaticRegistry { return StaticRegistry{Simulated{}} }

func (r StaticRegistry) ByKind(kind string) (Accelerator, bool) {
	for _, a := range r {
		if a.Kind() == kind {
			return a, true
		}
	}
	return nil, false
}

func (r StaticRegistry) ByResource(name corev1.ResourceName) (Accelerator, bool) {
	for _, a := range r {
		if a.ResourceName() == name {
			return a, true
		}
	}
	return nil, false
}
