# ADR-0005: One pure-Go policy package for the simulator and the controller

Status: Accepted, 14 Dec 2026

**Context.** Policy comparisons need thousands of jobs on clusters larger than a laptop, so they need a simulator. Results from a simulator are only meaningful if it runs the same decision code as the real system.

**Options.**
1. A separate simulator implementation of each policy.
2. One package, called by both the simulator and the admission loop.

**Decision.** Option 2.
- `internal/scheduler/model` and `internal/scheduler/policy` import no `k8s.io` or `sigs.k8s.io` packages; `TestNoKubernetesDeps` enforces this.
- Time comes only from `Snapshot.Now`, never from `time.Now()`.
- `Admit` is deterministic for a given snapshot.
- `internal/admission` is the only code that translates Kubernetes objects into `model.Snapshot`.

**Cost.** An adapter layer, and a resource model kept in plain integers (millicores, bytes, devices) instead of `resource.Quantity`.

**Consequences.** Policies are fast to test (table tests and fuzzing need no cluster), and simulator results describe the code that admits jobs in kind. Experiment G measures where the two still differ.
