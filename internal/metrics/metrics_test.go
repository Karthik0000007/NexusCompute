package metrics

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/Karthik0000007/NexusCompute/api/v1alpha1"
	"github.com/Karthik0000007/NexusCompute/internal/reasons"
	"github.com/Karthik0000007/NexusCompute/internal/scheduler/model"
)

func at(sec int) *metav1.Time {
	t := metav1.NewTime(time.Date(2026, 12, 15, 0, 0, sec, 0, time.UTC))
	return &t
}

// exercise drives every metric once, with a job whose name and user must
// never show up in the output.
func exercise(m *Metrics) {
	empty := v1alpha1.AIJobStatus{}
	queued := v1alpha1.AIJobStatus{Phase: v1alpha1.PhaseQueued, Attempt: 1}
	a1 := v1alpha1.AttemptStatus{Index: 1, JobName: "secret-job-a1", Node: "n1", Result: "Failed", Reason: "NodeLost", StartTime: at(0), EndTime: at(10)}
	failed := v1alpha1.AIJobStatus{Phase: v1alpha1.PhaseBackoffWaiting, Attempt: 1, Attempts: []v1alpha1.AttemptStatus{a1}}
	requeued := *failed.DeepCopy()
	requeued.Phase, requeued.Attempt = v1alpha1.PhaseQueued, 2
	running := *requeued.DeepCopy()
	running.Phase = v1alpha1.PhaseRunning
	running.Attempts = append(running.Attempts, v1alpha1.AttemptStatus{Index: 2, JobName: "secret-job-a2", Result: "Running", StartTime: at(40)})
	done := *running.DeepCopy()
	done.Phase = v1alpha1.PhaseSucceeded
	done.Attempts[1].Result, done.Attempts[1].Reason = "Succeeded", "Succeeded"

	steps := []v1alpha1.AIJobStatus{empty, queued, failed, requeued, running, done, done}
	for i := 1; i < len(steps); i++ {
		m.Transition("research-a", &steps[i-1], &steps[i], v1alpha1.Training)
	}
	m.Recovery(ActionReap)
	m.Recovery(ActionStaleSkip)
	m.Decision("fifo", "research-a", reasons.Admitted, true, 3*time.Second)
	m.Cycle("fifo", 10*time.Microsecond, 20*time.Millisecond)
	m.Cluster(model.Snapshot{
		Nodes:   []model.Node{{Name: "n1", Allocatable: model.ResourceList{model.CPU: 4000, "x/gpu": 4}, Allocated: model.ResourceList{model.CPU: 500, "x/gpu": 1}}},
		Tenants: map[model.TenantID]model.Tenant{"research-a": {ID: "research-a", Quota: model.ResourceList{"x/gpu": 2}, Used: model.ResourceList{"x/gpu": 1}}},
	}, map[PhaseCount]int{{Tenant: "research-a", Phase: v1alpha1.PhaseRunning}: 1})
}

func TestTransitionCounts(t *testing.T) {
	reg := prometheus.NewRegistry()
	exercise(New(reg))
	want := `
# HELP nexus_attempts_failed_total Attempts that ended in failure, by reason code.
# TYPE nexus_attempts_failed_total counter
nexus_attempts_failed_total{reason="NodeLost",tenant="research-a"} 1
# HELP nexus_jobs_finished_total AIJobs that reached a final phase.
# TYPE nexus_jobs_finished_total counter
nexus_jobs_finished_total{phase="Succeeded",tenant="research-a",workload_type="Training"} 1
# HELP nexus_jobs_submitted_total AIJobs accepted into the queue.
# TYPE nexus_jobs_submitted_total counter
nexus_jobs_submitted_total{tenant="research-a",workload_type="Training"} 1
# HELP nexus_node_allocated Resources reserved on a node (cpu in cores, memory in bytes, gpu in devices).
# TYPE nexus_node_allocated gauge
nexus_node_allocated{node="n1",resource="cpu"} 0.5
nexus_node_allocated{node="n1",resource="gpu"} 1
# HELP nexus_recovery_actions_total Actions the controller took to recover.
# TYPE nexus_recovery_actions_total counter
nexus_recovery_actions_total{action="reap",reason=""} 1
nexus_recovery_actions_total{action="retry",reason="NodeLost"} 1
nexus_recovery_actions_total{action="stale_view_skipped",reason=""} 1
`
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want), "nexus_attempts_failed_total", "nexus_jobs_finished_total",
		"nexus_jobs_submitted_total", "nexus_node_allocated", "nexus_recovery_actions_total"); err != nil {
		t.Fatal(err)
	}
	// The second attempt started 30 s after the first one ended.
	mfs, _ := reg.Gather()
	for _, mf := range mfs {
		if mf.GetName() == "nexus_recovery_seconds" {
			if h := mf.Metric[0].GetHistogram(); h.GetSampleCount() != 1 || h.GetSampleSum() != 30 {
				t.Fatalf("recovery histogram %v", h)
			}
		}
	}
}

// Every metric uses only allowed label names, and no label value carries a
// job name.
func TestLabelsAreLowCardinality(t *testing.T) {
	reg := prometheus.NewRegistry()
	exercise(New(reg))
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	if len(mfs) < 14 {
		t.Fatalf("only %d metric families gathered; exercise() must cover all of them", len(mfs))
	}
	for _, mf := range mfs {
		for _, metric := range mf.Metric {
			for _, l := range metric.Label {
				if !slices.Contains(AllowedLabels, l.GetName()) {
					t.Errorf("%s: label %q is not allowed", mf.GetName(), l.GetName())
				}
				if strings.Contains(l.GetValue(), "secret-job") {
					t.Errorf("%s: label %s carries a job name: %q", mf.GetName(), l.GetName(), l.GetValue())
				}
			}
		}
	}
}

// A tenant or phase that disappears must not leave a stale series behind.
func TestClusterGaugesDropOldSeries(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := New(reg)
	m.Cluster(model.Snapshot{}, map[PhaseCount]int{{Tenant: "a", Phase: v1alpha1.PhaseQueued}: 3})
	m.Cluster(model.Snapshot{}, map[PhaseCount]int{{Tenant: "b", Phase: v1alpha1.PhaseRunning}: 1})
	want := `
# HELP nexus_jobs AIJobs by phase.
# TYPE nexus_jobs gauge
nexus_jobs{phase="Running",tenant="b"} 1
`
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want), "nexus_jobs"); err != nil {
		t.Fatal(err)
	}
}

func TestNilMetricsIsANoOp(t *testing.T) {
	var m *Metrics
	exercise(m)
}
