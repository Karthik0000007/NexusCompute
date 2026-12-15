# Benchmark plan

Status: design 14 Dec 2026, updated the same day after the first M2 runs (changes are marked *M2*) and on 15 Dec when Experiments C and G were built (*M7*). Every number in the README comes from a command below, with its date, run count and hardware line, and its CSV is committed under `bench/results/`. Target values never appear in a results column. Simulated results are labelled "simulated".

## Experiments

| Exp | Question | Command | Runs | Environment |
| --- | --- | --- | --- | --- |
| A | Where does each policy win and lose on one mixed trace? | `make bench-sched TRACE=mixed-3tenants SEEDS=10` | 10 seeds × 5 presets | simulated |
| B | Can one team take over the cluster? | `make bench-fair SEEDS=10` | 10 seeds × 4 setups | simulated |
| C | Do jobs recover without duplicates? | `make e2e-failures` | 3 runs per scenario | kind (real Kubernetes, simulated GPUs) |
| D | Does GPU-count match beat best-fit on stranded GPUs? | `make bench-place SEEDS=10` | 10 seeds × 3 placers × 2 orderers (strict FIFO, DRF; *M7*) × 3 (trace, cluster) pairs | simulated |
| E | Serving under load | not run by 18 Dec 2026 | — | — |
| F | Is the Japanese interface complete? | `go test ./internal/i18n/... ./internal/explain/... ./cmd/nexusctl/...` | — | tests |
| G | Does kind make the same admissions as the simulator? | `make bench-crosscheck JOBS=50` | 1 run | kind vs replay |

## Simulated cluster

**`default`.** These are the four nodes from the original project plan, and the README calls them illustrative:

| Node | CPU | Memory | GPUs |
| --- | --- | --- | --- |
| A | 16 | 64 GiB | 2 |
| B | 32 | 128 GiB | 4 |
| C | 16 | 32 GiB | 0 |
| D | 8 | 16 GiB | 0 |

**`gpu-pool`** (*M2*, Experiment D only). Six GPU nodes, g1–g6, with GPU counts 8/4/8/4/2/4 and different CPU and memory ratios (see `simulator.GPUPoolCluster`). It was added because on `default` only node-a and node-b have GPUs, and node-a is both first by name and the tightest fit. So first-fit, best-fit and GPU-count match made identical choices on GPU-only traces (first run, 14 Dec 2026). The `default` runs are kept as that baseline.

## Traces

The generator is `simulator/trace.go`. It uses seeded `math/rand/v2` (PCG). Arrivals are Poisson and durations lognormal (σ = 0.6, median as below). Every trace has 400 jobs per seed. The arrival rate is computed so that the *offered* GPU load is 0.9 of GPU capacity. Offered load is the expected GPU-minutes arriving per minute divided by total GPUs; `meta.json` records the rate actually used.

| Job type | CPU | Memory | GPUs | Median duration |
| --- | --- | --- | --- | --- |
| small-cpu | 1 | 2 GiB | 0 | 5 min |
| large-cpu | 8 | 16 GiB | 0 | 60 min |
| batch | 2 | 8 GiB | 0 | 20 min |
| gpu-1 | 4 | 16 GiB | 1 | 45 min |
| gpu-2 | 8 | 32 GiB | 2 | 90 min |
| gpu-4 | 16 | 64 GiB | 4 | 180 min |

| Trace | Tenant mix (share of arrivals; job-type weights) |
| --- | --- |
| `mixed-3tenants` | **A** 40%: gpu-1 .3, gpu-2 .3, gpu-4 .1, large-cpu .2, batch .1. **B** 35%: gpu-1 .3, gpu-2 .1, large-cpu .2, batch .3, small-cpu .1. **C** 25%: small-cpu .6, batch .3, gpu-1 .1. Priority classes: 80% standard and 20% best-effort; `Priority` uniform 0–100. |
| `fair-3tenants` | Same job mix, but tenant A submits 5× as fast as B and C (arrival shares 5/7, 1/7, 1/7). This is the "one team floods the cluster" case. |
| `gpu-frag` | GPU jobs only: gpu-1 .5, gpu-2 .35, gpu-4 .15. Used in Experiment D. |

Experiment B's four setups:
1. `fifo` with no quotas (the baseline)
2. `fifo` with equal static quotas (each tenant ⅓ of every resource)
3. `fifo` with weighted static quotas (A ½, B ¼, C ¼)
4. `drf` with no quotas

## Metric definitions

