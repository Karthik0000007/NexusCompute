# NexusCompute

[日本語版 README](README.ja.md)

> **Personal project, not affiliated with Preferred Networks / Preferred Networks とは関係ありません。**
> GPUs inside kind are simulated extended resources, and clusters larger than two workers exist only in the simulator. Every result below says which of the two it is.

NexusCompute is a small multi-tenant platform for AI jobs on Kubernetes, written in Go. Teams submit training, batch and serving jobs as one custom resource, `AIJob`. The platform queues them by quota and policy, chooses a node, restarts them after failures from their last checkpoint, and explains in English or Japanese why a job is waiting.

It was built in under a week in December 2026, on one laptop with 7.7 GB of RAM, to learn how these systems work and to measure how well each part does its job.

![Grafana dashboard in Japanese during the kind cross-check run](docs/images/dashboard-ja.png)

## What works

A feature is listed only if a test or a recorded run proves it.

| Feature | Proof |
| --- | --- |
| `AIJob` and `TenantQueue` custom resources; the API server rejects invalid specs | envtest: `TestCELValidation` |
| Five admission policies (FIFO, priority with ageing, DRF, best-fit, GPU-count match), the same code in the simulator and in the controller | unit tests, `FuzzAdmit`, Experiment G |
| Tenant quotas: a job over quota waits, with the missing resource and its queue position | envtest and kind: `TestQuotaKeepsSecondJobQueued` |
| One child Job per attempt, also when the controller crashes right after creating it | envtest, and Experiment C in kind |
| Retries with exponential backoff, a retry limit, a time limit, and cancellation | envtest, Experiment C |
| After a worker is lost, training continues on the other worker from its last checkpoint; late writes of the old Pod are kept apart | Experiment C: `TestFailureNodeLoss` |
| One PostgreSQL record per attempt: commit SHA, config hash, image digest, metrics. No names or emails | kind: `TestTrainingSucceedsAndIsRecorded` |
| Serving: an `OnlineInference` job becomes a Deployment and a Service | kind: `TestServingAnswersInJapanese` |
| `nexusctl` in English and Japanese: every command, help text and error, with times in JST. A missing translation fails a test | snapshot tests of every command, `TestNoHardcodedText`, `TestCatalogParity` |
| Prometheus metrics without job or user IDs; Grafana dashboards in both languages from one source | `TestLabelsAreLowCardinality`, `TestDashboardParity`, the screenshot above |

```console
$ nexusctl explain sleep-b -n tenant-research-a --lang ja
AIJob tenant-research-a/sleep-b（Training）
フェーズ:     待機中
試行:         1 回目（最大 4 回）
理由:         待機中: テナントの GPU クォータが不足しています（要求 2、残り 0）。キューの 1 番目です。
判断:         ポリシー drf、2026-12-15 21:44:47 JST（20秒前）
```

## Results

The tables are generated from the CSV files in [`bench/results`](bench/results) (`make tables`). Methods and metric definitions are in the [benchmark plan](docs/BENCHMARK_PLAN.md). Hardware: Intel Core i5-12500H, 7.7 GB RAM, Windows 11 with WSL2 and Docker Desktop.

### Do jobs survive failures? (Experiment C, kind)

<!-- table:C -->
*Measured in kind (simulated GPUs). 2026-12-15, commit 4a0645e + uncommitted changes, `make e2e-failures RUNS=3`.*

| Failure | Runs passed | Recovery, median (min–max), s | Checkpointed epochs lost | Duplicate Jobs |
| --- | ---: | ---: | ---: | ---: |
| Pod crash | 3/3 | 10.0 (10.0–10.0) | 0 | 0 |
| Controller crash after creating a Job | 3/3 | 1.0 (1.0–3.0) | – | 0 |
| Worker node loss | 3/3 | 85.5 (85.1–92.8) | 0 | 0 |
| Time limit exceeded | 3/3 | – | – | 0 |
<!-- /table:C -->

The node-loss test freezes a worker with `docker pause` during training. Most of the recovery time, about 75 s, is Kubernetes deciding that the node is gone and evicting the Pod; 10 s is the retry delay. After the worker came back, the old Pod wrote one or two more checkpoints in every run, while the new attempt was already training. Each attempt writes to its own directory, so nothing was overwritten. In the second scenario the manager is killed between creating the child Job and recording it.

### Which policy waits least? (Experiment A, simulated)

