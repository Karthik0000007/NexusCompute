package admission

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1alpha1 "github.com/Karthik0000007/NexusCompute/api/v1alpha1"
	"github.com/Karthik0000007/NexusCompute/internal/accelerator"
	"github.com/Karthik0000007/NexusCompute/internal/reasons"
	"github.com/Karthik0000007/NexusCompute/internal/scheduler/model"
	"github.com/Karthik0000007/NexusCompute/internal/scheduler/policy"
)

const gpu = accelerator.SimulatedGPU

var (
	t0     = time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC)
	accels = []accelerator.Accelerator{accelerator.Simulated{}}
)

func testScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return s
}

func node(name string, gpus int64, ready bool, taints ...corev1.Taint) *corev1.Node {
	st := corev1.ConditionTrue
	if !ready {
		st = corev1.ConditionUnknown
	}
	n := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec:       corev1.NodeSpec{Taints: taints},
		Status: corev1.NodeStatus{
			Allocatable: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("12"),
				corev1.ResourceMemory: resource.MustParse("7Gi"),
			},
			Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: st}},
		},
	}
	if gpus > 0 {
		n.Status.Allocatable[gpu] = *resource.NewQuantity(gpus, resource.DecimalSI)
	}
	return n
}

func queue(name string, gpus int64) *v1alpha1.TenantQueue {
	return &v1alpha1.TenantQueue{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: v1alpha1.TenantQueueSpec{Weight: 1, Quota: corev1.ResourceList{
			gpu: *resource.NewQuantity(gpus, resource.DecimalSI),
		}},
	}
}

func aijob(ns, name string, gpus int32, created time.Time) *v1alpha1.AIJob {
	aj := &v1alpha1.AIJob{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, CreationTimestamp: metav1.NewTime(created)},
		Spec: v1alpha1.AIJobSpec{
			WorkloadType: v1alpha1.Training,
			Image:        "busybox:1.37",
			Resources: v1alpha1.JobResources{
				CPU:    ptrQ(resource.MustParse("100m")),
				Memory: ptrQ(resource.MustParse("64Mi")),
			},
			Scheduling: v1alpha1.SchedulingSpec{PriorityClass: "standard"},
		},
		Status: v1alpha1.AIJobStatus{Phase: v1alpha1.PhaseQueued, Attempt: 1},
	}
	if gpus > 0 {
		aj.Spec.Resources.Accelerator = &v1alpha1.AcceleratorRequest{Kind: "simulated", Count: gpus}
	}
	return aj
}

func admitted(aj *v1alpha1.AIJob, nodeName string, phase v1alpha1.AIJobPhase) *v1alpha1.AIJob {
	aj.Status.Phase = phase
	aj.Status.Admission = &v1alpha1.AdmissionStatus{Reason: string(reasons.Admitted), Node: nodeName, Policy: "fifo", Attempt: aj.Status.Attempt}
	return aj
}

func pod(ns, aijobName, attempt, nodeName string, gpus int64, phase corev1.PodPhase) *corev1.Pod {
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: aijobName + "-a" + attempt + "-x", Labels: map[string]string{}},
		Spec: corev1.PodSpec{NodeName: nodeName, Containers: []corev1.Container{{
			Name: "c",
			Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("64Mi")},
				Limits:   corev1.ResourceList{gpu: *resource.NewQuantity(gpus, resource.DecimalSI)},
			},
		}}},
		Status: corev1.PodStatus{Phase: phase},
	}
	if aijobName != "" {
		p.Labels[v1alpha1.LabelAIJob] = aijobName
		p.Labels[v1alpha1.LabelAttempt] = attempt
	}
	return p
}

func findNode(s model.Snapshot, name string) model.Node {
	for _, n := range s.Nodes {
		if n.Name == name {
			return n
		}
	}
	return model.Node{}
}

