package controller

import (
	"context"
	"errors"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/Karthik0000007/NexusCompute/api/v1alpha1"
	"github.com/Karthik0000007/NexusCompute/internal/accelerator"
	"github.com/Karthik0000007/NexusCompute/internal/records"
)

func succeedWith(h *harness, job *batchv1.Job, node, message string) {
	h.t.Helper()
	h.createPod(job, node, corev1.PodSucceeded, func(p *corev1.Pod) {
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{
			Name: WorkloadContainer, Image: "nexus-train:dev", ImageID: "docker.io/library/nexus-train@sha256:feed",
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0, Message: message}},
		}}
	})
	h.setJobConditions(job, batchv1.JobCondition{Type: batchv1.JobSuccessCriteriaMet, Reason: "CompletionsReached"}, batchv1.JobCondition{Type: batchv1.JobComplete, Reason: "CompletionsReached"})
}

func TestFinishedAttemptIsRecorded(t *testing.T) {
	h := newHarness(t)
	store := records.NewMemory()
	h.rec.Records = store
	aj := h.submit("exp", 1, func(aj *v1alpha1.AIJob) {
		aj.Annotations = map[string]string{v1alpha1.AnnotationUserID: "u-7"}
		aj.Spec.Experiment = &v1alpha1.ExperimentSpec{Name: "cnn", CommitSHA: "abc1234"}
		aj.Spec.Checkpoint = &v1alpha1.CheckpointSpec{Enabled: true}
	})
	job := h.start("exp")
	succeedWith(h, job, h.workerA, `{"resumedFromEpoch": null, "lastEpoch": 3, "metrics": {"test_accuracy": 0.4125, "train_loss": 1.5}}`)
	h.reconcile("exp")

	got := h.expectPhase("exp", v1alpha1.PhaseSucceeded)
	a := got.Status.Attempts[0]
	if !a.Recorded || a.Metrics["test_accuracy"] != "0.4125" || a.ImageID != "docker.io/library/nexus-train@sha256:feed" {
		t.Fatalf("attempt %+v", a)
	}
	if c := findCond(got, v1alpha1.ConditionRecordsSynced); c == nil || c.Status != metav1.ConditionTrue {
		t.Fatalf("RecordsSynced %+v", c)
	}
	rows, _ := store.ListByJob(context.Background(), string(aj.UID))
	if len(rows) != 1 {
		t.Fatalf("%d records", len(rows))
	}
	r := rows[0]
	if r.TenantID != h.tenant || r.UserID != "u-7" || r.CommitSHA != "abc1234" || r.Metrics["test_accuracy"] != 0.4125 ||
		r.ImageDigest == "" || r.ConfigHash == "" || *r.LastEpoch != 3 || r.CheckpointPath != "exp-"+string(aj.UID)[:8] {
		t.Fatalf("record %+v", r)
	}
}

// F8: the store is down. The job still finishes; RecordsSynced is False
// and a retry is scheduled. When the store comes back, the record is
// written once.
func TestRecordsStoreDownDoesNotBlockTheJob(t *testing.T) {
	h := newHarness(t)
	store := records.NewMemory()
	store.Fail = errors.New("connection refused")
	h.rec.Records = store
	aj := h.submit("dbdown", 1)
	job := h.start("dbdown")
	succeedWith(h, job, h.workerA, `{"metrics": {"accuracy": 0.9}}`)
	res := h.reconcile("dbdown")

	got := h.expectPhase("dbdown", v1alpha1.PhaseSucceeded)
	if c := findCond(got, v1alpha1.ConditionRecordsSynced); c == nil || c.Status != metav1.ConditionFalse || c.Reason != "StoreUnavailable" {
		t.Fatalf("RecordsSynced %+v", c)
	}
	if got.Status.Attempts[0].Recorded || res.RequeueAfter != recordsRetry {
		t.Fatalf("recorded=%v requeue=%v", got.Status.Attempts[0].Recorded, res.RequeueAfter)
	}

	store.Fail = nil
	h.reconcile("dbdown")
	got = h.get("dbdown")
	if !got.Status.Attempts[0].Recorded || !metaTrue(got, v1alpha1.ConditionRecordsSynced) {
		t.Fatalf("not synced after recovery: %+v", got.Status)
	}
	if rows, _ := store.ListByJob(context.Background(), string(aj.UID)); len(rows) != 1 {
		t.Fatalf("%d rows", len(rows))
	}
}

