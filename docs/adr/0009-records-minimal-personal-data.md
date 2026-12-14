# ADR-0009: PostgreSQL attempt records with minimal personal data

Status: Accepted, 14 Dec 2026

**Context.** Reproducibility needs a record of which code, config and image produced each result. Japan's Act on the Protection of Personal Information (APPI) and general hygiene argue for storing as little about people as possible. This is operational data, not sensitive data, so the obligations are light, but the design should not invent risk.

**Options.**
1. Store the submitting user's name and email (for example from git config).
2. Store only opaque identifiers.
3. Store no user at all.

**Decision.** Option 2.
- **What a row stores:** one row per (AIJob UID, attempt). It holds:
  - identifiers: tenant ID, user ID, commit SHA
  - provenance: config hash (SHA-256 of the canonical spec), image digest (from the Pod's `imageID`)
  - the outcome: node, result, timestamps, metrics from the termination message, and checkpoint path
- **The user ID** is a self-declared annotation set by `nexusctl` from `--user-id` or `NEXUS_USER_ID`, and absent when neither is given (never the OS username, which is often a real name). It is **not authenticated**, because there is no admission webhook, and the README says so.
- **What never appears:** names, emails or git author fields anywhere, and user or job IDs as metric labels.
- **Writes** are idempotent upserts, and a database outage never blocks the job lifecycle (FAILURE_MODEL F8).

**Cost.** User attribution is only as trustworthy as the client, and records cannot answer "who" beyond an opaque ID.

**Consequences.** `nexusctl rerun` can rebuild a job from a row (spec plus image digest). Deleting a user's data means deleting the rows with their user ID, and no other table holds personal data.