func TestBuildAccounting(t *testing.T) {
	ns := "tenant-research-a"
	running := admitted(aijob(ns, "running", 2, t0), "nexus-worker", v1alpha1.PhaseRunning)
	reservedJob := admitted(aijob(ns, "reserved", 1, t0.Add(time.Minute)), "nexus-worker2", v1alpha1.PhaseAdmitted)
	waiting := aijob(ns, "waiting", 1, t0.Add(2*time.Minute))
	backoff := aijob(ns, "backoff", 1, t0)
	backoff.Status.Phase = v1alpha1.PhaseBackoffWaiting
	retry := aijob(ns, "retry", 1, t0)
	retry.Status.Attempt = 2
	retry.Status.Attempts = []v1alpha1.AttemptStatus{{Index: 1, JobName: "retry-a1", Node: "nexus-worker", Reason: string(reasons.NodeLost)}}
	stray := aijob("default", "stray", 1, t0)
	done := admitted(aijob(ns, "done", 4, t0), "nexus-worker", v1alpha1.PhaseSucceeded)

	in := Inputs{
		Jobs:   []v1alpha1.AIJob{*running, *reservedJob, *waiting, *backoff, *retry, *stray, *done},
		Queues: []v1alpha1.TenantQueue{*queue("research-a", 4)},
		Nodes: []corev1.Node{
			*node("nexus-worker", 4, true), *node("nexus-worker2", 2, true),
			*node("nexus-control-plane", 0, true, corev1.Taint{Key: "node-role.kubernetes.io/control-plane", Effect: corev1.TaintEffectNoSchedule}),
		},
		Pods: []corev1.Pod{
			*pod(ns, "running", "1", "nexus-worker", 2, corev1.PodRunning),
			*pod(ns, "done", "1", "nexus-worker", 4, corev1.PodSucceeded), // terminated: ignored
			*pod("other", "", "", "nexus-worker2", 1, corev1.PodRunning),  // not ours, still counted
		},
	}
	s, pending := Build(in, t0.Add(time.Hour), accels)

	if got := findNode(s, "nexus-worker").Allocated[gpu]; got != 2 {
		t.Errorf("worker GPUs allocated = %d, want 2 (running Pod)", got)
	}
	if got := findNode(s, "nexus-worker2").Allocated[gpu]; got != 2 {
		t.Errorf("worker2 GPUs allocated = %d, want 2 (foreign Pod + reservation)", got)
	}
	if findNode(s, "nexus-control-plane").Ready {
		t.Error("tainted control-plane must not be schedulable")
	}
	if got := s.Tenants["research-a"].Used[gpu]; got != 3 {
		t.Errorf("tenant used = %d, want 3", got)
	}
	if q, ok := s.Tenants["default"].Quota[gpu]; !ok || q != 0 {
		t.Errorf("namespace without TenantQueue must get zero quota, got %v", s.Tenants["default"].Quota)
	}
	var ids []string
	for _, j := range s.Pending {
		ids = append(ids, string(j.ID))
	}
	want := "tenant-research-a/waiting,tenant-research-a/retry,default/stray"
	if strings.Join(ids, ",") != want {
		t.Errorf("pending = %v, want %s", ids, want)
	}
	if len(pending) != 3 {
		t.Errorf("pending index has %d entries", len(pending))
	}
	for _, j := range s.Pending {
		if j.ID == "tenant-research-a/retry" && (len(j.ExcludeNodes) != 1 || j.ExcludeNodes[0] != "nexus-worker") {
			t.Errorf("retry after NodeLost must exclude the lost node, got %v", j.ExcludeNodes)
		}
	}
}

func newLoop(t *testing.T, c client.Client, name string) *Loop {
	p, err := policy.Lookup(name)
	if err != nil {
		t.Fatal(err)
	}
	return &Loop{Reader: c, Writer: c, Policy: p, Accels: accels, Now: func() time.Time { return t0.Add(time.Hour) }}
}

