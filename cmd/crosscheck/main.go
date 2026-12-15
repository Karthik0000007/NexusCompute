// Command crosscheck runs Experiment G of docs/BENCHMARK_PLAN.md: does the
// controller in kind make the same admissions as the simulator's replay of
// the same arrivals and releases?
//
//	go run ./cmd/crosscheck -jobs 50          run in kind, then replay
//	go run ./cmd/crosscheck -replay DIR       replay a saved run, no cluster
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/config"

	v1alpha1 "github.com/Karthik0000007/NexusCompute/api/v1alpha1"
	"github.com/Karthik0000007/NexusCompute/internal/accelerator"
	"github.com/Karthik0000007/NexusCompute/internal/admission"
	"github.com/Karthik0000007/NexusCompute/internal/benchout"
	"github.com/Karthik0000007/NexusCompute/internal/scheduler/model"
	"github.com/Karthik0000007/NexusCompute/internal/scheduler/policy"
	"github.com/Karthik0000007/NexusCompute/simulator"
)

// Files of one run. The first three are the complete input of the replay.
const (
	baseFile   = "base.json"    // nodes and tenants before the first job
	jobsFile   = "jobs.json"    // the AIJobs as the policy sees them
	eventsFile = "events.jsonl" // the manager's decision log for these jobs
)

func main() {
	jobs := flag.Int("jobs", 50, "number of AIJobs to submit")
	seed := flag.Uint64("seed", 1, "seed of the job trace")
	gap := flag.Duration("gap", 6*time.Second, "mean time between arrivals (Poisson)")
	out := flag.String("out", "bench/results", "results root directory")
	dir := flag.String("replay", "", "replay this saved run instead of running in kind")
	kubeContext := flag.String("context", "kind-nexus", "kubeconfig context")
	flag.Parse()

	err := func() error {
		if *dir != "" {
			in, err := load(*dir)
			if err != nil {
				return err
			}
			return report(in, "")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
		defer cancel()
		in, details, err := record(ctx, *kubeContext, *jobs, *seed, *gap)
		if err != nil {
			return err
		}
		dir, err := benchout.Dir(*out, "G")
		if err != nil {
			return err
		}
		if err := save(dir, in); err != nil {
			return err
		}
		meta := benchout.NewMeta("G", "kind, replayed in the simulator", "go run ./cmd/crosscheck "+strings.Join(os.Args[1:], " "))
		meta.Details = details
		if err := benchout.WriteJSON(filepath.Join(dir, "meta.json"), meta); err != nil {
			return err
		}
		return report(in, dir)
	}()
	if err != nil {
		fmt.Fprintln(os.Stderr, "crosscheck:", err)
		os.Exit(1)
	}
}

// ---- recording a run in kind ----

func record(ctx context.Context, kubeContext string, n int, seed uint64, gap time.Duration) (simulator.ReplayInput, map[string]any, error) {
	in := simulator.ReplayInput{Jobs: map[model.JobID]model.Job{}}
	cfg, err := config.GetConfigWithContext(kubeContext)
	if err != nil {
		return in, nil, err
	}
	s := runtime.NewScheme()
	if err := errors.Join(clientgoscheme.AddToScheme(s), v1alpha1.AddToScheme(s)); err != nil {
		return in, nil, err
	}
	c, err := client.New(cfg, client.Options{Scheme: s})
	if err != nil {
		return in, nil, err
	}
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return in, nil, err
	}
	accels := []accelerator.Accelerator(accelerator.Default())

	if in.Base, err = baseSnapshot(ctx, c, accels); err != nil {
		return in, nil, err
	}
	run := "g" + time.Now().UTC().Format("0102-150405")
	prefix := run + "-"
	r := rand.New(rand.NewPCG(seed, 0x6372_6f73_7363_686b))
	started := metav1.Now()
	fmt.Printf("submitting %d AIJobs (%s*), mean gap %s\n", n, prefix, gap)
	defer func() { // clean up with a fresh context, also after a timeout
		cctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		for _, t := range []string{"a", "b", "c"} {
			var l v1alpha1.AIJobList
			if c.List(cctx, &l, client.InNamespace("tenant-research-"+t)) != nil {
				continue
			}
			for i := range l.Items {
				if strings.HasPrefix(l.Items[i].Name, prefix) {
					_ = c.Delete(cctx, &l.Items[i], client.PropagationPolicy(metav1.DeletePropagationBackground))
				}
			}
		}
	}()
	for i := 0; i < n; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return in, nil, ctx.Err()
			case <-time.After(time.Duration(r.ExpFloat64() * float64(gap))):
			}
		}
		if err := c.Create(ctx, sleepJob(r, fmt.Sprintf("%s%03d", prefix, i))); err != nil {
			return in, nil, err
		}
	}

	// Wait until every job has finished.
	var mine []v1alpha1.AIJob
	for {
		var l v1alpha1.AIJobList
		if err := c.List(ctx, &l); err != nil {
			return in, nil, err
		}
		mine = mine[:0]
		left := 0
		for _, aj := range l.Items {
			if strings.HasPrefix(aj.Name, prefix) {
				mine = append(mine, aj)
				if !aj.Status.Phase.Terminal() {
					left++
				}
			}
		}
		if left == 0 {
			break
		}
		select {
		case <-ctx.Done():
			return in, nil, fmt.Errorf("%d jobs unfinished: %w", left, ctx.Err())
		case <-time.After(3 * time.Second):
		}
	}
	phases := map[string]int{}
	retried := 0
	for i := range mine {
		aj := &mine[i]
		phases[string(aj.Status.Phase)]++
		if aj.Status.Attempt > 1 {
			retried++
		}
		j := model.Job{ID: admission.JobID(aj), Tenant: admission.TenantOf(aj.Namespace), Class: model.PriorityClass(aj.Spec.Scheduling.PriorityClass),
			Priority: aj.Spec.Scheduling.Priority, Requests: admission.RequestsFor(aj, accels), SubmittedAt: aj.CreationTimestamp.UTC(), Attempt: 1}
		if a := aj.Spec.Resources.Accelerator; a != nil {
			j.Accelerator = accelerator.SimulatedGPU
		}
		in.Jobs[j.ID] = j
	}
	if in.Events, err = decisionLog(ctx, kube, started, prefix); err != nil {
		return in, nil, err
	}
	return in, map[string]any{"jobs": n, "seed": seed, "mean_gap_seconds": gap.Seconds(), "final_phases": phases,
		"jobs_with_retries": retried, "policy": policyOf(in.Events), "gpus": "simulated extended resource",
		"trace": "busybox sleep 10-60 s; tenants a/b/c 35/40/25%; GPUs: 0 (20%), else 1-2 (a, c) or 1-4 (b)"}, nil
}

