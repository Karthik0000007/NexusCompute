package policy

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"testing"
	"time"

	"github.com/Karthik0000007/NexusCompute/internal/reasons"
	"github.com/Karthik0000007/NexusCompute/internal/scheduler/model"
)

// randomSnapshot builds a small random cluster and queue from a seed.
func randomSnapshot(seed uint64, nNodes, nJobs int) model.Snapshot {
	r := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	s := model.Snapshot{Now: t0.Add(time.Duration(r.IntN(600)) * time.Minute), Tenants: map[model.TenantID]model.Tenant{}}
	for i := 0; i < nNodes; i++ {
		gpus := int64(r.IntN(5))
		n := node(fmt.Sprintf("n%d", i), int64(4+r.IntN(29)), int64(8+r.IntN(121)), gpus, 0, 0, 0)
		n.Allocated[model.CPU] = r.Int64N(n.Allocatable[model.CPU] + 1)
		n.Allocated[model.Memory] = r.Int64N(n.Allocatable[model.Memory] + 1)
		if gpus > 0 {
			n.Allocated[gpu] = r.Int64N(gpus + 1)
		}
		n.Ready = r.IntN(8) != 0
		s.Nodes = append(s.Nodes, n)
	}
	for _, t := range []model.TenantID{"a", "b", "c"} {
		ten := model.Tenant{ID: t, Weight: int32(r.IntN(3)), Used: model.ResourceList{gpu: int64(r.IntN(3))}}
		if r.IntN(2) == 0 {
			ten.Quota = model.ResourceList{gpu: int64(r.IntN(6)), model.CPU: int64(r.IntN(40)) * 1000}
		}
		s.Tenants[t] = ten
	}
	for i := 0; i < nJobs; i++ {
		j := job(fmt.Sprintf("j%02d", i), string([]byte{'a' + byte(r.IntN(3))}), int64(1+r.IntN(16)), int64(1+r.IntN(64)),
			int64(r.IntN(5)), t0.Add(time.Duration(r.IntN(600))*time.Minute))
		if r.IntN(4) == 0 {
			j.Class = model.BestEffort
		}
		j.Priority = int32(r.IntN(101))
		if r.IntN(6) == 0 && nNodes > 0 {
			j.ExcludeNodes = []string{fmt.Sprintf("n%d", r.IntN(nNodes))}
		}
		s.Pending = append(s.Pending, j)
	}
	return s
}

// FuzzAdmit checks the invariants every policy must keep on any snapshot:
// one decision per pending job, admissions only onto feasible nodes within
// quota (replaying them in order), strict blocking only after a capacity
// block, and determinism.
func FuzzAdmit(f *testing.F) {
	for i := uint64(0); i < 20; i++ {
		f.Add(i, uint8(4), uint8(12), uint8(i))
	}
	f.Fuzz(func(t *testing.T, seed uint64, nNodes, nJobs, pIdx uint8) {
		names := append(Names(), "drf/gpu-match", "priority-aging/best-fit")
		p, err := Lookup(names[int(pIdx)%len(names)])
		if err != nil {
			t.Fatal(err)
		}
		s := randomSnapshot(seed, int(nNodes%8), int(nJobs%40))
		got := Admit(p, s)
		if len(got) != len(s.Pending) {
			t.Fatalf("%d decisions for %d pending jobs", len(got), len(s.Pending))
		}
		if again := Admit(p, s); !reflect.DeepEqual(got, again) {
			t.Fatalf("Admit is not deterministic")
		}

		byID := map[model.JobID]model.Job{}
		for _, j := range s.Pending {
			byID[j.ID] = j
		}
		replay := clone(s)
		idx := map[string]int{}
		for i, n := range replay.Nodes {
			idx[n.Name] = i
		}
		seen := map[model.JobID]bool{}
		blockedSeen := false
		for i, d := range got {
			if d.QueuePosition != int32(i+1) {
				t.Fatalf("decision %d has queue position %d", i, d.QueuePosition)
			}
			if seen[d.Job] {
				t.Fatalf("job %s decided twice", d.Job)
			}
			seen[d.Job] = true
			j := byID[d.Job]
			switch d.Reason {
			case reasons.WaitingBehindHead:
				if !p.Strict || !blockedSeen {
					t.Fatalf("%s: WaitingBehindHead without a strict capacity block (strict=%v)", d.Job, p.Strict)
				}
			case reasons.NoFittingNode:
				if p.Strict && CanEverFit(&replay, j) {
					blockedSeen = true
				}
			case reasons.Admitted:
				if blockedSeen {
					t.Fatalf("%s admitted after a strict block", d.Job)
				}
				feasible, _, _ := Feasible(&replay, j)
				if !containsNode(feasible, d.Node) {
					t.Fatalf("%s admitted on infeasible node %s", d.Job, d.Node)
				}
				if _, _, ok := checkQuota(&replay, j); !ok {
					t.Fatalf("%s admitted over quota", d.Job)
				}
				reserve(&replay, idx[d.Node], j)
			}
		}
	})
}
