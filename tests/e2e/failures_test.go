//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Karthik0000007/NexusCompute/internal/benchout"
)

// Experiment C: the four failure scenarios of docs/FAILURE_MODEL.md, each
// repeated RUNS times (default 3) in the kind cluster. `make e2e-failures`
// runs them and writes bench/results/C/<date>-<commit>/.

const (
	managerNS = "nexus-system"
	tenantNS  = "tenant-research-a"
	labelJob  = "compute.karthik0000007.github.io/aijob"
)

// failureRow is one run of one scenario.
type failureRow struct {
	Scenario string
	Run      int
	Passed   bool
	// Recovery is the time from the fault until work continued; what that
	// means per scenario is written into meta.json. -1: not applicable.
	Recovery float64
	Attempts int
	// Epochs: completed (checkpointed) before the fault, resumed from, and
	// lost. -1: not a training scenario.
	EpochsBefore, ResumedFrom, EpochsLost int
	// LateEpochs: checkpoints the lost attempt still wrote after the next
	// attempt had started. Fencing keeps them away from the new attempt.
	LateEpochs    int
	DuplicateJobs int
	FinalPhase    string
}

var failureRows []failureRow

func runs() int {
	if n, err := strconv.Atoi(os.Getenv("RUNS")); err == nil && n > 0 {
		return n
	}
	return 3
}

// scenario runs body RUNS times and keeps one row per run, also for runs
// that fail: a failed run must show up in the results.
func scenario(t *testing.T, name string, body func(t *testing.T, r *failureRow, job string)) {
	for i := 1; i <= runs(); i++ {
		t.Run(fmt.Sprintf("run%d", i), func(t *testing.T) {
			r := &failureRow{Scenario: name, Run: i, Recovery: -1, EpochsBefore: -1, ResumedFrom: -1, EpochsLost: -1, LateEpochs: -1}
			defer func() {
				r.Passed = !t.Failed()
				failureRows = append(failureRows, *r)
			}()
			body(t, r, fmt.Sprintf("c-%s-%d-%s", name, i, runID))
		})
	}
}

// tryRun is run without failing the test, for things that may not exist yet.
func tryRun(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).Output()
	return string(out), err
}

// submitYAML submits a generated AIJob and deletes it when the test ends.
func submitYAML(t *testing.T, name, yaml string) {
	t.Helper()
	f := filepath.Join(t.TempDir(), "job.yaml")
	if err := os.WriteFile(f, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, nexusctl, "submit", "-f", f)
	t.Cleanup(func() {
		_ = exec.Command("kubectl", "-n", tenantNS, "delete", "aijob", name, "--wait=true", "--timeout=60s").Run()
	})
}

func trainingYAML(name string, epochs int, env map[string]string) string {
	var extra strings.Builder
	for k, v := range env {
		fmt.Fprintf(&extra, "  - {name: %s, value: %q}\n", k, v)
	}
	return fmt.Sprintf(`apiVersion: compute.karthik0000007.github.io/v1alpha1
kind: AIJob
metadata: {name: %s, namespace: %s}
spec:
  workloadType: Training
  image: nexus-train:dev
  command: ["python", "train.py"]
  env:
  - {name: EPOCHS, value: "%d"}
  - {name: THREADS, value: "1"}
%s  resources: {cpu: "1", memory: 1Gi, accelerator: {kind: simulated, count: 1}}
  checkpoint: {enabled: true}
  scheduling: {maxRetries: 3}
  experiment: {name: failure-tests, model: small-cnn, dataset: cifar10-subset-5k}
`, name, tenantNS, epochs, extra.String())
}

func sleepYAML(name string, seconds int, annotations, scheduling string) string {
	return fmt.Sprintf(`apiVersion: compute.karthik0000007.github.io/v1alpha1
kind: AIJob
metadata: {name: %s, namespace: %s, annotations: {%s}}
spec:
  workloadType: Training
  image: busybox:1.37
  command: ["sh", "-c", "sleep %d"]
  resources: {accelerator: {kind: simulated, count: 1}}
  scheduling: {%s}
`, name, tenantNS, annotations, seconds, scheduling)
}

