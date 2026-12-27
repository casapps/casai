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
