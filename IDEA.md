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
- The authenticated browser assistant uses the server operator's configured provider and the signed-in system user's selected TUI instance. Provider calls and conversation state stay in server memory; workspace list/read/proposal/apply operations run through that user's instance relay under the user's OS identity. A proposed file change is shown for explicit browser approval, is bound to its user, session, instance, relative path, and expected file hash, expires after 30 minutes without activity, and is applied only if the workspace content still matches. Reject, logout, token rotation, instance close, or process restart discards the proposal and active conversation. No tool executes shell commands, hooks, builds, package managers, or interpreters.
- Keep user-level Claude Code data read-only; never place credentials in project configuration.
- Telemetry, if offered, is opt-in.

### Product scope & non-goals

casai is one coding assistant with CLI, TUI, GUI, and remote web experiences. It
uses a configured OpenAI-compatible or Anthropic-compatible model and supports
interactive sessions and one-shot prompts. It is not a hosted multi-tenant
account service, organization manager, or clustered server. The operating
system user and the server's operator are the security principals.
The instance relay's default interactive instance runs the TUI.

### Runtime Data Sources

GeoIP databases, configured IP or domain blocklists, NVD vulnerability feeds,
and the optional Trivy vulnerability database are operational threat-
intelligence data. They are downloaded on first run and refreshed by built-in
scheduler tasks; they are not embedded and are not required to start the core
application or serve its UI. If unavailable, affected lookups or checks report
unavailable or degraded status while the rest of the application remains
usable.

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
specified feature defines persistence. Browser conversation state is held in
server memory, keyed to the authenticated system-user session and selected
instance, and is discarded on logout, token rotation, instance close, process
restart, or 30 minutes without activity. Pending file proposals are held in
the owning user's active TUI instance memory and are discarded on the same
events. Repository files remain user data and are never copied into provider
configuration. Provider request and response bodies are never logged.

Server HTTP body diagnostics are controlled by `debug.log_bodies` (default
`false`) and only run while the process debug flag is active. The live
`debug.max_body_log_size` setting (default `10KB`) limits each captured body.
Only JSON and URL-encoded form bodies are eligible; credentials in sensitive
field names and common credential query parameters are redacted, along with
common local path prefixes and private, loopback, or link-local IPv4 addresses.
Model-provider request and response routes are always excluded, regardless of
these settings.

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

| Path | Method | Page or action | Auth | Purpose | Form fields | Paired API route |
|---|---|---|---|---|---|---|
| `/server/auth/login` | GET | Page | Public | Present the system-user token login form. | N/A | N/A |
| `/server/auth/login` | POST | Action | Public; CSRF | Authenticate a system-user token and start its browser session. | `csrf_token`, `token`, optional `return_to` | N/A |
| `/server/auth/logout` | POST | Action | System-user browser session; CSRF | End the browser session and close its instance relay. | `csrf_token` | N/A |
| `/server/instances` | GET | Page | System-user browser session | List this OS user's live TUI instances and provide instance controls. | N/A | N/A |
| `/server/instances/stream` | GET | Stream action | System-user browser session | Stream ordered output from an attached instance. | Query: `instance`, `stream_id` | N/A |
| `/server/instances/create` | POST | Action | System-user browser session; CSRF | Create an interactive TUI instance and select it. | `csrf_token` | N/A |
| `/server/instances/attach` | POST | Action | System-user browser session; CSRF | Attach to one of this user's instances. | `csrf_token`, `instance`, optional `rows`, `cols` | N/A |
| `/server/instances/close` | POST | Action | System-user browser session; CSRF | Close one of this user's instances. | `csrf_token`, `instance` | N/A |
| `/server/instances/detach` | POST | Action | System-user browser session; CSRF | Detach the current browser stream from an instance. | `csrf_token`, `instance`, `stream_id` | N/A |
| `/server/instances/input` | POST | Action | System-user browser session; CSRF | Send terminal input to an attached instance. | `csrf_token`, `instance`, optional `stream_id`, `data` | N/A |
| `/server/instances/resize` | POST | Action | System-user browser session; CSRF | Resize an attached terminal. | `csrf_token`, `instance`, `stream_id`, `rows`, `cols` | N/A |
| `/server/agent` | GET | Page | System-user browser session | Show the selected live TUI instance, current conversation, and pending file proposal. | N/A | N/A |
| `/server/agent/message` | POST | Action | System-user browser session; CSRF | Send a prompt to the configured server provider and request bounded workspace tools through the selected instance relay. | `csrf_token`, `instance`, `prompt` | N/A |
| `/server/agent/approve` | POST | Action | System-user browser session; CSRF | Apply a displayed file proposal only when user, session, instance, expiry, and expected file hash still match. | `csrf_token`, `instance`, `proposal_id` | N/A |
| `/server/agent/reject` | POST | Action | System-user browser session; CSRF | Discard a displayed proposal without changing workspace files. | `csrf_token`, `instance`, `proposal_id` | N/A |

All four routes require a valid system-user browser session. The operator
provider credential stays in the server process and is never sent through the
user relay. The browser page and forms work without JavaScript. No separate
agent, provider, or MCP credential is introduced.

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