<!-- table:A -->
*Simulated, median of 10 seeds × 400 jobs. 2026-12-15, commit 4a0645e + uncommitted changes, `go run ./cmd/simulate -exp A -trace mixed-3tenants -seeds 10`.*

| Policy | Median wait (min) | p95 wait (min) | Jobs waiting > 4 h | GPU utilization | Jain's fairness index |
| --- | ---: | ---: | ---: | ---: | ---: |
| `fifo` | 415 | 1076 | 228 | 0.76 | 0.53 |
| `priority-aging` | 0 | 187 | 15 | 0.76 | 0.80 |
| `drf` | 0 | 174 | 16 | 0.76 | 0.90 |
| `best-fit` | 420 | 1054 | 230 | 0.75 | 0.54 |
| `gpu-match` | 420 | 1059 | 230 | 0.75 | 0.53 |
<!-- /table:A -->

Strict FIFO lets one large job at the head block everyone, so hundreds of jobs wait for hours while GPUs are free. Ageing and DRF let jobs that fit go past it. `best-fit` and `gpu-match` change only placement and keep the FIFO order, so they wait as long as FIFO.

### Can one team take over the cluster? (Experiment B, simulated)

Tenant A submits five times as many jobs as B or C.

<!-- table:B -->
*Simulated, median of 10 seeds × 400 jobs. 2026-12-15, commit 4a0645e + uncommitted changes, `go run ./cmd/simulate -exp B -seeds 10`.*

| Setup | p95 wait (min) | Median wait of tenant B (min) | GPU utilization | Jain's fairness index | Jobs that can never start |
| --- | ---: | ---: | ---: | ---: | ---: |
| `fifo-noquota` | 960 | 336 | 0.77 | 0.42 | 0.0 |
| `fifo-equal-quota` | 2361 | 0 | 0.35 | 1.00 | 26.5 |
| `fifo-weighted-quota` | 690 | 0 | 0.40 | 0.50 | 32.5 |
| `drf` | 414 | 0 | 0.82 | 1.00 | 0.0 |
<!-- /table:B -->

Fixed quotas protect the other tenants, but they leave GPUs idle, and jobs larger than their tenant's quota can never start. DRF shares fairly without reserving anything. This is why the manager runs `drf` by default ([ADR-0010](docs/adr/0010-default-policy.md)).

### Does placement reduce fragmentation? (Experiment D, simulated)

<!-- table:D -->
*Simulated, median of 10 seeds × 400 jobs. 2026-12-15, commit 4a0645e + uncommitted changes, `go run ./cmd/simulate -exp D -seeds 10`.*

| Trace @ cluster | Policy | Stranded GPU-hours | p95 wait (min) | GPU utilization |
| --- | ---: | ---: | ---: | ---: |
| `gpu-frag@gpu-pool` | `fifo` | 62.6 | 162 | 0.80 |
| `gpu-frag@gpu-pool` | `best-fit` | 61.7 | 154 | 0.79 |
| `gpu-frag@gpu-pool` | `gpu-match` | 62.1 | 157 | 0.79 |
| `gpu-frag@gpu-pool` | `drf` | 35.6 | 127 | 0.79 |
| `gpu-frag@gpu-pool` | `drf/best-fit` | 31.2 | 125 | 0.80 |
| `gpu-frag@gpu-pool` | `drf/gpu-match` | 32.1 | 136 | 0.80 |
| `gpu-frag@default` | `fifo` | 75.5 | 1912 | 0.79 |
| `gpu-frag@default` | `best-fit` | 75.5 | 1912 | 0.79 |
| `gpu-frag@default` | `gpu-match` | 75.5 | 1912 | 0.79 |
| `gpu-frag@default` | `drf` | 32.8 | 868 | 0.84 |
| `gpu-frag@default` | `drf/best-fit` | 28.0 | 845 | 0.84 |
| `gpu-frag@default` | `drf/gpu-match` | 28.0 | 845 | 0.84 |
| `mixed-3tenants@default` | `fifo` | 25.3 | 1076 | 0.76 |
| `mixed-3tenants@default` | `best-fit` | 17.8 | 1054 | 0.75 |
| `mixed-3tenants@default` | `gpu-match` | 17.8 | 1059 | 0.75 |
| `mixed-3tenants@default` | `drf` | 13.4 | 174 | 0.76 |
| `mixed-3tenants@default` | `drf/best-fit` | 14.0 | 221 | 0.75 |
| `mixed-3tenants@default` | `drf/gpu-match` | 13.3 | 221 | 0.75 |
<!-- /table:D -->

