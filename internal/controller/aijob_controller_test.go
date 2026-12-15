package controller

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Karthik0000007/NexusCompute/api/v1alpha1"
	"github.com/Karthik0000007/NexusCompute/internal/accelerator"
	"github.com/Karthik0000007/NexusCompute/internal/admission"
	"github.com/Karthik0000007/NexusCompute/internal/fault"
	"github.com/Karthik0000007/NexusCompute/internal/reasons"
	"github.com/Karthik0000007/NexusCompute/internal/scheduler/policy"
)

var testSeq atomic.Int32

// harness is one test's world: a tenant Namespace with a TenantQueue, two
// worker nodes, a reconciler and an admission loop, sharing a fake clock.
type harness struct {
	t       *testing.T
	ctx     context.Context
	ns      string
	tenant  string
	now     time.Time
	rec     *AIJobReconciler
	loop    *admission.Loop
	workerA string // 4 GPUs
	workerB string // 2 GPUs
}

type countingTrigger struct{ n int }

func (c *countingTrigger) Trigger() { c.n++ }

func newHarness(t *testing.T) *harness {
	needEnvtest(t)
	id := testSeq.Add(1)
	h := &harness{
		t: t, ctx: context.Background(),
		tenant:  fmt.Sprintf("t%d", id),
		now:     time.Now().UTC().Truncate(time.Second),
		workerA: fmt.Sprintf("worker-a-%d", id),
		workerB: fmt.Sprintf("worker-b-%d", id),
	}
	h.ns = newNamespace(t, h.tenant)
	clock := func() time.Time { return h.now }

	// Each test gets its own tenant, TenantQueue and two nodes; cleanup
	// removes them, so the admission loop only ever sees this test's world.
	h.createNode(h.workerA, 4)
	h.createNode(h.workerB, 2)
	q := &v1alpha1.TenantQueue{
		ObjectMeta: metav1.ObjectMeta{Name: h.tenant},
		Spec:       v1alpha1.TenantQueueSpec{Weight: 1, Quota: corev1.ResourceList{accelerator.SimulatedGPU: resource.MustParse("4")}},
	}
	h.must(k8sClient.Create(h.ctx, q))

	p, _ := policy.Lookup("gpu-match")
	h.loop = &admission.Loop{Reader: k8sClient, Writer: k8sClient, Policy: p, Accels: []accelerator.Accelerator{accelerator.Simulated{}}, Now: clock}
	h.rec = &AIJobReconciler{Client: k8sClient, Scheme: scheme, Admission: &countingTrigger{}, Now: clock}
	t.Cleanup(func() {
		// All tests share one API server: remove this test's AIJobs and
		// nodes so later admission cycles never see them.
		_ = k8sClient.DeleteAllOf(context.Background(), &v1alpha1.AIJob{}, client.InNamespace(h.ns))
		for _, n := range []string{h.workerA, h.workerB} {
			_ = k8sClient.Delete(context.Background(), &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: n}})
		}
	})
	return h
}

func (h *harness) must(err error) {
	h.t.Helper()
	if err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) createNode(name string, gpus int64) {
	n := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name}}
	h.must(k8sClient.Create(h.ctx, n))
	// The TaintNodesByCondition admission plugin gives every new Node a
	// not-ready:NoSchedule taint; in a cluster the node lifecycle
	// controller removes it, and envtest has no controllers.
	n.Spec.Taints = nil
	h.must(k8sClient.Update(h.ctx, n))
	n.Status = corev1.NodeStatus{
		Allocatable: corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse("8"), corev1.ResourceMemory: resource.MustParse("8Gi"),
			accelerator.SimulatedGPU: *resource.NewQuantity(gpus, resource.DecimalSI),
		},
		Capacity: corev1.ResourceList{
			corev1.ResourceCPU: resource.MustParse("8"), corev1.ResourceMemory: resource.MustParse("8Gi"),
			accelerator.SimulatedGPU: *resource.NewQuantity(gpus, resource.DecimalSI),
		},
		Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(h.now)}},
	}
	h.must(k8sClient.Status().Update(h.ctx, n))
}

