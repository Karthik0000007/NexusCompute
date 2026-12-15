package admission

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Karthik0000007/NexusCompute/api/v1alpha1"
	"github.com/Karthik0000007/NexusCompute/internal/accelerator"
	"github.com/Karthik0000007/NexusCompute/internal/metrics"
	"github.com/Karthik0000007/NexusCompute/internal/scheduler/policy"
)

// RBAC for the admission loop. These are package-level markers, so they
// stand alone (controller-gen collects them into deploy/manager/rbac.yaml).
//
// +kubebuilder:rbac:groups=compute.karthik0000007.github.io,resources=aijobs,verbs=get;list;watch
// +kubebuilder:rbac:groups=compute.karthik0000007.github.io,resources=aijobs/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=compute.karthik0000007.github.io,resources=tenantqueues,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=nodes,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list;watch

// Loop is the admission loop. It is a manager Runnable: the manager calls
// Start once, in its own goroutine, after the caches have synced.
type Loop struct {
	// Reader must be uncached (mgr.GetAPIReader()): a cached read could
	// miss this loop's own last admission and admit twice.
	Reader client.Reader
	// Writer patches status.admission.
	Writer client.Client
	Policy policy.Policy
	Accels []accelerator.Accelerator
	// Interval between cycles when nothing triggers one (default 10 s).
	Interval time.Duration
	Now      func() time.Time
	Log      logr.Logger
	// Decisions receives one JSON line per changed decision and per job
	// event (for the simulator-vs-kind cross-check); nil disables it.
	Decisions io.Writer
	// Metrics may be nil.
	Metrics *metrics.Metrics

	once    sync.Once
	trigger chan struct{}
	mu      sync.Mutex // serializes cycles
	logMu   sync.Mutex // protects seq and Decisions
	seq     int64
}

// Trigger asks for a cycle soon. It never blocks: if a cycle is already
// pending, the request is merged into it.
func (l *Loop) Trigger() {
	l.init()
	select {
	case l.trigger <- struct{}{}:
	default:
	}
}

func (l *Loop) init() {
	l.once.Do(func() {
		l.trigger = make(chan struct{}, 1)
		if l.Interval == 0 {
			l.Interval = 10 * time.Second
		}
		if l.Now == nil {
			l.Now = time.Now
		}
	})
}

// NeedLeaderElection: only one admission loop may run at a time.
func (l *Loop) NeedLeaderElection() bool { return true }

// Start runs cycles until ctx is cancelled.
func (l *Loop) Start(ctx context.Context) error {
	l.init()
	t := time.NewTicker(l.Interval)
	defer t.Stop()
	for {
		if _, err := l.RunOnce(ctx); err != nil && ctx.Err() == nil {
			l.Log.Error(err, "admission cycle failed")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		case <-l.trigger:
		}
	}
}

// CycleResult summarizes one cycle, for tests and logs.
type CycleResult struct {
	Pending   int
	Admitted  int
	Patched   int
	Conflicts int
}

