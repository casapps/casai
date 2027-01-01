# Backend Rules (AI.md PARTS 9–11)

Read the current owning PART before changing backend behavior. These parts define error handling, caching, persistence, security, logging, and privacy.

- Use the canonical API error and response contract from PART 13; PART 9 does not authorize alternate shapes or legacy patterns.
- Follow PART 10's final schema and database lifecycle. The migration list and runner are present with an empty list; do not add migration, conversion, backfill, or legacy-key handling. Keep schema/reset behavior and tests aligned with the current reset cutoff.
- Parameterize database access, keep transactions and ownership boundaries explicit, and use the prescribed embedded database and storage behavior.
- Apply PART 11's authentication, authorization, CSRF, rate-limit, input-validation, and credential-handling rules at each trust boundary. Never expose secrets or sensitive provider payloads.
- Keep operational logs useful and private: follow the specified format, redaction, retention, and diagnostic rules. Debug body logging is constrained by IDEA.md and PART 11 and excludes provider request/response routes.
- Cache only the data and duration permitted by the owning feature rules; distinguish unavailable/degraded optional data from core first-run operation.

Primary maps: PART 9 Error Handling & Caching; PART 10 Database, Schema, No Migrations, Reset; PART 11 Security, Logging & Privacy.
