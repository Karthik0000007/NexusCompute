package simulator

import (
	"fmt"
	"sort"

	"github.com/Karthik0000007/NexusCompute/internal/scheduler/model"
	"github.com/Karthik0000007/NexusCompute/internal/scheduler/policy"
)

// Setup is one configuration compared within an experiment.
type Setup struct {
	Name   string
	Trace  string
	Policy string
	Quota  string // "none", "equal" (each tenant 1/3) or "weighted" (a 1/2, b 1/4, c 1/4)
	// Cluster is "default" (the 4-node plan cluster) or "gpu-pool"; "" means default.
	Cluster string
}

// Experiment returns the setups for experiment A, B or D
// (docs/BENCHMARK_PLAN.md). trace overrides A's trace; "" means default.
func Experiment(id, trace string) ([]Setup, error) {
	switch id {
	case "A":
		if trace == "" {
			trace = "mixed-3tenants"
		}
		var out []Setup
		for _, p := range policy.Names() {
			out = append(out, Setup{Name: p, Trace: trace, Policy: p, Quota: "none"})
		}
		return out, nil
	case "B":
		if trace == "" {
			trace = "fair-3tenants"
		}
		return []Setup{
			{Name: "fifo-noquota", Trace: trace, Policy: "fifo", Quota: "none"},
			{Name: "fifo-equal-quota", Trace: trace, Policy: "fifo", Quota: "equal"},
			{Name: "fifo-weighted-quota", Trace: trace, Policy: "fifo", Quota: "weighted"},
			{Name: "drf", Trace: trace, Policy: "drf", Quota: "none"},
		}, nil
	case "D":
		type tc struct{ trace, cluster string }
		combos := []tc{{"gpu-frag", "gpu-pool"}, {"gpu-frag", "default"}, {"mixed-3tenants", "default"}}
		if trace != "" {
			combos = []tc{{trace, "gpu-pool"}, {trace, "default"}}
		}
		// Each placer runs under strict FIFO, where a blocked head job hides
		// most placement effects, and under DRF, which backfills.
		var out []Setup
		for _, c := range combos {
			for _, p := range []string{"fifo", "best-fit", "gpu-match", "drf", "drf/best-fit", "drf/gpu-match"} {
				out = append(out, Setup{Name: c.trace + "@" + c.cluster + "/" + p, Trace: c.trace, Policy: p, Quota: "none", Cluster: c.cluster})
			}
		}
		return out, nil
	}
	return nil, fmt.Errorf("unknown experiment %q (have A, B, D; C and G run in kind)", id)
}

// Quotas returns per-tenant quotas for a quota kind, as fractions of the
// cluster total, rounded down. "none" returns nil (unlimited).
func Quotas(kind string, c Cluster, tenants []model.TenantID) (map[model.TenantID]model.ResourceList, error) {
	var frac map[model.TenantID]float64
	switch kind {
	case "none", "":
		return nil, nil
	case "equal":
		frac = map[model.TenantID]float64{}
		for _, t := range tenants {
			frac[t] = 1 / float64(len(tenants))
		}
	case "weighted":
		frac = map[model.TenantID]float64{"a": 0.5, "b": 0.25, "c": 0.25}
	default:
		return nil, fmt.Errorf("unknown quota kind %q", kind)
	}
	total := c.Total()
	out := map[model.TenantID]model.ResourceList{}
	for _, t := range tenants {
		q := model.ResourceList{}
		for r, v := range total {
			q[r] = int64(float64(v) * frac[t])
		}
		out[t] = q
	}
	return out, nil
}

// RunSetup generates the trace for seed and simulates one setup on the
// setup's cluster (s.Cluster).
func RunSetup(s Setup, seed uint64, jobs int, cfgHook func(*Config)) (Metrics, Trace, error) {
	c, err := ClusterByName(s.Cluster)
	if err != nil {
		return Metrics{}, Trace{}, err
	}
	spec, err := Spec(s.Trace)
	if err != nil {
		return Metrics{}, Trace{}, err
	}
	p, err := policy.Lookup(s.Policy)
	if err != nil {
		return Metrics{}, Trace{}, err
	}
	tr := Generate(spec, c, seed, jobs)
	var tenants []model.TenantID
	for _, tm := range spec.Tenants {
		tenants = append(tenants, tm.Tenant)
	}
	sort.Slice(tenants, func(a, b int) bool { return tenants[a] < tenants[b] })
	q, err := Quotas(s.Quota, c, tenants)
	if err != nil {
		return Metrics{}, Trace{}, err
	}
	cfg := Config{Trace: tr, Cluster: c, Policy: p, Quotas: q}
	if cfgHook != nil {
		cfgHook(&cfg)
	}
	m, err := Run(cfg)
	return m, tr, err
}
