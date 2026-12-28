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
| `casai --maintenance backup [file] [--include-ssl] [--include-data]` | Create a backup; optional flags include the SSL directory or data directory. |
| `casai --maintenance backup test [file]` | Verify the default backup set or one named archive without changing live data. |
| `casai --maintenance restore [file]` | Restore a verified archive while the server is stopped. |
| `casai --maintenance pgp generate` | Generate the project's encrypted security-report keypair. |
| `casai --maintenance pgp rotate` | Rotate the keypair and re-encrypt stored PGP reports in one database transaction. |
| `casai --maintenance pgp publish` | Publish the public key to configured keyservers. |
| `casai --maintenance pgp export public [path]` | Print or write the public key. |
| `casai --maintenance pgp export private <path>` | Export the decrypted private key after fresh authentication, typed confirmation, and a reason. |
| `casai --maintenance pgp import <file>` | Import a private key after fresh authentication, typed confirmation, and a reason. |
| `casai --maintenance pgp delete` | Delete the keypair after fresh authentication, typed confirmation, and a reason. |

Run `casai --service --help` for service-manager availability and exit codes.
System service operations require root or Administrator privileges. User
service operations use the current account's service manager.

Encrypted backup tests and restores read `CASAI_BACKUP_PASSWORD` or prompt in
an interactive terminal. Encrypted restores also require the new scheduled
backup password through `CASAI_BACKUP_PASSWORD_NEW` or a confirmed prompt.
Restore requires the word `RESTORE` as a typed confirmation and an empty
database, root or Administrator privileges, or the operator token.

PGP maintenance requires root or the operator token. Private-key export,
import, and deletion also require fresh authentication, a typed confirmation,
and a reason. Keyserver hosts are configured in `web.security.keyservers`.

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
