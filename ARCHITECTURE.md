# Architecture

Status: 15 Dec 2026. This file describes only code that runs today; plans are in the README under "What I would improve next". Details are in [docs/SCHEDULER_DESIGN.md](docs/SCHEDULER_DESIGN.md) and [docs/FAILURE_MODEL.md](docs/FAILURE_MODEL.md).

## Overview

```mermaid
flowchart LR
    U[Researcher] -->|YAML / nexusctl| API[(Kubernetes API:<br/>AIJob, TenantQueue)]
    subgraph M[nexus manager - one replica, control-plane node]
        R[AIJob reconciler]
        A[Admission loop]
    end
    P[[policy package<br/>pure Go]]
    S[Simulator<br/>cmd/simulate] --> P
    A --> P
    API <--> R
    API <--> A
    R -->|signal| A
    R -->|Job / Deployment pinned to node| K[kube-scheduler + kubelet]
    K --> W1[nexus-worker<br/>4 simulated GPUs]
    K --> W2[nexus-worker2<br/>2 simulated GPUs]
    W1 & W2 --- C[(shared /nexus-shared<br/>checkpoints)]
    R --> DB[(PostgreSQL<br/>attempt records)]
    M -->|/metrics| PR[Prometheus → Grafana en/ja]
    U -->|explain --lang ja| API
```

The policy package is shared by the simulator and the admission loop, and it has no Kubernetes imports (a test enforces this). Everything that talks to Kubernetes sits around it.

## Components

| Component | Package | Responsibility |
| --- | --- | --- |
| API types | `api/v1alpha1` | `AIJob` (namespaced) and `TenantQueue` (cluster-scoped), with CEL validation. Group `compute.karthik0000007.github.io`. |
| Admission loop | `internal/admission` | Builds a `model.Snapshot` from AIJobs, TenantQueues, Nodes and Pods (uncached reads), calls `policy.Admit`, and patches `status.admission`. |
| Policy | `internal/scheduler/policy`, `…/model` | Orderers (FIFO, PriorityAging, DRF), Placers (FirstFit, BestFit, GPUCountMatch), and `Admit`. Deterministic, with an injected clock. |
| AIJob reconciler | `internal/controller` | Deterministic children, node pinning, phase and attempt status, backoff, node-loss classification, cancellation, records. Reads through the cache, but re-reads the AIJob uncached right before creating a child, and deletes active children of ended attempts (FAILURE_MODEL §4, "Stale views"). |
| Accelerator | `internal/accelerator` | Maps an accelerator kind to an extended-resource name, reads per-node capacity, and lists what to add to the Pod. Only `simulated` is implemented. |
| Reasons and i18n | `internal/reasons`, `internal/i18n`, `internal/explain` | Reason codes stored as neutral data, rendered to English or Japanese at display time from embedded catalogs. |
| Records | `internal/records` | Upserts one row per (AIJob UID, attempt) into PostgreSQL. |
| Metrics | `internal/metrics` | Prometheus collectors. Labels are limited to tenant, policy, reason, workload_type, phase, node, resource and action; a test fails on any other label, so job and user IDs cannot become one. |
| Dashboards | `cmd/gendash`, `deploy/grafana` | One source file generates the English and the Japanese Grafana dashboard. Tests check that both are up to date and use only metrics the manager exports. |
| CLI | `cmd/nexusctl` | submit, get, describe, logs, cancel, explain, rerun and doctor; `--lang en|ja`. |
| Simulator | `simulator`, `cmd/simulate` | A discrete-event engine on a virtual clock and a seeded trace generator. |
| Cross-check | `cmd/crosscheck`, `simulator/replay.go` | Runs jobs in kind, replays the manager's decision log through the same policy code, and compares every admission. |
| Results | `internal/benchout`, `cmd/report` | CSV and `meta.json` layout of `bench/results`; fills the README tables from them. |
| Workloads | `workloads/*` (Python) | Training (a small CNN with checkpoints), Japanese batch inference, serving. |

## Who writes what

Each status field has exactly one writer, so the two control loops never overwrite each other.

| Field | Writer |
| --- | --- |
| `spec` (including `spec.cancel`) | the user, through `nexusctl` or kubectl |
| `status.admission` | admission loop |
| `status.phase`, `attempt`, `attempts[]`, `nextRetryAt`, `conditions`, timestamps | AIJob reconciler |
| Child Job, Deployment and Service | AIJob reconciler (created once per attempt, never updated) |
| `TenantQueue.status` | nobody yet (reserved for a usage summary; usage is recomputed from AIJob status every cycle) |

An admission is valid only for the attempt it names (`status.admission.attempt`). A new attempt therefore needs a new admission, and the reconciler never clears it.

## One job, start to finish

1. `nexusctl submit` creates an AIJob in `tenant-<name>`. CEL rejects invalid specs.
2. The reconciler sees no valid admission, sets `Queued` and signals the admission loop.
3. The admission loop runs a cycle and writes `status.admission` (`Admitted` on a node, or the reason it waits, with the numbers).
4. The reconciler creates `<aijob>-a1` with a required node affinity to that node, the checkpoint PVC, and `NEXUS_ATTEMPT=1`.
5. kube-scheduler binds the Pod and the kubelet runs it. The reconciler follows it through `Running` to `Succeeded`, or to a failure (FAILURE_MODEL §3).
6. On failure: backoff, then attempt 2 goes back to step 3, excluding a lost node, and resumes from `attempt-1/` checkpoints.
7. Each finished attempt is upserted to PostgreSQL. Metrics count submissions, admissions, retries and recoveries.
8. `nexusctl explain --lang ja` renders `status.admission` and `attempts[]` into Japanese and shows times in JST.

## Deployment (kind on one laptop)

- **Cluster:** kind with 1 control-plane and 2 workers, Kubernetes 1.37.0, the node image pinned by digest. The kubelet sets `failCgroupV1: false` because Docker Desktop's WSL2 kernel uses cgroup v1.
- **Control-plane node:** the manager (one replica) and PostgreSQL are pinned here, so losing a worker never takes the controller or the records down.
- **Workers:** each has a pool label and simulated GPUs, and both mount the same host directory at `/nexus-shared`.
- **Control plane settings:** kube-controller-manager and kube-scheduler run with `--leader-elect=false`. With one control-plane node there is nobody to elect, and losing the lease under load restarted both of them again and again on 14 Dec 2026.
- **Observability:** `make obs-up` starts Prometheus and Grafana as two containers *next to* the cluster, on kind's Docker network. They scrape the manager through a NodePort. This avoids loading two large images into a node and lets them be stopped to free memory (7.7 GB in total).

## What is real and what is simulated

| Real | Simulated |
| --- | --- |
| Kubernetes API, controllers, kube-scheduler, kubelet, Pods, Jobs | GPUs inside kind: an extended-resource counter with no device |
| Node loss: a frozen node container, observed by the real node lifecycle controller | Shared storage: one host directory mounted into both workers |
| PyTorch training on CPU, checkpoint and resume | Multi-node clusters larger than two workers: the simulator |
| | CPU and memory capacity in kind: every node sees the whole host |