func (h *harness) setNodeReady(name string, ready corev1.ConditionStatus, since time.Time) {
	var n corev1.Node
	h.must(k8sClient.Get(h.ctx, client.ObjectKey{Name: name}, &n))
	n.Status.Conditions = []corev1.NodeCondition{{Type: corev1.NodeReady, Status: ready, LastTransitionTime: metav1.NewTime(since)}}
	h.must(k8sClient.Status().Update(h.ctx, &n))
}

func (h *harness) submit(name string, gpus int32, mutate ...func(*v1alpha1.AIJob)) *v1alpha1.AIJob {
	aj := &v1alpha1.AIJob{
		ObjectMeta: metav1.ObjectMeta{Namespace: h.ns, Name: name},
		Spec: v1alpha1.AIJobSpec{
			WorkloadType: v1alpha1.Training,
			Image:        "busybox:1.37",
			Command:      []string{"sleep", "30"},
			Resources:    v1alpha1.JobResources{Accelerator: &v1alpha1.AcceleratorRequest{Kind: "simulated", Count: gpus}},
		},
	}
	for _, m := range mutate {
		m(aj)
	}
	h.must(k8sClient.Create(h.ctx, aj))
	return aj
}

func (h *harness) reconcile(name string) ctrl.Result {
	h.t.Helper()
	res, err := h.rec.Reconcile(h.ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: h.ns, Name: name}})
	if err != nil {
		h.t.Fatalf("reconcile %s: %v", name, err)
	}
	return res
}

func (h *harness) admit() admission.CycleResult {
	h.t.Helper()
	res, err := h.loop.RunOnce(h.ctx)
	h.must(err)
	return res
}

func (h *harness) get(name string) *v1alpha1.AIJob {
	h.t.Helper()
	var aj v1alpha1.AIJob
	h.must(k8sClient.Get(h.ctx, client.ObjectKey{Namespace: h.ns, Name: name}, &aj))
	return &aj
}

func (h *harness) childJobs(name string) []batchv1.Job {
	h.t.Helper()
	var list batchv1.JobList
	h.must(k8sClient.List(h.ctx, &list, client.InNamespace(h.ns), client.MatchingLabels{v1alpha1.LabelAIJob: name}))
	return list.Items
}

func (h *harness) child(name string, attempt int32) *batchv1.Job {
	h.t.Helper()
	var j batchv1.Job
	h.must(k8sClient.Get(h.ctx, client.ObjectKey{Namespace: h.ns, Name: ChildName(name, attempt)}, &j))
	return &j
}

// start takes a job from submission to a created child for its current
// attempt: reconcile (Queued), admission cycle, reconcile (child created).
func (h *harness) start(name string) *batchv1.Job {
	h.t.Helper()
	h.reconcile(name)
	h.admit()
	h.reconcile(name)
	aj := h.get(name)
	return h.child(name, aj.Status.Attempt)
}

// createPod stands in for the Job controller and kube-scheduler.
func (h *harness) createPod(job *batchv1.Job, node string, phase corev1.PodPhase, mutate ...func(*corev1.Pod)) *corev1.Pod {
	h.t.Helper()
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: h.ns, Name: job.Name + "-pod", Labels: job.Spec.Template.Labels},
		Spec:       *job.Spec.Template.Spec.DeepCopy(),
	}
	p.Spec.NodeName = node
	h.must(k8sClient.Create(h.ctx, p))
	p.Status.Phase = phase
	for _, m := range mutate {
		m(p)
	}
	h.must(k8sClient.Status().Update(h.ctx, p))
	return p
}

// setJobCondition stands in for the Job controller marking the attempt.
func (h *harness) setJobConditions(job *batchv1.Job, conds ...batchv1.JobCondition) {
	h.t.Helper()
	var j batchv1.Job
	h.must(k8sClient.Get(h.ctx, client.ObjectKeyFromObject(job), &j))
	start := metav1.NewTime(h.now.Add(-time.Minute))
	j.Status.StartTime = &start
	for _, c := range conds {
		c.Status = corev1.ConditionTrue
		c.LastProbeTime = metav1.NewTime(h.now)
		c.LastTransitionTime = metav1.NewTime(h.now)
		j.Status.Conditions = append(j.Status.Conditions, c)
		if c.Type == batchv1.JobComplete {
			done := metav1.NewTime(h.now)
			j.Status.CompletionTime = &done
			j.Status.Succeeded = 1
		}
	}
	h.must(k8sClient.Status().Update(h.ctx, &j))
}

