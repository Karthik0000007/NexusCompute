// Package doctor implements `nexusctl doctor`: a preflight check of the
// local development environment. Every failed check prints a concrete fix.
//
// Checks call external commands (docker, kind, kubectl) through the Runner
// interface, so unit tests can substitute canned output and never need a
// real cluster.
package doctor

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"

	"github.com/Karthik0000007/NexusCompute/internal/accelerator"
)

// ClusterName is the kind cluster created by `make dev-up`.
const ClusterName = "nexus"

// KubeContext is the kubeconfig context kind writes for ClusterName.
const KubeContext = "kind-" + ClusterName

// MinDockerMemory is the smallest Docker VM memory (bytes) at which the
// 3-node kind cluster plus one workload has been seen to run. Below it the
// check warns rather than fails.
const MinDockerMemory int64 = 4500 << 20 // ~4.4 GiB

// Runner runs a command and returns its combined stdout. It is an interface
// so tests can fake it (Go interfaces are satisfied implicitly: any type with
// this method set is a Runner).
type Runner interface {
	Run(ctx context.Context, name string, args ...string) (string, error)
	LookPath(name string) (string, error)
}

// ExecRunner runs real commands.
type ExecRunner struct{}

// Run executes name with args and returns stdout.
func (ExecRunner) Run(ctx context.Context, name string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if ee, ok := err.(*exec.ExitError); ok {
		return string(out), fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(ee.Stderr)))
	}
	return string(out), err
}

// LookPath reports where name is on PATH.
func (ExecRunner) LookPath(name string) (string, error) { return exec.LookPath(name) }

// Status is the outcome of one check.
type Status int

// Check outcomes.
const (
	OK Status = iota
	Warn
	Fail
)

// Result is one line of doctor output.
type Result struct {
	Name   string
	Status Status
	Detail string
	Fix    string // shown when Status != OK
}

// Run executes every check in order. Checks after a failed prerequisite are
// skipped with a Fail that names the prerequisite.
func Run(ctx context.Context, r Runner) []Result {
	var res []Result
	add := func(x Result) Result { res = append(res, x); return x }

	docker := add(checkDocker(ctx, r))
	if docker.Status != Fail {
		add(checkDockerMemory(ctx, r))
		add(checkCgroup(ctx, r))
	}
	kind := add(checkOnPath(r, "kind", "Install kind v0.33.0: `winget install Kubernetes.kind` (Windows) or see https://kind.sigs.k8s.io/docs/user/quick-start/"))
	kubectl := add(checkOnPath(r, "kubectl", "Install kubectl v1.37: `winget install Kubernetes.kubectl` or see https://kubernetes.io/docs/tasks/tools/"))
	if docker.Status == Fail || kind.Status == Fail {
		return res
	}
	add(checkOtherClusters(ctx, r))
	cluster := add(checkCluster(ctx, r))
	if cluster.Status == Fail || kubectl.Status == Fail {
		return res
	}
	add(checkSkew(ctx, r))
	add(checkNodes(ctx, r))
	return res
}

func checkDocker(ctx context.Context, r Runner) Result {
	res := Result{Name: "Docker daemon"}
	out, err := r.Run(ctx, "docker", "info", "--format", "{{.ServerVersion}}")
	if err != nil {
		res.Status, res.Detail = Fail, "not reachable"
		res.Fix = "Start Docker Desktop (WSL2 backend) and wait until it reports 'Engine running'."
		return res
	}
	res.Detail = "server " + strings.TrimSpace(out)
	return res
}

