package doctor

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

// fakeRunner returns canned output keyed by the full command line.
type fakeRunner struct {
	out   map[string]string
	fail  map[string]bool
	paths map[string]bool
}

func (f fakeRunner) Run(_ context.Context, name string, args ...string) (string, error) {
	key := strings.Join(append([]string{name}, args...), " ")
	if f.fail[key] {
		return "", errors.New("exit status 1")
	}
	return f.out[key], nil
}

func (f fakeRunner) LookPath(name string) (string, error) {
	if f.paths[name] {
		return "/usr/bin/" + name, nil
	}
	return "", errors.New("not found")
}

const healthyNodes = `{"items":[
 {"metadata":{"name":"nexus-control-plane","labels":{"node-role.kubernetes.io/control-plane":""}},
  "status":{"allocatable":{"cpu":"16"},"conditions":[{"type":"Ready","status":"True"}]}},
 {"metadata":{"name":"nexus-worker","labels":{}},
  "status":{"allocatable":{"sim.karthik0000007.github.io/gpu":"4"},"conditions":[{"type":"Ready","status":"True"}]}},
 {"metadata":{"name":"nexus-worker2","labels":{}},
  "status":{"allocatable":{"sim.karthik0000007.github.io/gpu":"2"},"conditions":[{"type":"Ready","status":"True"}]}}]}`

func healthy() fakeRunner {
	return fakeRunner{
		out: map[string]string{
			"docker info --format {{.ServerVersion}}":        "29.1.0\n",
			"docker info --format {{.MemTotal}}":             "5368709120\n",
			"docker info --format {{.CgroupVersion}}":        "2\n",
			"kind get clusters":                              "nexus\n",
			"kubectl version -o json --context kind-nexus":   `{"clientVersion":{"minor":"37","gitVersion":"v1.37.0"},"serverVersion":{"minor":"37","gitVersion":"v1.37.0"}}`,
			"kubectl get nodes -o json --context kind-nexus": healthyNodes,
		},
		fail:  map[string]bool{},
		paths: map[string]bool{"kind": true, "kubectl": true},
	}
}

func TestRunHealthy(t *testing.T) {
	res := Run(context.Background(), healthy())
	var buf bytes.Buffer
	if !Print(&buf, res) {
		t.Fatalf("healthy environment reported failure:\n%s", buf.String())
	}
	for _, r := range res {
		if r.Status != OK {
			t.Errorf("%s: status %v, want OK (%s)", r.Name, r.Status, r.Detail)
		}
	}
	if !strings.Contains(buf.String(), "nexus-worker(gpu=4)") {
		t.Errorf("output does not show worker GPUs:\n%s", buf.String())
	}
}

func TestRunProblems(t *testing.T) {
	tests := []struct {
		name     string
		mutate   func(*fakeRunner)
		check    string
		want     Status
		fixMatch string
	}{
		{"docker down", func(f *fakeRunner) { f.fail["docker info --format {{.ServerVersion}}"] = true },
			"Docker daemon", Fail, "Start Docker Desktop"},
		{"low memory", func(f *fakeRunner) { f.out["docker info --format {{.MemTotal}}"] = "3000000000" },
			"Docker memory", Warn, ".wslconfig"},
		{"cgroup v1", func(f *fakeRunner) { f.out["docker info --format {{.CgroupVersion}}"] = "1\n" },
			"Docker cgroup version", Warn, "cgroup_no_v1=all"},
		{"no kind", func(f *fakeRunner) { f.paths["kind"] = false },
			"kind on PATH", Fail, "winget install Kubernetes.kind"},
		{"no cluster", func(f *fakeRunner) { f.out["kind get clusters"] = "other\n" },
			`kind cluster "nexus"`, Fail, "make dev-up"},
		{"other kind cluster", func(f *fakeRunner) {
			f.out[`docker ps --filter label=io.x-k8s.kind.cluster --format {{.Label "io.x-k8s.kind.cluster"}}`] = "nexus\nmimamori\nnexus\n"
		}, "other kind clusters running", Warn, "docker stop mimamori-control-plane"},
		{"skew", func(f *fakeRunner) {
			f.out["kubectl version -o json --context kind-nexus"] = `{"clientVersion":{"minor":"34","gitVersion":"v1.34.1"},"serverVersion":{"minor":"37","gitVersion":"v1.37.0"}}`
		}, "kubectl/server version skew", Warn, "v1.37"},
		{"no gpus", func(f *fakeRunner) {
			f.out["kubectl get nodes -o json --context kind-nexus"] = strings.ReplaceAll(healthyNodes, `"sim.karthik0000007.github.io/gpu":"2"`, `"cpu":"16"`)
		}, "nodes Ready + simulated GPUs", Fail, "fake-gpus.sh"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := healthy()
			tc.mutate(&f)
			var found bool
			for _, r := range Run(context.Background(), f) {
				if r.Name != tc.check {
					continue
				}
				found = true
				if r.Status != tc.want {
					t.Errorf("status = %v, want %v (%s)", r.Status, tc.want, r.Detail)
				}
				if !strings.Contains(r.Fix, tc.fixMatch) {
					t.Errorf("fix %q does not mention %q", r.Fix, tc.fixMatch)
				}
			}
			if !found {
				t.Fatalf("check %q did not run", tc.check)
			}
		})
	}
}
