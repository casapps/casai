# Runtime and Configuration Rules (AI.md PARTS 4–5)

`AI.md` is authoritative. This cheat sheet is an index; read the full PART 4 or PART 5 section before changing runtime selection, privilege handling, paths, or configuration.

- Select one runtime mode. Explicit server requests and service-manager launches select server first; otherwise apply the documented GUI, TUI, then CLI detection. Explicit CLI selection outranks config, environment, and automatic detection. See PART 4 **Selection Priority** and **Smart Detect Rules**.
- Never elevate automatically. Privilege escalation is only for an explicitly requested privileged operation; normal launches default to user scope. See PART 4 **Core Rule**, **NEVER Do**, and **Default Scope Rule**.
- YAML comments go above settings. Keep URL/identifier validation (`SafePath`) separate from file/resource validation (`SafeResourcePath`); validate file containment with `SafeFilePath`. HTTP request path middleware rejects traversal before auth/routing.
- Configuration is file-backed: `server.yml`, lexically ordered `server.d/*.yml` and `*.yaml` drop-ins, then `secrets.yml`. The database is not the operator-editable config store. Preserve lower-layer values when an override is empty or invalid, according to the full key rules.
- `secrets.yml` contains credentials only. Keep secret keys out of ordinary config and never expose them. Config writes preserve unrelated YAML/comments and use the required atomic/private-file behavior.
- Every-start environment variables override files and are not written back. Init-only variables seed configuration on first run and are ignored afterward. Use only the closed lists in PART 5; do not introduce generic project-prefixed overrides.
- Apply precedence exactly as specified: CLI flags, environment, file layers, then defaults. `CONFIG_DIR` locates config and is not an ordinary config override; `DATABASE_DIR` has no config key.
- Native first-run port selection is an unused port in 64000–64999 saved to `server.yml`; application containers default to port 80. Follow PART 5 for `PORT`, `LISTEN`, flags, validation, and persistence.

Read the complete PARTS 4–5 for service-manager detection, OS-specific escalation, every environment variable, key defaults/types, secrets migration, reload behavior, and port rules.
