// Package controller holds the AIJob reconciler. It turns an admitted
// AIJob into one child Job per attempt, follows the child, and decides
// retries. The algorithm is FAILURE_MODEL §4; every step is safe to repeat,
// so the reconciler can crash at any point and resume from what it
// observes.
package controller

import (
	"context"
	"encoding/json"

	"sort"
	"strconv"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	v1alpha1 "github.com/Karthik0000007/NexusCompute/api/v1alpha1"
	"github.com/Karthik0000007/NexusCompute/internal/accelerator"
	"github.com/Karthik0000007/NexusCompute/internal/admission"
	"github.com/Karthik0000007/NexusCompute/internal/fault"
	"github.com/Karthik0000007/NexusCompute/internal/metrics"
	"github.com/Karthik0000007/NexusCompute/internal/reasons"
	"github.com/Karthik0000007/NexusCompute/internal/records"
)

// Defaults for the timing knobs (FAILURE_MODEL §3 and §5).
const (
	DefaultNodeLostAfter    = 30 * time.Second
	DefaultPlacementTimeout = 60 * time.Second
	DefaultRunningResync    = 15 * time.Second
	recordsRetry            = 15 * time.Second
	// staleRetry: how soon to look again after the cache was found to lag.
	staleRetry             = 200 * time.Millisecond
	DefaultCheckpointClaim = "nexus-checkpoints"
	backoffBase            = 10 * time.Second
	backoffCap             = 5 * time.Minute
)

// Trigger asks the admission loop for a cycle.
type Trigger interface{ Trigger() }

// RBAC for the reconciler (package-level markers; see `make manifests`).
//
// +kubebuilder:rbac:groups=compute.karthik0000007.github.io,resources=aijobs,verbs=get;list;watch;update;patch
// +kubebuilder:rbac:groups=compute.karthik0000007.github.io,resources=aijobs/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=batch,resources=jobs,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch;create;delete
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=nodes,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=events,verbs=create;patch

// AIJobReconciler reconciles AIJobs.
type AIJobReconciler struct {
	client.Client
	// APIReader reads straight from the API server, bypassing the cache.
	// It is used once per child creation, to make sure the decision to
	// create was taken from current state (FAILURE_MODEL §4). Defaults to
	// Client, which in tests already reads from the API server.
	APIReader client.Reader
	Scheme    *runtime.Scheme
	Accels    accelerator.Registry
	Admission Trigger
	Fault     *fault.Injector
	// Records receives one record per finished attempt; nil disables it.
	Records records.Store
	// Metrics may be nil.
	Metrics *metrics.Metrics
	// JobEvent, if set, is told when a job enters the queue or releases its
	// resources (admission.EventQueued, admission.EventReleased).
	JobEvent func(event string, aj *v1alpha1.AIJob)
	// Now is the clock; tests inject a fake one.
	Now func() time.Time

	CheckpointClaim  string
	NodeLostAfter    time.Duration
	PlacementTimeout time.Duration
	RunningResync    time.Duration
}

// SetupWithManager registers the reconciler. For(AIJob) reconciles on AIJob
// changes; Owns(Job) maps child Job events to the parent through the owner
// reference; Pods are mapped through the aijob label, because a Pod's
// owner is the Job, not the AIJob.
func (r *AIJobReconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.defaults()
	return ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha1.AIJob{}).
		Owns(&batchv1.Job{}).
		Owns(&appsv1.Deployment{}).
		Owns(&corev1.Service{}).
		Watches(&corev1.Pod{}, handler.EnqueueRequestsFromMapFunc(podToAIJob)).
		Named("aijob").
		Complete(r)
}

func podToAIJob(_ context.Context, o client.Object) []reconcile.Request {
	name, ok := o.GetLabels()[v1alpha1.LabelAIJob]
	if !ok {
		return nil
	}
	return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: o.GetNamespace(), Name: name}}}
}

