// Package policy decides which pending jobs to admit and on which node.
// A Policy is a pair: an Orderer (which job goes first: FIFO, priority with
// aging, DRF) and a Placer (which node: first-fit, best-fit, GPU-count
// match). The same code runs in the simulator and in the controller's
// admission loop. The rules are specified in docs/SCHEDULER_DESIGN.md.
//
// The package is pure Go: it must not import Kubernetes packages, and it
// must never call time.Now(); the current time comes from Snapshot.Now.
package policy

import (
	"sort"

	"github.com/Karthik0000007/NexusCompute/internal/reasons"
	"github.com/Karthik0000007/NexusCompute/internal/scheduler/model"
)

// Orderer decides the order in which pending jobs are considered.
type Orderer interface {
	Name() string
	// Order returns the pending jobs in admission order. It must be
	// deterministic for a given snapshot and must not modify it.
	Order(s *model.Snapshot) []model.Job
}

// Placer picks a node for a job.
type Placer interface {
	Name() string
	// Place chooses one of the feasible nodes. It only sees nodes that
	// already pass every hard constraint, so a high score can never make an
	// unsuitable node eligible. feasible is sorted by node name.
	Place(s *model.Snapshot, j model.Job, feasible []model.Node) (node string, ok bool)
}

// Policy is a named Orderer and Placer pair.
type Policy struct {
	Name    string
	Orderer Orderer
	Placer  Placer
	// Strict makes the first job that cannot be placed for lack of capacity
	// block every job behind it (FIFO). This exposes head-of-line blocking
	// on purpose. Quota shortfalls and jobs that could never fit any node do
	// not block.
	Strict bool
}

// Decision is the outcome of one admission cycle for one pending job.
type Decision struct {
	Job           model.JobID
	Admitted      bool
	Node          string
	Reason        reasons.Code
	Details       reasons.Details
	QueuePosition int32 // 1-based position in the order used this cycle
}

// Admit runs one admission cycle over s.Pending and returns one Decision per
// pending job, in the Orderer's order. s is not modified: admissions made
// earlier in the cycle are tracked on a private copy, so later jobs see the
// capacity and quota they used.
func Admit(p Policy, s model.Snapshot) []Decision {
	work := clone(s)
	ordered := p.Orderer.Order(&work)
	nodeIdx := make(map[string]int, len(work.Nodes))
	for i, n := range work.Nodes {
		nodeIdx[n.Name] = i
	}

	out := make([]Decision, 0, len(ordered))
	blocked := false
	for i, j := range ordered {
		pos := int32(i + 1)
		d := Decision{Job: j.ID, QueuePosition: pos}
		d.Details.QueuePosition = pos
		d.Details.Attempt = j.Attempt

		if blocked {
			d.Reason = reasons.WaitingBehindHead
			out = append(out, d)
			continue
		}
		if code, det, ok := checkQuota(&work, j); !ok {
			det.QueuePosition, det.Attempt = pos, j.Attempt
			d.Reason, d.Details = code, det
			out = append(out, d)
			continue
		}
		feasible, code, det := Feasible(&work, j)
		if len(feasible) == 0 {
			det.QueuePosition, det.Attempt = pos, j.Attempt
			d.Reason, d.Details = code, det
			out = append(out, d)
			if p.Strict && code == reasons.NoFittingNode && CanEverFit(&work, j) {
				blocked = true
			}
			continue
		}
		name, ok := p.Placer.Place(&work, j, feasible)
		if !ok || !containsNode(feasible, name) {
			// A Placer bug must never place a job on an infeasible node.
			d.Reason = reasons.NoFittingNode
			out = append(out, d)
			continue
		}
		reserve(&work, nodeIdx[name], j)
		d.Admitted, d.Node, d.Reason = true, name, reasons.Admitted
		d.Details.Node = name
		out = append(out, d)
	}
	return out
}

// Feasible returns the nodes (sorted by name) that pass every hard
// constraint for j. If there are none it also returns the reason and the
// numbers behind it.
func Feasible(s *model.Snapshot, j model.Job) ([]model.Node, reasons.Code, reasons.Details) {
	var feasible, candidates []model.Node
	for _, n := range s.Nodes {
		if !eligible(n, j) {
			continue
		}
		candidates = append(candidates, n)
		if fits(n, j.Requests) {
			feasible = append(feasible, n)
		}
	}
	if len(feasible) > 0 {
		sortNodes(feasible)
		return feasible, "", reasons.Details{}
	}
	if j.Accelerator != "" && !advertised(s, j.Accelerator) {
		return nil, reasons.AcceleratorUnknown, reasons.Details{Resource: string(j.Accelerator)}
	}
	return nil, reasons.NoFittingNode, shortfall(candidates, j)
}