// The M3 demo, as a unit test: quota 2 GPUs, two jobs of 2 GPUs each. One
// is admitted; the other waits with InsufficientQuota, and stays waiting
// on the next cycle (no double admission).
func TestQuotaAdmitsOneOfTwo(t *testing.T) {
	ns := "tenant-research-a"
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithObjects(node("nexus-worker", 4, true), node("nexus-worker2", 2, true), queue("research-a", 2),
			aijob(ns, "first", 2, t0), aijob(ns, "second", 2, t0.Add(time.Second))).
		WithStatusSubresource(&v1alpha1.AIJob{}).Build()
	var log bytes.Buffer
	l := newLoop(t, c, "fifo")
	l.Decisions = &log

	res, err := l.RunOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Pending != 2 || res.Admitted != 1 || res.Patched != 2 {
		t.Fatalf("cycle 1: %+v", res)
	}
	// Cycle 2 reads the first admission back: the first job now holds the
	// quota, so nothing more is admitted. The second job moves up to queue
	// position 1, which is the only rewrite.
	res, err = l.RunOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Pending != 1 || res.Admitted != 0 || res.Patched != 1 {
		t.Fatalf("cycle 2: %+v", res)
	}

	var first, second v1alpha1.AIJob
	_ = c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: "first"}, &first)
	_ = c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: "second"}, &second)
	if a := first.Status.Admission; a == nil || a.Reason != "Admitted" || a.Node != "nexus-worker" || a.Attempt != 1 {
		t.Fatalf("first: %+v", a)
	}
	a := second.Status.Admission
	if a == nil || a.Reason != "InsufficientQuota" || a.Resource != gpu || a.Requested != 2 || a.Available != 0 || a.QueuePosition != 1 {
		t.Fatalf("second: %+v", a)
	}

	// Once the reconciler marks the first job Running, the second still waits.
	first.Status.Phase = v1alpha1.PhaseRunning
	if err := c.Status().Update(context.Background(), &first); err != nil {
		t.Fatal(err)
	}
	if res, _ := l.RunOnce(context.Background()); res.Admitted != 0 || res.Pending != 1 || res.Patched != 0 {
		t.Fatalf("after running: %+v", res)
	}

	lines := strings.Split(strings.TrimSpace(log.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("decision log has %d lines, want 3:\n%s", len(lines), log.String())
	}
	var d decisionLine
	if err := json.Unmarshal([]byte(lines[0]), &d); err != nil {
		t.Fatal(err)
	}
	if d.Kind != "admission" || d.Seq != 1 || d.Job != ns+"/first" || !d.Admitted || d.Node != "nexus-worker" || d.Policy != "fifo" {
		t.Fatalf("decision line: %+v", d)
	}
}

func TestGPUMatchPinsToExactNode(t *testing.T) {
	ns := "tenant-research-a"
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithObjects(node("nexus-worker", 4, true), node("nexus-worker2", 2, true), queue("research-a", 8),
			aijob(ns, "two", 2, t0)).
		WithStatusSubresource(&v1alpha1.AIJob{}).Build()
	if _, err := newLoop(t, c, "gpu-match").RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	var aj v1alpha1.AIJob
	_ = c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: "two"}, &aj)
	if aj.Status.Admission.Node != "nexus-worker2" {
		t.Fatalf("gpu-match chose %s, want nexus-worker2 (free GPUs == request)", aj.Status.Admission.Node)
	}
}

func TestConflictDropsDecision(t *testing.T) {
	ns := "tenant-research-a"
	c := fake.NewClientBuilder().WithScheme(testScheme(t)).
		WithObjects(node("nexus-worker", 4, true), queue("research-a", 4), aijob(ns, "j", 1, t0)).
		WithStatusSubresource(&v1alpha1.AIJob{}).
		WithInterceptorFuncs(interceptor.Funcs{
			SubResourcePatch: func(ctx context.Context, c client.Client, sub string, obj client.Object, p client.Patch, opts ...client.SubResourcePatchOption) error {
				return apierrors.NewConflict(schema.GroupResource{Resource: "aijobs"}, obj.GetName(), nil)
			},
		}).Build()
	res, err := newLoop(t, c, "fifo").RunOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Conflicts != 1 || res.Admitted != 0 || res.Patched != 0 {
		t.Fatalf("got %+v", res)
	}
}

func TestTriggerNeverBlocks(t *testing.T) {
	l := &Loop{}
	for i := 0; i < 100; i++ {
		l.Trigger()
	}
}
