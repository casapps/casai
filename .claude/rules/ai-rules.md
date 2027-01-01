# Critical Rules (AI.md PART 0)

`AI.md` is the authoritative implementation specification; `SPEC.md` may explicitly override it, and `IDEA.md` defines product scope without overriding either. These notes are an index. Read the current owning sections before changing a topic.

- Align implementation form while preserving the product function. Do not remove behavior or weaken tests to satisfy a form rule.
- Before changing a topic, read its spec, code, and tests; inventory every name, synonym, path, limit, and rule statement across the project and AI.md; classify hits; update all authoritative statements; search again and verify every claim against its definition.
- Recheck current AI.md, IDEA.md, and SPEC.md at the required task boundaries. The on-disk files always win over memory or earlier summaries.
- Implement the complete applicable scope in dependency order. Tests prove spec behavior; documentation, CLI/help/man/completions, routes, config, and translations stay synchronized.
- Keep TODO.AI.md unfinished-only and record unresolved implementation findings there. Record AI.md defects only in the location specified by its findings section.
- Preserve secrets and user-level Claude Code data. Never place credentials in project config or expose them in logs, errors, APIs, or templates.
- This project is Go-only with CGO disabled and a static binary. Use the specified container for builds, tests, and binary execution. The declared GUI supports X11 and Wayland.
- AI.md is read-only. Follow its current complete rule when this index is incomplete or differs.

See AI.md PART 0 for governing authority, work discipline, verification, safety, and tool rules.
