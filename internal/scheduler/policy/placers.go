package policy

import (
	"github.com/Karthik0000007/NexusCompute/internal/scheduler/model"
)

// FirstFit takes the first feasible node by name. It is the baseline.
type FirstFit struct{}

// Name implements Placer.
func (FirstFit) Name() string { return "first-fit" }

// Place implements Placer.
func (FirstFit) Place(_ *model.Snapshot, _ model.Job, feasible []model.Node) (string, bool) {
	if len(feasible) == 0 {
		return "", false
	}
	return feasible[0].Name, true
}

// BestFit takes the node with the smallest normalized leftover over the
// requested resources, Σ (Free−Req)/Allocatable, i.e. it packs tightly.
type BestFit struct{}

// Name implements Placer.
func (BestFit) Name() string { return "best-fit" }

// Place implements Placer.
func (BestFit) Place(_ *model.Snapshot, j model.Job, feasible []model.Node) (string, bool) {
	n, ok := bestFit(j, feasible)
	return n.Name, ok
}

// leftover is BestFit's score; lower is tighter.
func leftover(n model.Node, j model.Job) float64 {
	var s float64
	for r, q := range j.Requests {
		if a := n.Allocatable[r]; a > 0 {
			s += float64(n.Free(r)-q) / float64(a)
		}
	}
	return s
}

func bestFit(j model.Job, ns []model.Node) (model.Node, bool) {
	if len(ns) == 0 {
		return model.Node{}, false
	}
	best, bestScore := ns[0], leftover(ns[0], j)
	for _, n := range ns[1:] { // ns is sorted by name, so ties keep the first name
		if sc := leftover(n, j); sc < bestScore {
			best, bestScore = n, sc
		}
	}
	return best, true
}

// GPUCountMatch reproduces the placement idea described in PFN's scheduler
// blog post (8 Dec 2025): put a non-distributed GPU job on a node whose free
// GPU count equals the request, to prevent fragmentation. Otherwise it uses
// the node with the smallest free count that still fits, ties by BestFit.
//
// For a job without an accelerator it prefers nodes that have no
// accelerator at all, keeping GPU nodes free for GPU jobs. That rule is this
// project's own addition.
type GPUCountMatch struct{}

// Name implements Placer.
func (GPUCountMatch) Name() string { return "gpu-match" }

// Place implements Placer.
func (GPUCountMatch) Place(_ *model.Snapshot, j model.Job, feasible []model.Node) (string, bool) {
	if len(feasible) == 0 {
		return "", false
	}
	if j.Accelerator == "" {
		var plain []model.Node
		for _, n := range feasible {
			if !hasAccelerator(n) {
				plain = append(plain, n)
			}
		}
		if len(plain) > 0 {
			n, ok := bestFit(j, plain)
			return n.Name, ok
		}
		n, ok := bestFit(j, feasible)
		return n.Name, ok
	}
	req := j.Requests[j.Accelerator]
	var exact []model.Node
	minFree := int64(-1)
	for _, n := range feasible {
		f := n.Free(j.Accelerator)
		if f == req {
			exact = append(exact, n)
		}
		if minFree < 0 || f < minFree {
			minFree = f
		}
	}
	if len(exact) > 0 {
		n, ok := bestFit(j, exact)
		return n.Name, ok
	}
	var smallest []model.Node
	for _, n := range feasible {
		if n.Free(j.Accelerator) == minFree {
			smallest = append(smallest, n)
		}
	}
	n, ok := bestFit(j, smallest)
	return n.Name, ok
}

// hasAccelerator reports whether the node offers any resource other than
// cpu and memory.
func hasAccelerator(n model.Node) bool {
	for r, q := range n.Allocatable {
		if r != model.CPU && r != model.Memory && q > 0 {
			return true
		}
	}
	return false
}