func (r *AIJobReconciler) defaults() {
	if r.Now == nil {
		r.Now = time.Now
	}
	if r.APIReader == nil {
		r.APIReader = r.Client
	}
	if r.Accels == nil {
		r.Accels = accelerator.Default()
	}
	if r.CheckpointClaim == "" {
		r.CheckpointClaim = DefaultCheckpointClaim
	}
	if r.NodeLostAfter == 0 {
		r.NodeLostAfter = DefaultNodeLostAfter
	}
	if r.PlacementTimeout == 0 {
		r.PlacementTimeout = DefaultPlacementTimeout
	}
	if r.RunningResync == 0 {
		r.RunningResync = DefaultRunningResync
	}
}

// Backoff is the delay after attempt n fails: min(10 s × 2^(n−1), 5 min).
func Backoff(n int32) time.Duration {
	d := backoffBase
	for i := int32(1); i < n && d < backoffCap; i++ {
		d *= 2
	}
	if d > backoffCap {
		d = backoffCap
	}
	return d
}

// Reconcile is level-triggered: it receives only a name, never "what
// changed", and rebuilds its view from the cluster every time.
func (r *AIJobReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	r.defaults()
	var aj v1alpha1.AIJob
	if err := r.Get(ctx, req.NamespacedName, &aj); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if aj.DeletionTimestamp != nil {
		return ctrl.Result{}, nil // garbage collection removes the children
	}
	children, err := r.children(ctx, &aj)
	if err != nil {
		return ctrl.Result{}, err
	}

	orig := aj.DeepCopy()
	s := &step{r: r, aj: &aj, children: children, now: r.Now().UTC()}
	res, err := s.run(ctx)
	if err != nil {
		// Includes fault.ErrInjected: stop before writing status, exactly
		// as a crash would.
		return ctrl.Result{}, err
	}
	if s.stale {
		// The cache is behind this reconciler's own last write; the next
		// pass sees the current state. Write nothing from this view.
		return res, nil
	}
	if wait := r.syncRecords(ctx, &aj, s.now); wait > 0 && (res.RequeueAfter == 0 || wait < res.RequeueAfter) {
		res.RequeueAfter = wait
	}
	if !equality.Semantic.DeepEqual(orig.Status, aj.Status) {
		// A merge patch carries only the fields this reconcile changed, so
		// it never touches status.admission (the admission loop's field).
		// The optimistic lock makes a write based on a stale read fail.
		err := r.Status().Patch(ctx, &aj, client.MergeFromWithOptions(orig, client.MergeFromWithOptimisticLock{}))
		if apierrors.IsConflict(err) {
			return ctrl.Result{RequeueAfter: staleRetry}, nil
		}
		if err != nil {
			return ctrl.Result{}, client.IgnoreNotFound(err)
		}
		r.Metrics.Transition(string(admission.TenantOf(aj.Namespace)), &orig.Status, &aj.Status, aj.Spec.WorkloadType)
		r.logEvents(&orig.Status, &aj)
	}
	if s.trigger && r.Admission != nil {
		r.Admission.Trigger()
	}
	return res, nil
}

// logEvents reports queue entries and resource releases.
func (r *AIJobReconciler) logEvents(before *v1alpha1.AIJobStatus, aj *v1alpha1.AIJob) {
	if r.JobEvent == nil {
		return
	}
	after := &aj.Status
	holding := func(p v1alpha1.AIJobPhase) bool {
		return p == v1alpha1.PhaseAdmitted || p == v1alpha1.PhaseRunning
	}
	if holding(before.Phase) && !holding(after.Phase) {
		r.JobEvent(admission.EventReleased, aj)
	}
	if after.Phase == v1alpha1.PhaseQueued && (before.Phase != v1alpha1.PhaseQueued || after.Attempt > before.Attempt) {
		r.JobEvent(admission.EventQueued, aj)
	}
}

