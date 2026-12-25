# Outstanding Work

- Implement native GUI and TUI, the complete shared application core, OS-aware paths, privilege and service behavior, and the instance registry under PARTS 0–5.
- Implement PART 5 configuration end to end: the complete schema and defaults, layered `server.yml`/`server.d/`/`secrets.yml` loading, environment-variable classes, validation, atomic comment-preserving writes, reload behavior, secrets handling, runtime port selection, and integration with every mode.
- Add the required server endpoints, middleware, maintenance behavior, and configuration lifecycle tests specified by PARTS 0–5.
- Implement Let's Encrypt certificate issuance, renewal, and HTTP-01 challenge handling required by the TLS configuration when enabled.
- Reconcile project files and documentation with the complete PART 0–5 behavior, including the README, help output, man page, completions, and required governance files.
- Run the project test and lint gates in the required container, fix failures, and verify the complete PART 0–5 checklist before closing this work.
