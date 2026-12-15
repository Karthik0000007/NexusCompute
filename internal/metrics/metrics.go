// Package metrics defines the manager's Prometheus metrics.
//
// Labels are limited to a fixed set of low-cardinality names (AllowedLabels).
// Job names, user IDs and commit SHAs never become labels: each distinct
// label value is a separate time series, so a per-job label would grow
// without bound, and user IDs are personal data (ADR-0009).
package metrics

import (
	"maps"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	v1alpha1 "github.com/Karthik0000007/NexusCompute/api/v1alpha1"
	"github.com/Karthik0000007/NexusCompute/internal/reasons"
	"github.com/Karthik0000007/NexusCompute/internal/scheduler/model"
)

// AllowedLabels are the only label names this package may use. Node names
// are bounded by the cluster size; everything else is an enum or a tenant.
var AllowedLabels = []string{"tenant", "policy", "reason", "workload_type", "phase", "node", "resource", "action"}

// Recovery actions (label "action").
const (
	// ActionRetry: a failed attempt was followed by a new one.
	ActionRetry = "retry"
	// ActionReap: an active child of an ended attempt was deleted.
	ActionReap = "reap"
	// ActionStaleSkip: a child creation was skipped because the view was stale.
	ActionStaleSkip = "stale_view_skipped"
)

// Metrics holds the collectors. A nil *Metrics is valid and records
// nothing, so tests and tools can leave it out.
type Metrics struct {
	submitted *prometheus.CounterVec
	finished  *prometheus.CounterVec
	failed    *prometheus.CounterVec
	recovery  *prometheus.CounterVec
	decisions *prometheus.CounterVec
	queueWait *prometheus.HistogramVec
	recovTime *prometheus.HistogramVec
	policyDur *prometheus.HistogramVec
	cycleDur  *prometheus.HistogramVec
	cluster   *clusterCollector
}

// New creates the metrics and registers them with reg.
func New(reg prometheus.Registerer) *Metrics {
	counter := func(name, help string, labels ...string) *prometheus.CounterVec {
		return prometheus.NewCounterVec(prometheus.CounterOpts{Name: name, Help: help}, labels)
	}
	hist := func(name, help string, buckets []float64, labels ...string) *prometheus.HistogramVec {
		return prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: name, Help: help, Buckets: buckets}, labels)
	}
	m := &Metrics{
		submitted: counter("nexus_jobs_submitted_total", "AIJobs accepted into the queue.", "tenant", "workload_type"),
		finished:  counter("nexus_jobs_finished_total", "AIJobs that reached a final phase.", "tenant", "workload_type", "phase"),
		failed:    counter("nexus_attempts_failed_total", "Attempts that ended in failure, by reason code.", "tenant", "reason"),
		recovery:  counter("nexus_recovery_actions_total", "Actions the controller took to recover.", "action", "reason"),
		decisions: counter("nexus_admission_decisions_total", "Admission decisions that changed a job's status.", "policy", "reason"),
		// 1 s to ~2 h.
		queueWait: hist("nexus_queue_wait_seconds", "Time from submission to the first admission.",
			prometheus.ExponentialBuckets(1, 2, 14), "tenant"),
		// 5 s to 10 min. Node loss is about 80 s of detection plus 10 s of backoff.
		recovTime: hist("nexus_recovery_seconds", "Time from the end of a failed attempt to the start of the next one.",
			[]float64{5, 10, 15, 20, 30, 45, 60, 90, 120, 180, 300, 600}, "reason"),
		// 1 µs to ~16 ms.
		policyDur: hist("nexus_policy_duration_seconds", "Time spent in the policy code per admission cycle.",
			prometheus.ExponentialBuckets(1e-6, 2, 15), "policy"),
		// 1 ms to ~16 s. Dominated by API reads.
		cycleDur: hist("nexus_admission_cycle_seconds", "Duration of a whole admission cycle, API calls included.",
			prometheus.ExponentialBuckets(1e-3, 2, 15), "policy"),
		cluster: newClusterCollector(),
	}
	reg.MustRegister(m.submitted, m.finished, m.failed, m.recovery, m.decisions,
		m.queueWait, m.recovTime, m.policyDur, m.cycleDur, m.cluster)
	return m
}

// Transition records what changed between two versions of an AIJob's
// status. Call it only after the new status was written successfully: a
// write that lost an optimistic-lock race is retried, and counting it
// before the write would count it twice.
func (m *Metrics) Transition(tenant string, before, after *v1alpha1.AIJobStatus, wt v1alpha1.WorkloadType) {
	if m == nil {
		return
	}
	if before.Phase == "" && after.Phase != "" {
		m.submitted.WithLabelValues(tenant, string(wt)).Inc()
	}
	if !before.Phase.Terminal() && after.Phase.Terminal() {
		m.finished.WithLabelValues(tenant, string(wt), string(after.Phase)).Inc()
	}
	for i := range after.Attempts {
		a := &after.Attempts[i]
		old := attempt(before, a.Index)
		if a.Result == "Failed" && (old == nil || old.Result != "Failed") {
			m.failed.WithLabelValues(tenant, a.Reason).Inc()
		}
		if prev := attempt(after, a.Index-1); prev != nil && prev.EndTime != nil &&
			a.StartTime != nil && (old == nil || old.StartTime == nil) {
			if d := a.StartTime.Sub(prev.EndTime.Time); d >= 0 {
				m.recovTime.WithLabelValues(prev.Reason).Observe(d.Seconds())
			}
		}
	}
	if before.Attempt > 0 && after.Attempt > before.Attempt {
		reason := ""
		if prev := attempt(after, after.Attempt-1); prev != nil {
			reason = prev.Reason
		}
		m.recovery.WithLabelValues(ActionRetry, reason).Inc()
	}
}

