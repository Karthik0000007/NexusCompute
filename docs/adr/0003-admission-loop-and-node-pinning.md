# ADR-0003: An admission loop separate from reconcile; node pinning

Status: Accepted, 14 Dec 2026

**Context.** Ordering a queue is a global decision: it needs every pending job, every tenant's usage and every node at once. `Reconcile(req)` receives one object name and should depend only on that object and its children. Separately, the placement policies (best-fit, GPU-count match) need to choose the node.

**Options.**
1. Order inside each reconcile (racy, and reads stale caches).
2. A single admission loop, plus per-object reconcile.
3. A kube-scheduler plugin for placement, with an admission loop for order.

**Decision.** Option 2.
- The admission loop is a manager `Runnable`, triggered by a channel and a 10 s ticker. It reads through the uncached API reader, calls `policy.Admit`, and writes only `status.admission`.
- The reconciler writes everything else and creates children with a required node affinity to `status.admission.node`. kube-scheduler still enforces hard constraints, and a Pod Pending for 60 s ends the attempt as `PlacementRejected`.

**Cost.**
- Two placement decision-makers can disagree. That case is handled (`PlacementRejected`) and measured (Experiment G).
- Uncached reads cost extra API calls each cycle; that is acceptable at tens of jobs.
- A Scheduler Framework plugin would be the production-grade route; it is left for future work.

**Consequences.** Placement policies run for real in kind, not only in the simulator. Each status field has exactly one writer (ARCHITECTURE: "Who writes what").
