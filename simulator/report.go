package simulator

import (
	"encoding/csv"
	"io"
	"sort"
	"strconv"

	"github.com/Karthik0000007/NexusCompute/internal/scheduler/model"
)

// Row is one (setup, seed) result.
type Row struct {
	Exp   string
	Setup Setup
	Seed  uint64
	M     Metrics
}

// ReportTenants are the tenant IDs every trace uses; they get fixed columns.
var ReportTenants = []model.TenantID{"a", "b", "c"}

// metricCols are the deterministic metrics, in CSV order.
var metricCols = []struct {
	name string
	get  func(Metrics) float64
}{
	{"jobs", func(m Metrics) float64 { return float64(m.Jobs) }},
	{"completed", func(m Metrics) float64 { return float64(m.Completed) }},
	{"unfinished", func(m Metrics) float64 { return float64(m.Unfinished) }},
	{"makespan_min", func(m Metrics) float64 { return m.Makespan.Minutes() }},
	{"throughput_per_h", func(m Metrics) float64 { return m.ThroughputPerHour }},
	{"wait_median_min", func(m Metrics) float64 { return m.WaitMedianMin }},
	{"wait_p95_min", func(m Metrics) float64 { return m.WaitP95Min }},
	{"wait_mean_min", func(m Metrics) float64 { return m.WaitMeanMin }},
	{"wait_max_min", func(m Metrics) float64 { return m.WaitMaxMin }},
	{"starved", func(m Metrics) float64 { return float64(m.Starved) }},
	{"util_cpu", func(m Metrics) float64 { return m.UtilCPU }},
	{"util_mem", func(m Metrics) float64 { return m.UtilMem }},
	{"util_gpu", func(m Metrics) float64 { return m.UtilGPU }},
	{"stranded_gpu_hours", func(m Metrics) float64 { return m.StrandedGPUHours }},
	{"unplaceable_avg", func(m Metrics) float64 { return m.UnplaceableAvg }},
	{"jain_median", func(m Metrics) float64 { return m.JainMedian }},
	{"jain_min", func(m Metrics) float64 { return m.JainMin }},
	{"gpu_share_a", func(m Metrics) float64 { return m.GPUShare["a"] }},
	{"gpu_share_b", func(m Metrics) float64 { return m.GPUShare["b"] }},
	{"gpu_share_c", func(m Metrics) float64 { return m.GPUShare["c"] }},
	{"wait_median_a_min", func(m Metrics) float64 { return m.TenantWaitMedianMin["a"] }},
	{"wait_median_b_min", func(m Metrics) float64 { return m.TenantWaitMedianMin["b"] }},
	{"wait_median_c_min", func(m Metrics) float64 { return m.TenantWaitMedianMin["c"] }},
}

// timingCols are wall-clock metrics: real measurements, but not
// reproducible bit-for-bit, so golden tests leave them out.
var timingCols = []struct {
	name string
	get  func(Metrics) float64
}{
	{"admit_calls", func(m Metrics) float64 { return float64(m.AdmitCalls) }},
	{"decision_p50_us", func(m Metrics) float64 { return m.DecisionP50Micros }},
	{"decision_p95_us", func(m Metrics) float64 { return m.DecisionP95Micros }},
}

func ff(x float64) string { return strconv.FormatFloat(x, 'f', 4, 64) }

// WriteRuns writes one CSV row per (setup, seed).
func WriteRuns(w io.Writer, rows []Row, timing bool) error {
	cw := csv.NewWriter(w)
	head := []string{"exp", "trace", "setup", "policy", "quota", "seed"}
	for _, c := range metricCols {
		head = append(head, c.name)
	}
	if timing {
		for _, c := range timingCols {
			head = append(head, c.name)
		}
	}
	if err := cw.Write(head); err != nil {
		return err
	}
	for _, r := range rows {
		rec := []string{r.Exp, r.Setup.Trace, r.Setup.Name, r.Setup.Policy, r.Setup.Quota, strconv.FormatUint(r.Seed, 10)}
		for _, c := range metricCols {
			rec = append(rec, ff(c.get(r.M)))
		}
		if timing {
			for _, c := range timingCols {
				rec = append(rec, ff(c.get(r.M)))
			}
		}
		if err := cw.Write(rec); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// SummaryRow is the median, min and max of one metric across seeds.
type SummaryRow struct {
	Exp, Trace, Setup, Metric string
	Median, Min, Max          float64
	N                         int
}

// Summarize groups rows by setup (in first-seen order) and summarizes every
// metric across seeds.
func Summarize(rows []Row, timing bool) []SummaryRow {
	var order []string
	groups := map[string][]Row{}
	for _, r := range rows {
		if _, ok := groups[r.Setup.Name]; !ok {
			order = append(order, r.Setup.Name)
		}
		groups[r.Setup.Name] = append(groups[r.Setup.Name], r)
	}
	cols := metricCols
	if timing {
		cols = append(cols[:len(cols):len(cols)], timingCols...)
	}
	var out []SummaryRow
	for _, name := range order {
		g := groups[name]
		for _, c := range cols {
			vals := make([]float64, len(g))
			for i, r := range g {
				vals[i] = c.get(r.M)
			}
			sort.Float64s(vals)
			out = append(out, SummaryRow{Exp: g[0].Exp, Trace: g[0].Setup.Trace, Setup: name, Metric: c.name,
				Median: Median(vals), Min: vals[0], Max: vals[len(vals)-1], N: len(vals)})
		}
	}
	return out
}

// Median of an ascending slice; the mean of the two middle values when even.
func Median(sorted []float64) float64 {
	n := len(sorted)
	if n == 0 {
		return 0
	}
	if n%2 == 1 {
		return sorted[n/2]
	}
	return (sorted[n/2-1] + sorted[n/2]) / 2
}

// WriteSummary writes summary rows as CSV (long format: one metric per row).
func WriteSummary(w io.Writer, rows []SummaryRow) error {
	cw := csv.NewWriter(w)
	if err := cw.Write([]string{"exp", "trace", "setup", "metric", "median", "min", "max", "n"}); err != nil {
		return err
	}
	for _, r := range rows {
		if err := cw.Write([]string{r.Exp, r.Trace, r.Setup, r.Metric, ff(r.Median), ff(r.Min), ff(r.Max), strconv.Itoa(r.N)}); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// Lookup returns the summary value for (setup, metric).
func Lookup(rows []SummaryRow, setup, metric string) (SummaryRow, bool) {
	for _, r := range rows {
		if r.Setup == setup && r.Metric == metric {
			return r, true
		}
	}
	return SummaryRow{}, false
}
