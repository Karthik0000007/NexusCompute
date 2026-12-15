# NexusCompute: product requirements

Status: written 14 Dec 2026, updated 15 Dec 2026. Build window: 13–18 Dec 2026. A requirement becomes a feature in the README only when a test or a recorded run proves it.

## Problem

A research group shares one Kubernetes cluster for training, batch inference and model serving. Without a layer between people and the cluster, three things go wrong:

1. One team takes most of the GPUs and the other teams wait.
2. Small jobs wait behind large ones (head-of-line blocking), and free GPUs end up scattered across nodes, so none of them can be used (fragmentation).
3. When a node fails, training restarts from the beginning and nobody can say why a job is waiting or what happened to it.

NexusCompute is a small platform that deals with these problems and measures how well each policy deals with them. It is a portfolio project: it shows the problems at small scale on one laptop and does not claim production readiness.

## Users

| User | Needs |
| --- | --- |
| Researcher (submits jobs) | Submit a job in YAML, see why it is waiting, get logs, cancel it, trust that it resumes after a node failure. Reads English or Japanese. |
| Platform operator | Give each team a quota, choose a scheduling policy using numbers, and see queueing, retries and recoveries on a dashboard. |
| Reviewer (reads the repository) | Reproduce every number in the README with one command, and tell what is real and what is simulated. |

## Goals

- **G1.** Submit, observe and control training, batch-inference and serving jobs through an `AIJob` custom resource and `nexusctl`.
- **G2.** Admit jobs by tenant quota and a selectable policy. The same policy code runs in a simulator and in the controller.
- **G3.** Recover from Pod crashes, controller restarts and worker loss, resuming training from the last checkpoint with no duplicate child Jobs.
- **G4.** Explain every waiting or failed state in English and Japanese, built from structured status rather than parsed text.
- **G5.** Measure policies on traces, and report every number with its date, command, number of runs and hardware.

## Non-goals

- Production multi-tenant isolation: RBAC per tenant, NetworkPolicy and admission webhooks. These are stated limitations.
- Real multi-node GPU scheduling. Inside kind, GPUs are an extended resource with no device behind it, and multi-node results come from the simulator.
- Distributed training and gang scheduling, network-topology-aware placement, RDMA, and any non-NVIDIA accelerator. There are no MN-Core claims of any kind.
- Replacing Kueue or kube-scheduler. See ADR-0004.

## Functional requirements

| ID | Requirement | Proof |
| --- | --- | --- |
| FR-1 | The `AIJob` CRD (group `compute.karthik0000007.github.io`, v1alpha1) is validated by CEL and OpenAPI rules. Invalid specs are rejected by the API server. | envtest |
| FR-2 | The tenant is the Namespace `tenant-<name>`. A cluster-scoped `TenantQueue` holds the quota (CPU, memory, simulated GPU) and a weight. | envtest |
| FR-3 | An admission loop orders pending jobs, checks hard constraints and quota, and picks a node with the configured policy: `fifo`, `priority-aging`, `drf`, `best-fit` or `gpu-match`. | unit + e2e |
| FR-4 | The controller creates exactly one child (a Job, or a Deployment and Service for serving) per attempt, pinned to the chosen node with required node affinity. | envtest + e2e |
| FR-5 | Retries are bounded (`maxRetries`, 0–10), with exponential backoff from 10 s to 5 min. The retry time is stored in status. | envtest |
| FR-6 | A training job that loses its node resumes on another node from its last checkpoint. | e2e (kind) |
| FR-7 | `nexusctl submit / get / describe / logs / cancel / explain / rerun / doctor`, with `--lang en|ja`. | unit (golden) + e2e |
| FR-8 | Each attempt is recorded in PostgreSQL: tenant ID, self-declared user ID, commit SHA, config hash, image digest, metrics and checkpoint path. | e2e |
| FR-9 | Prometheus metrics with no job or user IDs in labels, and Grafana dashboards in English and Japanese generated from one source. | unit + screenshot |
| FR-10 | A simulator replays traces through the same policy package and writes CSVs with metadata. | unit + bench |

## Non-functional requirements

| ID | Requirement |
| --- | --- |
| NFR-1 | Runs on one laptop: 7.7 GB RAM, kind with 1 control-plane and 2 workers, observability started only when needed. |
| NFR-2 | `go test ./...` needs no cluster. Cluster tests carry the `e2e` build tag. |
| NFR-3 | Honesty: simulated results are labelled; no target values appear in results tables; anything unproven is listed under "Not yet done". |
| NFR-4 | Personal data (APPI): records hold only tenant ID, user ID and commit SHA as identifiers. There are no names, no emails and no git author fields. |
| NFR-5 | Times are stored in UTC and shown in Asia/Tokyo in Japanese mode (or when `TZ` is set). Text is UTF-8 end to end. |
| NFR-6 | Japanese mode never falls back to English silently. A missing translation fails a test. |
| NFR-7 | Not affiliated with Preferred Networks. No PFN resource names, domains or logos in code or images. Ideas from public PFN material are credited with links. |

## Acceptance

The project is done when the Definition of Done in the project plan is met, except for the items dated in the README's "Not yet done" section: native-speaker review, interview practice, Experiment E and `scheduler_perf`. Which requirement is proven by which test or run is tracked in the README feature table.
