package simulator

import (
	"fmt"
	"sort"
	"time"

	"github.com/Karthik0000007/NexusCompute/internal/scheduler/model"
	"github.com/Karthik0000007/NexusCompute/internal/scheduler/policy"
)

// ReplayEvent is one line of the manager's decision log
// (internal/admission.Loop): an admission decision, or a job entering the
// queue ("queued") or giving its resources back ("released").
type ReplayEvent struct {
	Kind     string    `json:"kind"`
	Seq      int64     `json:"seq"`
	T        time.Time `json:"t"`
	Job      string    `json:"job"`
	Attempt  int32     `json:"attempt"`
	Admitted bool      `json:"admitted"`
	Node     string    `json:"node,omitempty"`
	Reason   string    `json:"reason,omitempty"`
	Position int32     `json:"position,omitempty"`
	Policy   string    `json:"policy"`
	ReadMS   int64     `json:"read_ms,omitempty"`
}

func (e ReplayEvent) key() string { return fmt.Sprintf("%s#%d", e.Job, e.Attempt) }

// ReplayInput is a recorded run: the cluster before the first job, the
// jobs, and what the manager logged.
type ReplayInput struct {
	Base   model.Snapshot
	Jobs   map[model.JobID]model.Job
	Events []ReplayEvent
}

// Placement says when and where a job was admitted: the admission cycle,
// the position among that cycle's admissions, and the node.
type Placement struct {
	Cycle, Pos int
	Node       string
}

// Mismatch classes.
const (
	MismatchNode   = "node"   // same cycle, another node
	MismatchOrder  = "order"  // same cycle and node, another position
	MismatchTiming = "timing" // admitted in another cycle
	MismatchNever  = "never"  // the replay did not admit the job at all
)

// Mismatch is one admission on which the run and the replay disagree.
type Mismatch struct {
	Job          string
	Class        string
	Kind, Replay Placement
	// Race: another job was queued or released while the cycle where the
	// two first differ was reading the AIJobs. The log cannot say whether
	// the cycle saw that change; the replay assumes it did not.
	Race bool
}

// LogDelay bounds how long after a status write its line is logged. A
// change logged up to LogDelay after the read ended may have been seen.
const LogDelay = 100 * time.Millisecond

// ReplayReport compares a run with its replay.
type ReplayReport struct {
	Cycles     int // admission cycles that changed at least one decision
	Admissions int // admissions in the run
	Matched    int // same cycle, same position, same node
	Mismatches []Mismatch
}

type stateEvent struct {
	t        time.Time
	seq      int64
	key      string
	job      model.JobID
	released bool
}