// baseSnapshot reads the idle cluster exactly as the admission loop does.
func baseSnapshot(ctx context.Context, c client.Client, accels []accelerator.Accelerator) (model.Snapshot, error) {
	var jobs v1alpha1.AIJobList
	var queues v1alpha1.TenantQueueList
	var nodes corev1.NodeList
	var pods corev1.PodList
	for _, l := range []client.ObjectList{&jobs, &queues, &nodes, &pods} {
		if err := c.List(ctx, l); err != nil {
			return model.Snapshot{}, err
		}
	}
	for i := range jobs.Items {
		if !jobs.Items[i].Status.Phase.Terminal() {
			return model.Snapshot{}, fmt.Errorf("AIJob %s is still active; the cross-check needs an idle cluster", admission.JobID(&jobs.Items[i]))
		}
	}
	s, _ := admission.Build(admission.Inputs{Queues: queues.Items, Nodes: nodes.Items, Pods: pods.Items}, time.Now().UTC(), accels)
	return s, nil
}

func sleepJob(r *rand.Rand, name string) *v1alpha1.AIJob {
	tenant, most := "c", int32(2)
	switch x := r.Float64(); {
	case x < 0.35:
		tenant = "a"
	case x < 0.75:
		tenant, most = "b", 4
	}
	cpu, mem := resource.MustParse("100m"), resource.MustParse("64Mi")
	aj := &v1alpha1.AIJob{
		ObjectMeta: metav1.ObjectMeta{Namespace: "tenant-research-" + tenant, Name: name},
		Spec: v1alpha1.AIJobSpec{
			WorkloadType: v1alpha1.Training, Image: "busybox:1.37",
			Command:    []string{"sleep", strconv.Itoa(10 + r.IntN(51))},
			Resources:  v1alpha1.JobResources{CPU: &cpu, Memory: &mem},
			Scheduling: v1alpha1.SchedulingSpec{Priority: int32(r.IntN(101))},
		},
	}
	if r.Float64() >= 0.2 {
		aj.Spec.Resources.Accelerator = &v1alpha1.AcceleratorRequest{Kind: "simulated", Count: 1 + r.Int32N(most)}
	}
	return aj
}

// decisionLog reads the manager's JSON lines about this run's jobs.
func decisionLog(ctx context.Context, kube kubernetes.Interface, since metav1.Time, prefix string) ([]simulator.ReplayEvent, error) {
	const ns = "nexus-system"
	pods, err := kube.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/name=nexus-manager"})
	if err != nil {
		return nil, err
	}
	if len(pods.Items) != 1 {
		return nil, fmt.Errorf("want one manager Pod, found %d", len(pods.Items))
	}
	since.Time = since.Add(-2 * time.Second)
	rc, err := kube.CoreV1().Pods(ns).GetLogs(pods.Items[0].Name, &corev1.PodLogOptions{SinceTime: &since}).Stream(ctx)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	var out []simulator.ReplayEvent
	sc := bufio.NewScanner(rc)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		if !strings.HasPrefix(sc.Text(), `{"kind":`) {
			continue
		}
		var e simulator.ReplayEvent
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return nil, err
		}
		if _, name, _ := strings.Cut(e.Job, "/"); strings.HasPrefix(name, prefix) {
			out = append(out, e)
		}
	}
	return out, sc.Err()
}