type timedStatus struct {
	status
	Conditions []struct {
		Type               string    `json:"type"`
		Status             string    `json:"status"`
		LastTransitionTime time.Time `json:"lastTransitionTime"`
	} `json:"conditions"`
	Attempts []struct {
		Index            int        `json:"index"`
		Node             string     `json:"node"`
		Result           string     `json:"result"`
		Reason           string     `json:"reason"`
		StartTime        *time.Time `json:"startTime"`
		EndTime          *time.Time `json:"endTime"`
		LastEpoch        *int       `json:"lastEpoch"`
		ResumedFromEpoch *int       `json:"resumedFromEpoch"`
	} `json:"attempts"`
}

func getTimed(t *testing.T, name string) timedStatus {
	t.Helper()
	var s timedStatus
	out := run(t, "kubectl", "-n", tenantNS, "get", "aijob", name, "-o", "jsonpath={.status}")
	if err := json.Unmarshal([]byte(out), &s); err != nil {
		t.Fatalf("status %q: %v", out, err)
	}
	return s
}

// duplicates counts child Jobs and Pods beyond one per attempt. Pods are
// counted from the Job controller's SuccessfulCreate events, so a child
// that was deleted and created again under the same name is seen too.
func duplicates(t *testing.T, name string) int {
	t.Helper()
	perAttempt := map[string]int{}
	jobs := run(t, "kubectl", "-n", tenantNS, "get", "jobs", "-l", labelJob+"="+name,
		"-o", `jsonpath={range .items[*]}{.metadata.labels.compute\.karthik0000007\.github\.io/attempt}{"\n"}{end}`)
	for _, a := range strings.Fields(jobs) {
		perAttempt[a]++
	}
	perJob := map[string]int{}
	events := run(t, "kubectl", "-n", tenantNS, "get", "events", "--field-selector", "reason=SuccessfulCreate,involvedObject.kind=Job",
		"-o", `jsonpath={range .items[*]}{.involvedObject.name}{"\n"}{end}`)
	for _, j := range strings.Fields(events) {
		if strings.HasPrefix(j, name+"-a") {
			perJob[j]++
		}
	}
	n := 0
	for _, m := range []map[string]int{perAttempt, perJob} {
		for _, c := range m {
			n += c - 1
		}
	}
	return n
}

func (r *failureRow) finish(t *testing.T, name string) {
	t.Helper()
	s := getTimed(t, name)
	r.Attempts, r.FinalPhase = len(s.Attempts), s.Phase
	r.DuplicateJobs = duplicates(t, name)
	if r.DuplicateJobs != 0 {
		t.Errorf("%d duplicate child Jobs or Pods", r.DuplicateJobs)
	}
}

// F1: the workload exits with an error after epoch 2. The platform retries
// it after the backoff delay, and training resumes from epoch 2.
func TestFailurePodCrash(t *testing.T) {
	scenario(t, "pod-crash", func(t *testing.T, r *failureRow, job string) {
		submitYAML(t, job, trainingYAML(job, 4, map[string]string{"CRASH_AT_EPOCH": "2", "CRASH_ON_ATTEMPT": "1"}))
		waitFor(t, tenantNS, job, 8*time.Minute, phase("Succeeded"), "Failed", "Exhausted")
		s := getTimed(t, job)
		if len(s.Attempts) != 2 {
			t.Fatalf("%d attempts, want 2: %+v", len(s.Attempts), s.Attempts)
		}
		a1, a2 := s.Attempts[0], s.Attempts[1]
		if a1.Reason != "PodFailed" || a1.LastEpoch == nil || a2.ResumedFromEpoch == nil || a2.LastEpoch == nil || *a2.LastEpoch != 4 {
			t.Fatalf("attempts %+v", s.Attempts)
		}
		r.Recovery = a2.StartTime.Sub(*a1.EndTime).Seconds()
		r.EpochsBefore, r.ResumedFrom = *a1.LastEpoch, *a2.ResumedFromEpoch
		r.EpochsLost = r.EpochsBefore - r.ResumedFrom
		if r.EpochsLost != 0 {
			t.Errorf("lost %d epochs", r.EpochsLost)
		}
		if r.Recovery < 10 {
			t.Errorf("attempt 2 started after %.0f s, before the 10 s backoff", r.Recovery)
		}
		r.finish(t, job)
	})
}

