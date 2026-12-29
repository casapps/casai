# Project Audit

Started: 2026-12-29

## Pass 1: Security

- [ ] AI.md PART 8 “Per-System-User Tokens” (line 10521) requires a token login form that creates a system-user-scoped web session; PART 15 “Instance Switcher” requires that session to control only its user's instances. `src/server/auth/` provides bearer authentication, but startup does not supply `AuthLoginSubmit`, `IsAuthenticated`, `AuthFor`, or `InstanceAction` to the web handler. The identity flow and switcher are not connected. AI.md also contradicts itself: PART 17 line 46723 says system users have no web login. Resolve the template issue already recorded in `~/Projects/github/claudemgr/TODO.TEMPLATES.md`, then implement the authoritative flow without treating browser cookies as API/MCP credentials.
- [ ] Audit-source behavior, per-system-user scoping, request rate limiting, and the full PART 13 authorization matrix have not been verified end to end.

## Pass 2: Code Quality

- [ ] Native CLI, TUI, and GUI provider/workspace paths exist, but the provider-backed coding session is not exposed by server startup. Trace the server path from the configured provider through authenticated workspace selection, approval, and response against IDEA.md and the applicable PART 8 requirements.

## Pass 3: Logic

- [ ] AI.md PART 12 requires recoverable errors to self-heal (line 4213), a capped recovery policy (line 4242), and durable maintenance recovery (line 4408). `src/server/startup.go:336-350` wires database/cache/disk/scheduler probes and `src/server/health.go:179-211` refreshes the snapshot; however `src/server/health.go:392-401` reports self-healing disabled and no recovery worker was found. Implement the recovery episode, durable state, retries, and exit behavior.
- [ ] AI.md PART 17 requires runtime operations for GeoIP, blocklists, keyserver retry, CVE, updates, IP-block cleanup, and daily/hourly backup. `startServerScheduler` wires GeoIP, blocklist, keyserver retry, IP-block cleanup, cookie-key rotation, daily backup, and hourly backup. `cve_update` and `update_check` still use the generic “no integrated runtime service” handler. Implement them or omit them only where the exact mode-bound/feature rules permit.
- [ ] `--service` now connects CLI actions to `src/server/service/` and systemd/OpenRC lifecycle tests pass. Dedicated system account creation, ownership, privilege separation, and the remaining OS service-manager paths still need implementation and verification against PART 4 and PART 22.
- [ ] The provider/session path is connected only from native CLI setup. `serverSettings` reads provider configuration, but `src/server/startup.go` does not construct a provider agent or a server session handler, so the remote agent flow is missing.

## Pass 4: Documentation

- [ ] `GET /api/v1/server/auth/check` and `POST /api/v1/server/reports/{name}` are registered, documented, and covered by route tests; the generated OpenAPI contract includes Bearer security and the report media types. Verify the complete PART 11–15 contract and deployed server authentication behavior.
- [ ] The configured login and instance-switcher templates present the intended signed-in controls, but startup leaves their authentication and instance callbacks unset. Keep user-facing route documentation aligned with actual behavior until the system-user session and relay path is connected; verify the remaining page, text, and API representations against AI.md.

## Pass 5: Spec Compliance

- [ ] PARTS 8–11 remain incomplete: native and server surface behavior, configuration-to-runtime integration, cache lifecycle, database/auth flows, and required security behavior need an exhaustive current-spec check. Workspace tooling and provider transports exist in `src/app/`.
- [ ] PARTS 12–15 are partially implemented: live health probes, API registry, MCP, GraphQL, OpenAPI, ACME TLS, contact handling, and many page/API pairs exist. The system-user web login/session and instance-switcher integration are not wired. Maintenance recovery, the complete route/page inventory, and contract conformance remain missing or unverified.
- [ ] PARTS 16–21 remain incomplete: notification delivery and several scheduled runtime handlers need spec-by-spec verification. Backup jobs, GeoIP, blocklist refresh, keyserver retry, cookie-key rotation, and IP-block cleanup have runtime handlers; `cve_update` and `update_check` still fall through to the generic unintegrated-service handler.
- [ ] PART 22 systemd/OpenRC lifecycle commands and integration tests now work. Service account provisioning, privilege separation, and remaining service-manager variants still require implementation and verification.
- [ ] PARTS 23–24 have earlier passes for E2E, Go lint/vet/staticcheck/govulncheck, actionlint across GitHub/Gitea/Forgejo, shellcheck/shfmt, strict MkDocs, scoped Markdownlint, dependency-license verification, and all 15 cross-platform artifacts. A prior full `make test` passed at 60.2% coverage, but the latest full run timed out after 590 seconds under heavy host contention; rerun it successfully after the contention clears. GitLab/Jenkins need provider-native validation, the remaining PART 23 gates need spec-by-spec review, and pushed CI results remain outstanding.
- [ ] PARTS 25–26 have documentation and locale files, and the dependency license inventory passes. Documentation accuracy, full translation coverage, accessibility, and page behavior still need completion and verification.

## Pass 6: Code Flow Trace

- [ ] Native surfaces construct provider sessions, while server startup constructs only the token authenticator and HTTP handler; it does not construct or expose a provider-backed session. MCP dispatches API handlers and is not a coding-agent session transport. Implement and trace the server path from configured provider settings through authenticated request, workspace, approval, and response.
- [ ] `pageOptionsFor` supplies public page data and security handlers, but startup does not pass an instance backend/current-user resolver to `web.Options.InstanceAction`; switcher actions therefore reach the unavailable-service path.
- [ ] Scheduler tasks registered through `RegisterBuiltIns` can reach explicit placeholders that return “has no integrated runtime service.” `cve_update` and `update_check` remain placeholders; determine required behavior from PART 17 and implement or omit only where its exact feature/mode rules permit.