// children returns this AIJob's child Jobs by attempt number. Only Jobs
// controlled by this AIJob's UID count, so a Job left over from a deleted
// AIJob with the same name is never adopted.
func (r *AIJobReconciler) children(ctx context.Context, aj *v1alpha1.AIJob) (map[int32]*batchv1.Job, error) {
	var list batchv1.JobList
	if err := r.List(ctx, &list, client.InNamespace(aj.Namespace), client.MatchingLabels{v1alpha1.LabelAIJob: aj.Name}); err != nil {
		return nil, err
	}
	out := map[int32]*batchv1.Job{}
	for i := range list.Items {
		j := &list.Items[i]
		if !metav1.IsControlledBy(j, aj) {
			continue
		}
		n, err := strconv.Atoi(j.Labels[v1alpha1.LabelAttempt])
		if err != nil || n < 1 {
			continue
		}
		out[int32(n)] = j
	}
	return out, nil
}

// step is one reconcile pass over one AIJob.
type step struct {
	r        *AIJobReconciler
	aj       *v1alpha1.AIJob
	children map[int32]*batchv1.Job
	now      time.Time
	trigger  bool
	// stale: the view this pass started from is out of date; write nothing.
	stale bool
}

func (s *step) run(ctx context.Context) (ctrl.Result, error) {
	st := &s.aj.Status
	st.ObservedGeneration = s.aj.Generation
	if st.Phase == "" {
		st.Phase = v1alpha1.PhaseQueued
		s.trigger = true
	}
	// The attempt is derived, not trusted: a child for a later attempt
	// proves that attempt started even if status never recorded it.
	if st.Attempt == 0 {
		st.Attempt = 1
	}
	for n := range s.children {
		if n > st.Attempt {
			st.Attempt = n
		}
	}
	if err := s.reap(ctx); err != nil {
		return ctrl.Result{}, err
	}
	if st.Phase.Terminal() {
		return ctrl.Result{}, nil
	}
	if s.aj.Spec.WorkloadType == v1alpha1.OnlineInference {
		return s.serving(ctx)
	}
	cur := s.children[st.Attempt]

	if s.aj.Spec.Cancel {
		return s.cancel(ctx, cur)
	}
	if rec := record(st, st.Attempt); rec != nil && rec.Reason != "" {
		return s.backoff()
	}
	if cur == nil {
		if !admission.Admitted(s.aj) {
			s.setPhase(v1alpha1.PhaseQueued)
			return ctrl.Result{}, nil
		}
		return s.createChild(ctx)
	}
	return s.observe(ctx, cur)
}

// createChild creates attempt n's Job on the admitted node.
func (s *step) createChild(ctx context.Context) (ctrl.Result, error) {
	st := &s.aj.Status
	node := st.Admission.Node
	job, err := buildChild(s.aj, st.Attempt, node, s.r.CheckpointClaim, s.r.Accels, s.r.Scheme)
	if err != nil {
		return ctrl.Result{}, err
	}
	// The decision to create was taken from the cache, which can lag behind
	// this reconciler's own last status write. If that write recorded the
	// end of this attempt and deleted its child, the stale view sees "no
	// child, admitted, nothing recorded" and would create the deleted child
	// again: the name is free once it is deleted. So confirm the view is
	// current before the only external side effect. Any write since then
	// changes resourceVersion.
	var live v1alpha1.AIJob
	if err := s.r.APIReader.Get(ctx, client.ObjectKeyFromObject(s.aj), &live); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if live.ResourceVersion != s.aj.ResourceVersion {
		s.stale = true
		s.r.Metrics.Recovery(metrics.ActionStaleSkip)
		return ctrl.Result{RequeueAfter: staleRetry}, nil
	}
	err = s.r.Create(ctx, job)
	switch {
	case apierrors.IsAlreadyExists(err):
		// Created by an earlier reconcile whose status write was lost;
		// the next reconcile adopts it.
	case err != nil:
		return ctrl.Result{}, err
	default:
		log.FromContext(ctx).Info("created child Job", "job", job.Name, "node", node, "attempt", st.Attempt)
		if s.r.Fault.Fire(fault.CrashAfterChildCreate, s.aj.Annotations) {
			return ctrl.Result{}, fault.ErrInjected
		}
	}
	rec := ensureRecord(st, st.Attempt, job.Name)
	rec.Node = node
	s.setPhase(v1alpha1.PhaseAdmitted)
	s.condition(v1alpha1.ConditionAdmitted, metav1.ConditionTrue, string(reasons.Admitted))
	return ctrl.Result{RequeueAfter: s.r.PlacementTimeout}, nil
}

