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
| `casai --server {user\|system}` | Start the server persona. |
| `casai --server {user\|system} --service --install` | Install, enable, and start the service. |
| `casai --server {user\|system} --service {start\|stop\|restart\|reload\|status}` | Manage or inspect the installed service. |
| `casai --server {user\|system} --service --disable` | Stop and disable the service while keeping its data. |
| `casai --server {user\|system} --service --uninstall` | Remove the service and its data after confirmation. |

Run `casai --service --help` for service-manager availability and exit codes.
System service operations require root or Administrator privileges. User
service operations use the current account's service manager.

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
