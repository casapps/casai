# Server Feature Rules (AI.md PARTS 16–21)

Read the current feature PART and IDEA.md before changing a feature or its settings. Implement only declared scope, but preserve existing product behavior while aligning its form.

- PART 16: email and notifications, delivery rules, templates, retries, privacy, and channel-specific behavior.
- PART 17: scheduler ownership, job definitions, timing, locking, retries, and update behavior. Follow each job's explicit cadence and side-effect contract.
- PART 18: GeoIP datasets and policy. GeoIP data is external runtime data; its absence is represented as specified and must not block core first-run use.
- PART 19: metrics and observability. Do not expose credentials, private payloads, or high-cardinality/sensitive data outside the defined contract.
- PART 20: backup and restore, archives, encryption, limits, retention, and failure-safe recovery. Keep operations safe across interruption.
- PART 21: update checks, staging, verification, replacement, rollback, and platform behavior. Never execute untrusted downloaded code.

Each feature's settings and runtime state must match PART 5, the database contract in PART 10, security rules in PART 11, and health/reporting rules in PART 12 where applicable.