func checkDockerMemory(ctx context.Context, r Runner) Result {
	res := Result{Name: "Docker memory"}
	out, err := r.Run(ctx, "docker", "info", "--format", "{{.MemTotal}}")
	if err != nil {
		res.Status, res.Detail = Warn, "could not read MemTotal"
		res.Fix = "Run `docker info` and check 'Total Memory'."
		return res
	}
	n, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if err != nil {
		res.Status, res.Detail = Warn, "unexpected MemTotal "+strconv.Quote(strings.TrimSpace(out))
		return res
	}
	res.Detail = fmt.Sprintf("%.1f GiB available to containers", float64(n)/(1<<30))
	if n < MinDockerMemory {
		res.Status = Warn
		res.Fix = "Give WSL2 more memory: in %UserProfile%\\.wslconfig set [wsl2] memory=5GB and swap=8GB, then `wsl --shutdown` and restart Docker Desktop."
	}
	return res
}

// checkCgroup reports the cgroup version of the Docker host. kubelet >= 1.35
// refuses cgroup v1 unless failCgroupV1=false; deploy/kind/cluster.yaml.tmpl
// sets that, so v1 is a warning, not a failure.
func checkCgroup(ctx context.Context, r Runner) Result {
	res := Result{Name: "Docker cgroup version"}
	out, err := r.Run(ctx, "docker", "info", "--format", "{{.CgroupVersion}}")
	v := strings.TrimSpace(out)
	if err != nil || v == "" {
		res.Status, res.Detail = Warn, "unknown"
		return res
	}
	res.Detail = "v" + v
	if v == "1" {
		res.Status = Warn
		res.Detail += " (kind config sets failCgroupV1=false so kubelet 1.37 still starts)"
		res.Fix = "Optional: switch WSL2 to cgroup v2 by adding `kernelCommandLine = cgroup_no_v1=all` under [wsl2] in %UserProfile%\\.wslconfig, then `wsl --shutdown`."
	}
	return res
}

func checkOnPath(r Runner, bin, fix string) Result {
	res := Result{Name: bin + " on PATH"}
	p, err := r.LookPath(bin)
	if err != nil {
		res.Status, res.Detail, res.Fix = Fail, "not found", fix
		return res
	}
	res.Detail = p
	return res
}

func checkCluster(ctx context.Context, r Runner) Result {
	res := Result{Name: "kind cluster " + strconv.Quote(ClusterName)}
	out, err := r.Run(ctx, "kind", "get", "clusters")
	if err != nil {
		res.Status, res.Detail, res.Fix = Fail, err.Error(), "Check that Docker is running, then `make dev-up`."
		return res
	}
	for _, c := range strings.Fields(out) {
		if c == ClusterName {
			res.Detail = "exists"
			return res
		}
	}
	res.Status, res.Detail, res.Fix = Fail, "not found", "Create it with `make dev-up`."
	return res
}

// checkOtherClusters warns when other kind clusters are running: on an 8 GB
// laptop one extra control-plane (~1 GiB) is enough to make kubeadm time out
// while creating the nexus cluster (seen on 13 Dec 2026).
func checkOtherClusters(ctx context.Context, r Runner) Result {
	res := Result{Name: "other kind clusters running", Detail: "none"}
	out, err := r.Run(ctx, "docker", "ps", "--filter", "label=io.x-k8s.kind.cluster", "--format", "{{.Label \"io.x-k8s.kind.cluster\"}}")
	if err != nil {
		res.Status, res.Detail = Warn, "could not list containers"
		return res
	}
	seen := map[string]bool{}
	var others []string
	for _, c := range strings.Fields(out) {
		if c != ClusterName && !seen[c] {
			seen[c] = true
			others = append(others, c)
		}
	}
	if len(others) > 0 {
		res.Status = Warn
		res.Detail = strings.Join(others, ", ")
		res.Fix = "Each kind cluster uses ~1 GiB. Stop the ones you do not need while working on NexusCompute, e.g. `docker stop " + others[0] + "-control-plane` (`docker start` brings it back)."
	}
	return res
}

type versionInfo struct {
	ClientVersion struct{ Major, Minor, GitVersion string } `json:"clientVersion"`
	ServerVersion struct{ Major, Minor, GitVersion string } `json:"serverVersion"`
}

