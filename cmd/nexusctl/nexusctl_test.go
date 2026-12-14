package main

import (
	"bytes"
	"context"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/Karthik0000007/NexusCompute/api/v1alpha1"
)

var update = flag.Bool("update", false, "rewrite golden files")

const ns = "tenant-research-a"

var (
	now = time.Date(2026, 12, 15, 10, 5, 0, 0, time.UTC)
	gpu = "sim.karthik0000007.github.io/gpu"
)

func ago(d time.Duration) metav1.Time { return metav1.NewTime(now.Add(-d)) }

func fixtureJobs() []client.Object {
	running := &v1alpha1.AIJob{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "sleep-a", CreationTimestamp: ago(3 * time.Minute)},
		Spec:       v1alpha1.AIJobSpec{WorkloadType: v1alpha1.Training, Image: "busybox:1.37"},
		Status: v1alpha1.AIJobStatus{
			Phase: v1alpha1.PhaseRunning, Attempt: 1,
			Admission: &v1alpha1.AdmissionStatus{Reason: "Admitted", Node: "nexus-worker2", Policy: "fifo", Attempt: 1, QueuePosition: 1, EvaluatedAt: ago(170 * time.Second)},
			Attempts:  []v1alpha1.AttemptStatus{{Index: 1, JobName: "sleep-a-a1", Node: "nexus-worker2", Result: "Running"}},
		},
	}
	queued := &v1alpha1.AIJob{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "sleep-b", CreationTimestamp: ago(3 * time.Minute)},
		Spec:       v1alpha1.AIJobSpec{WorkloadType: v1alpha1.Training, Image: "busybox:1.37"},
		Status: v1alpha1.AIJobStatus{
			Phase: v1alpha1.PhaseQueued, Attempt: 1,
			Admission: &v1alpha1.AdmissionStatus{Reason: "InsufficientQuota", Resource: gpu, Requested: 2, Available: 0, Policy: "fifo", Attempt: 1, QueuePosition: 1, EvaluatedAt: ago(170 * time.Second)},
		},
	}
	retry := int32(1)
	done := &v1alpha1.AIJob{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "train-old", CreationTimestamp: ago(2 * time.Hour)},
		Spec:       v1alpha1.AIJobSpec{WorkloadType: v1alpha1.Training, Image: "nexus-train:dev", Scheduling: v1alpha1.SchedulingSpec{MaxRetries: &retry}},
		Status: v1alpha1.AIJobStatus{
			Phase: v1alpha1.PhaseSucceeded, Attempt: 2,
			Attempts: []v1alpha1.AttemptStatus{
				{Index: 1, JobName: "train-old-a1", Node: "nexus-worker", Result: "Failed", Reason: "NodeLost"},
				{Index: 2, JobName: "train-old-a2", Node: "nexus-worker2", Result: "Succeeded", Reason: "Succeeded"},
			},
		},
	}
	other := &v1alpha1.AIJob{
		ObjectMeta: metav1.ObjectMeta{Namespace: "tenant-research-b", Name: "fresh", CreationTimestamp: ago(5 * time.Second)},
		Spec:       v1alpha1.AIJobSpec{WorkloadType: v1alpha1.BatchInference, Image: "nexus-batch:dev"},
	}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "sleep-a-a1-xyz", Labels: map[string]string{
		v1alpha1.LabelAIJob: "sleep-a", v1alpha1.LabelAttempt: "1",
	}}}
	return []client.Object{running, queued, done, other, pod}
}

// run executes nexusctl with args against fake clients and returns stdout
// and the error, exactly as a user would see them.
func run(t *testing.T, c client.Client, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	a := &app{
		out: &out, errOut: &out, now: func() time.Time { return now },
		getenv: func(string) string { return "" },
		head:   func() string { return "0123456789abcdef0123456789abcdef01234567" },
		newClients: func(string, string) (*clients, error) {
			return &clients{ctrl: c, kube: kubefake.NewClientset(), namespace: "default"}, nil
		},
	}
	root := a.rootCmd()
	root.SetArgs(args)
	err := root.ExecuteContext(context.Background())
	return out.String(), err
}

func newFake(t *testing.T) client.Client {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(fixtureJobs()...).WithStatusSubresource(&v1alpha1.AIJob{}).Build()
}

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", "golden", name+".txt")
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test ./cmd/nexusctl -update)", err)
	}
	if got != string(want) {
		t.Errorf("%s differs\n--- got\n%s--- want\n%s", path, got, want)
	}
}

