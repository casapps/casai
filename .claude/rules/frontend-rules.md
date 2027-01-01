# Frontend Rules (AI.md PARTS 15, 28)

Read the complete current page section before changing markup, styles, assets, browser behavior, or page contracts.

- PART 15 governs the complete web frontend: server-rendered HTML, routing, templates, static assets, progressive enhancement, accessibility, responsive layouts, themes, forms, and browser security.
- IDEA.md is the source contract for project-defined page routes and actions. Keep each declared page/action aligned with its handler, auth/CSRF behavior, tests, and documentation; template-owned routes remain governed by AI.md.
- Core assets are embedded in the binary. Pages must work without CDN/network asset fetches and retain their specified no-JavaScript behavior.
- Use shared theme tokens and support light, dark, and automatic themes. Keep mobile layouts responsive and ensure visible text and controls are accessible and localized.
- PART 28's admin panel is optional and must exist only when IDEA.md declares it; if declared, implement its complete non-negotiable contract. Do not infer an admin feature from generic template routes.
- Keep browser JavaScript limited to declared interactions and follow the specified streaming/update mechanism rather than adding polling.

Primary maps: PART 15 Web Frontend; PART 28 Admin Panel (optional, complete when declared).
