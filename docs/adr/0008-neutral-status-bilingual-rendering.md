# ADR-0008: Store neutral, render en/ja at display time

Status: Accepted, 14 Dec 2026

**Context.** Users read English or Japanese. Tools (kubectl, Prometheus, other controllers) read machine fields. Storing sentences in status ties them to one language and breaks parsers.

**Options.**
1. English messages in status.
2. Both languages in status.
3. A reason code plus numbers in status, with sentences built by the client.

**Decision.** Option 3.
- **Stored in English only:** `status.admission` holds a CamelCase reason code (`internal/reasons`) and numbers (resource, requested, available, queue position, node, attempt). Condition reasons, Events, metric names and log keys are English only.
- **Rendered by `nexusctl`:** sentences come from `internal/i18n/messages.en.yaml` and `messages.ja.yaml`, embedded with `//go:embed`.
- **Language choice:** `--lang`, then `NEXUS_LANG`, then `LC_ALL`/`LC_MESSAGES`/`LANG`, then English.
- **Time:** stored in UTC; shown in Asia/Tokyo in Japanese mode or when `TZ` is set (`time/tzdata` is embedded for Windows).
- **Style:** Kubernetes nouns (Pod, Job, Namespace) stay in English inside Japanese text, in short です・ます sentences.

**Cost.** Two catalogs to keep in sync, and Japanese that needs native review: until that review happens it is marked "not yet reviewed by a native speaker".

**Consequences.** The tests are the guard:
- the same keys and placeholders in both catalogs;
- no silent fallback to English in Japanese mode;
- a golden file for every reason code in both languages, so a new code without translations fails.
