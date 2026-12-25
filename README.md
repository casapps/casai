# casai

[![License](https://img.shields.io/github/license/casapps/casai)](LICENSE.md)

casai is a general-purpose AI coding assistant for developers who want Claude Code-compatible workflows and the freedom to use local models, self-hosted services, or other model providers.

The current binary provides its shared CLI entry point and version metadata. GUI, TUI, and server workflows are still being implemented.

See the [configuration guide](docs/configuration.md) for the configuration package's supported behavior and current implementation limits.

## Command line

```text
casai [flags]
```

Global flags:

- `-h`, `--help`: show help and exit.
- `-v`, `--version`: show version and exit.
- `--debug`: enable debug output. The `DEBUG` environment variable sets the default when the flag is omitted.
- `--color auto|on|off`: choose ANSI color output. Any value from the documented truthy/falsy boolean vocabulary is also accepted. Color requires terminal output, and a non-empty `NO_COLOR` always disables it. When the flag is omitted, `CASAI_OUTPUT_COLOR` sets its default.

Generate shell completions with `casai completion bash`, `casai completion zsh`, `casai completion fish`, or `casai completion powershell`.

## License

casai is licensed under the [MIT License](LICENSE.md).
