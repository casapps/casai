# Testing, Documentation, and Accessibility Rules (AI.md PARTS 23, 25, 26)

Read the current owning PART before changing tests, docs, licenses, translations, or accessibility behavior.

- PART 23 defines spec-driven test coverage and project quality gates. Every observable MUST/NEVER and ordered sequence needs coverage. Never delete, skip, weaken, or bypass existing tests; add regression coverage for changed behavior.
- Run the prescribed test, lint, vet, security, and license checks in the required container. Test web behavior across server-rendered, no-JavaScript, and full-JavaScript tiers as specified; exercise security negative cases.
- PART 25 governs README, docs site, API/CLI/configuration references, man page, license notices, and generated documentation. Update every paired surface in the same change and verify claims against current behavior.
- PART 26 governs localization and accessibility. Keep every locale key set aligned to the complete English base, use translation helpers, and verify keyboard, semantic, contrast, and screen-reader behavior as required.
- IDEA.md defines product scope and route inventories; documentation must not create product claims or routes that those contracts do not support.

Primary maps: PART 23 Testing, Quality & Debugging; PART 25 Documentation, License & ReadTheDocs; PART 26 I18N & A11Y.
