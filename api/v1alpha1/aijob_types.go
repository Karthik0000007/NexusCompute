package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// WorkloadType is the kind of AI workload.
// +kubebuilder:validation:Enum=Training;BatchInference;OnlineInference
type WorkloadType string

const (
	Training        WorkloadType = "Training"
	BatchInference  WorkloadType = "BatchInference"
	OnlineInference WorkloadType = "OnlineInference"
)

// AIJobSpec is what the user asks for. The fields that the admission loop
// accounts for (workload type, resources, scheduling) are immutable once
// set, so a running job's quota usage can never change under the scheduler.
// +kubebuilder:validation:XValidation:rule="has(self.serving) == (self.workloadType == 'OnlineInference')",message="spec.serving must be set if and only if workloadType is OnlineInference"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.cancel) || !oldSelf.cancel || (has(self.cancel) && self.cancel)",message="cancel cannot be undone"
type AIJobSpec struct {
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="workloadType is immutable"
	WorkloadType WorkloadType `json:"workloadType"`

	// Image is the container image that runs the workload.
	// +kubebuilder:validation:MinLength=1
	Image string `json:"image"`
	// +optional
	Command []string `json:"command,omitempty"`
	// +optional
	Args []string `json:"args,omitempty"`
	// Env is passed to the workload container, after the platform's own
	// NEXUS_* variables.
	// +optional
	Env []corev1.EnvVar `json:"env,omitempty"`

	// +kubebuilder:default={}
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="resources are immutable"
	Resources JobResources `json:"resources,omitempty"`

	// +kubebuilder:default={}
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="scheduling is immutable"
	Scheduling SchedulingSpec `json:"scheduling,omitempty"`

	// +optional
	Checkpoint *CheckpointSpec `json:"checkpoint,omitempty"`
	// +optional
	Experiment *ExperimentSpec `json:"experiment,omitempty"`
	// +optional
	Serving *ServingSpec `json:"serving,omitempty"`

	// Cancel stops the job. The AIJob and its history are kept;
	// `nexusctl cancel` sets this field. It cannot be unset (the rule is on
	// the spec, because a field rule does not run when the field is
	// removed, and Go clients omit a false value).
	// +optional
	Cancel bool `json:"cancel,omitempty"`
}

// JobResources are the requests of one attempt. Requests equal limits.
//
// CPU and Memory are pointers so that "not set" is distinguishable from
// zero: a Go client leaves them out and the API server applies the
// default. Read them with CPUQuantity and MemoryQuantity.
type JobResources struct {
	// +kubebuilder:default="100m"
	// +optional
	CPU *resource.Quantity `json:"cpu,omitempty"`
	// +kubebuilder:default="128Mi"
	// +optional
	Memory *resource.Quantity `json:"memory,omitempty"`
	// +optional
	Accelerator *AcceleratorRequest `json:"accelerator,omitempty"`
}

// Defaults that match the CRD defaults, for objects that were never
// through the API server (unit tests, dry runs).
var (
	DefaultCPU        = resource.MustParse("100m")
	DefaultMemory     = resource.MustParse("128Mi")
	DefaultMaxRetries = int32(3)
)

// CPUQuantity returns the CPU request, or the default if unset.
func (r JobResources) CPUQuantity() resource.Quantity {
	if r.CPU == nil {
		return DefaultCPU.DeepCopy()
	}
	return r.CPU.DeepCopy()
}

// MemoryQuantity returns the memory request, or the default if unset.
func (r JobResources) MemoryQuantity() resource.Quantity {
	if r.Memory == nil {
		return DefaultMemory.DeepCopy()
	}
	return r.Memory.DeepCopy()
}

// AcceleratorRequest asks for whole devices of one kind.
type AcceleratorRequest struct {
	// Kind selects an accelerator implementation. Only "simulated" exists:
	// an extended resource patched onto kind nodes, with no real device.
	// +kubebuilder:validation:Enum=simulated
	Kind string `json:"kind"`
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=8
	Count int32 `json:"count"`
}

