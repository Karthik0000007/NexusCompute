package simulator

import (
	"bytes"
	"flag"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/Karthik0000007/NexusCompute/internal/scheduler/model"
)

// -update rewrites golden files: go test ./simulator -update. Review the
// diff before keeping it.
var update = flag.Bool("update", false, "rewrite golden files")

func noTiming(c *Config) { c.LatencyEvery = -1 }

func TestTraceOfferedLoad(t *testing.T) {
	c := DefaultCluster()
	for _, name := range []string{"mixed-3tenants", "fair-3tenants", "gpu-frag"} {
		spec, err := Spec(name)
		if err != nil {
			t.Fatal(err)
		}
		tr := Generate(spec, c, 7, 20000)
		var gpuMin float64
		for _, j := range tr.Jobs {
			gpuMin += float64(j.Job.Requests[GPU]) * j.Duration.Minutes()
		}
		span := tr.Jobs[len(tr.Jobs)-1].Arrival.Minutes()
		load := gpuMin / span / float64(c.Total()[GPU])
		if math.Abs(load-spec.Load) > 0.06 {
			t.Errorf("%s: empirical offered GPU load %.3f, want %.2f±0.06", name, load, spec.Load)
		}
	}
}

func TestTraceIsReproducibleAndFits(t *testing.T) {
	spec, _ := Spec("mixed-3tenants")
	c := DefaultCluster()
	a, b := Generate(spec, c, 3, 200), Generate(spec, c, 3, 200)
	if !reflect.DeepEqual(a, b) {
		t.Fatal("same seed produced different traces")
	}
	if reflect.DeepEqual(a.Jobs, Generate(spec, c, 4, 200).Jobs) {
		t.Fatal("different seeds produced the same trace")
	}
	for _, j := range a.Jobs {
		fits := false
		for _, n := range c {
			if j.Job.Requests[model.CPU] <= n.CPU*1000 && j.Job.Requests[model.Memory] <= n.MemGiB<<30 && j.Job.Requests[GPU] <= n.GPUs {
				fits = true
			}
		}
		if !fits {
			t.Errorf("job %s (%s) fits no empty node", j.Job.ID, j.Type)
		}
	}
}

// TestGPUPoolSeparatesPlacers guards the reason GPUPoolCluster exists: on it,
// the three placers must not all make identical choices.
func TestGPUPoolSeparatesPlacers(t *testing.T) {
	var stranded []float64
	for _, p := range []string{"fifo", "best-fit", "gpu-match"} {
		m, _, err := RunSetup(Setup{Name: p, Trace: "gpu-frag", Policy: p, Quota: "none", Cluster: "gpu-pool"}, 2, 200, noTiming)
		if err != nil {
			t.Fatal(err)
		}
		stranded = append(stranded, m.StrandedGPUHours)
	}
	if stranded[0] == stranded[1] && stranded[1] == stranded[2] {
		t.Errorf("placers indistinguishable on gpu-pool: stranded GPU-hours %v", stranded)
	}
}

func TestRunIsDeterministicAndConservesJobs(t *testing.T) {
	setups, _ := Experiment("A", "")
	setupsB, _ := Experiment("B", "")
	for _, su := range append(setups, setupsB...) {
		m1, _, err := RunSetup(su, 5, 150, noTiming)
		if err != nil {
			t.Fatalf("%s: %v", su.Name, err)
		}
		m2, _, _ := RunSetup(su, 5, 150, noTiming)
		if !reflect.DeepEqual(m1, m2) {
			t.Errorf("%s: two runs with the same seed differ", su.Name)
		}
		if m1.Completed+m1.Unfinished != m1.Jobs {
			t.Errorf("%s: completed %d + unfinished %d != jobs %d", su.Name, m1.Completed, m1.Unfinished, m1.Jobs)
		}
		for _, u := range []float64{m1.UtilCPU, m1.UtilMem, m1.UtilGPU} {
			if u < 0 || u > 1.0000001 {
				t.Errorf("%s: utilization %v out of [0,1]", su.Name, u)
			}
		}
	}
}