// RunOnce runs one admission cycle.
func (l *Loop) RunOnce(ctx context.Context) (CycleResult, error) {
	l.init()
	l.mu.Lock()
	defer l.mu.Unlock()

	// The cycle's time is taken before the first read: everything written by
	// then is in the snapshot. Taken after the reads, it would be later than
	// changes that the snapshot does not contain (found by Experiment G).
	started := time.Now()
	now := l.Now().UTC()
	var jobsRead time.Duration
	var in Inputs
	var jobs v1alpha1.AIJobList
	var queues v1alpha1.TenantQueueList
	var nodes corev1.NodeList
	var pods corev1.PodList
	for _, list := range []client.ObjectList{&jobs, &queues, &nodes, &pods} {
		if err := l.Reader.List(ctx, list); err != nil {
			return CycleResult{}, err
		}
		if list == client.ObjectList(&jobs) {
			jobsRead = time.Since(started)
		}
	}
	in.Jobs, in.Queues, in.Nodes, in.Pods = jobs.Items, queues.Items, nodes.Items, pods.Items

	snap, byID := Build(in, now, l.Accels)
	l.Metrics.Cluster(snap, countPhases(in.Jobs))
	res := CycleResult{Pending: len(snap.Pending)}
	if len(snap.Pending) == 0 {
		return res, nil
	}

	policyStart := time.Now()
	decisions := policy.Admit(l.Policy, snap)
	policyTime := time.Since(policyStart)
	defer func() { l.Metrics.Cycle(l.Policy.Name, policyTime, time.Since(started)) }()
	for _, d := range decisions {
		aj := byID[d.Job]
		next := v1alpha1.AdmissionStatus{
			Reason:        string(d.Reason),
			Resource:      d.Details.Resource,
			Requested:     d.Details.Requested,
			Available:     d.Details.Available,
			QueuePosition: d.QueuePosition,
			Node:          d.Node,
			Policy:        l.Policy.Name,
			Attempt:       aj.Status.Attempt,
			EvaluatedAt:   metav1.NewTime(now),
		}
		if d.Admitted {
			res.Admitted++
		}
		if same(aj.Status.Admission, &next) {
			continue
		}
		orig := aj.DeepCopy()
		aj.Status.Admission = &next
		// Optimistic lock: the patch carries resourceVersion, so if the
		// reconciler or a user changed the AIJob since we read it, the
		// write fails and the next cycle decides again from fresh data.
		err := l.Writer.Status().Patch(ctx, aj, client.MergeFromWithOptions(orig, client.MergeFromWithOptimisticLock{}))
		switch {
		case apierrors.IsConflict(err) || apierrors.IsNotFound(err):
			res.Conflicts++
			if d.Admitted {
				res.Admitted--
			}
			continue
		case err != nil:
			return res, err
		}
		res.Patched++
		l.logDecision(now, jobsRead, aj, d)
		l.Metrics.Decision(l.Policy.Name, string(TenantOf(aj.Namespace)), d.Reason,
			aj.Status.Attempt == 1, max(0, now.Sub(aj.CreationTimestamp.Time)))
	}
	return res, nil
}

// same compares decisions, ignoring EvaluatedAt, so an unchanged queue is
// not rewritten every cycle.
func same(a, b *v1alpha1.AdmissionStatus) bool {
	if a == nil || b == nil {
		return a == b
	}
	x, y := *a, *b
	x.EvaluatedAt, y.EvaluatedAt = metav1.Time{}, metav1.Time{}
	return x == y
}

type decisionLine struct {
	Kind     string `json:"kind"`
	Seq      int64  `json:"seq"`
	T        string `json:"t"`
	Job      string `json:"job"`
	Attempt  int32  `json:"attempt"`
	Admitted bool   `json:"admitted"`
	Node     string `json:"node,omitempty"`
	Reason   string `json:"reason,omitempty"`
	Position int32  `json:"position,omitempty"`
	Policy   string `json:"policy"`
	// ReadMS is how long after T the cycle had read the AIJobs: a change
	// in that window may or may not be in its snapshot.
	ReadMS int64 `json:"read_ms,omitempty"`
}

func (l *Loop) logDecision(now time.Time, read time.Duration, aj *v1alpha1.AIJob, d policy.Decision) {
	l.writeLine(decisionLine{
		Kind: "admission", T: now.Format(time.RFC3339Nano), Job: string(d.Job),
		Attempt: aj.Status.Attempt, Admitted: d.Admitted, Node: d.Node, Reason: string(d.Reason),
		Position: d.QueuePosition, Policy: l.Policy.Name, ReadMS: read.Milliseconds(),
	})
}

// Job events in the decision log. Together with the admissions they are
// everything the simulator needs to replay a kind run.
const (
	EventQueued   = "queued"   // the job (or its next attempt) entered the queue
	EventReleased = "released" // the job no longer holds quota
)

// JobEvent logs that a job entered the queue or released its resources.
// The reconciler calls it right after the status write that did so.
func (l *Loop) JobEvent(event string, aj *v1alpha1.AIJob) {
	l.writeLine(decisionLine{Kind: event, T: time.Now().UTC().Format(time.RFC3339Nano),
		Job: string(JobID(aj)), Attempt: aj.Status.Attempt, Policy: l.Policy.Name})
}

func (l *Loop) writeLine(line decisionLine) {
	if l.Decisions == nil {
		return
	}
	l.logMu.Lock()
	defer l.logMu.Unlock()
	l.seq++
	line.Seq = l.seq
	b, _ := json.Marshal(line)
	_, _ = l.Decisions.Write(append(b, '\n'))
}

func countPhases(jobs []v1alpha1.AIJob) map[metrics.PhaseCount]int {
	out := map[metrics.PhaseCount]int{}
	for i := range jobs {
		if p := jobs[i].Status.Phase; p != "" {
			out[metrics.PhaseCount{Tenant: string(TenantOf(jobs[i].Namespace)), Phase: p}]++
		}
	}
	return out
}
