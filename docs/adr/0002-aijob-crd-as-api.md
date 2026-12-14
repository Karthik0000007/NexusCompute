# ADR-0002: An AIJob CRD as the only API, under an owned domain

Status: Accepted, 14 Dec 2026

**Context.** Researchers need to submit and inspect jobs. The original plan offered a REST gateway or a CRD.

**Options.**
1. A REST service in front of a database.
2. A CRD, with `nexusctl` as a thin client.
3. Both.

**Decision.** Option 2. The `AIJob` (namespaced) and `TenantQueue` (cluster-scoped) CRDs live in group `compute.karthik0000007.github.io`, version `v1alpha1`. Validation is declarative: OpenAPI enums and bounds, plus CEL `x-kubernetes-validations` such as name length ≤ 50 and "serving set iff OnlineInference".

**Cost.** There is no API for non-Kubernetes clients, and the API server's validation is less flexible than a webhook (a webhook stays out of scope).

**Consequences.** RBAC, watch, kubectl, status subresources and optimistic concurrency come for free. The group is a DNS name the author controls (`karthik0000007.github.io`). A made-up group such as `compute.nexus` would break the convention that API groups are owned domains. No vendor or PFN names appear in any group, label or resource name.