// observe derives the attempt's state from its Job and Pod.
func (s *step) observe(ctx context.Context, job *batchv1.Job) (ctrl.Result, error) {
	st := &s.aj.Status
	rec := ensureRecord(st, st.Attempt, job.Name)
	if admission.Admitted(s.aj) {
		if rec.Node == "" {
			rec.Node = st.Admission.Node
		}
		// createChild already did this, unless the process stopped between
		// creating the child and writing status, and this is the adoption.
		s.condition(v1alpha1.ConditionAdmitted, metav1.ConditionTrue, string(reasons.Admitted))
	}
	pod, err := s.pod(ctx, st.Attempt)
	if err != nil {
		return ctrl.Result{}, err
	}
	if pod != nil {
		if pod.Spec.NodeName != "" {
			rec.Node = pod.Spec.NodeName
		}
		readTermination(rec, pod)
	}

	if c := jobCondition(job, batchv1.JobComplete, batchv1.JobSuccessCriteriaMet); c != nil {
		return s.succeeded(c.LastTransitionTime.Time)
	}
	if c := jobCondition(job, batchv1.JobFailureTarget, batchv1.JobFailed); c != nil {
		code := reasons.PodFailed
		switch {
		case c.Reason == batchv1.JobReasonDeadlineExceeded:
			code = reasons.DeadlineExceeded
		case pod != nil && evictedForNodeLoss(pod):
			code = reasons.NodeLost
		}
		return s.failed(ctx, job, code, c.LastTransitionTime.Time)
	}

	// Fallback node-loss detection: the Pod's node has not been Ready for
	// longer than NodeLostAfter, but Kubernetes has not evicted it yet.
	if pod != nil && pod.Spec.NodeName != "" && !terminated(pod) {
		lost, wait, err := s.nodeLost(ctx, pod.Spec.NodeName)
		if err != nil {
			return ctrl.Result{}, err
		}
		if lost {
			return s.failed(ctx, job, reasons.NodeLost, s.now)
		}
		if wait > 0 {
			return ctrl.Result{RequeueAfter: wait}, nil
		}
	}

	if pod != nil && pod.Status.Phase == corev1.PodRunning {
		rec.Result = "Running"
		if rec.StartTime == nil {
			rec.StartTime = startTime(pod, s.now)
		}
		if st.StartTime == nil {
			st.StartTime = rec.StartTime
		}
		s.setPhase(v1alpha1.PhaseRunning)
		s.condition(v1alpha1.ConditionRunning, metav1.ConditionTrue, "PodRunning")
		return ctrl.Result{RequeueAfter: s.r.RunningResync}, nil
	}

	// Not running yet. With no Pod, nothing has rejected anything: the Job
	// controller has not acted (in kind it was down, crash-looping under
	// load). Wait for it; the Pod watch wakes this reconcile.
	s.setPhase(v1alpha1.PhaseAdmitted)
	if pod == nil {
		return ctrl.Result{RequeueAfter: s.r.RunningResync}, nil
	}
	// A Pod not scheduled within the placement timeout was rejected by
	// the pinned node.
	if pod.Spec.NodeName == "" {
		wait := pod.CreationTimestamp.Add(s.r.PlacementTimeout).Sub(s.now)
		if wait <= 0 {
			return s.failed(ctx, job, reasons.PlacementRejected, s.now)
		}
		// The creation time comes from the API server's clock; cap the
		// wait in case it runs ahead of ours.
		return ctrl.Result{RequeueAfter: min(wait, s.r.PlacementTimeout)}, nil
	}
	return ctrl.Result{RequeueAfter: s.r.RunningResync}, nil
}

