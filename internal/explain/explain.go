// Package explain turns an AIJob's neutral status (reason codes and
// numbers) into a short report in English or Japanese. It is the "render at
// display time" half of ADR-0008: nothing here is ever stored.
package explain

import (
	"strconv"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"

	v1alpha1 "github.com/Karthik0000007/NexusCompute/api/v1alpha1"
	"github.com/Karthik0000007/NexusCompute/internal/i18n"
	"github.com/Karthik0000007/NexusCompute/internal/reasons"
)

// Reasons returns the codes explain shows for job: the main reason ("why")
// and, for a job that is retrying or has failed, the reason of its last
// failed attempt. Either may be empty.
func Reasons(job *v1alpha1.AIJob) (main, lastFailure reasons.Code) {
	st := &job.Status
	last := lastFinished(st)
	switch st.Phase {
	case v1alpha1.PhaseQueued, v1alpha1.PhaseAdmitted, v1alpha1.PhaseRunning:
		if a := currentAdmission(st); a != nil {
			main = reasons.Code(a.Reason)
		}
	case v1alpha1.PhaseBackoffWaiting:
		main = reasons.BackoffWaiting
		if last != nil {
			lastFailure = reasons.Code(last.Reason)
		}
	case v1alpha1.PhaseSucceeded:
		main = reasons.Succeeded
	case v1alpha1.PhaseFailed:
		if last != nil {
			main = reasons.Code(last.Reason)
		}
	case v1alpha1.PhaseExhausted:
		main = reasons.RetriesExhausted
		if last != nil {
			lastFailure = reasons.Code(last.Reason)
		}
	case v1alpha1.PhaseCancelled:
		main = reasons.Cancelled
	}
	return main, lastFailure
}

// Explain renders the report. now and loc are injected so output is
// reproducible; stored times are UTC and are shown in loc.
func Explain(c *i18n.Catalog, l i18n.Lang, job *v1alpha1.AIJob, now time.Time, loc *time.Location) (string, error) {
	r := renderer{c: c, l: l, job: job, now: now, loc: loc}
	st := &job.Status
	main, lastFailure := Reasons(job)

	phase := string(st.Phase)
	if phase == "" {
		phase = "Unknown"
	}
	r.line("explain.header", i18n.Args{"namespace": job.Namespace, "name": job.Name, "type": string(job.Spec.WorkloadType)})
	r.line("explain.phase", i18n.Args{"phase": r.msg("phase."+phase, nil)})
	if st.Attempt > 0 {
		r.line("explain.attempt", i18n.Args{"attempt": st.Attempt, "max_attempts": maxAttempts(job)})
	}

	switch {
	case main != "":
		r.line("explain.why", i18n.Args{"reason": r.reason(main, r.mainArgs(main))})
	case st.Phase != "":
		r.line("explain.no_decision", nil)
	}
	if lastFailure != "" {
		if a := lastFinished(st); a != nil {
			r.line("explain.last_failure", i18n.Args{"reason": r.reason(lastFailure, r.attemptArgs(a))})
		}
	}
	if a := currentAdmission(st); a != nil && !st.Phase.Terminal() && st.Phase != v1alpha1.PhaseBackoffWaiting {
		r.line("explain.evaluated", i18n.Args{
			"policy": a.Policy,
			"time":   i18n.FormatTime(a.EvaluatedAt.Time, loc),
			"ago":    r.duration(now.Sub(a.EvaluatedAt.Time)),
		})
	}

	if len(st.Attempts) > 0 {
		r.line("explain.attempts", nil)
		for i := range st.Attempts {
			r.attemptLine(&st.Attempts[i])
		}
	}
	if r.err != nil {
		return "", r.err
	}
	return r.b.String(), nil
}

type renderer struct {
	c   *i18n.Catalog
	l   i18n.Lang
	job *v1alpha1.AIJob
	now time.Time
	loc *time.Location
	b   strings.Builder
	err error // first error; later calls become no-ops
}

func (r *renderer) msg(key string, args i18n.Args) string {
	if r.err != nil {
		return ""
	}
	s, err := r.c.Render(r.l, key, args)
	if err != nil {
		r.err = err
	}
	return s
}

func (r *renderer) line(key string, args i18n.Args) {
	s := r.msg(key, args)
	r.b.WriteString(s)
	r.b.WriteByte('\n')
}

func (r *renderer) reason(code reasons.Code, args i18n.Args) string {
	return r.msg(i18n.ReasonKey(code), args)
}

func (r *renderer) duration(d time.Duration) string {
	if r.err != nil {
		return ""
	}
	s, err := r.c.Duration(r.l, d)
	if err != nil {
		r.err = err
	}
	return s
}