// TestSnapshots runs each command in both languages and compares the
// output with testdata/golden/<case>.<lang>.txt.
func TestSnapshots(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"get", []string{"get", "-n", ns}},
		{"get-all", []string{"get", "-A"}},
		{"get-empty", []string{"get", "-n", "tenant-research-c"}},
		{"explain-queued", []string{"explain", "sleep-b", "-n", ns}},
		{"explain-succeeded", []string{"explain", "train-old", "-n", ns}},
		{"cancel", []string{"cancel", "sleep-a", "-n", ns}},
		{"cancel-finished", []string{"cancel", "train-old", "-n", ns}},
		{"submit", []string{"submit", "-f", "testdata/submit.yaml", "-n", "tenant-research-b"}},
		{"not-found", []string{"explain", "nope", "-n", ns}},
		{"rerun", []string{"rerun", "train-old", "-n", ns}},
	}
	for _, tc := range cases {
		for _, lang := range []string{"en", "ja"} {
			t.Run(tc.name+"."+lang, func(t *testing.T) {
				out, err := run(t, newFake(t), append(tc.args, "--lang", lang)...)
				if err != nil {
					out += "error: " + err.Error() + "\n"
				}
				golden(t, tc.name+"."+lang, out)
			})
		}
	}
}

func TestSubmitKeepsDefaultsServerSideAndRecordsCommit(t *testing.T) {
	c := newFake(t)
	if _, err := run(t, c, "submit", "-f", "testdata/submit.yaml", "-n", "tenant-research-b", "--user-id", "u-123"); err != nil {
		t.Fatal(err)
	}
	var aj v1alpha1.AIJob
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: "tenant-research-b", Name: "train-cnn"}, &aj); err != nil {
		t.Fatal(err)
	}
	if aj.Spec.Scheduling.MaxRetries != nil || aj.Spec.Resources.CPU != nil {
		t.Error("submit sent fields the file left out; the server defaults must apply")
	}
	if aj.Spec.Experiment == nil || aj.Spec.Experiment.CommitSHA != "0123456789abcdef0123456789abcdef01234567" {
		t.Errorf("commit SHA not recorded: %+v", aj.Spec.Experiment)
	}
	if aj.Annotations[v1alpha1.AnnotationUserID] != "u-123" {
		t.Errorf("user ID annotation: %v", aj.Annotations)
	}
	var batch v1alpha1.AIJob
	_ = c.Get(context.Background(), client.ObjectKey{Namespace: "tenant-research-b", Name: "classify-ja"}, &batch)
	if batch.Spec.Experiment != nil {
		t.Error("no experiment section must be invented")
	}
}

func TestRerunCopiesSpecNotStatus(t *testing.T) {
	c := newFake(t)
	if _, err := run(t, c, "rerun", "train-old", "-n", ns); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, c, "rerun", "train-old", "-n", ns); err != nil { // picks the next free name
		t.Fatal(err)
	}
	var r2, r3 v1alpha1.AIJob
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: "train-old-r2"}, &r2); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: "train-old-r3"}, &r3); err != nil {
		t.Fatal(err)
	}
	if r2.Annotations[v1alpha1.AnnotationRerunOf] != "train-old" || r2.Status.Phase != "" || *r2.Spec.Scheduling.MaxRetries != 1 || r2.Spec.Image != "nexus-train:dev" {
		t.Fatalf("rerun %+v", r2)
	}
}

func TestCancelSetsSpecCancel(t *testing.T) {
	c := newFake(t)
	if _, err := run(t, c, "cancel", "sleep-a", "-n", ns); err != nil {
		t.Fatal(err)
	}
	var aj v1alpha1.AIJob
	_ = c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: "sleep-a"}, &aj)
	if !aj.Spec.Cancel {
		t.Fatal("spec.cancel not set")
	}
}

func TestLogsStreamsThePodOfTheAttempt(t *testing.T) {
	out, err := run(t, newFake(t), "logs", "sleep-a", "-n", ns)
	if err != nil {
		t.Fatal(err)
	}
	// The fake clientset answers every log request with "fake logs".
	if out != "fake logs" {
		t.Fatalf("got %q", out)
	}
	_, err = run(t, newFake(t), "logs", "sleep-b", "-n", ns, "--lang", "ja")
	if err == nil || !strings.Contains(err.Error(), "Pod が見つかりません") {
		t.Fatalf("want localized no-Pod error, got %v", err)
	}
}

func TestBadLang(t *testing.T) {
	if _, err := run(t, newFake(t), "get", "--lang", "fr"); err == nil {
		t.Fatal("unsupported --lang accepted")
	}
}

func TestDisplayWidth(t *testing.T) {
	if got := displayWidth("名前"); got != 4 {
		t.Fatalf("名前 = %d, want 4", got)
	}
	if got := displayWidth("NAME"); got != 4 {
		t.Fatalf("NAME = %d", got)
	}
}
