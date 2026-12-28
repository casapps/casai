## Project description

casai is a general-purpose AI coding assistant for developers who want Claude Code-compatible workflows with the freedom to use local models, self-hosted services, or other model providers.

## Project variables

project_name: casai
project_org: casapps
internal_name: casai
internal_org: casapps

## Business logic

- Provide an interactive coding agent with CLI, TUI, and GUI experiences, including non-interactive use for automation.
- Run as a server with a web UI so the agent can be controlled remotely, without needing SSH or a desktop session.
- Honor Claude Code configuration and workflow conventions so existing instructions, skills, agents, hooks, commands, plugins, and MCP settings can be used without maintaining a separate setup.
- Support local and remote AI models through commonly used provider interfaces, including OpenAI-compatible and Anthropic-compatible services.
- Provider settings use `provider.type`, `provider.base_url`, `provider.model`, and `provider.timeout`; `provider.type` is `openai-compatible` by default and also accepts `anthropic-compatible`, an empty base URL selects that protocol's documented public endpoint, an empty model reports a clear configuration error, and the timeout defaults to `2m` and must be greater than zero and no more than `10m`. Native surfaces read these non-secret settings from the user's `cli.yml` and accept `CASAI_PROVIDER_API_KEY` from the environment. Server mode reads the settings from `server.yml` and the credential from `secrets.yml` as `provider.api_key`; it may also use `CASAI_PROVIDER_API_KEY` as the higher-precedence environment secret. A user or operator who configures a provider is trusting that provider to process submitted prompts and conversation context; a network, authentication, or invalid-response failure fails the current request with a generic error and does not apply any repository changes. Credentials are never read from or written to a target project's files, and provider request/response content is never logged.
- Support agentic coding workflows such as understanding a repository, proposing and applying reviewable changes, and using tools to inspect and operate on a project.
- Keep user-level Claude Code data read-only; never place credentials in project configuration.
- Telemetry, if offered, is opt-in.

### Product scope & non-goals

casai is one coding assistant with CLI, TUI, GUI, and remote web experiences. It
uses a configured OpenAI-compatible or Anthropic-compatible model and supports
interactive sessions and one-shot prompts. It is not a hosted multi-tenant
account service, organization manager, or clustered server. The operating
system user and the server's operator are the security principals.
The instance relay's default interactive instance runs the TUI.

### Roles & permissions

- **Local user:** runs the native CLI, TUI, or GUI and chooses the repository
  and provider configuration available to that OS user.
- **Server operator:** runs the server, configures its provider and network
  settings, and manages the server's operator credential.
- **Remote client:** accesses only server operations permitted by its
  authenticated system-user or operator identity. It receives no authority
  from a browser cookie alone for API or MCP requests.
- **Model provider:** processes prompts and conversation context sent by a
  configured user or operator; it has no direct filesystem access through
  casai.

### Data model & sensitivity

Provider settings are non-secret configuration. Provider API keys are secrets
and are read from the native environment or the server's `secrets.yml`.
Conversation prompts and responses may contain repository content and are
sensitive; they are held only for the active session unless a separately
specified feature defines persistence. Repository files remain user data and
are never copied into provider configuration. Provider request and response
bodies are never logged.

### Trust boundaries & external services

The local OS account and its filesystem permissions define native access. The
server operator controls server configuration and listening addresses. A
remote client is untrusted until authenticated and authorized. Repository
content, user prompts, model output, and remote provider responses are
untrusted input. Configured AI providers are external services that receive
submitted prompts and conversation context; local models can be selected with
`provider.base_url`.

### Threat model & abuse cases

- Prompt injection in repository content or model output may attempt to expose
  credentials or cause unintended changes.
- Malicious prompts or repository paths may attempt path traversal, unsafe
  command execution, or access outside the selected repository.
- A compromised or misconfigured provider may retain submitted context or
  return malformed or malicious content.
- Remote requests may attempt credential theft, unauthorized repository
  access, resource exhaustion, or cross-origin abuse.

The implementation must constrain repository operations to the selected
workspace, validate all model output before acting on it, enforce the server's
authentication and rate limits, and avoid exposing credentials or provider
payloads in logs and responses.

### Security decisions & exceptions

User-level Claude Code configuration is read-only. Provider credentials are
never stored in a target repository or its configuration files. Provider
failures return generic user-facing errors and do not apply repository
changes. Telemetry is disabled unless a user explicitly opts in. Server API
and MCP credentials use the server's existing authentication system; there
are no separate model-provider or MCP tokens.

### API routes

No project-defined routes. The server exposes the template routes only.

### Page routes

No project-defined pages. The root homepage and standard server pages use the
template routes.

### Homepage

- title: Coding assistant workspace
- description: Ask the configured model to understand and work with a
  repository.
- sections:
  - id: quick-start
    title: Start a coding session
    commands:
      - id: ask
        lang: bash
        command: casai ask "Write a concise greeting"

### JavaScript features

| Feature | File | Page or component | User action | Why HTML and CSS cannot do it |
|---|---|---|---|---|
| Live instance switcher and terminal | `static/js/components/instance-switcher.js` | Authenticated instance switcher and attached terminal | Select, create, attach to, detach from, or close an instance; send terminal input and receive live output | The terminal must send input and render ordered server-pushed output while keeping the page usable without JavaScript |
