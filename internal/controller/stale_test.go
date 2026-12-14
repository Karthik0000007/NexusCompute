package controller

import (
	"context"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Karthik0000007/NexusCompute/api/v1alpha1"
	"github.com/Karthik0000007/NexusCompute/internal/accelerator"
	"github.com/Karthik0000007/NexusCompute/internal/reasons"
)

// These tests reproduce a bug found in kind on 14 Dec 2026 (FAILURE_MODEL
// §4, "stale view"). The manager reads AIJobs from an informer cache,
// which can lag behind the reconciler's own last write. envtest's client
// reads straight from the API server, so the other tests never see a
// stale view; staleClient brings the lag back.

// staleClient serves one AIJob from a saved, older copy, the way a
// lagging cache would. Everything else, including writes, goes to the API
// server.
type staleClient struct {
	client.Client
	stale *v1alpha1.AIJob
}

func (c staleClient) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if aj, ok := obj.(*v1alpha1.AIJob); ok && key.Namespace == c.stale.Namespace && key.Name == c.stale.Name {
		c.stale.DeepCopyInto(aj)
		return nil
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func unschedulable(p *corev1.Pod) {
	p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable"}}
}

// rejectAttempt1 takes a job to "attempt 1 PlacementRejected, child
// deleted" and returns the AIJob as it was just before that was recorded.
func rejectAttempt1(h *harness, name string) *v1alpha1.AIJob {
	h.t.Helper()
	h.submit(name, 1)
	job := h.start(name)
	h.createPod(job, "", corev1.PodPending, unschedulable)
	before := h.get(name)
	// The Pod's creation time comes from the API server's real clock,
	// which may be ahead of the fake one: step well past the timeout.
	h.now = h.now.Add(2 * DefaultPlacementTimeout)
	h.reconcile(name)
	h.expectPhase(name, v1alpha1.PhaseBackoffWaiting)
	if n := len(h.childJobs(name)); n != 0 {
		h.t.Fatalf("%d child Jobs after PlacementRejected, want 0", n)
	}
	return before
}

// A reconcile that still sees the AIJob from before the rejection was
// recorded must not create the deleted child again. In kind this created
// a second "-a1" that then ran unsupervised next to later attempts.
func TestStaleViewDoesNotRecreateDeletedChild(t *testing.T) {
	h := newHarness(t)
	stale := rejectAttempt1(h, "lag")

	h.rec = &AIJobReconciler{
		Client:    staleClient{Client: k8sClient, stale: stale},
		APIReader: k8sClient,
		Scheme:    scheme, Admission: &countingTrigger{}, Now: h.rec.Now,
	}
	h.reconcile("lag")
	if n := len(h.childJobs("lag")); n != 0 {
		t.Fatalf("%d child Jobs after a reconcile from a stale view, want 0: the deleted attempt was recreated", n)
	}
	aj := h.get("lag")
	if aj.Status.Attempts[0].Reason != string(reasons.PlacementRejected) {
		t.Fatalf("the stale pass overwrote status: %+v", aj.Status.Attempts)
	}
}

// If an earlier attempt's child exists and is still active, whatever
// created it (here: a reconciler without the freshness check, reading a
// stale view), the next reconcile deletes it. It is not supervised and
// does not count against the tenant's quota, so it must not keep running.
func TestOrphanedEndedAttemptIsReaped(t *testing.T) {
	h := newHarness(t)
	stale := rejectAttempt1(h, "orphan")
	fresh := h.rec

	// Recreate the orphan the way the bug did: the stale view also passes
	// the freshness check, because the check reads the same stale copy.
	sc := staleClient{Client: k8sClient, stale: stale}
	h.rec = &AIJobReconciler{Client: sc, APIReader: sc, Scheme: scheme, Admission: &countingTrigger{}, Now: h.rec.Now}
	h.reconcile("orphan")
	if n := len(h.childJobs("orphan")); n != 1 {
		t.Fatalf("setup: %d child Jobs, want the recreated orphan", n)
	}

	// Attempt 1's failure is recorded; its recreated child must go, even
	// while the job is still waiting out the backoff for attempt 2.
	h.rec = fresh
	h.reconcile("orphan")
	if n := len(h.childJobs("orphan")); n != 0 {
		t.Fatalf("%d child Jobs, want the orphaned attempt-1 child deleted", n)
	}
	h.expectPhase("orphan", v1alpha1.PhaseBackoffWaiting)
}

// Reaping also runs after the job has finished: an orphan from an earlier
// attempt must not outlive a Succeeded job (in kind, two orphans finished
// training at the same time as the attempt that succeeded).
func TestOrphanIsReapedAfterSuccess(t *testing.T) {
	h := newHarness(t)
	rejectAttempt1(h, "late")
	h.now = h.now.Add(11 * time.Second)
	h.reconcile("late")
	job2 := h.start("late")
	h.setJobConditions(job2,
		batchv1.JobCondition{Type: batchv1.JobSuccessCriteriaMet, Reason: "CompletionsReached"},
		batchv1.JobCondition{Type: batchv1.JobComplete, Reason: "CompletionsReached"})
	h.reconcile("late")
	aj := h.expectPhase("late", v1alpha1.PhaseSucceeded)

	// An active attempt-1 child appears after the job succeeded.
	orphan, err := buildChild(aj, 1, h.workerA, DefaultCheckpointClaim, accelerator.Default(), scheme)
	h.must(err)
	h.must(k8sClient.Create(h.ctx, orphan))
	h.reconcile("late")
	for _, j := range h.childJobs("late") {
		if j.Name == ChildName("late", 1) {
			t.Fatalf("orphaned %s still exists after the job succeeded", j.Name)
		}
	}
	h.child("late", 2) // the succeeded attempt's child is kept (logs, record)
	h.expectPhase("late", v1alpha1.PhaseSucceeded)
}

// A child Job without a Pod has not been rejected by any node: the Job
// controller has not acted yet (in kind it was down, crash-looping under
// load). The placement timer starts only when a Pod exists.
func TestNoPodYetIsNotPlacementRejected(t *testing.T) {
	h := newHarness(t)
	h.submit("slowctl", 1)
	h.start("slowctl")
	h.now = h.now.Add(3 * DefaultPlacementTimeout)
	res := h.reconcile("slowctl")
	aj := h.expectPhase("slowctl", v1alpha1.PhaseAdmitted)
	if r := aj.Status.Attempts[0].Reason; r != "" {
		t.Fatalf("attempt ended with %s before any Pod existed", r)
	}
	if len(h.childJobs("slowctl")) != 1 || res.RequeueAfter <= 0 {
		t.Fatalf("want the child kept and a requeue; requeue %v", res.RequeueAfter)
	}
}
