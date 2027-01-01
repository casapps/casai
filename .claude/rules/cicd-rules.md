# CI/CD Rules (AI.md PART 24)

Read current PART 24 before changing any workflow, pipeline, release automation, or provider-specific build behavior.

- Keep provider workflows aligned with PART 24's shared build, test, lint, security, license, release, and artifact contracts. The CI matrix matches the declared supported targets and static-binary model.
- Use the provider files present in this repository; do not add workflows for an undeclared provider. Keep equivalent provider workflows behaviorally aligned where the spec requires parity.
- CI derives release/devel/beta versions from the specified source; it does not read `release.txt`. Publish only the required artifacts, checksums, SBOM/provenance, and release notes.
- Preserve dependency and vulnerability checks. Workflow edits must retain SHA pinning and the required Renovate-compatible inline version annotations.
- Validate workflow syntax and list/inspect workflow jobs with the prescribed tooling; then confirm post-push CI results as required by the completion contract.

Primary map: PART 24 CI/CD, Releases & Automation. Build and packaging contracts are in PARTS 6–7.
