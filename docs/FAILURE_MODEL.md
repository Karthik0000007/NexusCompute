# Failure model

Status: implemented; updated 15 Dec 2026 with the results of Experiment C (§8). The design timings come from the node-loss spike ([docs/spikes/2026-12-13-kind-node-loss.md](spikes/2026-12-13-kind-node-loss.md); one run, kind v0.33.0, Kubernetes v1.37.0, i5-12500H laptop).

## 1. Principles

1. **The platform owns retries.** Child Jobs use `backoffLimit: 0` and `restartPolicy: Never`. Retry decisions live in one place, the AIJob reconciler, so retries are never counted twice by the Job controller and by us.
2. **Level-triggered, idempotent reconcile.** Status is rebuilt from observed children on every reconcile. The only external side effect is `Create` with a deterministic name, and the API server's name uniqueness acts as the lock.
3. **Durable state lives in the API server**, not in controller memory: the attempt number, `nextRetryAt`, the admission and per-attempt results.
4. **Fencing by attempt number.** An old attempt may keep running after it has been replaced (this was observed). Anything an attempt writes is scoped to that attempt.

## 2. Attempts and naming

- The child for attempt *n* (starting at 1) is `<aijob>-a<n>`; serving uses `<aijob>-serve`. CEL limits AIJob names to 50 characters, so `-a10` still fits the 63-character limit.
- Children carry the labels `compute.karthik0000007.github.io/aijob=<name>` and `…/attempt=<n>`, plus a controller owner reference (`controller: true`, `blockOwnerDeletion: true`). Deleting the AIJob deletes its children through garbage collection; the core has no finalizers.
- **The current attempt is derived, not trusted:** `attempt = max(status.attempt, highest attempt label among the children)`. A crash between creating `a2` and recording "attempt 2" therefore cannot lead to `a3`.

## 3. Failure scenarios

| # | Failure | Detection | Response | Reason code |
| --- | --- | --- | --- | --- |
| F1 | Workload container exits non-zero | Child Job `FailureTarget=True` or `Failed=True`; the Pod's terminated exit code | Retry with backoff | `PodFailed` |
| F2 | Worker node lost | Child Job `FailureTarget=True`, and the Pod has `DisruptionTarget=True` with reason `DeletionByTaintManager`. Fallback: node `Ready≠True` for more than 30 s while the attempt's Pod is bound there | Retry with backoff on another node (`ExcludeNodes=[lost node]`); training resumes from its checkpoint | `NodeLost` |
| F3 | Controller crashes or restarts at any point | None needed: every reconcile starts from observed state | Rebuild from status and children (§4) | none |
| F4 | Attempt exceeds `activeDeadlineSeconds` | Child Job `Failed`, reason `DeadlineExceeded` | **No retry** (a timeout usually repeats); job `Failed` | `DeadlineExceeded` |
| F5 | Pod stays Pending on the pinned node for 60 s | The attempt's Pod exists and is still unscheduled 60 s after its creation. A child Job with no Pod yet is not a rejection (the Job controller has not acted) and has no timeout | Delete the child, retry; the next admission sees fresh node state | `PlacementRejected` |
| F6 | User cancels | `spec.cancel=true` | Delete the active child (background propagation); job `Cancelled`; no retry | `Cancelled` |
| F7 | Last allowed attempt fails | `attempt > maxRetries` after F1, F2 or F5 | Job `Exhausted`; no more children | `RetriesExhausted` |
| F8 | PostgreSQL unavailable | Upsert error | Condition `RecordsSynced=False`, requeue; **the job lifecycle continues** | none |
| F9 | Serving Pod crashes | Deployment controller | Kubernetes restarts or replaces it. Serving has no attempts; its status mirrors Deployment availability | none |

F8 has been seen in kind, unplanned, on 14 Dec 2026: after a redeploy under heavy load, the new PostgreSQL Service refused connections for about 4½ minutes after the database was ready (07:43:59 to 07:48:19 UTC), most likely because kube-proxy had not yet replaced its "no endpoints" rule. The manager logged `records store unavailable; will retry` for two existing AIJobs every 15 s, and both showed `RecordsSynced=True` with their rows written once the Service answered. Nothing else waited on the database. envtest covers the same path (`TestRecordsStoreDownDoesNotBlockTheJob`).

Backoff after a failure of attempt *n*: `nextRetryAt = failureTime + min(10 s × 2^(n−1), 5 min)`, stored in status. When `nextRetryAt` has passed, the reconciler sets `attempt = n+1`, and the job re-enters admission with its original submit time (`metadata.creationTimestamp`), so it keeps its place in FIFO order.

