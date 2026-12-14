package policy

import (
	"testing"
	"time"

	"github.com/Karthik0000007/NexusCompute/internal/reasons"
	"github.com/Karthik0000007/NexusCompute/internal/scheduler/model"
)

var t0 = time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)

// node builds a Ready node: cpu in cores, memory in GiB, gpus in devices,
// and the same three as already-allocated amounts.
func node(name string, cpu, memGiB, gpus, aCPU, aMemGiB, aGPU int64) model.Node {
	n := model.Node{Name: name, Ready: true,
		Allocatable: model.ResourceList{model.CPU: cpu * 1000, model.Memory: memGiB << 30},
		Allocated:   model.ResourceList{model.CPU: aCPU * 1000, model.Memory: aMemGiB << 30},
	}
	if gpus > 0 {
		n.Allocatable[gpu] = gpus
		n.Allocated[gpu] = aGPU
	}
	return n
}

// job builds a pending standard-class job submitted `ago` before Now.
func job(id, tenant string, cpu, memGiB, gpus int64, submitted time.Time) model.Job {
	j := model.Job{ID: model.JobID(id), Tenant: model.TenantID(tenant), Class: model.Standard, Attempt: 1,
		Requests:    model.ResourceList{model.CPU: cpu * 1000, model.Memory: memGiB << 30},
		SubmittedAt: submitted}
	if gpus > 0 {
		j.Requests[gpu] = gpus
		j.Accelerator = gpu
	}
	return j
}

func ids(js []model.Job) []model.JobID {
	out := make([]model.JobID, len(js))
	for i, j := range js {
		out[i] = j.ID
	}
	return out
}

