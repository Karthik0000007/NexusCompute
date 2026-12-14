package explain

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/Karthik0000007/NexusCompute/api/v1alpha1"
	"github.com/Karthik0000007/NexusCompute/internal/i18n"
	"github.com/Karthik0000007/NexusCompute/internal/reasons"
)

var update = flag.Bool("update", false, "rewrite golden files")

var (
	now       = time.Date(2026, 12, 15, 10, 5, 0, 0, time.UTC)
	evaluated = metav1.NewTime(now.Add(-150 * time.Second))
	gpu       = "sim.karthik0000007.github.io/gpu"
)

func i32(v int32) *int32 { return &v }

func baseJob() *v1alpha1.AIJob {
	return &v1alpha1.AIJob{
		ObjectMeta: metav1.ObjectMeta{Namespace: "tenant-research-a", Name: "train-cnn"},
		Spec: v1alpha1.AIJobSpec{
			WorkloadType: v1alpha1.Training,
			Scheduling:   v1alpha1.SchedulingSpec{MaxRetries: i32(3)},
		},
	}
}

func queued(reason reasons.Code, adm v1alpha1.AdmissionStatus) *v1alpha1.AIJob {
	j := baseJob()
	j.Status.Phase, j.Status.Attempt = v1alpha1.PhaseQueued, 1
	adm.Reason, adm.Policy, adm.Attempt, adm.EvaluatedAt = string(reason), "fifo", 1, evaluated
	j.Status.Admission = &adm
	return j
}

func failedAttempt(index int32, node, reason string) v1alpha1.AttemptStatus {
	return v1alpha1.AttemptStatus{
		Index: index, JobName: "train-cnn-a" + string(rune('0'+index)), Node: node,
		Result: "Failed", Reason: reason, ResumedFromEpoch: i32(0), LastEpoch: i32(3),
	}
}

func backoff(reason reasons.Code) *v1alpha1.AIJob {
	j := baseJob()
	j.Status.Phase, j.Status.Attempt = v1alpha1.PhaseBackoffWaiting, 1
	j.Status.Attempts = []v1alpha1.AttemptStatus{failedAttempt(1, "nexus-worker", string(reason))}
	t := metav1.NewTime(now.Add(40 * time.Second))
	j.Status.NextRetryAt = &t
	return j
}

