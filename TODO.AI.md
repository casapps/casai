# Outstanding Work

- Implement native GUI and TUI, the complete shared application core, OS-aware paths, privilege and service behavior, and the instance registry under PARTS 0–5.
- Finish PART 5 runtime integration: complete environment-variable classes, connecting source-aware writes to the CLI and server settings UI, reload behavior, full secrets lifecycle, and wiring effective configuration into every mode.
- Add the required server endpoints, middleware, maintenance behavior, and configuration lifecycle tests specified by PARTS 0–5.
- Implement scheduled backup operations so startup alone creates `{backup_dir}` and each backup operation checks it and fails closed when it is missing or unwritable; backup tasks must never create it.
- Implement Let's Encrypt certificate issuance, renewal, and HTTP-01 challenge handling required by the TLS configuration when enabled.
- Reconcile project files and documentation with the complete PART 0–5 behavior, including the README, help output, man page, completions, and required governance files.
- Run the project test and lint gates in the required container, fix failures, and verify the complete PART 0–5 checklist before closing this work.