func attempt(st *v1alpha1.AIJobStatus, index int32) *v1alpha1.AttemptStatus {
	for i := range st.Attempts {
		if st.Attempts[i].Index == index {
			return &st.Attempts[i]
		}
	}
	return nil
}

// Recovery counts one recovery action other than a retry.
func (m *Metrics) Recovery(action string) {
	if m != nil {
		m.recovery.WithLabelValues(action, "").Inc()
	}
}

// Decision counts one admission decision that was written to a job. For a
// first admission it also records the time the job spent in the queue.
func (m *Metrics) Decision(policy, tenant string, reason reasons.Code, firstAttempt bool, waited time.Duration) {
	if m == nil {
		return
	}
	m.decisions.WithLabelValues(policy, string(reason)).Inc()
	if reason == reasons.Admitted && firstAttempt && waited >= 0 {
		m.queueWait.WithLabelValues(tenant).Observe(waited.Seconds())
	}
}

// Cycle records how long an admission cycle took.
func (m *Metrics) Cycle(policy string, policyTime, total time.Duration) {
	if m == nil {
		return
	}
	m.policyDur.WithLabelValues(policy).Observe(policyTime.Seconds())
	m.cycleDur.WithLabelValues(policy).Observe(total.Seconds())
}

// PhaseCount is the number of jobs a tenant has in one phase.
type PhaseCount struct {
	Tenant string
	Phase  v1alpha1.AIJobPhase
}

// Cluster replaces the state behind the gauges.
func (m *Metrics) Cluster(s model.Snapshot, jobs map[PhaseCount]int) {
	if m == nil {
		return
	}
	// The snapshot's maps are owned by the admission cycle; copy them.
	c := clusterState{jobs: maps.Clone(jobs)}
	for _, n := range s.Nodes {
		c.nodes = append(c.nodes, usage{n.Name, maps.Clone(n.Allocated), maps.Clone(n.Allocatable)})
	}
	for id, t := range s.Tenants {
		c.tenants = append(c.tenants, usage{string(id), maps.Clone(t.Used), maps.Clone(t.Quota)})
	}
	m.cluster.set(c)
}

type usage struct {
	name        string
	used, total model.ResourceList
}

type clusterState struct {
	jobs    map[PhaseCount]int
	nodes   []usage
	tenants []usage
}

// clusterCollector builds its gauges from the latest admission cycle at
// scrape time. With ordinary gauges, a tenant or phase that disappears
// would keep its last value forever; here it simply is not emitted.
type clusterCollector struct {
	mu    sync.Mutex
	state clusterState

	jobs, nodeAlloc, nodeCap, tenantUsed, tenantQuota *prometheus.Desc
}

func newClusterCollector() *clusterCollector {
	d := func(name, help string, labels ...string) *prometheus.Desc {
		return prometheus.NewDesc(name, help, labels, nil)
	}
	return &clusterCollector{
		jobs:        d("nexus_jobs", "AIJobs by phase.", "tenant", "phase"),
		nodeAlloc:   d("nexus_node_allocated", "Resources reserved on a node (cpu in cores, memory in bytes, gpu in devices).", "node", "resource"),
		nodeCap:     d("nexus_node_allocatable", "Resources a node offers.", "node", "resource"),
		tenantUsed:  d("nexus_tenant_used", "Resources held by a tenant's admitted jobs.", "tenant", "resource"),
		tenantQuota: d("nexus_tenant_quota", "A tenant's quota.", "tenant", "resource"),
	}
}

func (c *clusterCollector) set(s clusterState) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.state = s
}

// Describe implements prometheus.Collector.
func (c *clusterCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{c.jobs, c.nodeAlloc, c.nodeCap, c.tenantUsed, c.tenantQuota} {
		ch <- d
	}
}

// Collect implements prometheus.Collector.
func (c *clusterCollector) Collect(ch chan<- prometheus.Metric) {
	c.mu.Lock()
	s := c.state
	c.mu.Unlock()
	gauge := func(d *prometheus.Desc, v float64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v, labels...)
	}
	for k, n := range s.jobs {
		gauge(c.jobs, float64(n), k.Tenant, string(k.Phase))
	}
	emit := func(us []usage, used, total *prometheus.Desc) {
		for _, u := range us {
			for r, q := range u.total {
				name, scale := resourceLabel(r)
				gauge(total, float64(q)*scale, u.name, name)
				gauge(used, float64(u.used[r])*scale, u.name, name)
			}
		}
	}
	emit(s.nodes, c.nodeAlloc, c.nodeCap)
	emit(s.tenants, c.tenantUsed, c.tenantQuota)
}

// resourceLabel maps a model resource to its label and the factor that
// converts model units to Prometheus base units (cores, bytes, devices).
func resourceLabel(r model.ResourceName) (string, float64) {
	switch r {
	case model.CPU:
		return "cpu", 0.001
	case model.Memory:
		return "memory", 1
	default:
		return "gpu", 1
	}
}
