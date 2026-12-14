// Package model holds the plain-Go view of a cluster that the scheduling
// policies work on. Both the simulator and the controller build a Snapshot
// and pass it to policy.Admit, so a policy that wins in simulation is the
// same code that admits jobs in kind.
//
// Rule: this package and package policy must not import k8s.io/... or
// sigs.k8s.io/... packages. TestNoKubernetesDeps enforces it.
package model

import "time"

// ResourceName names a resource dimension. CPU is counted in millicores,
// memory in bytes, accelerators in devices. Accelerator names are the
// extended-resource names (e.g. "sim.karthik0000007.github.io/gpu").
type ResourceName string

// Built-in resource dimensions.
const (
	CPU    ResourceName = "cpu"
	Memory ResourceName = "memory"
)

// ResourceList maps a resource to an amount in its base unit.
type ResourceList map[ResourceName]int64

// TenantID identifies a tenant (a team). In the cluster it is derived from
// the Namespace name: tenant-<id>.
type TenantID string

// JobID identifies a job as "namespace/name".
type JobID string

// PriorityClass is one of two shared-capacity classes.
type PriorityClass string

// The two priority classes. Standard jobs are ordered before best-effort
// jobs by policies that look at priority; Priority breaks ties inside a class.
const (
	Standard   PriorityClass = "standard"
	BestEffort PriorityClass = "best-effort"
)

// Job is a job waiting for admission (or, inside RunningJob, one that holds
// resources).
type Job struct {
	ID          JobID
	Tenant      TenantID
	Class       PriorityClass
	Priority    int32 // 0–100, tie-break inside a class
	Requests    ResourceList
	Accelerator ResourceName // "" if the job needs no accelerator
	SubmittedAt time.Time    // original submit time, kept across retries
	Attempt     int32        // starts at 1
	// ExcludeNodes lists nodes this attempt must not use, e.g. the node
	// that was lost during the previous attempt.
	ExcludeNodes []string
}

// Node is a schedulable node.
type Node struct {
	Name        string
	Ready       bool
	Allocatable ResourceList // total the node offers to workloads
	Allocated   ResourceList // already reserved by running jobs
}

// Free returns how much of r is still unreserved on the node.
func (n Node) Free(r ResourceName) int64 {
	return n.Allocatable[r] - n.Allocated[r]
}

// Tenant is a tenant's quota and current usage.
type Tenant struct {
	ID     TenantID
	Quota  ResourceList // a missing key means "no limit on this resource"
	Weight int32        // relative share for weighted fairness; 0 means 1
	Used   ResourceList
}

// RunningJob is an admitted job and the node it holds resources on.
type RunningJob struct {
	Job  Job
	Node string
}

// Snapshot is everything a policy may look at for one admission cycle.
// Now is injected: policy code never calls time.Now(), so the simulator
// can run on a virtual clock and tests are deterministic.
type Snapshot struct {
	Now     time.Time
	Nodes   []Node
	Tenants map[TenantID]Tenant
	Pending []Job
	Running []RunningJob
}
