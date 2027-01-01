# Binary, Service, and Local Access Rules (AI.md PARTS 8, 22, 29)

Read the full current section before changing a binary persona, command, service integration, or local-access flow.

- Implement the binary's CLI/TUI/GUI/server surfaces declared by IDEA.md using PART 8's exact mode, flag, output, naming, and interaction contracts. Show the actual renamed executable in user-facing identity while keeping stable internal identifiers as specified.
- The GUI is built into the same static binary and must support both X11 and Wayland. Do not create a split GUI client/server product or an undeclared companion binary.
- Follow PART 22 for service installation, lifecycle, identity, and OS-specific behavior. Service-manager launches follow PART 4's server selection and privilege rules.
- Follow PART 29 for local access and the trust boundary between local users, the server operator, and remote clients. Local access must not bypass authentication or cross-user isolation.
- Keep `--help`, `--version`, README, man page, shell completion, and documented examples synchronized with the actual command surface.

Primary maps: PART 8 Server Binary CLI, TUI & GUI; PART 22 Service Support; PART 29 Local Access.
