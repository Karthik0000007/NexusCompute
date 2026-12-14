// Package v1alpha1 is the NexusCompute API: the namespaced AIJob and the
// cluster-scoped TenantQueue, in the group compute.karthik0000007.github.io.
// The group is under a domain the project owner controls (ADR-0002).
//
// The +kubebuilder and +groupName comments are markers read by
// controller-gen: `make generate` writes zz_generated.deepcopy.go and
// `make manifests` writes the CRD YAML (including the CEL validation rules)
// to deploy/crds.
//
// +kubebuilder:object:generate=true
// +groupName=compute.karthik0000007.github.io
package v1alpha1

import (
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/scheme"
)

// Group is the API group. Labels and annotations use it as their prefix.
const Group = "compute.karthik0000007.github.io"

var (
	// GroupVersion is the group and version used to register these objects.
	GroupVersion = schema.GroupVersion{Group: Group, Version: "v1alpha1"}

	// SchemeBuilder registers the Go types with a runtime.Scheme, so that
	// clients know how to encode and decode them.
	SchemeBuilder = &scheme.Builder{GroupVersion: GroupVersion}

	// AddToScheme adds the types in this group-version to a scheme.
	AddToScheme = SchemeBuilder.AddToScheme
)

// Labels and annotations. Children (Jobs and their Pods) carry the labels;
// the annotations are set by nexusctl or by tests.
const (
	// LabelAIJob names the parent AIJob of a child Job or Pod.
	LabelAIJob = Group + "/aijob"
	// LabelAttempt is the attempt number (1, 2, ...) of a child Job or Pod.
	LabelAttempt = Group + "/attempt"
	// LabelTenant is the tenant ID, derived from the Namespace.
	LabelTenant = Group + "/tenant"

	// AnnotationUserID is a self-declared user ID set by nexusctl submit.
	// It is NOT authenticated (ADR-0009).
	AnnotationUserID = Group + "/user-id"
	// AnnotationFault opts an AIJob into a fault hook (internal/fault). It
	// has an effect only when the manager also runs with NEXUS_FAULT set.
	AnnotationFault = Group + "/fault"
	// AnnotationRerunOf names the AIJob that `nexusctl rerun` copied.
	AnnotationRerunOf = Group + "/rerun-of"
)

// TenantNamespacePrefix is the prefix of every tenant Namespace:
// tenant-<id> (ADR-0007).
const TenantNamespacePrefix = "tenant-"