func TestServingCreatesPinnedDeploymentAndService(t *testing.T) {
	h := newHarness(t)
	h.submit("api", 0, func(aj *v1alpha1.AIJob) {
		aj.Spec.WorkloadType = v1alpha1.OnlineInference
		aj.Spec.Resources.Accelerator = nil
		aj.Spec.Serving = &v1alpha1.ServingSpec{Port: 8000, Replicas: 2}
	})
	h.reconcile("api")
	h.admit()
	adm := h.get("api").Status.Admission
	if adm == nil || adm.Reason != "Admitted" {
		t.Fatalf("admission %+v", adm)
	}
	h.reconcile("api")
	h.expectPhase("api", v1alpha1.PhaseAdmitted)

	var dep appsv1.Deployment
	h.must(k8sClient.Get(h.ctx, client.ObjectKey{Namespace: h.ns, Name: "api-serve"}, &dep))
	if *dep.Spec.Replicas != 2 {
		t.Errorf("replicas %d", *dep.Spec.Replicas)
	}
	pod := dep.Spec.Template.Spec
	if pod.RestartPolicy != corev1.RestartPolicyAlways || pod.Containers[0].Ports[0].ContainerPort != 8000 || pod.Containers[0].ReadinessProbe == nil {
		t.Errorf("pod spec %+v", pod)
	}
	if v := pod.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms[0].MatchFields[0].Values[0]; v != adm.Node {
		t.Errorf("pinned to %s, admitted to %s", v, adm.Node)
	}
	var svc corev1.Service
	h.must(k8sClient.Get(h.ctx, client.ObjectKey{Namespace: h.ns, Name: "api-serve"}, &svc))
	if svc.Spec.Ports[0].Port != 8000 || svc.Spec.Selector[v1alpha1.LabelAIJob] != "api" {
		t.Errorf("service %+v", svc.Spec)
	}
	if len(h.childJobs("api")) != 0 {
		t.Error("serving must not create Jobs")
	}

	// The Deployment controller reports availability -> Running.
	dep.Status.Replicas, dep.Status.ReadyReplicas, dep.Status.AvailableReplicas = 2, 2, 2
	h.must(k8sClient.Status().Update(h.ctx, &dep))
	h.reconcile("api")
	h.expectPhase("api", v1alpha1.PhaseRunning)

	// Cancel removes both and keeps the AIJob.
	aj := h.get("api")
	aj.Spec.Cancel = true
	h.must(k8sClient.Update(h.ctx, aj))
	h.reconcile("api")
	h.expectPhase("api", v1alpha1.PhaseCancelled)
	err := k8sClient.Get(h.ctx, client.ObjectKey{Namespace: h.ns, Name: "api-serve"}, &svc)
	if !apierrors.IsNotFound(err) && svc.DeletionTimestamp == nil {
		t.Fatalf("service not deleted: %v", err)
	}
}

func TestServingReplicasCountAgainstQuota(t *testing.T) {
	h := newHarness(t)
	h.submit("api2", 1, func(aj *v1alpha1.AIJob) {
		aj.Spec.WorkloadType = v1alpha1.OnlineInference
		aj.Spec.Serving = &v1alpha1.ServingSpec{Port: 8000, Replicas: 2}
		aj.Spec.Resources.Accelerator = &v1alpha1.AcceleratorRequest{Kind: "simulated", Count: 3}
	})
	h.reconcile("api2")
	h.admit()
	// 2 replicas x 3 GPUs = 6 > tenant quota 4.
	adm := h.get("api2").Status.Admission
	if adm == nil || adm.Reason != "InsufficientQuota" || adm.Resource != accelerator.SimulatedGPU || adm.Requested != 6 {
		t.Fatalf("admission %+v", adm)
	}
}
