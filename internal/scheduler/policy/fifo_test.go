package policy

import (
	"testing"
	"time"

	"github.com/Karthik0000007/NexusCompute/internal/reasons"
	"github.com/Karthik0000007/NexusCompute/internal/scheduler/model"
)

const gpu model.ResourceName = "sim.karthik0000007.github.io/gpu"

// TestAdmitFIFOStrictBlocksHead shows head-of-line blocking and GPU
// fragmentation together. Two GPUs are free in total, but one on each node,
// so the 2-GPU job at the head cannot be placed. Strict FIFO then keeps the
// 1-GPU job behind it waiting, even though that job would fit.
func TestAdmitFIFOStrictBlocksHead(t *testing.T) {
	p, err := Lookup("fifo")
	if err != nil {
		t.Fatalf("Lookup(fifo): %v", err)
	}
	t0 := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	s := model.Snapshot{
		Now: t0.Add(time.Minute),
		Nodes: []model.Node{
			{Name: "node-a", Ready: true,
				Allocatable: model.ResourceList{model.CPU: 16000, model.Memory: 64 << 30, gpu: 4},
				Allocated:   model.ResourceList{model.CPU: 1000, model.Memory: 1 << 30, gpu: 3}},
			{Name: "node-b", Ready: true,
				Allocatable: model.ResourceList{model.CPU: 16000, model.Memory: 64 << 30, gpu: 2},
				Allocated:   model.ResourceList{model.CPU: 1000, model.Memory: 1 << 30, gpu: 1}},
		},
		Tenants: map[model.TenantID]model.Tenant{
			"research-a": {ID: "research-a", Quota: model.ResourceList{gpu: 8}},
		},
		Pending: []model.Job{
			{ID: "tenant-research-a/big", Tenant: "research-a", Class: model.Standard, Attempt: 1,
				Requests: model.ResourceList{model.CPU: 1000, model.Memory: 1 << 30, gpu: 2}, Accelerator: gpu,
				SubmittedAt: t0},
			{ID: "tenant-research-a/small", Tenant: "research-a", Class: model.Standard, Attempt: 1,
				Requests: model.ResourceList{model.CPU: 1000, model.Memory: 1 << 30, gpu: 1}, Accelerator: gpu,
				SubmittedAt: t0.Add(time.Second)},
		},
	}

	got := Admit(p, s)
	if len(got) != 2 {
		t.Fatalf("Admit returned %d decisions, want 2", len(got))
	}
	want := []struct {
		job      model.JobID
		admitted bool
		reason   reasons.Code
		pos      int32
	}{
		{"tenant-research-a/big", false, reasons.NoFittingNode, 1},
		{"tenant-research-a/small", false, reasons.WaitingBehindHead, 2},
	}
	for i, w := range want {
		d := got[i]
		if d.Job != w.job || d.Admitted != w.admitted || d.Reason != w.reason || d.QueuePosition != w.pos {
			t.Errorf("decision %d = {%s admitted=%v %s pos=%d}, want {%s admitted=%v %s pos=%d}",
				i, d.Job, d.Admitted, d.Reason, d.QueuePosition, w.job, w.admitted, w.reason, w.pos)
		}
	}
}
