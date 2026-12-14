// Package simulator runs job traces through the same policy package the
// controller uses (internal/scheduler/policy) on a virtual clock, and
// computes the metrics defined in docs/BENCHMARK_PLAN.md. Every result it
// produces is simulated and must be labelled that way.
package simulator

import (
	"fmt"
	"math"
	"math/rand/v2"
	"sort"
	"time"

	"github.com/Karthik0000007/NexusCompute/internal/scheduler/model"
)

// GPU is the accelerator resource name used in simulations. It matches the
// simulated extended resource in the kind cluster.
const GPU model.ResourceName = "sim.karthik0000007.github.io/gpu"

// NodeSpec is one simulated node.
type NodeSpec struct {
	Name   string
	CPU    int64 // cores
	MemGiB int64
	GPUs   int64
}

// Cluster is a set of simulated nodes.
type Cluster []NodeSpec

// DefaultCluster is the illustrative 4-node cluster from the project plan.
func DefaultCluster() Cluster {
	return Cluster{
		{Name: "node-a", CPU: 16, MemGiB: 64, GPUs: 2},
		{Name: "node-b", CPU: 32, MemGiB: 128, GPUs: 4},
		{Name: "node-c", CPU: 16, MemGiB: 32},
		{Name: "node-d", CPU: 8, MemGiB: 16},
	}
}

// GPUPoolCluster is a second illustrative cluster for Experiment D: six GPU
// nodes with different GPU counts and CPU/memory ratios, named so that name
// order is not tightness order. On DefaultCluster only node-a and node-b
// have GPUs and node-a is both first by name and tightest, so the three
// placers make the same choices on GPU-only traces (measured 14 Dec 2026).
func GPUPoolCluster() Cluster {
	return Cluster{
		{Name: "g1", CPU: 32, MemGiB: 256, GPUs: 8},
		{Name: "g2", CPU: 16, MemGiB: 64, GPUs: 4},
		{Name: "g3", CPU: 64, MemGiB: 512, GPUs: 8},
		{Name: "g4", CPU: 16, MemGiB: 128, GPUs: 4},
		{Name: "g5", CPU: 8, MemGiB: 32, GPUs: 2},
		{Name: "g6", CPU: 32, MemGiB: 128, GPUs: 4},
	}
}

// ClusterByName returns "default" or "gpu-pool".
func ClusterByName(name string) (Cluster, error) {
	switch name {
	case "", "default":
		return DefaultCluster(), nil
	case "gpu-pool":
		return GPUPoolCluster(), nil
	}
	return nil, fmt.Errorf("unknown cluster %q (have default, gpu-pool)", name)
}

// Total returns the cluster's total capacity.
func (c Cluster) Total() model.ResourceList {
	t := model.ResourceList{}
	for _, n := range c {
		t[model.CPU] += n.CPU * 1000
		t[model.Memory] += n.MemGiB << 30
		t[GPU] += n.GPUs
	}
	return t
}

// JobType is a kind of job in a trace (BENCHMARK_PLAN "Traces").
type JobType struct {
	Name   string
	CPU    int64 // cores
	MemGiB int64
	GPUs   int64
	Median time.Duration
}

// JobTypes are the six job types.
var JobTypes = map[string]JobType{
	"small-cpu": {"small-cpu", 1, 2, 0, 5 * time.Minute},
	"large-cpu": {"large-cpu", 8, 16, 0, 60 * time.Minute},
	"batch":     {"batch", 2, 8, 0, 20 * time.Minute},
	"gpu-1":     {"gpu-1", 4, 16, 1, 45 * time.Minute},
	"gpu-2":     {"gpu-2", 8, 32, 2, 90 * time.Minute},
	"gpu-4":     {"gpu-4", 16, 64, 4, 180 * time.Minute},
}

// DurationSigma is the lognormal σ of job durations.
const DurationSigma = 0.6

// Weighted is a job type with a weight inside a tenant's mix.
type Weighted struct {
	Type   string
	Weight float64
}

// TenantMix is one tenant's share of arrivals and job-type weights.
type TenantMix struct {
	Tenant model.TenantID
	Share  float64
	Types  []Weighted
}

// TraceSpec describes a trace family.
type TraceSpec struct {
	Name          string
	Tenants       []TenantMix
	Load          float64 // offered GPU load as a fraction of GPU capacity
	StandardShare float64 // fraction of jobs in the standard class
}

var mixedTenants = []TenantMix{
	{"a", 0.40, []Weighted{{"gpu-1", .3}, {"gpu-2", .3}, {"gpu-4", .1}, {"large-cpu", .2}, {"batch", .1}}},
	{"b", 0.35, []Weighted{{"gpu-1", .3}, {"gpu-2", .1}, {"large-cpu", .2}, {"batch", .3}, {"small-cpu", .1}}},
	{"c", 0.25, []Weighted{{"small-cpu", .6}, {"batch", .3}, {"gpu-1", .1}}},
}

