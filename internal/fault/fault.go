// Package fault provides opt-in crash points for failure tests. A fault
// fires only when the process enables it (NEXUS_FAULT=<point>[,<point>])
// AND the object carries the annotation
// compute.karthik0000007.github.io/fault=<point>, so a stray annotation in
// a normal cluster does nothing.
package fault

import (
	"errors"
	"strings"

	v1alpha1 "github.com/Karthik0000007/NexusCompute/api/v1alpha1"
)

// CrashAfterChildCreate fires right after a child Job is created and
// before the AIJob status records it: the worst moment for a crash
// (FAILURE_MODEL §4).
const CrashAfterChildCreate = "crash-after-child-create"

// ErrInjected is returned by a fault that fired without a Crash function
// (in tests), so the caller stops exactly where a crash would have.
var ErrInjected = errors.New("fault: injected crash")

// Injector holds the enabled fault points. The zero value and nil are
// valid and never fire.
type Injector struct {
	enabled map[string]bool
	// Crash is called when a fault fires; the manager passes a function
	// that exits the process. Tests leave it nil.
	Crash func(point string)
}

// FromEnv reads NEXUS_FAULT.
func FromEnv(getenv func(string) string, crash func(point string)) *Injector {
	i := &Injector{enabled: map[string]bool{}, Crash: crash}
	for _, p := range strings.Split(getenv("NEXUS_FAULT"), ",") {
		if p = strings.TrimSpace(p); p != "" {
			i.enabled[p] = true
		}
	}
	return i
}

// Enable turns a point on (for tests).
func (i *Injector) Enable(point string) *Injector {
	if i.enabled == nil {
		i.enabled = map[string]bool{}
	}
	i.enabled[point] = true
	return i
}

// Fire reports whether the fault point fires for an object with these
// annotations, calling Crash first if it is set.
func (i *Injector) Fire(point string, annotations map[string]string) bool {
	if i == nil || !i.enabled[point] || annotations[v1alpha1.AnnotationFault] != point {
		return false
	}
	if i.Crash != nil {
		i.Crash(point)
	}
	return true
}
