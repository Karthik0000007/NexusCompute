//go:build e2e

// Package e2e runs NexusCompute end to end in the kind cluster, through the
// real CLI. It needs `make dev-up deploy workload-images` first, and runs
// with `make e2e`. The build tag keeps it out of `go test ./...`.
package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

var (
	nexusctl string
	repoRoot string
	runID    = time.Now().UTC().Format("0102-150405")
)

func TestMain(m *testing.M) {
	wd, _ := os.Getwd()
	repoRoot = filepath.Join(wd, "..", "..")
	dir, err := os.MkdirTemp("", "nexus-e2e")
	if err != nil {
		panic(err)
	}
	nexusctl = filepath.Join(dir, "nexusctl")
	if runtime.GOOS == "windows" {
		nexusctl += ".exe"
	}
	build := exec.Command("go", "build", "-o", nexusctl, "./cmd/nexusctl")
	build.Dir = repoRoot
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "building nexusctl: %v\n%s", err, out)
		os.Exit(1)
	}
	code := m.Run()
	if err := writeFailureResults(); err != nil {
		fmt.Fprintln(os.Stderr, "writing failure results:", err)
		code = 1
	}
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// run executes a command and returns stdout; stderr is added to the error.
func run(t *testing.T, name string, args ...string) string {
	t.Helper()
	var out, errb bytes.Buffer
	cmd := exec.Command(name, args...)
	cmd.Dir = repoRoot
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s %s: %v\n%s%s", name, strings.Join(args, " "), err, out.String(), errb.String())
	}
	return out.String()
}

// submitSample submits a sample with a unique name and returns that name.
// The AIJob is deleted when the test ends.
func submitSample(t *testing.T, sample, oldName, ns string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repoRoot, "deploy", "samples", sample))
	if err != nil {
		t.Fatal(err)
	}
	name := "e2e-" + oldName + "-" + runID
	yaml := strings.Replace(string(raw), "name: "+oldName+"\n", "name: "+name+"\n", 1)
	f := filepath.Join(t.TempDir(), sample)
	if err := os.WriteFile(f, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, nexusctl, "submit", "-f", f)
	t.Cleanup(func() { _ = exec.Command("kubectl", "-n", ns, "delete", "aijob", name, "--wait=false").Run() })
	return name
}

type status struct {
	Phase    string `json:"phase"`
	Attempt  int    `json:"attempt"`
	Attempts []struct {
		Index            int               `json:"index"`
		Node             string            `json:"node"`
		Result           string            `json:"result"`
		Reason           string            `json:"reason"`
		LastEpoch        *int              `json:"lastEpoch"`
		ResumedFromEpoch *int              `json:"resumedFromEpoch"`
		Metrics          map[string]string `json:"metrics"`
		ImageID          string            `json:"imageID"`
		Recorded         bool              `json:"recorded"`
	} `json:"attempts"`
}

func getStatus(t *testing.T, ns, name string) status {
	t.Helper()
	var s status
	out := run(t, "kubectl", "-n", ns, "get", "aijob", name, "-o", "jsonpath={.status}")
	if strings.TrimSpace(out) != "" {
		if err := json.Unmarshal([]byte(out), &s); err != nil {
			t.Fatalf("status %q: %v", out, err)
		}
	}
	return s
}

// waitFor polls until cond holds, failing after timeout. Phases listed in
// bad end the wait at once.
func waitFor(t *testing.T, ns, name string, timeout time.Duration, cond func(status) bool, bad ...string) status {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		s := getStatus(t, ns, name)
		if cond(s) {
			return s
		}
		for _, b := range bad {
			if s.Phase == b {
				t.Fatalf("%s reached %s: %+v\n%s", name, b, s, run(t, nexusctl, "explain", name, "-n", ns))
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: timed out; last status %+v\n%s", name, s, run(t, nexusctl, "explain", name, "-n", ns))
		}
		time.Sleep(3 * time.Second)
	}
}

func phase(p string) func(status) bool { return func(s status) bool { return s.Phase == p } }

func psql(t *testing.T, query string) string {
	t.Helper()
	return strings.TrimSpace(run(t, "kubectl", "-n", "nexus-system", "exec", "deploy/nexus-postgres", "--",
		"psql", "-U", "nexus", "-d", "nexus", "-tA", "-F", "|", "-c", query))
}