func checkSkew(ctx context.Context, r Runner) Result {
	res := Result{Name: "kubectl/server version skew"}
	out, err := r.Run(ctx, "kubectl", "version", "-o", "json", "--context", KubeContext)
	var v versionInfo
	if jerr := json.Unmarshal([]byte(out), &v); jerr != nil || v.ServerVersion.Minor == "" {
		res.Status, res.Detail = Fail, "cannot reach the API server"
		if err != nil {
			res.Detail += ": " + err.Error()
		}
		res.Fix = "Check `kubectl cluster-info --context " + KubeContext + "`; if the cluster is broken, `make dev-down dev-up`."
		return res
	}
	cm, _ := strconv.Atoi(strings.TrimSuffix(v.ClientVersion.Minor, "+"))
	sm, _ := strconv.Atoi(strings.TrimSuffix(v.ServerVersion.Minor, "+"))
	res.Detail = fmt.Sprintf("client %s, server %s", v.ClientVersion.GitVersion, v.ServerVersion.GitVersion)
	if d := cm - sm; d > 1 || d < -1 {
		res.Status = Warn
		res.Fix = fmt.Sprintf("kubectl supports ±1 minor version; install kubectl v1.%d (e.g. `winget install Kubernetes.kubectl`).", sm)
	}
	return res
}

type nodeList struct {
	Items []struct {
		Metadata struct {
			Name   string            `json:"name"`
			Labels map[string]string `json:"labels"`
		} `json:"metadata"`
		Status struct {
			Allocatable map[string]string `json:"allocatable"`
			Conditions  []struct {
				Type, Status string
			} `json:"conditions"`
		} `json:"status"`
	} `json:"items"`
}

func checkNodes(ctx context.Context, r Runner) Result {
	res := Result{Name: "nodes Ready + simulated GPUs"}
	out, err := r.Run(ctx, "kubectl", "get", "nodes", "-o", "json", "--context", KubeContext)
	var nl nodeList
	if err != nil || json.Unmarshal([]byte(out), &nl) != nil {
		res.Status, res.Detail, res.Fix = Fail, "cannot list nodes", "Check `kubectl get nodes --context "+KubeContext+"`."
		return res
	}
	var parts, problems []string
	for _, n := range nl.Items {
		ready := false
		for _, c := range n.Status.Conditions {
			if c.Type == "Ready" && c.Status == "True" {
				ready = true
			}
		}
		_, cp := n.Metadata.Labels["node-role.kubernetes.io/control-plane"]
		gpus := n.Status.Allocatable[accelerator.SimulatedGPU]
		switch {
		case !ready:
			problems = append(problems, n.Metadata.Name+" NotReady")
		case !cp && gpus == "":
			problems = append(problems, n.Metadata.Name+" has no simulated GPUs")
		}
		if cp {
			parts = append(parts, n.Metadata.Name+"(control-plane)")
		} else {
			parts = append(parts, fmt.Sprintf("%s(gpu=%s)", n.Metadata.Name, orDash(gpus)))
		}
	}
	res.Detail = strings.Join(parts, " ")
	if len(problems) > 0 {
		res.Status = Fail
		res.Detail += "; " + strings.Join(problems, ", ")
		res.Fix = "Wait a minute for nodes to become Ready, then re-run `hack/fake-gpus.sh` (part of `make dev-up`)."
	}
	return res
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// Print writes results as aligned lines and returns true if nothing failed.
func Print(w io.Writer, results []Result) bool {
	ok := true
	for _, r := range results {
		tag := map[Status]string{OK: "[ OK ]", Warn: "[WARN]", Fail: "[FAIL]"}[r.Status]
		fmt.Fprintf(w, "%s %s: %s\n", tag, r.Name, r.Detail)
		if r.Status != OK && r.Fix != "" {
			fmt.Fprintf(w, "       fix: %s\n", r.Fix)
		}
		if r.Status == Fail {
			ok = false
		}
	}
	return ok
}
