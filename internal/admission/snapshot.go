// Package admission runs the admission loop: it turns cluster objects into
// a pure model.Snapshot, asks the shared policy package for decisions and
// writes them to status.admission. It is the only writer of that field
// (ADR-0003, SCHEDULER_DESIGN §8).
package admission

import (
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"

	v1alpha1 "github.com/Karthik0000007/NexusCompute/api/v1alpha1"
	"github.com/Karthik0000007/NexusCompute/internal/accelerator"
	"github.com/Karthik0000007/NexusCompute/internal/reasons"
	"github.com/Karthik0000007/NexusCompute/internal/scheduler/model"
)

// Inputs are the objects one admission cycle looks at. The loop reads them
// through the uncached API reader, so it always sees its own last writes.
type Inputs struct {
	Jobs   []v1alpha1.AIJob
	Queues []v1alpha1.TenantQueue
	Nodes  []corev1.Node
	Pods   []corev1.Pod
}

// Build converts Inputs into a policy snapshot. It also returns the AIJob
// behind every pending job ID, for writing decisions back. It is a pure
// function, so it is tested without a cluster.
//
// Accounting rules:
//   - A job holds resources from the moment it is admitted for its current
//     attempt until it finishes or fails. Its tenant's Used includes it.
//   - A node's Allocated is the requests of every non-terminated Pod bound
//     to it (any Pod, not only ours, to match kube-scheduler), plus a
//     reservation for each admitted job whose Pod is not bound yet.
//   - A namespace with no TenantQueue gets a quota of zero, so its jobs
//     wait with InsufficientQuota instead of running unaccounted.
func Build(in Inputs, now time.Time, accels []accelerator.Accelerator) (model.Snapshot, map[model.JobID]*v1alpha1.AIJob) {
	s := model.Snapshot{Now: now, Tenants: map[model.TenantID]model.Tenant{}}
	pending := map[model.JobID]*v1alpha1.AIJob{}

	for _, q := range in.Queues {
		id := model.TenantID(q.Name)
		s.Tenants[id] = model.Tenant{ID: id, Quota: quotaList(q.Spec.Quota), Weight: q.Spec.Weight, Used: model.ResourceList{}}
	}

	// Which (namespace, aijob, attempt) already has a bound, live Pod.
	bound := map[string]bool{}
	for i := range in.Pods {
		p := &in.Pods[i]
		if p.Spec.NodeName == "" || terminated(p) {
			continue
		}
		if name, ok := p.Labels[v1alpha1.LabelAIJob]; ok {
			bound[attemptKey(p.Namespace, name, p.Labels[v1alpha1.LabelAttempt])] = true
		}
	}

	reserved := map[string]model.ResourceList{} // node -> requests of admitted jobs without a bound Pod
	for i := range in.Jobs {
		aj := &in.Jobs[i]
		job, ok := toJob(aj, accels)
		if !ok {
			continue
		}
		if _, known := s.Tenants[job.Tenant]; !known {
			s.Tenants[job.Tenant] = zeroTenant(job.Tenant, accels)
		}
		switch {
		case holdsResources(aj):
			node := aj.Status.Admission.Node
			s.Running = append(s.Running, model.RunningJob{Job: job, Node: node})
			t := s.Tenants[job.Tenant]
			add(t.Used, job.Requests)
			s.Tenants[job.Tenant] = t
			if !bound[attemptKey(aj.Namespace, aj.Name, strconv.Itoa(int(aj.Status.Attempt)))] {
				if reserved[node] == nil {
					reserved[node] = model.ResourceList{}
				}
				add(reserved[node], job.Requests)
			}
		case isPending(aj):
			s.Pending = append(s.Pending, job)
			pending[job.ID] = aj
		}
	}

	for i := range in.Nodes {
		n := &in.Nodes[i]
		mn := model.Node{Name: n.Name, Ready: schedulable(n), Allocatable: model.ResourceList{}, Allocated: model.ResourceList{}}
		mn.Allocatable[model.CPU] = n.Status.Allocatable.Cpu().MilliValue()
		mn.Allocatable[model.Memory] = n.Status.Allocatable.Memory().Value()
		for _, a := range accels {
			if c := a.Capacity(n); c > 0 {
				mn.Allocatable[model.ResourceName(a.ResourceName())] = c
			}
		}
		for j := range in.Pods {
			p := &in.Pods[j]
			if p.Spec.NodeName == n.Name && !terminated(p) {
				add(mn.Allocated, podRequests(p, accels))
			}
		}
		add(mn.Allocated, reserved[n.Name])
		s.Nodes = append(s.Nodes, mn)
	}
	sort.Slice(s.Nodes, func(a, b int) bool { return s.Nodes[a].Name < s.Nodes[b].Name })
	return s, pending
}