// Spec returns a named trace spec: mixed-3tenants, fair-3tenants or gpu-frag.
func Spec(name string) (TraceSpec, error) {
	switch name {
	case "mixed-3tenants":
		return TraceSpec{Name: name, Tenants: mixedTenants, Load: 0.9, StandardShare: 0.8}, nil
	case "fair-3tenants":
		// Same mixes, but tenant a submits 5x as fast as b and c.
		ts := make([]TenantMix, len(mixedTenants))
		copy(ts, mixedTenants)
		ts[0].Share, ts[1].Share, ts[2].Share = 5.0/7, 1.0/7, 1.0/7
		return TraceSpec{Name: name, Tenants: ts, Load: 0.9, StandardShare: 0.8}, nil
	case "gpu-frag":
		frag := []Weighted{{"gpu-1", .5}, {"gpu-2", .35}, {"gpu-4", .15}}
		return TraceSpec{Name: name, Load: 0.9, StandardShare: 0.8, Tenants: []TenantMix{
			{"a", 0.4, frag}, {"b", 0.35, frag}, {"c", 0.25, frag}}}, nil
	}
	return TraceSpec{}, fmt.Errorf("unknown trace %q (have mixed-3tenants, fair-3tenants, gpu-frag)", name)
}

// ArrivalRate returns jobs per minute so that the offered GPU load equals
// spec.Load: λ · E[gpus × duration] / totalGPUs = Load.
func (spec TraceSpec) ArrivalRate(c Cluster) float64 {
	meanFactor := math.Exp(DurationSigma * DurationSigma / 2) // E[lognormal]/median
	var gpuMinutes float64
	for _, tm := range spec.Tenants {
		var wsum float64
		for _, w := range tm.Types {
			wsum += w.Weight
		}
		for _, w := range tm.Types {
			jt := JobTypes[w.Type]
			gpuMinutes += tm.Share * (w.Weight / wsum) * float64(jt.GPUs) * jt.Median.Minutes() * meanFactor
		}
	}
	return spec.Load * float64(c.Total()[GPU]) / gpuMinutes
}

// TraceJob is one job in a generated trace.
type TraceJob struct {
	Job      model.Job     // ID, Tenant, Class, Priority, Requests, Accelerator; SubmittedAt is set by the engine
	Type     string        // job type name
	Arrival  time.Duration // offset from the start of the trace
	Duration time.Duration // run time once admitted
}

// Trace is a generated, reproducible list of jobs.
type Trace struct {
	Spec       TraceSpec
	Seed       uint64
	RatePerMin float64
	Jobs       []TraceJob // sorted by Arrival
}

// Generate produces n jobs for spec with a seeded PCG generator. The same
// (spec, cluster, seed, n) always gives the same trace.
func Generate(spec TraceSpec, c Cluster, seed uint64, n int) Trace {
	r := rand.New(rand.NewPCG(seed, 0x6e65787573)) // second word: "nexus"
	rate := spec.ArrivalRate(c)
	tr := Trace{Spec: spec, Seed: seed, RatePerMin: rate}
	var at float64 // minutes
	for i := 0; i < n; i++ {
		at += r.ExpFloat64() / rate
		tm := pickTenant(r, spec.Tenants)
		jt := JobTypes[pickType(r, tm.Types)]
		dur := float64(jt.Median) * math.Exp(DurationSigma*r.NormFloat64())
		j := model.Job{
			ID:       model.JobID(fmt.Sprintf("tenant-%s/%s-%04d", tm.Tenant, spec.Name, i)),
			Tenant:   tm.Tenant,
			Class:    model.Standard,
			Priority: int32(r.IntN(101)),
			Attempt:  1,
			Requests: model.ResourceList{model.CPU: jt.CPU * 1000, model.Memory: jt.MemGiB << 30},
		}
		if r.Float64() >= spec.StandardShare {
			j.Class = model.BestEffort
		}
		if jt.GPUs > 0 {
			j.Requests[GPU] = jt.GPUs
			j.Accelerator = GPU
		}
		tr.Jobs = append(tr.Jobs, TraceJob{
			Job:      j,
			Type:     jt.Name,
			Arrival:  time.Duration(at * float64(time.Minute)).Round(time.Second),
			Duration: time.Duration(dur).Round(time.Second),
		})
	}
	sort.SliceStable(tr.Jobs, func(a, b int) bool { return tr.Jobs[a].Arrival < tr.Jobs[b].Arrival })
	return tr
}

func pickTenant(r *rand.Rand, ts []TenantMix) TenantMix {
	var sum float64
	for _, t := range ts {
		sum += t.Share
	}
	x := r.Float64() * sum
	for _, t := range ts {
		if x < t.Share {
			return t
		}
		x -= t.Share
	}
	return ts[len(ts)-1]
}

func pickType(r *rand.Rand, ws []Weighted) string {
	var sum float64
	for _, w := range ws {
		sum += w.Weight
	}
	x := r.Float64() * sum
	for _, w := range ws {
		if x < w.Weight {
			return w.Type
		}
		x -= w.Weight
	}
	return ws[len(ws)-1].Type
}
