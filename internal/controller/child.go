package controller

import (
	"fmt"
	"strconv"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	v1alpha1 "github.com/Karthik0000007/NexusCompute/api/v1alpha1"
	"github.com/Karthik0000007/NexusCompute/internal/accelerator"
	"github.com/Karthik0000007/NexusCompute/internal/admission"
)

const (
	// WorkloadContainer is the name of the container that runs the user's
	// image.
	WorkloadContainer = "workload"
	// CheckpointMount is where the job's checkpoint directory is mounted
	// (FAILURE_MODEL §6). The workload gets it as NEXUS_CHECKPOINT_DIR.
	CheckpointMount = "/ckpt"
	// unreachableToleration is how long a child Pod stays bound to a node
	// that stopped responding before Kubernetes evicts it (FAILURE_MODEL §5).
	unreachableToleration int64 = 30
)

// ChildName is the deterministic name of attempt n's Job: <aijob>-a<n>.
// The API server's name uniqueness is what makes creating it idempotent.
func ChildName(aijob string, attempt int32) string {
	return fmt.Sprintf("%s-a%d", aijob, attempt)
}

// CheckpointSubPath is the job's directory on the tenant's checkpoint
// volume. Mounting it with subPath means a job sees only its own
// checkpoints. The UID suffix keeps a re-created AIJob with the same name
// from resuming an old run. Each attempt writes under attempt-<n>/
// (fencing).
func CheckpointSubPath(aj *v1alpha1.AIJob) string {
	uid := string(aj.UID)
	if len(uid) > 8 {
		uid = uid[:8]
	}
	return aj.Name + "-" + uid
}

// childLabels are carried by every child object and its Pods.
func childLabels(aj *v1alpha1.AIJob, attempt int32) map[string]string {
	return map[string]string{
		v1alpha1.LabelAIJob:   aj.Name,
		v1alpha1.LabelAttempt: strconv.Itoa(int(attempt)),
		v1alpha1.LabelTenant:  string(admission.TenantOf(aj.Namespace)),
	}
}

// podSpec is the workload Pod for one attempt, pinned to nodeName. The
// child Job (batch workloads) and the Deployment (serving) share it.
func podSpec(aj *v1alpha1.AIJob, attempt int32, nodeName, claim string, reg accelerator.Registry) (corev1.PodSpec, error) {
	labels := childLabels(aj, attempt)
	cpu, mem := aj.Spec.Resources.CPUQuantity(), aj.Spec.Resources.MemoryQuantity()
	res := corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: cpu, corev1.ResourceMemory: mem},
		Limits:   corev1.ResourceList{corev1.ResourceCPU: cpu, corev1.ResourceMemory: mem},
	}
	env := []corev1.EnvVar{
		{Name: "NEXUS_AIJOB", Value: aj.Name},
		{Name: "NEXUS_NAMESPACE", Value: aj.Namespace},
		{Name: "NEXUS_TENANT", Value: labels[v1alpha1.LabelTenant]},
		{Name: "NEXUS_ATTEMPT", Value: labels[v1alpha1.LabelAttempt]},
	}
	var tolerations []corev1.Toleration
	nodeSelector := map[string]string{}
	if req := aj.Spec.Resources.Accelerator; req != nil {
		acc, ok := reg.ByKind(req.Kind)
		if !ok {
			return corev1.PodSpec{}, fmt.Errorf("unknown accelerator kind %q", req.Kind)
		}
		p := acc.PodPatch(req.Count)
		for k, v := range p.Limits {
			res.Limits[k] = v
		}
		env = append(env, p.Env...)
		tolerations = append(tolerations, p.Tolerations...)
		for k, v := range p.NodeSelector {
			nodeSelector[k] = v
		}
	}

	pod := corev1.PodSpec{
		RestartPolicy:                 corev1.RestartPolicyNever,
		AutomountServiceAccountToken:  ptr(false),
		EnableServiceLinks:            ptr(false),
		TerminationGracePeriodSeconds: ptr(int64(10)),
		NodeSelector:                  nodeSelector,
		// Pin to the node the admission loop chose. matchFields on
		// metadata.name is exact (labels could be edited); kube-scheduler
		// still checks every hard constraint and may reject the Pod.
		Affinity: &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
			RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
				NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchFields: []corev1.NodeSelectorRequirement{{
					Key: "metadata.name", Operator: corev1.NodeSelectorOpIn, Values: []string{nodeName},
				}}}},
			},
		}},
		Tolerations: append(tolerations,
			corev1.Toleration{Key: corev1.TaintNodeUnreachable, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute, TolerationSeconds: ptr(unreachableToleration)},
			corev1.Toleration{Key: corev1.TaintNodeNotReady, Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoExecute, TolerationSeconds: ptr(unreachableToleration)},
		),
		Containers: []corev1.Container{{
			Name:                     WorkloadContainer,
			Image:                    aj.Spec.Image,
			ImagePullPolicy:          corev1.PullIfNotPresent,
			Command:                  aj.Spec.Command,
			Args:                     aj.Spec.Args,
			Resources:                res,
			TerminationMessagePolicy: corev1.TerminationMessageReadFile,
		}},
	}
	if len(pod.NodeSelector) == 0 {
		pod.NodeSelector = nil
	}
	if cp := aj.Spec.Checkpoint; cp != nil && cp.Enabled {
		env = append(env, corev1.EnvVar{Name: "NEXUS_CHECKPOINT_DIR", Value: CheckpointMount})
		pod.Volumes = []corev1.Volume{{Name: "checkpoints", VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim},
		}}}
		pod.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: "checkpoints", MountPath: CheckpointMount, SubPath: CheckpointSubPath(aj)}}
	}
	if srv := aj.Spec.Serving; srv != nil {
		env = append(env, corev1.EnvVar{Name: "PORT", Value: fmt.Sprint(srv.Port)})
		pod.RestartPolicy = corev1.RestartPolicyAlways
		pod.Containers[0].Ports = []corev1.ContainerPort{{Name: "http", ContainerPort: srv.Port}}
		pod.Containers[0].ReadinessProbe = &corev1.Probe{
			ProbeHandler:  corev1.ProbeHandler{TCPSocket: &corev1.TCPSocketAction{Port: intstr.FromString("http")}},
			PeriodSeconds: 5,
		}
	}
	pod.Containers[0].Env = append(env, aj.Spec.Env...)
	return pod, nil
}