// TenantOf derives the tenant ID from a Namespace: tenant-<id> -> <id>.
func TenantOf(namespace string) model.TenantID {
	return model.TenantID(strings.TrimPrefix(namespace, v1alpha1.TenantNamespacePrefix))
}

// JobID is the policy-level ID of an AIJob: "namespace/name".
func JobID(aj *v1alpha1.AIJob) model.JobID { return model.JobID(aj.Namespace + "/" + aj.Name) }

// CurrentAdmission returns status.admission if it is for the current
// attempt.
func CurrentAdmission(aj *v1alpha1.AIJob) *v1alpha1.AdmissionStatus {
	a := aj.Status.Admission
	if a != nil && a.Attempt == aj.Status.Attempt && aj.Status.Attempt > 0 {
		return a
	}
	return nil
}

// Admitted reports whether the current attempt has been admitted.
func Admitted(aj *v1alpha1.AIJob) bool {
	a := CurrentAdmission(aj)
	return a != nil && a.Reason == string(reasons.Admitted)
}

func active(aj *v1alpha1.AIJob) bool {
	return aj.DeletionTimestamp == nil && !aj.Spec.Cancel && !aj.Status.Phase.Terminal()
}

func holdsResources(aj *v1alpha1.AIJob) bool {
	if !active(aj) || !Admitted(aj) {
		return false
	}
	switch aj.Status.Phase {
	case v1alpha1.PhaseQueued, v1alpha1.PhaseAdmitted, v1alpha1.PhaseRunning:
		return true
	}
	return false
}

// isPending: the reconciler has put the job in the queue (phase Queued) and
// the current attempt has no admission yet.
func isPending(aj *v1alpha1.AIJob) bool {
	return active(aj) && aj.Status.Phase == v1alpha1.PhaseQueued && aj.Status.Attempt >= 1 && !Admitted(aj)
}

func toJob(aj *v1alpha1.AIJob, accels []accelerator.Accelerator) (model.Job, bool) {
	if !active(aj) {
		return model.Job{}, false
	}
	j := model.Job{
		ID:          JobID(aj),
		Tenant:      TenantOf(aj.Namespace),
		Class:       model.PriorityClass(aj.Spec.Scheduling.PriorityClass),
		Priority:    aj.Spec.Scheduling.Priority,
		Requests:    RequestsFor(aj, accels),
		SubmittedAt: aj.CreationTimestamp.Time,
		Attempt:     aj.Status.Attempt,
	}
	if j.Class == "" {
		j.Class = model.Standard
	}
	if r := aj.Spec.Resources.Accelerator; r != nil {
		j.Accelerator = acceleratorResource(r.Kind, accels)
	}
	// Do not go back to the node the previous attempt was lost on, or that
	// rejected its Pod.
	for _, a := range aj.Status.Attempts {
		if a.Index == aj.Status.Attempt-1 && a.Node != "" &&
			(a.Reason == string(reasons.NodeLost) || a.Reason == string(reasons.PlacementRejected)) {
			j.ExcludeNodes = append(j.ExcludeNodes, a.Node)
		}
	}
	return j, true
}

