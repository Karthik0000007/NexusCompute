# Scheduler design

Status: implemented; updated 15 Dec 2026. Code: `internal/scheduler/model`, `internal/scheduler/policy` (pure Go) and `internal/admission` (the Kubernetes adapter).

## 1. Two decisions, one package

Scheduling here means two separate decisions:

1. **Admission and order:** which pending job may start now, given tenant quotas and fairness.
2. **Placement:** on which node it runs.

Kubernetes normally makes only the second decision (kube-scheduler), one Pod at a time. NexusCompute makes both in an **admission loop**, using a pure-Go policy package. It then pins the chosen node into the child Pod with a *required* node affinity. kube-scheduler still binds the Pod and still enforces every hard constraint: if it disagrees, the Pod stays Pending and the attempt ends as `PlacementRejected` (see FAILURE_MODEL).

The simulator calls the same `policy.Admit`. That is the point of the design: a policy that wins in simulation is the code that admits jobs in kind (ADR-0005).

## 2. Resource model

| Dimension | Unit | Source in the cluster |
| --- | --- | --- |
| `cpu` | millicores | `node.status.allocatable.cpu` |
| `memory` | bytes | `node.status.allocatable.memory` |
| `sim.karthik0000007.github.io/gpu` | devices | patched onto worker status by `hack/fake-gpus.sh` (4 on `nexus-worker`, 2 on `nexus-worker2`) |

`Node.Allocated` is the sum of the requests of every non-terminated Pod bound to that node, in all Namespaces, plus reservations for jobs already admitted but whose Pod is not yet bound. This matches kube-scheduler's own accounting, so pinning is rarely rejected.

`Tenant.Used` is the sum of the requests of the tenant's admitted, unfinished AIJobs. A resource missing from `Quota` is unlimited.

**Caveat (kind):** every kind node reports the whole host's CPU and memory. CPU and memory accounting in kind is therefore not realistic; simulated GPUs are the scarce resource that the kind experiments exercise. The README states this.

## 3. Hard constraints (`policy.Feasible`)

A node is feasible for job *j* only if all of these hold:

1. `node.Ready`.
2. The node is not in `j.ExcludeNodes` (for example, the node lost on the previous attempt).
3. If `j.Accelerator != ""`, then `node.Allocatable[j.Accelerator] > 0`.
4. For every resource *r* in `j.Requests`: `node.Free(r) >= j.Requests[r]`.

The Placer only ever sees feasible nodes. No score can make an infeasible node eligible.

The tenant quota is checked before nodes: for every *r* with a quota, `Used[r] + Requests[r] <= Quota[r]`.

When something fails, the reason is chosen deterministically:

| Condition (checked in this order) | Reason | Details |
| --- | --- | --- |
| No node in the cluster advertises `j.Accelerator` | `AcceleratorUnknown` | `Resource` |
| Quota short on a resource; resources checked in the order accelerator, cpu, memory | `InsufficientQuota` | `Resource`, `Requested`, `Available = Quota − Used` |
| No feasible node; reports the resource with the largest shortfall on the best node | `NoFittingNode` | `Resource`, `Requested`, `Available = max free on any Ready, non-excluded node` |

## 4. The admission cycle (`policy.Admit`)

```text
ordered := Orderer.Order(snapshot)
work    := a copy of the snapshot (Allocated and Used change as jobs are admitted)
blocked := false
for pos, job in ordered (pos counts from 1):
    if blocked:                       -> WaitingBehindHead (pos)
    elif quota fails:                 -> InsufficientQuota (pos)     # never blocks other tenants
    elif no feasible node:            -> NoFittingNode (pos)
         if Strict and job fits some node when that node is empty: blocked = true
    else:
         node := Placer.Place(work, job, feasible)
         -> Admitted on node; add job.Requests to work.Allocated[node] and work.Used[tenant]
```

- **One cycle can admit many jobs.** Each admission is seen by later jobs in the same cycle through `work`.
- **Strict** (FIFO-based presets) blocks only on capacity. A job that could never fit (larger than any empty node) and a tenant over its quota do not block everyone else; blocking on those would be a bug, not a policy.
- **The result is deterministic:** the same snapshot always produces the same decisions. Ties are broken by `SubmittedAt`, then `JobID`, and nodes by `Name`.
- **No wall-clock time:** `Snapshot.Now` is the only clock the code reads.

## 5. Orderers

| Orderer | Order |
| --- | --- |
| **FIFO** | `SubmittedAt` ascending. A retried job keeps its original `SubmittedAt`, so it does not lose its place. |
| **PriorityAging** | Effective priority descending: `base(class) + Priority + min(100, waitMinutes × 1)`, where base is 100 for `standard` and 0 for `best-effort`. A best-effort job therefore catches up with a fresh standard job of the same `Priority` after 100 min of waiting. This one number is the anti-starvation rule. |
| **DRF** (Dominant Resource Fairness, Ghodsi et al., NSDI 2011) | Progressive filling. Repeatedly pick the tenant with the smallest weighted dominant share `max_r(Used[r] / ClusterTotal[r]) / Weight`, take its earliest pending job, and add that job's requests to the tenant's usage *for ordering purposes only*. Repeat until every pending job is placed in the order. Ties go to the lower tenant ID. |

