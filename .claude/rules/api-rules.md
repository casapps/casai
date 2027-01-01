# Server and API Rules (AI.md PARTS 12–14)

Read the current owning section before changing server settings, health/version behavior, API routes, or TLS.

- The server is a full web application, not an API-only service. Use PART 12 for server configuration, health, status, and version contracts.
- IDEA.md currently declares no project-defined API routes; template routes remain governed by AI.md. Do not invent product routes. Any project route change requires updating IDEA.md's route inventory and paired docs/tests as specified.
- Follow PART 13 for route hierarchy, registration, versioning, middleware order, authentication, request/response formats, and conflict prevention. Keep web and API representations paired as required.
- Follow PART 14 for certificates, TLS defaults, ACME, renewal, listener behavior, and failure handling. Security-sensitive behavior must match its explicit contract.
- Validate route/path inputs with the domain-specific rules in PART 5 and apply auth, CSRF, rate limiting, and redaction from PART 11.

Primary maps: PART 12 Server Configuration, Health & Versioning; PART 13 API Structure; PART 14 SSL/TLS & Let's Encrypt.