## 4. Controller restart: why there are no duplicates

Each reconcile does the following:

1. Get the AIJob. If it is NotFound, stop.
2. List the children by label, and derive the attempt (§2). Delete any child that is still active but belongs to an attempt that has ended (an earlier attempt, or the current one once its end is recorded): see "Stale views" below.
3. If the job is finished, stop. If `spec.cancel` is set, run F6.
4. If there is no `Admitted` admission for this attempt, set phase `Queued`, signal the admission loop, and stop.
5. If the child `<aijob>-a<n>` does not exist, first re-read the AIJob through the uncached API reader. If its `resourceVersion` differs from the one this reconcile started from, the view is stale: write nothing and look again in 200 ms. Otherwise `Create` the child. An `AlreadyExists` error counts as success.
6. Derive phase and attempt results from the child (and its Pod), then write status as a merge patch with an optimistic lock (`resourceVersion`). On a conflict the reconcile is requeued and recomputed from fresh data; the patch never contains `status.admission`.
7. Upsert the attempt record (F8 if it fails).

A crash between steps 5 and 6 leaves a child that the next reconcile finds and adopts in step 2. A crash during step 6 leaves stale status that the next reconcile rewrites. Backoff timers and admissions survive because they are in status.

**Stale views (found in kind, 14 Dec 2026).** The reconciler reads AIJobs from the manager's informer cache, which can lag behind its own last status write. Deterministic names stop two children of one attempt from existing *at the same time*, but not one being created again after it was deleted. The first kind e2e run hit exactly that:
1. Attempt 1 was `PlacementRejected` (see below), so the reconciler deleted `-a1` and wrote "attempt 1 failed".
2. The next reconcile still saw the AIJob from before that write: attempt 1 admitted, nothing recorded, no child. It created `-a1` again. Its status write was then rejected by the optimistic lock, but too late: the create had already happened.
3. Status moved on to attempt 2, and nothing looked at the new `-a1` again.

This happened for attempts 1 and 3. When kube-controller-manager came back, three attempts trained at the same time, using 3 simulated GPUs in a tenant with a quota of 2. Attempt fencing kept their checkpoints apart, which is the only reason the result was still correct.

Two changes fix it:
- **Prevention:** the freshness check in step 5 runs right before the only external side effect.
- **Repair:** reaping in step 2 deletes any active child of an ended attempt, whatever created it, including after the job has finished. Children that are finished or already ending (`FailureTarget`, `SuccessCriteriaMet`) are kept for their logs.

The cause of the false rejections was that kube-controller-manager was crash-looping under load, so the child Jobs had no Pods. F5 now starts the placement timer only once a Pod exists. envtest never saw any of this because its client reads straight from the API server. `stale_test.go` now wraps that client so it serves an older copy of the AIJob, and reproduces the bug: the three stale-view tests failed before the fix.

The core runs **one manager replica** (a Deployment with `strategy: Recreate`, pinned to the control-plane node), so two managers never act at once. Leader election for two replicas is out of scope.

**Proof:**
- envtest: a fault hook returns right after `Create` and before the status write; a new reconciler then runs, and the test asserts exactly one Job and correct status.
- envtest, stale views: `TestStaleViewDoesNotRecreateDeletedChild`, `TestOrphanedEndedAttemptIsReaped`, `TestOrphanIsReapedAfterSuccess` and `TestNoPodYetIsNotPlacementRejected`.
- kind: `TestTrainingSucceedsAndIsRecorded` fails if a child of any attempt other than the succeeded one ran or is still running.
- kind: with `NEXUS_FAULT=crash-after-child-create`, the manager exits right after the first create for an annotated AIJob. `TestFailureControllerRestart` asserts that the process really crashed once, that the job finished in attempt 1, and that there is exactly one child Job (§8).

## 5. Node loss: measured behaviour and thresholds

Measured in kind on 13 Dec 2026 (one run, `docker pause` of a worker; times after the pause):

| t (s) | Event |
| --- | --- |
| ~50 | Node `Ready=Unknown`; `unreachable` NoSchedule and NoExecute taints (default `node-monitor-grace-period`) |
| ~80 | 50 s + `tolerationSeconds: 30`: Pod `DisruptionTarget=True (DeletionByTaintManager)`; child Job `FailureTarget=True` |
| until the node returns | Pod stuck `Terminating`; the Job's `Failed=True` does not arrive |
| after unpause, ~35 s | **The deleted Pod kept running and wrote 7 more heartbeat lines** before the kubelet killed it |

