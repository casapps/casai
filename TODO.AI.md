# Outstanding Work

- Implement native GUI and TUI, the complete shared application core, OS-aware paths, privilege and service behavior, and the instance registry under PARTS 0–5.
- Finish PART 5 runtime integration: complete environment-variable classes, connecting source-aware writes to the CLI and server settings UI, reload behavior, full secrets lifecycle, and wiring effective configuration into every mode.
- Add the required server endpoints, middleware, maintenance behavior, and configuration lifecycle tests specified by PARTS 0–5.
- Implement scheduled backup operations so startup alone creates `{backup_dir}` and each backup operation checks it and fails closed when it is missing or unwritable; backup tasks must never create it.
- Implement Let's Encrypt certificate issuance, renewal, and HTTP-01 challenge handling required by the TLS configuration when enabled.
- Reconcile project files and documentation with the complete PART 0–5 behavior, including the README, help output, man page, completions, and required governance files.
- Implement the PART 6–7 build, static target matrix, GUI artifact separation, metadata, and release naming rules in the Makefile, Docker images, and provider workflows.
- Complete the PART 8–11 runtime surfaces, shared coding-agent tools, database/auth/security behavior, error handling, and cache integration.
- Complete PART 12–15 server health, route registry, API aliases and schemas, TLS configuration, and every required responsive server page.
- Implement the PART 16–21 email/notifications, scheduler, GeoIP, metrics, backup/restore, and update behavior declared by the specification.
- Complete PART 22–24 service management, integration test tiers, quality gates, and CI/CD workflows across the supported providers.
- Finish PART 25–26 documentation, license inventory, translation coverage, and accessibility behavior; verify all docs against the implemented routes and CLI.
- Complete the applicable PART 29–30 local-access behavior and implementation, security, quality, startup, and release checklist items. PART 27–28 remain absent unless IDEA.md declares those optional features.
- Run the project test, build, lint, CI, and end-to-end gates in their required isolated environments, fix failures, and verify all applicable PART 0–30 checklist items before closing this work.
