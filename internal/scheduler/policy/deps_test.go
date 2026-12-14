package policy

import (
	"os/exec"
	"strings"
	"testing"
)

// TestNoKubernetesDeps keeps the scheduling core free of Kubernetes types,
// so the simulator and the controller can share it and it stays fast to test.
func TestNoKubernetesDeps(t *testing.T) {
	pkgs := []string{
		"github.com/Karthik0000007/NexusCompute/internal/scheduler/...",
		"github.com/Karthik0000007/NexusCompute/internal/reasons",
	}
	out, err := exec.Command("go", append([]string{"list", "-deps"}, pkgs...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps: %v\n%s", err, out)
	}
	for _, dep := range strings.Fields(string(out)) {
		if strings.HasPrefix(dep, "k8s.io/") || strings.HasPrefix(dep, "sigs.k8s.io/") {
			t.Errorf("scheduling core depends on %s; keep Kubernetes types in internal/admission", dep)
		}
	}
}