func failureTarget(reason string) batchv1.JobCondition {
	return batchv1.JobCondition{Type: batchv1.JobFailureTarget, Reason: reason, Message: "test"}
}

func (h *harness) expectPhase(name string, want v1alpha1.AIJobPhase) *v1alpha1.AIJob {
	h.t.Helper()
	aj := h.get(name)
	if aj.Status.Phase != want {
		h.t.Fatalf("%s: phase %s, want %s; status %+v", name, aj.Status.Phase, want, aj.Status)
	}
	return aj
}

// ---- tests ----

func TestFirstAttemptCreatesExactlyOneChild(t *testing.T) {
	h := newHarness(t)
	h.submit("train", 2)
	h.reconcile("train")
	h.expectPhase("train", v1alpha1.PhaseQueued)
	if len(h.childJobs("train")) != 0 {
		t.Fatal("child created before admission")
	}

	h.admit()
	aj := h.get("train")
	if !admission.Admitted(aj) || aj.Status.Admission.Node != h.workerB {
		t.Fatalf("admission = %+v, want Admitted on %s (gpu-match: 2 free == 2 requested)", aj.Status.Admission, h.workerB)
	}
	for i := 0; i < 3; i++ {
		h.reconcile("train") // repeated reconciles must not create more
	}
	jobs := h.childJobs("train")
	if len(jobs) != 1 {
		t.Fatalf("%d child Jobs, want 1", len(jobs))
	}
	j := jobs[0]
	aj = h.expectPhase("train", v1alpha1.PhaseAdmitted)

	if j.Name != "train-a1" {
		t.Errorf("name %s", j.Name)
	}
	if *j.Spec.BackoffLimit != 0 {
		t.Errorf("backoffLimit %d, want 0 (platform owns retries)", *j.Spec.BackoffLimit)
	}
	if ref := metav1.GetControllerOf(&j); ref == nil || ref.UID != aj.UID || !*ref.BlockOwnerDeletion {
		t.Errorf("controller owner reference = %+v", ref)
	}
	terms := j.Spec.Template.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms
	if len(terms) != 1 || terms[0].MatchFields[0].Values[0] != h.workerB {
		t.Errorf("not pinned to %s: %+v", h.workerB, terms)
	}
	c := j.Spec.Template.Spec.Containers[0]
	if q := c.Resources.Limits[accelerator.SimulatedGPU]; q.Value() != 2 {
		t.Errorf("GPU limit %v", q.String())
	}
	env := map[string]string{}
	for _, e := range c.Env {
		env[e.Name] = e.Value
	}
	if env["NEXUS_ATTEMPT"] != "1" || env["NEXUS_TENANT"] != h.tenant {
		t.Errorf("env %v", env)
	}
	var tol int
	for _, tl := range j.Spec.Template.Spec.Tolerations {
		if tl.TolerationSeconds != nil && *tl.TolerationSeconds == 30 {
			tol++
		}
	}
	if tol != 2 {
		t.Errorf("want unreachable and not-ready tolerations of 30 s, got %+v", j.Spec.Template.Spec.Tolerations)
	}
	if len(aj.Status.Attempts) != 1 || aj.Status.Attempts[0].JobName != "train-a1" || aj.Status.Attempts[0].Node != h.workerB {
		t.Errorf("attempts %+v", aj.Status.Attempts)
	}
}

