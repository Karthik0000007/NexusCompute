// Package doctor implements `nexusctl doctor`: a preflight check of the
// local development environment. Every failed check prints a concrete fix,
// in English or Japanese.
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
	"github.com/Karthik0000007/NexusCompute/internal/i18n"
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

// Msg is a catalog key with its values, or raw data (a path, a version, an
// error from a tool) that is shown as it is in every language.
type Msg struct {
	Key  string
	Args i18n.Args
	Raw  string // used when Key is empty
}

func raw(s string) Msg { return Msg{Raw: s} }

func text(key string, args i18n.Args) Msg { return Msg{Key: key, Args: args} }

// Result is one line of doctor output. Like the platform's status, it holds
// neutral data; Print renders it in the user's language.
type Result struct {
	Check  string // "docker", "memory", ...: the catalog key is doctor.check.<Check>
	Args   i18n.Args
	Status Status
	Detail []Msg
	Fix    Msg // shown when Status != OK; may be empty
}

// Run executes every check in order. Checks whose prerequisite failed are
// skipped; the failed prerequisite is in the output.
func Run(ctx context.Context, r Runner) []Result {
	var res []Result
	add := func(x Result) Result { res = append(res, x); return x }

	docker := add(checkDocker(ctx, r))
	if docker.Status != Fail {
		add(checkDockerMemory(ctx, r))
		add(checkCgroup(ctx, r))
	}
	kind := add(checkOnPath(r, "kind", "doctor.fix.install_kind"))
	kubectl := add(checkOnPath(r, "kubectl", "doctor.fix.install_kubectl"))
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

func (r *Result) set(s Status, fix Msg, detail ...Msg) {
	r.Status, r.Fix, r.Detail = s, fix, detail
}

func checkDocker(ctx context.Context, r Runner) Result {
	res := Result{Check: "docker"}
	out, err := r.Run(ctx, "docker", "info", "--format", "{{.ServerVersion}}")
	if err != nil {
		res.set(Fail, text("doctor.fix.start_docker", nil), text("doctor.detail.unreachable", nil))
		return res
	}
	res.Detail = []Msg{text("doctor.detail.docker_version", i18n.Args{"version": strings.TrimSpace(out)})}
	return res
}

func checkDockerMemory(ctx context.Context, r Runner) Result {
	res := Result{Check: "memory"}
	out, err := r.Run(ctx, "docker", "info", "--format", "{{.MemTotal}}")
	n, perr := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if err != nil || perr != nil {
		res.set(Warn, text("doctor.fix.check_memory", nil), text("doctor.detail.unknown", nil))
		return res
	}
	res.Detail = []Msg{text("doctor.detail.memory", i18n.Args{"gib": strconv.FormatFloat(float64(n)/(1<<30), 'f', 1, 64)})}
	if n < MinDockerMemory {
		res.Status, res.Fix = Warn, text("doctor.fix.more_memory", nil)
	}
	return res
}

// checkCgroup reports the cgroup version of the Docker host. kubelet >= 1.35
// refuses cgroup v1 unless failCgroupV1=false; deploy/kind/cluster.yaml.tmpl
// sets that, so v1 is a warning, not a failure.
func checkCgroup(ctx context.Context, r Runner) Result {
	res := Result{Check: "cgroup"}
	out, err := r.Run(ctx, "docker", "info", "--format", "{{.CgroupVersion}}")
	v := strings.TrimSpace(out)
	switch {
	case err != nil || v == "":
		res.set(Warn, Msg{}, text("doctor.detail.unknown", nil))
	case v == "1":
		res.set(Warn, text("doctor.fix.cgroup_v2", nil), raw("v1"), text("doctor.detail.cgroup_v1", nil))
	default:
		res.Detail = []Msg{raw("v" + v)}
	}
	return res
}

func checkOnPath(r Runner, bin, fixKey string) Result {
	res := Result{Check: "on_path", Args: i18n.Args{"tool": bin}}
	p, err := r.LookPath(bin)
	if err != nil {
		res.set(Fail, text(fixKey, nil), text("doctor.detail.not_found", nil))
		return res
	}
	res.Detail = []Msg{raw(p)}
	return res
}

func checkCluster(ctx context.Context, r Runner) Result {
	res := Result{Check: "cluster", Args: i18n.Args{"cluster": ClusterName}}
	out, err := r.Run(ctx, "kind", "get", "clusters")
	if err != nil {
		res.set(Fail, text("doctor.fix.docker_then_dev_up", nil), raw(err.Error()))
		return res
	}
	for _, c := range strings.Fields(out) {
		if c == ClusterName {
			res.Detail = []Msg{text("doctor.detail.exists", nil)}
			return res
		}
	}
	res.set(Fail, text("doctor.fix.dev_up", nil), text("doctor.detail.not_found", nil))
	return res
}

// checkOtherClusters warns when other kind clusters are running: on an 8 GB
// laptop one extra control-plane (~1 GiB) is enough to make kubeadm time out
// while creating the nexus cluster (seen on 13 Dec 2026).
func checkOtherClusters(ctx context.Context, r Runner) Result {
	res := Result{Check: "other_clusters"}
	out, err := r.Run(ctx, "docker", "ps", "--filter", "label=io.x-k8s.kind.cluster", "--format", "{{.Label \"io.x-k8s.kind.cluster\"}}")
	if err != nil {
		res.set(Warn, Msg{}, text("doctor.detail.unknown", nil))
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
	if len(others) == 0 {
		res.Detail = []Msg{text("doctor.detail.none", nil)}
		return res
	}
	res.set(Warn, text("doctor.fix.stop_other_cluster", i18n.Args{"container": others[0] + "-control-plane"}), raw(strings.Join(others, ", ")))
	return res
}

type versionInfo struct {
	ClientVersion struct{ Major, Minor, GitVersion string } `json:"clientVersion"`
	ServerVersion struct{ Major, Minor, GitVersion string } `json:"serverVersion"`
}

func checkSkew(ctx context.Context, r Runner) Result {
	res := Result{Check: "skew"}
	out, err := r.Run(ctx, "kubectl", "version", "-o", "json", "--context", KubeContext)
	var v versionInfo
	if jerr := json.Unmarshal([]byte(out), &v); jerr != nil || v.ServerVersion.Minor == "" {
		res.set(Fail, text("doctor.fix.check_api_server", i18n.Args{"context": KubeContext}), text("doctor.detail.no_api_server", nil))
		if err != nil {
			res.Detail = append(res.Detail, raw(err.Error()))
		}
		return res
	}
	cm, _ := strconv.Atoi(strings.TrimSuffix(v.ClientVersion.Minor, "+"))
	sm, _ := strconv.Atoi(strings.TrimSuffix(v.ServerVersion.Minor, "+"))
	res.Detail = []Msg{text("doctor.detail.versions", i18n.Args{"client": v.ClientVersion.GitVersion, "server": v.ServerVersion.GitVersion})}
	if d := cm - sm; d > 1 || d < -1 {
		res.Status, res.Fix = Warn, text("doctor.fix.skew", i18n.Args{"minor": sm})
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
	res := Result{Check: "nodes"}
	out, err := r.Run(ctx, "kubectl", "get", "nodes", "-o", "json", "--context", KubeContext)
	var nl nodeList
	if err != nil || json.Unmarshal([]byte(out), &nl) != nil {
		res.set(Fail, text("doctor.fix.check_nodes", i18n.Args{"context": KubeContext}), text("doctor.detail.no_nodes", nil))
		return res
	}
	var parts []string
	var problems []Msg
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
			problems = append(problems, text("doctor.detail.node_not_ready", i18n.Args{"node": n.Metadata.Name}))
		case !cp && gpus == "":
			problems = append(problems, text("doctor.detail.node_no_gpus", i18n.Args{"node": n.Metadata.Name}))
		}
		if cp {
			parts = append(parts, n.Metadata.Name+"(control-plane)")
		} else {
			parts = append(parts, n.Metadata.Name+"(gpu="+orDash(gpus)+")")
		}
	}
	res.Detail = append([]Msg{raw(strings.Join(parts, " "))}, problems...)
	if len(problems) > 0 {
		res.Status, res.Fix = Fail, text("doctor.fix.fake_gpus", nil)
	}
	return res
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// Print writes the results in language l and reports whether nothing
// failed. The [ OK ] tags stay the same in both languages so that scripts
// can match them.
func Print(w io.Writer, c *i18n.Catalog, l i18n.Lang, results []Result) (bool, error) {
	var firstErr error
	render := func(m Msg) string {
		if m.Key == "" {
			return m.Raw
		}
		s, err := c.Render(l, m.Key, m.Args)
		if err != nil && firstErr == nil {
			firstErr = err
		}
		return s
	}
	ok := true
	for _, r := range results {
		tag := map[Status]string{OK: "[ OK ]", Warn: "[WARN]", Fail: "[FAIL]"}[r.Status]
		details := make([]string, len(r.Detail))
		for i, d := range r.Detail {
			details[i] = render(d)
		}
		fmt.Fprintf(w, "%s %s: %s\n", tag, render(text("doctor.check."+r.Check, r.Args)), strings.Join(details, "; "))
		if fix := render(r.Fix); r.Status != OK && fix != "" {
			fmt.Fprintf(w, "       %s\n", render(text("doctor.fix", i18n.Args{"fix": fix})))
		}
		if r.Status == Fail {
			ok = false
		}
	}
	return ok, firstErr
}
