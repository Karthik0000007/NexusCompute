// Command simulate runs the scheduling experiments A, B and D of
// docs/BENCHMARK_PLAN.md on the simulator and writes runs.csv, summary.csv
// and meta.json under bench/results/<EXP>/<date>-<commit>/. All results are
// simulated.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/Karthik0000007/NexusCompute/simulator"
)

const defaultHardware = "Intel Core i5-12500H, RTX 3050 Laptop GPU (unused), 7.7 GB RAM, Windows 11 + WSL2 (Docker Desktop 29.2.0)"

type meta struct {
	Experiment   string                       `json:"experiment"`
	Environment  string                       `json:"environment"`
	DateUTC      string                       `json:"date_utc"`
	Command      string                       `json:"command"`
	Commit       string                       `json:"commit"`
	Dirty        bool                         `json:"dirty"`
	GoVersion    string                       `json:"go_version"`
	OSArch       string                       `json:"os_arch"`
	Hardware     string                       `json:"hardware"`
	Seeds        []uint64                     `json:"seeds"`
	JobsPerTrace int                          `json:"jobs_per_trace"`
	Clusters     map[string]simulator.Cluster `json:"clusters"`
	Traces       map[string]any               `json:"traces"`
	Setups       []simulator.Setup            `json:"setups"`
	WallSeconds  float64                      `json:"wall_seconds"`
}

func main() {
	exp := flag.String("exp", "A", "experiment: A (scheduling), B (fairness) or D (placement)")
	trace := flag.String("trace", "", "trace override (mixed-3tenants, fair-3tenants, gpu-frag)")
	seeds := flag.Int("seeds", 10, "number of seeds (1..N)")
	jobs := flag.Int("jobs", 400, "jobs per trace")
	out := flag.String("out", "bench/results", "results root directory")
	hw := flag.String("hardware", defaultHardware, "hardware line recorded in meta.json")
	flag.Parse()

	if err := run(*exp, *trace, *seeds, *jobs, *out, *hw); err != nil {
		fmt.Fprintln(os.Stderr, "simulate:", err)
		os.Exit(1)
	}
}

func run(exp, trace string, nSeeds, jobs int, outRoot, hw string) error {
	setups, err := simulator.Experiment(exp, trace)
	if err != nil {
		return err
	}
	start := time.Now()
	var rows []simulator.Row
	var seeds []uint64
	clusters := map[string]simulator.Cluster{}
	traces := map[string]any{}
	for s := 1; s <= nSeeds; s++ {
		seeds = append(seeds, uint64(s))
	}
	for _, su := range setups {
		for _, seed := range seeds {
			m, tr, err := simulator.RunSetup(su, seed, jobs, nil)
			if err != nil {
				return fmt.Errorf("%s seed %d: %w", su.Name, seed, err)
			}
			rows = append(rows, simulator.Row{Exp: exp, Setup: su, Seed: seed, M: m})
			cname := su.Cluster
			if cname == "" {
				cname = "default"
			}
			clusters[cname], _ = simulator.ClusterByName(cname)
			traces[su.Trace+"@"+su.Cluster] = map[string]any{"arrivals_per_min": tr.RatePerMin, "offered_gpu_load": tr.Spec.Load,
				"standard_share": tr.Spec.StandardShare, "tenants": tr.Spec.Tenants, "duration_sigma": simulator.DurationSigma}
		}
	}
	wall := time.Since(start)

	commit, dirty := gitState()
	dir := filepath.Join(outRoot, exp, time.Now().UTC().Format("2006-01-02")+"-"+commit)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	summary := simulator.Summarize(rows, true)
	if err := writeFile(filepath.Join(dir, "runs.csv"), func(f *os.File) error { return simulator.WriteRuns(f, rows, true) }); err != nil {
		return err
	}
	if err := writeFile(filepath.Join(dir, "summary.csv"), func(f *os.File) error { return simulator.WriteSummary(f, summary) }); err != nil {
		return err
	}
	md := meta{
		Experiment: exp, Environment: "simulated", DateUTC: time.Now().UTC().Format(time.RFC3339),
		Command: "go run ./cmd/simulate " + strings.Join(os.Args[1:], " "), Commit: commit, Dirty: dirty,
		GoVersion: runtime.Version(), OSArch: runtime.GOOS + "/" + runtime.GOARCH, Hardware: hw,
		Seeds: seeds, JobsPerTrace: jobs, Clusters: clusters, Traces: traces, Setups: setups, WallSeconds: wall.Seconds(),
	}
	if err := writeFile(filepath.Join(dir, "meta.json"), func(f *os.File) error {
		enc := json.NewEncoder(f)
		enc.SetIndent("", "  ")
		return enc.Encode(md)
	}); err != nil {
		return err
	}

	fmt.Printf("Experiment %s (simulated), %d seeds x %d jobs, %s. Medians across seeds:\n", exp, nSeeds, jobs, wall.Round(time.Millisecond))
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "setup\twait med (min)\twait p95 (min)\tthroughput/h\tGPU util\tstranded GPU-h\tJain med\tstarved\tunfinished\tdecision p95 (µs)\t")
	for _, su := range setups {
		get := func(metric string) float64 { r, _ := simulator.Lookup(summary, su.Name, metric); return r.Median }
		fmt.Fprintf(tw, "%s\t%.1f\t%.1f\t%.2f\t%.3f\t%.1f\t%.3f\t%.1f\t%.1f\t%.1f\t\n", su.Name,
			get("wait_median_min"), get("wait_p95_min"), get("throughput_per_h"), get("util_gpu"),
			get("stranded_gpu_hours"), get("jain_median"), get("starved"), get("unfinished"), get("decision_p95_us"))
	}
	tw.Flush()
	fmt.Println("wrote", filepath.ToSlash(dir))
	return nil
}

func writeFile(path string, write func(*os.File) error) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := write(f); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func gitState() (string, bool) {
	out, err := exec.Command("git", "rev-parse", "--short", "HEAD").Output()
	if err != nil {
		return "nogit", true
	}
	st, _ := exec.Command("git", "status", "--porcelain").Output()
	return strings.TrimSpace(string(out)), len(strings.TrimSpace(string(st))) > 0
}
