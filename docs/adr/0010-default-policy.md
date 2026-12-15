# ADR-0010: DRF with first-fit as the default policy

Status: Accepted, 15 Dec 2026

**Context.** The manager needs a default for `--policy`. The candidates are the five presets and the `<orderer>/<placer>` combinations. The choice should come from the simulated experiments A, B and D (10 seeds × 400 jobs each), not from taste. All numbers below are simulated medians across seeds.

**What the experiments show.**

Order matters a lot:

| Trace `mixed-3tenants` (Experiment A) | p95 wait (min) | Jobs waiting > 4 h | Jain's index |
| --- | ---: | ---: | ---: |
| `fifo` (strict) | 1076 | 227.5 | 0.53 |
| `priority-aging` | 187 | 15.0 | 0.80 |
| `drf` | 174 | 15.5 | 0.90 |

Placement matters little, and the winner changes with the trace. With DRF's order, compared seed by seed with first-fit (Experiment D, stranded GPU-hours):

| Trace @ cluster | best-fit, median difference | Seeds where best-fit strands less / more |
| --- | ---: | ---: |
| `gpu-frag` @ `gpu-pool` | −4.6 h | 7 / 3 |
| `gpu-frag` @ `default` | +0.1 h | 3 / 5 (2 equal) |
| `mixed-3tenants` @ `default` | +3.1 h | 2 / 8 |

GPU-count match behaves like best-fit on these traces (6/4, 3/5 and 3/7).

**Options.**
1. `fifo`: easiest to explain, but one large job at the head blocks everyone.
2. `priority-aging`: about as good as DRF on waiting time, and better when one tenant floods the queue (p95 330 min against 414 min). It depends on a priority that users choose for themselves, so a tenant can win by always asking for 100.
3. `drf`: fair by construction and needs no input from users.
4. `drf/best-fit` or `drf/gpu-match`.

**Decision.** `drf`, which places with first-fit. Ordering has a large, consistent effect. The placers do not: neither beats first-fit on every trace, so the simpler one stays. An operator with a GPU-only pool should try `--policy=drf/best-fit` first.

**Cost.**
- DRF backfills, so a job that needs a whole large node can be overtaken by small ones. On the GPU-only pool, a median of 7 jobs per seed waited more than 4 h under DRF and none under strict FIFO. There is no ageing or reservation for such a job yet.
- "Why is my job behind that one?" is harder to answer than with FIFO. `nexusctl explain` gives the queue position and the missing resource, not the tenant shares behind the order.

**Consequences.** `deploy/manager/manager.yaml` sets `--policy=drf`. Experiment G (kind against the replay) therefore tests the policy that is really in use. The next improvement to the scheduler is a reservation for a job that has waited too long.