// SchedulingSpec controls ordering and retries.
type SchedulingSpec struct {
	// +kubebuilder:validation:Enum=standard;best-effort
	// +kubebuilder:default=standard
	PriorityClass string `json:"priorityClass,omitempty"`
	// Priority is a tie-break inside the class.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	// +optional
	Priority int32 `json:"priority,omitempty"`
	// MaxRetries is the number of retries after the first attempt. It is a
	// pointer so that an explicit 0 ("never retry") survives a Go client;
	// read it with Retries.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=10
	// +kubebuilder:default=3
	// +optional
	MaxRetries *int32 `json:"maxRetries,omitempty"`
	// ActiveDeadlineSeconds limits each attempt. A timed-out job is not
	// retried.
	// +kubebuilder:validation:Minimum=1
	// +optional
	ActiveDeadlineSeconds *int64 `json:"activeDeadlineSeconds,omitempty"`
}

// Retries returns MaxRetries, or the default if unset.
func (s SchedulingSpec) Retries() int32 {
	if s.MaxRetries == nil {
		return DefaultMaxRetries
	}
	return *s.MaxRetries
}

// CheckpointSpec turns on the shared checkpoint volume. The platform picks
// the path and passes it as NEXUS_CHECKPOINT_DIR; each attempt writes under
// attempt-<n>/ (fencing, ADR-0006).
type CheckpointSpec struct {
	Enabled bool `json:"enabled"`
}

// ExperimentSpec is copied into the experiment record. It holds no personal
// data.
type ExperimentSpec struct {
	// +optional
	Name string `json:"name,omitempty"`
	// +optional
	Model string `json:"model,omitempty"`
	// +optional
	Dataset string `json:"dataset,omitempty"`
	// +kubebuilder:validation:Pattern=`^[0-9a-f]{7,40}$`
	// +optional
	CommitSHA string `json:"commitSHA,omitempty"`
	// +optional
	Config map[string]string `json:"config,omitempty"`
}

// ServingSpec configures an OnlineInference job (M4).
type ServingSpec struct {
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	Port int32 `json:"port"`
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=2
	// +kubebuilder:default=1
	Replicas int32 `json:"replicas,omitempty"`
}

// AIJobPhase is a coarse summary of the job's state.
type AIJobPhase string

const (
	PhaseQueued         AIJobPhase = "Queued"
	PhaseAdmitted       AIJobPhase = "Admitted"
	PhaseRunning        AIJobPhase = "Running"
	PhaseBackoffWaiting AIJobPhase = "BackoffWaiting"
	PhaseSucceeded      AIJobPhase = "Succeeded"
	PhaseFailed         AIJobPhase = "Failed"
	PhaseExhausted      AIJobPhase = "Exhausted"
	PhaseCancelled      AIJobPhase = "Cancelled"
)

// Terminal reports whether no more attempts will start.
func (p AIJobPhase) Terminal() bool {
	switch p {
	case PhaseSucceeded, PhaseFailed, PhaseExhausted, PhaseCancelled:
		return true
	}
	return false
}

// Condition types.
const (
	ConditionAdmitted = "Admitted"
	ConditionRunning  = "Running"
	ConditionFinished = "Finished"
	// ConditionRecordsSynced is False while finished attempts could not be
	// written to the records store. The job's lifecycle does not wait for it.
	ConditionRecordsSynced = "RecordsSynced"
)

// AIJobStatus is written by the platform only. It stores reason codes and
// numbers, never sentences: nexusctl renders them in English or Japanese
// (ADR-0008). Times are UTC.
//
// Writers: the admission loop writes only .admission; the reconciler writes
// every other field (ADR-0003).
type AIJobStatus struct {
	// +optional
	Phase AIJobPhase `json:"phase,omitempty"`
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// Attempt is the current attempt, starting at 1. The reconciler derives
	// it as max(this field, the highest attempt label among the children),
	// so a crash between creating a child and recording it cannot skip or
	// repeat an attempt.
	// +optional
	Attempt int32 `json:"attempt,omitempty"`
	// Admission is the latest admission decision. It applies to the current
	// attempt only if .admission.attempt equals .attempt.
	// +optional
	Admission *AdmissionStatus `json:"admission,omitempty"`
	// Attempts records every attempt that got a child Job.
	// +optional
	// +listType=map
	// +listMapKey=index
	Attempts []AttemptStatus `json:"attempts,omitempty"`
	// NextRetryAt is when a BackoffWaiting job re-enters the queue. It is
	// stored here, not in controller memory, so it survives a restart.
	// +optional
	NextRetryAt *metav1.Time `json:"nextRetryAt,omitempty"`
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
	// StartTime is when the first attempt's Pod started running.
	// +optional
	StartTime *metav1.Time `json:"startTime,omitempty"`
	// CompletionTime is when the job reached a terminal phase.
	// +optional
	CompletionTime *metav1.Time `json:"completionTime,omitempty"`
}

