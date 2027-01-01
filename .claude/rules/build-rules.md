# Build and Metadata Rules (AI.md PARTS 6–7)

Read the current PART before changing Makefile targets, Docker files, packaging, versioning, site metadata, or build outputs.

- Build and run Go only in the prescribed Docker environment. Use the current stable Go version from `go.mod`, `CGO_ENABLED=0`, pure-Go dependencies, and the required lint/test tooling.
- Keep the default release as one statically linked binary per declared target. Embed core assets; do not add dynamic runtime dependencies or first-run network asset fetches.
- Follow the exact Makefile target set, output/temp locations, Docker image and Compose contracts, and release packaging in PART 6. Keep local build artifacts outside the checkout.
- Resolve version and site metadata by PART 7's ordered sources. Do not invent or derive an official website; `site.txt` is optional and explicitly supplied.
- When dependencies change, verify license compatibility and update the required attributions and generated license region.

Primary maps: PART 6 Toolchain, Build & Packaging; PART 7 Version, Site & Build Metadata. The executable identity and user-facing flags are in PART 8.
