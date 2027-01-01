# Runtime and Configuration Rules (AI.md PARTS 4–5)

This index covers runtime selection, privilege handling, paths, and configuration. Read the full current PART before changing behavior or configuration keys.

- Select exactly one runtime persona using PART 4's precedence and detection rules. Explicit requests and service-manager launches take the precedence defined there.
- Never elevate automatically. Normal launches use the specified user scope; privileged operations require the explicit documented path.
- Apply PART 5's exact precedence among flags, environment, file layers, and defaults. Treat init-only variables differently from every-start overrides; do not invent generic environment overrides.
- Keep secrets in the specified secret store and out of ordinary configuration, logs, responses, and project files. Preserve unrelated config content during writes and follow required file permissions and atomicity.
- Use the correct path validator for each domain: directory overrides, URL/identifier paths, file/resource paths, and containment checks have distinct contracts. Request traversal checks run at the specified middleware position.
- Follow PART 5 for all native/container defaults, ports, keys, types, environment variables, reload behavior, and persistence. Empty or invalid overrides behave only as that PART defines.

Primary maps: PART 4 Selection Priority, Smart Detect Rules, privilege and service modes; PART 5 configuration layers, path validation, environment variables, keys, secrets, ports, reloads.