func equalIDs(a, b []model.JobID) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func mustLookup(t *testing.T, name string) Policy {
	t.Helper()
	p, err := Lookup(name)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestOrderers(t *testing.T) {
	now := t0.Add(3 * time.Hour)
	tests := []struct {
		name    string
		orderer Orderer
		snap    model.Snapshot
		want    []model.JobID
	}{
		{
			name:    "fifo by submit time then id",
			orderer: FIFO{},
			snap: model.Snapshot{Now: now, Pending: []model.Job{
				job("b", "x", 1, 1, 0, t0.Add(time.Minute)),
				job("c", "x", 1, 1, 0, t0),
				job("a", "x", 1, 1, 0, t0.Add(time.Minute)),
			}},
			want: []model.JobID{"c", "a", "b"},
		},
		{
			name:    "priority-aging: standard before best-effort, higher priority first",
			orderer: PriorityAging{},
			snap: func() model.Snapshot {
				lo := job("std-lo", "x", 1, 1, 0, now)
				lo.Priority = 10
				hi := job("std-hi", "x", 1, 1, 0, now)
				hi.Priority = 90
				be := job("be", "x", 1, 1, 0, now)
				be.Class, be.Priority = model.BestEffort, 100
				return model.Snapshot{Now: now, Pending: []model.Job{be, lo, hi}}
			}(),
			want: []model.JobID{"std-hi", "std-lo", "be"},
		},
		{
			name:    "priority-aging: best-effort that waited 100 min catches up with a fresh standard job",
			orderer: PriorityAging{},
			snap: func() model.Snapshot {
				fresh := job("std-fresh", "x", 1, 1, 0, now)
				old := job("be-old", "x", 1, 1, 0, now.Add(-100*time.Minute))
				old.Class = model.BestEffort
				young := job("be-young", "x", 1, 1, 0, now.Add(-99*time.Minute))
				young.Class = model.BestEffort
				return model.Snapshot{Now: now, Pending: []model.Job{fresh, young, old}}
			}(),
			// be-old ties std-fresh at 100 and is older; be-young is at 99.
			want: []model.JobID{"be-old", "std-fresh", "be-young"},
		},
		{
			name:    "drf: tenant with the smaller dominant share goes first, then progressive filling",
			orderer: DRF{},
			snap: model.Snapshot{
				Now:   now,
				Nodes: []model.Node{node("n", 10, 100, 4, 0, 0, 0)},
				Tenants: map[model.TenantID]model.Tenant{
					// a already holds 2 of 4 GPUs (share .5); b holds 1 core of 10 (share .1).
					"a": {ID: "a", Used: model.ResourceList{gpu: 2}},
					"b": {ID: "b", Used: model.ResourceList{model.CPU: 1000}},
				},
				Pending: []model.Job{
					job("a1", "a", 1, 1, 1, t0),
					job("b1", "b", 5, 1, 0, t0.Add(time.Minute)), // b -> .6 after this
					job("b2", "b", 1, 1, 0, t0.Add(2*time.Minute)),
				},
			},
			want: []model.JobID{"b1", "a1", "b2"},
		},
		{
			name:    "drf: weight halves the share",
			orderer: DRF{},
			snap: model.Snapshot{
				Now:   now,
				Nodes: []model.Node{node("n", 10, 100, 4, 0, 0, 0)},
				Tenants: map[model.TenantID]model.Tenant{
					"a": {ID: "a", Weight: 2, Used: model.ResourceList{gpu: 2}}, // .5/2 = .25
					"b": {ID: "b", Weight: 1, Used: model.ResourceList{gpu: 1}}, // .25, tie -> lower ID
				},
				Pending: []model.Job{job("b1", "b", 1, 1, 0, t0), job("a1", "a", 1, 1, 0, t0)},
			},
			want: []model.JobID{"a1", "b1"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ids(tc.orderer.Order(&tc.snap))
			if !equalIDs(got, tc.want) {
				t.Errorf("order = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPlacers(t *testing.T) {
	s := &model.Snapshot{Now: t0}
	tests := []struct {
		name   string
		placer Placer
		j      model.Job
		nodes  []model.Node
		want   string
	}{
		{"first-fit takes the first name", FirstFit{}, job("j", "x", 1, 1, 1, t0),
			[]model.Node{node("a", 16, 64, 4, 0, 0, 0), node("b", 16, 64, 2, 0, 0, 1)}, "a"},
		{"best-fit packs onto the fuller node", BestFit{}, job("j", "x", 1, 1, 1, t0),
			[]model.Node{node("a", 16, 64, 4, 0, 0, 0), node("b", 16, 64, 2, 0, 0, 1)}, "b"},
		{"gpu-match prefers an exact free-GPU match", GPUCountMatch{}, job("j", "x", 1, 1, 2, t0),
			// a: 3 free (best-fit would pick a: tighter on cpu/mem); b: exactly 2 free.
			[]model.Node{node("a", 16, 64, 4, 15, 60, 1), node("b", 32, 128, 4, 0, 0, 2)}, "b"},
		{"gpu-match falls back to the smallest free count that fits", GPUCountMatch{}, job("j", "x", 1, 1, 1, t0),
			[]model.Node{node("a", 16, 64, 4, 0, 0, 0), node("b", 16, 64, 4, 0, 0, 1)}, "b"},
		{"gpu-match keeps GPU nodes free for CPU jobs", GPUCountMatch{}, job("j", "x", 1, 1, 0, t0),
			[]model.Node{node("a-gpu", 16, 64, 4, 15, 60, 0), node("z-cpu", 32, 128, 0, 0, 0, 0)}, "z-cpu"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := tc.placer.Place(s, tc.j, tc.nodes)
			if !ok || got != tc.want {
				t.Errorf("Place = %q, %v; want %q", got, ok, tc.want)
			}
		})
	}
}

func TestAdmitReasons(t *testing.T) {
	tests := []struct {
		name    string
		policy  string
		snap    model.Snapshot
		want    []reasons.Code
		details []reasons.Details // checked where non-zero
	}{
		{
			name:   "quota shortfall does not block other tenants under strict fifo",
			policy: "fifo",
			snap: model.Snapshot{Now: t0,
				Nodes: []model.Node{node("n", 16, 64, 4, 0, 0, 0)},
				Tenants: map[model.TenantID]model.Tenant{
					"a": {ID: "a", Quota: model.ResourceList{gpu: 2}, Used: model.ResourceList{gpu: 1}},
				},
				Pending: []model.Job{job("a1", "a", 1, 1, 2, t0), job("b1", "b", 1, 1, 1, t0.Add(time.Second))}},
			want:    []reasons.Code{reasons.InsufficientQuota, reasons.Admitted},
			details: []reasons.Details{{Resource: string(gpu), Requested: 2, Available: 1, QueuePosition: 1, Attempt: 1}},
		},
		{
			name:   "a job that can never fit does not block strict fifo",
			policy: "fifo",
			snap: model.Snapshot{Now: t0,
				Nodes:   []model.Node{node("n", 16, 64, 4, 0, 0, 0)},
				Pending: []model.Job{job("huge", "a", 1, 1, 8, t0), job("ok", "a", 1, 1, 1, t0.Add(time.Second))}},
			want:    []reasons.Code{reasons.NoFittingNode, reasons.Admitted},
			details: []reasons.Details{{Resource: string(gpu), Requested: 8, Available: 4, QueuePosition: 1, Attempt: 1}},
		},
		{
			name:   "non-strict policy backfills behind a blocked head",
			policy: "priority-aging",
			snap: model.Snapshot{Now: t0,
				Nodes: []model.Node{node("a", 16, 64, 4, 0, 0, 3), node("b", 16, 64, 2, 0, 0, 1)},
				Pending: []model.Job{job("big", "a", 1, 1, 2, t0), job("small", "a", 1, 1, 1, t0.Add(time.Second)),
					job("small2", "a", 1, 1, 1, t0.Add(2*time.Second))}},
			want: []reasons.Code{reasons.NoFittingNode, reasons.Admitted, reasons.Admitted},
		},
		{
			name:   "unknown accelerator",
			policy: "fifo",
			snap: model.Snapshot{Now: t0,
				Nodes: []model.Node{node("cpu-only", 16, 64, 0, 0, 0, 0)},
				Pending: []model.Job{func() model.Job {
					j := job("j", "a", 1, 1, 0, t0)
					j.Accelerator, j.Requests["example.com/tpu"] = "example.com/tpu", 1
					return j
				}()}},
			want:    []reasons.Code{reasons.AcceleratorUnknown},
			details: []reasons.Details{{Resource: "example.com/tpu", QueuePosition: 1, Attempt: 1}},
		},
		{
			name:   "excluded node is never used",
			policy: "fifo",
			snap: model.Snapshot{Now: t0,
				Nodes: []model.Node{node("lost", 16, 64, 4, 0, 0, 0)},
				Pending: []model.Job{func() model.Job {
					j := job("j", "a", 1, 1, 1, t0)
					j.ExcludeNodes = []string{"lost"}
					return j
				}()}},
			want: []reasons.Code{reasons.NoFittingNode},
		},
		{
			name:   "admissions in one cycle consume capacity for later jobs",
			policy: "fifo",
			snap: model.Snapshot{Now: t0,
				Nodes:   []model.Node{node("n", 16, 64, 2, 0, 0, 0)},
				Pending: []model.Job{job("j1", "a", 1, 1, 2, t0), job("j2", "a", 1, 1, 1, t0.Add(time.Second))}},
			want:    []reasons.Code{reasons.Admitted, reasons.NoFittingNode},
			details: []reasons.Details{{}, {Resource: string(gpu), Requested: 1, Available: 0, QueuePosition: 2, Attempt: 1}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := Admit(mustLookup(t, tc.policy), tc.snap)
			if len(got) != len(tc.want) {
				t.Fatalf("got %d decisions, want %d", len(got), len(tc.want))
			}
			for i, w := range tc.want {
				if got[i].Reason != w {
					t.Errorf("decision %d (%s): reason %s, want %s", i, got[i].Job, got[i].Reason, w)
				}
				if i < len(tc.details) && tc.details[i] != (reasons.Details{}) && got[i].Details != tc.details[i] {
					t.Errorf("decision %d details = %+v, want %+v", i, got[i].Details, tc.details[i])
				}
			}
		})
	}
}

func TestAdmitDoesNotModifySnapshot(t *testing.T) {
	s := model.Snapshot{Now: t0,
		Nodes:   []model.Node{node("n", 16, 64, 4, 0, 0, 0)},
		Tenants: map[model.TenantID]model.Tenant{"a": {ID: "a", Used: model.ResourceList{}}},
		Pending: []model.Job{job("j", "a", 1, 1, 2, t0)}}
	Admit(mustLookup(t, "gpu-match"), s)
	if s.Nodes[0].Allocated[gpu] != 0 || s.Tenants["a"].Used[gpu] != 0 {
		t.Fatalf("Admit mutated its input: node %v, tenant %v", s.Nodes[0].Allocated, s.Tenants["a"].Used)
	}
}

func TestLookup(t *testing.T) {
	for _, n := range append(Names(), "drf/gpu-match", "priority-aging/best-fit") {
		p, err := Lookup(n)
		if err != nil {
			t.Errorf("Lookup(%q): %v", n, err)
			continue
		}
		if p.Strict != (p.Orderer.Name() == "fifo") {
			t.Errorf("%s: Strict=%v with orderer %s", n, p.Strict, p.Orderer.Name())
		}
	}
	for _, bad := range []string{"", "lifo", "fifo/worst-fit", "x/first-fit"} {
		if _, err := Lookup(bad); err == nil {
			t.Errorf("Lookup(%q) succeeded, want error", bad)
		}
	}
}