func (s *step) succeeded(at time.Time) (ctrl.Result, error) {
	st := &s.aj.Status
	rec := record(st, st.Attempt)
	rec.Result, rec.Reason = "Succeeded", string(reasons.Succeeded)
	rec.EndTime = timePtr(orNow(at, s.now))
	s.finish(v1alpha1.PhaseSucceeded, metav1.ConditionTrue, string(reasons.Succeeded))
	return ctrl.Result{}, nil
}

// failed records the attempt's failure and decides what comes next:
// a timeout is final, the last allowed attempt exhausts the job, anything
// else waits for the backoff delay. For node loss (fallback) and placement
// rejection the child is deleted so its Pod stops holding the node.
func (s *step) failed(ctx context.Context, job *batchv1.Job, code reasons.Code, at time.Time) (ctrl.Result, error) {
	st := &s.aj.Status
	if code == reasons.PlacementRejected || code == reasons.NodeLost {
		if err := s.deleteChild(ctx, job); err != nil {
			return ctrl.Result{}, err
		}
	}
	at = orNow(at, s.now)
	rec := record(st, st.Attempt)
	rec.Result, rec.Reason, rec.EndTime = "Failed", string(code), timePtr(at)
	s.condition(v1alpha1.ConditionRunning, metav1.ConditionFalse, string(code))
	s.trigger = true

	switch {
	case code == reasons.DeadlineExceeded:
		s.finish(v1alpha1.PhaseFailed, metav1.ConditionFalse, string(code))
		return ctrl.Result{}, nil
	case st.Attempt > s.aj.Spec.Scheduling.Retries():
		s.finish(v1alpha1.PhaseExhausted, metav1.ConditionFalse, string(reasons.RetriesExhausted))
		return ctrl.Result{}, nil
	}
	next := metav1.NewTime(at.Add(Backoff(st.Attempt)))
	st.NextRetryAt = &next
	s.setPhase(v1alpha1.PhaseBackoffWaiting)
	return s.backoff()
}

// backoff waits until NextRetryAt, then starts the next attempt by putting
// the job back in the queue. SubmittedAt (creationTimestamp) is unchanged,
// so the job keeps its place in FIFO order.
func (s *step) backoff() (ctrl.Result, error) {
	st := &s.aj.Status
	s.setPhase(v1alpha1.PhaseBackoffWaiting)
	if st.NextRetryAt == nil {
		// Status lost the timer (e.g. written by an older version): start it now.
		next := metav1.NewTime(s.now.Add(Backoff(st.Attempt)))
		st.NextRetryAt = &next
	}
	if wait := st.NextRetryAt.Sub(s.now); wait > 0 {
		return ctrl.Result{RequeueAfter: wait}, nil
	}
	st.Attempt++
	st.NextRetryAt = nil
	s.setPhase(v1alpha1.PhaseQueued)
	s.condition(v1alpha1.ConditionAdmitted, metav1.ConditionFalse, string(reasons.BackoffWaiting))
	s.trigger = true
	return ctrl.Result{}, nil
}

func (s *step) cancel(ctx context.Context, cur *batchv1.Job) (ctrl.Result, error) {
	st := &s.aj.Status
	if cur != nil && jobCondition(cur, batchv1.JobComplete, batchv1.JobFailed) == nil {
		if err := s.deleteChild(ctx, cur); err != nil {
			return ctrl.Result{}, err
		}
	}
	if rec := record(st, st.Attempt); rec != nil && rec.Reason == "" {
		rec.Result, rec.Reason, rec.EndTime = "Failed", string(reasons.Cancelled), timePtr(s.now)
	}
	st.NextRetryAt = nil
	s.finish(v1alpha1.PhaseCancelled, metav1.ConditionFalse, string(reasons.Cancelled))
	return ctrl.Result{}, nil
}

