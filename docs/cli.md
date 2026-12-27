# CLI reference

## Global flags

| Flag | Description |
| --- | --- |
| `-h`, `--help` | Show command help. |
| `-v`, `--version` | Show version and build metadata. |
| `--debug` | Enable debug logging. |
| `--color auto\|on\|off` | Select terminal color behavior. |
| `--format table\|json\|plain` | Select command output format. |
| `--lang LANG` | Select output language. |
| `--shell ACTION [SHELL]` | Print shell completions or an initialization command. |

## Commands

| Command | Description |
| --- | --- |
| `casai ask <prompt>` | Send a one-shot prompt to the configured model. |
| `casai completion <shell>` | Generate completions for bash, zsh, fish, or PowerShell. |
| `casai --server {user\|system\|agent}` | Start the server persona. The `agent` scope is unavailable unless IDEA.md declares an agent component. |

The TUI or GUI starts automatically when no command is supplied and the
corresponding terminal or display is available. In a headless context, the
binary starts the server. `display.mode` in `cli.yml` can force `auto`, `gui`,
or `tui`.

Shell integration examples:

```sh
casai --shell completions bash
casai --shell init zsh
```

See [configuration](configuration.md) for output preferences and provider
settings.
