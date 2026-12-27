# Project Audit

Started: 2026-12-27

## Pass 1: Security
- [ ] The token authenticator is passed into the API registry, but no registered application or protected coding-agent routes use it. Server startup has no token/session and protected coding-agent operations.

## Pass 2: Code Quality
- [ ] The application core is only a provider chat wrapper. `src/app/session.go` stores user/assistant messages and calls `Agent.Respond`; it has no repository context, tool dispatch, approval flow, or change application required for the coding-agent workflow.
- [ ] The GUI and TUI packages now exist, but the native surfaces do not yet expose the full shared coding-agent workflow because that workflow is absent from the application core.

## Pass 3: Logic
- [ ] Health output is not backed by live cached probes. `src/server/health.go` hard-codes cache/disk results, reports scheduler unavailable, and does not implement PART 12's periodic database/cache/disk/scheduler checks or maintenance self-healing. Request totals and connection counts are now collected, but component health remains startup-only or hard-coded.
- [ ] Service lifecycle and privileged execution are not integrated. `src/server/service/` contains service-definition operations, but no runtime/CLI call sites use them; `src/server/startup.go` only resolves scope and starts foreground listeners.
- [ ] Provider configuration is used by native CLI sessions, but server startup does not create or connect an application session/provider to the server handler, so the remote coding-agent flow is missing.

## Pass 4: Documentation
- [ ] Required documentation files now exist and record the mounted public page APIs, OpenAPI document and alias, and the remaining missing GraphQL/MCP transports and interactive Swagger assets. Documentation still needs a full route-contract and behavior review as implementation lands.
- [ ] `docs/configuration.md` documents that many merged settings and watcher events are not connected to server subsystems. Complete this wiring and update the docs to describe the final behavior.

## Pass 5: Spec Compliance
- [ ] PARTS 8–11 remain incomplete: coding-agent tools and server session integration, the configured cache, complete database/auth flows, and required security behavior are not fully implemented.
- [ ] PARTS 12–15 remain incomplete: health probes and maintenance recovery are missing; the route registry does not expose the complete API contract; TLS issuance/renewal is not implemented; and the required server pages and their API representations are not all integrated.
- [ ] PARTS 16–21 remain incomplete: notification delivery, scheduled jobs, GeoIP data checks, metrics, backup/restore operations, and update behavior are not implemented as specified.
- [ ] PART 22 service management is not wired into commands or startup. The service package alone does not provide the specified install/start/stop/restart/status and privilege lifecycle.
- [ ] PARTS 23–24 have test runners and provider workflow files now, but their required isolated gates and release behavior have not been verified against the current implementation. Run the complete specified test/build/lint/CI matrix after integration and fix all failures.
- [ ] PARTS 25–26 have documentation and locale files, but documentation accuracy, full translation coverage, accessibility, and page behavior still need completion and verification.

## Pass 6: Code Flow Trace
- [ ] The native CLI's provider/session path reaches the configured provider, but the server startup path stops at database/authenticator and page-handler construction; no call connects the provider session or project tools to a server request. Verify the full path from config/secrets through server page/API input to the shared session once that integration is implemented.
