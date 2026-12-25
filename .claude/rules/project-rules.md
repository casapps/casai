# Project and Application Rules (AI.md PARTS 1–3)

`AI.md` is authoritative. This cheat sheet summarizes PARTS 1–3; read their full sections before changing project structure, governance, licensing, or application architecture.

- `IDEA.md` defines the product WHAT; `SPEC.md` contains project-specific rule overrides. The root `CLAUDE.md` is a loader, and root `AGENTS.md` must be its exact regular-file copy. See PART 1 **Loader Files**.
- Keep `TODO.AI.md` AI-owned and unfinished-only. A unit of work is complete only after review, all local gates, TODO hygiene, a verified `.git/COMMIT_MESS`, commit, push, and clean status. See PART 1 **Definition of Done** and **TODO.AI.md Completion and Commit Messages**.
- Use MIT for project-authored code unless `IDEA.md` says otherwise. Keep `LICENSE.md`, the README license badge, embedded dependency notices, and license verification aligned with PART 1 **License & Attribution**.
- This is one Go binary with shared application logic and native UI surfaces plus a full server persona. The server includes the web frontend and JSON API; it is not a separate server binary. Native UI and server share the project’s core. See PART 2 **Product Model**, **Architectural Rule**, and **Binary Model**.
- Implement the CLI, TUI, GUI, and server scope declared by `IDEA.md` and required by PART 2. Optional server feature blocks exist only when `IDEA.md` declares them; do not add runtime switches for undeclared blocks.
- Follow PART 3’s repository layout and platform support. Keep source under `src/`; use `src/app/` for shared logic, `src/ui/` for native surfaces, and `src/server/` for server code.
- Runtime data paths use the stable `{internal_org}` and `{internal_name}` identifiers, not mutable public project names, except where the container path table explicitly specifies `{project_name}`. Separate config, data, cache, logs, and backups by purpose.
- Support Linux, macOS, Windows, and FreeBSD as specified. Use user-scope paths by default; system paths apply to privileged/server contexts defined by PART 3. Container `/config` and `/data` paths are container-only.

Read the complete PARTS 1–3 for project files, license wording, all platform path tables, required directories, and exact architectural constraints.
