package records

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	v1alpha1 "github.com/Karthik0000007/NexusCompute/api/v1alpha1"
)

func i32(v int32) *int32 { return &v }

func job() *v1alpha1.AIJob {
	return &v1alpha1.AIJob{
		ObjectMeta: metav1.ObjectMeta{Namespace: "tenant-research-a", Name: "train", UID: types.UID("uid-1"),
			Annotations: map[string]string{v1alpha1.AnnotationUserID: "u-42"}},
		Spec: v1alpha1.AIJobSpec{
			WorkloadType: v1alpha1.Training, Image: "nexus-train:dev", Command: []string{"python", "train.py"},
			Experiment: &v1alpha1.ExperimentSpec{Name: "cnn", CommitSHA: "0123456", Config: map[string]string{"lr": "0.01"}},
		},
	}
}

func attempt() *v1alpha1.AttemptStatus {
	start, end := metav1.NewTime(time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)), metav1.NewTime(time.Date(2026, 12, 16, 1, 5, 0, 0, time.UTC))
	return &v1alpha1.AttemptStatus{Index: 2, JobName: "train-a2", Node: "nexus-worker2", Result: "Succeeded", Reason: "Succeeded",
		StartTime: &start, EndTime: &end, ResumedFromEpoch: i32(3), LastEpoch: i32(5),
		Metrics: map[string]string{"test_accuracy": "0.41", "bad": "n/a"}, ImageID: "sha256:abc"}
}

func TestFromStatus(t *testing.T) {
	r := FromStatus(job(), attempt(), "research-a", "train-uid-1")
	if r.AIJobUID != "uid-1" || r.Attempt != 2 || r.TenantID != "research-a" || r.UserID != "u-42" || r.CommitSHA != "0123456" {
		t.Fatalf("%+v", r)
	}
	if r.Metrics["test_accuracy"] != 0.41 || len(r.Metrics) != 1 {
		t.Fatalf("metrics %v (non-numbers must be dropped)", r.Metrics)
	}
	if r.ImageDigest != "sha256:abc" || *r.LastEpoch != 5 || r.EndedAt.Sub(*r.StartedAt) != 5*time.Minute {
		t.Fatalf("%+v", r)
	}
}

func TestConfigHash(t *testing.T) {
	a, b := job(), job()
	if ConfigHash(&a.Spec) != ConfigHash(&b.Spec) {
		t.Fatal("same spec, different hash")
	}
	b.Spec.Experiment.CommitSHA = "fedcba9" // the commit is recorded separately
	if ConfigHash(&a.Spec) != ConfigHash(&b.Spec) {
		t.Fatal("commit SHA must not change the config hash")
	}
	b.Spec.Experiment.Config["lr"] = "0.1"
	if ConfigHash(&a.Spec) == ConfigHash(&b.Spec) {
		t.Fatal("config change must change the hash")
	}
	if len(ConfigHash(&a.Spec)) != 64 {
		t.Fatal("want hex sha256")
	}
}

// testStore runs the Store contract against an implementation.
func testStore(t *testing.T, s Store) {
	ctx := context.Background()
	r := FromStatus(job(), attempt(), "research-a", "")
	r.AIJobUID = "uid-" + time.Now().Format("150405.000000000")
	if err := s.UpsertAttempt(ctx, r); err != nil {
		t.Fatal(err)
	}
	r.Metrics["test_accuracy"] = 0.5
	if err := s.UpsertAttempt(ctx, r); err != nil { // same key: update, not a second row
		t.Fatal(err)
	}
	first := r
	first.Attempt = 1
	if err := s.UpsertAttempt(ctx, first); err != nil {
		t.Fatal(err)
	}
	got, err := s.ListByJob(ctx, r.AIJobUID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Attempt != 1 || got[1].Attempt != 2 || got[1].Metrics["test_accuracy"] != 0.5 {
		t.Fatalf("%+v", got)
	}
}

func TestMemoryStore(t *testing.T) {
	testStore(t, NewMemory())
	m := NewMemory()
	m.Fail = errors.New("down")
	if err := m.UpsertAttempt(context.Background(), AttemptRecord{}); err == nil {
		t.Fatal("Fail not honoured")
	}
}

// TestPostgresStore runs against a real database when NEXUS_TEST_PG_DSN is
// set (make e2e forwards the kind PostgreSQL); otherwise it is skipped.
func TestPostgresStore(t *testing.T) {
	dsn := os.Getenv("NEXUS_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("NEXUS_TEST_PG_DSN not set")
	}
	p, err := OpenPostgres(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	testStore(t, p)
}