func policyOf(events []simulator.ReplayEvent) string {
	if len(events) == 0 {
		return ""
	}
	return events[0].Policy
}

// ---- files ----

func save(dir string, in simulator.ReplayInput) error {
	jobs := make([]model.Job, 0, len(in.Jobs))
	for _, j := range in.Jobs {
		jobs = append(jobs, j)
	}
	sort.Slice(jobs, func(a, b int) bool { return jobs[a].ID < jobs[b].ID })
	f, err := os.Create(filepath.Join(dir, eventsFile))
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	for _, e := range in.Events {
		if err := enc.Encode(e); err != nil {
			f.Close()
			return err
		}
	}
	return errors.Join(f.Close(), benchout.WriteJSON(filepath.Join(dir, baseFile), in.Base), benchout.WriteJSON(filepath.Join(dir, jobsFile), jobs))
}

func load(dir string) (simulator.ReplayInput, error) {
	in := simulator.ReplayInput{Jobs: map[model.JobID]model.Job{}}
	var jobs []model.Job
	for name, v := range map[string]any{baseFile: &in.Base, jobsFile: &jobs} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return in, err
		}
		if err := json.Unmarshal(b, v); err != nil {
			return in, fmt.Errorf("%s: %w", name, err)
		}
	}
	for _, j := range jobs {
		in.Jobs[j.ID] = j
	}
	f, err := os.Open(filepath.Join(dir, eventsFile))
	if err != nil {
		return in, err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	for {
		var e simulator.ReplayEvent
		if err := dec.Decode(&e); errors.Is(err, io.EOF) {
			return in, nil
		} else if err != nil {
			return in, err
		}
		in.Events = append(in.Events, e)
	}
}

// ---- comparison ----

// report replays in, prints the result and, if dir is set, writes
// summary.csv and mismatches.csv there.
func report(in simulator.ReplayInput, dir string) error {
	name := policyOf(in.Events)
	p, err := policy.Lookup(name)
	if err != nil {
		return err
	}
	sum := [][]string{{"mode", "policy", "jobs", "cycles", "admissions", "matched", "match_rate", "mismatch_node", "mismatch_order", "mismatch_timing", "mismatch_never", "mismatches_with_race"}}
	det := [][]string{{"mode", "job", "class", "race", "kind_cycle", "kind_position", "kind_node", "replay_cycle", "replay_position", "replay_node"}}
	for _, m := range []struct {
		name   string
		resync bool
	}{{"free-running", false}, {"per-decision", true}} {
		rep, err := simulator.Replay(p, in, m.resync)
		if err != nil {
			return err
		}
		if rep.Admissions == 0 {
			return errors.New("the decision log has no admissions for this run")
		}
		count := map[string]int{}
		races := 0
		for _, x := range rep.Mismatches {
			count[x.Class]++
			if x.Race {
				races++
			}
			det = append(det, []string{m.name, x.Job, x.Class, strconv.FormatBool(x.Race),
				strconv.Itoa(x.Kind.Cycle), strconv.Itoa(x.Kind.Pos), x.Kind.Node,
				strconv.Itoa(x.Replay.Cycle), strconv.Itoa(x.Replay.Pos), x.Replay.Node})
		}
		rate := float64(rep.Matched) / float64(rep.Admissions)
		fmt.Printf("%-13s %s: %d of %d admissions match (%.1f%%) over %d cycles; mismatches: %v, %d near a race\n",
			m.name, name, rep.Matched, rep.Admissions, 100*rate, rep.Cycles, count, races)
		sum = append(sum, []string{m.name, name, strconv.Itoa(len(in.Jobs)), strconv.Itoa(rep.Cycles), strconv.Itoa(rep.Admissions), strconv.Itoa(rep.Matched),
			strconv.FormatFloat(rate, 'f', 4, 64), strconv.Itoa(count[simulator.MismatchNode]), strconv.Itoa(count[simulator.MismatchOrder]),
			strconv.Itoa(count[simulator.MismatchTiming]), strconv.Itoa(count[simulator.MismatchNever]), strconv.Itoa(races)})
	}
	if dir == "" {
		return nil
	}
	if err := benchout.WriteCSV(filepath.Join(dir, "summary.csv"), sum); err != nil {
		return err
	}
	if err := benchout.WriteCSV(filepath.Join(dir, "mismatches.csv"), det); err != nil {
		return err
	}
	fmt.Println("wrote", filepath.ToSlash(dir))
	return nil
}
