package controller

import (
	"context"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1alpha1 "github.com/Karthik0000007/NexusCompute/api/v1alpha1"
	"github.com/Karthik0000007/NexusCompute/internal/admission"
	"github.com/Karthik0000007/NexusCompute/internal/records"
)

// syncRecords writes every finished, not yet recorded attempt to the
// records store and marks it recorded. If the store is down it sets
// RecordsSynced=False and asks to be retried; the job's lifecycle does not
// wait for it (FAILURE_MODEL F8). It returns the retry delay, or 0.
func (r *AIJobReconciler) syncRecords(ctx context.Context, aj *v1alpha1.AIJob, now time.Time) time.Duration {
	if r.Records == nil || aj.Spec.WorkloadType == v1alpha1.OnlineInference {
		return 0
	}
	st := &aj.Status
	ckpt := ""
	if cp := aj.Spec.Checkpoint; cp != nil && cp.Enabled {
		ckpt = CheckpointSubPath(aj)
	}
	pending := false
	for i := range st.Attempts {
		a := &st.Attempts[i]
		if a.Reason == "" || a.Recorded {
			continue
		}
		pending = true
		rec := records.FromStatus(aj, a, string(admission.TenantOf(aj.Namespace)), ckpt)
		if err := r.Records.UpsertAttempt(ctx, rec); err != nil {
			log.FromContext(ctx).Error(err, "records store unavailable; will retry", "attempt", a.Index)
			setCondition(aj, v1alpha1.ConditionRecordsSynced, metav1.ConditionFalse, "StoreUnavailable", now)
			return recordsRetry
		}
		a.Recorded = true
	}
	if pending {
		setCondition(aj, v1alpha1.ConditionRecordsSynced, metav1.ConditionTrue, "Synced", now)
	}
	return 0
}