// FAILURE_MODEL §4: a crash right after Create and before the status write
// leaves a child that status does not mention. A fresh reconciler (as after
// a restart) must adopt it, not create a second one.
func TestCrashAfterChildCreateLeavesOneJob(t *testing.T) {
	h := newHarness(t)
	h.submit("crashy", 1, func(aj *v1alpha1.AIJob) {
		aj.Annotations = map[string]string{v1alpha1.AnnotationFault: fault.CrashAfterChildCreate}
	})
	h.reconcile("crashy")
	h.admit()

	h.rec.Fault = (&fault.Injector{}).Enable(fault.CrashAfterChildCreate)
	_, err := h.rec.Reconcile(h.ctx, ctrl.Request{NamespacedName: types.NamespacedName{Namespace: h.ns, Name: "crashy"}})
	if !errors.Is(err, fault.ErrInjected) {
		t.Fatalf("want injected crash, got %v", err)
	}
	if aj := h.get("crashy"); len(aj.Status.Attempts) != 0 {
		t.Fatalf("status was written before the crash: %+v", aj.Status.Attempts)
	}

	// "Restart": a new reconciler with no memory of the first.
	h.rec = &AIJobReconciler{Client: k8sClient, Scheme: scheme, Now: h.rec.Now}
	h.reconcile("crashy")
	h.reconcile("crashy")
	if n := len(h.childJobs("crashy")); n != 1 {
		t.Fatalf("%d child Jobs after restart, want exactly 1", n)
	}
	aj := h.expectPhase("crashy", v1alpha1.PhaseAdmitted)
	if aj.Status.Attempt != 1 || len(aj.Status.Attempts) != 1 || aj.Status.Attempts[0].JobName != "crashy-a1" {
		t.Fatalf("adopted status wrong: attempt %d, attempts %+v", aj.Status.Attempt, aj.Status.Attempts)
	}
	if !meta.IsStatusConditionTrue(aj.Status.Conditions, v1alpha1.ConditionAdmitted) {
		t.Fatalf("adopting a child must set the Admitted condition: %+v", aj.Status.Conditions)
	}
}

func TestCheckpointVolumeIsPerJob(t *testing.T) {
	h := newHarness(t)
	aj := h.submit("ckpt", 1, func(aj *v1alpha1.AIJob) { aj.Spec.Checkpoint = &v1alpha1.CheckpointSpec{Enabled: true} })
	job := h.start("ckpt")
	spec := job.Spec.Template.Spec
	if len(spec.Volumes) != 1 || spec.Volumes[0].PersistentVolumeClaim.ClaimName != DefaultCheckpointClaim {
		t.Fatalf("volumes %+v", spec.Volumes)
	}
	m := spec.Containers[0].VolumeMounts
	if len(m) != 1 || m[0].MountPath != "/ckpt" || m[0].SubPath != "ckpt-"+string(aj.UID)[:8] {
		t.Fatalf("mount %+v; want /ckpt with subPath ckpt-<uid8>", m)
	}
}

func TestRunningThenSucceeded(t *testing.T) {
	h := newHarness(t)
	h.submit("ok", 1)
	job := h.start("ok")
	h.createPod(job, h.workerA, corev1.PodRunning)
	res := h.reconcile("ok")
	h.expectPhase("ok", v1alpha1.PhaseRunning)
	if res.RequeueAfter != DefaultRunningResync {
		t.Errorf("running requeue %v", res.RequeueAfter)
	}

	var p corev1.Pod
	h.must(k8sClient.Get(h.ctx, client.ObjectKey{Namespace: h.ns, Name: job.Name + "-pod"}, &p))
	p.Status.Phase = corev1.PodSucceeded
	p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: WorkloadContainer, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
		ExitCode: 0, Message: `{"resumedFromEpoch": null, "lastEpoch": 5}`,
	}}}}
	h.must(k8sClient.Status().Update(h.ctx, &p))
	h.setJobConditions(job, batchv1.JobCondition{Type: batchv1.JobSuccessCriteriaMet, Reason: "CompletionsReached"}, batchv1.JobCondition{Type: batchv1.JobComplete, Reason: "CompletionsReached"})
	h.reconcile("ok")

	aj := h.expectPhase("ok", v1alpha1.PhaseSucceeded)
	a := aj.Status.Attempts[0]
	if a.Result != "Succeeded" || a.LastEpoch == nil || *a.LastEpoch != 5 || a.ResumedFromEpoch != nil || a.Node != h.workerA || aj.Status.CompletionTime == nil {
		t.Fatalf("attempt %+v", a)
	}
	if !metaTrue(aj, v1alpha1.ConditionFinished) {
		t.Fatal("Finished condition not True")
	}
}