// F3: the manager exits right after creating a child Job, before status
// records it. After the restart it must adopt that child, not create
// another one.
func TestFailureControllerRestart(t *testing.T) {
	const deploy = "deployment/nexus-manager"
	rollout := func(t *testing.T) {
		run(t, "kubectl", "-n", managerNS, "rollout", "status", deploy, "--timeout=120s")
	}
	run(t, "kubectl", "-n", managerNS, "set", "env", deploy, "NEXUS_FAULT=crash-after-child-create")
	rollout(t)
	t.Cleanup(func() {
		run(t, "kubectl", "-n", managerNS, "set", "env", deploy, "NEXUS_FAULT=")
		rollout(t)
	})

	scenario(t, "controller-restart", func(t *testing.T, r *failureRow, job string) {
		// A fresh Pod per run, so the kubelet's restart backoff starts over.
		run(t, "kubectl", "-n", managerNS, "rollout", "restart", deploy)
		rollout(t)
		submitYAML(t, job, sleepYAML(job, 20, "compute.karthik0000007.github.io/fault: crash-after-child-create", "maxRetries: 3"))
		waitFor(t, tenantNS, job, 5*time.Minute, phase("Succeeded"), "Failed", "Exhausted")

		var pod struct {
			Items []struct {
				Status struct {
					ContainerStatuses []struct {
						RestartCount int `json:"restartCount"`
						LastState    struct {
							Terminated *struct {
								ExitCode   int       `json:"exitCode"`
								FinishedAt time.Time `json:"finishedAt"`
							} `json:"terminated"`
						} `json:"lastState"`
					} `json:"containerStatuses"`
				} `json:"status"`
			} `json:"items"`
		}
		out := run(t, "kubectl", "-n", managerNS, "get", "pods", "-l", "app.kubernetes.io/name=nexus-manager", "-o", "json")
		if err := json.Unmarshal([]byte(out), &pod); err != nil {
			t.Fatal(err)
		}
		if len(pod.Items) != 1 || len(pod.Items[0].Status.ContainerStatuses) != 1 {
			t.Fatalf("want one manager Pod: %s", out)
		}
		cs := pod.Items[0].Status.ContainerStatuses[0]
		if cs.RestartCount != 1 || cs.LastState.Terminated == nil || cs.LastState.Terminated.ExitCode != 1 {
			t.Fatalf("the injected crash did not happen exactly once: %+v", cs)
		}
		s := getTimed(t, job)
		for _, c := range s.Conditions {
			if c.Type == "Admitted" { // written when the restarted manager adopts the child
				r.Recovery = c.LastTransitionTime.Sub(cs.LastState.Terminated.FinishedAt).Seconds()
			}
		}
		if r.Recovery < 0 {
			t.Errorf("no recovery time: conditions %+v", s.Conditions)
		}
		r.finish(t, job)
		if r.Attempts != 1 {
			t.Errorf("%d attempts, want 1", r.Attempts)
		}
	})
}

var epochRE = regexp.MustCompile(`(?m)^.*\bepoch (\d+)/\d+ `)

