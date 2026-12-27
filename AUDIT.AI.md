# Project Audit

Started: 2026-12-27

## Pass 1: Security
- [ ] Server baseline has no authentication or authorization layer; only unauthenticated health handlers are registered.

## Pass 2: Code Quality
- [ ] `src/main.go` explicitly disables GUI and TUI support and routes both selections to CLI; native GUI and TUI packages have no implementation.
- [ ] The shared application core is absent: `src/app/` is empty and the CLI has no coding-agent workflow implementation.

## Pass 3: Logic
- [ ] The server only starts listeners and serves static health responses; it has no shared instance registry, per-user socket, relay, or application state flow.
- [ ] Runtime selection does not implement headless service behavior or the specified server persona; `src/main.go` only handles a partial `server` directive and `src/server/startup.go` parses config, address, and port flags.

## Pass 4: Documentation
- [ ] Required documentation is incomplete: the repository lacks the installation, API, security, development, integrations, and translation guides required by the current specification; README and configuration docs describe the incomplete implementation.

## Pass 5: Spec Compliance
- [ ] PART 5 configuration behavior is incomplete: the complete schema, first-run initialization, full environment-variable classes, reload handling, and settings lifecycle are not wired into all modes.
- [ ] PART 4 service support is absent: no platform service installation/management commands, privileged system mode, or service-user privilege separation are implemented.
- [ ] PART 23 integration tiers are absent: `tests/` has no Docker, Incus, or browser end-to-end runners.
- [ ] PART 24 CI/CD is absent: no provider workflow directory or Jenkinsfile exists, so required build, test, release, and vulnerability gates do not run.

## Pass 6: Code Flow Trace
- [ ] CLI-selected runtime configuration is read only for UI mode selection; the CLI has no complete config layering and state lifecycle.