// CanEverFit reports whether j would fit some Ready, non-excluded node if
// that node were empty. Jobs that can never fit do not block a Strict queue.
func CanEverFit(s *model.Snapshot, j model.Job) bool {
	for _, n := range s.Nodes {
		if !eligible(n, j) {
			continue
		}
		ok := true
		for r, q := range j.Requests {
			if n.Allocatable[r] < q {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// eligible checks the constraints that do not depend on free capacity.
func eligible(n model.Node, j model.Job) bool {
	if !n.Ready {
		return false
	}
	for _, x := range j.ExcludeNodes {
		if x == n.Name {
			return false
		}
	}
	return j.Accelerator == "" || n.Allocatable[j.Accelerator] > 0
}

func fits(n model.Node, req model.ResourceList) bool {
	for r, q := range req {
		if n.Free(r) < q {
			return false
		}
	}
	return true
}

func advertised(s *model.Snapshot, r model.ResourceName) bool {
	for _, n := range s.Nodes {
		if n.Allocatable[r] > 0 {
			return true
		}
	}
	return false
}

// shortfall explains NoFittingNode. If some resource is short on every
// candidate, report the first such resource (accelerator, cpu, memory, then
// others by name) with the largest free amount seen. Otherwise every
// resource fits somewhere but never all together: report the first short
// resource on the candidate with the most free primary resource.
func shortfall(candidates []model.Node, j model.Job) reasons.Details {
	order := resourceOrder(j)
	for _, r := range order {
		var maxFree int64
		for _, n := range candidates {
			if f := n.Free(r); f > maxFree {
				maxFree = f
			}
		}
		if maxFree < j.Requests[r] {
			return reasons.Details{Resource: string(r), Requested: j.Requests[r], Available: maxFree}
		}
	}
	if len(candidates) == 0 || len(order) == 0 {
		return reasons.Details{}
	}
	sortNodes(candidates)
	primary := order[0]
	ref := candidates[0]
	for _, n := range candidates[1:] {
		if n.Free(primary) > ref.Free(primary) {
			ref = n
		}
	}
	for _, r := range order {
		if ref.Free(r) < j.Requests[r] {
			return reasons.Details{Resource: string(r), Requested: j.Requests[r], Available: ref.Free(r), Node: ref.Name}
		}
	}
	return reasons.Details{}
}

// checkQuota enforces the tenant quota. A tenant missing from the snapshot,
// or a resource missing from its quota, is unlimited.
func checkQuota(s *model.Snapshot, j model.Job) (reasons.Code, reasons.Details, bool) {
	t, ok := s.Tenants[j.Tenant]
	if !ok {
		return "", reasons.Details{}, true
	}
	for _, r := range resourceOrder(j) {
		q, limited := t.Quota[r]
		if !limited {
			continue
		}
		if t.Used[r]+j.Requests[r] > q {
			avail := q - t.Used[r]
			if avail < 0 {
				avail = 0
			}
			return reasons.InsufficientQuota, reasons.Details{Resource: string(r), Requested: j.Requests[r], Available: avail}, false
		}
	}
	return "", reasons.Details{}, true
}

// resourceOrder is the fixed order in which resources are checked and
// reported: the job's accelerator, cpu, memory, then any others by name.
func resourceOrder(j model.Job) []model.ResourceName {
	var out []model.ResourceName
	if j.Accelerator != "" {
		out = append(out, j.Accelerator)
	}
	for _, r := range []model.ResourceName{model.CPU, model.Memory} {
		if _, ok := j.Requests[r]; ok && r != j.Accelerator {
			out = append(out, r)
		}
	}
	var rest []model.ResourceName
	for r := range j.Requests {
		if r != j.Accelerator && r != model.CPU && r != model.Memory {
			rest = append(rest, r)
		}
	}
	sort.Slice(rest, func(a, b int) bool { return rest[a] < rest[b] })
	return append(out, rest...)
}

func reserve(s *model.Snapshot, idx int, j model.Job) {
	n := &s.Nodes[idx]
	for r, q := range j.Requests {
		n.Allocated[r] += q
	}
	t, ok := s.Tenants[j.Tenant]
	if !ok {
		return
	}
	for r, q := range j.Requests {
		t.Used[r] += q
	}
	s.Tenants[j.Tenant] = t
}

func containsNode(ns []model.Node, name string) bool {
	for _, n := range ns {
		if n.Name == name {
			return true
		}
	}
	return false
}

func sortNodes(ns []model.Node) {
	sort.Slice(ns, func(a, b int) bool { return ns[a].Name < ns[b].Name })
}

// clone deep-copies the parts of a snapshot that Admit mutates.
func clone(s model.Snapshot) model.Snapshot {
	c := s
	c.Nodes = make([]model.Node, len(s.Nodes))
	for i, n := range s.Nodes {
		n.Allocatable = copyList(n.Allocatable)
		n.Allocated = copyList(n.Allocated)
		c.Nodes[i] = n
	}
	c.Tenants = make(map[model.TenantID]model.Tenant, len(s.Tenants))
	for id, t := range s.Tenants {
		t.Quota = copyList(t.Quota)
		t.Used = copyList(t.Used)
		c.Tenants[id] = t
	}
	c.Pending = append([]model.Job(nil), s.Pending...)
	c.Running = append([]model.RunningJob(nil), s.Running...)
	return c
}

func copyList(l model.ResourceList) model.ResourceList {
	c := make(model.ResourceList, len(l))
	for k, v := range l {
		c[k] = v
	}
	return c
}
