# ADR-0007: Namespace per tenant, TenantQueue, two priority classes

Status: Accepted, 14 Dec 2026

**Context.** The original plan had a free-text `spec.tenant` and a numeric priority of 0–100. A free-text tenant lets anyone claim any team's quota. The public [PFCP documentation](https://docs.pfcomputing.com/en/print.html) (English machine translation, read 14 Dec 2026) treats organizations as "what is generally referred to as 'tenants'", gives each one a root Namespace `org-<organization-name>`, and offers two PriorityClasses for shared nodes, `shared-standard` and `shared-best-effort`. How PFCP enforces quotas was not checked, and nothing here assumes it.

**Options.**
1. `spec.tenant` checked by a webhook.
2. Tenant equals Namespace, with quota in a cluster-scoped `TenantQueue`.
3. Hierarchical Namespaces (HNC) with hierarchical quotas.

**Decision.** Option 2.
- The tenant is derived from the Namespace `tenant-<name>`. `TenantQueue` (cluster-scoped, one per tenant) holds the quota for CPU, memory and simulated GPU, plus a weight.
- Two priority classes, `standard` and `best-effort`, with a numeric `priority` of 0–100 only as a tie-break inside a class. Aging lets a best-effort job catch up after about 100 minutes (SCHEDULER_DESIGN §5).
- Class names are this project's own; no PFN resource names are used.

**Cost.**
- Quota is flat: no hierarchy, borrowing or cohorts.
- Isolation is not enforced. RBAC per tenant Namespace and NetworkPolicy are stated limitations, so a user who can write to another tenant's Namespace can use that tenant's quota.
- Plain ResourceQuota is not mirrored in the core.

**Consequences.** Quota cannot be claimed by editing a field. The tenant shows up as a low-cardinality metric label.