// buildChild returns the Job for one attempt, pinned to nodeName.
func buildChild(aj *v1alpha1.AIJob, attempt int32, nodeName, claim string, reg accelerator.Registry, scheme *runtime.Scheme) (*batchv1.Job, error) {
	pod, err := podSpec(aj, attempt, nodeName, claim, reg)
	if err != nil {
		return nil, err
	}
	labels := childLabels(aj, attempt)
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: ChildName(aj.Name, attempt), Namespace: aj.Namespace, Labels: labels},
		Spec: batchv1.JobSpec{
			// The platform owns retries (ADR-0006): the Job never retries
			// on its own, so failures are never counted twice.
			BackoffLimit:          ptr(int32(0)),
			Parallelism:           ptr(int32(1)),
			Completions:           ptr(int32(1)),
			ActiveDeadlineSeconds: aj.Spec.Scheduling.ActiveDeadlineSeconds,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec:       pod,
			},
		},
	}
	// Controller owner reference: deleting the AIJob garbage-collects the
	// Job, and Owns(&batchv1.Job{}) maps Job events back to the AIJob.
	if err := controllerutil.SetControllerReference(aj, job, scheme); err != nil {
		return nil, err
	}
	return job, nil
}

// ServingName is the name of a serving job's Deployment and Service.
func ServingName(aijob string) string { return aijob + "-serve" }

// buildServing returns the Deployment and Service of an OnlineInference
// job. Serving has a single "attempt": Kubernetes restarts its Pods
// (FAILURE_MODEL F9), and the Pods stay pinned to the admitted node.
func buildServing(aj *v1alpha1.AIJob, nodeName, claim string, reg accelerator.Registry, scheme *runtime.Scheme) (*appsv1.Deployment, *corev1.Service, error) {
	pod, err := podSpec(aj, 1, nodeName, claim, reg)
	if err != nil {
		return nil, nil, err
	}
	labels := childLabels(aj, 1)
	selector := map[string]string{v1alpha1.LabelAIJob: aj.Name, v1alpha1.LabelAttempt: "1"}
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: ServingName(aj.Name), Namespace: aj.Namespace, Labels: labels},
		Spec: appsv1.DeploymentSpec{
			Replicas: ptr(aj.Spec.Serving.Replicas),
			Selector: &metav1.LabelSelector{MatchLabels: selector},
			Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: labels}, Spec: pod},
		},
	}
	if *dep.Spec.Replicas < 1 {
		dep.Spec.Replicas = ptr(int32(1))
	}
	svc := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Name: ServingName(aj.Name), Namespace: aj.Namespace, Labels: labels},
		Spec: corev1.ServiceSpec{
			Selector: selector,
			Ports:    []corev1.ServicePort{{Name: "http", Port: aj.Spec.Serving.Port, TargetPort: intstr.FromString("http")}},
		},
	}
	for _, o := range []metav1.Object{dep, svc} {
		if err := controllerutil.SetControllerReference(aj, o, scheme); err != nil {
			return nil, nil, err
		}
	}
	return dep, svc, nil
}

func ptr[T any](v T) *T { return &v }