func (s *step) finish(phase v1alpha1.AIJobPhase, status metav1.ConditionStatus, reason string) {
	st := &s.aj.Status
	s.setPhase(phase)
	if st.CompletionTime == nil {
		st.CompletionTime = timePtr(s.now)
	}
	s.condition(v1alpha1.ConditionFinished, status, reason)
	if phase != v1alpha1.PhaseRunning {
		s.condition(v1alpha1.ConditionRunning, metav1.ConditionFalse, reason)
	}
	s.trigger = true
}

// reap deletes every child that is still active but belongs to an attempt
// that has already ended: an earlier attempt, or the current one once its
// end is recorded. Such a child is not supervised and is not counted
// against the tenant's quota, so it must not keep running. The freshness
// check in createChild stops this from happening; reap repairs it if it
// does anyway. Finished and finishing children are kept for their logs.
func (s *step) reap(ctx context.Context) error {
	st := &s.aj.Status
	for n, job := range s.children {
		// A Job with FailureTarget or SuccessCriteriaMet is already ending
		// under the Job controller; deleting it would only lose its logs.
		if jobCondition(job, batchv1.JobComplete, batchv1.JobFailed, batchv1.JobFailureTarget, batchv1.JobSuccessCriteriaMet) != nil || job.DeletionTimestamp != nil {
			continue
		}
		ended := n < st.Attempt
		if rec := record(st, n); rec != nil && rec.Reason != "" {
			ended = true
		}
		if !ended {
			continue
		}
		log.FromContext(ctx).Info("deleting child of an ended attempt", "job", job.Name, "attempt", n, "current", st.Attempt)
		if err := s.deleteChild(ctx, job); err != nil {
			return err
		}
		s.r.Metrics.Recovery(metrics.ActionReap)
		delete(s.children, n)
	}
	return nil
}

func (s *step) deleteChild(ctx context.Context, job *batchv1.Job) error {
	// Background propagation: the Job goes now, its Pods are removed by
	// the garbage collector. A Pod on a lost node stays Terminating until
	// the node returns; it no longer counts for this attempt.
	err := s.r.Delete(ctx, job, client.PropagationPolicy(metav1.DeletePropagationBackground))
	return client.IgnoreNotFound(err)
}

func (s *step) setPhase(p v1alpha1.AIJobPhase) {
	if s.aj.Status.Phase != p {
		s.aj.Status.Phase = p
		s.trigger = s.trigger || p == v1alpha1.PhaseQueued
	}
}

func (s *step) condition(t string, status metav1.ConditionStatus, reason string) {
	setCondition(s.aj, t, status, reason, s.now)
}

func setCondition(aj *v1alpha1.AIJob, t string, status metav1.ConditionStatus, reason string, now time.Time) {
	meta.SetStatusCondition(&aj.Status.Conditions, metav1.Condition{
		Type: t, Status: status, Reason: reason,
		ObservedGeneration: aj.Generation, LastTransitionTime: metav1.NewTime(now),
	})
}

// pod returns the newest Pod of an attempt, or nil.
func (s *step) pod(ctx context.Context, attempt int32) (*corev1.Pod, error) {
	var pods corev1.PodList
	if err := s.r.List(ctx, &pods, client.InNamespace(s.aj.Namespace), client.MatchingLabels{
		v1alpha1.LabelAIJob: s.aj.Name, v1alpha1.LabelAttempt: strconv.Itoa(int(attempt)),
	}); err != nil {
		return nil, err
	}
	if len(pods.Items) == 0 {
		return nil, nil
	}
	sort.Slice(pods.Items, func(a, b int) bool {
		return pods.Items[a].CreationTimestamp.After(pods.Items[b].CreationTimestamp.Time)
	})
	return &pods.Items[0], nil
}