func TestPodFailureBacksOffThenRetries(t *testing.T) {
	h := newHarness(t)
	h.submit("flaky", 1)
	job := h.start("flaky")
	h.createPod(job, h.workerA, corev1.PodFailed)
	h.setJobConditions(job, failureTarget(batchv1.JobReasonBackoffLimitExceeded))

	res := h.reconcile("flaky")
	aj := h.expectPhase("flaky", v1alpha1.PhaseBackoffWaiting)
	if res.RequeueAfter != 10*time.Second {
		t.Fatalf("first backoff requeue %v, want 10s", res.RequeueAfter)
	}
	if aj.Status.Attempts[0].Reason != string(reasons.PodFailed) || aj.Status.NextRetryAt == nil {
		t.Fatalf("status %+v", aj.Status)
	}
	if !aj.Status.NextRetryAt.Time.Equal(h.now.Add(10 * time.Second)) {
		t.Fatalf("nextRetryAt %v, want now+10s", aj.Status.NextRetryAt)
	}

	// Before the delay: still waiting, and the remaining time is requeued.
	h.now = h.now.Add(4 * time.Second)
	if res := h.reconcile("flaky"); res.RequeueAfter != 6*time.Second {
		t.Fatalf("requeue %v, want 6s", res.RequeueAfter)
	}
	// A restarted reconciler keeps the timer: it is in status.
	h.rec = &AIJobReconciler{Client: k8sClient, Scheme: scheme, Now: h.rec.Now}
	if res := h.reconcile("flaky"); res.RequeueAfter != 6*time.Second {
		t.Fatalf("after restart requeue %v, want 6s", res.RequeueAfter)
	}

	h.now = h.now.Add(7 * time.Second)
	h.reconcile("flaky")
	aj = h.expectPhase("flaky", v1alpha1.PhaseQueued)
	if aj.Status.Attempt != 2 {
		t.Fatalf("attempt %d, want 2", aj.Status.Attempt)
	}
	h.admit()
	h.reconcile("flaky")
	if n := len(h.childJobs("flaky")); n != 2 {
		t.Fatalf("%d children, want a1 and a2", n)
	}
	h.child("flaky", 2)
	h.expectPhase("flaky", v1alpha1.PhaseAdmitted)
}

// F2: Kubernetes evicts the Pod from an unreachable node (DisruptionTarget,
// DeletionByTaintManager) and the Job gets FailureTarget. The retry must go
// to a different node.
func TestNodeLostRetriesOnAnotherNode(t *testing.T) {
	h := newHarness(t)
	h.submit("lost", 1)
	job := h.start("lost")
	first := h.get("lost").Status.Admission.Node
	h.createPod(job, first, corev1.PodFailed, func(p *corev1.Pod) {
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.DisruptionTarget, Status: corev1.ConditionTrue, Reason: "DeletionByTaintManager", LastTransitionTime: metav1.NewTime(h.now)}}
	})
	h.setJobConditions(job, failureTarget(batchv1.JobReasonBackoffLimitExceeded))
	h.reconcile("lost")
	aj := h.expectPhase("lost", v1alpha1.PhaseBackoffWaiting)
	if aj.Status.Attempts[0].Reason != string(reasons.NodeLost) {
		t.Fatalf("reason %s, want NodeLost", aj.Status.Attempts[0].Reason)
	}

	h.now = h.now.Add(11 * time.Second)
	h.reconcile("lost")
	h.admit()
	aj = h.get("lost")
	if !admission.Admitted(aj) || aj.Status.Admission.Node == first {
		t.Fatalf("retry admitted to %+v; must avoid lost node %s", aj.Status.Admission, first)
	}
}

// Fallback: the node stops being Ready but Kubernetes has not evicted the
// Pod yet. After NodeLostAfter the reconciler declares NodeLost itself.
func TestNodeNotReadyFallback(t *testing.T) {
	h := newHarness(t)
	h.submit("quiet", 2)
	job := h.start("quiet")
	h.createPod(job, h.workerB, corev1.PodRunning)
	h.reconcile("quiet")
	h.expectPhase("quiet", v1alpha1.PhaseRunning)

	h.setNodeReady(h.workerB, corev1.ConditionUnknown, h.now)
	h.now = h.now.Add(10 * time.Second)
	if res := h.reconcile("quiet"); res.RequeueAfter != 20*time.Second {
		t.Fatalf("requeue %v, want the remaining 20s", res.RequeueAfter)
	}
	h.now = h.now.Add(21 * time.Second)
	h.reconcile("quiet")
	aj := h.expectPhase("quiet", v1alpha1.PhaseBackoffWaiting)
	if aj.Status.Attempts[0].Reason != string(reasons.NodeLost) {
		t.Fatalf("reason %s", aj.Status.Attempts[0].Reason)
	}
	var j batchv1.Job
	err := k8sClient.Get(h.ctx, client.ObjectKeyFromObject(job), &j)
	if !apierrors.IsNotFound(err) && j.DeletionTimestamp == nil {
		t.Fatalf("child of lost attempt not deleted: %v", err)
	}
}