// AdmissionStatus is one admission decision, in neutral form.
type AdmissionStatus struct {
	// Reason is a code from internal/reasons, e.g. Admitted or
	// InsufficientQuota.
	Reason string `json:"reason"`
	// Resource is the resource behind a shortfall ("cpu", "memory" or an
	// accelerator resource name).
	// +optional
	Resource string `json:"resource,omitempty"`
	// Requested and Available are in the resource's base unit (millicores,
	// bytes, devices).
	// +optional
	Requested int64 `json:"requested,omitempty"`
	// +optional
	Available int64 `json:"available,omitempty"`
	// QueuePosition is 1-based, in the order the policy used.
	// +optional
	QueuePosition int32 `json:"queuePosition,omitempty"`
	// Node is the chosen node when Reason is Admitted.
	// +optional
	Node string `json:"node,omitempty"`
	// Policy is the policy preset that made the decision.
	Policy string `json:"policy"`
	// Attempt is the attempt this decision is for.
	Attempt int32 `json:"attempt"`
	// EvaluatedAt is when the decision was made.
	EvaluatedAt metav1.Time `json:"evaluatedAt"`
}

// AttemptStatus is the record of one attempt.
type AttemptStatus struct {
	Index   int32  `json:"index"`
	JobName string `json:"jobName"`
	// +optional
	Node string `json:"node,omitempty"`
	// Result is Running, Succeeded or Failed; empty before the Pod runs.
	// +optional
	Result string `json:"result,omitempty"`
	// Reason is a code from internal/reasons for a finished attempt.
	// +optional
	Reason string `json:"reason,omitempty"`
	// +optional
	StartTime *metav1.Time `json:"startTime,omitempty"`
	// +optional
	EndTime *metav1.Time `json:"endTime,omitempty"`
	// ExitCode of the workload container, if it terminated.
	// +optional
	ExitCode *int32 `json:"exitCode,omitempty"`
	// ResumedFromEpoch and LastEpoch come from the workload's termination
	// message (JSON); they are empty for workloads that do not report them.
	// +optional
	ResumedFromEpoch *int32 `json:"resumedFromEpoch,omitempty"`
	// +optional
	LastEpoch *int32 `json:"lastEpoch,omitempty"`
	// Metrics are the workload's final metrics from its termination
	// message, formatted as decimal strings (CRDs avoid floats).
	// +optional
	Metrics map[string]string `json:"metrics,omitempty"`
	// ImageID is the image digest the container actually ran, as reported
	// by the kubelet.
	// +optional
	ImageID string `json:"imageID,omitempty"`
	// Recorded is true once the finished attempt is stored in the
	// experiment records (internal/records). Upserts are idempotent, so a
	// crash before this is set only repeats the write.
	// +optional
	Recorded bool `json:"recorded,omitempty"`
}

// AIJob is one AI workload: a training run, a batch inference run or a
// model server. Its tenant is its Namespace (tenant-<id>).
//
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=aij
// +kubebuilder:printcolumn:name="Type",type=string,JSONPath=`.spec.workloadType`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Attempt",type=integer,JSONPath=`.status.attempt`
// +kubebuilder:printcolumn:name="Node",type=string,JSONPath=`.status.admission.node`
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=`.status.admission.reason`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:validation:XValidation:rule="size(self.metadata.name) <= 50",message="name must be at most 50 characters (child Job names add -a<n>)"
type AIJob struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec AIJobSpec `json:"spec"`
	// +optional
	Status AIJobStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// AIJobList is a list of AIJobs.
type AIJobList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []AIJob `json:"items"`
}

func init() {
	SchemeBuilder.Register(&AIJob{}, &AIJobList{})
}
