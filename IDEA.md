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
- Support agentic coding workflows such as understanding a repository, proposing and applying reviewable changes, and using tools to inspect and operate on a project.
- Keep user-level Claude Code data read-only; never place credentials in project configuration.
- Telemetry, if offered, is opt-in.