// F2: the node running the attempt stops responding (docker pause) after
// epoch 3. The job must move to the other worker and resume from its last
// checkpoint, while the old Pod, once its node is back, must not disturb
// the new attempt.
func TestFailureNodeLoss(t *testing.T) {
	scenario(t, "node-loss", func(t *testing.T, r *failureRow, job string) {
		const epochs = 10
		submitYAML(t, job, trainingYAML(job, epochs, nil))
		waitFor(t, tenantNS, job, 5*time.Minute, phase("Running"), "Failed", "Exhausted")
		node := getTimed(t, job).Attempts[0].Node
		other := map[string]string{"nexus-worker": "nexus-worker2", "nexus-worker2": "nexus-worker"}[node]
		if other == "" {
			t.Fatalf("unexpected node %q", node)
		}
		deadline := time.Now().Add(5 * time.Minute)
		for {
			out, _ := tryRun("kubectl", "-n", tenantNS, "logs", "job/"+job+"-a1", "-c", "workload")
			if m := epochRE.FindAllStringSubmatch(out, -1); len(m) > 0 {
				if n, _ := strconv.Atoi(m[len(m)-1][1]); n >= 3 {
					break
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("epoch 3 not reached; log:\n%s", out)
			}
			time.Sleep(500 * time.Millisecond)
		}

		unpause := func() { _ = exec.Command("docker", "unpause", node).Run() }
		t.Cleanup(func() {
			unpause()
			run(t, "kubectl", "wait", "--for=condition=Ready", "node/"+node, "--timeout=180s")
			_, _ = tryRun("kubectl", "-n", tenantNS, "wait", "--for=delete", "pod", "-l", labelJob+"="+job, "--timeout=120s")
		})
		run(t, "docker", "pause", node)
		fault := time.Now()

		uid := strings.TrimSpace(run(t, "kubectl", "-n", tenantNS, "get", "aijob", job, "-o", "jsonpath={.metadata.uid}"))
		checkpoints := func() int { // highest epoch attempt 1 has checkpointed
			out, _ := tryRun("docker", "exec", other, "ls", fmt.Sprintf("/nexus-shared/%s/%s-%s/attempt-1", tenantNS, job, uid[:8]))
			hi := 0
			for _, f := range strings.Fields(out) {
				var n int
				if _, err := fmt.Sscanf(f, "epoch-%d.pt", &n); err == nil && n > hi {
					hi = n
				}
			}
			return hi
		}
		r.EpochsBefore = checkpoints()

		waitFor(t, tenantNS, job, 6*time.Minute, func(s status) bool { return s.Attempt == 2 && s.Phase == "Running" }, "Failed", "Exhausted")
		r.Recovery = time.Since(fault).Seconds()
		s := getTimed(t, job)
		if s.Attempts[0].Reason != "NodeLost" || s.Attempts[1].Node != other {
			t.Fatalf("want NodeLost on %s, then %s: %+v", node, other, s.Attempts)
		}
		// Bring the old node back once attempt 2 has chosen its checkpoint and
		// is training: the old Pod continues for a while and may write more
		// checkpoints, which must not reach attempt 2. (Unpausing earlier is
		// also safe, but then attempt 2 may find a newer complete checkpoint
		// of attempt 1 and resume from that; seen on 15 Dec 2026.)
		for deadline := time.Now().Add(3 * time.Minute); ; time.Sleep(500 * time.Millisecond) {
			out, _ := tryRun("kubectl", "-n", tenantNS, "logs", "job/"+job+"-a2", "-c", "workload")
			if strings.Contains(out, "resumed from attempt 1 ") {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("attempt 2 did not resume; log:\n%s", out)
			}
		}
		unpause()
		waitFor(t, tenantNS, job, 6*time.Minute, phase("Succeeded"), "Failed", "Exhausted")
		s = getTimed(t, job)
		a2 := s.Attempts[1]
		if len(s.Attempts) != 2 || a2.ResumedFromEpoch == nil || a2.LastEpoch == nil || *a2.LastEpoch != epochs {
			t.Fatalf("attempts %+v", s.Attempts)
		}
		r.ResumedFrom = *a2.ResumedFromEpoch
		r.EpochsLost = r.EpochsBefore - r.ResumedFrom
		r.LateEpochs = checkpoints() - r.EpochsBefore
		if r.EpochsLost != 0 {
			t.Errorf("attempt 1 had checkpointed epoch %d, attempt 2 resumed from %d", r.EpochsBefore, r.ResumedFrom)
		}
		r.finish(t, job)
	})
}

// F4: an attempt that runs past activeDeadlineSeconds is stopped and not
// retried.
func TestFailureDeadline(t *testing.T) {
	scenario(t, "deadline", func(t *testing.T, r *failureRow, job string) {
		submitYAML(t, job, sleepYAML(job, 300, "", "maxRetries: 3, activeDeadlineSeconds: 15"))
		waitFor(t, tenantNS, job, 4*time.Minute, phase("Failed"), "Succeeded", "Exhausted")
		s := getTimed(t, job)
		if len(s.Attempts) != 1 || s.Attempts[0].Reason != "DeadlineExceeded" {
			t.Fatalf("attempts %+v", s.Attempts)
		}
		r.finish(t, job)
	})
}

// writeFailureResults writes Experiment C's files. TestMain calls it.
func writeFailureResults() error {
	if len(failureRows) == 0 {
		return nil
	}
	if err := os.Chdir(repoRoot); err != nil {
		return err
	}
	dir, err := benchout.Dir("bench/results", "C")
	if err != nil {
		return err
	}
	na := func(n int) string {
		if n < 0 {
			return ""
		}
		return strconv.Itoa(n)
	}
	sec := func(f float64) string {
		if f < 0 {
			return ""
		}
		return strconv.FormatFloat(f, 'f', 1, 64)
	}
	raw := [][]string{{"scenario", "run", "passed", "recovery_seconds", "attempts", "epochs_before_fault", "resumed_from_epoch", "epochs_lost", "late_epochs_fenced", "duplicate_jobs", "final_phase"}}
	sum := [][]string{{"scenario", "runs", "passed", "recovery_median_s", "recovery_min_s", "recovery_max_s", "epochs_lost_max", "late_epochs_fenced_max", "duplicate_jobs_total"}}
	var order []string
	by := map[string][]failureRow{}
	for _, r := range failureRows {
		raw = append(raw, []string{r.Scenario, strconv.Itoa(r.Run), strconv.FormatBool(r.Passed), sec(r.Recovery), strconv.Itoa(r.Attempts),
			na(r.EpochsBefore), na(r.ResumedFrom), na(r.EpochsLost), na(r.LateEpochs), strconv.Itoa(r.DuplicateJobs), r.FinalPhase})
		if by[r.Scenario] == nil {
			order = append(order, r.Scenario)
		}
		by[r.Scenario] = append(by[r.Scenario], r)
	}
	for _, name := range order {
		passed, lost, late, dup := 0, -1, -1, 0
		var rec []float64
		for _, r := range by[name] {
			if r.Passed {
				passed++
			}
			lost, late, dup = max(lost, r.EpochsLost), max(late, r.LateEpochs), dup+r.DuplicateJobs
			if r.Recovery >= 0 {
				rec = append(rec, r.Recovery)
			}
		}
		med, lo, hi := -1.0, -1.0, -1.0
		if len(rec) > 0 {
			med, lo, hi = benchout.MedianMinMax(rec)
		}
		sum = append(sum, []string{name, strconv.Itoa(len(by[name])), strconv.Itoa(passed), sec(med), sec(lo), sec(hi), na(lost), na(late), strconv.Itoa(dup)})
	}
	meta := benchout.NewMeta("C", "kind", fmt.Sprintf("make e2e-failures RUNS=%d", runs()))
	meta.Versions = map[string]string{}
	if out, err := tryRun("kubectl", "version", "-o", "json"); err == nil {
		var v struct {
			ServerVersion struct {
				GitVersion string `json:"gitVersion"`
			} `json:"serverVersion"`
		}
		_ = json.Unmarshal([]byte(out), &v)
		meta.Versions["kubernetes"] = v.ServerVersion.GitVersion
	}
	if out, err := tryRun("kind", "version"); err == nil {
		meta.Versions["kind"] = strings.TrimSpace(out)
	}
	meta.Details = map[string]any{
		"gpus": "simulated extended resource",
		"recovery_seconds": map[string]string{
			"pod-crash":          "end of the failed attempt to start of the next one; includes the 10 s backoff (cluster clock, 1 s resolution)",
			"controller-restart": "manager process exit to the restarted manager adopting the child Job (cluster clock, 1 s resolution)",
			"node-loss":          "docker pause to attempt 2 seen Running on the other worker (host clock, polled every 3 s); includes ~80 s of Kubernetes node-loss detection and the 10 s backoff",
			"deadline":           "not applicable: a timed-out job is not retried",
		},
	}
	if err := benchout.WriteCSV(filepath.Join(dir, "runs.csv"), raw); err != nil {
		return err
	}
	if err := benchout.WriteCSV(filepath.Join(dir, "summary.csv"), sum); err != nil {
		return err
	}
	if err := benchout.WriteJSON(filepath.Join(dir, "meta.json"), meta); err != nil {
		return err
	}
	fmt.Println("wrote", filepath.ToSlash(dir))
	return nil
}
