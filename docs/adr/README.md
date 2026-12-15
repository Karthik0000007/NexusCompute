# Architecture decision records

Each record states the problem, the options, the decision, what it costs and its consequences. A superseded record is kept and marked, never edited away.

| ADR | Title | Status |
| --- | --- | --- |
| [0001](0001-go-controller-runtime.md) | Go and controller-runtime, hand-rolled layout | Accepted |
| [0002](0002-aijob-crd-as-api.md) | An AIJob CRD as the only API, under an owned domain | Accepted |
| [0003](0003-admission-loop-and-node-pinning.md) | An admission loop separate from reconcile; node pinning | Accepted |
| [0004](0004-kueue-considered.md) | Kueue considered, not used | Accepted |
| [0005](0005-shared-pure-policy-package.md) | One pure-Go policy package for the simulator and the controller | Accepted |
| [0006](0006-retries-naming-fencing.md) | Deterministic children, platform-owned retries, attempt fencing | Accepted |
| [0007](0007-tenancy-model.md) | Namespace per tenant, TenantQueue, two priority classes | Accepted |
| [0008](0008-neutral-status-bilingual-rendering.md) | Store neutral, render en/ja at display time | Accepted |
| [0009](0009-records-minimal-personal-data.md) | PostgreSQL attempt records with minimal personal data | Accepted |
| [0010](0010-default-policy.md) | DRF with first-fit as the default policy | Accepted |
| [0011](0011-workload-choices.md) | Workload choices for an 8 GB laptop | Accepted |
