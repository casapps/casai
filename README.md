# casai

[![License](https://img.shields.io/github/license/casapps/casai)](LICENSE.md)

casai is a general-purpose AI coding assistant for developers who want Claude Code-compatible workflows and the freedom to use local models, self-hosted services, or other model providers.

The CLI and initial foreground server startup are available. The native GUI,
TUI, full agent workflow, and the server's product APIs and web UI are still
being implemented.

See the [configuration guide](docs/configuration.md) for the configuration package's supported behavior and current implementation limits.

## Command line

```text
casai [flags]
```

Global flags:

- `-h`, `--help`: show help and exit.
- `-v`, `--version`: show version and exit.
- `--ui gui|tui|cli`: request an interface. GUI and TUI requests use the CLI fallback until those surfaces are available.
- `--debug`: enable debug output. The `DEBUG` environment variable sets the default when the flag is omitted.
- `--color auto|on|off`: choose ANSI color output. Any value from the documented truthy/falsy boolean vocabulary is also accepted. Color requires terminal output, and a non-empty `NO_COLOR` always disables it. When the flag is omitted, `CASAI_OUTPUT_COLOR` sets its default.

Request a surface with `casai gui`, `casai tui`, or `casai cli`, or use
`--ui gui|tui|cli`. GUI and TUI requests currently fall back to the CLI.

Generate shell completions with `casai completion bash`, `casai completion zsh`, `casai completion fish`, or `casai completion powershell`.

## Server

Start the foreground server with `casai server` or `casai serve`. Use
`--config DIR`, `--address IP`, and `--port PORT` to override its config
directory and listener. A single port serves HTTP, except port `443`, which
uses HTTPS when a matching certificate is available. `ssl.enabled: true` also
enables HTTPS on a single non-443 port. A comma-separated pair such as
`8080,8443` starts an HTTP listener and an HTTPS listener when a matching
certificate is available. Listener settings also come from `LISTEN`, `PORT`,
and the `server.address` and `server.port` configuration keys.

The top-level `mode` setting in `server.yml` or a `server.d/` drop-in can select
`server`, `gui`, `tui`, or `cli`. `MODE=server` selects server mode when a
config-file mode is not set. `server.mode` is a separate
production/development/debug setting.

The health routes are `/server/healthz` and `/api/v1/server/healthz`. The root
`/healthz` alias is disabled by default and can be enabled with
`healthz.root.enabled: true` in `server.yml` or a drop-in.

## License

casai is licensed under the [MIT License](LICENSE.md).
