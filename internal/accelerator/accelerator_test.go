package accelerator

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

func TestSimulated(t *testing.T) {
	reg := Default()
	a, ok := reg.ByKind("simulated")
	if !ok {
		t.Fatal("simulated not registered")
	}
	if _, ok := reg.ByResource(SimulatedGPU); !ok {
		t.Fatal("simulated not found by resource")
	}
	if _, ok := reg.ByKind("nvidia"); ok {
		t.Fatal("only the simulated accelerator exists")
	}

	n := &corev1.Node{}
	if got := a.Capacity(n); got != 0 {
		t.Fatalf("capacity without resource = %d, want 0", got)
	}
	n.Status.Allocatable = corev1.ResourceList{SimulatedGPU: resource.MustParse("4")}
	if got := a.Capacity(n); got != 4 {
		t.Fatalf("capacity = %d, want 4", got)
	}

	p := a.PodPatch(2)
	q := p.Limits[SimulatedGPU]
	if q.Value() != 2 {
		t.Fatalf("limit = %v, want 2", q.String())
	}
	if len(p.Env) != 1 || p.Env[0].Value != "2" {
		t.Fatalf("env = %+v", p.Env)
	}
}
