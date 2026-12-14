# NexusCompute

> **Personal project, not affiliated with Preferred Networks / Preferred Networks とは関係ありません。**
> Multi-node results will come from a simulator and are labelled as simulated. The only real GPU is one RTX 3050 Laptop GPU; inside kind, GPUs are simulated extended resources.

**Status: work in progress (M4, 14 Dec 2026).** The feature list comes at the end of the build (18 Dec); a feature is listed only when a test or a recorded run proves it. So far, checked by unit tests, envtest and the kind e2e tests (`make e2e`):
- the `AIJob` CRD, the controller, the admission loop and `nexusctl` (English and Japanese);
- three real workloads in kind: CPU training with per-epoch checkpoints, a Japanese batch classifier, and a Japanese classification API;
- one PostgreSQL record per attempt, with commit SHA, config hash and image digest.

Node-loss recovery and fault tests come in M5.

A small multi-tenant platform for AI jobs on Kubernetes, written in Go: an `AIJob` custom resource, tenant quotas, scheduling policies shared between a simulator and the controller, recovery from node loss through checkpoints, and a CLI in English and Japanese.

## Quick start (work in progress)

Requires Docker Desktop, kind v0.33.0 and kubectl (v1.36 to v1.38; the cluster runs Kubernetes 1.37.0). Go is downloaded to 1.26 automatically (`toolchain` in `go.mod`).

```sh
make dev-up    # kind: 1 control-plane + 2 workers, simulated GPUs (4 + 2), tenant Namespaces
make doctor    # preflight checks; every failure prints a fix
make test      # unit tests, no cluster needed
make test-envtest  # controller tests against a real kube-apiserver + etcd (downloads binaries once)
make bench-sim # simulated experiments A, B, D (10 seeds each, ~2 min)
make deploy    # manager image + PostgreSQL into kind; CRDs, RBAC, records secret, TenantQueues
make data      # one-off: download CIFAR-10 (163 MB) and cut the fixed 5,000-image subset
make workload-images  # build the training (1.08 GB, CPU PyTorch) and classifier images, load them into the workers
make e2e       # kind end-to-end tests: training + record, Japanese logs byte for byte, serving
```

`make workload-images` copies about 1.2 GB into each worker. On the 8 GB development laptop that took about 25 minutes and briefly overloaded kind's control plane (see "Known limits").

Quota demo (tenant `research-a` has 2 simulated GPUs; each job asks for 2):

```sh
go build -o bin/ ./cmd/nexusctl
bin/nexusctl submit -f deploy/samples/demo-quota.yaml
bin/nexusctl get -n tenant-research-a              # sleep-a Running, sleep-b Queued (InsufficientQuota)
bin/nexusctl explain sleep-b -n tenant-research-a --lang ja
bin/nexusctl logs sleep-a -n tenant-research-a     # Japanese output, byte for byte
kubectl delete aijob --all -n tenant-research-a    # clean up
```

Training and records demo (one attempt, 5 epochs on CPU; about 35 s of training once the Pod starts):

```sh
bin/nexusctl submit -f deploy/samples/training.yaml   # records the current git commit in spec.experiment
bin/nexusctl get -n tenant-research-a
bin/nexusctl logs train-cnn -n tenant-research-a      # "epoch k/5 train_loss=... test_accuracy=..."
kubectl -n nexus-system exec deploy/nexus-postgres -- psql -U nexus -d nexus \
  -c "SELECT name, attempt, result, node, last_epoch, commit_sha, config_hash, image_digest, metrics FROM attempt_records"
bin/nexusctl rerun train-cnn -n tenant-research-a     # same spec, new name (train-cnn-r2)
```

Japanese workloads: `deploy/samples/batch-ja.yaml` (batch, logs one Japanese line per item) and `deploy/samples/serving-ja.yaml` (an `OnlineInference` AIJob: a Deployment and Service `<name>-serve` on port 8000, `POST /classify`).

## What the workloads are, and are not

- **Training** is a 2-layer CNN on a fixed 5,000-image subset of CIFAR-10 (500 per class, seed 20261214), on CPU. Its accuracy (0.37 after 5 epochs, two runs on 14 Dec 2026) says nothing about model quality and is **not comparable** with published CIFAR-10 results. It exists to produce real checkpoints, a termination message and a record.
- **The Japanese classifier** is a character-bigram Naive Bayes model, trained on 48 sentences and evaluated on 20, **written for this project** and not yet reviewed by a native speaker (accuracy 0.95, 19 of 20). It exists to carry Japanese text through logs, records and an API.
- **Shared checkpoint storage is simulated**: one host directory mounted into both kind workers ([ADR-0011](docs/adr/0011-workload-choices.md)).
- **The commit SHA** in a record is `git rev-parse HEAD` at submit time. Uncommitted changes in the working tree are not detected.

## Known limits

- **kind's control plane is fragile on this laptop.** Three Kubernetes control planes in one 4.8 GiB Docker VM, plus heavy image loads, pushed the load average past 100. kube-controller-manager and kube-scheduler then lost leader election and restarted repeatedly, and Pods were created minutes late. NexusCompute now waits for a missing Pod instead of treating it as a placement failure.
- **The first kind e2e run found a duplicate-attempt bug** that envtest could not see: the controller recreated a deleted child from a stale cache. It is fixed and covered by tests ([FAILURE_MODEL §4](docs/FAILURE_MODEL.md), "Stale views").

## Project layout (so far)

```text
api/v1alpha1               AIJob and TenantQueue types; CRDs generated into deploy/crds (make manifests)
internal/admission         admission loop: cluster objects -> policy snapshot -> status.admission
internal/controller        AIJob reconciler: one child Job per attempt, retries, node loss (envtest)
internal/i18n, explain     en/ja message catalogs and the explain report (golden files for every reason)
internal/fault             opt-in crash points for failure tests
cmd/manager, deploy/manager  the control-plane binary, its RBAC (generated) and Deployment
internal/scheduler/model   pure-Go cluster model shared by the simulator and the controller
internal/scheduler/policy  5 admission policies (orderer + placer); no Kubernetes imports, enforced by a test
simulator, cmd/simulate     discrete-event simulator and experiments A/B/D (simulated)
bench/results              committed CSVs and meta.json from `make bench-sim`
internal/reasons           reason codes stored in status, rendered in en/ja by nexusctl
internal/doctor            nexusctl doctor checks
internal/records           attempt records: Store interface, PostgreSQL and in-memory implementations
workloads/training         CPU training with atomic, attempt-fenced checkpoints (pytest)
workloads/ja-classifier    Japanese batch classifier and FastAPI service (pytest)
deploy/postgres, deploy/samples  PostgreSQL for records; sample AIJobs and TenantQueues
tests/e2e                  kind end-to-end tests (build tag e2e)
cmd/nexusctl               CLI
deploy/kind, hack/         kind cluster, simulated GPUs, simulated shared storage
ARCHITECTURE.md            components, data flow, who writes which status field
docs/                      PRD, SCHEDULER_DESIGN, FAILURE_MODEL, BENCHMARK_PLAN, adr/, spikes/, ja/glossary.md
```