// nodeLost reports whether node has not been Ready for longer than
// NodeLostAfter; if it is not Ready but not for long enough, wait says when
// to look again.
func (s *step) nodeLost(ctx context.Context, name string) (lost bool, wait time.Duration, err error) {
	var n corev1.Node
	if err := s.r.Get(ctx, client.ObjectKey{Name: name}, &n); err != nil {
		if apierrors.IsNotFound(err) {
			return true, 0, nil
		}
		return false, 0, err
	}
	for _, c := range n.Status.Conditions {
		if c.Type != corev1.NodeReady {
			continue
		}
		if c.Status == corev1.ConditionTrue {
			return false, 0, nil
		}
		left := c.LastTransitionTime.Add(s.r.NodeLostAfter).Sub(s.now)
		if left <= 0 {
			return true, 0, nil
		}
		return false, left, nil
	}
	return false, 0, nil
}

// evictedForNodeLoss: Kubernetes' taint manager evicted the Pod because its
// node became unreachable (measured in the spike, FAILURE_MODEL §5).
func evictedForNodeLoss(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.DisruptionTarget && c.Status == corev1.ConditionTrue && c.Reason == "DeletionByTaintManager" {
			return true
		}
	}
	return false
}

func jobCondition(j *batchv1.Job, types ...batchv1.JobConditionType) *batchv1.JobCondition {
	for _, t := range types {
		for i := range j.Status.Conditions {
			c := &j.Status.Conditions[i]
			if c.Type == t && c.Status == corev1.ConditionTrue {
				return c
			}
		}
	}
	return nil
}

// terminationMessage is what a workload may write to
// /dev/termination-log (FAILURE_MODEL §6).
type terminationMessage struct {
	ResumedFromEpoch *int32             `json:"resumedFromEpoch"`
	LastEpoch        *int32             `json:"lastEpoch"`
	Metrics          map[string]float64 `json:"metrics"`
}

// readTermination copies what the kubelet reports about the workload
// container into the attempt: the image digest that actually ran, and on
// exit the exit code and the termination message.
func readTermination(rec *v1alpha1.AttemptStatus, p *corev1.Pod) {
	for _, cs := range p.Status.ContainerStatuses {
		if cs.Name != WorkloadContainer {
			continue
		}
		if cs.ImageID != "" {
			rec.ImageID = cs.ImageID
		}
		t := cs.State.Terminated
		if t == nil {
			continue
		}
		rec.ExitCode = ptr(t.ExitCode)
		var m terminationMessage
		if t.Message != "" && json.Unmarshal([]byte(t.Message), &m) == nil {
			rec.ResumedFromEpoch, rec.LastEpoch = m.ResumedFromEpoch, m.LastEpoch
			if len(m.Metrics) > 0 {
				rec.Metrics = map[string]string{}
				for k, v := range m.Metrics {
					rec.Metrics[k] = strconv.FormatFloat(v, 'g', -1, 64)
				}
			}
		}
	}
}

func terminated(p *corev1.Pod) bool {
	return p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed
}

func startTime(p *corev1.Pod, now time.Time) *metav1.Time {
	if p.Status.StartTime != nil {
		t := *p.Status.StartTime
		return &t
	}
	return timePtr(now)
}

func record(st *v1alpha1.AIJobStatus, n int32) *v1alpha1.AttemptStatus {
	for i := range st.Attempts {
		if st.Attempts[i].Index == n {
			return &st.Attempts[i]
		}
	}
	return nil
}

func ensureRecord(st *v1alpha1.AIJobStatus, n int32, jobName string) *v1alpha1.AttemptStatus {
	if r := record(st, n); r != nil {
		return r
	}
	st.Attempts = append(st.Attempts, v1alpha1.AttemptStatus{Index: n, JobName: jobName})
	sort.Slice(st.Attempts, func(a, b int) bool { return st.Attempts[a].Index < st.Attempts[b].Index })
	return record(st, n)
}

func orNow(t, now time.Time) time.Time {
	if t.IsZero() {
		return now
	}
	return t
}

func timePtr(t time.Time) *metav1.Time {
	m := metav1.NewTime(t.UTC().Truncate(time.Second))
	return &m
}
