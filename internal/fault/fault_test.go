package fault

import (
	"testing"

	v1alpha1 "github.com/Karthik0000007/NexusCompute/api/v1alpha1"
)

func TestFireNeedsEnvAndAnnotation(t *testing.T) {
	ann := map[string]string{v1alpha1.AnnotationFault: CrashAfterChildCreate}
	var nilInj *Injector
	if nilInj.Fire(CrashAfterChildCreate, ann) {
		t.Fatal("nil injector fired")
	}
	off := FromEnv(func(string) string { return "" }, nil)
	if off.Fire(CrashAfterChildCreate, ann) {
		t.Fatal("fired without NEXUS_FAULT")
	}
	on := FromEnv(func(k string) string {
		if k == "NEXUS_FAULT" {
			return " other , crash-after-child-create"
		}
		return ""
	}, nil)
	if on.Fire(CrashAfterChildCreate, nil) {
		t.Fatal("fired without the annotation")
	}
	crashed := ""
	on.Crash = func(p string) { crashed = p }
	if !on.Fire(CrashAfterChildCreate, ann) || crashed != CrashAfterChildCreate {
		t.Fatal("did not fire with env and annotation")
	}
}