## 6. Placers

| Placer | Choice among feasible nodes |
| --- | --- |
| **FirstFit** | The first node by name. The baseline. |
| **BestFit** | The node with the smallest normalized leftover: `Σ_r (Free_r − Req_r) / Allocatable_r` over the requested resources (packs tightly). |
| **GPUCountMatch** | For an accelerator job: first, nodes whose free device count **equals** the request; then the node with the smallest free count that is at least the request; ties broken by BestFit. For a job with no accelerator: prefer nodes that have no accelerator at all, then BestFit. |

GPUCountMatch reproduces a published idea. PFN's scheduler places "non-distributed training Pods … on nodes where the requested number of GPUs matches the available GPU count … to prevent GPU fragmentation" ([PFN tech blog, Soichiro Ueda, 8 Dec 2025](https://preferred.jp/en/blog/tech/kubernetes_scheduler_benchmark/), read 14 Dec 2026). That blog's placer runs inside kube-scheduler; here it runs in the admission loop. The rule for jobs without an accelerator (keep GPU nodes free) is this project's own addition and is benchmarked separately.

## 7. Presets

| Preset | Orderer | Placer | Strict |
| --- | --- | --- | --- |
| `fifo` | FIFO | FirstFit | yes |
| `priority-aging` | PriorityAging | FirstFit | no |
| `drf` | DRF | FirstFit | no |
| `best-fit` | FIFO | BestFit | yes |
| `gpu-match` | FIFO | GPUCountMatch | yes |

`best-fit` and `gpu-match` share FIFO-strict ordering with `fifo`, so Experiment D compares placement alone. `Lookup` also accepts `<orderer>/<placer>` composites, such as `drf/gpu-match`, for combinations. The deployed default is `drf`, chosen from the simulated experiments ([ADR-0010](adr/0010-default-policy.md)).

## 8. In the controller

- **When it runs:** the admission loop is a manager `Runnable`. It runs a cycle when the reconciler signals it (a job was created, finished or failed) and every 10 s.
- **How it builds the snapshot:** it reads AIJobs, TenantQueues, Nodes and Pods through the **uncached API reader**, so a cycle never sees an old copy of its own previous writes. That is what prevents double admission.
- **Which jobs are pending:** an AIJob is pending when its phase is `Queued`, it is not cancelled or being deleted, and it has no `Admitted` admission for its current attempt. Only the reconciler sets `Queued` (on first sight, and when a backoff delay has passed), so backoff needs no check here.
- **Accounting** (implemented in `admission.Build`, unit-tested without a cluster):
  - A job holds its requests from admission until it finishes or fails; its tenant's `Used` includes them.
  - A node's `Allocated` is the requests of every non-terminated Pod bound to it (any Pod, not only ours, as kube-scheduler counts them), plus a reservation for each admitted job whose Pod is not bound yet.
  - A node is eligible only if it is `Ready`, not cordoned, and has no `NoSchedule`/`NoExecute` taint (child Pods tolerate none permanently). This keeps the control-plane node out.
  - A Namespace with no `TenantQueue` gets a quota of zero, so its jobs wait with `InsufficientQuota` instead of running unaccounted.
  - A retry after `NodeLost` or `PlacementRejected` excludes the previous attempt's node.
- **Pinning:** the child Pod gets a required node affinity on `metadata.name` (`matchFields`), which is exact; node labels could be edited.
- **What it writes:** it writes only `status.admission`, using a merge patch with optimistic locking (`resourceVersion`). On conflict it drops that decision and the next cycle recomputes it. The reconciler writes every other status field (ADR-0003).
- **Logging:** each changed decision is logged as one JSON line, `{kind: "admission", seq, t, job, attempt, admitted, node, reason, position, policy, read_ms}`. `t` is taken just before the cycle reads the cluster, and `read_ms` is how long reading the AIJobs took. The reconciler adds a line when a job enters the queue (`queued`) and when it gives its resources back (`released`). The cross-check replays these lines (BENCHMARK_PLAN, Experiment G).

## 9. Prior art

- [Kueue](https://kueue.sigs.k8s.io/): queueing, quota and admission as a layer above kube-scheduler. This design follows its split between admission and placement. ADR-0004 explains why Kueue itself is not used.
- [PFN scheduler blog](https://preferred.jp/en/blog/tech/kubernetes_scheduler_benchmark/) (8 Dec 2025): GPU-count match, gang scheduling ([pfnet/scheduler-plugins](https://github.com/pfnet/scheduler-plugins)), `kube-throttler`, and `scheduler_perf` benchmarks run before each release. Gang scheduling and `scheduler_perf` are out of scope for 18 Dec.
- Ghodsi et al., "Dominant Resource Fairness", NSDI 2011. Jain, Chiu and Hawe, 1984, for the fairness index used in BENCHMARK_PLAN.
