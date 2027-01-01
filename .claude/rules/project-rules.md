# Project and Product Rules (AI.md PARTS 1–3)

This is an index to the full current PARTS 1–3. Read the applicable section before changing governance, product architecture, project structure, licensing, or runtime paths.

- `IDEA.md` defines casai's WHAT: a coding assistant with CLI, TUI, GUI, and remote web experiences. It supports OpenAI-compatible and Anthropic-compatible providers. `SPEC.md` is reserved for explicit project rule overrides.
- Keep root `CLAUDE.md` a short loader and `AGENTS.md` its exact real-file copy. Keep AI tool rule files as concise maps to AI.md, not competing specifications.
- Preserve one coherent Go product with shared logic and the full server. Implement only features declared by IDEA.md; an optional feature is complete or absent.
- Keep source under `src/`; follow PART 3's package and platform directory rules. Runtime paths use stable `internal_org` and `internal_name` identifiers as defined by the spec.
- Follow the PART 1 project-file, completion, TODO, commit-message, license, and attribution rules. Keep all public docs and license records synchronized with actual behavior.
- Use the specified user/server path split and supported platform behavior. Do not infer a path from the public repository name where the spec calls for stable identifiers.

Primary maps: PART 1 Project Files, Definition of Done, Loader Files, Licensing; PART 2 Application & Server Model; PART 3 Directory Structure and OS-Specific Paths.