| Metric | Definition |
| --- | --- |
| Wait time | `firstAdmittedAt − SubmittedAt`, per job, in minutes |
| Median / p95 wait | Per seed, over all jobs. Reported as the median across seeds, with the min–max range across seeds |
| Throughput | Completed jobs per simulated hour, measured until the last completion (makespan) |
| Unfinished | Jobs still pending when no event remains. They can never be admitted: for example, a job larger than its tenant's static quota |
| GPU share per tenant | The tenant's GPU-hours divided by all GPU-hours (Experiment B) |
| Makespan | Time from the first arrival to the last completion |
| Utilization (cpu, memory, gpu) | Time-weighted `Σ Allocated / Σ Allocatable` over the makespan |
| Max wait | The longest wait in the seed |
| Starvation count | Jobs that waited more than **4 h** (*M2*: a fixed threshold. The first draft used "10× the median", but that let strict FIFO's very long median hide its starved jobs.) |
| Stranded GPU-hours | Integral over time of all free GPUs, counted only while some pending GPU job asks for no more than the total free GPUs but no single node has that many free. This is fragmentation, not a plain lack of capacity (*M2*: refined). |
| Unplaceable queued jobs | Time-average number of pending jobs with reason `NoFittingNode`. Under strict policies, jobs behind a blocked head get `WaitingBehindHead` and are not counted. |
| Jain's index | `J = (Σx)² / (n Σx²)` over tenants that have pending or running work, where `x` is the tenant's weighted dominant share. Computed every 10 simulated minutes; the median and minimum over time are reported |
| Decision latency | Wall-clock time of one `policy.Admit` call, p50 and p95 per policy. This is the one wall-clock metric, and it is excluded from golden files. *M2:* the Windows wall clock moves in ~0.76 ms steps (measured 14 Dec 2026), so a single call measures 0. Every 10th cycle therefore re-runs `Admit` on the same snapshot in a batch lasting at least 2 ms (the count is calibrated once per run) and divides by the count. The decision itself comes from the first, untimed call. |
| Recovery time (C) | *M7*, per scenario. Pod crash: end of the failed attempt to start of the next. Controller crash: exit of the manager process to the restarted manager adopting the child Job. Node loss: `docker pause` to attempt 2 seen `Running`, polled every 3 s. Time limit: not applicable, the job is not retried |
| Epochs lost (C) | Highest epoch checkpointed when the node was paused, minus `resumedFromEpoch` of the next attempt. Work inside an unfinished epoch is always lost and is not counted |
| Late epochs fenced (C) | *M7.* Checkpoints the lost attempt still wrote after its node came back, while the next attempt was training |
| Duplicate Jobs (C) | The number of (AIJob, attempt) pairs with more than one child Job. Must be 0 |
| Cross-check match (G) | The fraction of admissions where kind and the replay agree on the admission cycle, the position among that cycle's admissions, and the node |

## Output format

Each run writes to `bench/results/<EXP>/<YYYY-MM-DD>-<shortsha>/`:

- `runs.csv`: one row per (setup, seed), with one column per metric above.
- `summary.csv`: one row per setup; medians across seeds plus min and max.
- `meta.json`:
  - the date (UTC) and the exact command
  - the git commit and whether the tree was dirty
  - the Go, kind and Kubernetes versions
  - seeds, trace parameters and the arrival rate
  - the hardware line: `Intel Core i5-12500H, RTX 3050 Laptop GPU (unused), 7.7 GB RAM, Windows 11 + WSL2 (Docker Desktop 29.2.0)`

README tables are generated from `summary.csv` by `make tables`, never typed by hand, and a unit test fails if they differ from the newest result. Each table is labelled with its date, its command and "simulated" or "kind".

## Cross-check method (Experiment G)

1. `cmd/crosscheck` reads the idle cluster as the admission loop does and saves it (`base.json`). It then submits 50 AIJobs (`busybox sleep`, 10–60 s, 0–4 simulated GPUs, three tenants, Poisson arrivals with a 6 s mean gap).
2. The manager logs every changed decision, every arrival in the queue and every release as JSON (SCHEDULER_DESIGN §8). The lines about these jobs are saved as `events.jsonl`, and the jobs as `jobs.json`.
3. The replay (`simulator/replay.go`) applies the recorded arrivals and releases and calls the same `policy.Admit` at the times of the recorded cycles. Because both sides use the same timing, a mismatch is a difference in decisions, not in timing.
4. The comparison is made twice:
   - *free-running*: the replay keeps its own state, so one different decision can cause others;
   - *per-decision*: after each cycle the state is set to what kind did, so each decision is judged alone.
5. Every mismatch is listed in `mismatches.csv` with its class: another node, another order, another cycle, or never admitted. It is also marked as a race if another job arrived or released while that cycle was reading the AIJobs (the log records how long the read took, plus 100 ms for writing the log line). The log cannot say whether the cycle saw such a change; the replay assumes it did not.

`go run ./cmd/crosscheck -replay bench/results/G/<run>` repeats the comparison from the saved files without a cluster.

**What the first run found (15 Dec 2026).** Only 42 of 50 decisions matched. The manager stamped each cycle after it had read the cluster (up to 0.3 s later), so releases that arrived during the read were logged as if the cycle had seen them. The cycle's time is now taken before the first read. The first run is kept in `bench/results/G/2026-12-15-4a0645e-before-fix`.

What this can and cannot show: it checks that the snapshot the controller builds from Kubernetes objects leads to the same decisions as the simulator's own bookkeeping. It does not check that simulated *durations* or arrival patterns are realistic.

## Reporting rules

- Explain every surprising result in one sentence.
- Never compare a simulated number with a kind number in the same table without labelling both.
- If a run fails or is cut, say so. Do not drop it silently.
