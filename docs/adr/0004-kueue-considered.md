# ADR-0004: Kueue considered, not used

Status: Accepted, 14 Dec 2026

**Context.** [Kueue](https://kueue.sigs.k8s.io/) is the Kubernetes SIG project for job queueing. It provides quota (ClusterQueue and LocalQueue), admission, fair sharing and preemption on top of kube-scheduler. In production, the right answer for multi-tenant batch admission is Kueue or a similar system that is already in use.

**Options.**
1. Use Kueue and write only workloads and dashboards.
2. Implement admission, quota and policies in this project.

**Decision.** Option 2. The goal is to implement admission and the fairness and packing trade-offs, then measure them: five policies, one shared package, and a simulator-vs-cluster cross-check. Using Kueue would hide exactly the part this project is meant to show.

**Cost.** Kueue features are missing: preemption, cohorts and borrowing, and production hardening. The design borrows Kueue's split between admission and placement, and the README says so.

**Consequences.** The README states plainly: "in production, use Kueue". If asked "why not Kueue?", the answer is this ADR.
