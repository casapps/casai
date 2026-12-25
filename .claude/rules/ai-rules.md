# Critical Rules (AI.md PART 0)

`AI.md` is authoritative. This is a short index, not a substitute for the full rules. Read the relevant PART and section before making a change.

- `SPEC.md` may override `AI.md`; `IDEA.md` defines product scope and never overrides either. Global instructions apply only where the project specification is silent. See **AI.md Is the Source of Truth**, **Specification Outranks Global Configuration**, and **IDEA.md Alignment (WHAT vs HOW)**.
- Preserve existing behavior while changing its form to meet the specification. Do not remove a feature because a rule restricts its implementation. Do not delete, skip, or weaken an existing test. If requirements conflict or cannot preserve behavior, follow **If the Spec Seems Wrong** and **Where Findings Are Tracked**.
- Before each change, read the relevant implementation, tests, and spec; inventory the whole topic across the project and `AI.md`; update every place that states the rule; search again and account for remaining matches. Verify named files, keys, routes, and ordering against their definitions.
- Work only inside the repository unless the user explicitly names another path. Never change host settings, another repository, or global tool configuration as a workaround. Preserve user changes and avoid destructive actions without the required authorization.
- Follow the spec’s dependency order. Tests assert specification behavior. Make related implementation, tests, and documentation changes together; run the project’s complete local gates and fix failures before commit.
- Keep `TODO.AI.md` limited to unfinished work. Remove a completed item in the same change that completes it. Track spec defects in the location specified by **Where Findings Are Tracked**, not as ordinary implementation TODOs.
- Treat credentials and sensitive data as private. Never expose secrets in logs, errors, API responses, health output, or templates. Keep user-level Claude Code data read-only.
- The project is Go-only with `CGO_ENABLED=0` and one static binary. Do not run Go builds, tests, or binaries on the host; use the prescribed container. If GUI is in scope, support both X11 and Wayland.
- `AI.md` is read-only. Do not change it to make implementation match existing drift.

Read `AI.md` PART 0 for the complete requirements, including tool access, code style, privacy, migration, validation, and ambiguity handling.