// Replay feeds the recorded arrivals and releases into policy.Admit at the
// times of the recorded admission cycles, and compares the decisions.
// Using the recorded times isolates differences in decisions from
// differences in timing.
//
// With resync false the replay keeps its own state, so one different
// decision can cause later ones. With resync true the state follows the
// recorded run after every cycle, so each decision is judged on its own.
func Replay(p policy.Policy, in ReplayInput, resync bool) (ReplayReport, error) {
	// Split the log into cycles (admission lines share the cycle's time)
	// and state changes.
	type cycle struct {
		t     time.Time
		read  time.Duration
		lines []ReplayEvent
	}
	var cycles []cycle
	var changes []stateEvent
	firstSeen := map[string]time.Time{} // first decision on a job: it was in the queue by then
	events := append([]ReplayEvent(nil), in.Events...)
	sort.SliceStable(events, func(a, b int) bool { return events[a].Seq < events[b].Seq })
	for _, e := range events {
		if _, ok := in.Jobs[model.JobID(e.Job)]; !ok {
			return ReplayReport{}, fmt.Errorf("replay: event %d is about unknown job %s", e.Seq, e.Job)
		}
		switch e.Kind {
		case "admission":
			if n := len(cycles); n == 0 || !cycles[n-1].t.Equal(e.T) {
				cycles = append(cycles, cycle{t: e.T, read: time.Duration(e.ReadMS) * time.Millisecond})
			}
			c := &cycles[len(cycles)-1]
			c.lines = append(c.lines, e)
			if _, ok := firstSeen[e.key()]; !ok {
				firstSeen[e.key()] = e.T
			}
		case "queued", "released":
			changes = append(changes, stateEvent{t: e.T, seq: e.Seq, key: e.key(), job: model.JobID(e.Job), released: e.Kind == "released"})
		default:
			return ReplayReport{}, fmt.Errorf("replay: event %d has unknown kind %q", e.Seq, e.Kind)
		}
	}
	for i := range changes {
		if t, ok := firstSeen[changes[i].key]; ok && !changes[i].released && t.Before(changes[i].t) {
			changes[i].t = t
		}
	}
	sort.SliceStable(changes, func(a, b int) bool { return changes[a].t.Before(changes[b].t) })

	nodes := make([]model.Node, len(in.Base.Nodes))
	nodeIdx := map[string]int{}
	for i, n := range in.Base.Nodes {
		nodes[i] = n
		nodes[i].Allocated = copyResources(n.Allocated)
		nodeIdx[n.Name] = i
	}
	tenants := map[model.TenantID]model.Tenant{}
	for id, t := range in.Base.Tenants {
		t.Used = copyResources(t.Used)
		tenants[id] = t
	}
	pending := map[string]model.Job{}
	running := map[string]model.RunningJob{}
	book := func(key string, j model.Job, node string, sign int64) error {
		i, ok := nodeIdx[node]
		if !ok {
			return fmt.Errorf("replay: job %s on unknown node %q", key, node)
		}
		for r, q := range j.Requests {
			nodes[i].Allocated[r] += sign * q
			tenants[j.Tenant].Used[r] += sign * q
		}
		return nil
	}

	inKind, inReplay := map[string]Placement{}, map[string]Placement{}
	var order []string // recorded admission order
	next := 0
	for ci, c := range cycles {
		for ; next < len(changes) && !changes[next].t.After(c.t); next++ {
			ch := changes[next]
			if !ch.released {
				pending[ch.key] = in.Jobs[ch.job]
				continue
			}
			delete(pending, ch.key)
			if rj, ok := running[ch.key]; ok {
				if err := book(ch.key, rj.Job, rj.Node, -1); err != nil {
					return ReplayReport{}, err
				}
				delete(running, ch.key)
			}
		}

		snap := model.Snapshot{Now: c.t, Nodes: nodes, Tenants: tenants}
		keyOf := map[model.JobID]string{}
		for k, j := range pending {
			snap.Pending = append(snap.Pending, j)
			keyOf[j.ID] = k
		}
		for _, rj := range running {
			snap.Running = append(snap.Running, rj)
		}
		// Map order is random; policies only promise the same result for
		// the same snapshot.
		sort.Slice(snap.Pending, func(a, b int) bool { return snap.Pending[a].ID < snap.Pending[b].ID })
		sort.Slice(snap.Running, func(a, b int) bool { return snap.Running[a].Job.ID < snap.Running[b].Job.ID })

		admit := map[string]string{} // admissions applied to the state
		pos := 0
		for _, d := range policy.Admit(p, snap) {
			if !d.Admitted {
				continue
			}
			k := keyOf[d.Job]
			if _, ok := inReplay[k]; !ok {
				inReplay[k] = Placement{Cycle: ci, Pos: pos, Node: d.Node}
			}
			pos++
			if !resync {
				admit[k] = d.Node
			}
		}
		pos = 0
		for _, e := range c.lines {
			if !e.Admitted {
				continue
			}
			inKind[e.key()] = Placement{Cycle: ci, Pos: pos, Node: e.Node}
			order = append(order, e.key())
			pos++
			if resync {
				admit[e.key()] = e.Node
			}
		}
		for k, node := range admit {
			j, ok := pending[k]
			if !ok { // recorded admission of a job the log has not queued
				return ReplayReport{}, fmt.Errorf("replay: %s admitted but not queued", k)
			}
			if err := book(k, j, node, 1); err != nil {
				return ReplayReport{}, err
			}
			running[k] = model.RunningJob{Job: j, Node: node}
			delete(pending, k)
		}
	}

	rep := ReplayReport{Cycles: len(cycles), Admissions: len(order)}
	for _, k := range order {
		a := inKind[k]
		b, ok := inReplay[k]
		if ok && a == b {
			rep.Matched++
			continue
		}
		m := Mismatch{Job: k, Kind: a, Replay: b}
		first := a.Cycle
		switch {
		case !ok:
			m.Class, m.Replay = MismatchNever, Placement{Cycle: -1, Pos: -1}
		case a.Cycle != b.Cycle:
			m.Class = MismatchTiming
			first = min(a.Cycle, b.Cycle)
		case a.Node != b.Node:
			m.Class = MismatchNode
		default:
			m.Class = MismatchOrder
		}
		for _, ch := range changes {
			if d := ch.t.Sub(cycles[first].t); d > 0 && d <= cycles[first].read+LogDelay && ch.key != k {
				m.Race = true
			}
		}
		rep.Mismatches = append(rep.Mismatches, m)
	}
	return rep, nil
}

func copyResources(r model.ResourceList) model.ResourceList {
	out := model.ResourceList{}
	for k, v := range r {
		out[k] = v
	}
	return out
}