// baseArgs supplies every placeholder a reason sentence may use, so a
// sentence can pick any of them; values that do not apply are "-".
func (r *renderer) baseArgs() i18n.Args {
	none := r.msg("explain.none", nil)
	return i18n.Args{
		"node": none, "attempt": r.job.Status.Attempt, "resource": none,
		"requested": none, "available": none, "position": none, "policy": none,
		"max_attempts": maxAttempts(r.job), "retry_at": none, "retry_in": none,
	}
}

func (r *renderer) mainArgs(code reasons.Code) i18n.Args {
	args := r.baseArgs()
	st := &r.job.Status
	if a := currentAdmission(st); a != nil {
		args["policy"] = a.Policy
		if a.Node != "" {
			args["node"] = a.Node
		}
		if a.QueuePosition > 0 {
			args["position"] = a.QueuePosition
		}
		if a.Resource != "" {
			args["resource"] = r.resourceName(a.Resource)
			args["requested"] = formatAmount(a.Resource, a.Requested)
			args["available"] = formatAmount(a.Resource, a.Available)
		}
	}
	if st.NextRetryAt != nil {
		args["retry_at"] = i18n.FormatTime(st.NextRetryAt.Time, r.loc)
		args["retry_in"] = r.duration(st.NextRetryAt.Time.Sub(r.now))
	}
	if a := lastFinished(st); a != nil {
		switch code {
		case reasons.Succeeded, reasons.DeadlineExceeded, reasons.PodFailed, reasons.NodeLost, reasons.PlacementRejected:
			args["attempt"] = a.Index
			if a.Node != "" {
				args["node"] = a.Node
			}
		}
	}
	return args
}

func (r *renderer) attemptArgs(a *v1alpha1.AttemptStatus) i18n.Args {
	args := r.baseArgs()
	args["attempt"] = a.Index
	if a.Node != "" {
		args["node"] = a.Node
	}
	return args
}

func (r *renderer) attemptLine(a *v1alpha1.AttemptStatus) {
	none := r.msg("explain.none", nil)
	result := a.Result
	if result == "" {
		result = "Pending"
	}
	node := a.Node
	if node == "" {
		node = none
	}
	s := r.msg("explain.attempt_line", i18n.Args{
		"index": a.Index, "job": a.JobName, "node": node, "result": r.msg("result."+result, nil),
	})
	if a.Reason != "" && a.Reason != string(reasons.Succeeded) {
		s += r.msg("explain.attempt_reason", i18n.Args{"reason": a.Reason})
	}
	if a.ResumedFromEpoch != nil || a.LastEpoch != nil {
		s += r.msg("explain.attempt_epochs", i18n.Args{"resumed": optInt(a.ResumedFromEpoch, none), "last": optInt(a.LastEpoch, none)})
	}
	r.b.WriteString(s)
	r.b.WriteByte('\n')
}

// resourceName localizes cpu, memory and GPU-like accelerator names; any
// other resource is shown by its Kubernetes name.
func (r *renderer) resourceName(res string) string {
	switch {
	case res == "cpu":
		return r.msg("resource.cpu", nil)
	case res == "memory":
		return r.msg("resource.memory", nil)
	case strings.HasSuffix(res, "/gpu"):
		return r.msg("resource.gpu", nil)
	}
	return res
}

// formatAmount shows amounts as Kubernetes quantities, which read the same
// in every language: 1500m CPU, 512Mi memory, 2 GPUs.
func formatAmount(res string, v int64) string {
	switch res {
	case "cpu":
		return resource.NewMilliQuantity(v, resource.DecimalSI).String()
	case "memory":
		return resource.NewQuantity(v, resource.BinarySI).String()
	}
	return strconv.FormatInt(v, 10)
}

func maxAttempts(job *v1alpha1.AIJob) int32 { return job.Spec.Scheduling.Retries() + 1 }

// currentAdmission returns the admission if it belongs to the current
// attempt.
func currentAdmission(st *v1alpha1.AIJobStatus) *v1alpha1.AdmissionStatus {
	if st.Admission != nil && st.Admission.Attempt == st.Attempt {
		return st.Admission
	}
	return nil
}

// lastFinished returns the latest attempt that has a result reason.
func lastFinished(st *v1alpha1.AIJobStatus) *v1alpha1.AttemptStatus {
	var out *v1alpha1.AttemptStatus
	for i := range st.Attempts {
		a := &st.Attempts[i]
		if a.Reason != "" && (out == nil || a.Index > out.Index) {
			out = a
		}
	}
	return out
}

func optInt(p *int32, none string) string {
	if p == nil {
		return none
	}
	return strconv.Itoa(int(*p))
}