func TestDeadlineExceededIsNotRetried(t *testing.T) {
	h := newHarness(t)
	h.submit("slow", 1, func(aj *v1alpha1.AIJob) { aj.Spec.Scheduling.ActiveDeadlineSeconds = ptr(int64(5)) })
	job := h.start("slow")
	if job.Spec.ActiveDeadlineSeconds == nil || *job.Spec.ActiveDeadlineSeconds != 5 {
		t.Fatal("activeDeadlineSeconds not passed to the child")
	}
	h.setJobConditions(job, failureTarget(batchv1.JobReasonDeadlineExceeded))
	h.reconcile("slow")
	aj := h.expectPhase("slow", v1alpha1.PhaseFailed)
	if aj.Status.Attempts[0].Reason != string(reasons.DeadlineExceeded) || aj.Status.NextRetryAt != nil {
		t.Fatalf("status %+v", aj.Status)
	}
	h.reconcile("slow")
	if n := len(h.childJobs("slow")); n != 1 {
		t.Fatalf("%d children, want 1", n)
	}
}

func TestRetriesExhausted(t *testing.T) {
	h := newHarness(t)
	h.submit("doomed", 1, func(aj *v1alpha1.AIJob) { aj.Spec.Scheduling.MaxRetries = ptr(int32(0)) })
	job := h.start("doomed")
	h.setJobConditions(job, failureTarget(batchv1.JobReasonBackoffLimitExceeded))
	h.reconcile("doomed")
	aj := h.expectPhase("doomed", v1alpha1.PhaseExhausted)
	if c := findCond(aj, v1alpha1.ConditionFinished); c == nil || c.Reason != string(reasons.RetriesExhausted) {
		t.Fatalf("Finished condition %+v", c)
	}
}

func TestCancelDeletesActiveChild(t *testing.T) {
	h := newHarness(t)
	h.submit("stop", 1)
	job := h.start("stop")
	aj := h.get("stop")
	aj.Spec.Cancel = true
	h.must(k8sClient.Update(h.ctx, aj))
	h.reconcile("stop")
	aj = h.expectPhase("stop", v1alpha1.PhaseCancelled)
	if aj.Status.Attempts[0].Reason != string(reasons.Cancelled) {
		t.Fatalf("attempt %+v", aj.Status.Attempts[0])
	}
	var j batchv1.Job
	if err := k8sClient.Get(h.ctx, client.ObjectKeyFromObject(job), &j); !apierrors.IsNotFound(err) && j.DeletionTimestamp == nil {
		t.Fatalf("child not deleted: %v", err)
	}

	// CEL: cancel cannot be undone.
	aj.Spec.Cancel = false
	if err := k8sClient.Update(h.ctx, aj); err == nil || !strings.Contains(err.Error(), "cancel cannot be undone") {
		t.Fatalf("un-cancel allowed: %v", err)
	}
}

func TestPlacementRejected(t *testing.T) {
	h := newHarness(t)
	h.submit("stuck", 1)
	job := h.start("stuck")
	h.createPod(job, "", corev1.PodPending, func(p *corev1.Pod) {
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable"}}
	})
	first := h.get("stuck").Status.Admission.Node
	if res := h.reconcile("stuck"); res.RequeueAfter <= 0 || res.RequeueAfter > DefaultPlacementTimeout {
		t.Fatalf("pending requeue %v", res.RequeueAfter)
	}
	h.expectPhase("stuck", v1alpha1.PhaseAdmitted)

	h.now = h.now.Add(DefaultPlacementTimeout + time.Second)
	h.reconcile("stuck")
	aj := h.expectPhase("stuck", v1alpha1.PhaseBackoffWaiting)
	if aj.Status.Attempts[0].Reason != string(reasons.PlacementRejected) {
		t.Fatalf("reason %s", aj.Status.Attempts[0].Reason)
	}
	h.now = h.now.Add(11 * time.Second)
	h.reconcile("stuck")
	h.admit()
	if aj := h.get("stuck"); aj.Status.Admission.Node == first {
		t.Fatalf("retry went back to the node that rejected it (%s)", first)
	}
}