// RequestsFor is what an AIJob holds while admitted: one Pod's requests,
// times the replica count for a serving job (all replicas are pinned to the
// admitted node).
func RequestsFor(aj *v1alpha1.AIJob, accels []accelerator.Accelerator) model.ResourceList {
	req := Requests(&aj.Spec.Resources, accels)
	if s := aj.Spec.Serving; aj.Spec.WorkloadType == v1alpha1.OnlineInference && s != nil && s.Replicas > 1 {
		for r := range req {
			req[r] *= int64(s.Replicas)
		}
	}
	return req
}

// Requests converts AIJob resources to model units: millicores, bytes,
// devices.
func Requests(r *v1alpha1.JobResources, accels []accelerator.Accelerator) model.ResourceList {
	out := model.ResourceList{
		model.CPU:    ptrQ(r.CPUQuantity()).MilliValue(),
		model.Memory: ptrQ(r.MemoryQuantity()).Value(),
	}
	if r.Accelerator != nil {
		out[acceleratorResource(r.Accelerator.Kind, accels)] = int64(r.Accelerator.Count)
	}
	return out
}

func acceleratorResource(kind string, accels []accelerator.Accelerator) model.ResourceName {
	for _, a := range accels {
		if a.Kind() == kind {
			return model.ResourceName(a.ResourceName())
		}
	}
	// Unknown kinds are rejected by the CRD enum; if one appears anyway, no
	// node advertises it and the job waits with AcceleratorUnknown.
	return model.ResourceName("unknown.accelerator/" + kind)
}

func quotaList(q corev1.ResourceList) model.ResourceList {
	out := model.ResourceList{}
	for name, v := range q {
		switch name {
		case corev1.ResourceCPU:
			out[model.CPU] = v.MilliValue()
		default:
			out[model.ResourceName(name)] = v.Value()
		}
	}
	return out
}

func zeroTenant(id model.TenantID, accels []accelerator.Accelerator) model.Tenant {
	q := model.ResourceList{model.CPU: 0, model.Memory: 0}
	for _, a := range accels {
		q[model.ResourceName(a.ResourceName())] = 0
	}
	return model.Tenant{ID: id, Quota: q, Weight: 1, Used: model.ResourceList{}}
}

// schedulable: Ready, not cordoned, and without NoSchedule/NoExecute taints
// (child Pods tolerate none permanently; the control-plane node is
// excluded this way).
func schedulable(n *corev1.Node) bool {
	if n.Spec.Unschedulable {
		return false
	}
	for _, t := range n.Spec.Taints {
		if t.Effect == corev1.TaintEffectNoSchedule || t.Effect == corev1.TaintEffectNoExecute {
			return false
		}
	}
	for _, c := range n.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func terminated(p *corev1.Pod) bool {
	return p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed
}

// podRequests sums container requests, falling back to limits (Kubernetes
// defaults requests to limits when only limits are set).
func podRequests(p *corev1.Pod, accels []accelerator.Accelerator) model.ResourceList {
	out := model.ResourceList{}
	for _, c := range p.Spec.Containers {
		get := func(name corev1.ResourceName) (int64, bool) {
			if q, ok := c.Resources.Requests[name]; ok {
				if name == corev1.ResourceCPU {
					return q.MilliValue(), true
				}
				return q.Value(), true
			}
			if q, ok := c.Resources.Limits[name]; ok {
				if name == corev1.ResourceCPU {
					return q.MilliValue(), true
				}
				return q.Value(), true
			}
			return 0, false
		}
		if v, ok := get(corev1.ResourceCPU); ok {
			out[model.CPU] += v
		}
		if v, ok := get(corev1.ResourceMemory); ok {
			out[model.Memory] += v
		}
		for _, a := range accels {
			if v, ok := get(a.ResourceName()); ok {
				out[model.ResourceName(a.ResourceName())] += v
			}
		}
	}
	return out
}

func ptrQ(q resource.Quantity) *resource.Quantity { return &q }

func add(dst, src model.ResourceList) {
	for r, v := range src {
		dst[r] += v
	}
}

func attemptKey(ns, name, attempt string) string { return ns + "/" + name + "#" + attempt }
