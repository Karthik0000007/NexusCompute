# ADR-0006: Deterministic children, platform-owned retries, attempt fencing

Status: Accepted, 14 Dec 2026

**Context.** A controller can crash between creating a child Job and recording it. The Job controller has its own retries (`backoffLimit`). A lost node's Pod can keep running after a replacement starts: the spike on 13 Dec 2026 measured about 35 s of late writes.

**Options.**
1. Random child names, with the child stored in status.
2. Deterministic names, and state derived from children.
3. Let the Job controller retry (`backoffLimit > 0`).

**Decision.** Option 2, with retries owned by the platform.
- Children are named `<aijob>-a<n>`, with a controller owner reference and attempt labels. The attempt number is `max(status.attempt, highest child label)`, and `AlreadyExists` on create counts as success.
- Child Jobs use `backoffLimit: 0` and `restartPolicy: Never`. Backoff is `min(10 s × 2^(n−1), 5 min)`, stored in `status.nextRetryAt`. `DeadlineExceeded` and `Cancelled` do not retry.
- Node loss is detected from the child Job's `FailureTarget` condition and the Pod's `DisruptionTarget` (`DeletionByTaintManager`), with Pod toleration of 30 s.
- Checkpoints go to `attempt-<n>/epoch-<k>.pt` (temp file, fsync, rename). Resume reads only older attempts' directories, so the attempt number is a fencing token.

**Cost.** Child names are capped (AIJob names ≤ 50 characters). There are no in-place Pod restarts (each retry is a new Job). A stuck `Terminating` Pod can linger on a lost node until it returns.

**Consequences.** There are no duplicates after a restart, provable in envtest and kind. "At most one running attempt" is explicitly *not* guaranteed; FAILURE_MODEL §7 lists what is.
