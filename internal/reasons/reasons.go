// Package reasons defines the machine-readable reason codes that the
// scheduler and controller store in AIJob status. Codes are CamelCase
// English, following Kubernetes API conventions; people never read them
// directly. nexusctl renders them into English or Japanese sentences
// through internal/i18n ("store neutral, render at display time").
//
// This package must not import Kubernetes packages: the pure-Go scheduler
// policy depends on it.
package reasons

import "time"

// Code is a reason code, e.g. "InsufficientQuota".
type Code string

// The reason codes. Every code must have a reviewed sentence in both
// message catalogs; the golden tests iterate over All(), so adding a code
// here without adding its translations makes the tests fail.
const (
	// Admitted: the admission loop chose a node and reserved quota.
	Admitted Code = "Admitted"
	// InsufficientQuota: the tenant's remaining quota is below the request.
	InsufficientQuota Code = "InsufficientQuota"
	// NoFittingNode: no Ready node has enough free resources right now.
	NoFittingNode Code = "NoFittingNode"
	// WaitingBehindHead: a strict (FIFO) policy keeps this job behind a
	// job ahead of it that cannot be admitted yet (head-of-line blocking).
	WaitingBehindHead Code = "WaitingBehindHead"
	// AcceleratorUnknown: no node advertises the requested accelerator.
	AcceleratorUnknown Code = "AcceleratorUnknown"
	// BackoffWaiting: the previous attempt failed; waiting for the retry delay.
	BackoffWaiting Code = "BackoffWaiting"
	// PlacementRejected: the Pod stayed Pending on the chosen node.
	PlacementRejected Code = "PlacementRejected"
	// NodeLost: the node running the attempt stopped reporting Ready.
	NodeLost Code = "NodeLost"
	// PodFailed: the workload container exited with an error.
	PodFailed Code = "PodFailed"
	// DeadlineExceeded: the attempt ran longer than activeDeadlineSeconds.
	DeadlineExceeded Code = "DeadlineExceeded"
	// RetriesExhausted: the last allowed attempt failed.
	RetriesExhausted Code = "RetriesExhausted"
	// Cancelled: a user cancelled the job.
	Cancelled Code = "Cancelled"
	// Succeeded: the workload finished successfully.
	Succeeded Code = "Succeeded"
)

// All returns every reason code in a stable order.
func All() []Code {
	return []Code{
		Admitted, InsufficientQuota, NoFittingNode, WaitingBehindHead,
		AcceleratorUnknown, BackoffWaiting, PlacementRejected, NodeLost,
		PodFailed, DeadlineExceeded, RetriesExhausted, Cancelled, Succeeded,
	}
}

// Details carries the numbers behind a reason, so that a sentence such as
// "GPU quota is short (requested 2, available 1)" can be rendered in any
// language without parsing English text.
type Details struct {
	Resource      string     // e.g. "gpu", "cpu", "memory"
	Requested     int64      // in the resource's base unit
	Available     int64      // in the resource's base unit
	QueuePosition int32      // 1-based; 0 means not queued
	Node          string     // chosen or lost node
	Attempt       int32      // current attempt, starting at 1
	MaxRetries    int32      // from the job spec
	RetryAt       *time.Time // when BackoffWaiting ends
}
