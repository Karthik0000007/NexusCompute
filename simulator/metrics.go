package simulator

import (
	"math"
	"sort"
	"time"

	"github.com/Karthik0000007/NexusCompute/internal/scheduler/model"
	"github.com/Karthik0000007/NexusCompute/internal/scheduler/policy"
)

// Metrics are the per-run results defined in docs/BENCHMARK_PLAN.md. Every
// value except the decision-latency fields is a deterministic function of
// (trace, policy, quotas).
type Metrics struct {
	Policy     string
	Jobs       int
	Completed  int
	Unfinished int // pending when no event remained (they never fit)
	Makespan   time.Duration

	WaitMedianMin, WaitP95Min, WaitMeanMin float64
	WaitMaxMin                             float64
	Starved                                int // jobs that waited more than StarvationThreshold
	ThroughputPerHour                      float64
	UtilCPU, UtilMem, UtilGPU              float64
	StrandedGPUHours                       float64
	UnplaceableAvg                         float64
	JainMedian, JainMin                    float64
	GPUShare                               map[model.TenantID]float64
	TenantWaitMedianMin                    map[model.TenantID]float64

	// Wall-clock, not deterministic: excluded from golden files.
	AdmitCalls                           int
	DecisionP50Micros, DecisionP95Micros float64
}

// StarvationThreshold is the fixed wait above which a job counts as starved.
// A fixed threshold keeps the count comparable across policies (a threshold
// relative to each policy's own median would hide FIFO's long waits).
const StarvationThreshold = 4 * time.Hour

// accumulator collects integrals and samples while the engine runs.
type accumulator struct {
	Metrics
	cluster        Cluster
	tenants        []model.TenantID
	allocMin       map[model.ResourceName]float64 // resource-units × minutes
	tenantGPUMin   map[model.TenantID]float64
	strandedGPUMin float64
	unplaceableMin float64
	waits          []float64
	tenantWaits    map[model.TenantID][]float64
	jain           []float64
	latencies      []time.Duration
	reps           int // calibrated Admit repetitions per timed batch
}

func newAccumulator(cfg Config, tenants []model.TenantID) *accumulator {
	return &accumulator{
		Metrics: Metrics{
			Policy:              cfg.Policy.Name,
			Jobs:                len(cfg.Trace.Jobs),
			GPUShare:            map[model.TenantID]float64{},
			TenantWaitMedianMin: map[model.TenantID]float64{},
		},
		cluster:      cfg.Cluster,
		tenants:      tenants,
		allocMin:     map[model.ResourceName]float64{},
		tenantGPUMin: map[model.TenantID]float64{},
		tenantWaits:  map[model.TenantID][]float64{},
	}
}

func (m *accumulator) recordWait(j model.Job, wait time.Duration) {
	w := wait.Minutes()
	m.waits = append(m.waits, w)
	m.tenantWaits[j.Tenant] = append(m.tenantWaits[j.Tenant], w)
}

// sampleJain records Jain's index over tenants with pending or running work,
// using each tenant's weighted dominant share of what it currently holds.
func (m *accumulator) sampleJain(tenants map[model.TenantID]model.Tenant, total model.ResourceList, pending []model.Job, running endHeap) {
	active := map[model.TenantID]bool{}
	for _, j := range pending {
		active[j.Tenant] = true
	}
	for _, rj := range running {
		active[rj.job.Tenant] = true
	}
	var xs []float64
	for _, id := range m.tenants {
		if active[id] {
			t := tenants[id]
			xs = append(xs, policy.DominantShare(t.Used, total, t.Weight))
		}
	}
	if j, ok := Jain(xs); ok {
		m.jain = append(m.jain, j)
	}
}

// Jain returns (Σx)² / (n·Σx²). It is undefined (ok=false) for no tenants
// or when every share is zero.
func Jain(xs []float64) (float64, bool) {
	var s, s2 float64
	for _, x := range xs {
		s += x
		s2 += x * x
	}
	if len(xs) == 0 || s2 == 0 {
		return 0, false
	}
	return s * s / (float64(len(xs)) * s2), true
}

func (m *accumulator) finish() Metrics {
	out := m.Metrics
	mk := out.Makespan.Minutes()
	total := m.cluster.Total()
	if mk > 0 {
		out.ThroughputPerHour = float64(out.Completed) / (mk / 60)
		out.UtilCPU = m.allocMin[model.CPU] / (float64(total[model.CPU]) * mk)
		out.UtilMem = m.allocMin[model.Memory] / (float64(total[model.Memory]) * mk)
		if total[GPU] > 0 {
			out.UtilGPU = m.allocMin[GPU] / (float64(total[GPU]) * mk)
		}
		out.UnplaceableAvg = m.unplaceableMin / mk
	}
	out.StrandedGPUHours = m.strandedGPUMin / 60

	sorted := append([]float64(nil), m.waits...)
	sort.Float64s(sorted)
	out.WaitMedianMin = Percentile(sorted, 50)
	out.WaitP95Min = Percentile(sorted, 95)
	out.WaitMeanMin = mean(sorted)
	if len(sorted) > 0 {
		out.WaitMaxMin = sorted[len(sorted)-1]
	}
	for _, w := range sorted {
		if w > StarvationThreshold.Minutes() {
			out.Starved++
		}
	}

	var gpuSum float64
	for _, id := range m.tenants {
		gpuSum += m.tenantGPUMin[id]
	}
	for _, id := range m.tenants {
		if gpuSum > 0 {
			out.GPUShare[id] = m.tenantGPUMin[id] / gpuSum
		}
		tw := append([]float64(nil), m.tenantWaits[id]...)
		sort.Float64s(tw)
		out.TenantWaitMedianMin[id] = Percentile(tw, 50)
	}

	js := append([]float64(nil), m.jain...)
	sort.Float64s(js)
	out.JainMedian = Percentile(js, 50)
	if len(js) > 0 {
		out.JainMin = js[0]
	}

	lat := make([]float64, len(m.latencies))
	for i, d := range m.latencies {
		lat[i] = float64(d.Nanoseconds()) / 1e3
	}
	sort.Float64s(lat)
	out.DecisionP50Micros = Percentile(lat, 50)
	out.DecisionP95Micros = Percentile(lat, 95)
	return out
}

// Percentile is the nearest-rank percentile of an ascending slice (0 if empty).
func Percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	rank := int(math.Ceil(p / 100 * float64(len(sorted))))
	if rank < 1 {
		rank = 1
	}
	return sorted[rank-1]
}

func mean(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	var s float64
	for _, x := range xs {
		s += x
	}
	return s / float64(len(xs))
}
