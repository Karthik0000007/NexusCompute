package policy

import (
	"sort"
	"time"

	"github.com/Karthik0000007/NexusCompute/internal/scheduler/model"
)

// byArrival is the shared tie-break: older first, then job ID.
func byArrival(a, b model.Job) bool {
	if !a.SubmittedAt.Equal(b.SubmittedAt) {
		return a.SubmittedAt.Before(b.SubmittedAt)
	}
	return a.ID < b.ID
}

// FIFO orders by submit time. Retried jobs keep their original SubmittedAt.
type FIFO struct{}

// Name implements Orderer.
func (FIFO) Name() string { return "fifo" }

// Order implements Orderer.
func (FIFO) Order(s *model.Snapshot) []model.Job {
	out := append([]model.Job(nil), s.Pending...)
	sort.SliceStable(out, func(a, b int) bool { return byArrival(out[a], out[b]) })
	return out
}

// PriorityAging orders by effective priority, highest first:
//
//	base(class) + Priority + min(AgingCap, whole minutes waited × AgingPerMinute)
//
// with base 100 for standard and 0 for best-effort. With the defaults a
// best-effort job catches up with a fresh standard job of equal Priority
// after 100 minutes, which is the anti-starvation rule.
type PriorityAging struct {
	AgingPerMinute int64 // default 1
	AgingCap       int64 // default 100
}

// Name implements Orderer.
func (PriorityAging) Name() string { return "priority-aging" }

// Effective returns the effective priority of j at time now.
func (p PriorityAging) Effective(j model.Job, now time.Time) int64 {
	rate, maxAge := p.AgingPerMinute, p.AgingCap
	if rate == 0 {
		rate = 1
	}
	if maxAge == 0 {
		maxAge = 100
	}
	var base int64
	if j.Class != model.BestEffort {
		base = 100
	}
	age := int64(now.Sub(j.SubmittedAt)/time.Minute) * rate
	if age < 0 {
		age = 0
	}
	if age > maxAge {
		age = maxAge
	}
	return base + int64(j.Priority) + age
}

// Order implements Orderer.
func (p PriorityAging) Order(s *model.Snapshot) []model.Job {
	out := append([]model.Job(nil), s.Pending...)
	eff := make(map[model.JobID]int64, len(out))
	for _, j := range out {
		eff[j.ID] = p.Effective(j, s.Now)
	}
	sort.SliceStable(out, func(a, b int) bool {
		ea, eb := eff[out[a].ID], eff[out[b].ID]
		if ea != eb {
			return ea > eb
		}
		return byArrival(out[a], out[b])
	})
	return out
}

// DRF orders by Dominant Resource Fairness with progressive filling: it
// repeatedly takes the earliest pending job of the tenant with the smallest
// weighted dominant share, and counts that job's requests towards the
// tenant's share for the rest of the ordering.
type DRF struct{}

// Name implements Orderer.
func (DRF) Name() string { return "drf" }

// Order implements Orderer.
func (DRF) Order(s *model.Snapshot) []model.Job {
	total := ClusterTotal(s)
	queues := map[model.TenantID][]model.Job{}
	for _, j := range s.Pending {
		queues[j.Tenant] = append(queues[j.Tenant], j)
	}
	var tenants []model.TenantID
	used := map[model.TenantID]model.ResourceList{}
	for t, q := range queues {
		sort.SliceStable(q, func(a, b int) bool { return byArrival(q[a], q[b]) })
		queues[t] = q
		tenants = append(tenants, t)
		used[t] = copyList(s.Tenants[t].Used)
	}
	sort.Slice(tenants, func(a, b int) bool { return tenants[a] < tenants[b] })

	out := make([]model.Job, 0, len(s.Pending))
	for len(out) < len(s.Pending) {
		best := model.TenantID("")
		bestShare := 0.0
		for _, t := range tenants {
			if len(queues[t]) == 0 {
				continue
			}
			sh := DominantShare(used[t], total, s.Tenants[t].Weight)
			if best == "" || sh < bestShare {
				best, bestShare = t, sh
			}
		}
		j := queues[best][0]
		queues[best] = queues[best][1:]
		for r, q := range j.Requests {
			used[best][r] += q
		}
		out = append(out, j)
	}
	return out
}

// ClusterTotal sums Allocatable over Ready nodes.
func ClusterTotal(s *model.Snapshot) model.ResourceList {
	total := model.ResourceList{}
	for _, n := range s.Nodes {
		if !n.Ready {
			continue
		}
		for r, q := range n.Allocatable {
			total[r] += q
		}
	}
	return total
}

// DominantShare is max over resources of used/total, divided by weight
// (a weight of 0 counts as 1).
func DominantShare(used, total model.ResourceList, weight int32) float64 {
	share := 0.0
	for r, u := range used {
		if t := total[r]; t > 0 {
			if f := float64(u) / float64(t); f > share {
				share = f
			}
		}
	}
	if weight > 0 {
		share /= float64(weight)
	}
	return share
}