// Workload A in kind: trains to the last epoch, writes a checkpoint per
// epoch, and leaves exactly one record row in PostgreSQL.
func TestTrainingSucceedsAndIsRecorded(t *testing.T) {
	ns := "tenant-research-a"
	name := submitSample(t, "training.yaml", "train-cnn", ns)
	s := waitFor(t, ns, name, 15*time.Minute, func(s status) bool {
		return s.Phase == "Succeeded" && len(s.Attempts) > 0 && s.Attempts[len(s.Attempts)-1].Recorded
	}, "Failed", "Exhausted")

	a := s.Attempts[len(s.Attempts)-1]
	if a.LastEpoch == nil || *a.LastEpoch != 5 {
		t.Fatalf("lastEpoch %v, want 5", a.LastEpoch)
	}
	if a.Metrics["test_accuracy"] == "" || a.ImageID == "" {
		t.Fatalf("attempt %+v", a)
	}
	// One row per attempt (earlier attempts may legitimately have failed,
	// for example PlacementRejected); the last one succeeded and carries
	// the provenance fields.
	rows := psql(t, fmt.Sprintf(`SELECT count(*) FROM attempt_records WHERE name = '%s'`, name))
	if rows != fmt.Sprint(len(s.Attempts)) {
		t.Fatalf("%s record rows for %d attempts", rows, len(s.Attempts))
	}
	row := psql(t, fmt.Sprintf(`SELECT result, tenant_id, length(config_hash), last_epoch, image_digest <> '', metrics->>'test_accuracy'
		FROM attempt_records WHERE name = '%s' AND attempt = %d`, name, a.Index))
	f := strings.Split(row, "|")
	if len(f) != 6 || f[0] != "Succeeded" || f[1] != "research-a" || f[2] != "64" || f[3] != "5" || f[4] != "t" || f[5] == "" {
		t.Fatalf("record row for attempt %d: %q", a.Index, row)
	}
	// No child of any other attempt may have run to completion or still be
	// running (the stale-cache bug of 14 Dec 2026 left two such orphans).
	jobs := run(t, "kubectl", "-n", ns, "get", "jobs", "-l", "compute.karthik0000007.github.io/aijob="+name,
		"-o", `jsonpath={range .items[*]}{.metadata.name} {.status.succeeded} {.status.active}{"\n"}{end}`)
	for _, line := range strings.Split(strings.TrimSpace(jobs), "\n") {
		fs := strings.Fields(line)
		if len(fs) == 0 || fs[0] == fmt.Sprintf("%s-a%d", name, a.Index) {
			continue
		}
		if len(fs) > 1 {
			t.Fatalf("child %q of an earlier attempt ran or is running (succeeded/active: %v)", fs[0], fs[1:])
		}
	}
	t.Logf("attempts: %d; recorded test_accuracy=%s (5 epochs, 5,000-image CIFAR-10 subset, CPU)", len(s.Attempts), f[5])
}

// Workload B: the Japanese log lines arrive byte for byte. The expected
// bytes come from running the same batch.py on the host, so any change in
// encoding along the way (container runtime, kubelet, API server,
// nexusctl) fails the test.
func TestJapaneseLogsByteForByte(t *testing.T) {
	ns := "tenant-research-b"
	name := submitSample(t, "batch-ja.yaml", "classify-ja", ns)
	waitFor(t, ns, name, 5*time.Minute, phase("Succeeded"), "Failed", "Exhausted")

	got := run(t, nexusctl, "logs", name, "-n", ns)
	viaKubectl := run(t, "kubectl", "-n", ns, "logs", "job/"+name+"-a1", "-c", "workload")
	if got != viaKubectl {
		t.Fatalf("nexusctl logs differs from kubectl logs:\n%q\n%q", got, viaKubectl)
	}
	py := exec.Command("python", "batch.py")
	py.Dir = filepath.Join(repoRoot, "workloads", "ja-classifier")
	py.Env = append(os.Environ(), "PYTHONIOENCODING=utf-8", "TERMINATION_LOG="+filepath.Join(t.TempDir(), "term"))
	want, err := py.Output()
	if err != nil {
		t.Skipf("python not available to compute the expected output: %v", err)
	}
	wantS := strings.ReplaceAll(string(want), "\r\n", "\n")
	if got != wantS {
		t.Fatalf("logs are not byte-identical to the expected output\n--- got\n%s--- want\n%s", got, wantS)
	}
	if !strings.Contains(got, "分類を開始します: 20 件") {
		t.Fatal("missing Japanese header line")
	}
}

// Workload C: the serving Deployment answers through its Service with a
// Japanese label, as UTF-8 characters.
func TestServingAnswersInJapanese(t *testing.T) {
	ns := "tenant-research-b"
	name := submitSample(t, "serving-ja.yaml", "classify-ja-api", ns)
	waitFor(t, ns, name, 5*time.Minute, phase("Running"), "Cancelled")

	body := `{"text":"午後から雨が降るでしょう"}`
	out := run(t, "kubectl", "-n", ns, "run", "e2e-curl-"+runID, "--rm", "-i", "--restart=Never", "--quiet",
		"--image=busybox:1.37", "--", "wget", "-qO-", "--header", "Content-Type: application/json",
		"--post-data", body, fmt.Sprintf("http://%s-serve:8000/classify", name))
	if !regexp.MustCompile(`"label":"天気"`).MatchString(out) {
		t.Fatalf("response %q", out)
	}
}