Much less than the order does. With DRF, best-fit strands fewer GPU-hours on the GPU-only pool, but compared seed by seed it strands more on the mixed trace, so first-fit stays the default. On the small default cluster best-fit and GPU-count match often make the same choice, because only two nodes have GPUs. The GPU-count rule follows an idea published by Preferred Networks ([tech blog, 8 Dec 2025](https://preferred.jp/en/blog/tech/kubernetes_scheduler_benchmark/)); this is a reimplementation on a toy cluster and says nothing about their system.

### Does the real controller decide like the simulator? (Experiment G)

<!-- table:G -->
*One run in kind, replayed in the simulator. 2026-12-15, commit 4a0645e + uncommitted changes, `go run ./cmd/crosscheck -jobs 50`.*

| Comparison | Policy | Admissions | Same cycle, order and node | Match rate | Mismatches due to a read race |
| --- | ---: | ---: | ---: | ---: | ---: |
| Whole run (a difference can cause later ones) | `drf` | 50 | 50 | 100% | – |
| Each decision on its own | `drf` | 50 | 50 | 100% | 0 |
<!-- /table:G -->

The first run matched only 42 of 50 decisions ([data](bench/results/G/2026-12-15-4a0645e-before-fix)). All eight differences had one cause: the manager wrote down a cycle's time *after* reading the cluster, so its log claimed to know about jobs that had finished while it was reading. The decisions were right and the log was wrong. With the time taken before the first read, a second run of 50 jobs matches completely, with the replay never corrected along the way. This shows that both sides decide alike. It does not show that simulated durations or arrivals are realistic.

### Tests

<!-- table:tests -->
*Counts include subtests. 2026-12-15, commit 4a0645e + uncommitted changes, `make test-report E2E=1`.*

| Suite | Passed | Failed | Skipped |
| --- | ---: | ---: | ---: |
| Go unit, golden and fuzz-seed tests (`make test`) | 197 | 0 | 22 |
| Controller tests on a real API server (`make test-envtest`) | 22 | 0 | 0 |
| Python workload tests (`make test-python`) | 16 | 0 | 0 |
| End to end in kind (`make e2e`) | 3 | 0 | 0 |
<!-- /table:tests -->

The tests skipped in the first row need an API server or a database; 21 of the 22 are the controller tests of the second row. The 12 failure runs of Experiment C are not counted here.

## Quick start

You need Docker Desktop (or Docker), kind v0.33.0, kubectl 1.36–1.38, Go 1.21 or newer (it downloads the pinned 1.26 toolchain), `make`, and Python 3 for the training data. On Windows, run `make` from Git Bash.

```sh
make dev-up           # kind: 1 control-plane + 2 workers, simulated GPUs (4 + 2), tenant Namespaces
make workload-images  # training and classifier images; downloads CIFAR-10 (163 MB) once; ~8 min here
make deploy           # CRDs, manager, PostgreSQL, tenant quotas
make doctor           # checks the environment and prints a fix for each problem
go build -o bin/ ./cmd/nexusctl
```

Tenant `research-a` has a quota of 2 GPUs. Submit two jobs that need 2 each, and ask why the second one waits:

```sh
bin/nexusctl submit -f deploy/samples/demo-quota.yaml
bin/nexusctl get -n tenant-research-a
bin/nexusctl explain sleep-b -n tenant-research-a --lang ja   # or NEXUS_LANG=ja
```

Train a model, then read its log and its record:

```sh
bin/nexusctl submit -f deploy/samples/training.yaml
bin/nexusctl logs train-cnn -n tenant-research-a -f
kubectl -n nexus-system exec deploy/nexus-postgres -- psql -U nexus -d nexus \
  -c "SELECT name, attempt, result, node, last_epoch, commit_sha, image_digest FROM attempt_records"
```

Other targets: `make test` (no cluster), `make test-envtest`, `make e2e`, `make e2e-failures` (about 25 min), `make bench-sim` (about 3 min), `make bench-crosscheck` (about 10 min), `make obs-up` (Grafana on port 3000). `make help` lists them all. `make dev-down` deletes the cluster.

[`docs/demo.cast`](docs/demo.cast) is a recorded terminal session of a worker failure (`asciinema play docs/demo.cast`).

## Design in short

- **The admission loop and the reconciler are separate.** Ordering a queue needs every pending job at once, and reconciling needs only one. Each status field has one writer. ([ADR-0003](docs/adr/0003-admission-loop-and-node-pinning.md))
- **One policy package, two users.** `internal/scheduler` is pure Go with an injected clock. The simulator and the controller call the same `policy.Admit`. ([ADR-0005](docs/adr/0005-shared-pure-policy-package.md))
- **Child names are deterministic, and the platform owns retries.** Attempt *n* is always the Job `<aijob>-a<n>`, so the API server's unique names prevent duplicates. ([ADR-0006](docs/adr/0006-retries-naming-fencing.md))
- **The attempt number is a fencing token.** A lost node can come back and its old Pod keeps writing for a while. It writes to its own directory, which newer attempts stop reading once they have started. ([FAILURE_MODEL](docs/FAILURE_MODEL.md))
- **Status is neutral.** The cluster stores reason codes and numbers; sentences are made at display time, in either language. ([ADR-0008](docs/adr/0008-neutral-status-bilingual-rendering.md))

More: [architecture](ARCHITECTURE.md), [scheduler design](docs/SCHEDULER_DESIGN.md), [all ADRs](docs/adr/README.md), and [why not Kueue](docs/adr/0004-kueue-considered.md).

## A bug that only the real cluster showed

In the first run on kind, three attempts of one job trained at the same time, although all controller tests passed. The controller had read an old copy of the job from its cache, seen no child Job, and created again one that it had just deleted. The test API client has no cache, so the tests could not see it. The fix reads the job again without the cache just before creating a child, and removes active children of finished attempts. The tests now include a client that serves old data. ([FAILURE_MODEL §4](docs/FAILURE_MODEL.md), "Stale views")

## Limits

- **Simulated:** GPUs in kind are a counter with no device behind it. Shared checkpoint storage is one host directory mounted into both workers. Every kind node reports the CPU and memory of the whole laptop.
- **The models are small on purpose.** Training is a 2-layer CNN on 5,000 CIFAR-10 images; its accuracy (0.37 after 5 epochs) is not comparable with published CIFAR-10 results. The Japanese classifier is a Naive Bayes model trained on 48 sentences written for this project.
- **Tenants are not isolated for security.** There is no per-tenant RBAC, NetworkPolicy or admission webhook, and the user ID on a record is declared by the user.
- **One control plane and one manager replica.** Neither failure is survivable, and neither is tested.
- **DRF can overtake a large job for a long time.** There is no reservation for it yet.
- Error details that come from Kubernetes itself stay in English in Japanese mode.

## What I would improve next

1. A reservation for a job that has waited too long, so that DRF's backfilling cannot starve large jobs.
2. Placement as a kube-scheduler plugin instead of node pinning, and gang scheduling for distributed training.
3. A validating webhook and per-tenant RBAC, so that the user ID on a record can be trusted.
4. Two manager replicas with leader election, tested by killing the leader.
5. An NVIDIA implementation of the `Accelerator` interface, tested on a real GPU.

## Not yet done

- The Japanese text (CLI, dashboards, README) has **not been reviewed by a native speaker** (未レビュー).
- Experiment E, serving under load, was planned and not run.
- Kubernetes' own `scheduler_perf` benchmark was not run against this scheduler.
- Nothing was run on a real GPU.

## Repository

```text
api/v1alpha1                 AIJob and TenantQueue types
cmd/                         manager, nexusctl, simulate, crosscheck, gendash, report
internal/scheduler           model and policies; pure Go, no Kubernetes imports (a test checks this)
internal/admission           admission loop: cluster objects -> policy snapshot -> status.admission
internal/controller          AIJob reconciler: attempts, retries, node loss, records
internal/i18n, explain, doctor, reasons   bilingual catalogs and what is rendered from them
internal/records, metrics, accelerator, fault, benchout
simulator                    discrete-event simulator, traces, replay
workloads                    training and Japanese classifier (Python)
deploy, hack                 kind, CRDs, manager, PostgreSQL, Grafana, samples, scripts
tests/e2e                    tests in kind, including the failure scenarios
bench/results                CSV and meta.json of every result above
docs                         PRD, designs, ADRs, spike, Japanese overview and glossary
```

Licence: [Apache-2.0](LICENSE).
