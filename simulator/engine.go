package simulator

import (
	"container/heap"
	"fmt"
	"sort"
	"time"

	"github.com/Karthik0000007/NexusCompute/internal/reasons"
	"github.com/Karthik0000007/NexusCompute/internal/scheduler/model"
	"github.com/Karthik0000007/NexusCompute/internal/scheduler/policy"
)

// DefaultStart is the virtual time at which every trace starts.
var DefaultStart = time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)

// Config is one simulation run.
type Config struct {
	Trace   Trace
	Cluster Cluster
	Policy  policy.Policy
	// Quotas per tenant; nil or a missing tenant means unlimited.
	Quotas  map[model.TenantID]model.ResourceList
	Weights map[model.TenantID]int32
	// Start is the virtual start time (default DefaultStart).
	Start time.Time
	// JainEvery is the sampling period for Jain's index (default 10 min).
	JainEvery time.Duration
	// WallClock measures decision latency; default time.Now. It is the only
	// wall-clock reading in a run, and it never affects decisions.
	WallClock func() time.Time
	// LatencyEvery times every Nth admission cycle (default 10; <0 disables).
	// Each timed cycle re-runs Admit on the same snapshot enough times for
	// the batch to last at least LatencyMinBatch, because the Windows wall
	// clock only advances in ~0.76 ms steps (measured 14 Dec 2026).
	LatencyEvery    int
	LatencyMinBatch time.Duration // default 2 ms
}

type runningJob struct {
	job  model.Job
	node string
	end  time.Time
}

type endHeap []runningJob

func (h endHeap) Len() int { return len(h) }
func (h endHeap) Less(a, b int) bool {
	if !h[a].end.Equal(h[b].end) {
		return h[a].end.Before(h[b].end)
	}
	return h[a].job.ID < h[b].job.ID
}
func (h endHeap) Swap(a, b int) { h[a], h[b] = h[b], h[a] }
func (h *endHeap) Push(x any)   { *h = append(*h, x.(runningJob)) }
func (h *endHeap) Pop() any {
	old := *h
	x := old[len(old)-1]
	*h = old[:len(old)-1]
	return x
}

// Run simulates cfg.Trace under cfg.Policy. State only changes at arrivals
// and completions, so an admission cycle runs once per distinct event time,
// after all events at that time are applied.
func Run(cfg Config) (Metrics, error) {
	if cfg.Start.IsZero() {
		cfg.Start = DefaultStart
	}
	if cfg.JainEvery == 0 {
		cfg.JainEvery = 10 * time.Minute
	}
	if cfg.WallClock == nil {
		cfg.WallClock = time.Now
	}
	if cfg.LatencyEvery == 0 {
		cfg.LatencyEvery = 10
	}
	if cfg.LatencyMinBatch == 0 {
		cfg.LatencyMinBatch = 2 * time.Millisecond
	}
	cycle := 0

	nodes := make([]model.Node, len(cfg.Cluster))
	nodeIdx := map[string]int{}
	for i, ns := range cfg.Cluster {
		nodes[i] = model.Node{Name: ns.Name, Ready: true,
			Allocatable: model.ResourceList{model.CPU: ns.CPU * 1000, model.Memory: ns.MemGiB << 30},
			Allocated:   model.ResourceList{}}
		if ns.GPUs > 0 {
			nodes[i].Allocatable[GPU] = ns.GPUs
		}
		nodeIdx[ns.Name] = i
	}
	total := cfg.Cluster.Total()

	tenants := map[model.TenantID]model.Tenant{}
	for _, tj := range cfg.Trace.Jobs {
		id := tj.Job.Tenant
		if _, ok := tenants[id]; !ok {
			tenants[id] = model.Tenant{ID: id, Quota: cfg.Quotas[id], Weight: cfg.Weights[id], Used: model.ResourceList{}}
		}
	}
	tenantIDs := make([]model.TenantID, 0, len(tenants))
	for id := range tenants {
		tenantIDs = append(tenantIDs, id)
	}
	sort.Slice(tenantIDs, func(a, b int) bool { return tenantIDs[a] < tenantIDs[b] })

	m := newAccumulator(cfg, tenantIDs)
	durations := map[model.JobID]time.Duration{}
	var pending []model.Job
	var running endHeap
	next := 0 // next arrival index
	jobs := cfg.Trace.Jobs
	if len(jobs) == 0 {
		return m.finish(), nil
	}

	firstArrival := cfg.Start.Add(jobs[0].Arrival)
	lastT := firstArrival
	nextSample := firstArrival
	lastEnd := firstArrival
	var stranded int64
	var unplaceable int

	for {
		var now time.Time
		hasArrival, hasEnd := next < len(jobs), running.Len() > 0
		switch {
		case hasArrival && hasEnd:
			now = earliest(cfg.Start.Add(jobs[next].Arrival), running[0].end)
		case hasArrival:
			now = cfg.Start.Add(jobs[next].Arrival)
		case hasEnd:
			now = running[0].end
		default:
			m.Unfinished = len(pending)
			m.Makespan = lastEnd.Sub(firstArrival)
			return m.finish(), nil
		}

		// Integrate the state that held over [lastT, now).
		dt := now.Sub(lastT).Minutes()
		for r, q := range sumAllocated(nodes) {
			m.allocMin[r] += float64(q) * dt
		}
		for _, id := range tenantIDs {
			m.tenantGPUMin[id] += float64(tenants[id].Used[GPU]) * dt
		}
		m.strandedGPUMin += float64(stranded) * dt
		m.unplaceableMin += float64(unplaceable) * dt
		for nextSample.Before(now) {
			m.sampleJain(tenants, total, pending, running)
			nextSample = nextSample.Add(cfg.JainEvery)
		}
		lastT = now

		// Apply completions, then arrivals, at this instant.
		for running.Len() > 0 && !running[0].end.After(now) {
			rj := heap.Pop(&running).(runningJob)
			release(&nodes[nodeIdx[rj.node]], tenants, rj.job)
			m.Completed++
			lastEnd = rj.end
		}
		for next < len(jobs) && !cfg.Start.Add(jobs[next].Arrival).After(now) {
			j := jobs[next].Job
			j.SubmittedAt = cfg.Start.Add(jobs[next].Arrival)
			pending = append(pending, j)
			durations[j.ID] = jobs[next].Duration
			next++
		}

		// One admission cycle on the current state.
		snap := model.Snapshot{Now: now, Nodes: nodes, Tenants: tenants, Pending: pending}
		for _, rj := range running {
			snap.Running = append(snap.Running, model.RunningJob{Job: rj.job, Node: rj.node})
		}
		decisions := policy.Admit(cfg.Policy, snap)
		m.AdmitCalls++
		if cfg.LatencyEvery > 0 && cycle%cfg.LatencyEvery == 0 {
			m.latencies = append(m.latencies, m.timeAdmit(cfg, snap))
		}
		cycle++

		admitted := map[model.JobID]string{}
		unplaceable = 0
		for _, d := range decisions {
			if d.Admitted {
				admitted[d.Job] = d.Node
			} else if d.Reason == reasons.NoFittingNode {
				unplaceable++
			}
		}
		kept := pending[:0]
		for _, j := range pending {
			nodeName, ok := admitted[j.ID]
			if !ok {
				kept = append(kept, j)
				continue
			}
			n := &nodes[nodeIdx[nodeName]]
			if err := reserve(n, tenants, j); err != nil {
				return Metrics{}, fmt.Errorf("policy %s at %s: %w", cfg.Policy.Name, now.Format(time.RFC3339), err)
			}
			heap.Push(&running, runningJob{job: j, node: nodeName, end: now.Add(durations[j.ID])})
			m.recordWait(j, now.Sub(j.SubmittedAt))
		}
		pending = kept
		stranded = strandedGPUs(nodes, pending)
	}
}

