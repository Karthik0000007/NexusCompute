# Spike: node loss in kind (13 Dec 2026)

**Question:** what does Kubernetes do when a kind worker disappears, and is the shared checkpoint directory readable from the other worker? The answers set the thresholds in `docs/FAILURE_MODEL.md`.

**Setup:**
- kind v0.33.0, Kubernetes v1.37.0 (node image pinned by digest), 1 control-plane and 2 workers.
- Docker Desktop 29.2.0 on WSL2 (kernel 5.15.167.4, cgroup v1, 4.8 GiB for containers).
- Intel Core i5-12500H, 7.7 GB RAM, Windows 11.

**Command:** `sh hack/spike-node-loss.sh nexus`, run once. The raw output is in [2026-12-13-kind-node-loss.raw.log](2026-12-13-kind-node-loss.raw.log).

The workload is a Job with `backoffLimit: 0` and `restartPolicy: Never`, pinned to `nexus-worker`. It requests 1 simulated GPU and tolerates `unreachable`/`not-ready` for **30 s**. Every 5 s it appends a line to `/ckpt/spike/beat.log` on the shared volume. The node is lost with `docker pause nexus-worker`, which freezes the kubelet and the container together.

## Timeline (seconds after `docker pause`)

| t | What happened |
| --- | --- |
| 0 | worker paused |
| ~50 | Node `Ready=Unknown`; taints `node.kubernetes.io/unreachable` NoSchedule and NoExecute added (the default `node-monitor-grace-period` is 50 s) |
| ~80 | 50 s + 30 s `tolerationSeconds`: the Pod gets `DisruptionTarget=True` (reason `DeletionByTaintManager`) and a `deletionTimestamp`. The Job immediately shows `failed=1`, `terminating=1` and condition **`FailureTarget=True (BackoffLimitExceeded)`** |
| 80–190 | The Pod stays `Terminating` with phase still `Running`, because the frozen kubelet cannot confirm the kill. The Job does **not** set `Failed=True` while the Pod is terminating |
| 174–190 | A Pod pinned to `nexus-worker2` reads `beat.log` from the shared volume and sees the lines written on `nexus-worker`. **Shared storage works across workers.** |
| 190 | worker unpaused |
| ~203–209 | Node `Ready=True`, taints removed |
| 190–~225 | **The old, already deleted Pod keeps running and writes 7 more heartbeat lines** before the kubelet syncs and kills it |
| ~226 | Pod gone; Job `Failed=True (BackoffLimitExceeded)` |

Memory after the run: control-plane 828 MiB, worker 200 MiB, worker2 206 MiB.

## What this changes in the design

1. **Detect attempt failure from the child Job's `FailureTarget` condition, not only from `Failed`.** `Failed` arrives only when the Pod is really gone, which never happens while a node stays down (here, not until after the unpause). `FailureTarget` arrived at about 80 s. The controller treats `FailureTarget=True` or `Failed=True` as the end of an attempt.
2. **Classify `NodeLost` from the Pod's `DisruptionTarget` condition with reason `DeletionByTaintManager`.** This is simpler and more reliable than having the controller time node readiness itself. The plan's "node NotReady > 30 s" rule is kept only as a fallback.
3. **Expected detection time is node-monitor grace plus `tolerationSeconds`.** In kind that is 50 s + 30 s ≈ 80 s. Lowering the toleration to 10 s would give about 60 s; this is a trade-off against false positives from short network blips, and it is recorded in FAILURE_MODEL.
4. **Late writes after recovery are real, not theoretical.** The deleted Pod kept writing to the shared volume for about 35 s after its node came back. A new attempt on another worker would have been running at the same time. Checkpoints therefore go to `attempt-<n>/` directories, and resume ignores directories from attempts at or above the current one. The attempt number acts as a fencing token.
5. **The shared hostPath volume works for resume on the other worker** (labelled "simulated shared storage").

## Environment finding (not node loss)

The first two `make dev-up` runs failed with kubeadm `wait-control-plane` timeouts. The cause was not memory: Docker Desktop's WSL2 kernel here uses **cgroup v1**, and kubelet 1.37 refuses cgroup v1 by default (`failCgroupV1: true`), so the kubelet exited in a loop and the API server never started. `deploy/kind/cluster.yaml.tmpl` now sets `failCgroupV1: false`, and `nexusctl doctor` reports the cgroup version.