What follows from these numbers:

- **Detect node loss at about 80 s.** Child Pods tolerate `unreachable` and `not-ready` for 30 s. Treat `FailureTarget` as the end of an attempt; waiting for `Failed` could take forever while the node stays down. A 10 s toleration would give about 60 s but would turn short network blips into retries; 30 s is the chosen trade-off.
- **"At most one running attempt" is not guaranteed.** During and after recovery, an old attempt can overlap with a new one for tens of seconds. Correctness therefore relies on fencing (§6), not on exclusivity.

## 6. Checkpoints and fencing

- **Location:** a per-tenant PVC `nexus-checkpoints`, mounted at `/ckpt` with `subPath: <aijob>-<first 8 characters of its UID>` (the UID keeps a re-created AIJob with the same name from resuming an old run), and passed to the workload as `NEXUS_CHECKPOINT_DIR=/ckpt`. It is backed by a host directory mounted into both workers: **simulated shared storage** (spike: readable across workers).
- **Layout:** `/ckpt/attempt-<n>/epoch-<k>.pt`. Each write goes to a temporary file, is `fsync`ed, then `rename`d, so a checkpoint is either complete or absent.
- **Resume:** the workload receives `NEXUS_ATTEMPT=n`. It scans the directories `attempt-<m>` for `m < n`, from the highest down, and loads the highest epoch that deserializes and whose stored epoch matches its filename. A corrupt file is skipped and the next older one is tried.
- **Fencing:** a late write by an old attempt lands in its own `attempt-<m>` directory. The current attempt never reads directories of attempts at or above its own number, and never writes into an older attempt's directory.
- **Reporting:** on exit the workload writes `{"resumedFromEpoch": k|null, "lastEpoch": e}` to `/dev/termination-log`. The reconciler copies it into `status.attempts[]`. A lost node writes no termination message, and the next attempt reports where it resumed.
- **Work lost** after node loss is at most one epoch plus the detection time (about 80 s) plus backoff (10 s for the first retry).

## 7. Guarantees and non-guarantees

| Guaranteed (and tested) | Not guaranteed |
| --- | --- |
| At most one child Job per (AIJob, attempt) at a time; a child is created only from an up-to-date view, and an active child of an ended attempt is deleted on the next reconcile | Only one running attempt at a time (§5) |
| At most `maxRetries + 1` attempts | Exactly-once side effects. Batch workloads must write outputs per attempt and be idempotent |
| A retry never reuses the node that was lost (`ExcludeNodes`) | Survival of a control-plane failure (single control-plane node) |
| Status and backoff survive a controller restart | Durable checkpoints beyond the host disk (simulated shared storage) |
| A record outage never blocks the job lifecycle | Records written during an outage that lasts longer than the job (they are retried while the AIJob exists) |

## 8. Measured: Experiment C

`make e2e-failures RUNS=3`, 15 Dec 2026, in kind with simulated GPUs. All 12 runs passed. The raw rows are in `bench/results/C`.

| Scenario | Injected how | Recovery (s): median, min–max | Saved epochs lost | Duplicate Jobs |
| --- | --- | --- | --- | --- |
| F1 Pod crash | The training process exits with code 3 after epoch 2 | 10, 10–10 (the backoff delay) | 0 | 0 |
| F2 node loss | `docker pause` of the worker after epoch 3 | 85.5, 85.1–92.8 | 0 | 0 |
| F3 controller crash | The manager exits between creating the child Job and recording it | 1, 1–3 | – | 0 |
| F4 time limit | `activeDeadlineSeconds: 15` on a 300 s job | not retried, as designed | – | 0 |

What the runs added to the design:

- **Late writes happened every time.** After the node came back, the old Pod wrote one or two more checkpoints while attempt 2 was training. Fencing (§6) kept them apart.
- **Resuming from a late checkpoint is safe.** In a trial run the node came back before attempt 2 had looked for checkpoints. The old Pod had just completed epoch 4, so attempt 2 resumed from epoch 4 instead of 3. That is correct: the file was complete, and it belonged to a lower attempt. The test now waits until attempt 2 has chosen its checkpoint, so that it always exercises fencing.
- **Adoption forgot a condition.** After a crash between create and status write, the restarted manager adopted the child but never set the `Admitted` condition. Nothing depended on it, so the job still finished; the missing recovery time in the first results showed it. `TestCrashAfterChildCreateLeavesOneJob` now checks it.
- **Times have a resolution.** F1 and F3 are read from Kubernetes timestamps, which have a resolution of 1 s. F2 is polled every 3 s from the host.
