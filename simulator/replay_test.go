package simulator

import (
	"testing"
	"time"

	"github.com/Karthik0000007/NexusCompute/internal/scheduler/model"
	"github.com/Karthik0000007/NexusCompute/internal/scheduler/policy"
)

// recorded is a short run under strict FIFO on two nodes with 4 and 2 GPUs:
//
//	t=0  a(4) -> n1, b(2) -> n2, c(2) waits
//	t=10 b finishes; t=11 c -> n2
func recorded() ReplayInput {
	at := func(s float64) time.Time { return DefaultStart.Add(time.Duration(s * float64(time.Second))) }
	job := func(id string, gpus int64, s float64) model.Job {
		return model.Job{ID: model.JobID(id), Tenant: "t", Class: model.Standard, Attempt: 1,
			Requests: model.ResourceList{GPU: gpus}, Accelerator: GPU, SubmittedAt: at(s)}
	}
	node := func(name string, gpus int64) model.Node {
		return model.Node{Name: name, Ready: true, Allocatable: model.ResourceList{GPU: gpus}}
	}
	in := ReplayInput{
		Base: model.Snapshot{Nodes: []model.Node{node("n1", 4), node("n2", 2)},
			Tenants: map[model.TenantID]model.Tenant{"t": {ID: "t"}}},
		Jobs: map[model.JobID]model.Job{"a": job("a", 4, 0), "b": job("b", 2, 1), "c": job("c", 2, 2)},
	}
	add := func(kind string, s float64, id, node string) {
		in.Events = append(in.Events, ReplayEvent{Kind: kind, Seq: int64(len(in.Events) + 1), T: at(s), Job: id,
			Attempt: 1, Admitted: node != "", Node: node})
	}
	add("queued", 2, "a", "")
	add("queued", 2, "b", "")
	add("queued", 2, "c", "")
	add("admission", 3, "a", "n1")
	add("admission", 3, "b", "n2")
	add("admission", 3, "c", "")
	add("released", 10, "b", "")
	add("admission", 11, "c", "n2")
	return in
}

func replay(t *testing.T, in ReplayInput, resync bool) ReplayReport {
	t.Helper()
	p, err := policy.Lookup("fifo")
	if err != nil {
		t.Fatal(err)
	}
	rep, err := Replay(p, in, resync)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestReplayMatchesAFaithfulRun(t *testing.T) {
	for _, resync := range []bool{false, true} {
		rep := replay(t, recorded(), resync)
		if rep.Cycles != 2 || rep.Admissions != 3 || rep.Matched != 3 || len(rep.Mismatches) != 0 {
			t.Fatalf("resync=%v: %+v", resync, rep)
		}
	}
}

func TestReplayFindsAnotherNode(t *testing.T) {
	in := recorded()
	in.Jobs["a"] = model.Job{ID: "a", Tenant: "t", Requests: model.ResourceList{GPU: 2}, Accelerator: GPU, SubmittedAt: DefaultStart}
	in.Events[3].Node = "n2" // first-fit would choose n1
	in.Events[4].Node = "n1" // as first-fit does: two GPUs are left there
	// With a and b on n1, first-fit has room for c on n2 at once, so the
	// recorded wait of c is a second, different mismatch.
	rep := replay(t, in, true)
	if rep.Matched != 1 || len(rep.Mismatches) != 2 || rep.Mismatches[0].Class != MismatchNode || rep.Mismatches[1].Class != MismatchTiming {
		t.Fatalf("%+v", rep)
	}
}

func TestReplayClassifiesARace(t *testing.T) {
	in := recorded()
	// The manager had seen the release when it decided, but the line was
	// written 20 ms after the cycle's timestamp. The log then has no
	// release before the admission.
	in.Events[6].T = in.Events[7].T.Add(20 * time.Millisecond)
	rep := replay(t, in, false)
	if rep.Matched != 2 || len(rep.Mismatches) != 1 {
		t.Fatalf("%+v", rep)
	}
	if m := rep.Mismatches[0]; m.Job != "c#1" || m.Class != MismatchNever || !m.Race {
		t.Fatalf("%+v", m)
	}
}

func TestReplayUsesTheFirstDecisionAsProofOfArrival(t *testing.T) {
	in := recorded()
	in.Events[0].T = in.Events[3].T.Add(30 * time.Millisecond) // "queued" logged after the cycle that saw the job
	if rep := replay(t, in, false); rep.Matched != 3 {
		t.Fatalf("%+v", rep)
	}
}