// TestGoldenTiny pins the deterministic metrics of a small run of
// experiments A, B and D, so any change to policy or simulator behaviour
// shows up as a reviewed diff.
func TestGoldenTiny(t *testing.T) {
	var rows []Row
	for _, exp := range []string{"A", "B", "D"} {
		setups, err := Experiment(exp, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, su := range setups {
			m, _, err := RunSetup(su, 1, 40, noTiming)
			if err != nil {
				t.Fatalf("%s: %v", su.Name, err)
			}
			rows = append(rows, Row{Exp: exp, Setup: su, Seed: 1, M: m})
		}
	}
	var buf bytes.Buffer
	if err := WriteRuns(&buf, rows, false); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("testdata", "golden", "tiny-runs.csv")
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run `go test ./simulator -update` to create it)", err)
	}
	if !bytes.Equal(buf.Bytes(), want) {
		t.Errorf("tiny-runs.csv changed; if intended, run `go test ./simulator -update` and review the diff.\ngot:\n%s", buf.String())
	}
}

func TestJain(t *testing.T) {
	tests := []struct {
		xs   []float64
		want float64
		ok   bool
	}{
		{[]float64{0.3, 0.3, 0.3}, 1, true},
		{[]float64{1, 0, 0}, 1.0 / 3, true},
		{[]float64{0.5, 0.25}, 0.9, true},
		{nil, 0, false},
		{[]float64{0, 0}, 0, false},
	}
	for _, tc := range tests {
		got, ok := Jain(tc.xs)
		if ok != tc.ok || math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("Jain(%v) = %v, %v; want %v, %v", tc.xs, got, ok, tc.want, tc.ok)
		}
	}
}

func TestStrandedGPUs(t *testing.T) {
	mk := func(name string, gpus, used int64) model.Node {
		return model.Node{Name: name, Ready: true, Allocatable: model.ResourceList{GPU: gpus}, Allocated: model.ResourceList{GPU: used}}
	}
	twoJob := []model.Job{{ID: "j", Requests: model.ResourceList{GPU: 2}}}
	if got := strandedGPUs([]model.Node{mk("a", 2, 1), mk("b", 4, 3)}, twoJob); got != 2 {
		t.Errorf("1+1 free, 2-GPU job waiting: stranded = %d, want 2", got)
	}
	if got := strandedGPUs([]model.Node{mk("a", 2, 0), mk("b", 4, 3)}, twoJob); got != 0 {
		t.Errorf("2 free on one node: stranded = %d, want 0 (the job fits)", got)
	}
	if got := strandedGPUs([]model.Node{mk("a", 2, 2), mk("b", 4, 3)}, twoJob); got != 0 {
		t.Errorf("only 1 free in total: stranded = %d, want 0 (lack of capacity, not fragmentation)", got)
	}
}

func TestQuotas(t *testing.T) {
	q, err := Quotas("weighted", DefaultCluster(), []model.TenantID{"a", "b", "c"})
	if err != nil {
		t.Fatal(err)
	}
	if q["a"][GPU] != 3 || q["b"][GPU] != 1 || q["c"][model.CPU] != 18000 {
		t.Errorf("weighted quotas = %v", q)
	}
	if q, _ := Quotas("none", DefaultCluster(), nil); q != nil {
		t.Errorf("none = %v, want nil", q)
	}
}

func TestLatencyIsMeasured(t *testing.T) {
	su := Setup{Name: "fifo", Trace: "mixed-3tenants", Policy: "fifo", Quota: "none"}
	// A fake clock that advances 1 µs per reading proves the batching math
	// without depending on the host clock.
	now := DefaultStart
	clock := func() time.Time { now = now.Add(time.Microsecond); return now }
	m, _, err := RunSetup(su, 1, 50, func(c *Config) { c.WallClock = clock; c.LatencyMinBatch = time.Microsecond })
	if err != nil {
		t.Fatal(err)
	}
	if m.AdmitCalls == 0 || m.DecisionP50Micros != 1 {
		t.Errorf("calls=%d p50=%vµs, want >0 calls and 1µs per batch of 1", m.AdmitCalls, m.DecisionP50Micros)
	}
}
