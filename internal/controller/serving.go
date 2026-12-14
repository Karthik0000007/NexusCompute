package controller

import (
	"context"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Karthik0000007/NexusCompute/api/v1alpha1"
	"github.com/Karthik0000007/NexusCompute/internal/admission"
	"github.com/Karthik0000007/NexusCompute/internal/reasons"
)

// serving handles an OnlineInference job: once admitted, it creates a
// Deployment and a Service named <aijob>-serve, and mirrors the
// Deployment's availability. There are no attempts or retries: Kubernetes
// restarts crashed serving Pods (FAILURE_MODEL F9).
func (s *step) serving(ctx context.Context) (ctrl.Result, error) {
	st := &s.aj.Status
	name := ServingName(s.aj.Name)
	key := client.ObjectKey{Namespace: s.aj.Namespace, Name: name}

	if s.aj.Spec.Cancel {
		for _, o := range []client.Object{&appsv1.Deployment{}, &corev1.Service{}} {
			o.SetNamespace(key.Namespace)
			o.SetName(key.Name)
			if err := s.r.Delete(ctx, o, client.PropagationPolicy(metav1.DeletePropagationBackground)); client.IgnoreNotFound(err) != nil {
				return ctrl.Result{}, err
			}
		}
		if rec := record(st, 1); rec != nil && rec.Reason == "" {
			rec.Result, rec.Reason, rec.EndTime = "Failed", string(reasons.Cancelled), timePtr(s.now)
		}
		s.finish(v1alpha1.PhaseCancelled, metav1.ConditionFalse, string(reasons.Cancelled))
		return ctrl.Result{}, nil
	}
	if !admission.Admitted(s.aj) {
		s.setPhase(v1alpha1.PhaseQueued)
		return ctrl.Result{}, nil
	}

	node := st.Admission.Node
	dep, svc, err := buildServing(s.aj, node, s.r.CheckpointClaim, s.r.Accels, s.r.Scheme)
	if err != nil {
		return ctrl.Result{}, err
	}
	for _, o := range []client.Object{dep, svc} {
		if err := s.r.Create(ctx, o); err != nil && !apierrors.IsAlreadyExists(err) {
			return ctrl.Result{}, err
		}
	}
	rec := ensureRecord(st, 1, name)
	rec.Node = node
	s.condition(v1alpha1.ConditionAdmitted, metav1.ConditionTrue, string(reasons.Admitted))

	var live appsv1.Deployment
	if err := s.r.Get(ctx, key, &live); err != nil {
		if apierrors.IsNotFound(err) { // just created; the cache has not seen it yet
			s.setPhase(v1alpha1.PhaseAdmitted)
			return ctrl.Result{RequeueAfter: s.r.RunningResync}, nil
		}
		return ctrl.Result{}, err
	}
	if live.Status.AvailableReplicas > 0 {
		rec.Result = "Running"
		if rec.StartTime == nil {
			rec.StartTime = timePtr(s.now)
		}
		if st.StartTime == nil {
			st.StartTime = rec.StartTime
		}
		s.setPhase(v1alpha1.PhaseRunning)
		s.condition(v1alpha1.ConditionRunning, metav1.ConditionTrue, "Available")
	} else {
		s.setPhase(v1alpha1.PhaseAdmitted)
		s.condition(v1alpha1.ConditionRunning, metav1.ConditionFalse, "Unavailable")
	}
	return ctrl.Result{RequeueAfter: s.r.RunningResync}, nil
}