// fixtures holds one AIJob per reason code, built so that explain shows
// that code. TestGolden fails if a code has no fixture.
func fixtures() map[reasons.Code]*v1alpha1.AIJob {
	f := map[reasons.Code]*v1alpha1.AIJob{}

	adm := queued(reasons.Admitted, v1alpha1.AdmissionStatus{Node: "nexus-worker", QueuePosition: 1})
	adm.Status.Phase = v1alpha1.PhaseRunning
	adm.Status.Attempts = []v1alpha1.AttemptStatus{{Index: 1, JobName: "train-cnn-a1", Node: "nexus-worker", Result: "Running"}}
	f[reasons.Admitted] = adm

	f[reasons.InsufficientQuota] = queued(reasons.InsufficientQuota, v1alpha1.AdmissionStatus{Resource: gpu, Requested: 2, Available: 0, QueuePosition: 2})
	f[reasons.NoFittingNode] = queued(reasons.NoFittingNode, v1alpha1.AdmissionStatus{Resource: "memory", Requested: 8 << 30, Available: 3 << 30, QueuePosition: 1})
	f[reasons.WaitingBehindHead] = queued(reasons.WaitingBehindHead, v1alpha1.AdmissionStatus{QueuePosition: 3})
	f[reasons.AcceleratorUnknown] = queued(reasons.AcceleratorUnknown, v1alpha1.AdmissionStatus{Resource: "example.com/tpu", QueuePosition: 1})

	f[reasons.BackoffWaiting] = backoff(reasons.PodFailed)
	f[reasons.PodFailed] = backoff(reasons.PodFailed)
	f[reasons.NodeLost] = backoff(reasons.NodeLost)
	f[reasons.PlacementRejected] = backoff(reasons.PlacementRejected)

	dl := baseJob()
	dl.Status.Phase, dl.Status.Attempt = v1alpha1.PhaseFailed, 1
	dl.Status.Attempts = []v1alpha1.AttemptStatus{failedAttempt(1, "nexus-worker2", string(reasons.DeadlineExceeded))}
	f[reasons.DeadlineExceeded] = dl

	ex := baseJob()
	ex.Spec.Scheduling.MaxRetries = i32(1)
	ex.Status.Phase, ex.Status.Attempt = v1alpha1.PhaseExhausted, 2
	ex.Status.Attempts = []v1alpha1.AttemptStatus{
		failedAttempt(1, "nexus-worker", string(reasons.NodeLost)),
		failedAttempt(2, "nexus-worker2", string(reasons.PodFailed)),
	}
	f[reasons.RetriesExhausted] = ex

	ca := baseJob()
	ca.Status.Phase, ca.Status.Attempt = v1alpha1.PhaseCancelled, 1
	ca.Status.Attempts = []v1alpha1.AttemptStatus{{Index: 1, JobName: "train-cnn-a1", Node: "nexus-worker", Result: "Failed", Reason: string(reasons.Cancelled)}}
	f[reasons.Cancelled] = ca

	ok := baseJob()
	ok.Status.Phase, ok.Status.Attempt = v1alpha1.PhaseSucceeded, 2
	ok.Status.Attempts = []v1alpha1.AttemptStatus{
		failedAttempt(1, "nexus-worker", string(reasons.NodeLost)),
		{Index: 2, JobName: "train-cnn-a2", Node: "nexus-worker2", Result: "Succeeded", Reason: string(reasons.Succeeded), ResumedFromEpoch: i32(3), LastEpoch: i32(5)},
	}
	f[reasons.Succeeded] = ok
	return f
}

// TestGolden renders every reason code in every language and compares the
// output with testdata/golden/<Code>.<lang>.txt. Run with -update to
// rewrite the files, then review the diff by eye.
func TestGolden(t *testing.T) {
	c := i18n.MustLoad()
	fx := fixtures()
	none := func(string) string { return "" }
	for _, code := range reasons.All() {
		job, ok := fx[code]
		if !ok {
			t.Errorf("no explain fixture for reason %s", code)
			continue
		}
		for _, l := range i18n.Langs() {
			t.Run(string(code)+"."+string(l), func(t *testing.T) {
				got, err := Explain(c, l, job, now, i18n.Location(l, none))
				if err != nil {
					t.Fatal(err)
				}
				// The output must contain this code's sentence, not just
				// any report.
				main, last := Reasons(job)
				if main != code && last != code {
					t.Fatalf("fixture for %s shows %s / %s", code, main, last)
				}
				path := filepath.Join("testdata", "golden", string(code)+"."+string(l)+".txt")
				if *update {
					if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
						t.Fatal(err)
					}
					return
				}
				want, err := os.ReadFile(path)
				if err != nil {
					t.Fatalf("%v (run go test ./internal/explain -update)", err)
				}
				if got != string(want) {
					t.Errorf("output differs from %s\n--- got\n%s--- want\n%s", path, got, want)
				}
			})
		}
	}
}

func TestJapaneseOutputHasNoEnglishSentences(t *testing.T) {
	c := i18n.MustLoad()
	none := func(string) string { return "" }
	for code, job := range fixtures() {
		got, err := Explain(c, i18n.JA, job, now, i18n.Location(i18n.JA, none))
		if err != nil {
			t.Fatal(err)
		}
		for _, english := range []string{"Waiting", "Attempt", "Phase", "Why", "retry", "failed"} {
			if strings.Contains(got, english) {
				t.Errorf("%s: ja output contains %q:\n%s", code, english, got)
			}
		}
	}
}

func TestStatusWithoutPhase(t *testing.T) {
	c := i18n.MustLoad()
	got, err := Explain(c, i18n.EN, baseJob(), now, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "Not seen by the controller yet") {
		t.Fatalf("got %q", got)
	}
}