func TestQuotaKeepsSecondJobQueued(t *testing.T) {
	h := newHarness(t)
	var q v1alpha1.TenantQueue
	h.must(k8sClient.Get(h.ctx, client.ObjectKey{Name: h.tenant}, &q))
	q.Spec.Quota[accelerator.SimulatedGPU] = resource.MustParse("2")
	h.must(k8sClient.Update(h.ctx, &q))

	h.submit("one", 2)
	h.submit("two", 2)
	h.reconcile("one")
	h.reconcile("two")
	h.admit()
	h.reconcile("one")
	h.reconcile("two")
	h.expectPhase("one", v1alpha1.PhaseAdmitted)
	two := h.expectPhase("two", v1alpha1.PhaseQueued)
	if a := two.Status.Admission; a == nil || a.Reason != string(reasons.InsufficientQuota) || a.Available != 0 {
		t.Fatalf("two: %+v", a)
	}
	if n := len(h.childJobs("two")); n != 0 {
		t.Fatalf("two has %d children", n)
	}
}

func TestCELValidation(t *testing.T) {
	h := newHarness(t)
	long := &v1alpha1.AIJob{
		ObjectMeta: metav1.ObjectMeta{Namespace: h.ns, Name: strings.Repeat("x", 51)},
		Spec:       v1alpha1.AIJobSpec{WorkloadType: v1alpha1.Training, Image: "busybox"},
	}
	if err := k8sClient.Create(h.ctx, long); err == nil || !strings.Contains(err.Error(), "at most 50") {
		t.Fatalf("51-character name accepted: %v", err)
	}
	serving := &v1alpha1.AIJob{
		ObjectMeta: metav1.ObjectMeta{Namespace: h.ns, Name: "srv"},
		Spec:       v1alpha1.AIJobSpec{WorkloadType: v1alpha1.OnlineInference, Image: "busybox"},
	}
	if err := k8sClient.Create(h.ctx, serving); err == nil || !strings.Contains(err.Error(), "spec.serving") {
		t.Fatalf("OnlineInference without serving accepted: %v", err)
	}

	aj := h.submit("fixed", 1)
	if aj.Spec.Scheduling.MaxRetries == nil || *aj.Spec.Scheduling.MaxRetries != 3 || aj.Spec.Resources.CPU == nil || aj.Spec.Resources.CPU.String() != "100m" || aj.Spec.Scheduling.PriorityClass != "standard" {
		t.Fatalf("defaults not applied: %+v", aj.Spec)
	}
	aj.Spec.Resources.Accelerator.Count = 4
	if err := k8sClient.Update(h.ctx, aj); err == nil || !strings.Contains(err.Error(), "resources are immutable") {
		t.Fatalf("resource change accepted: %v", err)
	}
}

func TestBackoffSchedule(t *testing.T) {
	want := []time.Duration{10 * time.Second, 20 * time.Second, 40 * time.Second, 80 * time.Second, 160 * time.Second, 5 * time.Minute, 5 * time.Minute}
	for i, w := range want {
		if got := Backoff(int32(i + 1)); got != w {
			t.Errorf("Backoff(%d) = %v, want %v", i+1, got, w)
		}
	}
}

func findCond(aj *v1alpha1.AIJob, t string) *metav1.Condition {
	for i := range aj.Status.Conditions {
		if aj.Status.Conditions[i].Type == t {
			return &aj.Status.Conditions[i]
		}
	}
	return nil
}

func metaTrue(aj *v1alpha1.AIJob, t string) bool {
	c := findCond(aj, t)
	return c != nil && c.Status == metav1.ConditionTrue
}