// timeAdmit returns the wall-clock time of one Admit call on snap, measured
// over a batch of repeated calls. Admit does not modify its input, so the
// repeats do not change the simulation. The batch size is calibrated once
// per run (doubling until the batch lasts LatencyMinBatch).
func (m *accumulator) timeAdmit(cfg Config, snap model.Snapshot) time.Duration {
	batch := func(reps int) time.Duration {
		t0 := cfg.WallClock()
		for i := 0; i < reps; i++ {
			policy.Admit(cfg.Policy, snap)
		}
		return cfg.WallClock().Sub(t0)
	}
	if m.reps == 0 {
		reps := 1
		for {
			el := batch(reps)
			if el >= cfg.LatencyMinBatch || reps >= 1<<16 {
				m.reps = reps
				return el / time.Duration(reps)
			}
			reps *= 2
		}
	}
	return batch(m.reps) / time.Duration(m.reps)
}

func earliest(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// reserve books j onto n and its tenant, and refuses an over-allocation:
// the simulator double-checks the policy's hard constraints.
func reserve(n *model.Node, tenants map[model.TenantID]model.Tenant, j model.Job) error {
	for r, q := range j.Requests {
		if n.Allocated[r]+q > n.Allocatable[r] {
			return fmt.Errorf("job %s over-allocates %s on %s", j.ID, r, n.Name)
		}
	}
	for r, q := range j.Requests {
		n.Allocated[r] += q
	}
	t := tenants[j.Tenant]
	for r, q := range j.Requests {
		t.Used[r] += q
	}
	tenants[j.Tenant] = t
	return nil
}

func release(n *model.Node, tenants map[model.TenantID]model.Tenant, j model.Job) {
	for r, q := range j.Requests {
		n.Allocated[r] -= q
	}
	t := tenants[j.Tenant]
	for r, q := range j.Requests {
		t.Used[r] -= q
	}
	tenants[j.Tenant] = t
}

func sumAllocated(nodes []model.Node) model.ResourceList {
	s := model.ResourceList{}
	for _, n := range nodes {
		for r, q := range n.Allocated {
			s[r] += q
		}
	}
	return s
}

// strandedGPUs returns the free GPUs that fragmentation makes unusable:
// all free GPUs, if some pending GPU job asks for no more than the total
// free but no single node has that many free; otherwise 0.
func strandedGPUs(nodes []model.Node, pending []model.Job) int64 {
	var totalFree, maxFree int64
	for _, n := range nodes {
		if !n.Ready {
			continue
		}
		f := n.Free(GPU)
		totalFree += f
		if f > maxFree {
			maxFree = f
		}
	}
	for _, j := range pending {
		if g := j.Requests[GPU]; g > 0 && g <= totalFree && g > maxFree {
			return totalFree
		}
	}
	return 0
}
